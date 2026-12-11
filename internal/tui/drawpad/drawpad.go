// Package drawpad is a Bubble Tea component for drawing on a draw.Canvas with
// the mouse (or a pen that acts as one): a canvas area, a one-line toolbar
// and a pop-up picker for all 256 terminal colours.
//
// The host embeds it, forwards key and mouse messages to Update (mouse
// coordinates relative to the drawpad's top-left corner), and handles any key
// Update reports as unhandled (quit, send, save, ...). The host program must
// enable mouse reporting, e.g. tea.WithMouseCellMotion().
package drawpad

import (
	"fmt"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/JoshdRod/PicTerm/internal/draw"
)

// Key bindings. Number keys pick the 8 bright colours; shifted number keys
// (US and UK layouts) pick the 8 dim ones.
const (
	brightKeys = "12345678"
	dimKeys    = "!@#$%^&*"
	dimKeysUK  = "!\"£$%^&*"
)

var brushKeys = map[string]draw.Brush{
	"f": draw.BrushFine, "l": draw.BrushLine, "d": draw.BrushDots, "b": draw.BrushBlock,
}

var brushLabels = [...]string{"f:fine ⣿", "l:line _/", "d:dots .:", "b:block █", "t:stamp"}

// Model is the drawpad component.
type Model struct {
	Canvas *draw.Canvas
	// Hint is extra text shown at the end of the toolbar (e.g. host key hints).
	Hint string
	// MaxCanvasWidth caps the drawable width (0 = full width); applied on SetSize.
	MaxCanvasWidth int

	width, height int
	picking       bool // colour picker open
	askStamp      bool // next typed character becomes the stamp glyph
	texting       bool // typing onto the canvas
	msg           string
	prevDown      bool
	clickX        int // last left-click on the canvas, where typing starts
	clickY        int

	hits     []hit
	swatches []swatch
	buf      screen
	style    func(attr) lipgloss.Style
}

type hit struct {
	x0, x1 int
	action func()
}

type swatch struct {
	x, y, w int
	color   uint8
}

// New returns a drawpad of the given total size (the toolbar takes the last
// row). r may be nil to use the default renderer; over SSH pass the
// session's renderer so colours match the client terminal.
func New(r *lipgloss.Renderer, width, height int) *Model {
	m := &Model{style: styler(r)}
	m.Canvas = draw.New(1, 1)
	m.SetSize(width, height)
	return m
}

// SetSize resizes the drawpad, keeping the drawing.
func (m *Model) SetSize(width, height int) {
	m.width, m.height = max(width, 1), max(height, 2)
	w := m.width
	if m.MaxCanvasWidth > 0 {
		w = min(w, m.MaxCanvasWidth)
	}
	m.Canvas.Resize(w, m.height-1)
}

// Picking reports whether the colour picker is open.
func (m *Model) Picking() bool { return m.picking }

// Update handles a message and reports whether the drawpad consumed it.
func (m *Model) Update(msg tea.Msg) (handled bool) {
	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.handleKey(msg)
	case tea.MouseMsg:
		m.handleMouse(tea.MouseEvent(msg))
		return true
	}
	return false
}

