package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/JoshdRod/PicTerm/internal/config"
	"github.com/JoshdRod/PicTerm/internal/draw"
	"github.com/JoshdRod/PicTerm/internal/hub"
	"github.com/JoshdRod/PicTerm/internal/tui/drawpad"
)

const maxLocalFeedEntries = 200

// Publisher submits a client payload to the shared in-memory Hub.
type Publisher interface {
	Publish(c *hub.Client, payload hub.Payload) (hub.Message, error)
}

// Params configures a per-session stub Bubble Tea model.
type Params struct {
	Client        *hub.Client
	Publisher     Publisher
	InitialUsers  []string
	Renderer      *lipgloss.Renderer
	Width         int
	Height        int
	MaxTextLength int
	// Canvas limits; zero values fall back to config.Default().
	MaxCanvasWidth  int
	MaxCanvasHeight int
}

type hubEventMsg hub.Event
type hubClosedMsg struct{}

type feedEntry struct {
	timestamp time.Time
	system    bool
	author    string
	text      string
	canvas    *draw.Canvas
}

type styles struct {
	header     lipgloss.Style
	border     lipgloss.Style
	timestamp  lipgloss.Style
	system     lipgloss.Style
	selfAuthor lipgloss.Style
	peerAuthor lipgloss.Style
	statusErr  lipgloss.Style
	inputBox   lipgloss.Style
}

func newStyles(r *lipgloss.Renderer) styles {
	if r == nil {
		r = lipgloss.DefaultRenderer()
	}
	return styles{
		header:     r.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("62")).Padding(0, 1),
		border:     r.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("63")),
		timestamp:  r.NewStyle().Foreground(lipgloss.Color("241")),
		system:     r.NewStyle().Foreground(lipgloss.Color("244")).Italic(true),
		selfAuthor: r.NewStyle().Bold(true).Foreground(lipgloss.Color("86")),
		peerAuthor: r.NewStyle().Bold(true).Foreground(lipgloss.Color("212")),
		statusErr:  r.NewStyle().Foreground(lipgloss.Color("203")).Bold(true),
		inputBox:   r.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("62")).Padding(0, 1),
	}
}

// Model is a minimal Bubble Tea stub client used to verify live Hub broadcasting over SSH.
type Model struct {
	client    *hub.Client
	publisher Publisher
	users     []string
	feed      []feedEntry
	input     textinput.Model
	pad       *drawpad.Model
	drawing   bool // drawpad shown in place of the text input
	renderer  *lipgloss.Renderer
	styles    styles
	width     int
	height    int
	statusErr string

	maxCanvasHeight int
}

// New constructs a new per-session stub TUI model.
func New(p Params) *Model {
	ti := textinput.New()
	ti.Placeholder = "Type a message and press Enter..."
	ti.Prompt = "> "
	ti.Focus()
	if p.MaxTextLength > 0 {
		ti.CharLimit = p.MaxTextLength
	}

	w, h := p.Width, p.Height
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}

	maxCanvasWidth, maxCanvasHeight := p.MaxCanvasWidth, p.MaxCanvasHeight
	if maxCanvasWidth <= 0 {
		maxCanvasWidth = config.Default().MaxCanvasWidth
	}
	if maxCanvasHeight <= 0 {
		maxCanvasHeight = config.Default().MaxCanvasHeight
	}
	pad := drawpad.New(p.Renderer, w, h)
	pad.MaxCanvasWidth = maxCanvasWidth

	users := slices.Clone(p.InitialUsers)
	m := &Model{
		client:          p.Client,
		publisher:       p.Publisher,
		users:           users,
		input:           ti,
		pad:             pad,
		renderer:        p.Renderer,
		styles:          newStyles(p.Renderer),
		width:           w,
		height:          h,
		maxCanvasHeight: maxCanvasHeight,
	}
	m.appendEntry(feedEntry{
		timestamp: time.Now(),
		system:    true,
		text:      fmt.Sprintf("Connected as %s. Live room — messages are not saved.", p.Client.Name),
	})
	m.resizeInput()
	return m
}

// Init starts cursor blinking and listens for live Hub events.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(
		textinput.Blink,
		waitForHubEvent(m.client.Events),
	)
}

