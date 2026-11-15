package fynelayout_test

import (
	"slices"
	"testing"

	"fyne.io/fyne/v2"
	fynetest "fyne.io/fyne/v2/test"

	"duckfam.us/sngl/pkg/go/fynelayout"
)

// The program's value moves the thumb and reports nothing; while the user
// drags, the thumb is theirs and the program's write is dropped, and letting
// go reports the value they chose, once.
func TestSliderCommitsAsTheDragEnds(t *testing.T) {
	fynetest.NewApp()
	s := fynelayout.NewSlider()
	s.SetHigh(10)
	var heard []float64
	s.OnCommit = func(v float64) { heard = append(heard, v) }
	w := fynetest.NewWindow(s)
	defer w.Close()
	w.Resize(fyne.NewSize(200, 40))

	s.SetAmount(4)
	if s.Value != 4 || len(heard) != 0 {
		t.Fatalf("a program write left %v and reported %v", s.Value, heard)
	}

	s.Dragged(&fyne.DragEvent{Position: fyne.NewPos(150, 10)})
	dragged := s.Value
	s.SetAmount(5)
	if s.Value != dragged {
		t.Fatalf("a program write during the drag moved the thumb to %v", s.Value)
	}
	if len(heard) != 0 {
		t.Fatalf("the drag reported %v before it ended", heard)
	}
	s.DragEnd()
	if !slices.Equal(heard, []float64{dragged}) {
		t.Fatalf("letting go reported %v, want [%v]", heard, dragged)
	}
	s.SetAmount(5)
	if s.Value != 5 {
		t.Fatalf("a program write after the drag left %v", s.Value)
	}
}

// A slider with no step moves a twentieth of its range a key, and reports
// each.
func TestSliderKeysCommitAStep(t *testing.T) {
	fynetest.NewApp()
	s := fynelayout.NewSlider()
	s.SetHigh(2)
	var heard []float64
	s.OnCommit = func(v float64) { heard = append(heard, v) }
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyRight})
	s.TypedKey(&fyne.KeyEvent{Name: fyne.KeyLeft})
	if !slices.Equal(heard, []float64{0.1, 0.2, 0.1}) {
		t.Fatalf("keys reported %v", heard)
	}
}
