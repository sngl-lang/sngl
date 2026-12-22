package lower

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passRecordArgs is RecordArgs for a pipeline that lowers checked IR without
// optimizing it first -- a unit test, a test body's emitter. Where the
// optimizer ran, it finds only maps and changes nothing.
var passRecordArgs = pass{
	name:    "RecordArgs",
	enabled: func(Features) bool { return true },
	apply:   func(pkg *ir.Package, _ Features, _ Options) error { return RecordArgs(pkg) },
}

// RecordArgs makes the record a call hands an intrinsic that reads one by
// field name (ir.RecordArg) a struct literal of its own: `i18n.format(t,
// {name=n})` keeps its literal, and any other operand is read a field at a
// time. The record stays the struct it was checked as; each language's
// emitter spells the string-keyed map its runtime takes from the literal's
// fields (codegen.RegisterRecordSpeller), so the map's catch-all value type
// exists only in emitted code.
//
// An operand that is not a plain path carries a spread site
// (ir.Select.Spread), so passSpreadOnce evaluates it once ahead of the
// statement, as it does a spread argument's. The interpreter reads a struct as
// the map itself and needs no rewrite.
//
// A unit or a color is handed over as the text `"{d}"` is: a runtime given the
// target's own duration or record wrote it as the host does, `1.1s` for
// `1100ms`.
func RecordArgs(pkg *ir.Package) error {
	return ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) {
		call, ok := e.(*ir.Call)
		if !ok {
			return e, nil
		}
		i := ir.RecordArg(call.Func.In(pkg))
		if i < 0 || i >= len(call.Args) {
			return e, nil
		}
		if lit := recordLiteral(pkg, call.Args[i].Value); lit != nil {
			call.Args[i].Value = lit
		}
		if lit, ok := call.Args[i].Value.(*ir.StructLit); ok {
			displayFieldsText(pkg, lit)
		}
		return e, nil
	})
}

// displayFieldsText makes each unit and color lit holds the text it displays
// as, and lit's type the struct of what its fields then are.
func displayFieldsText(pkg *ir.Package, lit *ir.StructLit) {
	changed := false
	for i, f := range lit.Fields {
		if text := displayFieldText(pkg, f.Value); text != f.Value {
			lit.Fields[i].Value = text
			changed = true
		}
	}
	if !changed {
		return
	}
	fields := make([]*ir.StructField, len(lit.Fields))
	for i, f := range lit.Fields {
		fields[i] = &ir.StructField{Name: f.Name, Type: f.Value.ExprType()}
	}
	slices.SortStableFunc(fields, func(a, b *ir.StructField) int { return strings.Compare(a.Name, b.Name) })
	sd := &ir.StructDef{Anon: true, Fields: fields}
	lit.Type, lit.Def = sd.SymType(), ir.RefTo(sd)
}

// displayFieldText is v as the text it displays as where v is a unit or a
// color, or an option of one, whose null is the empty string every runtime
// writes for one.
func displayFieldText(pkg *ir.Package, v ir.Expr) ir.Expr {
	if v == nil || v.ExprType() == nil {
		return v
	}
	var scope *ir.Scope
	if pkg.Symbols != nil {
		scope = pkg.Symbols.Root
	}
	t := v.ExprType()
	if textual(t) {
		if text, ok := fieldText(pkg, scope, v); ok {
			return text
		}
	}
	if t.Kind == ir.TypeOption && len(t.Elems) == 1 && textual(t.Elems[0]) {
		text, ok := fieldText(pkg, scope, &ir.Conversion{Type: t.Elems[0], Operand: v})
		if !ok {
			return v
		}
		return &ir.Ternary{
			Type: ir.TypString,
			Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinNeq, Left: ir.CloneExprSharingDecls(v), Right: &ir.Literal{Type: ir.TypNull, Value: "null"}},
			Then: text,
			Else: &ir.Literal{Type: ir.TypString},
		}
	}
	return v
}

// textual reports whether a translation is handed a t as its text.
func textual(t *ir.Type) bool {
	return t != nil && (t.Kind == ir.TypeUnit || ir.IsColorStruct(t))
}

func fieldText(pkg *ir.Package, scope *ir.Scope, v ir.Expr) (ir.Expr, bool) {
	if ir.IsColorStruct(v.ExprType()) {
		return &ir.Conversion{Type: ir.TypString, Operand: v}, true
	}
	return ir.DisplayText(pkg, scope, v)
}

// recordLiteral is the struct literal standing for a struct value, field by
// field, or nil where v is not one or already is one.
func recordLiteral(pkg *ir.Package, v ir.Expr) *ir.StructLit {
	t := v.ExprType()
	if t == nil || t.Kind != ir.TypeStruct {
		return nil
	}
	if lit, ok := v.(*ir.StructLit); ok && !hasSpreadField(lit) {
		return nil
	}
	sd, _ := t.Decl.In(pkg).(*ir.StructDef)
	if sd == nil {
		return nil
	}
	var bindings map[string]*ir.Type
	if len(sd.TypeParams) > 0 && len(t.Elems) == len(sd.TypeParams) {
		bindings = make(map[string]*ir.Type, len(sd.TypeParams))
		for i, tp := range sd.TypeParams {
			bindings[tp.Name] = t.Elems[i]
		}
	}
	site := 0
	if !isPlainPath(v) {
		site = ir.NewSpreadID()
	}
	lit := &ir.StructLit{Type: t, Def: ir.RefTo(sd)}
	for _, f := range sd.Fields {
		ft := f.Type
		if bindings != nil {
			ft = ft.Substitute(bindings)
		}
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: f.Name, Value: &ir.Select{Type: ft, Operand: v, Field: f.Name, Spread: site}})
	}
	return lit
}

func hasSpreadField(lit *ir.StructLit) bool {
	for _, f := range lit.Fields {
		if f.Spread || f.Name == "" {
			return true
		}
	}
	return false
}

// isPlainPath reports whether reading v once per field is the same as reading
// it once: a name, a literal, or a field or constant index of one -- the test
// the checker makes of a spread's operand.
func isPlainPath(v ir.Expr) bool {
	switch x := v.(type) {
	case *ir.Ident, *ir.Literal:
		return true
	case *ir.Select:
		return isPlainPath(x.Operand)
	case *ir.Index:
		_, lit := x.Idx.(*ir.Literal)
		return lit && isPlainPath(x.Operand)
	case *ir.Conversion:
		return isPlainPath(x.Operand)
	}
	return false
}