// Update handles terminal input, resizes, and live events pushed from the Hub.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.resizeInput()
		return m, nil

	case tea.MouseMsg:
		if m.drawing {
			msg.X -= 2 // pane border + padding
			msg.Y -= m.height - m.padHeight() - 1
			m.pad.Update(msg)
		}
		return m, nil

	case hubClosedMsg:
		return m, tea.Quit

	case hubEventMsg:
		m.handleHubEvent(hub.Event(msg))
		return m, waitForHubEvent(m.client.Events)

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC:
			return m, tea.Quit
		case tea.KeyCtrlD:
			return m, m.setDrawing(!m.drawing)
		}
		if m.drawing {
			return m.updateDrawing(msg)
		}
		switch msg.Type {
		case tea.KeyEsc:
			return m, tea.Quit
		case tea.KeyEnter:
			return m.handleSubmit()
		}
	}

	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	return m, cmd
}

func (m *Model) handleSubmit() (tea.Model, tea.Cmd) {
	raw := strings.TrimSpace(m.input.Value())
	if raw == "" {
		m.input.SetValue("")
		return m, nil
	}

	sent, cmd := m.publish(hub.Payload{Text: raw})
	if sent {
		m.input.SetValue("")
	}
	return m, cmd
}

// updateDrawing routes keys to the drawpad; Enter sends the drawing and Esc
// returns to the text input when the drawpad doesn't use them itself.
func (m *Model) updateDrawing(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.pad.Update(msg) {
		return m, nil
	}
	switch msg.Type {
	case tea.KeyEsc:
		return m, m.setDrawing(false)
	case tea.KeyEnter:
		return m.handleSubmitDrawing()
	}
	return m, nil
}

func (m *Model) handleSubmitDrawing() (tea.Model, tea.Cmd) {
	w, h, data := m.pad.Canvas.Encode()
	if data == nil {
		return m, nil
	}
	sent, cmd := m.publish(hub.Payload{Canvas: &hub.Canvas{Width: w, Height: h, Format: draw.Format, Data: data}})
	if sent {
		m.pad.Canvas.Clear() // undoable, so a sent drawing can be brought back
	}
	return m, cmd
}

// publish submits p to the hub and reports whether it was accepted (or was
// empty and can be discarded).
func (m *Model) publish(p hub.Payload) (bool, tea.Cmd) {
	_, err := m.publisher.Publish(m.client, p)
	switch {
	case err == nil, errors.Is(err, hub.ErrEmptyPayload):
		m.statusErr = ""
		return true, nil
	case errors.Is(err, hub.ErrHubClosed), errors.Is(err, hub.ErrNotJoined):
		return false, tea.Quit
	case errors.Is(err, hub.ErrRateLimited):
		m.statusErr = "Slow down — message rate limit reached."
	case errors.Is(err, hub.ErrCanvasTooLarge):
		m.statusErr = "Drawing is too big to send."
	default:
		m.statusErr = err.Error()
	}
	return false, nil
}

func (m *Model) setDrawing(on bool) tea.Cmd {
	m.drawing = on
	m.statusErr = ""
	if on {
		m.input.Blur()
		m.resizePad()
		return nil
	}
	return m.input.Focus()
}

func (m *Model) handleHubEvent(ev hub.Event) {
	if len(ev.Users) > 0 {
		m.users = slices.Clone(ev.Users)
	}

	switch ev.Kind {
	case hub.EventJoin:
		m.appendEntry(feedEntry{
			timestamp: ev.Timestamp,
			system:    true,
			text:      fmt.Sprintf("* %s joined", ev.User),
		})
	case hub.EventLeave:
		m.appendEntry(feedEntry{
			timestamp: ev.Timestamp,
			system:    true,
			text:      fmt.Sprintf("* %s left", ev.User),
		})
	case hub.EventMessage:
		if ev.Message == nil {
			return
		}
		body := ev.Message.Text
		var canvas *draw.Canvas
		if c := ev.Message.Canvas; c != nil && c.Format == draw.Format {
			canvas, _ = draw.Decode(c.Width, c.Height, c.Data)
		}
		if ev.Message.Canvas != nil && canvas == nil {
			badge := fmt.Sprintf("[canvas %dx%d]", ev.Message.Canvas.Width, ev.Message.Canvas.Height)
			if body != "" {
				body = badge + " " + body
			} else {
				body = badge
			}
		}
		m.appendEntry(feedEntry{
			timestamp: ev.Message.Timestamp,
			author:    ev.Message.Author,
			text:      body,
			canvas:    canvas,
		})
	}
}

