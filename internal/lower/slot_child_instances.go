package lower

import (
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

// passSlotChildInstances makes a slot child the render can keep.
//
// A slot places its children rather than rebuilding them, where the platform
// can put a child at a position -- see slotPlacement. The test it walks is
// whether the node already at the cursor *is* this node, so it can only ever
// match something the render hands back the same handle for. A component
// instance is that, because the registry holds it. A plain node is built fresh
// every render, so the comparison never matches one and the whole optimization
// degrades to remove-all-append-all: focus, selection and scroll go with the
// nodes, and appending one row to a list of a hundred touches a hundred and
// one.
//
// So the plain node becomes a component. The alternative was to retain the
// node itself, and the reason that does not work is what the handler closes
// over: a `@click` written inside `for var x = xs` captures `x`, so keeping the
// node keeps a handler answering for the row it was first built for. An
// instance has no such problem -- its handlers read prop cells that
// `__set_<prop>` writes, and the render writes them again every time.
//
// The synthesis says both halves in the vocabulary that already exists:
//
//   - a free value the subtree reads becomes a prop, so the body reads a cell
//     instead of a capture;
//   - a handler becomes an event, so its body stays in the render function
//     where it was written and travels in as the event's lambda. That is the
//     same route passInstanceEvents gives a declared event, and it is why the
//     handler cannot go stale: reuseOrCreate re-points it on every render.
//
// Runs before passInstanceEvents, which is what turns the events it declares
// into the props the render re-points.
var passSlotChildInstances = pass{
	name: "SlotChildInstances",
	// Every target with an instance runtime lifts a slot body that reads
	// state (liftSlotBodies); only one that can place a child also converts
	// the rows that read none, for the reason convertChildren gives.
	enabled: hasInstanceRuntime,
	apply:   lowerSlotChildInstances,
}

// slotChildSynth is what lifting components out of a package shares.
type slotChildSynth struct {
	// bodies is what each function names and calls.
	bodies bodyRefs
	pkg    *ir.Package
	// owner is the component a body is being lifted out of, and taken each
	// name a lifted one may not have (componentName).
	owner    string
	taken    map[string]bool
	reactive map[*ir.Var]bool
	// cells is what a view body re-renders from beyond the package's and the
	// components' vars: the props of a component built at run time, which
	// passComponentProps promotes to cells after this pass -- the props of
	// the components this pass synthesizes among them.
	cells map[ir.Symbol]bool
	// handleReads counts the reads of each node handle in the package, so a
	// lift can tell a handle read only inside what it lifts (ownsHandle).
	handleReads map[*ir.Var]int
	// readHandles is every node handle something reads, which no lift may
	// move behind a component boundary.
	readHandles map[ir.Symbol]bool
	// owned is every func a component owns, which the component it is lifted
	// out of holds and the lifted one does not.
	owned map[*ir.Func]bool
	// heldHandles is the node handles the lifted body holds, a method called
	// through one of which is the lifted component's own (passHandleBlocks).
	heldHandles map[*ir.Var]bool
	// inlineSlots is Features.InlineSlots.
	inlineSlots bool
}

func lowerSlotChildInstances(pkg *ir.Package, caps Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	st := &slotChildSynth{pkg: pkg, reactive: programVars(pkg), inlineSlots: caps.InlineSlots}
	st.cells = runtimeProps(pkg, rootComponent(pkg, opts))
	st.readHandles = readNodeHandles(pkg)
	st.handleReads = handleReads(pkg, pkg)
	st.owned = ownedFuncs(pkg)
	// Rooted at the bodies a visual tree is written in. Reaching an
	// imperative body under one costs nothing: only a view body holds a
	// NodeInst, so a `for` in a handler has no top-level node to convert.
	//
	// By index, because lifting appends the components it synthesizes and
	// each of their bodies is a view body with slots of its own.
	written := len(pkg.Components)
	for i := 0; i < len(pkg.Components); i++ {
		if c := pkg.Components[i]; c != nil {
			st.owner = c.Name
			// What lifting synthesizes holds its #[construct] props as its own.
			if i < written {
				c.Stmts = st.constructSlots(c.Stmts)
			}
			st.liftSlotBodies(c.Stmts)
		}
	}
	st.owner = ""
	pkg.Body = st.constructSlots(pkg.Body)
	st.liftSlotBodies(pkg.Body)
	if !caps.placesSlots() {
		return nil
	}
	// Placing a slot's entries is what makes converting the rest worth doing:
	// without it a slot tears its children down and appends them all back, so an
	// identity across renders is one nothing asks about, and the registry
	// that maintains it would be pure overhead. A synthesized row holds no
	// state of its own -- retention buys exactly the placement match and
	// nothing else.
	for _, c := range pkg.Components {
		if c != nil {
			st.owner = c.Name
			st.walk(c.Stmts)
		}
	}
	st.owner = ""
	st.walk(pkg.Body)
	return nil
}

// walk finds the reactive `for`s and hands their bodies over.
//
// A `for` and not an `if`, because a `for` is where placement can pay: its body
// renders many siblings, and appending or reordering is the case the cursor was
// written for. An `if` renders one arm, whose children are walked against a
// prev list that is either empty or exactly them, so retaining them saves at
// most the one node that was going to be re-inserted anyway -- and it would
// cost a synthesized component, a record and a factory for what is very often a
// constant label. `if` bodies keep the rebuild.
func (st *slotChildSynth) walk(stmts []ir.Stmt) {
	_ = ir.Walk(stmts, func(n ir.Node) error {
		f, ok := n.(*ir.For)
		if !ok || !dependsOnReactiveVar(st.pkg, f.Iter, st.reactive) {
			return nil
		}
		st.convertChildren(f.Body)
		st.convertChildren(f.Else)
		return nil
	})
}

// convertChildren replaces each plain top-level node of a slot body with an
// instantiation of a component synthesized from it.
//
// Top-level only, and in place: a child of one of those nodes is built and
// attached by its parent, so it is never a thing the placement cursor compares
// and retaining it separately would buy nothing.
func (st *slotChildSynth) convertChildren(stmts []ir.Stmt) {
	for i, s := range stmts {
		n, ok := s.(*ir.NodeInst)
		if !ok || !st.convertible(n) {
			continue
		}
		stmts[i] = st.synthesize(n)
	}
}

// convertible reports whether a node is one this pass can lift into a
// component of its own.
//
// The question is exactly the one the slot emitter asks -- isInstanceNode --
// because this pass exists to move a node from that test's failing side to its
// passing one. A node already instantiating a component with a body of its own
// is one the registry holds already; everything else is a node the render
// rebuilds, whether it is a raw element or the platform's wildcard component
// standing in for one.
//
// A node whose subtree holds its own control flow is left alone: its body would
// become a reactive slot inside the synthesized component, which changes what
// re-renders and is a larger question than placement. So is a span the target
// draws no slot among: the slot there is its whole flow (slotFlows), and a
// span's place in it is no cursor's.
func (st *slotChildSynth) convertible(n *ir.NodeInst) bool {
	if n == nil || isInstanceNode(st.pkg, n) || rendersARaise(n) {
		return false
	}
	if !st.inlineSlots && ir.IsSpanFamily(nodeFamily(st.pkg, n)) {
		return false
	}
	simple := true
	_ = ir.Walk(n, func(node ir.Node) error {
		switch node.(type) {
		case *ir.If, *ir.Match, *ir.For, *ir.SlotInst, *ir.ErrorBoundary:
			simple = false
		}
		return nil
	})
	return simple
}

// synthesize lifts n into a component of its own and answers with the
// instantiation that takes its place.
func (st *slotChildSynth) synthesize(n *ir.NodeInst) *ir.NodeInst {
	// A member of the family of the node it renders, as any component is.
	comp := &ir.Component{
		Name:   st.componentName(nodeName(st.pkg, n)),
		Family: ir.RefTo(nodeFamily(st.pkg, n)),
	}
	ir.MarkRuntimeInstance(st.pkg, comp)

	inst := &ir.NodeInst{AST: n.AST, Component: ir.RefTo(comp)}

	// The handlers first, because lifting one takes an expression out of the
	// subtree and the free-value scan should not then see what it reads.
	l := newLift(st.pkg, comp, inst, n)
	kept := handleReaders(st.pkg, n)
	st.liftHandlers(n, l, nil, kept)
	declared := declaredWithin([]ir.Stmt{n})
	var relayed []*ir.Func
	eachHandler(n, func(fn *ir.Func) {
		if kept[fn] {
			relayed = append(relayed, fn)
		}
	})
	for _, fn := range relayed {
		relayWrites(st.pkg, fn, l, declared)
	}
	local := handlerParams(n, boundWithin(n))
	if len(kept) > 0 {
		for sym := range declared {
			local[sym] = true
		}
	}
	st.liftConstructProps(n, l, local)
	st.liftValues(n, l, local)
	for p := range comp.ValueProps() {
		if !p.Construct {
			st.cells[p.Sym] = true
		}
	}

	comp.Stmts = []ir.Stmt{n}
	st.pkg.Components = append(st.pkg.Components, comp)
	return inst
}

// liftHandlers turns every handler in the subtree into an event the component
// declares and the instantiation subscribes to.
//
// The body stays at the site it was written, so what it closes over is still
// in scope; the event carries the host payload, whichever of bound (a scoped
// slot's parameters) the body reads, and whichever variable the lifted
// subtree binds itself -- a loop's, a local -- since the site does not bind it.
//
// A handler of kept stays with its node, as passHandleBlocks keeps one: it
// reads a handle the subtree declares, which the site has no name for.
func (st *slotChildSynth) liftHandlers(n any, l *lift, bound []*ir.Param, kept map[*ir.Func]bool) {
	inner := varsWithin(n)
	_ = ir.Walk(n, func(node ir.Node) error {
		switch x := node.(type) {
		case *ir.NodeInst:
			if isDrawShape(st.pkg, x) {
				return nil
			}
			for h := range x.Handlers() {
				if !kept[h.Func()] {
					liftHandler(st.pkg, handlerName(st.pkg, x, h), h.Func(), l, bound, inner)
				}
			}
		case *ir.ErrorBoundary:
			// A boundary's handler is a body written at the site like a
			// node's, and a raise reaches it through Call.ResolvedHandler,
			// which still names this handler once its body is the relay.
			if x.Handler != nil {
				liftHandler(st.pkg, "boundary", x.Handler, l, bound, inner)
			}
		}
		return nil
	})
}

// isDrawShape reports whether n is a shape, whose handlers are its canvas's
// drawing rather than anything the program subscribes to.
func isDrawShape(pkg *ir.Package, n *ir.NodeInst) bool {
	return n.Component.In(pkg) != nil && ir.IsShapeFamily(n.Component.In(pkg).Family.In(pkg))
}

// handlerParams is the parameters of every handler and lambda under n, and
// every local and loop variable a body under n declares, which no lifting may
// make a prop of: nothing outside n binds them. A lambda in a prop's value
// (`options.map(func(o) => o.label)`) is one: lifting its parameter handed
// the instance an `o` the site never declared. A runtime instance's content
// lifted whole (liftContent) and a test's read rebased through an instance
// (rebaseKeeping) ask it too.
func handlerParams(n any, into map[ir.Symbol]bool) map[ir.Symbol]bool {
	add := func(f *ir.Func) {
		if f != nil {
			for _, p := range f.Params {
				into[p] = true
			}
		}
	}
	_ = ir.Walk(n, func(node ir.Node) error {
		switch x := node.(type) {
		case *ir.NodeInst:
			for h := range x.Handlers() {
				add(h.Func())
			}
		case *ir.ErrorBoundary:
			if x.Handler != nil {
				add(x.Handler)
			}
		case *ir.Lambda:
			add(x.Func)
		case *ir.LocalVar:
			if x.Sym != nil {
				into[x.Sym] = true
			}
		case *ir.For:
			if x.KeySym != nil {
				into[x.KeySym] = true
			}
			if x.ValueSym != nil {
				into[x.ValueSym] = true
			}
		}
		return nil
	})
	return into
}

// liftConstructProps makes each #[construct] prop of a primitive under n that
// reads a value from outside n a #[construct] prop of the component, the
// expression lifted whole so the prop keeps the type the checker vetted for
// comparison. The primitive cannot be handed a new value once built, so
// neither can the instance holding it: a change rebuilds the instance
// (reuseOrCreate) where any other prop is patched. A component instance under
// n rebuilds itself where it stands, and a prop reading what n binds is left
// to liftValues.
func (st *slotChildSynth) liftConstructProps(n *ir.NodeInst, l *lift, local map[ir.Symbol]bool) {
	_ = ir.Walk(n, func(node ir.Node) error {
		x, ok := node.(*ir.NodeInst)
		if !ok || isInstanceNode(st.pkg, x) {
			return nil
		}
		for a := range x.ValueProps() {
			if a.Name == "" || !propIsConstruct(x.Component.In(st.pkg), a.Name) || !st.readsFree(a.Value, local) || readsAny(st.pkg, a.Value, local) {
				continue
			}
			t := propValueType(x.Component.In(st.pkg), a.Name)
			p := l.prop("construct#"+strconv.Itoa(l.uniq), plainName(a.Name), t, a.Value)
			l.uniq++
			l.comp.Props[len(l.comp.Props)-1].Construct = true
			local[p] = true
			a.Value = &ir.Ident{Name: p.Name, Type: t, Sym: ir.SymRef(p)}
		}
		return nil
	})
}

// handlerName is the event a handler of host's is lifted to.
func handlerName(pkg *ir.Package, host *ir.NodeInst, h *ir.Arg) string {
	return lowerFirst(nodeName(pkg, host)) + upperFirst(plainName(h.Name))
}

// liftNodeHandlers is liftHandlers for host's own handlers alone.
func liftNodeHandlers(pkg *ir.Package, host *ir.NodeInst, l *lift, bound []*ir.Param, inner []ir.Symbol) {
	for h := range host.Handlers() {
		liftHandler(pkg, handlerName(pkg, host, h), h.Func(), l, bound, inner)
	}
}

func paramName(p *ir.Param, i int) string {
	if name := plainName(p.Name); name != "" {
		return name
	}
	return strconv.Itoa(i)
}

// liftHandler makes h an event the component declares, the body staying at the
// site, and leaves the relay that fires it in h's place. A variable of inner
// the body reads is bound where the relay fires, so the event carries it and
// the body reads it as a parameter of its own.
func liftHandler(pkg *ir.Package, name string, h *ir.Func, l *lift, bound []*ir.Param, inner []ir.Symbol) {
	if h == nil || len(h.Block) == 0 {
		return
	}
	name = l.event(name)
	reads := paramsRead(pkg, h.Block, bound)
	var args []ir.CallArg
	relay := &ir.Func{}
	// Renamed, so a scoped slot's parameter of the same name is not
	// what the splice binds in their place.
	for j, p := range h.Params {
		fresh := &ir.Param{Name: name + "_" + paramName(p, j), Type: p.Type}
		relay.Params = append(relay.Params, fresh)
		l.relayed[fresh] = true
		args = append(args, ir.CallArg{Value: &ir.Ident{Name: fresh.Name, Type: fresh.Type, Sym: ir.SymRef(fresh)}})
	}
	for _, p := range reads {
		args = append(args, ir.CallArg{Value: &ir.Ident{Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}})
	}
	for _, v := range symsRead(pkg, h.Block, inner) {
		p := &ir.Param{Name: name + "_" + v.SymName(), Type: v.SymType()}
		rebind(pkg, h.Block, v, p)
		reads = append(reads, p)
		args = append(args, ir.CallArg{Value: &ir.Ident{Name: v.SymName(), Type: v.SymType(), Sym: ir.RefTo(v)}})
	}
	var params []*ir.Param
	// What the event serves is the relay's to say, the host's subscription.
	lifted := *h
	relay.Lowered.ComponentEvents, relay.Lowered.WriteBack = h.Lowered.ComponentEvents, h.Lowered.WriteBack
	lifted.Lowered.ComponentEvents, lifted.Lowered.WriteBack = nil, false
	if len(args) > 0 {
		lifted.Params = append(slices.Clip(h.Params), reads...)
		params = lifted.Params
	}
	event := ir.NewEvent(name, params)
	relay.Block = []ir.Stmt{ir.Raise(event.Sym, args...)}
	l.comp.Props = append(l.comp.Props, event)
	l.inst.Props = append(l.inst.Props, ir.Handle(name, &lifted))
	// What is left on the node inside the component is the emit: the
	// host event still fires, and firing it is what calls out.
	*h = *relay
}

// paramsRead is each of params that stmts reads, in params' order.
func paramsRead(pkg *ir.Package, stmts []ir.Stmt, params []*ir.Param) []*ir.Param {
	if len(params) == 0 {
		return nil
	}
	read := map[ir.Symbol]bool{}
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok && id.Sym.In(pkg) != nil {
			read[id.Sym.In(pkg)] = true
		}
		return nil
	})
	var out []*ir.Param
	for _, p := range params {
		if read[p] {
			out = append(out, p)
		}
	}
	return out
}

