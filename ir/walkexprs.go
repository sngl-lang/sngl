package ir

import (
	"errors"
	"fmt"
	"reflect"
)

// SkipDir and SkipAll are sentinel errors a visit callback returns to steer the
// traversal, mirroring fs.WalkDir:
//
//   - return nil        — descend into the visited node's children (default).
//   - return SkipDir    — do not descend into this node's children, but continue
//     with its siblings (a per-branch prune).
//   - return SkipAll    — stop the whole walk; the entry point returns nil.
//   - return other err  — stop the whole walk; the entry point returns err.
var (
	SkipDir = errors.New("ir: skip this node's children")
	SkipAll = errors.New("ir: skip everything and stop the walk")
)

// Rewrite is the base traversal. It visits every node reachable from root in a
// single pre-order pass; visit returns the (possibly replaced) node plus a
// control error. The returned node is written back into its parent slot, so a
// callback that returns its input unchanged is a read-only visit, though Walk
// is the one to use for that: it reaches the same nodes without writing any
// back. A replacement MUST be the same kind as the input — an Expr for an
// expression slot, a Stmt for a statement slot — or the walk panics writing it
// back.
//
// root may be a *Package, *Component, *Func, []Stmt, Stmt, or Expr (panics
// otherwise). For a container root (*Package/*Component/*Func/[]Stmt)
// replacements land in the container; for a bare Stmt/Expr root, replacing the root node itself is not
// observable (the root is passed by value) — rewrite its children, or use a
// container root.
//
// Panics on an unknown node kind, so every new IR shape extends this one
// scaffold and all consumers stay in lockstep. Kind coverage is enforced by
// that panic; *slot* coverage — a new Expr-typed field on an existing node —
// would otherwise be silent, so TestRewriteVisitsEveryExprSlot enumerates the
// Expr-typed fields of the IR by reflection and fails naming any this walk
// does not reach.
//
// The walk covers what a node owns. These slots hold references to something
// owned elsewhere and are deliberately skipped, because visiting them would
// walk another node's body — once per reference, rewriting it more than once:
//
//   - Ident.Sym, Type.Decl, Prop.Sym, LocalVar.Sym — the declaration a name
//     resolves to.
//   - Call.Func — the callee, owned by pkg.Funcs; CConvert.Via — the cast a
//     conversion was written through, likewise; Closure.Func — the lifted
//     body, likewise appended to pkg.Funcs by passLambda. Lambda.Func,
//     Timer.Handler, EventHandler.Func and ErrorBoundary.Handler are owned and
//     are walked.
//   - Call.ResolvedHandler, If.Catch — alias Call.ErrorHandler or a handler
//     owned by an enclosing boundary or window.
//   - NodeInst.Component — the component being instantiated, owned by
//     pkg.Components; the instance owns only its Props, Handlers and Children.
//   - StructLit.Def — the struct being constructed, owned by pkg.Structs.
//   - Component.Methods, StructDef/EnumDef/UnitDef.Methods — the same *Funcs
//     already reached through their owning slice.
//   - Component.DeclaredBody — the declaration's own body, set aside when an
//     override was swapped in; a node rendering it is handed a deep clone.
//   - Func.Reads, Func.Writes — analysis results naming Vars owned by a scope.
//   - Package.Symbols, Import.Pkg, Context/ContextRead.Ref — tables and
//     cross-package or cross-declaration links.
//
// Type is not descended into at all: it is reached from every typed node, and
// Type.Decl would lead back out into whole declarations.
//
// That list is not a matter of taste, and the reason is worth keeping: the IR
// is cyclic, and every cycle in it closes through one of those edges. A
// recursive func reaches itself through Call.Func, a recursive component
// through NodeInst.Component, a struct method constructing its own type
// through StructLit.Def, and a scope its parent through Scope.Parent. Drop the
// reference edges and what is left — what this walk descends into — is a tree.
// So a cycle reachable by this walk is not something to guard against with a
// visited set; it is the signal that a reference has been mistaken for
// ownership.
func Rewrite(root any, visit func(Node) (Node, error)) error {
	w := rewriter{visit: visit}
	w.root(root)
	return w.err
}

// RewriteBlocks hands fn every statement list the walk reaches from root,
// innermost first, and writes back the list fn returns -- which may be longer
// or shorter, as no node visit can be: it is how a pass splices a statement
// out into the block it stood in. A []Stmt root is handed to fn too, but its
// result is returned rather than written anywhere.
func RewriteBlocks(root any, fn func([]Stmt) []Stmt) []Stmt {
	w := rewriter{visit: func(n Node) (Node, error) { return n, nil }, block: fn}
	if stmts, ok := root.([]Stmt); ok {
		return w.stmts(stmts)
	}
	w.root(root)
	return nil
}

