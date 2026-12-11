package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/JoshdRod/PicTerm/internal/config"
	"github.com/JoshdRod/PicTerm/internal/hub"
)

func TestModelSubmitAndReceiveEvents(t *testing.T) {
	cfg := config.Default()
	cfg.RateLimitPerSec = 0.1
	cfg.RateLimitBurst = 1
	room := hub.New(cfg, nil)
	defer room.Close()

	alice, users, err := room.Join("alice")
	if err != nil {
		t.Fatalf("join: %v", err)
	}

	m := New(Params{
		Client:        alice,
		Publisher:     room,
		InitialUsers:  users,
		Width:         80,
		Height:        24,
		MaxTextLength: 100,
	})

	view := m.View()
	if !strings.Contains(view, "alice") || !strings.Contains(view, "1 online") {
		t.Fatalf("unexpected initial view:\n%s", view)
	}

	for _, r := range "hello world" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})

	select {
	case ev := <-alice.Events:
		m.Update(hubEventMsg(ev))
	case <-time.After(time.Second):
		t.Fatal("expected broadcast event after Enter")
	}

	view = m.View()
	if !strings.Contains(view, "hello world") {
		t.Fatalf("expected published message in view:\n%s", view)
	}

	m.input.SetValue("too fast")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatalf("did not expect quit cmd on rate limit")
	}
	if !strings.Contains(m.View(), "rate limit") {
		t.Fatalf("expected rate limit warning in view:\n%s", m.View())
	}

	m.Update(hubEventMsg(hub.Event{
		Kind:      hub.EventMessage,
		Timestamp: time.Now(),
		User:      "bob",
		Message: &hub.Message{
			ID:        99,
			Author:    "bob",
			Timestamp: time.Now(),
			Text:      "look!",
			Canvas:    &hub.Canvas{Width: 64, Height: 32, Format: "braille", Data: []byte{1, 2}},
		},
	}))
	if !strings.Contains(m.View(), "[canvas 64x32] look!") {
		t.Fatalf("expected canvas badge in view:\n%s", m.View())
	}

	m.Update(tea.WindowSizeMsg{Width: 36, Height: 12})
	if out := m.View(); out == "" {
		t.Fatal("expected non-empty view on narrow terminal")
	}

	_, quitCmd := m.Update(hubClosedMsg{})
	if quitCmd == nil {
		t.Fatal("expected quit command on hubClosedMsg")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", quitCmd())
	}
}

func TestModelDrawAndSendCanvas(t *testing.T) {
	room := hub.New(config.Default(), nil)
	defer room.Close()

	alice, _, err := room.Join("alice")
	if err != nil {
		t.Fatalf("join alice: %v", err)
	}
	bob, users, err := room.Join("bob")
	if err != nil {
		t.Fatalf("join bob: %v", err)
	}
	<-alice.Events // bob's join

	m := New(Params{Client: alice, Publisher: room, InitialUsers: users, Width: 80, Height: 24})
	peer := New(Params{Client: bob, Publisher: room, InitialUsers: users, Width: 80, Height: 24})

	m.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	if !m.drawing || !strings.Contains(m.View(), "send drawing") {
		t.Fatalf("expected drawpad after Ctrl+D:\n%s", m.View())
	}

	// Block brush, then drag across the pad's first canvas row: screen row 11
	// (24 rows - 12-row pad - 2 pane borders + 1 for the top border).
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("b")})
	m.Update(tea.MouseMsg{X: 4, Y: 11, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	m.Update(tea.MouseMsg{X: 8, Y: 11, Button: tea.MouseButtonLeft, Action: tea.MouseActionMotion})
	m.Update(tea.MouseMsg{X: 8, Y: 11, Button: tea.MouseButtonLeft, Action: tea.MouseActionRelease})
	if got := m.pad.Canvas.Text(); got != "  █████" {
		t.Fatalf("unexpected pad contents %q", got)
	}
	// The stroke must render exactly under the pointer.
	rows := strings.Split(m.View(), "\n")
	if len(rows) != 24 || !strings.HasPrefix(ansi.Strip(rows[11]), "│ "+"  █████") {
		t.Fatalf("stroke not under pointer (%d rows), row 11 = %q", len(rows), ansi.Strip(rows[11]))
	}

	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if m.statusErr != "" {
		t.Fatalf("send failed: %s", m.statusErr)
	}
	if m.pad.Canvas.Text() != "" {
		t.Fatal("expected pad cleared after send")
	}

	select {
	case ev := <-bob.Events:
		if ev.Message == nil || ev.Message.Canvas == nil || ev.Message.Canvas.Width != 5 {
			t.Fatalf("expected cropped 5-wide canvas, got %+v", ev.Message)
		}
		peer.Update(hubEventMsg(ev))
	case <-time.After(time.Second):
		t.Fatal("expected canvas broadcast after Enter")
	}
	if view := peer.View(); !strings.Contains(view, "█████") || strings.Contains(view, "[canvas") {
		t.Fatalf("expected drawing rendered in peer feed:\n%s", view)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.drawing {
		t.Fatal("expected Esc to return to text input")
	}
}

func TestModelScrollFeed(t *testing.T) {
	room := hub.New(config.Default(), nil)
	defer room.Close()
	alice, users, err := room.Join("alice")
	if err != nil {
		t.Fatalf("join: %v", err)
	}

	// 12 rows leaves 6 feed lines; the welcome line plus 20 messages overflow it.
	m := New(Params{Client: alice, Publisher: room, InitialUsers: users, Width: 60, Height: 12})
	say := func(text string) {
		m.Update(hubEventMsg(hub.Event{
			Kind:    hub.EventMessage,
			Message: &hub.Message{Author: "bob", Timestamp: time.Now(), Text: text},
		}))
	}
	for i := 1; i <= 20; i++ {
		say(fmt.Sprintf("msg %02d", i))
	}
	if view := m.View(); !strings.Contains(view, "msg 20") || strings.Contains(view, "more below") {
		t.Fatalf("expected to start at the bottom:\n%s", view)
	}

	m.Update(tea.KeyMsg{Type: tea.KeyPgUp}) // one page = 4 lines
	view := m.View()
	if !strings.Contains(view, "msg 16") || strings.Contains(view, "msg 17") || !strings.Contains(view, "more below") {
		t.Fatalf("expected msg 16 at the bottom after PgUp:\n%s", view)
	}

	say("msg 21")
	view = m.View()
	if !strings.Contains(view, "msg 16") || strings.Contains(view, "msg 17") || !strings.Contains(view, "1 new") {
		t.Fatalf("expected view to hold still and count the new message:\n%s", view)
	}

	for range 50 {
		m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelUp, Action: tea.MouseActionPress})
	}
	if view := m.View(); !strings.Contains(view, "Connected as alice") {
		t.Fatalf("expected the top of the feed after scrolling up:\n%s", view)
	}

	m.Update(tea.MouseMsg{Button: tea.MouseButtonWheelDown, Action: tea.MouseActionPress})
	m.input.SetValue("hi")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(hubEventMsg(<-alice.Events))
	if view := m.View(); !strings.Contains(view, "alice: hi") || strings.Contains(view, "more below") {
		t.Fatalf("expected sending to jump back to the bottom:\n%s", view)
	}
}
