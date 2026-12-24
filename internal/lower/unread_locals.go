package lower

import (
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passUnreadLocals removes a local nothing reads, for a target that does not
// claim `unreadLocals`: Go refuses to declare one. A program may bind a value
// only for what computing it does, `var r = fetch(k)`, so a local bound to a
// call of a declared function, or of an intrinsic that waits -- a request --
// becomes the call, one compared or converted from such calls becomes them, and
// one bound to a value whose evaluation changes nothing goes. Any other is left
// as written. A local only stored to is one nothing reads, and its stores go
// with it.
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

// A local may be read by none but another that goes.
func lowerUnreadLocals(pkg *ir.Package, _ Features, _ Options) error {
	for dropUnreadLocals(pkg) {
	}
	return nil
}

func dropUnreadLocals(pkg *ir.Package) bool {
	dropped := false
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		out := stmts[:0:0]
		for i := 0; i < len(stmts); i++ {
			s := stmts[i]
			if test, ok := s.(*ir.If); ok && len(test.Body) == 0 && len(test.Else) == 0 && !test.Guarded() {
				if kept, ok := effectsOf(pkg, test.Cond); ok {
					out = append(out, kept...)
					dropped = true
					continue
				}
			}
			lv, ok := s.(*ir.LocalVar)
			// A rebuild reads an instance's place by name, from a handler.
			if !ok || lv.Sym == nil || strings.HasSuffix(lv.Name, ir.InstancePlaceName("")) {
				out = append(out, s)
				continue
			}
			kept, ok := effectsOf(pkg, lv.Init)
			if !ok {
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
			out = append(out, kept...)
			dropped = true
		}
		return out
	})
	return dropped
}

// effectsOf is the statements that do what evaluating e does beside its value,
// and whether e comes apart into them.
func effectsOf(pkg *ir.Package, e ir.Expr) ([]ir.Stmt, bool) {
	if e == nil || silent(pkg, e) {
		return nil, true
	}
	switch x := e.(type) {
	case *ir.Call:
		// An intrinsic may be an operator no host writes as a statement, but
		// not one that waits: a request is a call.
		fn := x.Func.In(pkg)
		if fn == nil || fn.Intrinsic != "" && !fn.IsAsync {
			return nil, false
		}
		return []ir.Stmt{&ir.CallStmt{Call: x}}, true
	case *ir.Conversion:
		return effectsOf(pkg, x.Operand)
	case *ir.Unary:
		return effectsOf(pkg, x.Operand)
	case *ir.Select:
		if x.Operand != nil && x.Ref == ir.RefNone {
			return effectsOf(pkg, x.Operand)
		}
	case *ir.Binary:
		if x.Op == ast.BinAnd || x.Op == ast.BinOr {
			return nil, false
		}
		left, ok := effectsOf(pkg, x.Left)
		if !ok {
			return nil, false
		}
		right, ok := effectsOf(pkg, x.Right)
		return append(left, right...), ok
	}
	return nil, false
}

// silent reports whether evaluating e does nothing beside answering. A function
// calling a native nothing describes is read-only as far as the program's state
// goes, and may still do anything to the host; one that waits holds up what
// follows it, whatever it answers.
func silent(pkg *ir.Package, e ir.Expr) bool {
	switch e.(type) {
	case *ir.Literal, *ir.Ident:
		return true
	}
	return ir.Reevaluable(e) && callsAreSilent(pkg, e, nil)
}

func callsAreSilent(pkg *ir.Package, root any, seen map[*ir.Func]bool) bool {
	ok := true
	_ = ir.Walk(root, func(n ir.Node) error {
		c, isCall := n.(*ir.Call)
		if !isCall {
			return nil
		}
		fn := c.Func.In(pkg)
		switch {
		case fn == nil:
		case fn.IsAsync:
			ok = false
		case fn.Purity == ir.PurityPure || fn.Intrinsic != "" || fn.ReturnCAlias.IsCHeld() || seen[fn]:
		case len(fn.Block) == 0:
			ok = fn.Purity == ir.PurityReadonly
		default:
			if seen == nil {
				seen = map[*ir.Func]bool{}
			}
			seen[fn] = true
			ok = callsAreSilent(pkg, fn.Block, seen)
		}
		if !ok {
			return ir.SkipAll
		}
		return nil
	})
	return ok
}

// onlyStores reports whether every naming of sym in stmts is the target of an
// assignment effectsOf takes apart: a local only ever stored to, which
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
			if !storesTo(pkg, x, sym) || readsSym(pkg, []ir.Stmt{&ir.Return{Value: x.Value}}, sym) {
				return nil
			}
			if _, ok := effectsOf(pkg, x.Value); ok {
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
			a, ok := s.(*ir.Assign)
			if !ok || !storesTo(pkg, a, sym) {
				out = append(out, s)
				continue
			}
			kept, _ := effectsOf(pkg, a.Value)
			out = append(out, kept...)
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
