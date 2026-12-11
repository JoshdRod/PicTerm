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

	"github.com/JoshdRod/PicTerm/internal/hub"
)

const (
	maxLocalFeedEntries = 200
	sidebarWidth        = 22
	minSplitWidth       = 56
)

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
}

type hubEventMsg hub.Event
type hubClosedMsg struct{}

type feedEntry struct {
	timestamp time.Time
	system    bool
	author    string
	text      string
}

type styles struct {
	header      lipgloss.Style
	headerBadge lipgloss.Style
	border      lipgloss.Style
	timestamp   lipgloss.Style
	system      lipgloss.Style
	selfAuthor  lipgloss.Style
	peerAuthor  lipgloss.Style
	sidebarHead lipgloss.Style
	selfUser    lipgloss.Style
	peerUser    lipgloss.Style
	statusErr   lipgloss.Style
	inputBox    lipgloss.Style
	muted       lipgloss.Style
}

func newStyles(r *lipgloss.Renderer) styles {
	if r == nil {
		r = lipgloss.DefaultRenderer()
	}
	return styles{
		header:      r.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("62")).Padding(0, 1),
		headerBadge: r.NewStyle().Foreground(lipgloss.Color("229")).Background(lipgloss.Color("62")),
		border:      r.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("63")),
		timestamp:   r.NewStyle().Foreground(lipgloss.Color("241")),
		system:      r.NewStyle().Foreground(lipgloss.Color("244")).Italic(true),
		selfAuthor:  r.NewStyle().Bold(true).Foreground(lipgloss.Color("86")),
		peerAuthor:  r.NewStyle().Bold(true).Foreground(lipgloss.Color("212")),
		sidebarHead: r.NewStyle().Bold(true).Foreground(lipgloss.Color("111")).Underline(true),
		selfUser:    r.NewStyle().Bold(true).Foreground(lipgloss.Color("86")),
		peerUser:    r.NewStyle().Foreground(lipgloss.Color("252")),
		statusErr:   r.NewStyle().Foreground(lipgloss.Color("203")).Bold(true),
		inputBox:    r.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("62")).Padding(0, 1),
		muted:       r.NewStyle().Foreground(lipgloss.Color("242")),
	}
}

// Model is a minimal Bubble Tea stub client used to verify live Hub broadcasting over SSH.
type Model struct {
	client    *hub.Client
	publisher Publisher
	users     []string
	feed      []feedEntry
	input     textinput.Model
	styles    styles
	width     int
	height    int
	statusErr string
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

	users := slices.Clone(p.InitialUsers)
	m := &Model{
		client:    p.Client,
		publisher: p.Publisher,
		users:     users,
		input:     ti,
		styles:    newStyles(p.Renderer),
		width:     w,
		height:    h,
	}
	m.appendEntry(feedEntry{
		timestamp: time.Now(),
		system:    true,
		text:      fmt.Sprintf("Connected as %s. Live room — messages are not saved.", p.Client.Name()),
	})
	m.resizeInput()
	return m
}

