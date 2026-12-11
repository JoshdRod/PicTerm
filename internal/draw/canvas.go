// Package draw is a UI-agnostic terminal drawing canvas: a grid of cells that
// each hold either a character glyph or a 2x4 braille dot pattern, plus the
// brushes and stroke logic that paint them.
package draw

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

// Printable reports whether r can be placed in a single cell: a visible,
// non-control character exactly one column wide (no emoji, CJK, etc).
func Printable(r rune) bool {
	return r != ' ' && unicode.IsPrint(r) && runewidth.RuneWidth(r) == 1
}

// Brush selects how strokes are painted.
type Brush int

const (
	BrushFine  Brush = iota // braille dots, 2x4 per cell
	BrushLine               // direction-aware ASCII: _ | / \
	BrushDots               // . and :
	BrushBlock              // solid █
	BrushStamp              // any character (Canvas.Stamp)
	BrushCount
)

func (b Brush) String() string {
	return [...]string{"fine", "line", "dots", "block", "stamp"}[b]
}

const (
	MaxSize   = 5
	undoDepth = 100
)

// Cell is one terminal cell. Color is a 256-colour palette index.
type Cell struct {
	Ch    rune  // glyph from a character brush (0 = none)
	Bits  uint8 // braille dots from the fine brush
	Color uint8
}

// Rune returns what the cell displays (space when empty).
func (c Cell) Rune() rune {
	switch {
	case c.Ch != 0:
		return c.Ch
	case c.Bits != 0:
		return 0x2800 + rune(c.Bits)
	}
	return ' '
}

// Empty reports whether nothing is drawn in the cell.
func (c Cell) Empty() bool { return c.Ch == 0 && c.Bits == 0 }

// Canvas holds the drawing plus the current tool settings.
type Canvas struct {
	Brush  Brush
	Color  uint8
	Size   int  // brush radius 1..MaxSize
	Eraser bool // erase instead of paint
	Stamp  rune // glyph for BrushStamp

	w, h    int
	cells   []Cell
	undo    [][]Cell
	undoW   []int
	drawing bool
	lastX   int // last stroke point in braille pixel coords
	lastY   int

	typing bool // text cursor active
	curX   int
	curY   int
	curCol int // column Enter returns to
}

// New returns an empty w x h canvas with sensible default tools.
func New(w, h int) *Canvas {
	c := &Canvas{Color: 15, Size: 1, Stamp: '*'}
	c.Resize(w, h)
	return c
}

func (c *Canvas) Width() int  { return c.w }
func (c *Canvas) Height() int { return c.h }

// At returns the cell at (x, y), or an empty cell when out of bounds.
func (c *Canvas) At(x, y int) Cell {
	if !c.inside(x, y) {
		return Cell{}
	}
	return c.cells[y*c.w+x]
}

// Resize changes the canvas size, keeping the top-left of the drawing.
func (c *Canvas) Resize(w, h int) {
	w, h = max(w, 1), max(h, 1)
	c.cells = reshape(c.cells, c.w, w, h)
	c.w, c.h = w, h
}

func reshape(src []Cell, srcW, w, h int) []Cell {
	dst := make([]Cell, w*h)
	if srcW > 0 {
		for y := 0; y < h && y*srcW < len(src); y++ {
			copy(dst[y*w:y*w+w], src[y*srcW:min(y*srcW+srcW, len(src))])
		}
	}
	return dst
}

// Press starts a stroke at cell (x, y). erase forces erasing for this stroke
// (e.g. a right-click) regardless of the Eraser setting.
func (c *Canvas) Press(x, y int, erase bool) {
	c.pushUndo()
	c.drawing = true
	c.lastX, c.lastY = c.toPixel(x, y)
	c.stamp(c.lastX, c.lastY, 0, 0, erase || c.Eraser)
}

// Drag continues the current stroke to cell (x, y), filling the gap with a
// line. It starts a new stroke if none is in progress.
func (c *Canvas) Drag(x, y int, erase bool) {
	if !c.drawing {
		c.Press(x, y, erase)
		return
	}
	px, py := c.toPixel(x, y)
	c.line(c.lastX, c.lastY, px, py, erase || c.Eraser)
	c.lastX, c.lastY = px, py
}

// Release ends the current stroke.
func (c *Canvas) Release() { c.drawing = false }

// Drawing reports whether a stroke is in progress.
func (c *Canvas) Drawing() bool { return c.drawing }

// Clear wipes the canvas (undoable).
func (c *Canvas) Clear() {
	c.pushUndo()
	clear(c.cells)
}

// Undo reverts the last stroke or clear. It reports whether anything changed.
func (c *Canvas) Undo() bool {
	n := len(c.undo)
	if n == 0 {
		return false
	}
	c.cells = reshape(c.undo[n-1], c.undoW[n-1], c.w, c.h)
	c.undo, c.undoW = c.undo[:n-1], c.undoW[:n-1]
	return true
}

