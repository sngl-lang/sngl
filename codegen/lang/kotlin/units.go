package kotlin

// A unit value in Kotlin is its magnitudes, matching Go and JS. `duration`
// has one base (ms) so it is a Long of milliseconds; `measurement` has five
// so it is a generated data class of Doubles, and a binary op distributes
// over its fields.
//
// Before this, a unit was typed String and a unit literal emitted its own
// spelling, so `3px + 4px` came out of the IR walk as the Kotlin source
// `(3px + 4px)` -- which is not a Kotlin expression at all. Android did not
// compute the wrong number here; it emitted a file that does not compile.

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ir"
)

// UnitKtType is the Kotlin type a value of unit u is held in.
func UnitKtType(u *ir.UnitDef) string {
	if u == nil {
		return "Double"
	}
	if !u.IsSingleBase() {
		return exportName(u.Name)
	}
	if u.Builtin == ir.BuiltinDuration {
		return "Long" // milliseconds -- duration's own base
	}
	return "Double"
}

// EmitUnitDataClasses renders a `data class` per multi-base unit, one Double
// field per base. Single-base units need none: they are a plain number.
func EmitUnitDataClasses(units []*ir.UnitDef) string {
	var b strings.Builder
	for _, u := range units {
		if u.IsSingleBase() {
			continue
		}
		fmt.Fprintf(&b, "data class %s(\n", exportName(u.Name))
		bases := u.Bases()
		for i, base := range bases {
			comma := ","
			if i == len(bases)-1 {
				comma = ""
			}
			fmt.Fprintf(&b, "    val %s: Double = 0.0%s\n", base.Name, comma)
		}
		b.WriteString(")\n\n")
	}
	return b.String()
}

// UnitLiteralKt renders a unit literal as its magnitude(s). Reports false
// when n carries no resolvable unit.
func UnitLiteralKt(pkg *ir.Package, n *ir.Literal) (string, bool) {
	mag, base, ok := ir.UnitMagnitude(n)
	if !ok {
		return "", false
	}
	ud := ir.UnitDeclOf(pkg, n.Type)
	if ud.IsSingleBase() {
		if UnitKtType(ud) == "Long" {
			return fmt.Sprintf("%sL", ir.FormatUnitMagnitude(mag)), true
		}
		return ktDouble(mag), true
	}
	// Only the base actually written is named; the data class defaults the
	// rest to 0.0, so a literal stays one argument wide however many bases
	// the unit declares.
	return fmt.Sprintf("%s(%s = %s)", exportName(ud.Name), base, ktDouble(mag)), true
}

// UnitToStringKt renders a unit-typed operand the way every target displays
// one -- its magnitude per base, `3px + 2em`. Reports false when the operand
// is not a unit.
//
// A `let` rather than an emitted helper because the operand is read once per
// base and may have side effects, and this is an expression position. The
// magnitudes go through FloatStringFn so a unit's number reads the way a bare
// float already does here -- Kotlin's own Double.toString writes `3.0`.
func UnitToStringKt(pkg *ir.Package, n *ir.Conversion, operand string) (string, bool) {
	if n == nil || n.Operand == nil {
		return "", false
	}
	ud := ir.UnitDeclOf(pkg, n.Operand.ExprType())
	if ud == nil {
		return "", false
	}
	bases := ud.Bases()
	if ud.IsSingleBase() {
		// duration is a Long of milliseconds and every other single-base unit
		// a Double; only the second needs the float spelling.
		if UnitKtType(ud) == "Long" {
			return fmt.Sprintf("((%s).toString() + %q)", operand, bases[0].Name), true
		}
		return fmt.Sprintf("(%s((%s)) + %q)", FloatStringFn, operand, bases[0].Name), true
	}
	terms := make([]string, 0, len(bases))
	for _, b := range bases {
		terms = append(terms, fmt.Sprintf("Pair(__u.%s, %q)", b.Name, b.Name))
	}
	return fmt.Sprintf("((%s).let { __u -> listOf(%s).filter { it.first != 0.0 }.joinToString(%q) { %s(it.first) + it.second }.ifEmpty { %q } })",
		operand, strings.Join(terms, ", "), ir.UnitTermSep, FloatStringFn, ir.FormatUnitZero(ud)), true
}

// multiBaseUnitBinaryKt distributes a binary op over the fields of a
// multi-base unit operand. Returns ("", false) when neither side is one.
func multiBaseUnitBinaryKt(pkg *ir.Package, n *ir.Binary, left, right string) (string, bool) {
	ud := ir.UnitDeclOf(pkg, n.Left.ExprType())
	if ud == nil || ud.IsSingleBase() {
		ud = ir.UnitDeclOf(pkg, n.Right.ExprType())
	}
	if ud == nil || ud.IsSingleBase() {
		return "", false
	}
	// A comparison yields a Boolean, which has no fields to build. Kotlin's
	// data class equality is structural, so == and != are already right.
	if n.Type == nil || !n.Type.IsNumericOrUnit() {
		return "", false
	}
	leftIsRec := isMultiBaseUnitKt(pkg, n.Left.ExprType())
	rightIsRec := isMultiBaseUnitKt(pkg, n.Right.ExprType())
	op := n.Op.String()

	parts := make([]string, 0, len(ud.Bases()))
	for _, b := range ud.Bases() {
		lhs, rhs := left, right
		if leftIsRec {
			lhs = fmt.Sprintf("(%s).%s", left, b.Name)
		}
		if rightIsRec {
			rhs = fmt.Sprintf("(%s).%s", right, b.Name)
		}
		parts = append(parts, fmt.Sprintf("%s = %s %s %s", b.Name, lhs, op, rhs))
	}
	return fmt.Sprintf("%s(%s)", exportName(ud.Name), strings.Join(parts, ", ")), true
}

func isMultiBaseUnitKt(pkg *ir.Package, t *ir.Type) bool {
	ud := ir.UnitDeclOf(pkg, t)
	return ud != nil && !ud.IsSingleBase()
}

// ktDouble renders a magnitude as a Kotlin Double literal. A bare `7` is an
// Int there, and Int does not assign to a Double field.
func ktDouble(v float64) string {
	s := ir.FormatUnitMagnitude(v)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}
