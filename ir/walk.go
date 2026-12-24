package ir

import (
	"fmt"
	"reflect"
	"sync/atomic"
)

// nodeVisits counts the nodes every walk has visited (NodeVisits), added to
// once a walk.
var nodeVisits atomic.Int64

// NodeVisits is how many nodes Walk, Rewrite and their kin have visited since
// the process began: what a build's walks cost, in a number that is the same
// on a busy machine and an idle one (TestAllocBudget).
func NodeVisits() int64 { return nodeVisits.Load() }

// Walk visits every node reachable from root in pre-order, read-only: the
// callback cannot replace nodes. It reaches exactly what Rewrite reaches, in
// the same order and under the same SkipDir/SkipAll rules -- see Rewrite for
// which slots are owned and which are references -- but writes nothing back.
//
// A slot is read after the visit of the node that holds it, so a callback may
// replace a node's own fields and the walk descends into what it put there,
// as Rewrite does. TestWalkMatchesRewrite pins the visit order against
// Rewrite's under no-op callbacks; TestWalkReadsSlotsAfterTheVisit pins the
// read-after-visit rule for Children, Props and an If's Body.
func Walk(root any, visit func(Node) error) error {
	w := walker{visit: visit}
	return w.run(root)
}

// WalkStmts is a read-only walk whose callback fires only on statements.
func WalkStmts(root any, fn func(Stmt) error) error {
	w := walker{visitStmt: fn}
	return w.run(root)
}

// WalkExprs is a read-only walk whose callback fires only on expressions.
func WalkExprs(root any, fn func(Expr) error) error {
	w := walker{visitExpr: fn}
	return w.run(root)
}

// WalkScoped is Walk handing the callback the DynScope each node stands
// under, starting from s. It visits what Walk visits, in the same order, plus
// the values a slot binder synthesizes; see RewriteScoped for the binders and
// for how SkipDir meets them. The values it binds are the ones written, not
// copies.
func WalkScoped(root any, s DynScope, visit func(Node, DynScope) error) error {
	w := walker{visitScoped: visit, scoped: true, scope: s}
	return w.run(root)
}

// walker is rewriter without the write-back. Exactly one of the visit funcs is
// set; a node the set one does not take is descended into.
type walker struct {
	visit       func(Node) error
	visitExpr   func(Expr) error
	visitStmt   func(Stmt) error
	visitScoped func(Node, DynScope) error
	// scoped turns the binders on, and scope is what the node being visited
	// stands under. A plain walk pays for neither.
	scoped bool
	scope  DynScope
	done   bool
	err    error
	n      int64 // nodes visited (NodeVisits)
}

func (w *walker) run(root any) error {
	w.root(root)
	nodeVisits.Add(w.n)
	return w.err
}

func (w *walker) control(err error) (descend bool) {
	switch {
	case err == nil:
		return true
	case err == SkipDir:
		return false
	case err == SkipAll:
		w.done = true
		return false
	default:
		w.err = err
		w.done = true
		return false
	}
}

func (w *walker) expr(e Expr) {
	if w.done || e == nil {
		return
	}
	w.n++
	switch {
	case w.visit != nil:
		if !w.control(w.visit(e)) {
			return
		}
	case w.visitExpr != nil:
		if !w.control(w.visitExpr(e)) {
			return
		}
	case w.visitScoped != nil:
		if !w.control(w.visitScoped(e, w.scope)) {
			return
		}
	}
	switch x := e.(type) {
	case *Binary:
		w.expr(x.Left)
		w.expr(x.Right)
	case *Unary:
		w.expr(x.Operand)
	case *Ternary:
		w.expr(x.Cond)
		w.expr(x.Then)
		w.expr(x.Else)
	case *MatchExpr:
		w.expr(x.Subject)
		for _, arm := range x.Arms {
			for _, p := range arm.Patterns {
				w.expr(p)
			}
			w.expr(arm.Value)
		}
	case *Call:
		w.expr(x.Receiver)
		w.expr(x.Callee)
		for i := range x.Args {
			w.expr(x.Args[i].Value)
		}
		if x.ErrorHandler != nil {
			w.fn(x.ErrorHandler)
		}
	case *Conversion:
		w.expr(x.Operand)
	case *CConvert:
		w.expr(x.Operand)
	case *Select:
		w.expr(x.Operand)
		w.expr(x.Via)
	case *Index:
		w.expr(x.Operand)
		w.expr(x.Idx)
	case *ListLit:
		for i := range x.Elems {
			w.expr(x.Elems[i])
		}
	case *MapLitIR:
		for i := range x.Entries {
			w.expr(x.Entries[i].Key)
			w.expr(x.Entries[i].Value)
		}
	case *StructLit:
		for i := range x.Fields {
			w.expr(x.Fields[i].Value)
		}
	case *Lambda:
		if x.Func != nil {
			w.fn(x.Func)
		}
	case *Spread:
		w.expr(x.Operand)
	case *Closure:
		if x.State != nil {
			w.expr(x.State)
		}
	case *Literal, *Ident, *ContextRead, *SlotEmpty:
	default:
		panic(fmt.Sprintf("ir.Walk: unhandled ir.Expr %T", x))
	}
}

