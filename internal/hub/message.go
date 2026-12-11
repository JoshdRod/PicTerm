package hub

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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

// Clone returns a deep copy of the Canvas so senders cannot mutate broadcast data.
func (c *Canvas) Clone() *Canvas {
	if c == nil {
		return nil
	}
	data := make([]byte, len(c.Data))
	copy(data, c.Data)
	return &Canvas{
		Width:  c.Width,
		Height: c.Height,
		Format: c.Format,
		Data:   data,
	}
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

// PayloadLimits defines validation bounds enforced by the Hub.
type PayloadLimits struct {
	MaxTextLength   int
	MaxCanvasWidth  int
	MaxCanvasHeight int
	MaxCanvasBytes  int
}

// DefaultPayloadLimits returns safe default validation bounds.
func DefaultPayloadLimits() PayloadLimits {
	return PayloadLimits{
		MaxTextLength:   500,
		MaxCanvasWidth:  128,
		MaxCanvasHeight: 64,
		MaxCanvasBytes:  16 * 1024,
	}
}

const (
	maxHandleLength       = 24
	maxCanvasFormatLength = 32
	defaultGuestHandle    = "guest"
)

// ValidateAndNormalize sanitizes and validates a submitted Payload against limits.
func ValidateAndNormalize(p Payload, limits PayloadLimits) (Payload, error) {
	if limits.MaxTextLength <= 0 {
		limits.MaxTextLength = DefaultPayloadLimits().MaxTextLength
	}
	if limits.MaxCanvasWidth <= 0 {
		limits.MaxCanvasWidth = DefaultPayloadLimits().MaxCanvasWidth
	}
	if limits.MaxCanvasHeight <= 0 {
		limits.MaxCanvasHeight = DefaultPayloadLimits().MaxCanvasHeight
	}
	if limits.MaxCanvasBytes <= 0 {
		limits.MaxCanvasBytes = DefaultPayloadLimits().MaxCanvasBytes
	}

	text := sanitizeText(p.Text)
	if utf8.RuneCountInString(text) > limits.MaxTextLength {
		return Payload{}, fmt.Errorf("%w (max %d characters)", ErrTextTooLong, limits.MaxTextLength)
	}

	var canvas *Canvas
	if p.Canvas != nil {
		if p.Canvas.Width <= 0 || p.Canvas.Height <= 0 || len(p.Canvas.Data) == 0 {
			return Payload{}, ErrCanvasInvalid
		}
		if p.Canvas.Width > limits.MaxCanvasWidth ||
			p.Canvas.Height > limits.MaxCanvasHeight ||
			len(p.Canvas.Data) > limits.MaxCanvasBytes {
			return Payload{}, ErrCanvasTooLarge
		}
		format, ok := sanitizeFormat(p.Canvas.Format)
		if !ok {
			return Payload{}, ErrCanvasInvalid
		}
		canvas = p.Canvas.Clone()
		canvas.Format = format
	}

	if text == "" && canvas == nil {
		return Payload{}, ErrEmptyPayload
	}

	return Payload{
		Text:   text,
		Canvas: canvas,
	}, nil
}

// SanitizeHandle normalizes an untrusted SSH username into a terminal-safe display handle.
func SanitizeHandle(raw string) string {
	var b strings.Builder
	b.Grow(maxHandleLength)

	count := 0
	for _, r := range raw {
		if count >= maxHandleLength {
			break
		}
		if (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
			count++
		}
	}

	handle := strings.Trim(b.String(), ".-_")
	if handle == "" {
		return defaultGuestHandle
	}
	return handle
}

// sanitizeText strips ANSI escape sequences and non-printable control runes to prevent
// terminal injection across connected SSH sessions.
func sanitizeText(raw string) string {
	stripped := stripANSIEscapes(raw)
	var b strings.Builder
	b.Grow(len(stripped))

	for _, r := range stripped {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		case unicode.IsControl(r) || !utf8.ValidRune(r):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

// stripANSIEscapes removes common CSI (ESC[...cmd) and OSC (ESC]...BEL/ST) escape sequences.
func stripANSIEscapes(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))

	for i := 0; i < len(s); {
		if s[i] != '\x1b' {
			b.WriteByte(s[i])
			i++
			continue
		}
		i++ // skip ESC
		if i >= len(s) {
			break
		}
		switch s[i] {
		case '[': // CSI: ESC [ params intermediate final (0x40..0x7E)
			i++
			for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
				i++
			}
			if i < len(s) {
				i++
			}
		case ']': // OSC: ESC ] ... (BEL or ESC \)
			i++
			for i < len(s) {
				if s[i] == '\x07' {
					i++
					break
				}
				if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '\\' {
					i += 2
					break
				}
				i++
			}
		default:
			i++ // skip single char after ESC
		}
	}
	return b.String()
}

func sanitizeFormat(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", true
	}
	if len(trimmed) > maxCanvasFormatLength {
		return "", false
	}
	for _, r := range trimmed {
		if !((r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '-' || r == '_') {
			return "", false
		}
	}
	return strings.ToLower(trimmed), true
}
