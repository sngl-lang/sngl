package lower

import (
	"slices"
	"strconv"
	"sync"

	"duckfam.us/sngl/ir"
)

// SnapshotOffloadedReads reads, before each `async.start`, the state its
// work reads -- a component's var or prop, or the package's -- into a local
// the work reads instead, so the goroutine reads no cell the drawing thread
// writes. What the work hands back through `async.do` runs on the drawing
// thread, and reads the state there.
//
// It runs after the build's second optimize, which is where it has to: the
// work passAsyncOffload moves is a call through a query's `fetch`, and the
// optimizer inlines the adapter's lambda into it only then, bringing the
// context it reads -- a fetch on gtk4 and fyne read the instance's
// `__ctx_server` while a render rewrote it. passAsyncOffload's own bindArgs
// copies the arguments it can see, which that read was not yet among.
//
// A cell the work writes is left alone: copying it would lose the write. So
// is one whose copy is not its value -- a list's copy shares what it holds,
// and bubbletea runs its work on a deep snapshot of the model for exactly
// that -- so only a scalar, a string, an enum or an option of one is copied.
func SnapshotOffloadedReads(pkg *ir.Package, feats Features) (copied bool) {
	if !passAsyncOffload.enabled(feats) {
		return false
	}
	locals := sync.OnceValue(func() map[ir.Symbol]bool {
		out := map[ir.Symbol]bool{}
		_ = ir.Walk(pkg, func(n ir.Node) error {
			if lv, ok := n.(*ir.LocalVar); ok && lv.Sym != nil {
				out[lv.Sym] = true
			}
			return nil
		})
		return out
	})
	props := map[ir.Symbol]bool{}
	for _, c := range pkg.Components {
		for p := range c.ValueProps() {
			if p.Sym != nil {
				props[p.Sym] = true
			}
		}
	}
	shared := func(sym ir.Symbol) bool {
		if !copiedWhole(pkg, sym.SymType()) {
			return false
		}
		switch s := sym.(type) {
		case *ir.Var:
			return !locals()[s]
		case *ir.Param:
			return props[s]
		}
		return false
	}
	n := 0
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		if !slices.ContainsFunc(stmts, func(s ir.Stmt) bool { return startWork(pkg, s) != nil }) {
			return stmts
		}
		var out []ir.Stmt
		for _, s := range stmts {
			work := startWork(pkg, s)
			if work == nil {
				out = append(out, s)
				continue
			}
			reads, written := offloadedReads(pkg, work.Block, shared)
			copies := map[ir.Symbol]*ir.Var{}
			for _, sym := range reads {
				if written[sym] {
					continue
				}
				name := "__async_read" + strconv.Itoa(n)
				n++
				v := &ir.Var{Name: name, Type: sym.SymType(), Synthesized: true}
				out = append(out,
					&ir.LocalVar{Name: name, Type: sym.SymType(), Init: &ir.Ident{Name: sym.SymName(), Type: sym.SymType(), Sym: ir.RefTo(sym)}, Sym: v},
					&ir.Assign{Target: &ir.Ident{Name: "_", Type: sym.SymType(), Synthesized: true}, Value: &ir.Ident{Name: name, Type: sym.SymType(), Sym: ir.SymRef(v), Synthesized: true}},
				)
				copies[sym] = v
			}
			if len(copies) > 0 {
				work.Block = readCopies(pkg, work.Block, copies)
			}
			out = append(out, s)
		}
		return out
	})
	return n > 0
}

// startWork is the function an `async.start` statement runs, or nil.
func startWork(pkg *ir.Package, s ir.Stmt) *ir.Func {
	cs, ok := s.(*ir.CallStmt)
	if !ok || cs.Call == nil || cs.Call.Func.In(pkg) == nil || cs.Call.Func.In(pkg).Intrinsic != AsyncStartIntrinsic || len(cs.Call.Args) == 0 {
		return nil
	}
	lam, ok := cs.Call.Args[0].Value.(*ir.Lambda)
	if !ok || lam.Func == nil {
		return nil
	}
	return lam.Func
}

func postedBack(pkg *ir.Package, n ir.Node) bool {
	c, ok := n.(*ir.Call)
	return ok && IsPost(c.Func.In(pkg))
}

// offloadedReads is the shared cells block reads off the drawing thread, in
// the order it first reads them, and those it writes.
func offloadedReads(pkg *ir.Package, block []ir.Stmt, shared func(ir.Symbol) bool) ([]ir.Symbol, map[ir.Symbol]bool) {
	var reads []ir.Symbol
	seen := map[ir.Symbol]bool{}
	written := map[ir.Symbol]bool{}
	_ = ir.Walk(block, func(n ir.Node) error {
		if postedBack(pkg, n) {
			return ir.SkipDir
		}
		switch x := n.(type) {
		case *ir.Assign:
			if sym := exprRoot(pkg, x.Target); sym != nil {
				written[sym] = true
			}
		case *ir.Ident:
			if x.Sym.In(pkg) != nil && shared(x.Sym.In(pkg)) && !seen[x.Sym.In(pkg)] {
				seen[x.Sym.In(pkg)] = true
				reads = append(reads, x.Sym.In(pkg))
			}
		}
		return nil
	})
	return reads, written
}

// readCopies points block's reads of each copied cell at its copy, leaving
// what an `async.do` runs on the drawing thread reading the cell. A read is
// replaced, not renamed: an updater's copy of a prop shares its leaf Idents
// with the build path, which renamed in place read the work's local.
func readCopies(pkg *ir.Package, block []ir.Stmt, copies map[ir.Symbol]*ir.Var) []ir.Stmt {
	_ = ir.Rewrite(block, func(n ir.Node) (ir.Node, error) {
		if postedBack(pkg, n) {
			return n, ir.SkipDir
		}
		if id, ok := n.(*ir.Ident); ok {
			if v, ok := copies[id.Sym.In(pkg)]; ok {
				cp := *id
				cp.Name, cp.Sym = v.Name, ir.SymRef(v)
				return &cp, nil
			}
		}
		return n, nil
	})
	return block
}

// copiedWhole reports whether a value of t is copied whole by the
// assignment a target writes for it.
func copiedWhole(pkg *ir.Package, t *ir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeString, ir.TypeInt, ir.TypeFloat, ir.TypeBool, ir.TypeUnit:
		return true
	case ir.TypeEnum:
		return ir.PayloadEnum(pkg, t) == nil
	case ir.TypeOption:
		return len(t.Elems) == 1 && copiedWhole(pkg, t.Elems[0])
	}
	return false
}