// RewriteExpr is Rewrite over the expression e, returning what e became: a
// bare Expr root is passed by value, so Rewrite cannot hand back a replaced
// root and this can.
func RewriteExpr(e Expr, visit func(Node) (Node, error)) (Expr, error) {
	w := rewriter{visit: visit}
	e = w.expr(e)
	return e, w.err
}

// RewriteScoped is Rewrite handing the callback the DynScope each node stands
// under, starting from s. The scope is the walk's to keep: a pass asking what a
// provider, a slot or a test's override binds here asks it, never tracks it.
// The binders:
//
//   - A *ContextProvider's Value stands under the enclosing scope, and its
//     Children under that scope with Ref bound to the Value the visit left.
//   - A *NodeInst's props, bindings, handlers, key, ref, record and start are
//     the caller's and stand under its scope. Its Children, and each slot's
//     body, stand under the caller's scope overridden by what the callee's body
//     wraps that slot's insertion point in (the root scope's slot table). Each
//     such value is in the callee's terms, so the walk copies it, rewrites the
//     copy under the caller's scope -- where the callee was entered, and so
//     where a context read in it answers -- and binds what that left. The
//     callee is the one the walk found at the node, before its visit.
//   - A test's `t.setContext(ctx, v)` statement binds ctx to v, as the visit
//     left it, for everything the walk reaches after it until it leaves the
//     provider's, slot's or handler's region it was written in -- the
//     statements after it, and after the blocks enclosing it, as a test runs.
//
// SkipDir prunes the descent and with it every binding the pruned node would
// have made for what is under it: a provider skipped binds nothing, and a slot
// environment is neither visited nor bound. A `t.setContext` binds for what
// follows it, not for what is under it, so it holds whatever its visit
// returned. SkipAll stops the walk.
func RewriteScoped(root any, s DynScope, visit func(Node, DynScope) (Node, error)) error {
	w := rewriter{visitScoped: visit, scoped: true, scope: s}
	w.root(root)
	return w.err
}

// RewriteExprScoped is RewriteScoped over the expression e, returning what e
// became, as RewriteExpr is Rewrite's.
func RewriteExprScoped(e Expr, s DynScope, visit func(Node, DynScope) (Node, error)) (Expr, error) {
	w := rewriter{visitScoped: visit, scoped: true, scope: s}
	e = w.expr(e)
	return e, w.err
}

// RewriteExprs rewrites only expressions; statements pass through unchanged.
func RewriteExprs(root any, fn func(Expr) (Expr, error)) error {
	return Rewrite(root, func(n Node) (Node, error) {
		if e, ok := n.(Expr); ok {
			return fn(e)
		}
		return n, nil
	})
}

// rewriter is the single IR traversal scaffold. visit is invoked on every node;
// done halts the walk (set by SkipAll or a real error) and err holds the real
// error to surface (nil for SkipAll).
type rewriter struct {
	visit       func(Node) (Node, error)
	visitScoped func(Node, DynScope) (Node, error)
	// block, when set, is handed each statement list once its statements
	// have been walked, and what it returns replaces the list.
	block func([]Stmt) []Stmt
	// build is the shared build whose declarations the walk is entering,
	// known from the package it started at or the first declaration it met.
	build *Build
	// rootOf is what the walk started at, kept to find the build by where a
	// walk over a bare list or expression meets a shared node (buildNamedIn).
	rootOf any
	// sought says buildNamedIn has been asked and had no answer.
	sought bool
	// scoped turns the binders on, and scope is what the node being visited
	// stands under (RewriteScoped). A plain rewrite pays for neither.
	scoped bool
	scope  DynScope
	done   bool
	err    error
}

