package kotlin

// A unit value in Kotlin is its magnitudes, matching Go and JS. `duration`
// has one base (ms int) so it is a Long of milliseconds; `measurement` has five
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
	return baseKtType(u.Bases()[0])
}

// ktCount is the type b's magnitude is held in: a Long for an int, though an int
// is an Int, since a unit counts to 2^53, and java.time and delay() take a Long.
func ktCount(b *ir.UnitSuffix) *ir.Type {
	if t := b.CountType(); t.Kind != ir.TypeInt || t.Bits != 0 {
		return t
	}
	return ir.TypInt64
}

func baseKtType(b *ir.UnitSuffix) string {
	switch t := ktCount(b); {
	case t.Kind == ir.TypeInt:
		return ktIntType(t)
	case t.Bits == 32:
		return "Float"
	}
	return "Double"
}

func zeroKt(b *ir.UnitSuffix) string {
	return ktLiteral(nil, &ir.Literal{Type: ktCount(b), Value: "0"})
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
			fmt.Fprintf(&b, "    val %s: %s = %s%s\n", base.Name, baseKtType(base), zeroKt(base), comma)
		}
		b.WriteString(")\n\n")
	}
	return b.String()
}

// UnitLiteralKt renders a unit literal as its magnitude(s). Reports false
// when n carries no resolvable unit.
func UnitLiteralKt(pkg *ir.Package, n *ir.Literal) (string, bool) {
	count, base, ok := ir.UnitCountLiteral(n)
	if !ok {
		return "", false
	}
	ud := ir.UnitDeclOf(pkg, n.Type)
	count.Type = ktCount(base)
	if ud.IsSingleBase() {
		return ktLiteral(pkg, count), true
	}
	// Only the base actually written is named; the data class defaults the
	// rest to zero, so a literal stays one argument wide however many bases
	// the unit declares.
	return fmt.Sprintf("%s(%s = %s)", exportName(ud.Name), base.Name, ktLiteral(pkg, count)), true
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
		if bases[0].Integer() {
			return fmt.Sprintf("((%s).toString() + %q)", operand, bases[0].Name), true
		}
		return fmt.Sprintf("(%s((%s)) + %q)", FloatStringFn, operand, bases[0].Name), true
	}
	terms := make([]string, 0, len(bases))
	for _, b := range bases {
		text := FloatStringFn + "(__u." + b.Name + ")"
		if b.Integer() {
			text = "__u." + b.Name + ".toString()"
		}
		terms = append(terms, fmt.Sprintf("if (__u.%s != %s) %s + %q else null", b.Name, zeroKt(b), text, b.Name))
	}
	return fmt.Sprintf("((%s).let { __u -> listOfNotNull(%s).joinToString(%q).ifEmpty { %q } })",
		operand, strings.Join(terms, ", "), ir.UnitTermSep, ir.FormatUnitZero(ud)), true
}

// multiBaseUnitBinary distributes a binary op over the fields of a
// multi-base unit operand. Returns ("", false) when neither side is one.
func (kc *KtIRContext) multiBaseUnitBinary(n *ir.Binary, left, right string) (string, bool) {
	pkg := kc.Ctx.Pkg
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
			lhs = scalarKt(b, n.Left, left)
		}
		if rightIsRec {
			rhs = fmt.Sprintf("(%s).%s", right, b.Name)
		} else {
			rhs = scalarKt(b, n.Right, right)
		}
		v := lhs + " " + op + " " + rhs
		if b.CountType().IsSized() {
			v = kc.Binary(b.Counted(n), lhs, rhs)
		}
		parts = append(parts, b.Name+" = "+v)
	}
	return fmt.Sprintf("%s(%s)", exportName(ud.Name), strings.Join(parts, ", ")), true
}

// scalarKt is v, a number b is scaled by, in b's type where that is a float and
// v an integer: Kotlin multiplies a Double by no unsigned.
func scalarKt(b *ir.UnitSuffix, e ir.Expr, v string) string {
	t := e.ExprType()
	if lit := b.Scalar(e); lit != nil {
		lit.Type = ktCount(b)
		return ktLiteral(nil, lit)
	}
	if _, lit := e.(*ir.Literal); lit || b.Integer() || t == nil || t.Kind != ir.TypeInt || t.Bits == 0 {
		return v
	}
	return "(" + v + ")." + ktNumberConvMethod(b.CountType())
}

func isMultiBaseUnitKt(pkg *ir.Package, t *ir.Type) bool {
	ud := ir.UnitDeclOf(pkg, t)
	return ud != nil && !ud.IsSingleBase()
}
