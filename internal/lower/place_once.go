package lower

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ir"
)

const placePrefix = "__at"

// passPlaceOnce binds each index of a written place where evaluating one, or
// what is assigned, writes state or waits: a target may spell the place twice.
// Before Toggle, the first pass to write a place twice.
var passPlaceOnce = pass{
	name:    "PlaceOnce",
	enabled: func(Features) bool { return true },
	apply:   lowerPlaceOnce,
}

func lowerPlaceOnce(pkg *ir.Package, _ Features, _ Options) error {
	temps := newDeclCounter(pkg)
	bind := func(e *ir.Expr) ir.Stmt {
		sym := &ir.Var{Name: placePrefix + strconv.Itoa(temps.next()), Type: (*e).ExprType(), Synthesized: true}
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
	assign, _ := s.(*ir.Assign)
	if !slices.ContainsFunc(indexes, acts) && (assign == nil || !writesWhenRead(pkg, assign.Value)) &&
		(call == nil || !slices.ContainsFunc(call.Call.Args[1:], func(a ir.CallArg) bool { return actsWhenRead(pkg, a.Value) })) {
		return nil
	}
	var out []ir.Stmt
	if assign != nil && !isConstLeaf(assign.Value) {
		out = append(out, bind(&assign.Value))
	}
	for _, e := range slices.Backward(indexes) {
		if !isConstLeaf(*e) {
			out = append(out, bind(e))
		}
	}
	return out
}

func actsWhenRead(pkg *ir.Package, e ir.Expr) bool {
	return ir.ExprHasAsyncCall(e) || writesWhenRead(pkg, e)
}

// writesWhenRead reports a call in e that writes state, as an untracked
// function's may.
func writesWhenRead(pkg *ir.Package, e ir.Expr) bool {
	return ir.ExprWaits(e, func(c *ir.Call) bool {
		fn := c.Func.In(pkg)
		return fn != nil && (fn.Purity == ir.PurityMutates || fn.WritesUntracked)
	})
}
