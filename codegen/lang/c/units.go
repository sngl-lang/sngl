package c

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A unit is a magnitude per base, as on Go: a single-base unit is a double, or
// an int64_t where the base counts in int, and one of several bases --
// sngl:ui's `measurement { px, em, rem }` -- a struct of one per base, which its fields are read off by name
// (`m.px`). A literal is reduced to its base, and C, which adds no struct,
// adds and scales one through functions the file defines for the unit.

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

// baseType is the C type b's magnitude is held in.
func baseType(b *ir.UnitSuffix) string {
	if b.Integer {
		return "int64_t"
	}
	return "double"
}

// unitType is t, a unit, as C names it.
func (c *Context) unitType(ud *ir.UnitDef) string {
	if ud.IsSingleBase() {
		return baseType(ud.Bases()[0])
	}
	name := Decl(&ud.DeclInfo)
	var b strings.Builder
	b.WriteString("typedef struct " + name + " {\n")
	for _, base := range ud.Bases() {
		b.WriteString("\t" + baseType(base) + " " + Local(base.Name) + ";\n")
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
	mag, base, ok := ir.UnitMagnitude(lit)
	if !ok {
		return "", false
	}
	v := ir.FormatUnitMagnitude(mag)
	if !ud.SuffixByName(base).Integer && !strings.ContainsAny(v, ".eE") {
		v += ".0"
	}
	if ud.IsSingleBase() {
		return v, true
	}
	return "((" + c.unitType(ud) + "){." + Local(base) + " = " + v + "})", true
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
		if ud := unitDef(c.Ctx.Pkg, lt); ud != nil && (n.Op == ast.BinDiv || n.Op == ast.BinMod) {
			return c.quotient(ud.Bases()[0], n.Op, left, right), true
		}
		return "", false
	}
	return c.fail("the %s operator on a %s", n.Op, lt), true
}

// unitScaled is a call of the function scaling v, a value of ud, by k. A unit
// with an int base takes only an integer.
func (c *Context) unitScaled(ud *ir.UnitDef, op, v, k string) string {
	return c.unitFunc(ud, op) + "(" + v + ", (" + scalarType(ud) + ")(" + k + "))"
}

func scalarType(ud *ir.UnitDef) string {
	if ud.HasIntBase() {
		return "int64_t"
	}
	return "double"
}

// quotient is a base's magnitude over a number, or what it leaves over one.
func (c *Context) quotient(b *ir.UnitSuffix, op ast.BinaryOp, left, right string) string {
	switch {
	case op == ast.BinDiv && b.Integer:
		return "sngl_div(" + left + ", " + right + ")"
	case op == ast.BinDiv:
		return "(" + left + " / " + right + ")"
	case b.Integer:
		return "sngl_mod(" + left + ", " + right + ")"
	}
	c.file.include("math.h", true)
	return "fmod(" + left + ", " + right + ")"
}

// unitFunc is the function the file defines for op on ud's values: each
// base's magnitude added, subtracted, scaled, divided or compared.
func (c *Context) unitFunc(ud *ir.UnitDef, op string) string {
	t := c.unitType(ud)
	name := t + "_" + op
	var each []string
	for _, base := range ud.Bases() {
		f := Local(base.Name)
		switch op {
		case "add":
			each = append(each, fmt.Sprintf(".%s = a.%s + b.%s", f, f, f))
		case "sub":
			each = append(each, fmt.Sprintf(".%s = a.%s - b.%s", f, f, f))
		case "scale":
			each = append(each, fmt.Sprintf(".%s = a.%s * k", f, f))
		case "div":
			each = append(each, "."+f+" = "+c.quotient(base, ast.BinDiv, "a."+f, "k"))
		case "mod":
			each = append(each, "."+f+" = "+c.quotient(base, ast.BinMod, "a."+f, "k"))
		case "eq":
			each = append(each, fmt.Sprintf("a.%s == b.%s", f, f))
		}
	}
	var text string
	switch op {
	case "eq":
		text = fmt.Sprintf("static bool %s(%s a, %s b) {\n\treturn %s;\n}\n", name, t, t, strings.Join(each, " && "))
	case "scale", "div", "mod":
		text = fmt.Sprintf("static %s %s(%s a, %s k) {\n\treturn (%s){%s};\n}\n", t, name, t, scalarType(ud), t, strings.Join(each, ", "))
	default:
		text = fmt.Sprintf("static %s %s(%s a, %s b) {\n\treturn (%s){%s};\n}\n", t, name, t, t, t, strings.Join(each, ", "))
	}
	c.file.helper(name, text)
	return name
}

// unitTerm is v, a magnitude of base b, as it is displayed.
func unitTerm(b *ir.UnitSuffix, v string) string {
	if b.Integer {
		return fmt.Sprintf("sngl_concat(sngl_int_format(%s), SNGL_STR(%q))", v, b.Name)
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
