// Package snglcolor formats SNGL's built-in `color`, which generated Go holds
// as an image/color NRGBA: unpremultiplied uint8 channels, field for field
// what the SNGL struct declares. Its forms match internal/htmlutil.ColorExprToCSS,
// which is what the html and JS backends emit.
package snglcolor

import (
	"fmt"
	"image/color"
)

// String renders c as CSS: `#rrggbb` when opaque, `rgba(r,g,b,a)` with alpha
// scaled to 0..1 otherwise.
func String(c color.NRGBA) string {
	if c.A < 255 {
		return fmt.Sprintf("rgba(%d,%d,%d,%g)", c.R, c.G, c.B, float64(c.A)/255)
	}
	return Hex(c)
}

// Hex renders c as `#rrggbb`, or `#rrggbbaa` when it is not opaque. Mirrors
// the SNGL stdlib `color.hex`: a representation that drops alpha makes two
// different colors print the same.
func Hex(c color.NRGBA) string {
	if c.A == 255 {
		return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02x%02x%02x%02x", c.R, c.G, c.B, c.A)
}

// Or is c as CSS, or fallback for the fully transparent color -- which is how
// a SNGL color says it was never set.
func Or(c color.NRGBA, fallback string) string {
	if c.A == 0 {
		return fallback
	}
	return String(c)
}
