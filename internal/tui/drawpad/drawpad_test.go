package drawpad

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/JoshdRod/PicTerm/internal/draw"
)

func runes(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }

func mouse(x, y int, b tea.MouseButton, a tea.MouseAction) tea.MouseMsg {
	return tea.MouseMsg{X: x, Y: y, Button: b, Action: a}
}

func TestColourKeys(t *testing.T) {
	m := New(nil, 120, 30)
	cases := map[string]uint8{
		"1": 8, "2": 9, "8": 15, // bright
		"!": 0, "@": 1, "*": 7, // shifted, US
		"\"": 1, "£": 2, // shifted, UK
	}
	for key, want := range cases {
		if !m.Update(runes(key)) {
			t.Fatalf("%q not handled", key)
		}
		if m.Canvas.Color != want {
			t.Errorf("%q: colour %d, want %d", key, m.Canvas.Color, want)
		}
	}
}

func TestBrushAndStampKeys(t *testing.T) {
	m := New(nil, 120, 30)
	m.Update(runes("l"))
	if m.Canvas.Brush != draw.BrushLine {
		t.Fatalf("brush %v", m.Canvas.Brush)
	}
	m.Update(runes("t"))
	m.Update(runes("#"))
	if m.Canvas.Brush != draw.BrushStamp || m.Canvas.Stamp != '#' {
		t.Fatalf("stamp: brush %v glyph %q", m.Canvas.Brush, m.Canvas.Stamp)
	}
	if m.Canvas.Color != 15 {
		t.Fatalf("'#' after t must not change colour, got %d", m.Canvas.Color)
	}
	if m.Update(runes("q")) {
		t.Fatal("q should be left to the host")
	}
}

func TestPickerAndDrawing(t *testing.T) {
	m := New(nil, 100, 20)
	m.Update(runes("p"))
	m.View()
	var target swatch
	for _, sw := range m.swatches {
		if sw.color == 196 {
			target = sw
		}
	}
	m.Update(mouse(target.x, target.y, tea.MouseButtonLeft, tea.MouseActionPress))
	m.Update(mouse(target.x, target.y, tea.MouseButtonLeft, tea.MouseActionRelease))
	if m.Canvas.Color != 196 || m.Picking() {
		t.Fatalf("colour %d picking %v", m.Canvas.Color, m.Picking())
	}

	m.Update(runes("b"))
	m.Update(mouse(2, 2, tea.MouseButtonLeft, tea.MouseActionPress))
	m.Update(mouse(6, 2, tea.MouseButtonLeft, tea.MouseActionMotion))
	m.Update(mouse(6, 2, tea.MouseButtonLeft, tea.MouseActionRelease))
	for x := 2; x <= 6; x++ {
		if c := m.Canvas.At(x, 2); c.Ch != '█' || c.Color != 196 {
			t.Fatalf("x=%d: %+v", x, c)
		}
	}
	// a fresh press elsewhere must not join up with the last stroke
	m.Update(mouse(2, 5, tea.MouseButtonLeft, tea.MouseActionPress))
	m.Update(mouse(2, 5, tea.MouseButtonLeft, tea.MouseActionRelease))
	if !m.Canvas.At(2, 4).Empty() {
		t.Fatal("strokes were joined across a release")
	}
}

func TestToolbarClick(t *testing.T) {
	m := New(nil, 140, 20)
	m.View()
	for _, h := range m.hits {
		m.Canvas.Color = 15
		h.action()
		if m.Canvas.Color == 0 {
			return
		}
	}
	t.Fatal("no toolbar swatch selects colour 0")
}

func TestTypingMode(t *testing.T) {
	m := New(nil, 100, 20)
	m.Update(mouse(3, 4, tea.MouseButtonLeft, tea.MouseActionPress))
	m.Update(mouse(3, 4, tea.MouseButtonLeft, tea.MouseActionRelease))
	m.Update(runes("u")) // undo the dot from that click
	m.Update(runes("2")) // red
	m.Update(runes("i"))
	if !m.Typing() {
		t.Fatal("i should start typing")
	}
	// keys that are shortcuts outside text mode are typed instead
	m.Update(runes("q1"))
	m.Update(tea.KeyMsg{Type: tea.KeySpace})
	m.Update(runes("e"))
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(runes("c"))
	if got := m.Canvas.Text(); got != "\n\n\n\n   q1 e\n   c" {
		t.Fatalf("text: %q", got)
	}
	if c := m.Canvas.At(3, 4); c.Color != 9 {
		t.Fatalf("colour %d", c.Color)
	}
	if m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}) {
		t.Fatal("ctrl+c must reach the host while typing")
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if m.Typing() {
		t.Fatal("esc should stop typing")
	}
	m.View()
}
