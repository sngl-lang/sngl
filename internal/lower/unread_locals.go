package lower

import (
	"duckfam.us/sngl/ir"
)

// passUnreadLocals removes a local nothing reads, for a target that does not
// claim `unreadLocals`: Go refuses to declare one. A program may bind a value
// only for what computing it does, `var r = fetch(k)`, so a local bound to a
// call of a declared function, or of an intrinsic that waits -- a request --
// becomes the call, and one bound to a value
// whose evaluation changes nothing goes. Any other is left as written. A
// local only stored to is one nothing reads, and its stores go with it.
//
// Before ValueCopy, which wraps an initializer in the copy a store makes and
// so hides the call it was.
var passUnreadLocals = pass{
	name:    "UnreadLocals",
	enabled: func(f Features) bool { return !f.UnreadLocals },
	apply:   lowerUnreadLocals,
}

// DropUnreadLocals is passUnreadLocals again, for a local the fold after
// lowering left unread: a slot whose condition folded to false places nothing,
// and the cursor it would have placed by is read nowhere.
func DropUnreadLocals(pkg *ir.Package, f Features) error {
	if !passUnreadLocals.enabled(f) {
		return nil
	}
	return passUnreadLocals.apply(pkg, f, Options{})
}

func lowerUnreadLocals(pkg *ir.Package, _ Features, _ Options) error {
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		out := stmts[:0:0]
		for i := 0; i < len(stmts); i++ {
			s := stmts[i]
			lv, ok := s.(*ir.LocalVar)
			if !ok || lv.Sym == nil || lv.Init == nil {
				out = append(out, s)
				continue
			}
			call, isCall := lv.Init.(*ir.Call)
			// An intrinsic may be an operator no host writes as a
			// statement, but not one that waits: a request is a call.
			asCall := isCall && call.Func.In(pkg) != nil && (call.Func.In(pkg).Intrinsic == "" || call.Func.In(pkg).IsAsync)
			if !ir.Reevaluable(lv.Init) && !asCall {
				out = append(out, s)
				continue
			}
			rest := stmts[i+1:]
			if readsSym(pkg, rest, lv.Sym) {
				if !onlyStores(pkg, rest, lv.Sym) {
					out = append(out, s)
					continue
				}
				stmts = append(stmts[:i+1:i+1], dropStores(pkg, rest, lv.Sym)...)
			}
			if !ir.Reevaluable(lv.Init) {
				out = append(out, &ir.CallStmt{Call: call})
			}
		}
		return out
	})
	return nil
}

// onlyStores reports whether every naming of sym in stmts is the target of an
// assignment whose value changes nothing: a local only ever stored to, which
// Go refuses as it does one never named.
func onlyStores(pkg *ir.Package, stmts []ir.Stmt, sym ir.Symbol) bool {
	names, stores := 0, 0
	_ = ir.Walk(stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if x.Sym.In(pkg) == sym {
				names++
			}
		case *ir.Assign:
			if storesTo(pkg, x, sym) && ir.Reevaluable(x.Value) && !readsSym(pkg, []ir.Stmt{&ir.Return{Value: x.Value}}, sym) {
				stores++
			}
		}
		return nil
	})
	return names == stores
}

func storesTo(pkg *ir.Package, a *ir.Assign, sym ir.Symbol) bool {
	id, ok := a.Target.(*ir.Ident)
	return ok && id.Sym.In(pkg) == sym
}

func dropStores(pkg *ir.Package, stmts []ir.Stmt, sym ir.Symbol) []ir.Stmt {
	return ir.RewriteBlocks(stmts, func(block []ir.Stmt) []ir.Stmt {
		out := block[:0:0]
		for _, s := range block {
			if a, ok := s.(*ir.Assign); !ok || !storesTo(pkg, a, sym) {
				out = append(out, s)
			}
		}
		return out
	})
}

// readsSym reports whether stmts name sym.
func readsSym(pkg *ir.Package, stmts []ir.Stmt, sym ir.Symbol) bool {
	found := false
	_ = ir.Walk(stmts, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && id.Sym.In(pkg) == sym {
			found = true
		}
		return nil
	})
	return found
}
