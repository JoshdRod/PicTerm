package hub

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSanitizeHandle(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"alice", "alice"},
		{"Alice_99-ok.1", "Alice_99-ok.1"},
		{"", "guest"},
		{"   !!!   ", "guest"},
		{"...___", "guest"},
		{"\x1b[31mevil\x1b[0m", "31mevil0m"},
		{"this-username-is-way-too-long-for-terminal", "this-username-is-way-too"},
	}

	for _, tc := range cases {
		if got := SanitizeHandle(tc.in); got != tc.want {
			t.Errorf("SanitizeHandle(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestJoinDisambiguationAndReuse(t *testing.T) {
	h := New(Options{})
	defer h.Close()

	c1, u1, err := h.Join("alice")
	if err != nil {
		t.Fatalf("join 1: %v", err)
	}
	if c1.Name() != "alice" || !slices.Equal(u1, []string{"alice"}) {
		t.Fatalf("unexpected c1=%q users=%v", c1.Name(), u1)
	}

	c2, u2, err := h.Join("alice")
	if err != nil {
		t.Fatalf("join 2: %v", err)
	}
	if c2.Name() != "alice-2" || !slices.Equal(u2, []string{"alice", "alice-2"}) {
		t.Fatalf("unexpected c2=%q users=%v", c2.Name(), u2)
	}

	// c1 receives join notification for alice-2.
	ev := readEvent(t, c1.Events())
	if ev.Kind != EventJoin || ev.User != "alice-2" || !slices.Equal(ev.Users, []string{"alice", "alice-2"}) {
		t.Fatalf("unexpected join event: %+v", ev)
	}

	// Leave original alice; next alice reclaims "alice".
	h.Leave(c1)
	leaveEv := readEvent(t, c2.Events())
	if leaveEv.Kind != EventLeave || leaveEv.User != "alice" || !slices.Equal(leaveEv.Users, []string{"alice-2"}) {
		t.Fatalf("unexpected leave event: %+v", leaveEv)
	}

	c3, _, err := h.Join("alice")
	if err != nil {
		t.Fatalf("join 3: %v", err)
	}
	if c3.Name() != "alice" {
		t.Fatalf("expected reclaimed handle alice, got %q", c3.Name())
	}
}

func TestRoomCapacity(t *testing.T) {
	h := New(Options{MaxClients: 2})
	defer h.Close()

	c1, _, err := h.Join("a")
	if err != nil {
		t.Fatalf("join 1: %v", err)
	}
	if _, _, err := h.Join("b"); err != nil {
		t.Fatalf("join 2: %v", err)
	}
	if _, _, err := h.Join("c"); !errors.Is(err, ErrRoomFull) {
		t.Fatalf("expected ErrRoomFull, got %v", err)
	}

	h.Leave(c1)
	if _, _, err := h.Join("c"); err != nil {
		t.Fatalf("expected join after leave to succeed, got %v", err)
	}
}

func TestLiveOnlyNoHistoryAndBroadcast(t *testing.T) {
	fixedTime := time.Date(2026, 12, 11, 20, 0, 0, 0, time.UTC)
	h := New(Options{Clock: func() time.Time { return fixedTime }})
	defer h.Close()

	alice, _, err := h.Join("alice")
	if err != nil {
		t.Fatalf("alice join: %v", err)
	}

	// Publish before Bob joins.
	msg1, err := h.Publish(alice, Payload{Text: "before bob"})
	if err != nil {
		t.Fatalf("publish 1: %v", err)
	}
	if msg1.ID != 1 || msg1.Author != "alice" || msg1.Text != "before bob" || !msg1.Timestamp.Equal(fixedTime) {
		t.Fatalf("unexpected msg1: %+v", msg1)
	}
	ev := readEvent(t, alice.Events())
	if ev.Kind != EventMessage || ev.Message.Text != "before bob" {
		t.Fatalf("alice did not receive own message: %+v", ev)
	}

	// Bob joins later — should NOT have any historical messages queued.
	bob, users, err := h.Join("bob")
	if err != nil {
		t.Fatalf("bob join: %v", err)
	}
	if !slices.Equal(users, []string{"alice", "bob"}) {
		t.Fatalf("unexpected users snapshot: %v", users)
	}
	select {
	case unexpected := <-bob.Events():
		t.Fatalf("late joiner unexpectedly received history: %+v", unexpected)
	default:
	}

	// Drain bob's join event from alice.
	_ = readEvent(t, alice.Events())

	// Publish after Bob joins — both receive live.
	if _, err := h.Publish(bob, Payload{Text: "hi alice!"}); err != nil {
		t.Fatalf("publish 2: %v", err)
	}
	for name, ch := range map[string]<-chan Event{"alice": alice.Events(), "bob": bob.Events()} {
		got := readEvent(t, ch)
		if got.Kind != EventMessage || got.Message.Author != "bob" || got.Message.Text != "hi alice!" {
			t.Fatalf("%s received unexpected event: %+v", name, got)
		}
	}
}

func TestPayloadValidationAndCanvasCloning(t *testing.T) {
	limits := PayloadLimits{
		MaxTextLength:   10,
		MaxCanvasWidth:  32,
		MaxCanvasHeight: 16,
		MaxCanvasBytes:  64,
	}

	// Empty payload rejected.
	if _, err := ValidateAndNormalize(Payload{Text: "   \t\n"}, limits); !errors.Is(err, ErrEmptyPayload) {
		t.Fatalf("expected ErrEmptyPayload, got %v", err)
	}

	// ANSI escape sequences stripped safely.
	norm, err := ValidateAndNormalize(Payload{Text: "\x1b[31mhi\x1b[0m \x1b]0;title\x07ok"}, limits)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if norm.Text != "hi ok" {
		t.Fatalf("expected sanitized text %q, got %q", "hi ok", norm.Text)
	}

	// Text length enforced by rune count.
	if _, err := ValidateAndNormalize(Payload{Text: "12345678901"}, limits); !errors.Is(err, ErrTextTooLong) {
		t.Fatalf("expected ErrTextTooLong, got %v", err)
	}

	// Canvas validation errors.
	if _, err := ValidateAndNormalize(Payload{Canvas: &Canvas{Width: 0, Height: 10, Data: []byte{1}}}, limits); !errors.Is(err, ErrCanvasInvalid) {
		t.Fatalf("expected ErrCanvasInvalid for zero width, got %v", err)
	}
	if _, err := ValidateAndNormalize(Payload{Canvas: &Canvas{Width: 10, Height: 10, Data: nil}}, limits); !errors.Is(err, ErrCanvasInvalid) {
		t.Fatalf("expected ErrCanvasInvalid for empty data, got %v", err)
	}
	if _, err := ValidateAndNormalize(Payload{Canvas: &Canvas{Width: 10, Height: 10, Format: "bad format!", Data: []byte{1}}}, limits); !errors.Is(err, ErrCanvasInvalid) {
		t.Fatalf("expected ErrCanvasInvalid for bad format, got %v", err)
	}
	if _, err := ValidateAndNormalize(Payload{Canvas: &Canvas{Width: 33, Height: 10, Data: []byte{1}}}, limits); !errors.Is(err, ErrCanvasTooLarge) {
		t.Fatalf("expected ErrCanvasTooLarge for width, got %v", err)
	}
	if _, err := ValidateAndNormalize(Payload{Canvas: &Canvas{Width: 10, Height: 10, Data: make([]byte, 65)}}, limits); !errors.Is(err, ErrCanvasTooLarge) {
		t.Fatalf("expected ErrCanvasTooLarge for bytes, got %v", err)
	}

	// Canvas-only payload valid and defensively cloned.
	srcData := []byte{0x01, 0x02, 0x03}
	norm, err = ValidateAndNormalize(Payload{
		Canvas: &Canvas{Width: 16, Height: 8, Format: "Braille", Data: srcData},
	}, limits)
	if err != nil {
		t.Fatalf("expected valid canvas payload, got %v", err)
	}
	if norm.Canvas.Format != "braille" {
		t.Fatalf("expected lowercased format braille, got %q", norm.Canvas.Format)
	}
	srcData[0] = 0xff
	if !bytes.Equal(norm.Canvas.Data, []byte{0x01, 0x02, 0x03}) {
		t.Fatalf("canvas data was not defensively cloned: %v", norm.Canvas.Data)
	}
}

func TestPerUserRateLimit(t *testing.T) {
	h := New(Options{
		RateLimitPerSec: 0.1, // very slow refill
		RateLimitBurst:  2,
	})
	defer h.Close()

	c, _, err := h.Join("alice")
	if err != nil {
		t.Fatalf("join: %v", err)
	}

	if _, err := h.Publish(c, Payload{Text: "msg 1"}); err != nil {
		t.Fatalf("msg 1: %v", err)
	}
	if _, err := h.Publish(c, Payload{Text: "msg 2"}); err != nil {
		t.Fatalf("msg 2: %v", err)
	}
	if _, err := h.Publish(c, Payload{Text: "msg 3"}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected ErrRateLimited on 3rd burst message, got %v", err)
	}
}

func TestSlowConsumerEviction(t *testing.T) {
	var evictedName atomic.Value
	h := New(Options{
		ClientQueueSize: 2,
		OnEvict: func(name string) {
			evictedName.Store(name)
		},
	})
	defer h.Close()

	slow, _, err := h.Join("slow")
	if err != nil {
		t.Fatalf("join slow: %v", err)
	}
	fast, _, err := h.Join("fast")
	if err != nil {
		t.Fatalf("join fast: %v", err)
	}

	// Publish 4 messages without draining slow; drain fast continuously.
	for i := 1; i <= 4; i++ {
		if _, err := h.Publish(fast, Payload{Text: fmt.Sprintf("m%d", i)}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
		for {
			select {
			case <-fast.Events():
			default:
				goto drained
			}
		}
	drained:
	}

	if got, _ := evictedName.Load().(string); got != "slow" {
		t.Fatalf("expected slow client to be evicted, got %q", got)
	}

	// slow's event channel must be closed after draining buffered items.
	for range slow.Events() {
	}

	if users := h.Users(); !slices.Equal(users, []string{"fast"}) {
		t.Fatalf("expected only fast remaining, got %v", users)
	}
}

func TestHubCloseAndConcurrentStress(t *testing.T) {
	h := New(Options{
		MaxClients:      64,
		ClientQueueSize: 32,
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c, _, err := h.Join(fmt.Sprintf("user-%d", id%4))
			if err != nil {
				return
			}
			defer h.Leave(c)

			done := make(chan struct{})
			go func() {
				defer close(done)
				for range c.Events() {
				}
			}()

			for j := 0; j < 10; j++ {
				_, _ = h.Publish(c, Payload{Text: fmt.Sprintf("hello %d-%d", id, j)})
			}
			h.Leave(c)
			<-done
		}(i)
	}
	wg.Wait()

	// Join one client, then close the Hub and confirm channel closes cleanly.
	c, _, err := h.Join("last")
	if err != nil {
		t.Fatalf("join last: %v", err)
	}
	h.Close()
	if _, ok := <-c.Events(); ok {
		t.Fatalf("expected closed events channel after Hub.Close()")
	}
	if _, _, err := h.Join("after-close"); !errors.Is(err, ErrHubClosed) {
		t.Fatalf("expected ErrHubClosed, got %v", err)
	}
}

func readEvent(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("events channel closed unexpectedly")
		}
		return ev
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for hub event")
		return Event{}
	}
}
