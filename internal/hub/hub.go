package hub

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/time/rate"

	"github.com/JoshdRod/PicTerm/internal/config"
)

// Sentinel errors returned by Hub operations.
var (
	ErrHubClosed      = errors.New("hub is closed")
	ErrRoomFull       = errors.New("room is at capacity")
	ErrNotJoined      = errors.New("client is not joined to hub")
	ErrEmptyPayload   = errors.New("message must contain text or a canvas")
	ErrTextTooLong    = errors.New("message text exceeds maximum length")
	ErrCanvasInvalid  = errors.New("canvas dimensions or format are invalid")
	ErrCanvasTooLarge = errors.New("canvas exceeds maximum bounds")
	ErrRateLimited    = errors.New("rate limit exceeded")
)

const (
	maxHandleLength       = 24
	maxCanvasFormatLength = 32
	defaultGuestHandle    = "guest"
)

// EventKind identifies the type of live event emitted by the Hub.
type EventKind uint8

const (
	EventJoin EventKind = iota + 1
	EventLeave
	EventMessage
)

// Event is pushed to connected clients over their outbound channel.
type Event struct {
	Kind      EventKind
	Timestamp time.Time
	User      string
	Message   *Message
	Users     []string // Sorted snapshot of currently connected handles on Join/Leave.
}

// Canvas carries an extensible terminal drawing payload.
type Canvas struct {
	Width  int
	Height int
	Format string // Optional encoding tag, e.g. "braille", "halfblock", "mono".
	Data   []byte
}

// Payload is the unvalidated input submitted by a client session.
type Payload struct {
	Text   string
	Canvas *Canvas
}

// Message is a validated, server-stamped message broadcast to the room.
type Message struct {
	ID        uint64
	Author    string
	Timestamp time.Time
	Text      string
	Canvas    *Canvas
}

// Client represents one active subscriber in the Hub.
// ID, Name, and Events are immutable after Join.
type Client struct {
	ID     uint64
	Name   string
	Events <-chan Event

	events    chan Event
	limiter   *rate.Limiter
	closeOnce sync.Once
}

func (c *Client) close() {
	c.closeOnce.Do(func() {
		close(c.events)
	})
}

// Hub is the single-room, live-only in-memory broker shared by all SSH sessions.
type Hub struct {
	mu           sync.RWMutex
	cfg          config.Config
	onEvict      func(handle string)
	clients      map[uint64]*Client
	names        map[string]uint64
	nextClientID uint64
	nextMsgID    uint64
	closed       bool
}

// New constructs an in-memory Hub using cfg. Zero-valued fields fall back to config.Default().
func New(cfg config.Config, onEvict func(handle string)) *Hub {
	def := config.Default()
	if cfg.ClientQueueSize <= 0 {
		cfg.ClientQueueSize = def.ClientQueueSize
	}
	if cfg.MaxTextLength <= 0 {
		cfg.MaxTextLength = def.MaxTextLength
	}
	if cfg.MaxCanvasWidth <= 0 {
		cfg.MaxCanvasWidth = def.MaxCanvasWidth
	}
	if cfg.MaxCanvasHeight <= 0 {
		cfg.MaxCanvasHeight = def.MaxCanvasHeight
	}
	if cfg.MaxCanvasBytes <= 0 {
		cfg.MaxCanvasBytes = def.MaxCanvasBytes
	}

	return &Hub{
		cfg:     cfg,
		onEvict: onEvict,
		clients: make(map[uint64]*Client),
		names:   make(map[string]uint64),
	}
}