// liftValues turns every free value the subtree reads into a prop.
//
// Free means declared outside the node: the loop variable, and any of the
// owner's state the body names. Both are safe to read through a cell: a slot
// re-renders when what its structure reads changes, which is the only way a
// loop variable changes, and a write to the owner's state hands every live
// instance its new value (passReactivity's registry updaters).
//
// A call is a free value too, and the reason is not obvious: `decorate()`
// names none of the owner's state and still reads it, through the body of the
// func it calls. Leaving such a call inside the synthesized component leaves
// the read with it, and passReactivity then credits the owner's var with a
// node that now lives behind a component boundary -- the owner's updater
// patches `__nN` through the child's prop cell, and neither name exists in the
// owner's scope. Lifting the call restores the property the whole synthesis
// rests on: the child's subtree reads nothing but its own props. That is also
// what makes registerSlotBodyDeps enough on its own -- the call is a prop
// expression in the slot body now, so the live instances are handed its value
// when the func's reads change, and no second guard is needed for this
// boundary.
//
// A call reading one of local stays where it is, its reads lifted one by one:
// its arguments name bindings the site does not have. One that stays and calls
// a func of the component the body is lifted out of calls it through a prop
// holding it, since the lifted component holds no such func: the Pokédex's
// grid row, built per copy, called its page's `label(entry)` by a name only
// the page declares.
func (st *slotChildSynth) liftValues(n any, l *lift, local map[ir.Symbol]bool) {
	_ = ir.Rewrite(n, func(node ir.Node) (ir.Node, error) {
		switch x := node.(type) {
		case *ir.Lambda:
			// A callback writing the owner's state -- a record's handler a
			// data slot's list carries -- travels whole too: lifted read by
			// read, its write landed on the instance's copy of the var.
			if !writesFree(st.pkg, x, local) || readsAny(st.pkg, x, local) {
				return node, nil
			}
			p := l.prop("lambda#"+strconv.Itoa(l.uniq), "", x.ExprType(), x)
			l.uniq++
			return &ir.Ident{Name: p.Name, Type: x.ExprType(), Sym: ir.SymRef(p)}, ir.SkipDir
		case *ir.Call:
			if len(st.heldHandles) > 0 && x.Func.In(st.pkg) != nil {
				if h, _ := handleReceiver(st.pkg, x); h != nil && st.heldHandles[h] {
					return node, nil
				}
			}
			typ := x.ExprType()
			// A render's raise travels whole too: the boundary that hears it
			// is the site's, whose state the lifted body does not hold.
			lifts := st.readsReactiveState(x) || x.ErrorMode == ir.ErrorRender
			if typ == nil || typ.Kind == ir.TypeVoid || !lifts || readsAny(st.pkg, x, local) {
				if x.Func.In(st.pkg) != nil && st.owned[x.Func.In(st.pkg)] {
					fn := funcValue(st.pkg, x)
					p := l.prop("func("+identityOf(x.Func.In(st.pkg))+")", valueName(st.pkg, x), fn.Type, fn)
					x.Callee = &ir.Ident{Name: p.Name, Type: fn.Type, Sym: ir.SymRef(p)}
					x.Func = ir.Ref[*ir.Func]{} /*nil*/
					x.Args = slices.DeleteFunc(x.Args, func(a ir.CallArg) bool { return isOwnerArg(st.pkg, a) })
				}
				return node, nil
			}
			key, ok := exprKey(st.pkg, x)
			if !ok {
				// Undecidable equality: give it a key of its own rather than
				// merge it with a call that may compute something else.
				key = "call#" + strconv.Itoa(l.uniq)
				l.uniq++
			}
			p := l.prop(key, "", typ, x)
			// SkipDir: the call travels to the instantiation site whole, so
			// its arguments stay written against the scope they were read in.
			return &ir.Ident{Name: p.Name, Type: typ, Sym: ir.SymRef(p)}, ir.SkipDir
		case *ir.Select, *ir.Index:
			// Whole, since the list and the index lifted apart are set one
			// after the other, and between them the index may be past the end.
			key, ok := loopElemKey(st.pkg, x)
			if !ok || readsAny(st.pkg, x.(ir.Expr), local) || readsAny(st.pkg, x.(ir.Expr), l.own) {
				return node, nil
			}
			typ := x.(ir.Expr).ExprType()
			p := l.prop(key, "", typ, x.(ir.Expr))
			return &ir.Ident{Name: p.Name, Type: typ, Sym: ir.SymRef(p)}, ir.SkipDir
		case *ir.Ident:
			if x.Sym.In(st.pkg) == nil || !liftableSym(x.Sym.In(st.pkg)) || local[x.Sym.In(st.pkg)] || l.relayed[x.Sym.In(st.pkg)] || l.own[x.Sym.In(st.pkg)] {
				return node, nil
			}
			// The read as the site wrote it, before this walk repoints it, and
			// marked as it was: a synthesized one -- the __ctx_locale the
			// context lowering declares -- is the page's own binding, and
			// rebuilt unmarked html read it off `state`, where nothing is.
			site := *x
			p := l.prop("id("+identityOf(x.Sym.In(st.pkg))+")", "", x.Type, &site)
			// A new read, not the one renamed: a two-way prop's binding and
			// the write-back passPropBindings makes of it share the ident, and
			// renamed in place the write the site keeps wrote the instance's
			// `__p0` -- fyne's `__prop___p0 = __value`.
			read := *x
			read.Name, read.Sym = p.Name, ir.SymRef(p)
			return &read, nil
		}
		return node, nil
	})
}

