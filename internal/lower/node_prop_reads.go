package lower

import (
	"duckfam.us/sngl/ast"
	"fmt"
	"maps"
	"slices"

	"duckfam.us/sngl/ir"
)

// passNodePropReads answers a prop read off a `#id` at build time, wherever the
// target keeps nothing to read it from at run time.
//
// `circle #dot(r=5.0)` beside `ui.text(value="{dot.r}")` becomes
// `ui.text(value="5.0")`. The shape is spliced into the calls that paint it
// before any backend sees it, so there is no node for `dot.r` to ask -- and
// asking anyway is what the Go targets did, emitting `m.dot.R` against a field
// nothing declares. It is not an approximation of the answer: with no object to
// mutate, what the prop was given *is* what the prop holds.
//
// A node the target keeps is answered the same way for a one-way prop, which
// only its call site writes (answeredAtBuild); only a two-way prop's read is
// left for the platform to emit. Which nodes are kept is the tree's to say: a
// primitive claims `#[gen.renders(identity)]` when a `#id` on what it draws
// names something still there while the program runs. Nothing claimed is
// nothing held, which is the tier's polarity and the answer that leaves a
// program working: a target that has not thought about it gets a value that
// was true at build time rather than a reference to nothing.
//
// Always on, because it is gated by the declaration rather than by the target:
// a build with no capability to read still has a tree that answers.
var passNodePropReads = pass{
	name:    "NodePropReads",
	enabled: func(Features) bool { return true },
	apply:   lowerNodePropReads,
}

func lowerNodePropReads(pkg *ir.Package, _ Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	handles := nodeHandles(pkg)
	if len(handles) == 0 {
		return nil
	}
	// ir.Rewrite rather than walkPackage and a switch of this pass's own. A
	// read can sit anywhere an expression can -- the one that started this was
	// inside an interpolation, two levels into a node's prop -- and every
	// hand-rolled descent in this package is a list of the shapes its author
	// thought of. That one is the shared traversal, its kind coverage enforced
	// by a panic and its slot coverage by a test.
	//
	// Reads only. A *write* to a node's prop is refused by the checker, for
	// every target at once: a prop is what the tree says it is, and a write
	// beside it is a second source of truth the next render undoes. So nothing
	// reaches here to answer, and this pass has no left-hand side to be careful
	// about.
	//
	// A cycle first, because the substitution below would chase one forever.
	if err := refuseNodePropCycle(pkg, handles); err != nil {
		return err
	}

	// To a fixed point, because a prop may itself have been given a read of
	// another node's prop -- `circle #b(r=a.r)` -- so one answer uncovers the
	// next. A single pass answered only the reads whose node the traversal had
	// already reached, which made the output depend on where the reading
	// statement was written relative to the node: the same program rendered
	// `b is 5` with the read after the canvas and an empty span with it before.
	// A declarative position has no order to appeal to, so the answer must not
	// have one either.
	tests := testInstances(pkg, opts)
	for {
		changed := false
		if err := ir.Rewrite(pkg, func(n ir.Node) (ir.Node, error) {
			if e := answerTestCopyCount(pkg, n, tests); e != nil {
				changed = true
				return e, ir.SkipDir
			}
			if e := callGivenMethod(pkg, n, tests, nil); e != nil {
				changed = true
				return e, ir.SkipDir
			}
			sel, ok := n.(*ir.Select)
			if !ok {
				return n, nil
			}
			// A cell's read is the inliner's to answer, per copy.
			if id, ok := sel.Operand.(*ir.Ident); ok {
				if h, ok := id.Sym.In(pkg).(*ir.Var); ok && opts.handleCells[h][sel.Field] != nil {
					return n, nil
				}
			}
			e := rewriteNodePropRead(pkg, sel, handles)
			if e == nil {
				e = rewriteTestPropRead(pkg, sel, tests, nil)
			}
			if e == nil {
				return n, nil
			}
			if err := declineUntrackedRead(pkg, sel, e, opts); err != nil {
				return n, err
			}
			changed = true
			// Skipped, not descended: the replacement is answered by the next
			// round, where every node has been reached. Descending here would
			// answer it at a depth this round has no information about, which
			// is the order-dependence again one level down.
			return e, ir.SkipDir
		}); err != nil {
			return err
		}
		if !changed {
			return nil
		}
	}
}

// answer reads the var as it is now, not as the node last drew it.
func declineUntrackedRead(pkg *ir.Package, sel *ir.Select, answer ir.Expr, opts Options) error {
	v := ir.UntrackedRead(pkg, answer)
	if v == nil {
		return nil
	}
	return ir.Decline(opts.Platform, "%s: `%s` shows %q, which is #[macro.untracked], as it was when the node was last drawn, and %s has no way to read that back; read the var, or keep what the node shows in one that is tracked", exprPos(sel), sel.Field, v.WrittenName(), platformOrThis(opts.Platform))
}

// nodeHandles maps each `#id` binding to the node it names.
//
// Before passInlinePure, which is the whole reason this pass sits where it
// does: that pass carries a call site's ID and Handle onto the first node of
// the override body, so afterwards the handle names the *primitive* -- whose
// props are its own `@draw` or widget contract, not the `r=5.0` the program
// wrote. The props this pass reads exist only while the handle still points at
// the declaration the program named.
func nodeHandles(pkg *ir.Package) map[*ir.Var]*ir.NodeInst {
	out := map[*ir.Var]*ir.NodeInst{}
	for _, o := range ir.Owners(pkg) {
		collectNodeHandles(o.Stmts(), out)
	}
	return out
}

func collectNodeHandles(stmts []ir.Stmt, out map[*ir.Var]*ir.NodeInst) {
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok && n.Handle != nil {
			out[n.Handle] = n
		}
		return true
	})
}