// step invokes visit on n and reports the replacement plus whether to descend
// into its children.
func (w *rewriter) step(n Node) (repl Node, descend bool) {
	if n.shared() {
		// A shared node in what a build is rewriting: a pass put it there --
		// a default spliced into a call, an override's body swapped in. It is
		// copied where it stands, the walk writing the copy back. A walk that
		// knows whose it is copies it naming that build's declarations; one
		// handed a bare list or expression naming none of them copies it as
		// written, and the next walk that does know resolves what it names.
		if w.build == nil {
			w.build = buildNamedIn(w.rootOf)
		}
		if w.build != nil {
			n = w.build.ownNode(n)
		} else {
			c := newCloner()
			c.shareDecls = true
			n = c.clone(reflect.ValueOf(n)).Interface().(Node)
		}
	} else if w.build != nil {
		w.build.resolveRefs(n)
	} else if !w.sought && namesShared(n) {
		// A walk over a bare list that names a checked declaration: it is a
		// build's, with a node some pass made from what it read off the
		// checked package. Whose is found once, by what else the list names.
		w.sought = true
		if w.build = buildNamedIn(w.rootOf); w.build != nil {
			w.build.resolveRefs(n)
		}
	}
	var nn Node
	var err error
	if w.visitScoped != nil {
		nn, err = w.visitScoped(n, w.scope)
	} else {
		nn, err = w.visit(n)
	}
	switch {
	case err == nil:
		return nn, true
	case err == SkipDir:
		return nn, false
	case err == SkipAll:
		w.done = true
		return nn, false
	default:
		w.err = err
		w.done = true
		return nn, false
	}
}

func (w *rewriter) expr(e Expr) Expr {
	if w.done || e == nil {
		return e
	}
	nn, descend := w.step(e)
	e = nn.(Expr)
	if !descend {
		return e
	}
	switch x := e.(type) {
	case *Binary:
		x.Left = w.expr(x.Left)
		x.Right = w.expr(x.Right)
	case *Unary:
		x.Operand = w.expr(x.Operand)
	case *Ternary:
		x.Cond = w.expr(x.Cond)
		x.Then = w.expr(x.Then)
		x.Else = w.expr(x.Else)
	case *MatchExpr:
		x.Subject = w.expr(x.Subject)
		for _, arm := range x.Arms {
			for i := range arm.Patterns {
				arm.Patterns[i] = w.expr(arm.Patterns[i])
			}
			arm.Value = w.expr(arm.Value)
		}
	case *Call:
		x.Receiver = w.expr(x.Receiver)
		x.Callee = w.expr(x.Callee)
		for i := range x.Args {
			x.Args[i].Value = w.expr(x.Args[i].Value)
		}
		// An inline @error(e){...} belongs to this call site. ResolvedHandler
		// is deliberately not walked: it aliases either this handler or one
		// owned by an enclosing boundary or window, and walking it would visit
		// that body a second time.
		if x.ErrorHandler != nil {
			w.fn(x.ErrorHandler.Func)
		}
	case *Conversion:
		x.Operand = w.expr(x.Operand)
	case *CConvert:
		x.Operand = w.expr(x.Operand)
	case *Select:
		x.Operand = w.expr(x.Operand)
		x.Via = w.expr(x.Via)
	case *Index:
		x.Operand = w.expr(x.Operand)
		x.Idx = w.expr(x.Idx)
	case *ListLit:
		for i := range x.Elems {
			x.Elems[i] = w.expr(x.Elems[i])
		}
	case *MapLitIR:
		for i := range x.Entries {
			x.Entries[i].Key = w.expr(x.Entries[i].Key)
			x.Entries[i].Value = w.expr(x.Entries[i].Value)
		}
	case *StructLit:
		for i := range x.Fields {
			x.Fields[i].Value = w.expr(x.Fields[i].Value)
		}
	case *Lambda:
		if x.Func != nil {
			w.fn(x.Func)
		}
	case *Spread:
		x.Operand = w.expr(x.Operand)
	case *Closure:
		// Closure.Func is deliberately not walked: passLambda appends the
		// lifted func to pkg.Funcs and stores the pointer here, so the body is
		// already reached where it is declared and walking it again would
		// apply every rewrite to it twice.
		if x.State != nil {
			// The captured-state literal is built at this site and owned by it,
			// so its field values are ordinary expressions of the enclosing
			// scope — a pass that rewrites reads of a captured Var has to reach
			// them.
			if st, ok := w.expr(x.State).(*StructLit); ok {
				x.State = st
			}
		}
	case *Literal, *Ident, *ContextRead, *SlotEmpty:
		// Leaf — no sub-expressions.
	default:
		panic(fmt.Sprintf("ir.Rewrite: unhandled ir.Expr %T", x))
	}
	return e
}

