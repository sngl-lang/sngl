package codegen

import (
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A `measurement` is a magnitude per base: `px`, a device-independent pixel,
// and `em` and `rem`, multiples of a font size. html hands all three to CSS.
// Every other target has no cascade to resolve either against, so both are
// its base text size, and a length is one number: px + emPx*(em + rem).
// ir.MeasurementPx and MeasurementSum are that sum, for a value known while
// generating and for one read at run time.

// MeasurementSum spells a measurement read at run time as pixels: val is the
// value as the host spells it, field the host's name for one of its bases,
// and emPx the host expression for pixels to the em. A unit with no
// font-relative base is its first base alone.
func MeasurementSum(ud *ir.UnitDef, val string, field func(base string) string, emPx string) string {
	var px, font []string
	for _, b := range ud.Bases() {
		read := val + "." + field(b.Name)
		if ir.FontRelative(b.Name) {
			font = append(font, read)
		} else {
			px = append(px, read)
		}
	}
	if len(font) == 0 {
		if len(px) == 0 {
			return val
		}
		return px[0]
	}
	sum := emPx + "*(" + strings.Join(font, " + ") + ")"
	if len(px) > 0 {
		sum = strings.Join(px, " + ") + " + " + sum
	}
	return "(" + sum + ")"
}

// MeasurementPxExpr is MeasurementSum as IR, for a value a platform hands on
// as an argument rather than spelling itself: the float pixels v holds.
func MeasurementPxExpr(ud *ir.UnitDef, v ir.Expr, emPx float64) ir.Expr {
	read := func(base string) ir.Expr { return &ir.Select{Operand: v, Field: base, Type: ir.TypFloat} }
	add := func(l, r ir.Expr) ir.Expr {
		if l == nil {
			return r
		}
		return &ir.Binary{Type: ir.TypFloat, Op: ast.BinAdd, Left: l, Right: r}
	}
	var px, font ir.Expr
	for _, b := range ud.Bases() {
		if ir.FontRelative(b.Name) {
			font = add(font, read(b.Name))
		} else {
			px = add(px, read(b.Name))
		}
	}
	if font != nil {
		em := &ir.Literal{Type: ir.TypFloat, Value: ir.FormatUnitMagnitude(emPx)}
		px = add(px, &ir.Binary{Type: ir.TypFloat, Op: ast.BinMul, Left: em, Right: font})
	}
	if px == nil {
		return v
	}
	return px
}
