package lower

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ir"
)

// passPlaceOnce binds each index of a place a statement writes, where
// evaluating one waits for an answer or writes state:
//
//	votes[ask()] += 1
//
// is, once lowered,
//
//	var __at0 = ask()
//	votes[__at0] += 1
//
// A target spells a written place more than once -- html's Map is got and
// set, a toggle reads what it writes -- and each spelling asked again. What
// is assigned is bound first, as it is evaluated first.
//
// Before Toggle, the first pass to write a place twice.
var passPlaceOnce = pass{
	name:    "PlaceOnce",
	enabled: func(Features) bool { return true },
	apply:   lowerPlaceOnce,
}

func lowerPlaceOnce(pkg *ir.Package, _ Features, _ Options) error {
	temps := newDeclCounter(pkg)
	bind := func(e *ir.Expr) ir.Stmt {
		sym := &ir.Var{Name: "__at" + strconv.Itoa(temps.next()), Type: (*e).ExprType(), Synthesized: true}
		decl := &ir.LocalVar{Name: sym.Name, Type: sym.Type, Init: *e, Sym: sym}
		*e = identOf(sym)
		return decl
	}
	// A nested block is reached from each block around it too.
	done := map[ir.Stmt]bool{}
	rewrite := func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		for _, s := range stmts {
			if !done[s] {
				done[s] = true
				out = append(out, placeOnce(pkg, s, bind)...)
			}
			out = append(out, s)
		}
		return out
	}
	for _, block := range allBlocks(pkg) {
		temps.in(block)
		*block = ir.RewriteBlocks(*block, rewrite)
	}
	temps.in(nil)
	ir.RewriteBlocks(pkg, rewrite)
	return nil
}

func placeOnce(pkg *ir.Package, s ir.Stmt, bind func(*ir.Expr) ir.Stmt) []ir.Stmt {
	slot, _ := writtenPath(pkg, s)
	if slot == nil {
		return nil
	}
	var indexes []*ir.Expr
	for e := *slot; e != nil; {
		switch x := e.(type) {
		case *ir.Index:
			indexes = append(indexes, &x.Idx)
			e = x.Operand
		case *ir.Select:
			e = x.Operand
		default:
			e = nil
		}
	}
	if len(indexes) == 0 {
		return nil
	}
	acts := func(e *ir.Expr) bool { return actsWhenRead(pkg, *e) }
	call, _ := s.(*ir.CallStmt)
	if !slices.ContainsFunc(indexes, acts) &&
		(call == nil || !slices.ContainsFunc(call.Call.Args[1:], func(a ir.CallArg) bool { return actsWhenRead(pkg, a.Value) })) {
		return nil
	}
	var out []ir.Stmt
	if a, ok := s.(*ir.Assign); ok && !isConstLeaf(a.Value) {
		out = append(out, bind(&a.Value))
	}
	for _, e := range slices.Backward(indexes) {
		if !isConstLeaf(*e) {
			out = append(out, bind(e))
		}
	}
	return out
}

// actsWhenRead reports whether evaluating e waits, or writes state as an
// untracked function may.
func actsWhenRead(pkg *ir.Package, e ir.Expr) bool {
	return ir.ExprHasAsyncCall(e) || ir.ExprWaits(e, func(c *ir.Call) bool {
		fn := c.Func.In(pkg)
		return fn != nil && fn.Purity == ir.PurityMutates
	})
}
