package tui

import (
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// Questions are the confirmations waiting for the user, the first of them on
// screen. The event loop owns them: Update hands each message to Hear before
// anything else reads it, and View draws the content through Draw.
type Questions struct {
	open []*question
}

type question struct {
	message string
	// declining is whether the keys have moved to Cancel.
	declining bool
	answer    chan bool
}

// Ask puts message up and waits for the answer, so it is called off the loop,
// which post hands work to.
func (q *Questions) Ask(post func(func()), message string) bool {
	answer := make(chan bool, 1)
	post(func() { q.open = append(q.open, &question{message: message, answer: answer}) })
	return <-answer
}

// Hear answers the question on screen and reports whether it took msg. While
// one is up it takes every key, paste and click but ctrl+c, which closes the
// window as it does with none.
func (q *Questions) Hear(msg tea.Msg) bool {
	if len(q.open) == 0 {
		return false
	}
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		switch msg.(type) {
		case tea.KeyMsg, tea.PasteMsg, tea.MouseMsg:
			return true
		}
		return false
	}
	now := q.open[0]
	switch key.String() {
	case "ctrl+c":
		return false
	case "tab", "shift+tab", "left", "right":
		now.declining = !now.declining
	case "enter", "space":
		q.answered(!now.declining)
	case "y", "Y":
		q.answered(true)
	case "n", "N", "esc":
		q.answered(false)
	}
	return true
}

func (q *Questions) answered(ok bool) {
	q.open[0].answer <- ok
	q.open = q.open[1:]
}

// Draw is content with the question waiting over it, in a terminal w by h.
func (q *Questions) Draw(content string, w, h int) string {
	if len(q.open) == 0 {
		return content
	}
	now := q.open[0]
	button := func(label string, chosen bool) string {
		return lipgloss.NewStyle().Padding(0, 2).Reverse(chosen).Render(label)
	}
	cw, _ := overlayDims(content, w, h)
	message := lipgloss.NewStyle().Width(min(lipgloss.Width(now.message), max(cw-8, 1))).Render(now.message)
	buttons := lipgloss.JoinHorizontal(lipgloss.Top, button("OK", !now.declining), " ", button("Cancel", now.declining))
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 2).
		Render(lipgloss.JoinVertical(lipgloss.Center, message, "", buttons))
	return OverlayCenter(content, box, w, h, true)
}