func (w *rewriter) stmt(s Stmt) Stmt {
	if w.done || s == nil {
		return s
	}
	// The slot binder answers for the component the walk found here, before
	// the visit: the table is of the program as the root scope saw it, and a
	// pass may repoint the node at a copy the table never saw.
	var callee *Component
	if w.scoped {
		if n, ok := s.(*NodeInst); ok {
			callee = n.Component
		}
	}
	nn, descend := w.step(s)
	s = nn.(Stmt)
	if !descend {
		return s
	}
	switch n := s.(type) {
	case *NodeInst:
		for i := range n.Props {
			n.Props[i].Value = w.expr(n.Props[i].Value)
		}
		// A `:prop=x` binding names its target here until passPropBindings
		// makes it a write-back: a rename skipping it left a component's copy
		// writing the original's var.
		for i := range n.Bindings {
			n.Bindings[i].Target = w.expr(n.Bindings[i].Target)
		}
		outer := w.scope
		for _, h := range n.Handlers {
			if h.Func != nil {
				w.fn(h.Func)
				w.scope = outer
			}
		}
		n.Key = w.expr(n.Key)
		n.Ref = w.expr(n.Ref)
		n.Record = w.expr(n.Record)
		n.Start = w.expr(n.Start)
		if !w.scoped {
			n.Children = w.stmts(n.Children)
			w.slots(n.Slots)
			break
		}
		w.scope = w.slotScope(outer, callee, "")
		n.Children = w.stmts(n.Children)
		for _, name := range SlotNames(n.Slots) {
			if sc := n.Slots[name]; sc != nil {
				w.scope = w.slotScope(outer, callee, name)
				sc.Body = w.stmts(sc.Body)
			}
		}
		w.scope = outer
	case *CallStmt:
		if n.Call != nil {
			// The Call is an expression slot — visiting it descends into its
			// receiver/callee/args and keeps it detectable at the stmt boundary.
			if c, ok := w.expr(n.Call).(*Call); ok {
				n.Call = c
			}
		}
	case *Assign:
		n.Target = w.expr(n.Target)
		n.Value = w.expr(n.Value)
	case *Toggle:
		n.Target = w.expr(n.Target)
	case *Emit:
		for i := range n.Args {
			n.Args[i].Value = w.expr(n.Args[i].Value)
		}
	case *LocalVar:
		n.Init = w.expr(n.Init)
		// See LocalVar.CanvasNode: a flattened canvas keeps the statements that
		// paint it on the node the flattening replaced, and they are IR like
		// any other.
		if n.CanvasNode != nil {
			n.CanvasNode.Children = w.stmts(n.CanvasNode.Children)
		}
	case *Return:
		n.Value = w.expr(n.Value)
	case *If:
		n.Cond = w.expr(n.Cond)
		n.Body = w.stmts(n.Body)
		n.Else = w.stmts(n.Else)
		n.Finally = w.stmts(n.Finally)
	case *Match:
		n.Subject = w.expr(n.Subject)
		for _, arm := range n.Arms {
			for i := range arm.Patterns {
				arm.Patterns[i] = w.expr(arm.Patterns[i])
			}
			arm.Body = w.stmts(arm.Body)
		}
	case *For:
		n.Iter = w.expr(n.Iter)
		if n.Identity != nil {
			n.Identity = w.expr(n.Identity)
		}
		n.Body = w.stmts(n.Body)
		n.Else = w.stmts(n.Else)
	case *SlotInst:
		for i := range n.Args {
			n.Args[i] = w.expr(n.Args[i])
		}
		n.Children = w.stmts(n.Children)
		w.slots(n.Slots)
	case *ErrorBoundary:
		// The @error handler is the boundary's own, the way a window's is:
		// Call.ResolvedHandler only aliases it, so walking it here is the one
		// visit it gets. Left out, a read in the handler was invisible to
		// every pass built on this walk.
		if n.Handler != nil {
			w.fn(n.Handler.Func)
		}
		n.Children = w.stmts(n.Children)
		n.Failed = w.stmts(n.Failed)
	case *ContextProvider:
		n.Value = w.expr(n.Value)
		outer := w.scope
		if w.scoped {
			w.scope = outer.Bind(n.Ref, n.Value)
		}
		n.Children = w.stmts(n.Children)
		w.scope = outer
	case *CanvasRedrawStmt, *Break, *Continue:
		// No expressions to walk.
	default:
		panic(fmt.Sprintf("ir.Rewrite: unhandled ir.Stmt %T", n))
	}
	return s
}

// slots rewrites each population's body by name, because Slots is a map and a
// pass that numbers what it finds -- a synthesized component, a temp, an event
// -- would name it differently on each run. Source order is not recoverable
// here, so the order is at least the same one twice.
func (w *rewriter) slots(slots map[string]*SlotContent) {
	for _, name := range SlotNames(slots) {
		if sc := slots[name]; sc != nil {
			sc.Body = w.stmts(sc.Body)
		}
	}
}