// rewriteNodePropRead is what `handle.prop` should become, or nil to leave it
// alone: the expression the prop was given, wherever that is what the prop
// holds (answeredAtBuild).
func rewriteNodePropRead(pkg *ir.Package, sel *ir.Select, handles map[*ir.Var]*ir.NodeInst) ir.Expr {
	node := handleNodeOf(pkg, sel.Operand, handles)
	if node == nil {
		return nil
	}
	v := propHolds(pkg, node, sel.Field)
	if v == nil && rendersWithoutIdentity(pkg, node) {
		v = nodePropExpr(pkg, node, sel.Field)
	}
	if v == nil {
		return nil
	}
	// Cloned: one prop read twice would otherwise share an expression node, and
	// a later pass rewriting one occurrence would rewrite both. Sharing the
	// *declarations* it names is the point -- a prop reading an enum member
	// still names that member.
	//
	// The cost of answering a read this way is that a non-trivial prop
	// expression is evaluated once per read rather than once. passCSE cannot
	// help: it is statement-local and imperative-only, and a view body has
	// nowhere to hold the temp. Accepted -- a prop whose value is expensive
	// enough to notice is already being evaluated once for the node itself.
	return ir.CloneExprSharingDecls(v)
}

// answerOwnHandleReads is e, written in comp's body, with each prop read
// through one of comp's own handles answered there (rewriteNodePropRead), to a
// fixed point. A test's read through an instance, `c.out.value` given
// "{bar.text}", is answered in the body's terms before it is rebased: rebased
// first, `bar.text` would be `c.bar.text`, a read through the instance's
// handle that no target answers.
//
// The checker refuses a prop that reads its way back to itself, and
// refuseNodePropCycle any the check did not see, so the loop ends.
func answerOwnHandleReads(pkg *ir.Package, e ir.Expr, comp *ir.Component) ir.Expr {
	handles := map[*ir.Var]*ir.NodeInst{}
	collectNodeHandles(comp.Stmts, handles)
	if len(handles) == 0 {
		return e
	}
	for {
		changed := false
		e = newExprWalker(func(x ir.Expr) ir.Expr {
			sel, ok := x.(*ir.Select)
			if !ok {
				return x
			}
			if v := rewriteNodePropRead(pkg, sel, handles); v != nil {
				changed = true
				return v
			}
			return x
		}).expr(e)
		if !changed {
			return e
		}
	}
}

// handleNodeOf is the node an expression names through its `#id`, or nil.
func handleNodeOf(pkg *ir.Package, e ir.Expr, handles map[*ir.Var]*ir.NodeInst) *ir.NodeInst {
	id, ok := e.(*ir.Ident)
	if !ok {
		return nil
	}
	v, ok := id.Sym.In(pkg).(*ir.Var)
	if !ok || !v.NodeHandle {
		return nil
	}
	return handles[v]
}

// nodePropExpr is what a node's prop was given: the call site's argument, or
// the declaration's default where the call site left it out.
func nodePropExpr(pkg *ir.Package, n *ir.NodeInst, name string) ir.Expr {
	for p := range n.ValueProps() {
		if p.Name == name {
			return p.Read()
		}
	}
	if n.Component.In(pkg) == nil {
		return nil
	}
	for p := range n.Component.In(pkg).ValueProps() {
		if p.Name != name {
			continue
		}
		if p.Default != nil {
			return p.Default
		}
		// What a stdlib prop with no written default means, and the same
		// answer shapeBody gives when it splices a body.
		return ir.ZeroExpr(p.Holds())
	}
	return nil
}

// answeredAtBuild reports whether rewriteNodePropRead answers a read of n's
// prop field.
func answeredAtBuild(pkg *ir.Package, n *ir.NodeInst, field string) bool {
	return propHolds(pkg, n, field) != nil || rendersWithoutIdentity(pkg, n) && nodePropExpr(pkg, n, field) != nil
}

// propHolds is what n's prop field holds while n is rendered, as an expression
// written where n is, or nil where only the node can say.
//
// A one-way prop is the program's to say: nothing but the call site writes
// it, so it holds what that expression evaluates to, which is the
// interpreter's answer too. A two-way prop bound to a target holds the
// target, which the binding keeps in step with the node both ways. Only a
// two-way prop left unbound is the node's own -- the instance's cell, which
// passImplicitState answers.
//
// Leaving a read to the target asked each one to keep a getter per widget per
// prop, and none did: gtk4 emitted `m.bar.Text` against a cgo.Widget,
// bubbletea named a field its Model never declared, fyne title-cased `value`
// onto an Entry that spells it Text, and html read a handle the inliner had
// spliced away inside a component.
func propHolds(pkg *ir.Package, n *ir.NodeInst, field string) ir.Expr {
	if n.Component.In(pkg) == nil {
		return nil
	}
	for p := range n.Component.In(pkg).ValueProps() {
		if p.Name != field {
			continue
		}
		if !p.TwoWay() {
			return nodePropExpr(pkg, n, field)
		}
		return n.Binding(field)
	}
	return nil
}

// rendersWithoutIdentity reports whether this target is known to render n as
// something nothing can hold.
//
// *Known* is the load-bearing word, and it is why this is not simply
// `!ir.HoldsIdentity(...)`. A component with no override for the target being
// built renders no primitive at all, and so answers nil -- which is "I cannot
// tell", not "no identity". Reading the two the same way made a restricted
// harness, one that registers a single platform and merges no other's
// overrides, refuse a perfectly ordinary write to a `ui.text` handle.
//
// So an unresolved node is left exactly as it is: the transform applies where
// the tree positively says the node is gone, and nowhere else.
func rendersWithoutIdentity(pkg *ir.Package, n *ir.NodeInst) bool {
	prim := ir.RenderedPrimitive(pkg, n.Component.In(pkg))
	return prim != nil && !ir.HoldsIdentity(prim)
}

