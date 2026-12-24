package lower

import (
	"maps"
	"slices"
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

func lowerUnreadLocals(pkg *ir.Package, _ Features, _ Options) error {
	d := &localDropper{pkg: pkg, silent: map[*ir.Func]bool{}, again: true}
	for d.again {
		d.again = false
		ir.RewriteBlocks(pkg, d.block)
	}
	return nil
}

type localDropper struct {
	pkg *ir.Package
	// silent is the functions known to do nothing beside answering.
	silent map[*ir.Func]bool
	// again is set by a store dropped, which may leave a block already passed
	// a local nothing reads.
	again bool
}

// block is stmts without the locals nothing in it reads. A local may be read by
// none but another that goes.
func (d *localDropper) block(stmts []ir.Stmt) []ir.Stmt {
	if !slices.ContainsFunc(stmts, func(s ir.Stmt) bool { return d.local(s) != nil || emptyTest(s) != nil }) {
		return stmts
	}
	var uses *localUses
	for {
		out, dropped := d.sweep(stmts, &uses)
		if !dropped {
			return stmts
		}
		stmts = out
	}
}

func (d *localDropper) sweep(stmts []ir.Stmt, all **localUses) (out []ir.Stmt, dropped bool) {
	drop := func(i int, e ir.Expr) {
		if !dropped {
			out = slices.Clone(stmts[:i])
		}
		dropped = true
		kept, _ := effectsOf(d.pkg, e)
		if *all != nil {
			(*all).count(stmts[i:i+1], -1)
			(*all).count(kept, 1)
		}
		out = append(out, kept...)
	}
	for i := 0; i < len(stmts); i++ {
		s := stmts[i]
		if test := emptyTest(s); test != nil && d.apart(test.Cond) {
			drop(i, test.Cond)
			continue
		}
		if lv := d.local(s); lv != nil {
			if *all == nil {
				*all = d.countUses(stmts)
			}
			if uses := (*all).after(lv, stmts[i+1:]); uses.names == uses.stores {
				drop(i, lv.Init)
				if uses.names > 0 {
					d.again = true
					stmts = append(stmts[:i+1:i+1], (*all).dropStores(stmts[i+1:], lv.Sym)...)
				}
				continue
			}
		}
		if dropped {
			out = append(out, s)
		}
	}
	return out, dropped
}

// local is s, a local that could go were it read nowhere, or nil.
func (d *localDropper) local(s ir.Stmt) *ir.LocalVar {
	lv, ok := s.(*ir.LocalVar)
	// A rebuild reads an instance's place by name, from a handler.
	if !ok || lv.Sym == nil || strings.HasSuffix(lv.Name, ir.InstancePlaceName("")) || !d.apart(lv.Init) {
		return nil
	}
	return lv
}

// emptyTest is s, an if that does nothing either way, or nil.
func emptyTest(s ir.Stmt) *ir.If {
	if test, ok := s.(*ir.If); ok && len(test.Body) == 0 && len(test.Else) == 0 && !test.Guarded() {
		return test
	}
	return nil
}

// apart reports whether e comes apart into statements, as effectsOf takes it.
func (d *localDropper) apart(e ir.Expr) bool {
	switch x := e.(type) {
	case nil, *ir.Literal, *ir.Ident:
		return true
	case *ir.Call:
		if fn := x.Func.In(d.pkg); fn != nil && (fn.Intrinsic == "" || fn.IsAsync) {
			return true
		}
	case *ir.Conversion:
		return d.apart(x.Operand)
	case *ir.Unary:
		return d.apart(x.Operand)
	case *ir.Select:
		if x.Operand != nil && x.Ref == ir.RefNone {
			return d.apart(x.Operand)
		}
	case *ir.Binary:
		if x.Op != ast.BinAnd && x.Op != ast.BinOr {
			return d.apart(x.Left) && d.apart(x.Right)
		}
	}
	return ir.Reevaluable(e) && callsAreSilent(d.pkg, e, d.silent)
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
	return ir.Reevaluable(e) && onlySilentCalls(pkg, e, nil, map[*ir.Func]bool{})
}

// callsAreSilent adds to known the functions it finds silent.
func callsAreSilent(pkg *ir.Package, root any, known map[*ir.Func]bool) bool {
	met := map[*ir.Func]bool{}
	if !onlySilentCalls(pkg, root, known, met) {
		return false
	}
	maps.Copy(known, met)
	return true
}

func onlySilentCalls(pkg *ir.Package, root any, known, met map[*ir.Func]bool) bool {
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
		case fn.Purity == ir.PurityPure || fn.Intrinsic != "" || fn.ReturnCAlias.IsCHeld() || known[fn] || met[fn]:
		case len(fn.Block) == 0:
			ok = fn.Purity == ir.PurityReadonly
		default:
			met[fn] = true
			ok = onlySilentCalls(pkg, fn.Block, known, met)
		}
		if !ok {
			return ir.SkipAll
		}
		return nil
	})
	return ok
}

