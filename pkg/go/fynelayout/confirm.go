package fynelayout

import (
	"slices"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/dialog"
)

// Confirm asks message in a dialog over the window in use and answers whether
// the user confirmed it, false where no window is on screen to ask in. It
// waits, so it is called off the goroutine that owns the widgets, which post
// hands work to.
func Confirm(post func(func()), message string) bool {
	answer := make(chan bool, 1)
	post(func() {
		w := windowInUse()
		if w == nil {
			answer <- false
			return
		}
		dialog.ShowConfirm(w.Title(), message, func(ok bool) { answer <- ok }, w)
	})
	return <-answer
}

// windowInUse is the window holding the keyboard, the last one shown where
// none does, or nil where none is on screen.
func windowInUse() fyne.Window {
	var last fyne.Window
	for _, t := range slices.Backward(attached) {
		if t.w == nil || !t.visible {
			continue
		}
		if t.w.Canvas().Focused() != nil {
			return t.w
		}
		if last == nil {
			last = t.w
		}
	}
	return last
}