// refuseNodePropCycle reports a node prop that reads its way back to itself.
//
// `circle #a(r=b.r)` beside `circle #b(r=a.r)` is a question with no answer:
// each prop is the other, and the fixed point above would substitute one into
// the other forever. A program can write it, so it is reported rather than
// hung on -- the same shape `evalCtx.foldingProp` guards for a window prop that
// reads itself, and reported here for the reason that one is not: this is a
// whole-graph question, and the graph is known.
//
// Only the reads this pass would answer are edges. A read of a node the target
// retains is left standing and is not one, so a widget reading another widget
// is not a cycle -- it is two live reads, whatever else is wrong with them.
func refuseNodePropCycle(pkg *ir.Package, handles map[*ir.Var]*ir.NodeInst) error {
	// The edge set: node -> the nodes its props read.
	edges := map[*ir.NodeInst][]*ir.NodeInst{}
	for _, node := range handles {
		for p := range node.ValueProps() {
			ir.WalkExprs(p.Value, func(e ir.Expr) error {
				sel, ok := e.(*ir.Select)
				if !ok {
					return nil
				}
				if to := handleNodeOf(pkg, sel.Operand, handles); to != nil && answeredAtBuild(pkg, to, sel.Field) {
					edges[node] = append(edges[node], to)
				}
				return nil
			})
		}
	}

	const (
		unvisited = 0
		onStack   = 1
		done      = 2
	)
	state := map[*ir.NodeInst]int{}
	var walk func(*ir.NodeInst) error
	walk = func(n *ir.NodeInst) error {
		state[n] = onStack
		for _, to := range edges[n] {
			switch state[to] {
			case onStack:
				return fmt.Errorf("%s: `#%s` reads its own value back through `#%s`: each prop is the other, so there is nothing to answer with",
					ir.StmtPos(n), writtenID(n), writtenID(to))
			case unvisited:
				if err := walk(to); err != nil {
					return err
				}
			}
		}
		state[n] = done
		return nil
	}
	for node := range edges {
		if state[node] != unvisited {
			continue
		}
		if err := walk(node); err != nil {
			return err
		}
	}
	return nil
}

// testInstances is the component parameter of every test this build emits:
// the instance a test reaches what its component renders through. A build
// rooted at a component emits the tests handed it, and a build of the whole
// program emits every test or, where Options.Tests is off, none. A test the
// build does not emit is left as it was checked, so that nothing it names is
// kept alive for it.
func testInstances(pkg *ir.Package, opts Options) map[*ir.Param]bool {
	out := map[*ir.Param]bool{}
	if !opts.Tests {
		return out
	}
	for _, fn := range pkg.Funcs {
		if fn == nil || !fn.IsTest {
			continue
		}
		for _, p := range fn.Params {
			if p.Type == nil || p.Type.Kind != ir.TypeComponent {
				continue
			}
			if c, ok := p.Type.Decl.In(pkg).(*ir.Component); ok && (opts.RootComponent == "" || c.Name == opts.RootComponent) {
				out[p] = true
			}
		}
	}
	return out
}

// rewriteTestPropRead answers a test's read of a node's one-way prop --
// `c.t.value`, `c.b.shown.value`, `c.row[1].label` -- with the expression the
// node's call site gave it, read through the instance the node belongs to. A
// one-way prop says what the node shows for as long as it is rendered, so that
// expression is what the node holds; and no target's test reaches the host
// widget to ask it, which spells the prop its own way, if it keeps it at all.
//
// What the expression reads of the component that renders the node is read
// through the instance (`hits` in bar's body is `c.b.hits` in the test), which
// passNoInlineComponents then repoints at the spliced copy as it repoints any
// other member a test reads. A loop's variable is what the copy the test
// indexed was handed: the loop's list at that index, the number a sngl:seq
// sequence counts there, or the index itself. A var a block of the view
// declares is read off the instance too, and passHoistState says which one
// (blockReads). What it reads of something else a test cannot name -- a
// slot's parameter, a local -- has no value at the test: such a read is left
// as it was, where the node is the test's instance's own, and refused
// (unnamedTestPropRead) where it is reached through another instance.
func rewriteTestPropRead(pkg *ir.Package, sel *ir.Select, tests map[*ir.Param]bool, reads blockReads) ir.Expr {
	e, _ := answerTestPropRead(pkg, sel, tests, reads)
	return e
}

// callGivenMethod answers a test's call of a func prop, `c.d.done(6)`, whose
// call site gave a method of its own by name (`done=note`): the call of that
// method on the instance the site is in, `c.note(6)`, as a test writes one. A
// method is no value a target can read off an instance. nil for any other
// call, whose callee is answered as the read it is.
func callGivenMethod(pkg *ir.Package, n ir.Node, tests map[*ir.Param]bool, reads blockReads) ir.Expr {
	call, ok := n.(*ir.Call)
	if !ok {
		return nil
	}
	sel, ok := call.Callee.(*ir.Select)
	if !ok {
		return nil
	}
	id, ok := rewriteTestPropRead(pkg, sel, tests, reads).(*ir.Ident)
	if !ok {
		return nil
	}
	fn, ok := id.Sym.In(pkg).(*ir.Func)
	if !ok || !fn.OnComponent() {
		return nil
	}
	inst, _, _, _ := testNodeRef(pkg, sel.Operand, tests)
	out := *call
	out.Callee, out.Func = nil, ir.RefTo(fn)
	out.Args = append([]ir.CallArg{{Value: ir.CloneExprSharingDecls(inst)}}, call.Args...)
	return &out
}

// unnamedTestPropRead reports a read rewriteTestPropRead leaves standing that
// it is reached through an instance, which no target answers.
func unnamedTestPropRead(pkg *ir.Package, sel *ir.Select, tests map[*ir.Param]bool) bool {
	e, unnamed := answerTestPropRead(pkg, sel, tests, nil)
	if e != nil || !unnamed {
		return false
	}
	inst, _, _, _ := testNodeRef(pkg, sel.Operand, tests)
	_, through := unnarrowedRef(inst).(*ir.Select)
	return through
}

// unnarrowedRef is e without its narrowings and indices.
func unnarrowedRef(e ir.Expr) ir.Expr {
	e = unnarrowed(e)
	for ix, ok := e.(*ir.Index); ok; ix, ok = e.(*ir.Index) {
		e = unnarrowed(ix.Operand)
	}
	return e
}