func (w *walker) stmt(s Stmt) {
	if w.done || s == nil {
		return
	}
	w.n++
	// The slot binder answers for the component the walk found here, before
	// the visit: the table is of the program as the root scope saw it.
	var callee *Component
	if w.scoped {
		if n, ok := s.(*NodeInst); ok {
			callee = n.Component.In(w.scope)
		}
	}
	switch {
	case w.visit != nil:
		if !w.control(w.visit(s)) {
			return
		}
	case w.visitStmt != nil:
		if !w.control(w.visitStmt(s)) {
			return
		}
	case w.visitScoped != nil:
		if !w.control(w.visitScoped(s, w.scope)) {
			return
		}
	}
	switch n := s.(type) {
	case *NodeInst:
		for p := range n.ValueProps() {
			w.expr(p.Value)
		}
		outer := w.scope
		for h := range n.Handlers() {
			w.fn(h.Func())
			w.scope = outer
		}
		w.expr(n.Key)
		w.expr(n.Ref)
		w.expr(n.Record)
		w.expr(n.Start)
		if !w.scoped {
			w.stmts(n.Children)
			w.slots(n.Slots)
			break
		}
		w.scope = w.slotScope(outer, callee, "")
		w.stmts(n.Children)
		for _, name := range SlotNames(n.Slots) {
			if sc := n.Slots[name]; sc != nil {
				w.scope = w.slotScope(outer, callee, name)
				w.stmts(sc.Body)
			}
		}
		w.scope = outer
	case *CallStmt:
		if n.Call != nil {
			w.expr(n.Call)
		}
	case *Assign:
		w.expr(n.Target)
		w.expr(n.Value)
	case *Toggle:
		w.expr(n.Target)
	case *LocalVar:
		w.expr(n.Init)
		if n.CanvasNode != nil {
			w.stmts(n.CanvasNode.Children)
		}
	case *Return:
		w.expr(n.Value)
	case *If:
		w.expr(n.Cond)
		w.stmts(n.Body)
		w.stmts(n.Else)
		w.stmts(n.Finally)
	case *Match:
		w.expr(n.Subject)
		for _, arm := range n.Arms {
			for _, p := range arm.Patterns {
				w.expr(p)
			}
			w.stmts(arm.Body)
		}
	case *For:
		w.expr(n.Iter)
		w.expr(n.Identity)
		w.stmts(n.Body)
		w.stmts(n.Else)
	case *SlotInst:
		for i := range n.Args {
			w.expr(n.Args[i])
		}
		w.stmts(n.Children)
		w.slots(n.Slots)
	case *ErrorBoundary:
		if n.Handler != nil {
			w.fn(n.Handler)
		}
		w.stmts(n.Children)
		w.stmts(n.Failed)
	case *ContextProvider:
		w.expr(n.Value)
		outer := w.scope
		if w.scoped {
			w.scope = outer.Bind(n.Ref.In(outer), n.Value)
		}
		w.stmts(n.Children)
		w.scope = outer
	case *CanvasRedrawStmt, *Break, *Continue:
	default:
		panic(fmt.Sprintf("ir.Walk: unhandled ir.Stmt %T", n))
	}
}

