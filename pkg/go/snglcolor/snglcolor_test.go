package snglcolor

import (
	"image/color"
	"testing"
)

// Hex is what a program sees when it prints a color, and it has to agree with
// the compiler's own folding of the same call. It dropped alpha until the
// channels became part of the value, so two different colors printed alike.
func TestHexHonorsAlpha(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    color.NRGBA
		want string
	}{
		{"opaque", color.NRGBA{R: 255, G: 0, B: 0, A: 255}, "#ff0000"},
		{"translucent", color.NRGBA{R: 255, G: 0, B: 0, A: 128}, "#ff000080"},
		{"transparent", color.NRGBA{R: 1, G: 2, B: 3, A: 0}, "#01020300"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Hex(tc.c); got != tc.want {
				t.Errorf("Hex() = %q; want %q", got, tc.want)
			}
		})
	}
}

// A zero color is fully transparent, which is why a struct literal that omits
// alpha has to arrive here already completed with its declared default.
func TestZeroColorIsTransparent(t *testing.T) {
	if got := Hex(color.NRGBA{}); got != "#00000000" {
		t.Errorf("zero Hex() = %q; want %q", got, "#00000000")
	}
}

func TestOrFallsBackOnlyForTheUnsetColor(t *testing.T) {
	if got := Or(color.NRGBA{}, "5"); got != "5" {
		t.Errorf("unset Or = %q, want the fallback", got)
	}
	if got := Or(color.NRGBA{R: 255, A: 255}, "5"); got != "#ff0000" {
		t.Errorf("set Or = %q, want the color", got)
	}
}