// answerTestPropRead is rewriteTestPropRead's answer, and whether there is a
// prop to answer that reads what the test cannot name. A view block's var it
// reads is a member of inst, recorded in reads for passHoistState, which
// alone knows which instance holds it; nil reads leaves it as written.
func answerTestPropRead(pkg *ir.Package, sel *ir.Select, tests map[*ir.Param]bool, reads blockReads) (ir.Expr, bool) {
	inst, id, idxs, ok := testNodeRef(pkg, sel.Operand, tests)
	if !ok {
		return nil, false
	}
	comp := componentOf(pkg, inst)
	if comp == nil {
		return nil, false
	}
	node, loops, provs := nodeInScope(pkg, comp.Stmts, id)
	if node == nil || node.Component.In(pkg) == nil || len(loops) != len(idxs) {
		return nil, false
	}
	v := propHolds(pkg, node, sel.Field)
	if v == nil {
		return nil, false
	}
	env := loopBindings(pkg, loops, idxs)
	v = indexOwnHandles(pkg, answerOwnHandleReads(pkg, ir.CloneExprSharingDecls(v), comp), comp, idxs)
	out := rebaseOnInstanceUnder(pkg, v, comp, inst, env)
	if out == nil {
		return nil, true
	}
	if reads != nil {
		out = reads.answer(pkg, out, sel, comp, inst, idxs)
	}
	out = answerTestEmpty(pkg, out, inst, tests)
	if out == nil {
		return nil, true
	}
	return underProviders(out, append(providersAround(pkg, inst, tests), rebasedProviders(pkg, provs, comp, inst, env)...)), false
}

// indexOwnHandles is e, written in comp's body under loops at the copy idxs
// names, with each handle of a node those loops repeat naming that copy, as a
// test names it: `q` beside the node is `q[1]` read from outside.
func indexOwnHandles(pkg *ir.Package, e ir.Expr, comp *ir.Component, idxs []ir.Expr) ir.Expr {
	if len(idxs) == 0 {
		return e
	}
	return newExprWalker(func(x ir.Expr) ir.Expr {
		id, ok := x.(*ir.Ident)
		if !ok {
			return x
		}
		h, ok := id.Sym.In(pkg).(*ir.Var)
		if !ok || !h.NodeHandle {
			return x
		}
		node, loops, _ := nodeInScope(pkg, comp.Stmts, h.Name)
		if node == nil || node.Handle != h || len(loops) == 0 || len(loops) > len(idxs) {
			return x
		}
		typ := id.Type
		for range loops {
			typ = ir.ListOf(typ)
		}
		list := *id
		list.Type = typ
		var out ir.Expr = &list
		for _, idx := range idxs[:len(loops)] {
			typ = typ.Elems[0]
			out = &ir.Index{Type: typ, Operand: out, Idx: ir.CloneExprSharingDecls(idx)}
		}
		return out
	}).expr(e)
}

// answerTestCopyCount answers a test's count of a looped `#id` read whole --
// `c.title.length()`, `c.cells[1].length()` -- with how many copies the loop
// renders there, the loop's own count read through the instance: no target
// holds the copies as a list a test could measure. Nil where n is no such
// count, or the loop renders only where something decides it, which a count
// of its list does not answer.
func answerTestCopyCount(pkg *ir.Package, n ir.Node, tests map[*ir.Param]bool) ir.Expr {
	var ref ir.Expr
	switch x := n.(type) {
	case *ir.Call:
		if x.Func.In(pkg) == nil || x.Func.In(pkg).Intrinsic != "list.length" || len(x.Args) != 1 {
			return nil
		}
		ref = x.Args[0].Value
	case *ir.Select:
		if x.Field != "length" || x.Ref != ir.RefNone {
			return nil
		}
		ref = x.Operand
	default:
		return nil
	}
	inst, id, idxs, ok := testNodeRef(pkg, ref, tests)
	if !ok {
		return nil
	}
	comp := componentOf(pkg, inst)
	if comp == nil {
		return nil
	}
	loops := countedLoops(pkg, comp.Stmts, id, len(idxs)+1)
	if loops == nil {
		return nil
	}
	env := loopBindings(pkg, loops[:len(idxs)], idxs)
	count := ir.CopyCount(&ir.For{Iter: loopIter(pkg, loops[len(idxs)], env)}, ir.CloneExprSharingDecls)
	if count == nil {
		return nil
	}
	return rebaseOnInstanceUnder(pkg, count, comp, inst, env)
}

// loopIter is f's iterable with what env binds of the loops around it in.
func loopIter(pkg *ir.Package, f *ir.For, env map[ir.Symbol]ir.Expr) ir.Expr {
	return newExprWalker(func(x ir.Expr) ir.Expr {
		if id, ok := x.(*ir.Ident); ok && id.Sym.In(pkg) != nil {
			if bound, ok := env[id.Sym.In(pkg)]; ok {
				return ir.CloneExprSharingDecls(bound)
			}
		}
		return x
	}).expr(ir.CloneExprSharingDecls(unnarrowed(f.Iter)))
}

// countedLoops is the first depth loops around the node stmts render under
// id, outermost first, where each renders its copies wherever the one around
// it renders one: nothing but a loop's body between them, a node's children
// it always renders, a provider, or a boundary with no fallback. Nil where
// anything else stands between, or the node is under fewer loops.
func countedLoops(pkg *ir.Package, stmts []ir.Stmt, id string, depth int) []*ir.For {
	var found []*ir.For
	var walk func(stmts []ir.Stmt, loops []*ir.For, guarded bool) bool
	walk = func(stmts []ir.Stmt, loops []*ir.For, guarded bool) bool {
		for _, s := range stmts {
			if n, ok := s.(*ir.NodeInst); ok && n.ID == id {
				if len(loops) >= depth {
					found = loops[:depth]
				}
				return true
			}
			for _, b := range ir.ViewBlocks(s) {
				inner, innerGuarded := loops, guarded
				if f, ok := s.(*ir.For); ok && b == &f.Body {
					if !guarded && len(loops) < depth {
						inner, innerGuarded = append(slices.Clip(loops), f), false
					}
				} else if !alwaysRenders(pkg, s, b) {
					innerGuarded = true
				}
				if walk(*b, inner, innerGuarded) {
					return true
				}
			}
		}
		return false
	}
	walk(stmts, nil, false)
	return found
}