// symUses is how often a symbol is named, and how many of those are the target
// of an assignment effectsOf takes apart. A local whose every naming is
// one is only ever stored to, which Go refuses as it does one never named.
//
// bound is how many statements bind it. A body inlined twice binds one symbol
// in each copy, and the count cannot tell them apart.
type symUses struct{ names, stores, bound int }

// localUses is the uses of every symbol a block names, counted in one walk:
// asking the rest of the block about each local in turn walked a long one
// once for each it binds. It is kept true as the pass drops statements.
//
// A block's and not the package's: a record's constructor binds the symbol
// its setters take as their parameter (placerecords.go), so a count over
// more than the local's scope finds uses that are not of the local.
type localUses struct {
	*localDropper
	uses map[ir.Symbol]*symUses
}

func (d *localDropper) countUses(block []ir.Stmt) *localUses {
	u := &localUses{localDropper: d, uses: map[ir.Symbol]*symUses{}}
	for _, s := range block {
		if lv := d.local(s); lv != nil {
			u.uses[lv.Sym] = &symUses{}
		}
	}
	u.count(block, 1)
	return u
}

// count adds what root names, by times over.
func (u *localUses) count(root []ir.Stmt, by int) {
	if len(root) == 0 {
		return
	}
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if c := u.uses[x.Sym]; c != nil {
				c.bound += by
			}
		case *ir.Ident:
			if c := u.uses[x.Sym.In(u.pkg)]; c != nil {
				c.names += by
			}
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok {
				sym := id.Sym.In(u.pkg)
				if c := u.uses[sym]; c != nil && u.droppable(x, sym) {
					c.stores += by
				}
			}
		}
		return nil
	})
}

// after is the uses of the local lv binds in rest, the statements it is in
// scope for: every use in the block but those in its own initializer.
func (u *localUses) after(lv *ir.LocalVar, rest []ir.Stmt) symUses {
	c := *u.uses[lv.Sym]
	if c.bound != 1 {
		return u.usesOf(rest, lv.Sym)
	}
	if c.names > 0 {
		own := u.usesOf(lv.Init, lv.Sym)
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
				kept, _ := effectsOf(u.pkg, a.Value)
				u.count([]ir.Stmt{s}, -1)
				u.count(kept, 1)
				out = append(out, kept...)
				continue
			}
			out = append(out, s)
		}
		return out
	})
}

// usesOf is the uses of sym in root alone.
func (d *localDropper) usesOf(root any, sym ir.Symbol) symUses {
	var c symUses
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if x.Sym.In(d.pkg) == sym {
				c.names++
			}
		case *ir.Assign:
			if storesTo(d.pkg, x, sym) && d.droppable(x, sym) {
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

// droppable reports whether a, a store to sym, comes apart into what its value
// does (effectsOf) and does not read sym.
func (d *localDropper) droppable(a *ir.Assign, sym ir.Symbol) bool {
	return d.apart(a.Value) && !readsSym(d.pkg, a.Value, sym)
}

// readsSym reports whether root names sym.
func readsSym(pkg *ir.Package, root any, sym ir.Symbol) bool {
	found := false
	_ = ir.Walk(root, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && id.Sym.In(pkg) == sym {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}
