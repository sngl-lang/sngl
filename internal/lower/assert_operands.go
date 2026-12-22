package lower

import (
	"strconv"

	"duckfam.us/sngl/internal/assertmsg"
	"duckfam.us/sngl/ir"
)

// passAssertOperands binds both sides of an assertion that calls something,
// since a failure's message reads them again.
var passAssertOperands = pass{
	name:    "AssertOperands",
	enabled: func(Features) bool { return true },
	apply:   lowerAssertOperands,
}

func lowerAssertOperands(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	for _, fn := range pkg.Funcs {
		if !fn.IsTest && !ir.TakesTest(fn) {
			continue
		}
		n := 0
		fn.Block = ir.RewriteBlocks(fn.Block, func(block []ir.Stmt) []ir.Stmt {
			out := block[:0:0]
			for _, s := range block {
				out = append(out, bindAsserted(pkg, s, &n)...)
			}
			return out
		})
	}
	return nil
}

func bindAsserted(pkg *ir.Package, s ir.Stmt, n *int) []ir.Stmt {
	cs, ok := s.(*ir.CallStmt)
	if !ok || !ir.IsTestCall(cs.Call, ir.TestAssertID) && !ir.IsTestCall(cs.Call, ir.TestMustID) || len(cs.Call.Args) != 2 {
		return []ir.Stmt{s}
	}
	cond, ok := cs.Call.Args[1].Value.(*ir.Binary)
	if !ok || !assertmsg.ShowsOperands(cond, assertmsg.Written(cs.AST)) || !callsImpure(pkg, cond) {
		return []ir.Stmt{s}
	}
	var out []ir.Stmt
	bind := func(name string, e ir.Expr) ir.Expr {
		if _, ok := e.(*ir.Literal); ok {
			return e
		}
		name += strconv.Itoa(*n)
		t := e.ExprType()
		sym := &ir.Var{Name: name, Type: t, Synthesized: true}
		out = append(out, &ir.LocalVar{Name: name, Type: t, Init: e, Sym: sym})
		return &ir.Ident{Name: name, Sym: ir.SymRef(sym), Type: t}
	}
	bound := *cond
	bound.Frozen = false
	bound.Left, bound.Right = bind("__left", cond.Left), bind("__right", cond.Right)
	*n++
	call, stmt := *cs.Call, *cs
	call.Frozen, stmt.Frozen = false, false
	call.Args = append([]ir.CallArg(nil), call.Args...)
	call.Args[1].Value = &bound
	stmt.Call = &call
	return append(out, &stmt)
}

func callsImpure(pkg *ir.Package, e ir.Expr) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		c, ok := n.(*ir.Call)
		if !ok {
			return nil
		}
		if fn := c.Func.In(pkg); fn == nil || fn.Purity != ir.PurityPure {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}
