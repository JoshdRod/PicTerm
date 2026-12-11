package hub

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// Options configures the in-memory Hub.
type Options struct {
	MaxClients      int
	ClientQueueSize int
	RateLimitPerSec float64
	RateLimitBurst  int
	Limits          PayloadLimits
	Clock           func() time.Time
	OnEvict         func(clientName string)
}

// Stats exposes point-in-time metrics about the Hub.
type Stats struct {
	ConnectedClients int
	TotalMessages    uint64
}

// Client represents one active subscriber in the Hub.
type Client struct {
	id        uint64
	name      string
	events    chan Event
	limiter   *rate.Limiter
	closeOnce sync.Once
	closed    atomic.Bool
}

// ID returns the unique numeric identifier assigned by the Hub.
func (c *Client) ID() uint64 {
	return c.id
}

// Name returns the unique display handle assigned by the Hub.
func (c *Client) Name() string {
	return c.name
}

// Events returns the read-only live event stream for this client.
// The channel is closed when the client leaves, is evicted for slow consumption,
// or the Hub shuts down.
func (c *Client) Events() <-chan Event {
	return c.events
}

func (c *Client) close() {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		close(c.events)
	})
}

// Hub is the single-room, live-only in-memory broker shared by all SSH sessions.
type Hub struct {
	mu           sync.RWMutex
	opts         Options
	clients      map[uint64]*Client
	names        map[string]uint64
	nextClientID uint64
	nextMsgID    uint64
	closed       bool
}

// New constructs a Hub with defaults filled for zero-valued options.
func New(opts Options) *Hub {
	if opts.ClientQueueSize <= 0 {
		opts.ClientQueueSize = 64
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Limits == (PayloadLimits{}) {
		opts.Limits = DefaultPayloadLimits()
	}

	return &Hub{
		opts:    opts,
		clients: make(map[uint64]*Client),
		names:   make(map[string]uint64),
	}
}

// Join registers a new client using the requested SSH username, disambiguating duplicates.
// Returns the Client handle and a sorted snapshot of all currently online users.
func (h *Hub) Join(rawUsername string) (*Client, []string, error) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil, nil, ErrHubClosed
	}
	if h.opts.MaxClients > 0 && len(h.clients) >= h.opts.MaxClients {
		h.mu.Unlock()
		return nil, nil, ErrRoomFull
	}

	h.nextClientID++
	id := h.nextClientID
	name := h.uniqueNameLocked(SanitizeHandle(rawUsername))

	client := &Client{
		id:      id,
		name:    name,
		events:  make(chan Event, h.opts.ClientQueueSize),
		limiter: newRateLimiter(h.opts.RateLimitPerSec, h.opts.RateLimitBurst),
	}

	h.clients[id] = client
	h.names[name] = id
	users := h.usersLocked()
	now := h.opts.Clock()

	joinEv := Event{
		Kind:      EventJoin,
		Timestamp: now,
		User:      name,
		Users:     users,
	}
	evicted := h.broadcastLocked(joinEv, id)
	h.handleEvictedLocked(evicted, now)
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
	existing, ok := h.clients[c.id]
	if !ok || existing != c {
		h.mu.Unlock()
		return
	}

	delete(h.clients, c.id)
	delete(h.names, c.name)
	c.close()

	var evicted []*Client
	if !h.closed {
		now := h.opts.Clock()
		leaveEv := Event{
			Kind:      EventLeave,
			Timestamp: now,
			User:      c.name,
			Users:     h.usersLocked(),
		}
		evicted = h.broadcastLocked(leaveEv, 0)
		h.handleEvictedLocked(evicted, now)
	}
	h.mu.Unlock()

	h.notifyEvicted(evicted)
}

// Publish validates a client's payload, applies per-user rate limiting, stamps metadata,
// and fans out the message live to all connected sessions (including the sender).
func (h *Hub) Publish(c *Client, raw Payload) (Message, error) {
	if c == nil {
		return Message{}, ErrNotJoined
	}

	normalized, err := ValidateAndNormalize(raw, h.opts.Limits)
	if err != nil {
		return Message{}, err
	}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return Message{}, ErrHubClosed
	}
	existing, ok := h.clients[c.id]
	if !ok || existing != c {
		h.mu.Unlock()
		return Message{}, ErrNotJoined
	}
	if !c.limiter.Allow() {
		h.mu.Unlock()
		return Message{}, ErrRateLimited
	}

	h.nextMsgID++
	now := h.opts.Clock()
	msg := Message{
		ID:        h.nextMsgID,
		Author:    c.name,
		Timestamp: now,
		Text:      normalized.Text,
		Canvas:    normalized.Canvas,
	}

	ev := Event{
		Kind:      EventMessage,
		Timestamp: now,
		User:      c.name,
		Message:   &msg,
	}
	evicted := h.broadcastLocked(ev, 0)
	h.handleEvictedLocked(evicted, now)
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

// Stats returns current Hub counters.
func (h *Hub) Stats() Stats {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return Stats{
		ConnectedClients: len(h.clients),
		TotalMessages:    h.nextMsgID,
	}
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
		delete(h.names, c.name)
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
		candidate := fmt.Sprintf("%s%s", prefix, tag)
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
// is returned for eviction so a stalled SSH session can never block the room.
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

func (h *Hub) handleEvictedLocked(evicted []*Client, now time.Time) {
	if len(evicted) == 0 {
		return
	}
	for _, c := range evicted {
		if existing, ok := h.clients[c.id]; ok && existing == c {
			delete(h.clients, c.id)
			delete(h.names, c.name)
			c.close()
		}
	}
	if h.closed {
		return
	}
	users := h.usersLocked()
	for _, c := range evicted {
		leaveEv := Event{
			Kind:      EventLeave,
			Timestamp: now,
			User:      c.name,
			Users:     users,
		}
		// Best-effort notice for evicted peers; do not recurse.
		for _, target := range h.clients {
			select {
			case target.events <- leaveEv:
			default:
			}
		}
	}
}

func (h *Hub) notifyEvicted(evicted []*Client) {
	if h.opts.OnEvict == nil {
		return
	}
	for _, c := range evicted {
		h.opts.OnEvict(c.name)
	}
}
