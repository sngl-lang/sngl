//go:build !js

package gtk4rt

import (
	"slices"
	"testing"
)

// The program's value moves the thumb and reports nothing. A move of the
// user's is reported at once with no press down, and held until the release
// while one is, when a write of the program's is dropped; the value
// reported keeps to the step.
func TestSliderCommitsTheUsersMoves(t *testing.T) {
	if !hasDisplay() {
		t.Skip("gtk4 needs an X11/Wayland display")
	}
	Init()
	h := SliderNew()
	SliderSetMax(h, 10)
	var heard []float64
	SliderOnCommit(h, func(v float64) { heard = append(heard, v) })
	s := sliders[h]

	SliderSetValue(h, 4)
	if got := float64(sliderGet(h)); got != 4 || len(heard) != 0 {
		t.Fatalf("a program write left %v and reported %v", got, heard)
	}

	sliderUserMove(h, 6)
	if !slices.Equal(heard, []float64{6}) {
		t.Fatalf("a key's move reported %v", heard)
	}

	heard = nil
	s.dragging = true
	sliderUserMove(h, 7.5)
	SliderSetValue(h, 2)
	if len(heard) != 0 || sliderGet(h) != 7.5 {
		t.Fatalf("during a drag: reported %v, thumb at %v", heard, sliderGet(h))
	}
	s.release(h)
	if !slices.Equal(heard, []float64{7.5}) {
		t.Fatalf("the release reported %v", heard)
	}

	heard = nil
	SliderSetStep(h, 1)
	sliderUserMove(h, 3.4)
	if !slices.Equal(heard, []float64{3}) || sliderGet(h) != 3 {
		t.Fatalf("a stepped move reported %v, thumb at %v", heard, sliderGet(h))
	}
}
