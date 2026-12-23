package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// A question takes the keys typed while it is up, and is answered by the
// button they choose; ctrl+c is still the window's.
func TestAQuestionTakesTheKeysUntilItIsAnswered(t *testing.T) {
	key := func(c rune) tea.Msg { return tea.KeyPressMsg{Code: c} }
	for _, c := range []struct {
		name string
		keys []tea.Msg
		want bool
	}{
		{"enter", []tea.Msg{key(tea.KeyEnter)}, true},
		{"y", []tea.Msg{key('y')}, true},
		{"escape", []tea.Msg{key(tea.KeyEsc)}, false},
		{"n", []tea.Msg{key('n')}, false},
		{"tab to cancel", []tea.Msg{key(tea.KeyTab), key(tea.KeyEnter)}, false},
		{"another key first", []tea.Msg{key('q'), key(tea.KeyEnter)}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var q Questions
			if q.Hear(key('q')) {
				t.Fatal("a key was taken with no question up")
			}
			posts, got := make(chan func()), make(chan bool)
			go func() { got <- q.Ask(func(f func()) { posts <- f }, "Delete it?") }()
			(<-posts)()
			if s := q.Draw("page", 40, 10); !strings.Contains(s, "Delete it?") || !strings.Contains(s, "Cancel") {
				t.Fatalf("the question is not drawn:\n%s", s)
			}
			if q.Hear(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}) {
				t.Fatal("ctrl+c was taken")
			}
			for _, k := range c.keys {
				if !q.Hear(k) {
					t.Fatalf("%v was not taken", k)
				}
			}
			if v := <-got; v != c.want {
				t.Fatalf("answered %v", v)
			}
			if s := q.Draw("page", 40, 10); s != "page" {
				t.Fatalf("still drawn once answered:\n%s", s)
			}
		})
	}
}