// alwaysRenders reports whether s renders its block b whenever s renders.
func alwaysRenders(pkg *ir.Package, s ir.Stmt, b *[]ir.Stmt) bool {
	switch x := s.(type) {
	case *ir.ContextProvider:
		return true
	case *ir.ErrorBoundary:
		return b == &x.Children && len(x.Failed) == 0
	case *ir.NodeInst:
		if x.Component.In(pkg) == nil {
			return b == &x.Children
		}
		if b == &x.Children {
			rest := x.Component.In(pkg).RestSlot()
			return rest == nil || x.Component.In(pkg).InsertsOf(rest) == ir.InsertOne
		}
		for _, decl := range x.Component.In(pkg).Slots {
			if sc := x.Slots[decl.Name]; sc != nil && b == &sc.Body {
				return x.Component.In(pkg).InsertsOf(decl) == ir.InsertOne
			}
		}
	}
	return false
}

// provided is a context and the value a provider around a node gives it,
// read through the instance the provider is written in.
type provided struct {
	ctx   *ir.Context
	value ir.Expr
}

// providersAround is what every provider between the test's instance and
// the instance inst names gives, outermost first: those around each call site
// on the way, each read through the instance that call site is written in.
func providersAround(pkg *ir.Package, inst ir.Expr, tests map[*ir.Param]bool) []provided {
	outer, id, idxs, ok := testNodeRef(pkg, inst, tests)
	if !ok {
		return nil
	}
	comp := componentOf(pkg, outer)
	if comp == nil {
		return nil
	}
	_, loops, provs := nodeInScope(pkg, comp.Stmts, id)
	if len(loops) != len(idxs) {
		return nil
	}
	return append(providersAround(pkg, outer, tests), rebasedProviders(pkg, provs, comp, outer, loopBindings(pkg, loops, idxs))...)
}

// rebasedProviders is provs, around a node in comp's body, with each value
// read through inst, or through the instances of the calls a slot's provider is
// written in. A value reading what a test cannot name is left out, and the
// read stands under the values around it.
func rebasedProviders(pkg *ir.Package, provs []scopedProvider, comp *ir.Component, inst ir.Expr, env map[ir.Symbol]ir.Expr) []provided {
	var out []provided
	for _, sp := range provs {
		owner, at := comp, inst
		for _, call := range sp.via {
			if at = viaInstance(pkg, owner, at, call); at == nil {
				break
			}
			owner = call.Component.In(pkg)
		}
		if at == nil {
			continue
		}
		if v := rebaseOnInstanceUnder(pkg, ir.CloneExprSharingDecls(sp.p.Value), owner, at, env); v != nil {
			out = append(out, provided{ctx: sp.p.Ref.In(pkg), value: v})
		}
	}
	return out
}

// viaInstance is the instance of call, a node of comp's body that inst
// names, read through inst: nil where the body may not render it once and
// always, or it carries no id to read it by.
func viaInstance(pkg *ir.Package, comp *ir.Component, inst ir.Expr, call *ir.NodeInst) ir.Expr {
	if call.ID == "" {
		return nil
	}
	if n, always := ownNode(pkg, comp, call.ID); n != call || !always {
		return nil
	}
	return &ir.Select{Type: handleType(pkg, call), Operand: inst, Field: call.ID, Ref: ir.RefOne}
}

// underProviders is e read under provs, outermost first: a function literal
// called in place whose body is the providers around a return of e, so that
// passContext hands what e reads of each context the value the node is drawn
// under rather than the test's own. A test is a root, and reads its own
// values everywhere else.
func underProviders(e ir.Expr, provs []provided) ir.Expr {
	if len(provs) == 0 {
		return e
	}
	t := e.ExprType()
	body := []ir.Stmt{&ir.Return{Value: e}}
	for _, prov := range slices.Backward(provs) {
		body = []ir.Stmt{&ir.ContextProvider{Ref: ir.RefTo(prov.ctx), Value: prov.value, Children: body}}
	}
	return &ir.Call{Type: t, Callee: &ir.Lambda{Type: ir.FuncOf(nil, t), Func: &ir.Func{Return: t, Block: body}}}
}

// testNodeRef reads e as a node a test reaches through an instance: the
// instance, the node's id in that instance's body, and the index into each
// loop around it there.
func testNodeRef(pkg *ir.Package, e ir.Expr, tests map[*ir.Param]bool) (inst ir.Expr, id string, idxs []ir.Expr, ok bool) {
	e = unnarrowed(e)
	for ix, isIx := e.(*ir.Index); isIx; ix, isIx = e.(*ir.Index) {
		idxs = append([]ir.Expr{ix.Idx}, idxs...)
		e = unnarrowed(ix.Operand)
	}
	sel, isSel := e.(*ir.Select)
	if !isSel || sel.Ref == ir.RefNone || !rootedAtTest(pkg, sel.Operand, tests) {
		return nil, "", nil, false
	}
	return sel.Operand, sel.Field, idxs, true
}

// nodeUnderLoops is the node a body renders under the id, as far as its own
// view reaches, and the loops around it there, outermost first.
func nodeUnderLoops(pkg *ir.Package, stmts []ir.Stmt, id string) (*ir.NodeInst, []*ir.For) {
	n, loops, _ := nodeInScope(pkg, stmts, id)
	return n, loops
}

// scopedProvider is a provider around a node: one in the body the node is
// written in, via nil, or one in the body of the component call via, around
// the slot the node is content of. A slot that body inserts into a slot of a
// component it calls in turn takes that one's providers too, via both calls,
// outermost first.
type scopedProvider struct {
	p   *ir.ContextProvider
	via []*ir.NodeInst
}

