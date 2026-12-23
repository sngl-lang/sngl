package javascript

import (
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// A value of an enum whose members carry payloads (ir/enums.go) is
// `{tag, value}`: the member it holds, by name, and that member's payload,
// absent for a member carrying none. An enum carrying nothing is its member's
// name, as it always was.
func init() {
	codegen.RegisterIntrinsic(langJS, ir.EnumIsIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "(" + tr(args[0]) + ".tag === " + strconv.Quote(memberArg(args)) + ")", nil
	})
	codegen.RegisterIntrinsic(langJS, ir.EnumPayloadIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return tr(args[0]) + ".value", nil
	})
}

// memberArg is the member an enum read names, the literal its second argument
// is.
func memberArg(args []ir.Expr) string {
	if lit, ok := args[1].(*ir.Literal); ok {
		return lit.Value
	}
	return ""
}

// enumLitJS is the value a literal or a member Ident of a payload enum builds.
func enumLitJS(member, payload string) string {
	if payload == "" {
		return "{tag: " + strconv.Quote(member) + "}"
	}
	return "{tag: " + strconv.Quote(member) + ", value: " + payload + "}"
}

// enumSelectJS is `v.member` off a value of a payload enum: its payload where
// v holds member, and null where it holds another. The value is bound once.
func enumSelectJS(member, operand string) string {
	return "((e) => e.tag === " + strconv.Quote(member) + " ? e.value : null)(" + operand + ")"
}

// enumEqualJS is == or != between two values of a payload enum, a struct or a list,
// or options of one: the same member and equal payloads, or equal fields,
// each compared as its type compares, since JavaScript's === is an object's
// identity -- two colors written alike were unequal.
func enumEqualJS(pkg *ir.Package, n *ir.Binary, left, right string) (string, bool) {
	lt, rt := n.Left.ExprType(), n.Right.ExprType()
	t := optionElemJS(lt)
	if !comparedFieldwiseJS(pkg, t) {
		t = optionElemJS(rt)
	}
	if !comparedFieldwiseJS(pkg, t) || (n.Op != ast.BinEq && n.Op != ast.BinNeq) {
		return "", false
	}
	if lt.Kind == ir.TypeNull || rt.Kind == ir.TypeNull {
		return "", false
	}
	eq := "((a, b) => a == null || b == null ? a === b : " + jsEqualExpr(pkg, t, "a", "b") + ")(" + left + ", " + right + ")"
	if n.Op == ast.BinNeq {
		return "!" + eq, true
	}
	return eq, true
}

// indexOfJS is where the list xs first holds v, a value of its element type t,
// or -1: Array.indexOf where === is t's ==, and otherwise t's own.
func indexOfJS(pkg *ir.Package, t *ir.Type, xs, v string) string {
	ud := ir.UnitDeclOf(pkg, t)
	if !comparedFieldwiseJS(pkg, t) && (ud == nil || ud.IsSingleBase()) {
		return xs + ".indexOf(" + v + ")"
	}
	return "((xs, v) => xs.findIndex((x) => " + jsEqualExpr(pkg, t, "x", "v") + "))(" + xs + ", " + v + ")"
}

// comparedFieldwiseJS reports whether t's == is more than JavaScript's ===:
// a payload enum's, a struct's, a list's, or an option's of one of those.
func comparedFieldwiseJS(pkg *ir.Package, t *ir.Type) bool {
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		return comparedFieldwiseJS(pkg, t.Elems[0])
	}
	return ir.PayloadEnum(pkg, t) != nil || structDefJS(pkg, t) != nil || (t != nil && t.Kind == ir.TypeList && len(t.Elems) == 1)
}

// structDefJS is the struct whose fields a value of t is compared by: a
// program's or a library's, and `color`, which JavaScript holds as an object
// of its channels.
func structDefJS(pkg *ir.Package, t *ir.Type) *ir.StructDef {
	if def := ir.CopiedStruct(pkg, t); def != nil {
		return def
	}
	if t == nil || t.Kind != ir.TypeStruct {
		return nil
	}
	if def, ok := t.Decl.In(pkg).(*ir.StructDef); ok && def.Builtin == "color" {
		return def
	}
	return nil
}

func optionElemJS(t *ir.Type) *ir.Type {
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		return t.Elems[0]
	}
	return t
}

// jsEqualExpr is SNGL's == between a and b, two values of t, written out from
// t: a struct field by field, a payload enum member and payload, a list
// element by element, an option by what it holds, and anything else the
// host's ===. a and b are read more than once, so each is a name or a read of
// one.
func jsEqualExpr(pkg *ir.Package, t *ir.Type, a, b string) string {
	return (&jsEq{pkg: pkg, open: map[string]string{}}).equal(t, a, b)
}