func (m *Model) handleKey(k tea.KeyMsg) bool {
	c := m.Canvas
	key := k.String()

	if m.askStamp {
		m.askStamp = false
		m.msg = ""
		if r := k.Runes; k.Type == tea.KeyRunes && len(r) == 1 && draw.Printable(r[0]) {
			c.Stamp, c.Brush, c.Eraser = r[0], draw.BrushStamp, false
			m.msg = fmt.Sprintf("stamp = %c", r[0])
		}
		return true
	}

	if m.picking {
		switch key {
		case "left", "up", "shift+tab":
			c.Color--
		case "right", "down", "tab":
			c.Color++
		default:
			m.picking = false
		}
		return true
	}

	if m.texting {
		switch k.Type {
		case tea.KeyEsc:
			m.stopText()
		case tea.KeyEnter:
			c.Newline()
		case tea.KeyBackspace:
			c.Backspace()
		case tea.KeySpace:
			c.Type(' ')
		case tea.KeyRunes:
			for _, r := range k.Runes {
				c.Type(r)
			}
		case tea.KeyLeft:
			c.MoveCursor(-1, 0)
		case tea.KeyRight:
			c.MoveCursor(1, 0)
		case tea.KeyUp:
			c.MoveCursor(0, -1)
		case tea.KeyDown:
			c.MoveCursor(0, 1)
		case tea.KeyTab:
			c.Color++
		case tea.KeyShiftTab:
			c.Color--
		case tea.KeyCtrlZ:
			c.Undo()
		default:
			return false // e.g. ctrl+c: leave to the host
		}
		return true
	}

	m.msg = ""
	if i := strings.Index(brightKeys, key); i >= 0 && len(key) == 1 {
		m.setColor(uint8(8 + i))
		return true
	}
	for _, keys := range []string{dimKeys, dimKeysUK} {
		for i, r := range []rune(keys) {
			if key == string(r) {
				m.setColor(uint8(i))
				return true
			}
		}
	}
	if b, ok := brushKeys[key]; ok {
		c.Brush, c.Eraser = b, false
		return true
	}

	switch key {
	case "i":
		m.startText()
	case "t":
		m.askStamp = true
		m.msg = "type a character to stamp…"
	case "e":
		c.Eraser = !c.Eraser
	case "p":
		m.picking = true
	case "tab":
		c.Color++
	case "shift+tab":
		c.Color--
	case "u", "ctrl+z":
		c.Undo()
	case "c":
		c.Clear()
	case "[", "-":
		c.Size = max(c.Size-1, 1)
	case "]", "+", "=":
		c.Size = min(c.Size+1, draw.MaxSize)
	default:
		return false
	}
	return true
}

// Typing reports whether keystrokes are being typed onto the canvas.
func (m *Model) Typing() bool { return m.texting }

func (m *Model) startText() {
	m.texting = true
	m.Canvas.StartText(m.clickX, m.clickY)
	m.msg = "typing: click to move, esc to stop"
}

func (m *Model) stopText() {
	m.texting = false
	m.Canvas.StopText()
	m.msg = ""
}

func (m *Model) setColor(i uint8) {
	m.Canvas.Color = i
	m.Canvas.Eraser = false
}

func (m *Model) handleMouse(ev tea.MouseEvent) {
	c := m.Canvas
	leftDown := ev.Button == tea.MouseButtonLeft && ev.Action != tea.MouseActionRelease
	pressed := leftDown && !m.prevDown
	m.prevDown = leftDown

	if m.picking {
		if pressed {
			for _, sw := range m.swatches {
				if ev.Y == sw.y && ev.X >= sw.x && ev.X < sw.x+sw.w {
					m.setColor(sw.color)
					break
				}
			}
			m.picking = false
		}
		return
	}

	if ev.Y >= c.Height() { // toolbar
		if pressed && !c.Drawing() {
			for _, h := range m.hits {
				if ev.X >= h.x0 && ev.X < h.x1 {
					h.action()
					break
				}
			}
		}
		c.Release()
		return
	}

	if pressed {
		m.clickX, m.clickY = ev.X, ev.Y
	}
	if m.texting && ev.Button == tea.MouseButtonLeft {
		if pressed {
			c.StartText(ev.X, ev.Y)
		}
		return
	}

	down := ev.Action != tea.MouseActionRelease &&
		(ev.Button == tea.MouseButtonLeft || ev.Button == tea.MouseButtonRight)
	if !down {
		c.Release()
		return
	}
	c.Drag(ev.X, ev.Y, ev.Button == tea.MouseButtonRight)
}

// View renders the canvas, toolbar and (if open) colour picker.
func (m *Model) View() string {
	m.buf.reset(m.width, m.height)
	c := m.Canvas
	m.buf.paint(c)
	if x, y, ok := c.Cursor(); ok {
		m.buf.set(x, y, c.At(x, y).Rune(), attr{fg: markFor(int(c.Color)), bg: int16(c.Color)})
	}
	m.drawToolbar()
	if m.picking {
		m.drawPicker()
	}
	return m.buf.render(m.style)
}

