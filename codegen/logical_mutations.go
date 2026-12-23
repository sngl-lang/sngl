package codegen

import (
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// LogicalMutations returns block with its DOM patches removed, and the locals
// only they read, leaving the state mutations and every other statement. A DOM patch is an ir.Assign whose
// target is a field Select on an element-ref ident (`__n0.value = ...`) -- the
// lowered client-side patch, which has no place in code a server runs.
//
// It is what a route-mode server is handed of a handler (HTTPAction) and of
// every function it carries: a function a handler calls was lowered for the
// page too, and its patches name nodes no server holds.
func LogicalMutations(block []ir.Stmt) []ir.Stmt {
	out := make([]ir.Stmt, 0, len(block))
	for _, s := range block {
		if IsDOMPatchStmt(s) {
			continue
		}
		// A patch inside a block is the page's too -- the catch block the
		// window's boundary makes of a handler that may raise, a branch. The
		// block is copied, since the page's half of the handler keeps it.
		switch n := s.(type) {
		case *ir.If:
			cp := *n
			cp.Body, cp.Else = LogicalMutations(n.Body), LogicalMutations(n.Else)
			s = &cp
		case *ir.For:
			cp := *n
			cp.Body, cp.Else = LogicalMutations(n.Body), LogicalMutations(n.Else)
			s = &cp
		case *ir.Match:
			cp := *n
			cp.Arms = make([]*ir.MatchArm, len(n.Arms))
			for i, arm := range n.Arms {
				a := *arm
				a.Body = LogicalMutations(arm.Body)
				cp.Arms[i] = &a
			}
			s = &cp
		}
		out = append(out, s)
	}
	return withoutUnreadLocals(out)
}

// withoutUnreadLocals drops each local nothing after it reads, or where its
// initializer does something besides reading or a statement still sets it,
// reads it into the blank: a host may refuse a local declared and not used.
func withoutUnreadLocals(block []ir.Stmt) []ir.Stmt {
	for i := len(block) - 1; i >= 0; i-- {
		v, ok := block[i].(*ir.LocalVar)
		if !ok || v.Sym == nil {
			continue
		}
		read, written := localUses(block[i+1:], v.Name)
		switch {
		case read:
		case written || v.Init != nil && ir.HasEffects(v.Init):
			block = slices.Insert(block, i+1, ir.Stmt(&ir.Assign{
				Target: &ir.Ident{Name: "_", Type: v.Type},
				Op:     ast.AssignSet,
				Value:  &ir.Ident{Name: v.Name, Sym: ir.SymRef(v.Sym), Type: v.Type},
			}))
		default:
			block = slices.Delete(block, i, i+1)
		}
	}
	return block
}

func localUses(stmts []ir.Stmt, name string) (read, written bool) {
	set := map[*ir.Ident]bool{}
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		if a, ok := s.(*ir.Assign); ok && a.Op == ast.AssignSet {
			if id, ok := a.Target.(*ir.Ident); ok && id.Name == name {
				set[id], written = true, true
			}
		}
		return nil
	})
	_ = ir.Walk(stmts, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && id.Name == name && !set[id] {
			read = true
			return ir.SkipAll
		}
		return nil
	})
	return read, written
}

// IsDOMPatchStmt reports whether s is a lowered DOM-patch assignment
// (assignment to a field on an element-ref ident).
func IsDOMPatchStmt(s ir.Stmt) bool {
	a, ok := s.(*ir.Assign)
	if !ok {
		return false
	}
	sel, ok := a.Target.(*ir.Select)
	if !ok {
		return false
	}
	id, ok := sel.Operand.(*ir.Ident)
	return ok && id.IsElementRef
}