// slotScope is the slot binder: s overridden by what callee wraps slot in,
// each value a copy rewritten under s, where it was written, and bound as the
// rewrite left it.
func (w *rewriter) slotScope(s DynScope, callee *Component, slot string) DynScope {
	out := s
	for _, sb := range s.slotEnv(callee, slot) {
		w.scope = s
		v := w.expr(CloneExprSharingDecls(sb.value))
		out = out.bindIn(sb.ctx, v, s)
	}
	return out
}

func (w *rewriter) stmts(stmts []Stmt) []Stmt {
	// A body a shared build has not copied yet is copied now, and rewritten
	// where its declaration holds it.
	if u, ok := unloadedOf(stmts); ok {
		stmts, _ = loaded(stmts)
		stmts = w.stmts(stmts)
		switch d := u.Decl.(type) {
		case *Func:
			d.Block = stmts
		case *Component:
			d.Stmts = stmts
		}
		return stmts
	}
	for i := range stmts {
		if w.done {
			break
		}
		if !w.scoped {
			stmts[i] = w.stmt(stmts[i])
			continue
		}
		// Recognized before the visit, which may rewrite the argument naming
		// the context; bound after it, to the value it left.
		cs, j, ctx := setContextOf(stmts[i])
		stmts[i] = w.stmt(stmts[i])
		if ctx != nil && j+1 < len(cs.Call.Args) {
			w.scope = w.scope.Bind(ctx, cs.Call.Args[j+1].Value)
		}
	}
	if w.block != nil && !w.done {
		stmts = w.block(stmts)
	}
	return stmts
}

func (w *rewriter) fn(f *Func) {
	if w.done || f == nil {
		return
	}
	if f.Frozen && f.Pkg != nil && f.Pkg.Swept {
		// A checked declaration a build did not take a shell of, handed to
		// the walk as a root or left in a list: visited, not written.
		w.read(f)
		return
	}
	w.own(f, f.Frozen, f.Pkg)
	for _, p := range f.Params {
		if p.Default != nil {
			p.Default = w.expr(p.Default)
		}
	}
	f.Block = w.stmts(f.Block)
}

// component walks everything a Component owns. Split out so a caller with one
// component in hand -- a pass asking what this declaration alone instantiates
// -- reaches the same set the package walk does.
func (w *rewriter) component(c *Component) {
	if w.done || c == nil {
		return
	}
	if c.Frozen && c.Pkg != nil && c.Pkg.Swept {
		// A checked declaration a build did not take a shell of, handed to
		// the walk as a root or left in a list: visited, not written.
		w.read(c)
		return
	}
	w.own(c, c.Frozen, c.Pkg)
	// A declaration is a region of its own: a test's override in one does
	// not reach the next.
	base := w.scope
	defer func() { w.scope = base }()
	for _, p := range c.Props {
		p.Default = w.expr(p.Default)
	}
	for _, v := range c.Vars {
		w.varDecl(v)
	}
	for _, f := range c.Funcs {
		w.fn(f)
		w.scope = base
	}
	c.Stmts = w.stmts(c.Stmts)
}

func (w *rewriter) varDecl(v *Var) {
	if w.done || v == nil {
		return
	}
	if v.Frozen && v.Pkg != nil && v.Pkg.Swept {
		// A checked declaration a build did not take a shell of, handed to
		// the walk as a root or left in a list: visited, not written.
		w.read(v)
		return
	}
	w.own(v, v.Frozen, v.Pkg)
	base := w.scope
	defer func() { w.scope = base }()
	v.Init = w.expr(v.Init)
}

