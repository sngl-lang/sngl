package c

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A unit is a magnitude per base, as on Go: a single-base unit is a double, or
// an int64_t where the base counts in int, and one of several bases --
// sngl:ui's `measurement { px, em, rem }` -- a struct of one per base,
// read off by name (`m.px`). A literal is reduced to its base, and C, which
// adds no struct, adds and scales one through functions the file defines for
// the unit.

// unitDef is t's unit where C writes it, or nil.
func unitDef(pkg *ir.Package, t *ir.Type) *ir.UnitDef {
	if t == nil || t.Kind != ir.TypeUnit {
		return nil
	}
	return ir.UnitDeclOf(pkg, t)
}

// multiBase reports whether t is a unit of several bases, which C holds as a
// struct.
func multiBase(pkg *ir.Package, t *ir.Type) bool {
	ud := unitDef(pkg, t)
	return ud != nil && !ud.IsSingleBase()
}

func (c *Context) baseType(b *ir.UnitSuffix) string { return c.typeName(b.CountType()) }

// unitType is t, a unit, as C names it.
func (c *Context) unitType(ud *ir.UnitDef) string {
	if ud.IsSingleBase() {
		return c.baseType(ud.Bases()[0])
	}
	name := Decl(&ud.DeclInfo)
	var b strings.Builder
	b.WriteString("typedef struct " + name + " {\n")
	for _, base := range ud.Bases() {
		b.WriteString("\t" + c.baseType(base) + " " + Local(base.Name) + ";\n")
	}
	b.WriteString("} " + name + ";\n")
	c.file.define(name, b.String())
	return name
}

// unitLiteral is lit, a unit literal, reduced to its base.
func (c *Context) unitLiteral(lit *ir.Literal) (string, bool) {
	ud := unitDef(c.Ctx.Pkg, lit.Type)
	if ud == nil {
		return "", false
	}
	count, base, ok := ir.UnitCountLiteral(lit)
	if !ok {
		return "", false
	}
	v := literal(count)
	if ud.IsSingleBase() {
		return v, true
	}
	return "((" + c.unitType(ud) + "){." + Local(base.Name) + " = " + v + "})", true
}

// unitBinary is n, an operation on a unit of several bases, through the
// function the file defines for it: two of them added, subtracted or
// compared, and one scaled by a number either side of it or divided by one.
func (c *Context) unitBinary(n *ir.Binary, left, right string) (string, bool) {
	lt, rt := n.Left.ExprType(), n.Right.ExprType()
	switch {
	case multiBase(c.Ctx.Pkg, lt) && multiBase(c.Ctx.Pkg, rt):
		switch n.Op {
		case ast.BinAdd:
			return c.unitFunc(unitDef(c.Ctx.Pkg, lt), "add") + "(" + left + ", " + right + ")", true
		case ast.BinSub:
			return c.unitFunc(unitDef(c.Ctx.Pkg, lt), "sub") + "(" + left + ", " + right + ")", true
		case ast.BinEq:
			return c.unitFunc(unitDef(c.Ctx.Pkg, lt), "eq") + "(" + left + ", " + right + ")", true
		case ast.BinNeq:
			return "!" + c.unitFunc(unitDef(c.Ctx.Pkg, lt), "eq") + "(" + left + ", " + right + ")", true
		}
	case multiBase(c.Ctx.Pkg, lt) && n.Op == ast.BinMul:
		return c.unitScaled(unitDef(c.Ctx.Pkg, lt), "scale", left, right), true
	case multiBase(c.Ctx.Pkg, lt) && n.Op == ast.BinDiv:
		return c.unitScaled(unitDef(c.Ctx.Pkg, lt), "div", left, right), true
	case multiBase(c.Ctx.Pkg, lt) && n.Op == ast.BinMod:
		return c.unitScaled(unitDef(c.Ctx.Pkg, lt), "mod", left, right), true
	case multiBase(c.Ctx.Pkg, rt) && n.Op == ast.BinMul:
		return c.unitScaled(unitDef(c.Ctx.Pkg, rt), "scale", right, left), true
	case !multiBase(c.Ctx.Pkg, lt) && !multiBase(c.Ctx.Pkg, rt):
		if ir.IsUnitRatio(n) {
			return "((double)(" + left + ") / (double)(" + right + "))", true
		}
		for _, t := range []*ir.Type{lt, rt} {
			if ud := unitDef(c.Ctx.Pkg, t); ud != nil {
				return c.Binary(ud.Bases()[0].Counted(n), left, right), true
			}
		}
		return "", false
	}
	return c.fail("the %s operator on a %s", n.Op, lt), true
}

