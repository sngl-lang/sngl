package lower

import (
	"duckfam.us/sngl/ir"
)

// imperativeBlocks returns every imperative block in pkg, in a stable order:
// the bodies that run as a statement stream, as opposed to a view body, which
// describes a tree.
//
// The distinction is the one passCSE documents at length and passForElse
// repeats: a target with no host language can hold a statement in a function,
// a handler or a timer, and cannot hold one in a view body -- static html
// writes markup, and a temp declared beside a node is not something markup can
// express. A pass that introduces a statement asks for these blocks and gets
// no view body among them.
//
// A view body is still walked, for the handlers hanging off the nodes in it
// and for nothing else. A pass that may put a statement in a view body asks
// allBlocks instead.
//
// That view descent is hand-written where the rest of lowering uses ir.Walk,
// because a caller needs the *address* of a statement list, which no node
// visit hands back, and because the split above is no filter over that walk.
//
// Lambda bodies come last, and come from ir.Walk rather than from a second
// hand-written descent: a lambda can sit in any expression, and the base
// traversal already knows where every expression is. They overlap the blocks
// above -- a lambda written inside a function body is reachable both ways --
// so a caller must be idempotent over a block it has already rewritten. Both
// current callers are: a loop whose else has been desugared no longer has one,
// and a call already bound to a temp is no longer made twice.
//
// This exists as one function because it was written twice. The second copy
// was byte-identical to the first and both were wrong in the same way for a
// while: neither reached a handler body on android, whose primitives declare
// the callback as a prop, so the body is a lambda in the node's props and the
// node's Handlers slice is empty.
func imperativeBlocks(pkg *ir.Package) []*[]ir.Stmt {
	return collectBlocks(pkg, true, false)
}

// allBlocks is imperativeBlocks plus the view-body statement lists themselves.
// passEffect wants those: a settle call goes after the write that moved a
// bracket's key list, and a write can sit in a view body -- one there is a
// statement every backend already emits, since that is where the pass puts the
// program's first settle.
func allBlocks(pkg *ir.Package) []*[]ir.Stmt {
	return collectBlocks(pkg, true, true)
}

// viewBlocks is the complement of imperativeBlocks: view-body statement lists
// alone. A pass reaching both would desugar one for-else twice.
func viewBlocks(pkg *ir.Package) []*[]ir.Stmt {
	return collectBlocks(pkg, false, true)
}

func collectBlocks(pkg *ir.Package, imperative, views bool) []*[]ir.Stmt {
	if pkg == nil {
		return nil
	}
	c := &blockCollector{imperative: imperative, views: views, seen: map[*[]ir.Stmt]bool{}}
	for _, f := range pkg.Funcs {
		c.addImperative(&f.Block)
	}
	// The order is ir.Owners' now rather than this file's, and it is
	// observable: passCSE and passForElse name their temps __cseN/__ranN off
	// the position a block holds here.
	for _, o := range ir.Owners(pkg) {
		c.owner(o)
	}
	if imperative {
		// A per-call `@error(e) { … }` is a handler body like a node's, held
		// by the call rather than a node, so no view descent finds it. Left
		// out, no pass lowered its statements: a release never reached one,
		// and the Go printer was handed a call the inliner never saw.
		_ = ir.Walk(pkg, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Lambda:
				if x.Func != nil {
					c.add(&x.Func.Block)
				}
			case *ir.Call:
				if x.ErrorHandler != nil {
					c.add(&x.ErrorHandler.Block)
				}
			}
			return nil
		})
	}
	return c.out
}

// blockCollector gathers block pointers once each. The dedupe is what lets a
// caller that is not idempotent use these: a handler body reached both through
// its node and as a lambda in that node's props is one block, not two.
type blockCollector struct {
	out        []*[]ir.Stmt
	seen       map[*[]ir.Stmt]bool
	imperative bool
	views      bool
}

func (c *blockCollector) addImperative(b *[]ir.Stmt) {
	if !c.imperative {
		return
	}
	c.add(b)
}

func (c *blockCollector) add(b *[]ir.Stmt) {
	if b == nil || c.seen[b] {
		return
	}
	c.seen[b] = true
	c.out = append(c.out, b)
}

// owner covers one declaration's imperative blocks: its own functions, the
// handlers on its vars, its own @error, and the handlers hanging off the nodes
// in its view -- a timer's @tick among them, the timer primitive being an
// ordinary node.
func (c *blockCollector) owner(o ir.Owner) {
	for _, f := range o.Funcs {
		c.addImperative(&f.Block)
	}
	c.viewIn(o.Body)
}

