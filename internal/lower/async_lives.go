package lower

import "duckfam.us/sngl/ir"

// start runs bg off the loop, handing the runtime the lifetimes its requests
// are made under, which bound declares ahead of it.
func (st *offloadState) start(bg, bound []ir.Stmt) ir.Stmt {
	s := callStmt(AsyncStartIntrinsic, closure(bg))
	if !st.workOnLoop {
		for _, life := range st.lives(bg, bound) {
			s.Call.Args = append(s.Call.Args, ir.CallArg{Value: &ir.Select{Operand: life, Field: "_id", Type: ir.TypInt}})
		}
	}
	return s
}

// lives is each lifetime a call in bg is handed, or nil where one never ends
// or cannot be read before bg starts.
func (st *offloadState) lives(bg, bound []ir.Stmt) []ir.Expr {
	inits := map[ir.Symbol]ir.Expr{}
	for _, s := range bound {
		if lv, ok := s.(*ir.LocalVar); ok && lv.Sym != nil {
			inits[lv.Sym] = lv.Init
		}
	}
	changes := map[ir.Symbol]bool{}
	loops := false
	_ = ir.Walk(bg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil {
				changes[x.Sym] = true
			}
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok {
				changes[id.Sym.In(st.pkg)] = true
			}
		case *ir.For:
			loops = true
		}
		return nil
	})
	var out []ir.Expr
	seen := map[ir.Symbol]bool{}
	known := true
	_ = ir.Walk(bg, func(n ir.Node) error {
		if _, ok := n.(*ir.Lambda); ok {
			return ir.SkipDir
		}
		c, ok := n.(*ir.Call)
		if !ok || !st.callWaits(c) {
			return nil
		}
		for _, a := range c.Args {
			if a.Value == nil || !ir.IsLifetime(st.pkg, a.Value.ExprType()) {
				continue
			}
			id, ok := a.Value.(*ir.Ident)
			if !ok {
				known = false
				return ir.SkipAll
			}
			sym := id.Sym.In(st.pkg)
			switch x := sym.(type) {
			case *ir.Var:
				known = known && !changes[sym] && !(loops && st.state[x]) && !never(inits[sym])
			case *ir.Param:
				known = known && !changes[sym]
			default:
				known = false
			}
			if !known {
				return ir.SkipAll
			}
			if !seen[sym] {
				seen[sym] = true
				out = append(out, ir.CloneExpr(id))
			}
		}
		return nil
	})
	if !known {
		return nil
	}
	return out
}

// never reports whether e is `async.forever`, which no page ends.
func never(e ir.Expr) bool { return e != nil && ir.IsConst(e) }