// Init starts cursor blinking and listens for live Hub events.
func (m *Model) Init() tea.Cmd {
	return tea.Batch(
		textinput.Blink,
		waitForHubEvent(m.client.Events()),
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

	case hubClosedMsg:
		return m, tea.Quit

	case hubEventMsg:
		m.handleHubEvent(hub.Event(msg))
		return m, waitForHubEvent(m.client.Events())

	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyCtrlC, tea.KeyEsc:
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

	_, err := m.publisher.Publish(m.client, hub.Payload{Text: raw})
	if err != nil {
		switch {
		case errors.Is(err, hub.ErrHubClosed), errors.Is(err, hub.ErrNotJoined):
			return m, tea.Quit
		case errors.Is(err, hub.ErrRateLimited):
			m.statusErr = "Slow down — message rate limit reached."
		case errors.Is(err, hub.ErrEmptyPayload):
			m.input.SetValue("")
			m.statusErr = ""
		default:
			m.statusErr = err.Error()
		}
		return m, nil
	}

	m.input.SetValue("")
	m.statusErr = ""
	return m, nil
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
		if ev.Message.Canvas != nil {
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
}

// View renders the header, live message feed, online users list, and text input bar.
func (m *Model) View() string {
	width := m.width
	if width < 20 {
		width = 20
	}
	height := m.height
	if height < 8 {
		height = 8
	}

	headerText := fmt.Sprintf(
		"PicTerm  |  you: %s  |  %d online  |  Enter: send  Esc/Ctrl+C: quit",
		m.client.Name(),
		len(m.users),
	)
	header := m.styles.header.Width(width).Render(truncateRunes(headerText, max(1, width-2)))

	inputView := m.styles.inputBox.Width(max(10, width-2)).Render(m.input.View())
	statusHeight := 0
	statusLine := ""
	if m.statusErr != "" {
		statusHeight = 1
		statusLine = m.styles.statusErr.Render(" ! " + truncateRunes(m.statusErr, max(1, width-4)))
	}

	// Reserve lines for header (1), input box (3), optional status line, and pane borders (2).
	bodyHeight := height - 1 - 3 - statusHeight
	if bodyHeight < 3 {
		bodyHeight = 3
	}
	innerHeight := max(1, bodyHeight-2)

	var body string
	if width >= minSplitWidth {
		feedOuterWidth := width - sidebarWidth
		feedInnerWidth := max(10, feedOuterWidth-4)
		sideInnerWidth := max(8, sidebarWidth-4)

		feedPane := m.styles.border.
			Width(feedOuterWidth-2).
			Height(innerHeight).
			Padding(0, 1).
			Render(m.renderFeed(feedInnerWidth, innerHeight))

		sidePane := m.styles.border.
			Width(sidebarWidth-2).
			Height(innerHeight).
			Padding(0, 1).
			Render(m.renderUsers(sideInnerWidth, innerHeight))

		body = lipgloss.JoinHorizontal(lipgloss.Top, feedPane, sidePane)
	} else {
		feedInnerWidth := max(10, width-4)
		body = m.styles.border.
			Width(width-2).
			Height(innerHeight).
			Padding(0, 1).
			Render(m.renderFeed(feedInnerWidth, innerHeight))
	}

	parts := []string{header, body}
	if statusLine != "" {
		parts = append(parts, statusLine)
	}
	parts = append(parts, inputView)
	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

func (m *Model) renderFeed(maxWidth, maxLines int) string {
	start := 0
	if len(m.feed) > maxLines {
		start = len(m.feed) - maxLines
	}

	lines := make([]string, 0, maxLines)
	for _, e := range m.feed[start:] {
		ts := m.styles.timestamp.Render("[" + e.timestamp.Format("15:04:05") + "]")
		if e.system {
			text := truncateRunes(e.text, max(1, maxWidth-11))
			lines = append(lines, ts+" "+m.styles.system.Render(text))
			continue
		}

		authorStyle := m.styles.peerAuthor
		if e.author == m.client.Name() {
			authorStyle = m.styles.selfAuthor
		}
		prefixLen := 11 + len([]rune(e.author)) + 2
		text := truncateRunes(e.text, max(1, maxWidth-prefixLen))
		lines = append(lines, fmt.Sprintf("%s %s: %s", ts, authorStyle.Render(e.author), text))
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderUsers(maxWidth, maxLines int) string {
	lines := make([]string, 0, maxLines)
	lines = append(lines, m.styles.sidebarHead.Render(fmt.Sprintf("Online (%d)", len(m.users))))

	maxUsers := maxLines - 1
	for i, name := range m.users {
		if i >= maxUsers {
			if maxUsers > 0 && len(lines) > 1 {
				lines[len(lines)-1] = m.styles.muted.Render(fmt.Sprintf("+%d more", len(m.users)-i+1))
			}
			break
		}
		label := name
		style := m.styles.peerUser
		if name == m.client.Name() {
			label = name + " (you)"
			style = m.styles.selfUser
		}
		lines = append(lines, style.Render(truncateRunes(label, maxWidth)))
	}
	return strings.Join(lines, "\n")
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