// viewIn walks a view body for the handler bodies it hosts, and for the body's
// own statement lists when the caller asked for those too.
func (c *blockCollector) viewIn(stmts *[]ir.Stmt) {
	if stmts == nil {
		return
	}
	if c.views {
		c.add(stmts)
	}
	for _, s := range *stmts {
		// A statement's own handler bodies first, then what it holds: the
		// order numbers a temp passCSE binds.
		switch n := s.(type) {
		case *ir.NodeInst:
			for h := range n.Handlers() {
				c.addImperative(&h.Func().Block)
			}
		case *ir.ErrorBoundary:
			// The boundary's own @error handler, which is a handler body like
			// any other -- ir.Walk reaches it and analyzeCaptures walks it, so
			// leaving it out here was an inconsistency rather than a rule.
			if n.Handler != nil {
				c.addImperative(&n.Handler.Block)
			}
		}
		// Slot content -- a population, a slot insertion's fallback and its
		// entries' populations -- is a view body the caller wrote, so the
		// handlers on it are the caller's imperative blocks like any other.
		for _, b := range ir.ViewBlocks(s) {
			c.viewIn(b)
		}
	}
}

// declCounter numbers a pass's temps by the declaration a block belongs to: a
// component, with the functions, handlers and lambdas in it, or a package
// function with its lambdas. A name numbered across the package depends on
// what the build lowered before it, so a library function would spell its
// temps differently in each program that reaches it; numbered here it depends
// on the function alone.
//
// Each of a declaration's blocks is one scope as far as the numbering goes,
// so a lambda's temps never shadow the ones of the block it is written in.
//
// Which declaration that is takes a walk of the package to say, made when a
// pass first asks for a number: most passes that may bind a temp bind none in
// most builds, and a build has ten of them.
type declCounter struct {
	pkg   *ir.Package
	owner map[*[]ir.Stmt]any
	n     map[any]int
	cur   *[]ir.Stmt
}

func newDeclCounter(pkg *ir.Package) *declCounter {
	return &declCounter{pkg: pkg, n: map[any]int{}}
}

// declOwners is the declaration each block of pkg belongs to.
func declOwners(pkg *ir.Package) map[*[]ir.Stmt]any {
	owner := map[*[]ir.Stmt]any{}
	if pkg == nil {
		return owner
	}
	var view func(b *[]ir.Stmt, key any)
	mark := func(b *[]ir.Stmt, key any) {
		if b == nil {
			return
		}
		if _, ok := owner[b]; !ok {
			owner[b] = key
		}
	}
	under := func(root any, key any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Lambda:
				if x.Func != nil {
					mark(&x.Func.Block, key)
				}
			case *ir.Call:
				if x.ErrorHandler != nil {
					mark(&x.ErrorHandler.Block, key)
				}
			case *ir.NodeInst:
				mark(&x.Children, key)
				for h := range x.Handlers() {
					mark(&h.Func().Block, key)
				}
			case *ir.ErrorBoundary:
				if x.Handler != nil {
					mark(&x.Handler.Block, key)
				}
			}
			return nil
		})
	}
	view = func(b *[]ir.Stmt, key any) {
		if b == nil {
			return
		}
		mark(b, key)
		for _, s := range *b {
			under(s, key)
			for _, k := range ir.ViewBlocks(s) {
				view(k, key)
			}
		}
	}
	for _, o := range ir.Owners(pkg) {
		if o.Comp == nil {
			continue
		}
		for _, f := range o.Funcs {
			mark(&f.Block, o.Comp)
			under(f, o.Comp)
		}
		view(o.Body, o.Comp)
	}
	for _, f := range pkg.Funcs {
		mark(&f.Block, f)
		under(f, f)
	}
	// What is left is the package's own: its body, and its vars' handlers.
	for _, o := range ir.Owners(pkg) {
		if o.Comp == nil {
			view(o.Body, pkg)
		}
	}
	return owner
}

// in says the temps numbered next are block's declaration's.
func (d *declCounter) in(block *[]ir.Stmt) { d.cur = block }

// decl is the declaration the block in was last told of belongs to.
func (d *declCounter) decl() any {
	if d.owner == nil {
		d.owner = declOwners(d.pkg)
	}
	return d.owner[d.cur]
}

// next is the current declaration's next number.
func (d *declCounter) next() int {
	decl := d.decl()
	n := d.n[decl]
	d.n[decl] = n + 1
	return n
}
