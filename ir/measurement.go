package ir

import (
	"strconv"

	"duckfam.us/sngl/ast"
)

// FontRelative reports whether base is a measurement base counted in font
// sizes rather than pixels.
func FontRelative(base string) bool { return base == "em" || base == "rem" }

// CanvasEmPx is an em on a canvas's surface: a canvas is pixels on every
// target, so an em there is CSS's default of 16 of them.
const CanvasEmPx = 16

// LiteralNumber is the value of an int or float literal.
func LiteralNumber(e Expr) (float64, bool) {
	lit, ok := e.(*Literal)
	if !ok || lit == nil || lit.Type == nil {
		return 0, false
	}
	switch lit.Type.Kind {
	case TypeInt, TypeFloat:
	default:
		return 0, false
	}
	v, err := strconv.ParseFloat(lit.Value, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// MeasurementPx is a constant measurement as pixels, with emPx pixels to the
// em: a literal, or a sum or difference of them, which is what the optimizer
// folds a mixed value to. A bare number is pixels. It reports false for
// anything else, which the caller reads at run time.
func MeasurementPx(e Expr, emPx float64) (float64, bool) {
	switch x := e.(type) {
	case *Literal:
		if mag, base, ok := UnitMagnitude(x); ok {
			if FontRelative(base) {
				return mag * emPx, true
			}
			return mag, true
		}
		return LiteralNumber(x)
	case *Conversion:
		// The bare `0` any unit takes arrives converted, `measurement(0)`:
		// android's `gap=0` read the base fields off the literal, `(0).px`.
		if lit, ok := x.Operand.(*Literal); ok {
			if n, ok := LiteralNumber(lit); ok && n == 0 {
				return 0, true
			}
		}
		return 0, false
	case *Binary:
		if x.Op != ast.BinAdd && x.Op != ast.BinSub {
			return 0, false
		}
		l, ok := MeasurementPx(x.Left, emPx)
		if !ok {
			return 0, false
		}
		r, ok := MeasurementPx(x.Right, emPx)
		if !ok {
			return 0, false
		}
		if x.Op == ast.BinSub {
			return l - r, true
		}
		return l + r, true
	}
	return 0, false
}

// CanvasPx is the prop the call site wrote for name -- a canvas's width or
// height -- as whole pixels of the canvas's surface, an em being CanvasEmPx
// of them, or 0 where it wrote none or wrote no constant.
func (n *NodeInst) CanvasPx(name string) int {
	px, _ := MeasurementPx(n.Prop(name), CanvasEmPx)
	return int(px)
}