// loopElemKey is false for a read past an option or an index the program
// wrote, which may stand under a test the site does not make.
func loopElemKey(pkg *ir.Package, n any) (string, bool) {
	switch x := n.(type) {
	case *ir.Select:
		if t := x.Operand.ExprType(); t == nil || t.Kind != ir.TypeStruct {
			return "", false
		}
		key, ok := loopElemKey(pkg, x.Operand)
		return key + "." + x.Field, ok
	case *ir.Index:
		if !x.LoopElem {
			return "", false
		}
		list, ok := loopElemKey(pkg, x.Operand)
		if !ok {
			list, ok = exprKey(pkg, x.Operand)
		}
		at, known := exprKey(pkg, x.Idx)
		return "elem(" + list + "," + at + ")", ok && known
	}
	return "", false
}

// lift is what lifting into one component has declared so far, so several
// bodies lifted into it share one numbering and one prop per value.
type lift struct {
	comp *ir.Component
	inst *ir.NodeInst
	seen map[string]*ir.Param
	// relayed is the parameters of the handlers left inside, which hand the
	// host event's payload on and are nothing the site binds.
	relayed map[ir.Symbol]bool
	// own is the props the lift has declared, which a read already names.
	own  map[ir.Symbol]bool
	uniq int
	pkg  *ir.Package
	// taken and calls are what the lifted body spells (boundNames).
	taken map[string]bool
	calls map[string]int
}

