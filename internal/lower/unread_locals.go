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
		var all *localUses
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
			if all == nil {
				all = countLocalUses(pkg, stmts[i:])
			}
			uses := all.after(lv, rest)
			if uses.names != uses.stores {
				out = append(out, s)
				continue
			}
			if uses.names > 0 {
				stmts = append(stmts[:i+1:i+1], all.dropStores(rest, lv.Sym)...)
			}
			if !ir.Reevaluable(lv.Init) {
				out = append(out, &ir.CallStmt{Call: call})
			} else {
				all.count([]ir.Stmt{s}, -1)
			}
		}
		return out
	})
	return nil
}

// symUses is how often a symbol is named, and how many of those are the target
// of an assignment whose value changes nothing. A local whose every naming is
// one is only ever stored to, which Go refuses as it does one never named.
type symUses struct{ names, stores int }

// localUses is the uses of every symbol a block names, counted in one walk:
// asking the rest of the block about each local in turn walked a long one
// once for each it binds. It is kept true as the pass drops statements.
//
// A block's and not the package's: a record's constructor binds the symbol
// its setters take as their parameter (placerecords.go), so a count over
// more than the local's scope finds uses that are not of the local.
type localUses struct {
	pkg  *ir.Package
	uses map[ir.Symbol]symUses
	// bound is how many statements bind each local. A body inlined twice
	// binds one symbol in each copy, and the count cannot tell them apart.
	bound map[ir.Symbol]int
}

func countLocalUses(pkg *ir.Package, block []ir.Stmt) *localUses {
	u := &localUses{pkg: pkg, uses: map[ir.Symbol]symUses{}, bound: map[ir.Symbol]int{}}
	u.count(block, 1)
	return u
}

// count adds what root names, by times over.
func (u *localUses) count(root any, by int) {
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil {
				u.bound[x.Sym] += by
			}
		case *ir.Ident:
			if sym := x.Sym.In(u.pkg); sym != nil {
				c := u.uses[sym]
				c.names += by
				u.uses[sym] = c
			}
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok && id.Sym.In(u.pkg) != nil && droppable(u.pkg, x, id.Sym.In(u.pkg)) {
				c := u.uses[id.Sym.In(u.pkg)]
				c.stores += by
				u.uses[id.Sym.In(u.pkg)] = c
			}
		}
		return nil
	})
}

// after is the uses of the local lv binds in rest, the statements it is in
// scope for: every use in the block but those in its own initializer.
func (u *localUses) after(lv *ir.LocalVar, rest []ir.Stmt) symUses {
	if u.bound[lv.Sym] != 1 {
		return usesOf(u.pkg, rest, lv.Sym)
	}
	c := u.uses[lv.Sym]
	if c.names > 0 {
		own := usesOf(u.pkg, lv.Init, lv.Sym)
		c.names -= own.names
		c.stores -= own.stores
	}
	return c
}

func (u *localUses) dropStores(stmts []ir.Stmt, sym ir.Symbol) []ir.Stmt {
	return ir.RewriteBlocks(stmts, func(block []ir.Stmt) []ir.Stmt {
		out := block[:0:0]
		for _, s := range block {
			if a, ok := s.(*ir.Assign); ok && storesTo(u.pkg, a, sym) {
				u.count([]ir.Stmt{s}, -1)
				continue
			}
			out = append(out, s)
		}
		return out
	})
}

// usesOf is the uses of sym in root alone.
func usesOf(pkg *ir.Package, root any, sym ir.Symbol) symUses {
	var c symUses
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if x.Sym.In(pkg) == sym {
				c.names++
			}
		case *ir.Assign:
			if storesTo(pkg, x, sym) && droppable(pkg, x, sym) {
				c.stores++
			}
		}
		return nil
	})
	return c
}

func storesTo(pkg *ir.Package, a *ir.Assign, sym ir.Symbol) bool {
	id, ok := a.Target.(*ir.Ident)
	return ok && id.Sym.In(pkg) == sym
}

// droppable reports whether a, a store to sym, changes nothing but sym and
// does not read it.
func droppable(pkg *ir.Package, a *ir.Assign, sym ir.Symbol) bool {
	return ir.Reevaluable(a.Value) && !readsSym(pkg, []ir.Stmt{&ir.Return{Value: a.Value}}, sym)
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