func (m *Model) appendEntry(e feedEntry) {
	m.feed = append(m.feed, e)
	if len(m.feed) > maxLocalFeedEntries {
		m.feed = m.feed[len(m.feed)-maxLocalFeedEntries:]
	}
}

func (m *Model) resizeInput() {
	w := m.width - 8
	if w < 10 {
		w = 10
	}
	m.input.Width = w
	m.resizePad()
}

// padHeight returns the drawpad's height in rows: about half the screen,
// capped to the largest canvas the hub accepts (plus the toolbar row).
func (m *Model) padHeight() int {
	return max(min(m.height/2, m.maxCanvasHeight+1), 4)
}

func (m *Model) resizePad() {
	m.pad.SetSize(max(10, m.width-2)-2, m.padHeight())
}

// View renders the header, full-width chat feed, and text input bar.
func (m *Model) View() string {
	width := m.width
	if width < 20 {
		width = 20
	}
	height := m.height
	if height < 8 {
		height = 8
	}

	keys := "Enter: send  Ctrl+D: draw  Esc/Ctrl+C: quit"
	if m.drawing {
		keys = "Enter: send drawing  Esc/Ctrl+D: back to chat"
	}
	headerText := fmt.Sprintf(
		"PicTerm  |  you: %s  |  %d online  |  %s",
		m.client.Name,
		len(m.users),
		keys,
	)
	header := m.styles.header.Width(width).Render(truncateRunes(headerText, max(1, width-2)))

	inputView := m.styles.inputBox.Width(max(10, width-2)).Render(m.input.View())
	if m.drawing {
		inputView = m.styles.inputBox.Width(max(10, width-2)).Render(m.pad.View())
	}
	statusHeight := 0
	statusLine := ""
	if m.statusErr != "" {
		statusHeight = 1
		statusLine = m.styles.statusErr.Render(" ! " + truncateRunes(m.statusErr, max(1, width-4)))
	}

	// Reserve lines for header (1), input box or drawpad, optional status line, and pane borders (2).
	bodyHeight := height - 1 - lipgloss.Height(inputView) - statusHeight
	if bodyHeight < 3 {
		bodyHeight = 3
	}
	innerHeight := max(1, bodyHeight-2)
	feedInnerWidth := max(10, width-4)

	body := m.styles.border.
		Width(width-2).
		Height(innerHeight).
		Padding(0, 1).
		Render(m.renderFeed(feedInnerWidth, innerHeight))

	parts := []string{header, body}
	if statusLine != "" {
		parts = append(parts, statusLine)
	}
	parts = append(parts, inputView)
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func (m *Model) renderFeed(maxWidth, maxLines int) string {
	var lines []string
	for i := len(m.feed) - 1; i >= 0 && len(lines) < maxLines; i-- {
		lines = append(m.renderEntry(m.feed[i], maxWidth), lines...)
	}
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

// renderEntry renders one feed entry; drawings span several lines, indented
// under the timestamp.
func (m *Model) renderEntry(e feedEntry, maxWidth int) []string {
	ts := m.styles.timestamp.Render("[" + e.timestamp.Format("15:04:05") + "]")
	if e.system {
		text := truncateRunes(e.text, max(1, maxWidth-11))
		return []string{ts + " " + m.styles.system.Render(text)}
	}

	authorStyle := m.styles.peerAuthor
	if e.author == m.client.Name {
		authorStyle = m.styles.selfAuthor
	}
	prefixLen := 11 + len([]rune(e.author)) + 2
	text := truncateRunes(e.text, max(1, maxWidth-prefixLen))
	lines := []string{fmt.Sprintf("%s %s: %s", ts, authorStyle.Render(e.author), text)}
	if e.canvas != nil {
		indent := strings.Repeat(" ", 11)
		for _, row := range drawpad.Render(m.renderer, e.canvas, maxWidth-11) {
			lines = append(lines, indent+row)
		}
	}
	return lines
}

func waitForHubEvent(ch <-chan hub.Event) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return hubClosedMsg{}
		}
		return hubEventMsg(ev)
	}
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxLen {
		return s
	}
	if maxLen == 1 {
		return string(runes[:1])
	}
	return string(runes[:maxLen-1]) + "…"
}
