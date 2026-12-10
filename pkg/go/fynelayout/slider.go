package fynelayout

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/widget"
)

// Slider is a widget.Slider whose keys its window hears first, and which
// keeps the program's value apart from the user's: `sngl:ui`'s slider takes
// its value one-way, and reports only a commit.
//
// The program's value is written quietly (SetAmount): widget.Slider's own
// SetValue reports a change ended, which would hand the program back its own
// write. While the user drags, the thumb is theirs and a write waits for the
// next one; a value a commit leaves is the user's until the program writes
// another. OnCommit is the value the user chose, as a drag ends, a tap lands
// or an arrow key moves the thumb -- a twentieth of the range where Step is
// zero, which widget.Slider's own keys would not move at all.
type Slider struct {
	widget.Slider
	noTab    bool
	dragging bool
	OnCommit func(v float64)
}

// NewSlider is a Slider over 0..1.
func NewSlider() *Slider {
	s := &Slider{}
	s.Max = 1
	s.OnChangeEnded = func(v float64) {
		if s.OnCommit != nil {
			s.OnCommit(v)
		}
	}
	s.ExtendBaseWidget(s)
	return s
}

// NewNoTabSlider is a Slider Tab passes over.
func NewNoTabSlider() *Slider {
	s := NewSlider()
	s.noTab = true
	return s
}

// SetAmount moves the thumb to v, the program's value, reporting nothing. A
// write during a drag is dropped: the thumb follows the finger.
func (s *Slider) SetAmount(v float64) {
	if s.dragging || s.Value == v {
		return
	}
	s.Value = v
	s.Refresh()
}

// SetLow and SetHigh are the ends of the range, and SetStride the step a
// value is kept to, zero for none.
func (s *Slider) SetLow(v float64) {
	s.Min = v
	s.Refresh()
}

func (s *Slider) SetHigh(v float64) {
	s.Max = v
	s.Refresh()
}

func (s *Slider) SetStride(v float64) { s.Step = v }

// SetDisabled disables or enables the slider.
func (s *Slider) SetDisabled(disabled bool) {
	if disabled {
		s.Disable()
	} else {
		s.Enable()
	}
}

// Commit puts v under the thumb and reports it as the user's choice; for
// tests.
func (s *Slider) Commit(v float64) {
	s.Value = v
	s.Refresh()
	if s.OnCommit != nil {
		s.OnCommit(v)
	}
}

func (s *Slider) Dragged(e *fyne.DragEvent) {
	s.dragging = true
	s.Slider.Dragged(e)
}

// DragEnd lets the program write again before the commit is reported, so a
// handler writing the value back reaches the thumb.
func (s *Slider) DragEnd() {
	s.dragging = false
	s.Slider.DragEnd()
}

// Disabled is what the focus manager asks.
func (s *Slider) Disabled() bool { return s.noTab || tabHeld || s.Slider.Disabled() }

func (s *Slider) TypedKey(ev *fyne.KeyEvent) {
	if typedKey(s, ev, false) || s.Slider.Disabled() {
		return
	}
	by := s.Step
	if by == 0 {
		by = (s.Max - s.Min) / 20
	}
	switch ev.Name {
	case fyne.KeyLeft:
		s.SetValue(s.Value - by)
	case fyne.KeyRight:
		s.SetValue(s.Value + by)
	}
}

func (s *Slider) TypedRune(r rune) { typedRune(s, r, false) }

func (s *Slider) TypedShortcut(sc fyne.Shortcut) { typedShortcut(s, sc, false, nil) }

func (s *Slider) AcceptsTab() bool { return acceptsTab(s, false, false) }

var _ keyed = (*Slider)(nil)