// jsEq numbers the parameters of the arrows jsEqualExpr writes so that one
// nested in another reads the outer's, and names the function comparing each
// struct whose fields reach it again, which is called where they do rather
// than written out without end.
type jsEq struct {
	pkg  *ir.Package
	n    int
	open map[string]string
}

func (e *jsEq) fresh(prefix string) string {
	e.n++
	return prefix + strconv.Itoa(e.n)
}

func (e *jsEq) equal(t *ir.Type, a, b string) string {
	if t != nil && t.Kind == ir.TypeList && len(t.Elems) == 1 {
		x, i := e.fresh("_x"), e.fresh("_i")
		return "(" + a + ".length === " + b + ".length && " + a + ".every((" + x + ", " + i + ") => " +
			e.equal(t.Elems[0], x, b+"["+i+"]") + "))"
	}
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 && comparedFieldwiseJS(e.pkg, t.Elems[0]) {
		p, q := e.fresh("_p"), e.fresh("_q")
		return "((" + p + ", " + q + ") => " + p + " == null || " + q + " == null ? " + p + " == " + q + " : " +
			e.equal(t.Elems[0], p, q) + ")(" + a + ", " + b + ")"
	}
	if ed := ir.PayloadEnum(e.pkg, t); ed != nil {
		var arms []string
		for _, m := range ed.Members {
			if m.Payload == nil {
				continue
			}
			arms = append(arms, a+".tag === "+strconv.Quote(m.Name)+" ? "+e.equal(ir.MemberPayload(t, m.Name), a+".value", b+".value"))
		}
		payloads := "true"
		if len(arms) > 0 {
			payloads = "(" + strings.Join(arms, " : ") + " : true)"
		}
		return "(" + a + ".tag === " + b + ".tag && " + payloads + ")"
	}
	if ud := ir.UnitDeclOf(e.pkg, t); ud != nil && !ud.IsSingleBase() {
		return multiBaseUnitEqualJS(ud, ast.BinEq, a, b)
	}
	if def := structDefJS(e.pkg, t); def != nil {
		key := t.String()
		if name, ok := e.open[key]; ok {
			return name + "(" + a + ", " + b + ")"
		}
		if reachesType(t, key, func(t *ir.Type) []*ir.Type { return fieldTypesJS(e.pkg, t) }, map[string]bool{}) {
			name, x, y := e.fresh("_eq"), e.fresh("_a"), e.fresh("_b")
			e.open[key] = name
			body := e.fields(def, t, x, y)
			delete(e.open, key)
			return "(function " + name + "(" + x + ", " + y + ") { return " + body + "; })(" + a + ", " + b + ")"
		}
		return e.fields(def, t, a, b)
	}
	return "(" + a + " === " + b + ")"
}

func (e *jsEq) fields(def *ir.StructDef, t *ir.Type, a, b string) string {
	if len(def.Fields) == 0 {
		return "true"
	}
	parts := make([]string, 0, len(def.Fields))
	for i, ft := range fieldTypesJS(e.pkg, t) {
		key := jsFieldKey(def, def.Fields[i].Name)
		parts = append(parts, e.equal(ft, a+"."+key, b+"."+key))
	}
	return "(" + strings.Join(parts, " && ") + ")"
}

// fieldTypesJS is what a value of t holds that jsEqualExpr compares in turn.
func fieldTypesJS(pkg *ir.Package, t *ir.Type) []*ir.Type {
	if t == nil {
		return nil
	}
	switch {
	case (t.Kind == ir.TypeList || t.Kind == ir.TypeOption) && len(t.Elems) == 1:
		return t.Elems
	case ir.PayloadEnum(pkg, t) != nil:
		var out []*ir.Type
		for _, m := range ir.PayloadEnum(pkg, t).Members {
			if m.Payload != nil {
				out = append(out, ir.MemberPayload(t, m.Name))
			}
		}
		return out
	}
	def := structDefJS(pkg, t)
	if def == nil {
		return nil
	}
	bind := map[string]*ir.Type{}
	for i, tp := range def.TypeParams {
		if i < len(t.Elems) {
			bind[tp.Name] = t.Elems[i]
		}
	}
	out := make([]*ir.Type, 0, len(def.Fields))
	for _, f := range def.Fields {
		ft := f.Type
		if len(bind) > 0 {
			ft = ft.Substitute(bind)
		}
		out = append(out, ft)
	}
	return out
}

// reachesType reports whether a value of t holds, at any depth, a value of
// the type whose String is key.
func reachesType(t *ir.Type, key string, held func(*ir.Type) []*ir.Type, seen map[string]bool) bool {
	for _, h := range held(t) {
		k := h.String()
		if k == key {
			return true
		}
		if !seen[k] {
			seen[k] = true
			if reachesType(h, key, held, seen) {
				return true
			}
		}
	}
	return false
}