func newLift(pkg *ir.Package, comp *ir.Component, inst *ir.NodeInst, body any) *lift {
	l := &lift{pkg: pkg, comp: comp, inst: inst, seen: map[string]*ir.Param{}, relayed: map[ir.Symbol]bool{}, own: map[ir.Symbol]bool{}}
	l.taken, l.calls = boundNames(pkg, body)
	return l
}

// event is a name for an event of the lifted component.
func (l *lift) event(hint string) string {
	name := unusedName(hint, func(n string) bool { return l.taken[n] || l.calls[n] > 0 })
	l.taken[name] = true
	return name
}

// prop is the lifted component's prop holding value, named hint or, where that
// is empty, after what value reads.
func (l *lift) prop(key, hint string, typ *ir.Type, value ir.Expr) *ir.Param {
	if p, known := l.seen[key]; known {
		return p
	}
	if hint == "" {
		hint = valueName(l.pkg, value)
	}
	// A target may hold a prop in a variable of its name, where one holding a
	// func would answer the body's calls of another. The calls of the func it
	// was made to stand for are its own.
	called := func(n string) bool {
		return typ != nil && typ.Kind == ir.TypeFunc && l.calls[n] > 0 && (n != hint || !strings.HasPrefix(key, "func("))
	}
	name := unusedName(hint, func(n string) bool { return l.taken[n] || called(n) })
	l.taken[name] = true
	p := &ir.Param{Name: name, Type: typ}
	l.seen[key] = p
	l.own[p] = true
	l.comp.Props = append(l.comp.Props, &ir.Prop{Name: p.Name, Type: p.Type, Sym: p})
	l.inst.Props = append(l.inst.Props, ir.Arg{Name: p.Name, Value: value})
	return p
}

