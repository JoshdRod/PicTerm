package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/JoshdRod/PicTerm/internal/hub"
)

func TestModelSubmitAndReceiveEvents(t *testing.T) {
	room := hub.New(hub.Options{
		RateLimitPerSec: 0.1,
		RateLimitBurst:  1,
	})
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

	// Initial render shows handle and online count.
	view := m.View()
	if !strings.Contains(view, "alice") || !strings.Contains(view, "1 online") {
		t.Fatalf("unexpected initial view:\n%s", view)
	}

	// Type a message and press Enter.
	for _, r := range "hello world" {
		m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Pull broadcast event from Hub channel into Model.
	select {
	case ev := <-alice.Events():
		m.Update(hubEventMsg(ev))
	case <-time.After(time.Second):
		t.Fatal("expected broadcast event after Enter")
	}

	view = m.View()
	if !strings.Contains(view, "hello world") {
		t.Fatalf("expected published message in view:\n%s", view)
	}

	// Immediate second message hits rate limit and surfaces inline status without quitting.
	m.input.SetValue("too fast")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatalf("did not expect quit cmd on rate limit")
	}
	if !strings.Contains(m.View(), "rate limit") {
		t.Fatalf("expected rate limit warning in view:\n%s", m.View())
	}

	// Canvas message displays canvas badge.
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

	// Narrow terminal resize renders cleanly without panic.
	m.Update(tea.WindowSizeMsg{Width: 36, Height: 12})
	if out := m.View(); out == "" {
		t.Fatal("expected non-empty view on narrow terminal")
	}

	// Hub close triggers tea.Quit.
	_, quitCmd := m.Update(hubClosedMsg{})
	if quitCmd == nil {
		t.Fatal("expected quit command on hubClosedMsg")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatalf("expected tea.QuitMsg, got %T", quitCmd())
	}
}