// nodeInScope is nodeUnderLoops with the context providers around the node,
// outermost first: those in the body, and those a component the node is slot
// content of wraps that slot in.
func nodeInScope(pkg *ir.Package, stmts []ir.Stmt, id string) (*ir.NodeInst, []*ir.For, []scopedProvider) {
	var walk func(stmts []ir.Stmt, loops []*ir.For, provs []scopedProvider) (*ir.NodeInst, []*ir.For, []scopedProvider)
	walk = func(stmts []ir.Stmt, loops []*ir.For, provs []scopedProvider) (*ir.NodeInst, []*ir.For, []scopedProvider) {
		for _, s := range stmts {
			if n, ok := s.(*ir.NodeInst); ok && n.ID == id {
				return n, loops, provs
			}
			inner := provs
			if p, ok := s.(*ir.ContextProvider); ok {
				inner = append(slices.Clip(provs), scopedProvider{p: p})
			}
			for _, b := range ir.ViewBlocks(s) {
				around := inner
				if n, ok := s.(*ir.NodeInst); ok {
					around = append(slices.Clip(inner), slotProviders(pkg, n, b)...)
				}
				if n, at, found := walk(*b, ir.BlockLoops(s, b, loops), around); n != nil {
					return n, at, found
				}
			}
		}
		return nil, nil, nil
	}
	return walk(stmts, nil, nil)
}

// slotProviders is the providers n's component wraps the slot b fills in,
// outermost first, each via n: b is n's children or one of its slots' content.
func slotProviders(pkg *ir.Package, n *ir.NodeInst, b *[]ir.Stmt) []scopedProvider {
	return slotProvidersOn(pkg, n, b, nil)
}

// slotProvidersOn is slotProviders for a call in the body of each component
// on path, which a component calling itself does not enter again.
func slotProvidersOn(pkg *ir.Package, n *ir.NodeInst, b *[]ir.Stmt, path []*ir.Component) []scopedProvider {
	if n.Component.In(pkg) == nil || slices.Contains(path, n.Component.In(pkg)) {
		return nil
	}
	path = append(slices.Clip(path), n.Component.In(pkg))
	name, rest := "", b == &n.Children
	if !rest {
		found := false
		for k, sc := range n.Slots {
			if sc != nil && b == &sc.Body {
				name, found = k, true
			}
		}
		if !found {
			return nil
		}
	}
	isSlot := func(s ir.Stmt) bool {
		si, ok := s.(*ir.SlotInst)
		return ok && (rest && si.Rest || !rest && si.Name == name)
	}
	insertsSlot := func(stmts []ir.Stmt) bool {
		found := false
		ir.WalkView(stmts, func(s ir.Stmt) bool {
			found = found || isSlot(s)
			return !found
		})
		return found
	}
	var out []scopedProvider
	var walk func(stmts []ir.Stmt, provs []scopedProvider) bool
	walk = func(stmts []ir.Stmt, provs []scopedProvider) bool {
		for _, s := range stmts {
			if isSlot(s) {
				out = provs
				return true
			}
			inner := provs
			if p, ok := s.(*ir.ContextProvider); ok {
				inner = append(slices.Clip(provs), scopedProvider{p: p, via: []*ir.NodeInst{n}})
			}
			for _, cb := range ir.ViewBlocks(s) {
				around := inner
				if m, ok := s.(*ir.NodeInst); ok && insertsSlot(*cb) {
					for _, sp := range slotProvidersOn(pkg, m, cb, path) {
						around = append(slices.Clip(around), scopedProvider{p: sp.p, via: append([]*ir.NodeInst{n}, sp.via...)})
					}
				}
				if walk(*cb, around) {
					return true
				}
			}
		}
		return false
	}
	walk(n.Component.In(pkg).Stmts, nil)
	return out
}

// loopBindings is what each loop's variables were bound to in the copy idxs
// names, one index per loop: the element of a list the loop walks or the
// number a sngl:seq sequence counts there, and the index itself for the
// loop's ordinal. A loop over anything else binds nothing, and a read of its
// variable stays unnamed. A loop inside another may walk what the outer one
// bound -- `for var cell = row` -- so each iterable is read with the outer
// loops' bindings in it, and no binding names another loop's variable.
func loopBindings(pkg *ir.Package, loops []*ir.For, idxs []ir.Expr) map[ir.Symbol]ir.Expr {
	env := map[ir.Symbol]ir.Expr{}
	for i, f := range loops {
		elem, ord := f.KeySym, (*ir.LoopVar)(nil)
		if f.Value != "" {
			elem, ord = f.ValueSym, f.KeySym
		}
		if ord != nil {
			env[ord] = idxs[i]
		}
		iter := unnarrowed(f.Iter)
		if i > 0 {
			iter = newExprWalker(func(x ir.Expr) ir.Expr {
				if id, ok := x.(*ir.Ident); ok && id.Sym.In(pkg) != nil {
					if bound, ok := env[id.Sym.In(pkg)]; ok {
						return ir.CloneExprSharingDecls(bound)
					}
				}
				return x
			}).expr(ir.CloneExprSharingDecls(iter))
		}
		if elem == nil {
			continue
		}
		if n := seqElement(pkg, iter, idxs[i]); n != nil {
			env[elem] = n
		} else if t := iter.ExprType(); t != nil && t.Kind == ir.TypeList && len(t.Elems) == 1 {
			env[elem] = &ir.Index{Type: t.Elems[0], Operand: iter, Idx: idxs[i]}
		}
	}
	return env
}