// funcValue is the func c calls as a value: a lambda calling it as c does,
// with what it is handed in place of c's arguments. A method's receiver is
// the site's, as c's is, and no parameter of the lambda -- and so is the
// component a func of its own is called on where a target writes that
// receiver as the first argument (isOwnerArg).
func funcValue(pkg *ir.Package, c *ir.Call) *ir.Lambda {
	fn := c.Func.In(pkg)
	wrapper := &ir.Func{Return: fn.Return}
	call := &ir.Call{Type: c.Type, Func: ir.RefTo(fn), Receiver: c.Receiver, ReceiverArg: c.ReceiverArg, TypeArgs: c.TypeArgs}
	for i, a := range c.Args {
		if isOwnerArg(pkg, a) {
			call.Args = append(call.Args, ir.CallArg{Name: a.Name, Value: ir.CloneExprSharingDecls(a.Value)})
			continue
		}
		np := &ir.Param{Name: "__fnArg" + strconv.Itoa(i), Type: a.Value.ExprType()}
		wrapper.Params = append(wrapper.Params, np)
		call.Args = append(call.Args, ir.CallArg{Name: a.Name, Value: &ir.Ident{Name: np.Name, Type: np.Type, Sym: ir.SymRef(np)}})
	}
	if fn.Return == nil || fn.Return.Kind == ir.TypeVoid {
		wrapper.Block = []ir.Stmt{&ir.CallStmt{Call: call}}
	} else {
		wrapper.Block = []ir.Stmt{&ir.Return{Value: call}}
	}
	return &ir.Lambda{Type: &ir.Type{Kind: ir.TypeFunc, Sig: wrapper.FuncSig()}, Func: wrapper}
}

