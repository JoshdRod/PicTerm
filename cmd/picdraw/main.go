// Command picdraw runs the PicTerm drawpad on its own, locally, for trying
// out brushes and colours without the SSH server.
package main

import (
	"fmt"
	"os"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/JoshdRod/PicTerm/internal/tui/drawpad"
)

type model struct {
	pad *drawpad.Model
}

func (m model) Init() tea.Cmd { return nil }

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.pad.SetSize(msg.Width, msg.Height)
		return m, nil
	case tea.KeyMsg:
		if m.pad.Update(msg) {
			return m, nil
		}
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "s", "ctrl+s":
			name := fmt.Sprintf("picterm-%s.txt", time.Now().Format("20060102-150405"))
			if err := os.WriteFile(name, []byte(m.pad.Canvas.Text()+"\n"), 0o644); err != nil {
				m.pad.Hint = "save failed: " + err.Error()
			} else {
				m.pad.Hint = "saved " + name
			}
		}
		return m, nil
	}
	m.pad.Update(msg)
	return m, nil
}

func (m model) View() string { return m.pad.View() }

func main() {
	pad := drawpad.New(nil, 80, 24)
	pad.Hint = "s:save q:quit"
	p := tea.NewProgram(model{pad}, tea.WithAltScreen(), tea.WithMouseCellMotion())
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "picdraw:", err)
		os.Exit(1)
	}
}