const (
	barBg = 236
	barFg = 252
)

func (m *Model) drawToolbar() {
	c := m.Canvas
	y := c.Height()
	bar := attr{fg: barFg, bg: barBg}
	for x := 0; x < m.width; x++ {
		m.buf.set(x, y, ' ', bar)
	}
	m.hits = m.hits[:0]
	x := 0
	put := func(text string, a attr, action func()) {
		x0 := x
		for _, r := range text {
			m.buf.set(x, y, r, a)
			x++
		}
		if action != nil {
			m.hits = append(m.hits, hit{x0, x, action})
		}
	}
	on := func(b bool) attr {
		if b {
			return attr{fg: barBg, bg: barFg}
		}
		return bar
	}

	for b := draw.Brush(0); b < draw.BrushCount; b++ {
		label := brushLabels[b]
		if b == draw.BrushStamp {
			label += " " + string(c.Stamp)
		}
		put(" "+label+" ", on(b == c.Brush && !c.Eraser && !m.texting), func() {
			c.Brush, c.Eraser = b, false
			m.stopText()
		})
	}
	put(" i:text ", on(m.texting), func() {
		if m.texting {
			m.stopText()
		} else {
			m.startText()
		}
	})
	put(" ", bar, nil)
	swatches := func(from int) {
		for i := from; i < from+8; i++ {
			glyph := "●"
			if int(c.Color) == i {
				glyph = "◉"
			}
			put(glyph, attr{fg: int16(i), bg: barBg}, func() { m.setColor(uint8(i)) })
		}
	}
	put("1-8 ", bar, nil)
	swatches(8)
	put(" ⇧ ", bar, nil)
	swatches(0)
	put(" ", bar, nil)
	put("██", attr{fg: int16(c.Color), bg: barBg}, func() { m.picking = true })
	put(fmt.Sprintf(" p:%3d▾ ", c.Color), bar, func() { m.picking = true })
	put(" e:eraser ", on(c.Eraser && !m.texting), func() { c.Eraser = !c.Eraser; m.stopText() })
	put(fmt.Sprintf(" [%d] ", c.Size), bar, func() { c.Size = c.Size%draw.MaxSize + 1 })
	put(" u:undo ", bar, func() { c.Undo() })
	put(" c:clear ", bar, c.Clear)
	if m.Hint != "" {
		put(" "+m.Hint+" ", bar, nil)
	}
	if m.msg != "" {
		put(" "+m.msg, attr{fg: 120, bg: barBg}, nil)
	}
}

// drawPicker shows all 256 terminal colours: the 16 system colours, the
// 6x6x6 colour cube and the 24-step grey ramp.
func (m *Model) drawPicker() {
	c := m.Canvas
	sw := 2
	if m.width < 36*2+4 {
		sw = 1
	}
	boxW, boxH := 36*sw+4, 14
	x0, y0 := max((m.width-boxW)/2, 0), max((c.Height()-boxH)/2, 0)
	frame := attr{fg: 15, bg: 0}
	for y := y0; y < y0+boxH; y++ {
		for x := x0; x < x0+boxW; x++ {
			m.buf.set(x, y, ' ', frame)
		}
	}
	m.buf.text(x0+2, y0, fmt.Sprintf(" colour %d — click to pick ", c.Color), attr{fg: 15, bg: 0, bold: true})

	m.swatches = m.swatches[:0]
	put := func(x, y, w, col int) {
		for i := 0; i < w; i++ {
			m.buf.set(x+i, y, '█', attr{fg: int16(col), bg: 0})
		}
		if col == int(c.Color) {
			m.buf.set(x, y, '◆', attr{fg: markFor(col), bg: int16(col)})
		}
		m.swatches = append(m.swatches, swatch{x, y, w, uint8(col)})
	}
	ix, iy := x0+2, y0+2
	for col := 0; col < 16; col++ {
		put(ix+col*(36*sw/16), iy, 36*sw/16, col)
	}
	for g := 0; g < 6; g++ { // cube: rows = green, columns = red block x blue
		for r := 0; r < 6; r++ {
			for b := 0; b < 6; b++ {
				put(ix+(r*6+b)*sw, iy+2+g, sw, 16+r*36+g*6+b)
			}
		}
	}
	gw := 36 * sw / 24
	for i := 0; i < 24; i++ {
		put(ix+i*gw, iy+9, gw, 232+i)
	}
	m.buf.text(ix, iy+11, "arrows/tab: step   any other key: close", attr{fg: 244, bg: 0})
}