// unitScaled is a call of the function scaling v, a value of ud, by k.
func (c *Context) unitScaled(ud *ir.UnitDef, op, v, k string) string {
	return c.unitFunc(ud, op) + "(" + v + ", (" + c.typeName(scalarType(ud)) + ")(" + k + "))"
}

// scalarType is what a value of ud is scaled by in C: the type its int bases
// share, which the checker holds the number to, or a double.
func scalarType(ud *ir.UnitDef) *ir.Type {
	for _, b := range ud.Bases() {
		if b.Integer() {
			return b.CountType()
		}
	}
	return ir.TypFloat
}

// unitFunc is the function the file defines for op on ud's values: each
// base's magnitude added, subtracted, scaled, divided or compared.
func (c *Context) unitFunc(ud *ir.UnitDef, op string) string {
	t := c.unitType(ud)
	name := t + "_" + op
	k := scalarType(ud)
	scaled := func(b *ir.UnitSuffix, op ast.BinaryOp) string {
		f := Local(b.Name)
		n := &ir.Binary{Op: op, Type: b.CountType(), Left: &ir.Ident{Type: b.CountType()}, Right: &ir.Ident{Type: k}}
		by := "k"
		if b.CountType().Kind == ir.TypeFloat && b.CountType().Bits == 32 {
			by = "(float)k"
		}
		return "." + f + " = " + c.Binary(n, "a."+f, by)
	}
	var each []string
	for _, base := range ud.Bases() {
		f := Local(base.Name)
		switch op {
		case "add":
			each = append(each, fmt.Sprintf(".%s = a.%s + b.%s", f, f, f))
		case "sub":
			each = append(each, fmt.Sprintf(".%s = a.%s - b.%s", f, f, f))
		case "scale":
			each = append(each, scaled(base, ast.BinMul))
		case "div":
			each = append(each, scaled(base, ast.BinDiv))
		case "mod":
			each = append(each, scaled(base, ast.BinMod))
		case "eq":
			each = append(each, fmt.Sprintf("a.%s == b.%s", f, f))
		}
	}
	var text string
	switch op {
	case "eq":
		text = fmt.Sprintf("static bool %s(%s a, %s b) {\n\treturn %s;\n}\n", name, t, t, strings.Join(each, " && "))
	case "scale", "div", "mod":
		text = fmt.Sprintf("static %s %s(%s a, %s k) {\n\treturn (%s){%s};\n}\n", t, name, t, c.typeName(k), t, strings.Join(each, ", "))
	default:
		text = fmt.Sprintf("static %s %s(%s a, %s b) {\n\treturn (%s){%s};\n}\n", t, name, t, t, t, strings.Join(each, ", "))
	}
	c.file.helper(name, text)
	return name
}

func unitTerm(b *ir.UnitSuffix, v string) string {
	switch t := b.CountType(); {
	case t.Kind == ir.TypeInt:
		return fmt.Sprintf("sngl_concat(%s, SNGL_STR(%q))", intText(t, v), b.Name)
	case t.Bits == 32:
		return fmt.Sprintf("sngl_concat(sngl_float32_format(%s), SNGL_STR(%q))", v, b.Name)
	}
	return fmt.Sprintf("sngl_unit_term(%s, SNGL_STR(%q))", v, b.Name)
}

// unitText is v, a value of ud, as it is displayed: each base it holds a
// magnitude in, joined as the sum the source would write, and a value holding
// none its zero in the first base.
func (c *Context) unitText(ud *ir.UnitDef, v string) string {
	bases := ud.Bases()
	if len(bases) == 0 {
		return c.fail("the text of a unit with no base")
	}
	if ud.IsSingleBase() {
		return unitTerm(bases[0], v)
	}
	t := c.unitType(ud)
	name := t + "_text"
	var b strings.Builder
	fmt.Fprintf(&b, "static sngl_string %s(%s v) {\n\tsngl_string s = SNGL_STR(\"\");\n", name, t)
	for _, base := range bases {
		f := Local(base.Name)
		fmt.Fprintf(&b, "\tif (v.%s != 0) {\n\t\tif (s.len != 0) {\n\t\t\ts = sngl_concat(s, SNGL_STR(%q));\n\t\t}\n\t\ts = sngl_concat(s, %s);\n\t}\n", f, ir.UnitTermSep, unitTerm(base, "v."+f))
	}
	fmt.Fprintf(&b, "\treturn s.len != 0 ? s : SNGL_STR(%q);\n}\n", ir.FormatUnitZero(ud))
	c.file.helper(name, b.String())
	return name + "(" + v + ")"
}