// Join registers a new client using the requested SSH username, disambiguating duplicates.
// Returns the Client and a sorted snapshot of all currently online handles.
func (h *Hub) Join(rawUsername string) (*Client, []string, error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, nil, ErrHubClosed
	}
	if h.cfg.MaxConnections > 0 && len(h.clients) >= h.cfg.MaxConnections {
		h.mu.Unlock()
		return nil, nil, ErrRoomFull
	}

	h.nextClientID++
	id := h.nextClientID
	name := h.uniqueNameLocked(sanitizeHandle(rawUsername))

	limiter := rate.NewLimiter(rate.Inf, 0)
	if h.cfg.RateLimitPerSec > 0 && h.cfg.RateLimitBurst > 0 {
		limiter = rate.NewLimiter(rate.Limit(h.cfg.RateLimitPerSec), h.cfg.RateLimitBurst)
	}

	ch := make(chan Event, h.cfg.ClientQueueSize)
	client := &Client{
		ID:      id,
		Name:    name,
		Events:  ch,
		events:  ch,
		limiter: limiter,
	}

	h.clients[id] = client
	h.names[name] = id
	users := h.usersLocked()
	now := time.Now()

	evicted := h.broadcastLocked(Event{
		Kind:      EventJoin,
		Timestamp: now,
		User:      name,
		Users:     users,
	}, id)
	h.evictLocked(evicted, now)
	if len(evicted) > 0 {
		users = h.usersLocked()
	}
	h.mu.Unlock()

	h.notifyEvicted(evicted)
	return client, slices.Clone(users), nil
}

// Leave unregisters a client and broadcasts a Leave event to remaining sessions.
// Calling Leave more than once is safe and idempotent.
func (h *Hub) Leave(c *Client) {
	if c == nil {
		return
	}

	h.mu.Lock()
	if existing, ok := h.clients[c.ID]; !ok || existing != c {
		h.mu.Unlock()
		return
	}

	delete(h.clients, c.ID)
	delete(h.names, c.Name)
	c.close()

	var evicted []*Client
	if !h.closed {
		now := time.Now()
		evicted = h.broadcastLocked(Event{
			Kind:      EventLeave,
			Timestamp: now,
			User:      c.Name,
			Users:     h.usersLocked(),
		}, 0)
		h.evictLocked(evicted, now)
	}
	h.mu.Unlock()

	h.notifyEvicted(evicted)
}

// Publish validates a client's payload, checks per-user rate limits, stamps metadata,
// and fans out the message live to all connected sessions (including the sender).
func (h *Hub) Publish(c *Client, raw Payload) (Message, error) {
	if c == nil {
		return Message{}, ErrNotJoined
	}

	clean, err := validatePayload(raw, h.cfg)
	if err != nil {
		return Message{}, err
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return Message{}, ErrHubClosed
	}
	if existing, ok := h.clients[c.ID]; !ok || existing != c {
		h.mu.Unlock()
		return Message{}, ErrNotJoined
	}
	if !c.limiter.Allow() {
		h.mu.Unlock()
		return Message{}, ErrRateLimited
	}

	h.nextMsgID++
	now := time.Now()
	msg := Message{
		ID:        h.nextMsgID,
		Author:    c.Name,
		Timestamp: now,
		Text:      clean.Text,
		Canvas:    clean.Canvas,
	}

	evicted := h.broadcastLocked(Event{
		Kind:      EventMessage,
		Timestamp: now,
		User:      c.Name,
		Message:   &msg,
	}, 0)
	h.evictLocked(evicted, now)
	h.mu.Unlock()

	h.notifyEvicted(evicted)
	return msg, nil
}

// Users returns a sorted snapshot of all currently connected handles.
func (h *Hub) Users() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.usersLocked()
}

// Close shuts down the Hub and closes every connected client's event stream.
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	for id, c := range h.clients {
		c.close()
		delete(h.clients, id)
		delete(h.names, c.Name)
	}
	h.mu.Unlock()
}

func (h *Hub) uniqueNameLocked(base string) string {
	if _, exists := h.names[base]; !exists {
		return base
	}
	for suffix := 2; ; suffix++ {
		tag := "-" + strconv.Itoa(suffix)
		prefix := base
		if len(prefix)+len(tag) > maxHandleLength {
			prefix = prefix[:maxHandleLength-len(tag)]
		}
		candidate := prefix + tag
		if _, exists := h.names[candidate]; !exists {
			return candidate
		}
	}
}

func (h *Hub) usersLocked() []string {
	users := make([]string, 0, len(h.names))
	for name := range h.names {
		users = append(users, name)
	}
	slices.Sort(users)
	return users
}

// broadcastLocked performs a non-blocking fan-out. Any client whose outbound queue is full
// is returned for eviction so a stalled SSH session never blocks the room.
func (h *Hub) broadcastLocked(ev Event, skipClientID uint64) []*Client {
	var evicted []*Client
	for id, target := range h.clients {
		if skipClientID != 0 && id == skipClientID {
			continue
		}
		select {
		case target.events <- ev:
		default:
			evicted = append(evicted, target)
		}
	}
	return evicted
}

