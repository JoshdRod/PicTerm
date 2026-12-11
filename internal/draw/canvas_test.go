package draw

import (
	"strings"
	"testing"
)

func stroke(c *Canvas, pts ...[2]int) {
	for _, p := range pts {
		c.Drag(p[0], p[1], false)
	}
	c.Release()
}

func TestLineBrushGlyphs(t *testing.T) {
	c := New(10, 6)
	c.Brush = BrushLine
	stroke(c, [2]int{0, 0}, [2]int{5, 0}) // horizontal
	stroke(c, [2]int{0, 2}, [2]int{0, 5}) // vertical
	stroke(c, [2]int{9, 1}, [2]int{6, 4}) // up-right diagonal drawn downwards
	got := c.Text()
	want := strings.Join([]string{
		"______",
		"         /",
		"|       /",
		"|      /",
		"|     /",
		"|",
	}, "\n")
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestFineBrushIsContinuous(t *testing.T) {
	c := New(10, 3)
	stroke(c, [2]int{0, 1}, [2]int{9, 1})
	for x := 0; x < 9; x++ {
		if c.At(x, 1).Bits == 0 {
			t.Fatalf("gap at x=%d: %q", x, c.Text())
		}
	}
}

func TestEraseUndoClear(t *testing.T) {
	c := New(5, 1)
	c.Brush = BrushBlock
	c.Color = 196
	stroke(c, [2]int{0, 0}, [2]int{4, 0})
	if c.Text() != "█████" || c.At(2, 0).Color != 196 {
		t.Fatalf("draw: %q", c.Text())
	}
	c.Press(2, 0, true) // right-click erase
	c.Release()
	if c.Text() != "██ ██" {
		t.Fatalf("erase: %q", c.Text())
	}
	c.Clear()
	if c.Text() != "" {
		t.Fatalf("clear: %q", c.Text())
	}
	c.Undo()
	c.Undo()
	if c.Text() != "█████" {
		t.Fatalf("undo: %q", c.Text())
	}
}

func TestResizeKeepsDrawingAndUndo(t *testing.T) {
	c := New(4, 2)
	c.Brush = BrushStamp
	c.Stamp = '@'
	stroke(c, [2]int{0, 0}, [2]int{3, 0})
	c.Resize(2, 3)
	if c.Text() != "@@" {
		t.Fatalf("shrink: %q", c.Text())
	}
	c.Resize(6, 3)
	c.Undo() // snapshot from the 4x2 canvas, before the stroke
	if c.Text() != "" {
		t.Fatalf("undo after resize: %q", c.Text())
	}
}

func TestTyping(t *testing.T) {
	c := New(8, 4)
	c.Brush = BrushBlock
	stroke(c, [2]int{0, 0}, [2]int{7, 0})
	c.StartText(2, 0)
	for _, r := range "hi yo\nok😀!" {
		c.Type(r)
	}
	c.Backspace()
	got := c.Text()
	want := "██hi█yo█\n  ok"
	if got != want {
		t.Fatalf("got\n%q\nwant\n%q", got, want)
	}
	if x, y, ok := c.Cursor(); !ok || x != 4 || y != 1 {
		t.Fatalf("cursor %d,%d %v", x, y, ok)
	}
	c.Undo() // one step undoes the whole typing session
	if c.Text() != "████████" {
		t.Fatalf("undo: %q", c.Text())
	}
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	c := New(20, 6)
	c.Color = 196
	stroke(c, [2]int{3, 1}, [2]int{12, 4}) // fine braille
	c.Brush, c.Color = BrushLine, 33
	stroke(c, [2]int{5, 2}, [2]int{5, 4})
	c.StartText(14, 2)
	for _, r := range "hi!" {
		c.Type(r)
	}

	w, h, data := c.Encode()
	if w != 14 || h != 4 {
		t.Fatalf("expected crop to 14x4, got %dx%d", w, h)
	}
	got, err := Decode(w, h, data)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if want := c.At(x+3, y+1); got.At(x, y) != want {
				t.Fatalf("cell %d,%d = %+v, want %+v", x, y, got.At(x, y), want)
			}
		}
	}

	if w, h, data := New(4, 4).Encode(); w != 0 || h != 0 || data != nil {
		t.Fatalf("expected empty encoding, got %dx%d %q", w, h, data)
	}
}

func TestDecodeRejectsUnsafeData(t *testing.T) {
	cases := map[string][]byte{
		"escape sequence": []byte("\x1b[31mhi"),
		"control char":    []byte("a\x07"),
		"invalid utf8":    {0xff},
		"wide rune":       []byte("😀"),
		"truncated op":    {opColor},
		"row overflow":    []byte("abc"),
		"too many rows":   []byte("a\nb\nc"),
	}
	for name, data := range cases {
		if _, err := Decode(2, 2, data); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}
