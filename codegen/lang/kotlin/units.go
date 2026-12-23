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
		return "Long" // what java.time and delay() take
	}
	return baseKtType(u.Bases()[0])
}

// baseKtType is the Kotlin type b's magnitude is held in.
func baseKtType(b *ir.UnitSuffix) string {
	if b.Integer {
		return "Int"
	}
	return "Double"
}

// zeroKt is the zero of a number of Kotlin type t.
func zeroKt(t string) string {
	switch t {
	case "Long":
		return "0L"
	case "Int":
		return "0"
	}
	return "0.0"
}

// magnitudeKt is mag as a literal of Kotlin type t.
func magnitudeKt(t string, mag float64) string {
	switch t {
	case "Long":
		return ir.FormatUnitMagnitude(mag) + "L"
	case "Int":
		return ir.FormatUnitMagnitude(mag)
	}
	return ktDouble(mag)
}

// EmitUnitDataClasses renders a `data class` per multi-base unit, one field
// per base. Single-base units need none: they are a plain number.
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
			fmt.Fprintf(&b, "    val %s: %s = %s%s\n", base.Name, baseKtType(base), zeroKt(baseKtType(base)), comma)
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
		return magnitudeKt(UnitKtType(ud), mag), true
	}
	// Only the base actually written is named; the data class defaults the
	// rest to zero, so a literal stays one argument wide however many bases
	// the unit declares.
	return fmt.Sprintf("%s(%s = %s)", exportName(ud.Name), base, magnitudeKt(baseKtType(ud.SuffixByName(base)), mag)), true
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
		// Only a Double needs the float spelling.
		if bases[0].Integer {
			return fmt.Sprintf("((%s).toString() + %q)", operand, bases[0].Name), true
		}
		return fmt.Sprintf("(%s((%s)) + %q)", FloatStringFn, operand, bases[0].Name), true
	}
	terms := make([]string, 0, len(bases))
	for _, b := range bases {
		text := FloatStringFn + "(__u." + b.Name + ")"
		if b.Integer {
			text = "__u." + b.Name + ".toString()"
		}
		terms = append(terms, fmt.Sprintf("if (__u.%s != %s) %s + %q else null", b.Name, zeroKt(baseKtType(b)), text, b.Name))
	}
	return fmt.Sprintf("((%s).let { __u -> listOfNotNull(%s).joinToString(%q).ifEmpty { %q } })",
		operand, strings.Join(terms, ", "), ir.UnitTermSep, ir.FormatUnitZero(ud)), true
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
		} else {
			lhs = scalarKt(b, baseKtType(b), n.Left, left)
		}
		if rightIsRec {
			rhs = fmt.Sprintf("(%s).%s", right, b.Name)
		} else {
			rhs = scalarKt(b, baseKtType(b), n.Right, right)
		}
		parts = append(parts, fmt.Sprintf("%s = %s %s %s", b.Name, lhs, op, rhs))
	}
	return fmt.Sprintf("%s(%s)", exportName(ud.Name), strings.Join(parts, ", ")), true
}

// scalarKt is v, a number a base held in kt is scaled by. An int of another
// width widens the product past the type of an int base, so it is converted.
func scalarKt(b *ir.UnitSuffix, kt string, e ir.Expr, v string) string {
	t := e.ExprType()
	if _, lit := e.(*ir.Literal); lit || !b.Integer || t == nil || t.Kind != ir.TypeInt || t.Bits == 0 {
		return v
	}
	return "(" + v + ").to" + kt + "()"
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