// Text renders the drawing as plain text lines (no colour), trailing
// whitespace and blank trailing lines trimmed.
func (c *Canvas) Text() string {
	var b strings.Builder
	for y := 0; y < c.h; y++ {
		row := make([]rune, c.w)
		for x := range row {
			row[x] = c.At(x, y).Rune()
		}
		b.WriteString(strings.TrimRight(string(row), " "))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// StartText places a text cursor at cell (x, y). Typing until StopText is
// undone as one step per placement.
func (c *Canvas) StartText(x, y int) {
	c.pushUndo()
	c.typing = true
	c.curX, c.curY = clamp(x, 0, c.w-1), clamp(y, 0, c.h-1)
	c.curCol = c.curX
}

// StopText removes the text cursor.
func (c *Canvas) StopText() { c.typing = false }

// Cursor returns the text cursor position and whether one is active.
func (c *Canvas) Cursor() (x, y int, ok bool) {
	if c.typing {
		x, y = clamp(c.curX, 0, c.w-1), clamp(c.curY, 0, c.h-1)
	}
	return x, y, c.typing
}

// Type writes r at the cursor in the current colour and advances, wrapping
// back to the starting column. Spaces advance without erasing the drawing
// underneath; '\n' starts a new line. Unprintable runes are ignored.
func (c *Canvas) Type(r rune) {
	if !c.typing {
		return
	}
	switch {
	case r == '\n' || r == '\r':
		c.Newline()
		return
	case r == ' ' || r == '\t':
	case Printable(r):
		x, y, _ := c.Cursor()
		c.cells[y*c.w+x] = Cell{Ch: r, Color: c.Color}
	default:
		return
	}
	if c.curX++; c.curX >= c.w {
		c.Newline()
	}
}

// Newline moves the cursor to the starting column of the next line.
func (c *Canvas) Newline() {
	c.curX = c.curCol
	c.curY = min(c.curY+1, c.h-1)
}

// Backspace moves the cursor back one cell and clears it.
func (c *Canvas) Backspace() {
	if !c.typing {
		return
	}
	x, y, _ := c.Cursor()
	switch {
	case x > 0:
		x--
	case y > 0:
		x, y = c.w-1, y-1
	default:
		return
	}
	c.curX, c.curY = x, y
	c.cells[y*c.w+x] = Cell{}
}

// MoveCursor shifts the text cursor by (dx, dy) cells.
func (c *Canvas) MoveCursor(dx, dy int) {
	c.curX = clamp(c.curX+dx, 0, c.w-1)
	c.curY = clamp(c.curY+dy, 0, c.h-1)
	if dy != 0 {
		c.curCol = c.curX
	}
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

func (c *Canvas) pushUndo() {
	c.undo = append(c.undo, append([]Cell(nil), c.cells...))
	c.undoW = append(c.undoW, c.w)
	if len(c.undo) > undoDepth {
		c.undo, c.undoW = c.undo[1:], c.undoW[1:]
	}
}

func (c *Canvas) inside(x, y int) bool { return x >= 0 && y >= 0 && x < c.w && y < c.h }

// Terminals report mouse position per cell; aim at the cell's centre in
// braille pixel space (2 wide x 4 tall per cell).
func (c *Canvas) toPixel(x, y int) (int, int) { return x * 2, y*4 + 2 }

// braille dot bit for sub-cell position [dy 0..3][dx 0..1]
var brailleBit = [4][2]uint8{{0x01, 0x08}, {0x02, 0x10}, {0x04, 0x20}, {0x40, 0x80}}

func (c *Canvas) setPixel(px, py int, erase bool) {
	if px < 0 || py < 0 || !c.inside(px/2, py/4) {
		return
	}
	cell := &c.cells[(py/4)*c.w+px/2]
	bit := brailleBit[py%4][px%2]
	if erase {
		cell.Bits &^= bit
		return
	}
	*cell = Cell{Bits: cell.Bits | bit, Color: c.Color}
}

func (c *Canvas) setCell(x, y int, ch rune, erase bool) {
	if !c.inside(x, y) {
		return
	}
	if erase {
		c.cells[y*c.w+x] = Cell{}
		return
	}
	c.cells[y*c.w+x] = Cell{Ch: ch, Color: c.Color}
}

// stamp paints the brush at braille pixel (px, py); (dx, dy) is the stroke direction.
func (c *Canvas) stamp(px, py, dx, dy int, erase bool) {
	r := max(c.Size, 1) - 1
	if c.Brush == BrushFine && !erase {
		for oy := -r; oy <= r; oy++ {
			for ox := -r; ox <= r; ox++ {
				if ox*ox+oy*oy <= r*r+r {
					c.setPixel(px+ox, py+oy, false)
				}
			}
		}
		return
	}
	ch := c.glyph(dx, dy)
	for oy := -r; oy <= r; oy++ {
		for ox := -r; ox <= r; ox++ {
			c.setCell(px/2+ox, py/4+oy, ch, erase)
		}
	}
}

func (c *Canvas) glyph(dx, dy int) rune {
	// compare movement in cell units (pixels are 2 wide x 4 tall per cell)
	fx, fy := abs(float64(dx)/2), abs(float64(dy)/4)
	switch c.Brush {
	case BrushStamp:
		if Printable(c.Stamp) {
			return c.Stamp
		}
	case BrushDots:
		if fy > fx {
			return ':'
		}
		return '.'
	case BrushLine:
		switch {
		case fx == 0 && fy == 0:
			return '.'
		case fy < fx*0.4:
			return '_'
		case fx < fy*0.4:
			return '|'
		case (dx > 0) != (dy > 0):
			return '/'
		default:
			return '\\'
		}
	}
	return '█'
}

func (c *Canvas) line(x0, y0, x1, y1 int, erase bool) {
	dx, dy := x1-x0, y1-y0
	if c.Brush != BrushFine || erase {
		// character brushes walk whole cells so diagonals don't double up
		walk(x0/2, y0/4, x1/2, y1/4, func(x, y int) { c.stamp(x*2, y*4+y0%4, dx, dy, erase) })
		return
	}
	walk(x0, y0, x1, y1, func(x, y int) { c.stamp(x, y, dx, dy, erase) })
}

// walk visits every point of a Bresenham line from (x0,y0) to (x1,y1).
func walk(x0, y0, x1, y1 int, visit func(x, y int)) {
	adx, ady := absi(x1-x0), absi(y1-y0)
	sx, sy := sign(x1-x0), sign(y1-y0)
	err := adx - ady
	for {
		visit(x0, y0)
		if x0 == x1 && y0 == y1 {
			return
		}
		e2 := 2 * err
		if e2 > -ady {
			err -= ady
			x0 += sx
		}
		if e2 < adx {
			err += adx
			y0 += sy
		}
	}
}

func abs(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}

func absi(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func sign(v int) int {
	switch {
	case v > 0:
		return 1
	case v < 0:
		return -1
	}
	return 0
}

// Format tags canvases produced by Encode (for hub.Canvas.Format).
const Format = "picterm-cells"

// Encoding: rows of UTF-8 glyphs, one rune per cell, with control bytes
// (never valid glyphs) as opcodes. Colour persists until changed.
const (
	opColor = 0x01 // next byte: palette colour of the following glyphs
	opSkip  = 0x02 // next byte: number of empty cells to skip
	opRow   = '\n' // end of row
)

// ErrMalformed is returned by Decode for data that is not a valid encoding.
var ErrMalformed = errors.New("malformed canvas data")

// Encode serialises the drawing cropped to its bounding box. It returns
// zero values when nothing is drawn.
func (c *Canvas) Encode() (w, h int, data []byte) {
	x0, y0, x1, y1 := c.w, c.h, -1, -1
	for y := 0; y < c.h; y++ {
		for x := 0; x < c.w; x++ {
			if !c.At(x, y).Empty() {
				x0, y0, x1, y1 = min(x0, x), min(y0, y), max(x1, x), max(y1, y)
			}
		}
	}
	if x1 < 0 {
		return 0, 0, nil
	}

	color := -1
	for y := y0; y <= y1; y++ {
		skip := 0
		for x := x0; x <= x1; x++ {
			cell := c.At(x, y)
			if cell.Empty() {
				skip++
				continue
			}
			for skip > 0 {
				n := min(skip, 255)
				data = append(data, opSkip, byte(n))
				skip -= n
			}
			if int(cell.Color) != color {
				color = int(cell.Color)
				data = append(data, opColor, cell.Color)
			}
			data = utf8.AppendRune(data, cell.Rune())
		}
		data = append(data, opRow)
	}
	return x1 - x0 + 1, y1 - y0 + 1, data
}

// Decode parses data produced by Encode into a w x h canvas. Only
// printable single-width glyphs are accepted, so decoded canvases are safe
// to write to a terminal.
func Decode(w, h int, data []byte) (*Canvas, error) {
	if w <= 0 || h <= 0 || w*h > 1<<16 {
		return nil, ErrMalformed
	}
	c := New(w, h)
	x, y := 0, 0
	color := uint8(15)
	for i := 0; i < len(data); {
		switch b := data[i]; b {
		case opRow:
			x, y = 0, y+1
			i++
			continue
		case opColor, opSkip:
			if i+1 >= len(data) {
				return nil, ErrMalformed
			}
			if b == opColor {
				color = data[i+1]
			} else {
				x += int(data[i+1])
			}
			i += 2
			continue
		}

		r, size := utf8.DecodeRune(data[i:])
		i += size
		if x >= w || y >= h {
			return nil, ErrMalformed
		}
		switch {
		case r >= 0x2800 && r <= 0x28ff:
			c.cells[y*w+x] = Cell{Bits: uint8(r - 0x2800), Color: color}
		case r != utf8.RuneError && Printable(r):
			c.cells[y*w+x] = Cell{Ch: r, Color: color}
		default:
			return nil, ErrMalformed
		}
		x++
	}
	if y > h {
		return nil, ErrMalformed
	}
	return c, nil
}