// isOwnerArg reports whether a is the component a func of its own is called
// on, written as an argument (passNoImplicitRecv): what the site has and a
// lifted body does not.
func isOwnerArg(pkg *ir.Package, a ir.CallArg) bool {
	id, ok := a.Value.(*ir.Ident)
	if !ok {
		return false
	}
	_, ok = id.Sym.In(pkg).(*ir.Component)
	return ok
}

// writesFree reports whether lam's body writes a binding declared outside
// local and lam itself.
func writesFree(pkg *ir.Package, lam *ir.Lambda, local map[ir.Symbol]bool) bool {
	if lam.Func == nil {
		return false
	}
	own := map[ir.Symbol]bool{}
	for _, p := range lam.Func.Params {
		own[p] = true
	}
	found := false
	_ = ir.Walk(lam.Func.Block, func(n ir.Node) error {
		if lv, ok := n.(*ir.LocalVar); ok {
			own[lv.Sym] = true
			return nil
		}
		for _, target := range placesWritten(pkg, n) {
			if sym := exprRoot(pkg, target); sym != nil && liftableSym(sym) && !local[sym] && !own[sym] {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}

func readsAny(pkg *ir.Package, e ir.Expr, syms map[ir.Symbol]bool) bool {
	if len(syms) == 0 {
		return false
	}
	found := false
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if id, ok := x.(*ir.Ident); ok && id.Sym.In(pkg) != nil && syms[id.Sym.In(pkg)] {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// readsReactiveState reports whether calling c reads state the owner holds --
// through the callee's body, and through everything that body calls in turn.
func (st *slotChildSynth) readsReactiveState(c *ir.Call) bool {
	if c.Func.In(st.pkg) == nil {
		return false
	}
	reads := map[*ir.Var]bool{}
	st.bodies.pkg = st.pkg
	gatherFuncReads(&st.bodies, c.Func.In(st.pkg), st.reactive, reads, map[*ir.Func]bool{})
	return len(reads) > 0 || st.readsCellProps(c.Func.In(st.pkg), map[*ir.Func]bool{})
}

// readsCellProps reports whether fn, or a function it calls, reads a prop of a
// component built at run time (cells): a method of the instance reading its
// own props, which a call moved into a lifted body could no longer see.
func (st *slotChildSynth) readsCellProps(fn *ir.Func, visited map[*ir.Func]bool) bool {
	if fn == nil || visited[fn] || len(st.cells) == 0 {
		return false
	}
	visited[fn] = true
	refs := st.bodies.of(fn)
	return slices.ContainsFunc(refs.syms, func(s ir.Symbol) bool { return st.cells[s] }) ||
		slices.ContainsFunc(refs.calls, func(f *ir.Func) bool { return st.readsCellProps(f, visited) })
}

// liftableSym reports whether a symbol read inside a node is one declared
// outside it. A func or a component named in an expression is neither state
// nor a capture, so neither becomes a prop, and an event is raised by the site
// that declares it.
func liftableSym(s ir.Symbol) bool {
	switch v := s.(type) {
	case *ir.LoopVar:
		return true
	case *ir.Param:
		return !v.Event
	case *ir.Var:
		return !v.IsConst
	}
	return false
}

// readsFree reports whether e reads what liftValues would make a prop: a
// binding declared outside local, or a call reading state.
func (st *slotChildSynth) readsFree(e ir.Expr, local map[ir.Symbol]bool) bool {
	found := false
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		switch y := x.(type) {
		case *ir.Ident:
			found = y.Sym.In(st.pkg) != nil && liftableSym(y.Sym.In(st.pkg)) && !local[y.Sym.In(st.pkg)]
		case *ir.Call:
			found = st.readsReactiveState(y)
		case *ir.Lambda, *ir.Closure:
			return ir.SkipDir
		}
		if found {
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// varsWithin is each variable n's view binds -- a loop's, a local -- in the
// order written, once: a component's body inlined twice binds the same
// symbol in each. A handler's or a lambda's own locals are not among them:
// they are bound in the body that moves to the site with them.
func varsWithin(n any) []ir.Symbol {
	var stmts []ir.Stmt
	switch x := n.(type) {
	case []ir.Stmt:
		stmts = x
	case ir.Stmt:
		stmts = []ir.Stmt{x}
	}
	var out []ir.Symbol
	seen := map[ir.Symbol]bool{}
	add := func(s ir.Symbol) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		switch x := s.(type) {
		case *ir.For:
			if x.KeySym != nil {
				add(x.KeySym)
			}
			if x.ValueSym != nil {
				add(x.ValueSym)
			}
		case *ir.LocalVar:
			if x.Sym != nil {
				add(x.Sym)
			}
		}
		return true
	})
	return out
}

// symsRead is each of syms that stmts reads, in syms' order.
func symsRead(pkg *ir.Package, stmts []ir.Stmt, syms []ir.Symbol) []ir.Symbol {
	if len(syms) == 0 {
		return nil
	}
	read := map[ir.Symbol]bool{}
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok && id.Sym.In(pkg) != nil {
			read[id.Sym.In(pkg)] = true
		}
		return nil
	})
	var out []ir.Symbol
	for _, s := range syms {
		if read[s] {
			out = append(out, s)
		}
	}
	return out
}

// rebind makes every read of from in stmts a read of to.
func rebind(pkg *ir.Package, stmts []ir.Stmt, from ir.Symbol, to *ir.Param) {
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok && id.Sym.In(pkg) == from {
			id.Sym, id.Name = ir.SymRef(to), to.Name
		}
		return nil
	})
}