func (h *Hub) evictLocked(evicted []*Client, now time.Time) {
	if len(evicted) == 0 {
		return
	}
	for _, c := range evicted {
		if existing, ok := h.clients[c.ID]; ok && existing == c {
			delete(h.clients, c.ID)
			delete(h.names, c.Name)
			c.close()
		}
	}
	if h.closed {
		return
	}
	users := h.usersLocked()
	for _, c := range evicted {
		leaveEv := Event{Kind: EventLeave, Timestamp: now, User: c.Name, Users: users}
		for _, target := range h.clients {
			select {
			case target.events <- leaveEv:
			default:
			}
		}
	}
}

func (h *Hub) notifyEvicted(evicted []*Client) {
	if h.onEvict == nil {
		return
	}
	for _, c := range evicted {
		h.onEvict(c.Name)
	}
}

func sanitizeHandle(raw string) string {
	var b strings.Builder
	b.Grow(maxHandleLength)

	for _, r := range raw {
		if b.Len() >= maxHandleLength {
			break
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		}
	}

	if handle := strings.Trim(b.String(), ".-_"); handle != "" {
		return handle
	}
	return defaultGuestHandle
}

// validatePayload strips terminal escape/control sequences from text, checks length
// and canvas bounds, and defensively clones canvas bytes before broadcasting.
func validatePayload(raw Payload, cfg config.Config) (Payload, error) {
	// Strip ANSI CSI/OSC escape sequences and control characters from text.
	var textBuf strings.Builder
	textBuf.Grow(len(raw.Text))
	for i := 0; i < len(raw.Text); {
		if raw.Text[i] == '\x1b' {
			i++
			if i >= len(raw.Text) {
				break
			}
			switch raw.Text[i] {
			case '[': // CSI: ESC [ ... final byte (0x40..0x7E)
				i++
				for i < len(raw.Text) && (raw.Text[i] < 0x40 || raw.Text[i] > 0x7e) {
					i++
				}
				if i < len(raw.Text) {
					i++
				}
			case ']': // OSC: ESC ] ... (BEL or ESC \)
				i++
				for i < len(raw.Text) {
					if raw.Text[i] == '\x07' {
						i++
						break
					}
					if raw.Text[i] == '\x1b' && i+1 < len(raw.Text) && raw.Text[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				i++
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(raw.Text[i:])
		i += size
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			textBuf.WriteByte(' ')
		case r == utf8.RuneError && size == 1, unicode.IsControl(r):
			continue
		default:
			textBuf.WriteRune(r)
		}
	}

	text := strings.TrimSpace(textBuf.String())
	if utf8.RuneCountInString(text) > cfg.MaxTextLength {
		return Payload{}, fmt.Errorf("%w (max %d characters)", ErrTextTooLong, cfg.MaxTextLength)
	}

	var canvas *Canvas
	if raw.Canvas != nil {
		if raw.Canvas.Width <= 0 || raw.Canvas.Height <= 0 || len(raw.Canvas.Data) == 0 {
			return Payload{}, ErrCanvasInvalid
		}
		if raw.Canvas.Width > cfg.MaxCanvasWidth ||
			raw.Canvas.Height > cfg.MaxCanvasHeight ||
			len(raw.Canvas.Data) > cfg.MaxCanvasBytes {
			return Payload{}, ErrCanvasTooLarge
		}
		format := strings.ToLower(strings.TrimSpace(raw.Canvas.Format))
		if len(format) > maxCanvasFormatLength {
			return Payload{}, ErrCanvasInvalid
		}
		for _, r := range format {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
				return Payload{}, ErrCanvasInvalid
			}
		}
		data := make([]byte, len(raw.Canvas.Data))
		copy(data, raw.Canvas.Data)
		canvas = &Canvas{
			Width:  raw.Canvas.Width,
			Height: raw.Canvas.Height,
			Format: format,
			Data:   data,
		}
	}

	if text == "" && canvas == nil {
		return Payload{}, ErrEmptyPayload
	}
	return Payload{Text: text, Canvas: canvas}, nil
}