// markFor picks a marker colour that stays visible on swatch col.
func markFor(col int) int16 {
	light := col == 7 || col == 15 || col >= 248 ||
		(col >= 16 && col < 232 && ((col-16)/6)%6 >= 4)
	if light {
		return 0
	}
	return 15
}

// Render draws c as styled lines, cropped to at most maxWidth columns.
// r may be nil to use the default renderer.
func Render(r *lipgloss.Renderer, c *draw.Canvas, maxWidth int) []string {
	var s screen
	s.reset(max(min(c.Width(), maxWidth), 0), c.Height())
	s.paint(c)
	return strings.Split(s.render(styler(r)), "\n")
}

// styler returns a cached lookup from attr to lipgloss style for r.
func styler(r *lipgloss.Renderer) func(attr) lipgloss.Style {
	if r == nil {
		r = lipgloss.DefaultRenderer()
	}
	cache := map[attr]lipgloss.Style{}
	return func(a attr) lipgloss.Style {
		if s, ok := cache[a]; ok {
			return s
		}
		s := r.NewStyle().Bold(a.bold)
		if a.fg >= 0 {
			s = s.Foreground(lipgloss.Color(strconv.Itoa(int(a.fg))))
		}
		if a.bg >= 0 {
			s = s.Background(lipgloss.Color(strconv.Itoa(int(a.bg))))
		}
		cache[a] = s
		return s
	}
}

// attr is a cell's styling; -1 means terminal default colour.
type attr struct {
	fg, bg int16
	bold   bool
}

var plain = attr{fg: -1, bg: -1}

// screen is a small cell buffer rendered as runs of identically styled text.
type screen struct {
	w, h  int
	runes []rune
	attrs []attr
}

func (s *screen) reset(w, h int) {
	s.w, s.h = w, h
	if cap(s.runes) < w*h {
		s.runes, s.attrs = make([]rune, w*h), make([]attr, w*h)
	}
	s.runes, s.attrs = s.runes[:w*h], s.attrs[:w*h]
	for i := range s.runes {
		s.runes[i], s.attrs[i] = ' ', plain
	}
}

func (s *screen) set(x, y int, r rune, a attr) {
	if x >= 0 && y >= 0 && x < s.w && y < s.h {
		s.runes[y*s.w+x], s.attrs[y*s.w+x] = r, a
	}
}

func (s *screen) paint(c *draw.Canvas) {
	for y := 0; y < min(c.Height(), s.h); y++ {
		for x := 0; x < min(c.Width(), s.w); x++ {
			if cell := c.At(x, y); !cell.Empty() {
				s.set(x, y, cell.Rune(), attr{fg: int16(cell.Color), bg: -1})
			}
		}
	}
}

func (s *screen) text(x, y int, t string, a attr) {
	for _, r := range t {
		s.set(x, y, r, a)
		x++
	}
}

func (s *screen) render(style func(attr) lipgloss.Style) string {
	var b strings.Builder
	for y := 0; y < s.h; y++ {
		if y > 0 {
			b.WriteByte('\n')
		}
		row := y * s.w
		for x := 0; x < s.w; {
			a := s.attrs[row+x]
			end := x + 1
			for end < s.w && s.attrs[row+end] == a {
				end++
			}
			run := string(s.runes[row+x : row+end])
			if a == plain {
				b.WriteString(run)
			} else {
				b.WriteString(style(a).Render(run))
			}
			x = end
		}
	}
	return b.String()
}