// answerTestEmpty answers each `.empty` e asks of the slots of the component
// inst names, as the splice of that instance answers it: by what the call
// site the test reaches it through supplied (ir.RendersNothing), read through
// the instance that call site is written in. The instance a test takes is
// rendered with no call site, so its own slots are supplied nothing. A
// component entry a population forwards is answered by what the component
// inserting the population populated it with, read through that component's
// instance. nil where an answer reads what a test cannot name.
func answerTestEmpty(pkg *ir.Package, e ir.Expr, inst ir.Expr, tests map[*ir.Param]bool) ir.Expr {
	at := testInstanceNode(pkg, inst, tests)
	ok := true
	out := newExprWalker(func(x ir.Expr) ir.Expr {
		se, isEmpty := x.(*ir.SlotEmpty)
		if !isEmpty || !ok {
			return x
		}
		var answer ir.Expr
		switch {
		case at.root:
			if comp := componentOf(pkg, inst); comp != nil && slices.Contains(comp.Slots, se.Slot) {
				return &ir.Literal{Type: ir.TypBool, Value: "true"}
			}
			return x
		case at.node == nil:
			ok = false
			return x
		case at.node.Component.In(pkg) != nil && slices.Contains(at.node.Component.In(pkg).Slots, se.Slot):
			body, _, supplied := ir.SlotBody(&ir.SlotInst{Name: se.Slot.Name, Rest: se.Slot.Rest}, at.node)
			if !supplied {
				return &ir.Literal{Type: ir.TypBool, Value: "true"}
			}
			a, answered := ir.RendersNothing(deepCloneStmts(body))
			if !answered {
				return &ir.Literal{Type: ir.TypBool, Value: "false"}
			}
			answer = a
		default:
			return x
		}
		if lit, isLit := answer.(*ir.Literal); isLit {
			return lit
		}
		// The content is read through the instance its call site is written
		// in; an entry it forwards is answered through the instance of the
		// component that populated it, and a slot it forwards by the call
		// site of the instance it is read through.
		if answer = rebaseOnInstance(pkg, answer, componentOf(pkg, at.scope), at.scope); answer == nil {
			ok = false
			return x
		}
		if answer = at.answerEntries(pkg, answer, tests); answer == nil {
			ok = false
			return x
		}
		if answer = answerTestEmpty(pkg, answer, at.scope, tests); answer == nil {
			ok = false
			return x
		}
		return answer
	}).expr(e)
	if !ok {
		return nil
	}
	return out
}

// testNode is the node a test's select through its instance names: the node
// itself and the instance its call site is written in (scope). A node written
// in a population is reached through the instance writing the population, and
// host is then the node the population is supplied to and slot the slot it
// populates, which answer the entries the population forwards.
type testNode struct {
	root  bool
	node  *ir.NodeInst
	scope ir.Expr
	host  *ir.NodeInst
	slot  *ir.SlotDecl
}

func testInstanceNode(pkg *ir.Package, inst ir.Expr, tests map[*ir.Param]bool) testNode {
	inst = unnarrowed(inst)
	for ix, isIx := inst.(*ir.Index); isIx; ix, isIx = inst.(*ir.Index) {
		inst = unnarrowed(ix.Operand)
	}
	sel, ok := inst.(*ir.Select)
	if !ok {
		return testNode{root: rootedAtTest(pkg, inst, tests)}
	}
	comp := componentOf(pkg, sel.Operand)
	if comp == nil {
		return testNode{}
	}
	at := testNode{scope: sel.Operand}
	at.find(pkg, comp.Stmts, sel.Field, nil, nil)
	return at
}

// find looks in stmts for the node rendered under id, under the population
// host supplies for slot.
func (at *testNode) find(pkg *ir.Package, stmts []ir.Stmt, id string, host *ir.NodeInst, slot *ir.SlotDecl) {
	for _, s := range stmts {
		if at.node != nil {
			return
		}
		n, ok := s.(*ir.NodeInst)
		if !ok {
			for _, b := range ir.ViewBlocks(s) {
				at.find(pkg, *b, id, host, slot)
			}
			continue
		}
		if n.ID == id {
			at.node, at.host, at.slot = n, host, slot
			return
		}
		at.find(pkg, n.Children, id, host, slot)
		if n.Component.In(pkg) == nil {
			continue
		}
		for _, decl := range n.Component.In(pkg).Slots {
			if pop := n.Slots[decl.Name]; pop != nil {
				at.find(pkg, pop.Body, id, n, decl)
			}
		}
	}
}

// answerEntries answers, in answer, each `.empty` of an entry of the slot
// the node's population populates, by what the component inserting it
// populated the entry with, read through that component's instance.
func (at testNode) answerEntries(pkg *ir.Package, answer ir.Expr, tests map[*ir.Param]bool) ir.Expr {
	if at.slot == nil || len(at.slot.Slots) == 0 {
		return answer
	}
	comp := at.host.Component.In(pkg)
	var host ir.Expr
	if at.host.Handle != nil {
		host = &ir.Select{Type: at.host.Handle.Type, Operand: ir.CloneExprSharingDecls(at.scope), Field: at.host.ID}
	}
	ok := true
	out := newExprWalker(func(x ir.Expr) ir.Expr {
		se, isEmpty := x.(*ir.SlotEmpty)
		if !isEmpty || !ok || !slices.Contains(at.slot.Slots, se.Slot) {
			return x
		}
		var content *ir.SlotContent
		ir.WalkView(comp.Stmts, func(s ir.Stmt) bool {
			if ins, isIns := s.(*ir.SlotInst); isIns && ins.Decl == at.slot && content == nil {
				content = ins.Slots[se.Slot.Name]
			}
			return content == nil
		})
		if content == nil {
			return &ir.Literal{Type: ir.TypBool, Value: "true"}
		}
		a, answered := ir.RendersNothing(deepCloneStmts(content.Body))
		if !answered {
			return &ir.Literal{Type: ir.TypBool, Value: "false"}
		}
		if lit, isLit := a.(*ir.Literal); isLit {
			return lit
		}
		if host == nil {
			ok = false
			return x
		}
		if a = rebaseOnInstance(pkg, a, comp, host); a == nil {
			ok = false
			return x
		}
		if a = answerTestEmpty(pkg, a, host, tests); a == nil {
			ok = false
			return x
		}
		return a
	}).expr(answer)
	if !ok {
		return nil
	}
	return out
}

// rootedAtTest reports whether e is a test's instance or reached through it.
func rootedAtTest(pkg *ir.Package, e ir.Expr, tests map[*ir.Param]bool) bool {
	for {
		switch x := e.(type) {
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		case *ir.Conversion:
			e = x.Operand
		case *ir.Ident:
			p, ok := x.Sym.In(pkg).(*ir.Param)
			return ok && tests[p]
		default:
			return false
		}
	}
}

func componentOf(pkg *ir.Package, e ir.Expr) *ir.Component {
	t := e.ExprType()
	if t == nil || t.Kind != ir.TypeComponent {
		return nil
	}
	c, _ := t.Decl.In(pkg).(*ir.Component)
	return c
}