// slots visits a node's slot populations by name, the order Rewrite uses.
// One population is the common case and needs no sorted copy of the keys.
func (w *walker) slots(slots map[string]*SlotContent) {
	switch len(slots) {
	case 0:
		return
	case 1:
		for _, sc := range slots {
			if sc != nil {
				w.stmts(sc.Body)
			}
		}
		return
	}
	for _, name := range SlotNames(slots) {
		if sc := slots[name]; sc != nil {
			w.stmts(sc.Body)
		}
	}
}

// slotScope is the slot binder: s overridden by what callee wraps slot in,
// each value visited under s, where it was written, and bound as written.
func (w *walker) slotScope(s DynScope, callee *Component, slot string) DynScope {
	out := s
	for _, sb := range s.slotEnv(callee, slot) {
		w.scope = s
		w.expr(sb.value)
		out = out.bindIn(sb.ctx, sb.value, s)
	}
	return out
}

func (w *walker) stmts(stmts []Stmt) {
	for i := range stmts {
		if w.done {
			break
		}
		if !w.scoped {
			w.stmt(stmts[i])
			continue
		}
		// Recognized before the visit, which may rewrite the argument naming
		// the context; bound after it, to the value it left.
		cs, j, ctx := setContextOf(stmts[i])
		w.stmt(stmts[i])
		if ctx != nil && j+1 < len(cs.Call.Args) {
			w.scope = w.scope.Bind(ctx, cs.Call.Args[j+1].Value)
		}
	}
}

func (w *walker) fn(f *Func) {
	if w.done || f == nil {
		return
	}
	ownEntered(f, f.Pkg)
	for _, p := range f.Params {
		if p.Default != nil {
			w.expr(p.Default)
		}
	}
	w.stmts(f.Block)
}

func (w *walker) component(c *Component) {
	if w.done || c == nil {
		return
	}
	ownEntered(c, c.Pkg)
	// A declaration is a region of its own: a test's override in one does
	// not reach the next.
	base := w.scope
	defer func() { w.scope = base }()
	for _, p := range c.Props {
		if p.IsEvent() {
			continue
		}
		w.expr(p.Default)
	}
	for _, v := range c.Vars {
		w.varDecl(v)
	}
	for _, f := range c.Funcs {
		w.fn(f)
		w.scope = base
	}
	w.stmts(c.Stmts)
}

func (w *walker) varDecl(v *Var) {
	if w.done || v == nil {
		return
	}
	base := w.scope
	defer func() { w.scope = base }()
	w.expr(v.Init)
}

func (w *walker) pkg(pkg *Package) {
	if pkg == nil {
		return
	}
	base := w.scope
	for _, v := range pkg.Consts {
		w.varDecl(v)
	}
	for _, v := range pkg.Vars {
		w.varDecl(v)
	}
	for _, f := range pkg.Funcs {
		w.fn(f)
		w.scope = base
	}
	for _, s := range pkg.Structs {
		for _, f := range s.Fields {
			w.expr(f.Default)
		}
	}
	for _, e := range pkg.Enums {
		for _, m := range e.Members {
			w.expr(m.Value)
		}
	}
	for _, ctx := range pkg.Contexts {
		w.expr(ctx.Default)
	}
	for _, o := range pkg.Outputs {
		if o.Options != nil {
			w.expr(o.Options)
		}
	}
	for _, c := range pkg.Components {
		w.component(c)
	}
	w.stmts(pkg.Body)
}

func (w *walker) root(root any) {
	switch r := root.(type) {
	case nil:
	case *Package:
		w.pkg(r)
	case *Component:
		w.component(r)
	case *Func:
		w.fn(r)
	case []Stmt:
		w.stmts(r)
	case Stmt:
		w.stmt(r)
	case Expr:
		w.expr(r)
	default:
		panic(fmt.Sprintf("ir.Walk: unsupported root %T", root))
	}
}

// ownEntered makes a declaration a walk is entering a shared build's own
// where it is that build's shell, so that what the walk reads under it names
// the build's declarations. A checked declaration is read as it stands: a
// check, the interpreter and a build's own reach analysis walk those.
func ownEntered(decl any, pkg *Package) {
	b := ownerBuild(pkg)
	if b == nil {
		return
	}
	v := reflect.ValueOf(decl)
	if _, mine := b.canon(v.Pointer()); mine {
		b.own(v)
	}
}
