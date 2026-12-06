package lower

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// rebuildDiffers is the expression that is true when a and b are not the same
// key: what a keyed lifetime asks of two values of its `on`, and a built
// instance of two values of a #[construct] prop.
//
// Emitted from the same walk ir.RebuildIncomparable answers with, which is the
// point of it being a walk. A single `a != b` cannot be that expression,
// because it does not mean the same thing on every target: Go compares two
// structs field by field, JS compares two objects by identity, so a struct key
// held one lifetime on the Go build and tore down and remounted on every settle
// of the JS one. Comparing the fields makes the emitted comparison structural
// on all three languages without any of them being told about structs.
//
// Not how a user-written `a == b` is answered: each target writes that one out
// from the operands' type where its own == is not SNGL's (Go's goEqualer,
// JavaScript's jsEqualExpr). This is the comparison the compiler writes for
// itself, over types every backend already agrees on.
//
// The walk terminates because the checker gates both call sites -- an effect's
// `on` at checkEffectKey, a #[construct] prop at markConstruct -- and a
// struct that contains itself is refused there. Reaching one here
// would be a caller that skipped the gate.
func rebuildDiffers(pkg *ir.Package, a, b ir.Expr, t *ir.Type) ir.Expr {
	return rebuildCompare(pkg, a, b, t, false)
}

// rebuildSame is rebuildDiffers' opposite, written as its own walk rather than
// a `!` around it: the two are read in opposite branches -- a settle asks what
// changed, an instantiation site asks what it may reuse -- and a negated
// disjunction is a worse thing to find in generated code than the conjunction
// it stands for.
func rebuildSame(pkg *ir.Package, a, b ir.Expr, t *ir.Type) ir.Expr {
	return rebuildCompare(pkg, a, b, t, true)
}

func rebuildCompare(pkg *ir.Package, a, b ir.Expr, t *ir.Type, same bool) ir.Expr {
	op, join := ast.BinNeq, ast.BinOr
	empty := "false"
	if same {
		op, join = ast.BinEq, ast.BinAnd
		empty = "true"
	}
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		return optionCompare(pkg, a, b, t.Elems[0], same)
	}
	if t != nil && t.Kind == ir.TypeStruct {
		if sd, _ := t.Decl.In(pkg).(*ir.StructDef); sd != nil && !(sd.Builtin != ir.BuiltinNone && len(sd.Fields) == 0) {
			var out ir.Expr
			for _, f := range sd.Fields {
				if f == nil {
					continue
				}
				sel := func(e ir.Expr) ir.Expr {
					return &ir.Select{Type: f.Type, Operand: deepCloneExpr(e), Field: f.Name}
				}
				cmp := rebuildCompare(pkg, sel(a), sel(b), f.Type, same)
				if out == nil {
					out = cmp
					continue
				}
				out = &ir.Binary{Type: ir.TypBool, Op: join, Left: out, Right: cmp}
			}
			if out == nil {
				// No fields, so there is nothing two values can differ in and
				// the bracket never restarts. `effect[T = struct {}]`'s
				// default is such a struct, though a bracket written with no
				// `on` at all does not arrive here -- it has no key to compare
				// and lowers over a bool instead.
				return &ir.Literal{Type: ir.TypBool, Value: empty}
			}
			return out
		}
	}
	return &ir.Binary{Type: ir.TypBool, Op: op, Left: deepCloneExpr(a), Right: deepCloneExpr(b)}
}

// optionCompare compares two options by presence and then by element, never
// with the option's own ==: Go's option is a pointer, and two reads of one
// value are two pointers.
//
//	same:    a == null && b == null || a != null && b != null && same(a!, b!)
//	differs: a == null && b != null || a != null && (b == null || differs(a!, b!))
func optionCompare(pkg *ir.Package, a, b ir.Expr, elem *ir.Type, same bool) ir.Expr {
	null := func(e ir.Expr, is bool) ir.Expr {
		op := ast.BinNeq
		if is {
			op = ast.BinEq
		}
		return &ir.Binary{Type: ir.TypBool, Op: op, Left: deepCloneExpr(e), Right: &ir.Literal{Type: ir.TypNull}}
	}
	unwrap := func(e ir.Expr) ir.Expr { return &ir.Conversion{Type: elem, Operand: deepCloneExpr(e)} }
	and := func(l, r ir.Expr) ir.Expr { return &ir.Binary{Type: ir.TypBool, Op: ast.BinAnd, Left: l, Right: r} }
	or := func(l, r ir.Expr) ir.Expr { return &ir.Binary{Type: ir.TypBool, Op: ast.BinOr, Left: l, Right: r} }
	elems := rebuildCompare(pkg, unwrap(a), unwrap(b), elem, same)
	if same {
		return or(and(null(a, true), null(b, true)), and(and(null(a, false), null(b, false)), elems))
	}
	return or(and(null(a, true), null(b, false)), and(null(a, false), or(null(b, true), elems)))
}