// ownNode is the node comp's body renders under the id, or nil, and whether
// the body renders it always. One under a `for` is a copy per iteration, which
// a select names none of; one under an `if`, or in a page's content, is there
// only while the condition holds or the page shows.
func ownNode(pkg *ir.Package, comp *ir.Component, id string) (node *ir.NodeInst, always bool) {
	var walk func(stmts []ir.Stmt, looped, conditional bool)
	walk = func(stmts []ir.Stmt, looped, conditional bool) {
		for _, s := range stmts {
			if n, ok := s.(*ir.NodeInst); ok && n.ID == id && !looped && node == nil {
				node, always = n, !conditional
			}
			_, isFor := s.(*ir.For)
			_, isIf := s.(*ir.If)
			if _, isMatch := s.(*ir.Match); isMatch {
				isIf = true
			}
			page := false
			if n, ok := s.(*ir.NodeInst); ok && n.Component.In(pkg) != nil && n.Component.In(pkg).Builtin == ir.BuiltinNavPage {
				page = true
			}
			for _, b := range ir.ViewBlocks(s) {
				walk(*b, looped || isFor, conditional || isIf || page)
			}
		}
	}
	walk(comp.Stmts, false, false)
	return node, always
}

// seqElement is the number the sngl:seq sequence iter counts at index idx, or
// nil for any other iterable.
func seqElement(pkg *ir.Package, iter, idx ir.Expr) ir.Expr {
	c, ok := iter.(*ir.Call)
	if !ok || c.Func.In(pkg) == nil {
		return nil
	}
	arg := func(i int) ir.Expr { return c.Args[i].Value }
	add := func(l, r ir.Expr) ir.Expr { return &ir.Binary{Type: ir.TypInt, Op: ast.BinAdd, Left: l, Right: r} }
	switch {
	case c.Func.In(pkg).Intrinsic == "seq.count" && len(c.Args) == 1:
		return idx
	case c.Func.In(pkg).Intrinsic == "seq.range" && len(c.Args) == 2:
		return add(arg(0), idx)
	case c.Func.In(pkg).Intrinsic == "seq.step" && len(c.Args) == 3:
		return add(arg(0), &ir.Binary{Type: ir.TypInt, Op: ast.BinMul, Left: idx, Right: arg(2)})
	}
	return nil
}

// rebaseOnInstance rewrites e, written in comp's body, to read comp's members
// through inst, or nil where e reads what a test cannot name.
func rebaseOnInstance(pkg *ir.Package, e ir.Expr, comp *ir.Component, inst ir.Expr) ir.Expr {
	return rebaseOnInstanceUnder(pkg, e, comp, inst, nil)
}

// rebaseOnInstanceUnder is rebaseOnInstance where the loop variables env names
// are bound: each to an expression written in comp's body too, rebased in
// turn.
func rebaseOnInstanceUnder(pkg *ir.Package, e ir.Expr, comp *ir.Component, inst ir.Expr, env map[ir.Symbol]ir.Expr) ir.Expr {
	return rebaseKeeping(pkg, e, comp, inst, env, nil)
}

// rebaseKeeping is rebaseOnInstanceUnder where keep names what the rebased
// code binds itself -- a handler's own locals and loop variables, written
// into a test with it -- and so may read as it stands.
func rebaseKeeping(pkg *ir.Package, e ir.Expr, comp *ir.Component, inst ir.Expr, env map[ir.Symbol]ir.Expr, keep map[ir.Symbol]bool) ir.Expr {
	own := map[ir.Symbol]bool{}
	for _, v := range comp.Vars {
		own[v] = true
	}
	for p := range comp.ValueProps() {
		if p.Sym != nil {
			own[p.Sym] = true
		}
	}
	ir.WalkView(comp.Stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok && n.Handle != nil {
			own[n.Handle] = true
		}
		return true
	})
	// What a function literal in e binds is bound wherever e is read, the
	// test included.
	bound := maps.Clone(keep)
	if bound == nil {
		bound = map[ir.Symbol]bool{}
	}
	keep = handlerParams(e, bound)
	unnamed := false
	out := newExprWalker(func(x ir.Expr) ir.Expr {
		// A context answers the provider the instance is under, which the
		// test has no name for -- unless the instance is the test's own,
		// which nothing provides for but the test: what it reads is what
		// the test set, or the default, and a provider around the node in
		// the instance's body is the answer's (underProviders).
		if _, ok := x.(*ir.ContextRead); ok {
			if _, own := unnarrowed(inst).(*ir.Ident); !own {
				unnamed = true
			}
			return x
		}
		// A method of comp called with its receiver left implicit, as its
		// own body calls one, is called on inst, as a test calls one.
		if call, ok := x.(*ir.Call); ok && call.Func.In(pkg) != nil && call.Func.In(pkg).RecvDecl(pkg) == ir.Symbol(ir.RefTo(comp).In(pkg)) && len(call.Args) < len(call.Func.In(pkg).Params) {
			args := []ir.CallArg{{Value: ir.CloneExprSharingDecls(inst)}}
			for _, a := range call.Args {
				v := rebaseKeeping(pkg, a.Value, comp, inst, env, keep)
				if v == nil {
					unnamed = true
					return x
				}
				a.Value = v
				args = append(args, a)
			}
			out := *call
			out.Args = args
			return &out
		}
		id, ok := x.(*ir.Ident)
		if !ok || id.Sym.In(pkg) == nil {
			return x
		}
		if own[id.Sym.In(pkg)] {
			return &ir.Select{Type: id.Type, Operand: ir.CloneExprSharingDecls(inst), Field: id.Name}
		}
		if keep[id.Sym.In(pkg)] {
			return x
		}
		if bound, ok := env[id.Sym.In(pkg)]; ok {
			inner := rebaseOnInstanceUnder(pkg, ir.CloneExprSharingDecls(bound), comp, inst, env)
			if inner == nil {
				unnamed = true
				return x
			}
			return inner
		}
		switch id.Sym.In(pkg).(type) {
		case *ir.Param, *ir.LoopVar, *ir.Context:
			unnamed = true
		}
		return x
	}).expr(e)
	if unnamed {
		return nil
	}
	return out
}