func (w *rewriter) pkg(pkg *Package) {
	if pkg == nil {
		return
	}
	if pkg.Build != nil {
		w.build = pkg.Build
		pkg.Build.resolveLists(pkg)
	}
	base := w.scope
	// A const is a Var like any other: it can carry handlers, and walking only
	// its initializer was the reason a handler on one was invisible here.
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
	// Declaration-level defaults are expressions of the declaring scope and are
	// folded and lowered like any other. Reaching them here is what lets the
	// consumers below drop their own copies of this walk.
	for _, s := range pkg.Structs {
		if s.Frozen && pkg.Build != nil {
			// A library type the target does not otherwise reach, which the
			// program came to list: the checked declaration, visited as it
			// stands and not written.
			for _, f := range s.Fields {
				w.read(f.Default)
			}
			continue
		}
		w.own(s, s.Frozen, s.Pkg)
		for _, f := range s.Fields {
			f.Default = w.expr(f.Default)
		}
	}
	for _, e := range pkg.Enums {
		if e.Frozen && pkg.Build != nil {
			for _, m := range e.Members {
				w.read(m.Value)
			}
			continue
		}
		w.own(e, e.Frozen, e.Pkg)
		for _, m := range e.Members {
			m.Value = w.expr(m.Value)
		}
	}
	for _, ctx := range pkg.Contexts {
		// A library context the build does not reach is the checked one,
		// shared with every build (ClonePackageFor).
		if ctx.Frozen {
			continue
		}
		w.own(ctx, false, ctx.Pkg)
		ctx.Default = w.expr(ctx.Default)
	}
	for _, o := range pkg.Outputs {
		if o.Options != nil {
			if st, ok := w.expr(o.Options).(*StructLit); ok {
				o.Options = st
			}
		}
	}
	for _, c := range pkg.Components {
		w.component(c)
	}
	// The package's own body, last, so a walk sees declarations before what
	// renders them -- the same order this walk visits a component in.
	pkg.Body = w.stmts(pkg.Body)
}

// read visits what is under the shared root as Walk would, writing nothing:
// a callback that replaces a node under it is refused, since the replacement
// would be written into what every build reads.
func (w *rewriter) read(root any) {
	if e, ok := root.(Expr); w.done || (ok && e == nil) {
		return
	}
	r := walker{scope: w.scope, visit: func(n Node) error {
		var nn Node
		var err error
		if w.visitScoped != nil {
			nn, err = w.visitScoped(n, w.scope)
		} else {
			nn, err = w.visit(n)
		}
		if nn != n {
			panic(fmt.Sprintf("ir.Rewrite: replacing a %T under a shared declaration: resolve the declaration with ir.Of first", n))
		}
		return err
	}}
	r.root(root)
	if r.done {
		w.done, w.err = true, r.err
	}
}

func (w *rewriter) root(root any) {
	w.rootOf = root
	switch r := root.(type) {
	case nil:
		// no-op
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
		panic(fmt.Sprintf("ir.Rewrite: unsupported root %T", root))
	}
}

// own makes the declaration the walk is about to write the build's own: a
// shared build copies a body the first time something writes it, and this
// walk is that something. A checked declaration -- one no Of resolved -- is
// refused, since the write would be to what every build reads.
func (w *rewriter) own(decl any, frozen bool, pkg *Package) {
	if frozen {
		if pkg != nil && !pkg.Swept {
			// A library declaration frozen by its load, in a build that
			// copied everything it reaches: its passes know what they write.
			return
		}
		panic(fmt.Sprintf("ir.Rewrite: reached a shared %T: resolve it with ir.Of first", decl))
	}
	if b := ownerBuild(pkg); b != nil {
		w.build = b
	}
	if w.build == nil {
		return
	}
	v := reflect.ValueOf(decl)
	if _, mine := w.build.canon[v.Pointer()]; mine {
		w.build.own(v)
	}
}

// buildNamedIn is the shared build some declaration named under root is a
// shell of, or nil: how a walk handed a bare statement list or expression,
// with no declaration to ask, learns whose it is. The list is a build's --
// one of its passes is rewriting it -- so what it names are that build's
// shells, apart from a shared node a pass spliced in, which is why the walk
// is asking.
func buildNamedIn(root any) *Build {
	var found *Build
	note := func(sym any) bool {
		if d, ok := sym.(packaged); ok && d != nil {
			if b := ownerBuild(d.declPkg()); b != nil {
				found = b
				return true
			}
		}
		return false
	}
	w := walker{visit: func(n Node) error {
		if n.shared() {
			return SkipDir
		}
		switch x := n.(type) {
		case *Ident:
			if x.Sym != nil && note(x.Sym) {
				return SkipAll
			}
		case *Call:
			if x.Func != nil && note(x.Func) {
				return SkipAll
			}
		case *NodeInst:
			if x.Component != nil && note(x.Component) {
				return SkipAll
			}
		case *StructLit:
			if x.Def != nil && note(x.Def) {
				return SkipAll
			}
		}
		return nil
	}}
	switch r := root.(type) {
	case []Stmt:
		w.stmts(r)
	case Stmt:
		w.stmt(r)
	case Expr:
		w.expr(r)
	}
	return found
}
