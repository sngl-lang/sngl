package lower

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

var passReactivity = pass{
	name:    "NoReactivity",
	enabled: func(c Features) bool { return !c.Reactivity },
	apply:   lowerReactivity,
}

// reactiveProp is one (node, prop) pair affected by a reactive var.
type reactiveProp struct {
	NodeID string
	Key    string
	KeyPos ast.Pos
	Expr   ir.Expr
	// Comp is the declaration the node targets, kept so updaterStmts can ask
	// whether the instance carries a setter for Key. Nil for a widget.
	Comp *ir.Component
	// Node is the instantiation itself, kept for the prop that cannot be
	// written: rebuilding the instance means building it from every prop the
	// site declared, not only the one that changed.
	Node *ir.NodeInst
	// Instance says the node is a component instance rather than a widget, so
	// the prop is written through the instance's setter instead of assigned to
	// the node. Assigning it was the old behavior and it reached nothing: on
	// html it emitted `__n1.setAttribute("label", ...)` against a node that is
	// not the instance, and the page did not change.
	Instance bool
	// owner is the body the node is written in.
	owner reactivityOwner
}

// reactivityState carries the analysis built up before mutation injection.
type reactivityState struct {
	// bodies is what each function calls, for gatherFuncReads.
	bodies       bodyRefs
	pkg          *ir.Package
	reactiveVars map[*ir.Var]bool
	reverseDeps  map[*ir.Var][]reactiveProp
	reverseSlots map[*ir.Var][]reactiveSlot
	// reverseLive is the props of instances a slot body holds, each written
	// to every instance the site holds when the var changes rather than by
	// re-firing the slot (registerSlotBodyDeps).
	reverseLive map[*ir.Var][]liveProp
	// slotOwners is the body each slot is written in.
	slotOwners map[string]reactivityOwner
	// slotFuncs is each slot's render function once one is built, so a block
	// walked again builds none a second time (buildSlots).
	slotFuncs map[string]*ir.Func
	// renders is each of those in the order built, and rendering the one
	// being built.
	renders   []*slotRender
	rendering *slotRender
	// sites is the instance registry each slot-body instantiation keeps, by
	// the site, so an updater and the render share one.
	sites map[*ir.NodeInst]*slotInstance
	// undriven are the slots no var re-fires: a loop over a const whose body
	// holds a component built at run time. Rendered once, but a slot all the
	// same, and reverseSlots has no key to list one under.
	undriven map[string]bool
	// caps is the target's shape, which the slot lowering needs: whether a
	// component instance is a record decides what the slot attaches and
	// retains.
	caps        Features
	intrinsics  map[string]*ir.Func // CreateNode, AppendChild, RemoveChild, AttachHandler
	idCounter   int
	slotCounter int
	// instCounter names the state each component instantiation inside a slot
	// keeps, so two occurrences in one package never share a list.
	instCounter int
	// places is the func placing a slot's entries, one per kind of container.
	places map[placeKey]*ir.Func
	// platform is the target's identifier, for a diagnostic that has to name
	// it: whether an instance can be rebuilt where it stands is the platform's
	// answer, so the refusal says whose.
	platform string
	// slotDeclSt is the shared declarative state used to lower every
	// reactive-slot body. Sharing keeps the __nN counter monotonic
	// across slots so two slot Funcs in the same package don't
	// collide on `m.__n0` widget fields.
	slotDeclSt *declarativeState
	// slots is what each render slot's synthesized names hold (typeSlots).
	slots map[string]slotTypes
	// slot synthesis owner: the *ir.Component or *ir.Window whose stmt body
	// we're currently walking, so synthesized slot Vars/Funcs get attached
	// to the right scope.
	owner reactivityOwner
	// held records the instance registries each component owns, in the order
	// they were opened, so its teardown can destroy what it holds. Keyed by
	// component because a window's registries live as long as the page does.
	held map[*ir.Component][]*slotInstance
	// anchors is each render slot's anchor a component keeps, which an
	// instance's teardown lets go of: the platform hands back one it
	// holds a reference to, and a destroyed record held it to the end.
	anchors map[*ir.Component][]*ir.Var
	// pageHeld is every registry the page scope holds, in the order the
	// walks opened them: the package body's and those of a component the
	// build spliced into it, whose vars are the page's.
	pageHeld []pageRegistry
	// refresh is how a write to page state reaches the instances reading it
	// (page_refresh.go).
	refresh *pageRefresh
	// root is the component a build is rooted at, whose state and registries
	// are the page's, or nil. inTest says the walk is in a test's body, and
	// wrote is the function a test calls after writing each var
	// (testWriteUpdates).
	root        *ir.Component
	inTest      bool
	wrote       map[*ir.Var]*ir.Func
	setters     map[setterKey]*ir.Func
	setterFuncs map[*ir.Func]bool
	memo        *memoState
	// err holds the first fatal lowering diagnostic (e.g. an unsupported
	// nested reactive structure). Recorded rather than panicked so the
	// build fails with a positioned compile error; the partially-built IR
	// is discarded once lowerReactivity returns this.
	err error
}

// failf records the first fatal reactivity-lowering diagnostic, prefixed
// with the source position when available. Subsequent calls are ignored so
// the earliest, most-relevant error wins. Callers keep walking after this
// (building otherwise-harmless IR); lowerReactivity returns st.err and the
// malformed IR is never used.
func (st *reactivityState) failf(pos ast.Pos, format string, args ...any) {
	if st.err != nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	if pos.IsValid() {
		msg = pos.String() + ": " + msg
	}
	st.err = fmt.Errorf("%s", msg)
}

// declinef is failf for a program the platform declines: one that checked
// clean, and that a platform with the capability it lacks would build.
func (st *reactivityState) declinef(pos ast.Pos, format string, args ...any) {
	if st.err != nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	if pos.IsValid() {
		msg = pos.String() + ": " + msg
	}
	st.err = &ir.TargetDeclined{Target: st.platformName(), Msg: msg}
}

// childOp records the package-level childOp's error as this pass's.
func (st *reactivityState) childOp(op ir.ProtocolOp, parent, child ir.Expr) *ir.CallStmt {
	name := ir.NodeOpAppendChild
	if op == ir.ProtocolRemove {
		name = ir.NodeOpRemoveChild
	}
	stmt, err := childOp(st.pkg, st.intrinsics[name], op, parent, child, st.caps.language)
	if err != nil {
		st.failf(ast.Pos{}, "%v", err)
	}
	return stmt
}

// reactiveSlot records a per-If/per-For reactive dep. SlotID names the
// synthetic __slot<N>; GenFunc is the synthesized __renderSlot<N> Func
// (populated in a later task).
type reactiveSlot struct {
	SlotID    string
	GenFunc   *ir.Func
	ParentRef ir.Expr // ident the source-position CallStmt uses; same ref re-used for splice updaters
}

// liveProp is one prop of an instantiation in a slot body whose value reads
// nothing the slot binds, so one value is right for every instance the site
// holds.
type liveProp struct {
	node   *ir.NodeInst
	key    string
	expr   ir.Expr
	slotID string
	// owner is the scope the slot belongs to, where the site's registry is
	// declared whichever block first asks for it.
	owner reactivityOwner
}

// cloneIdent shallow-copies an *ir.Ident so two splices do not alias the
// same pointer. Non-Ident expressions pass through unchanged (parent refs
// are always Idents today).
func cloneIdent(e ir.Expr) ir.Expr {
	id, ok := e.(*ir.Ident)
	if !ok {
		return e
	}
	cp := *id
	return &cp
}

// reactivityOwner is the closest enclosing scope that owns synthesized
// Vars/Funcs. Either a *ir.Component or *ir.Window.
type reactivityOwner interface {
	addVar(v *ir.Var)
	addFunc(f *ir.Func)
}

type compOwner struct{ c *ir.Component }

func (o compOwner) addVar(v *ir.Var)   { o.c.Vars = append(o.c.Vars, v) }
func (o compOwner) addFunc(f *ir.Func) { o.c.Funcs = append(o.c.Funcs, f) }

// pkgOwner is the package, whose body is the application's view.
type pkgOwner struct {
	pkg *ir.Package
	// root is what the owner's top-level render slots are parented to when
	// it is not `__root`: the application, ir.AppParent, for the package
	// body.
	root string
}

func (o pkgOwner) addVar(v *ir.Var)   { o.pkg.Vars = append(o.pkg.Vars, v) }
func (o pkgOwner) addFunc(f *ir.Func) { o.pkg.Funcs = append(o.pkg.Funcs, f) }

func (st *reactivityState) freshNodeID(n *ir.NodeInst) string {
	id := "__n" + strconv.Itoa(st.idCounter)
	st.pkg.NameLoweredID(id, n)
	st.idCounter++
	return id
}

// lowerReactivity runs two passes over the package: first collects reverse
// deps and assigns synthetic IDs, then walks every Stmt slice splicing
// updater Assigns after every mutation that touches a tracked Var.
func lowerReactivity(pkg *ir.Package, caps Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	st := &reactivityState{
		pkg:          pkg,
		caps:         caps,
		platform:     opts.Platform,
		reactiveVars: collectReactiveVars(pkg),
		reverseDeps:  make(map[*ir.Var][]reactiveProp),
		reverseSlots: make(map[*ir.Var][]reactiveSlot),
		reverseLive:  make(map[*ir.Var][]liveProp),
		slotOwners:   map[string]reactivityOwner{},
		slotFuncs:    map[string]*ir.Func{},
		sites:        make(map[*ir.NodeInst]*slotInstance),
		undriven:     map[string]bool{},
		intrinsics:   make(map[string]*ir.Func),
		places:       map[placeKey]*ir.Func{},
		held:         make(map[*ir.Component][]*slotInstance),
		anchors:      make(map[*ir.Component][]*ir.Var),
		root:         rootComponent(pkg, opts),
		wrote:        map[*ir.Var]*ir.Func{},
		setters:      map[setterKey]*ir.Func{},
		setterFuncs:  map[*ir.Func]bool{},
	}
	for _, op := range ir.NodeOps {
		st.intrinsics[op] = nodeOpFunc(op)
	}
	for _, comp := range pkg.Components {
		keyLoopInstances(pkg, comp.Stmts, nil)
	}
	keyLoopInstances(pkg, pkg.Body, nil)
	if !caps.InlineSlots {
		for _, comp := range pkg.Components {
			comp.Stmts = st.slotFlows(comp.Stmts)
		}
		pkg.Body = st.slotFlows(pkg.Body)
	}
	// Pass 1: collect reverse deps per owner scope.
	for _, comp := range pkg.Components {
		st.owner = compOwner{comp}
		st.collectFromStmts(comp.Stmts)
	}
	// The package body is a view like the others, and its parent is the
	// application: a reactive `if` there -- a window under `if details` --
	// re-renders into it.
	st.owner = pkgOwner{pkg: pkg, root: ir.AppParent}
	st.collectFromStmts(pkg.Body)
	st.typeSlots()
	st.planPageRefresh(st.root)
	st.planMemo()
	// Pass 2: rewrite + inject. Delegates to existing injectIntoStmts;
	// future tasks add slot synthesis here.

	// One injection per func, whoever reaches it first. A func reached from
	// several owners is one body, and the updaters a walk adds are the whole
	// package's rather than that owner's -- so a second pass over it appends a
	// second copy of the same patches.
	//
	//
	// Every body's render slots are built, and its reactive structures
	// rewritten into calls of them, before any update is injected: a handler
	// of a component built at run time writing the page's state is walked
	// before the package body, and its re-fire of the page's slot reading it
	// was dropped for want of the slot's function, or parented to the
	// instance's own root for want of the slot's parent. A click there wrote
	// the var and redrew nothing on fyne, gtk4 and html
	// (cmd/sngl/testdata/instance_writes_page_state_runs.txt).
	for _, comp := range pkg.Components {
		st.owner = compOwner{comp}
		comp.Stmts = st.buildAndRewrite(comp.Stmts)
	}
	st.owner = pkgOwner{pkg: pkg, root: ir.AppParent}
	pkg.Body = st.buildAndRewrite(pkg.Body)
	injected := map[*ir.Func]bool{}
	for _, comp := range pkg.Components {
		st.owner = compOwner{comp}
		comp.Stmts = st.injectIntoStmts(comp.Stmts)
		for _, f := range comp.Funcs {
			if injected[f] || st.setterFuncs[f] {
				continue
			}
			injected[f] = true
			f.Block = st.rewriteAndInject(f.Block)
		}
	}
	// The package body, whose parent is the application.
	st.owner = pkgOwner{pkg: pkg, root: ir.AppParent}
	pkg.Body = st.injectIntoStmts(pkg.Body)
	// Package-level funcs last, because the walks above are what create most
	// of them. A reactive `if` or `for` in a window body is lifted into a
	// synthesized `__renderSlotN` whose Block is the *uninjected* statements,
	// and that func is added to its owner while the body is being walked -- so
	// injecting into pkg.Funcs before the walks reaches a list the slot
	// renders are not in yet, and every updater inside one is dropped.
	//
	// `picked = it` in a `@click` inside a `for` lost its `__n0.text =
	// picked` on fyne, gtk4 and html, and lost it silently: the handler still
	// compiles and still writes the var, and nothing redraws.
	//
	// rewriteAndInject rather than injectIntoStmts: a lifted block may itself hold a reactive
	// structure, and only the first of the two rewrites one. A genuinely
	// top-level func is unaffected -- an `if` in an imperative body carries no
	// LoweredSlotID, so there is nothing for the rewrite half to match.
	//
	// An owned func is skipped: the checker registers a component-body func in
	// pkg.Funcs *as well*, and its owner's loop above has already injected.
	owned := ownedFuncs(pkg)
	// A package func is not handed the body's root to synthesize: `__root` is
	// what it has always been given.
	if o, ok := st.owner.(pkgOwner); ok {
		o.root = ""
		st.owner = o
	}
	for _, f := range pkg.Funcs {
		if owned[f] || injected[f] || st.setterFuncs[f] {
			continue
		}
		injected[f] = true
		st.inTest = f.IsTest
		f.Block = st.rewriteAndInject(f.Block)
		st.inTest = false
	}
	// After the walks, because a registry only exists once the slot render
	// that opened it has been built.
	st.fillPageRefresh()
	st.settleSlotRenders()
	st.destroyHeld()
	st.memo.apply()
	dropUnusedRoots(pkg)
	if st.err == nil && st.slotDeclSt != nil {
		st.err = st.slotDeclSt.err
	}
	return st.err
}

// ownedFuncs is every func a component owns, by pointer. The same
// *ir.Func may be owned twice over -- the checker registers a component-body
// func in pkg.Funcs as well -- and is one entry either way.
func ownedFuncs(pkg *ir.Package) map[*ir.Func]bool {
	out := map[*ir.Func]bool{}
	for _, o := range ir.Owners(pkg) {
		if o.Comp == nil {
			continue
		}
		for _, f := range o.Funcs {
			out[f] = true
		}
	}
	return out
}

// rewriteAndInject is the unified pass-2 walk. Synthesizes slot Vars for
// every reactive If/For collected in pass-1, then delegates to
// injectIntoStmts for prop-updater injection. Future tasks add slot
// generator Funcs and structural rewrites.
func (st *reactivityState) rewriteAndInject(stmts []ir.Stmt) []ir.Stmt {
	return st.injectIntoStmts(st.buildAndRewrite(stmts))
}

// buildAndRewrite builds the render functions of the slots written in stmts
// and replaces each reactive If/For with a call of its own.
func (st *reactivityState) buildAndRewrite(stmts []ir.Stmt) []ir.Stmt {
	st.buildSlots(stmts)
	return st.rewriteReactiveStructures(stmts, nil)
}

// buildSlots builds the render function of each slot written in stmts that
// has none yet, on the owner being walked, and points every slot record at
// it.
func (st *reactivityState) buildSlots(stmts []ir.Stmt) {
	// If any reactive slots exist on this owner, synthesize a __root Var,
	// the container its top-level slots render into (ownerRootType).
	// Platforms bind it to their root-container reference at codegen time.
	if len(st.reverseSlots) > 0 || len(st.undriven) > 0 {
		st.synthesizeRootVar()
	}
	// Collect unique slot IDs from reverseSlots so each Func is built once.
	uniqueSlots := maps.Clone(st.undriven)
	for _, slots := range st.reverseSlots {
		for _, slot := range slots {
			uniqueSlots[slot.SlotID] = true
		}
	}
	// Build one slot var + Func per unique ID. Sort for deterministic
	// codegen output: slot vars enter comp.Vars in this order and
	// propagate downstream (e.g. JS state object field order).
	// Each owner holds only the slots written in the block being walked:
	// reverseSlots is the package's, and a var for each of them on every
	// owner gave each of the Pokédex's 70 records on gtk4 all 48 of its
	// slots, 1.5% of which it rendered -- and the package body a second
	// `__slotN` of a component's.
	own := map[string]bool{}
	for id := range uniqueSlots {
		if st.buildRenderSlotForProbe(id, stmts) {
			own[id] = true
		}
	}
	uniqueSlots = own
	slotIDs := make([]string, 0, len(uniqueSlots))
	for id := range uniqueSlots {
		slotIDs = append(slotIDs, id)
	}
	slices.Sort(slotIDs)
	built := map[string]*ir.Func{}
	for _, slotID := range slotIDs {
		st.synthesizeSlotVar(slotID)
		if st.slotFuncs[slotID] != nil {
			continue
		}
		fn := st.buildRenderSlotFor(slotID, stmts)
		if fn != nil {
			st.owner.addFunc(fn)
			built[slotID] = fn
			st.slotFuncs[slotID] = fn
		}
	}
	// Wire GenFunc on every reactiveSlot record so updatersFor can reach the
	// Func through the reverseSlots map. rewriteAndInject runs once per block
	// (component body, each func body, each timer handler); a slot's GenFunc is
	// built only by the block that actually contains its If/For, so only
	// overwrite when this block built it. Otherwise a later block without the
	// If/For (e.g. a timer @tick handler that merely mutates the slot's dep)
	// would clobber GenFunc back to nil, and updatersFor would skip splicing
	// the __renderSlotN re-fire there — leaving timer-driven reactive slots
	// (the carousel) un-updated.
	for v, slots := range st.reverseSlots {
		for i := range slots {
			if fn := built[slots[i].SlotID]; fn != nil {
				slots[i].GenFunc = fn
			}
		}
		st.reverseSlots[v] = slots
	}
}

// rewriteReactiveStructures replaces every *ir.If/*ir.For carrying a
// LoweredSlotID with a CallStmt to its slot generator. The parent
// reference is the synthetic ident for the enclosing NodeInst — passed
// in via the recursion stack.
func (st *reactivityState) rewriteReactiveStructures(stmts []ir.Stmt, parentRef ir.Expr) []ir.Stmt {
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.If:
			if n.LoweredSlotID != "" {
				ref := parentRef
				if ref == nil {
					ref = st.rootRef()
				}
				st.recordSlotParent(n.LoweredSlotID, ref)
				out = append(out, st.slotCall(n.LoweredSlotID, ref))
				continue
			}
			n.Body = st.rewriteReactiveStructures(n.Body, parentRef)
			n.Else = st.rewriteReactiveStructures(n.Else, parentRef)
		case *ir.Match:
			// Imperative: passMatch wrote a view's as the chain here.
			for _, arm := range n.Arms {
				arm.Body = st.rewriteReactiveStructures(arm.Body, parentRef)
			}
		case *ir.For:
			if n.LoweredSlotID != "" {
				ref := parentRef
				if ref == nil {
					ref = st.rootRef()
				}
				st.recordSlotParent(n.LoweredSlotID, ref)
				out = append(out, st.slotCall(n.LoweredSlotID, ref))
				continue
			}
			n.Body = st.rewriteReactiveStructures(n.Body, parentRef)
			n.Else = st.rewriteReactiveStructures(n.Else, parentRef)
		case *ir.NodeInst:
			// A surface is a rendering root rather than an element its slots
			// render into -- html writes its document from one -- so what it
			// holds is parented as an owner's top level is.
			if n.Component.In(st.pkg) != nil && ir.IsSurface(n.Component.In(st.pkg)) {
				if kids := ir.WidgetChildren(n); kids != nil {
					n.Children = st.rewriteReactiveStructures(kids, handleRef("__root", handleType(st.pkg, n)))
				}
				for h := range n.Handlers() {
					h.Func().Block = st.rewriteReactiveStructures(h.Func().Block, parentRef)
				}
				out = append(out, s)
				continue
			}
			// If any direct child is a reactive If/For we need a stable
			// element ref for it to thread through to the slot updater.
			kids := ir.WidgetChildren(n)
			if n.ID == "" && childrenContainReactiveSlot(kids) {
				n.ID = st.freshNodeID(n)
			}
			pref := handleRef(n.ID, handleType(st.pkg, n))
			if kids != nil {
				n.Children = st.rewriteReactiveStructures(kids, pref)
			}
			for h := range n.Handlers() {
				h.Func().Block = st.rewriteReactiveStructures(h.Func().Block, parentRef)
			}
		case *ir.SlotInst:
			n.Children = st.rewriteReactiveStructures(n.Children, parentRef)
		case *ir.ErrorBoundary:
			n.Children = st.rewriteReactiveStructures(n.Children, parentRef)
		case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Toggle, *ir.ContextProvider,
			*ir.Break, *ir.Continue:
			// Leaf/non-structural stmts — no nested reactive If/For to rewrite.
			// (ContextProvider is gone by reactivity time if NoContext cap is
			// set; if not, codegen never sees a reactive lowering — kept here
			// for completeness.)
		default:
			panic(fmt.Sprintf("rewriteReactiveStructures: unhandled %T", n))
		}
		out = append(out, s)
	}
	return out
}

// childrenContainReactiveSlot reports whether any direct child of a
// NodeInst is a reactive If/For (i.e. carries a LoweredSlotID). Used to
// force an enclosing element ref so slot updaters have a stable parent.
// A boundary's children are the node's children, as rewriteReactiveStructures
// passes the node's ref through one.
func childrenContainReactiveSlot(stmts []ir.Stmt) bool {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.If:
			if n.LoweredSlotID != "" {
				return true
			}
		case *ir.For:
			if n.LoweredSlotID != "" {
				return true
			}
		case *ir.ErrorBoundary:
			if childrenContainReactiveSlot(n.Children) {
				return true
			}
		}
	}
	return false
}

// recordSlotParent stamps the parent ref onto every reactiveSlot record
// with this SlotID. The same ref is reused by updatersFor when splicing
// re-renders so structurally-reactive children re-attach to the correct
// parent on mutation.
func (st *reactivityState) recordSlotParent(slotID string, parentRef ir.Expr) {
	for v, slots := range st.reverseSlots {
		for i := range slots {
			if slots[i].SlotID == slotID {
				slots[i].ParentRef = cloneIdent(parentRef)
			}
		}
		st.reverseSlots[v] = slots
	}
}

// slotCall emits CallStmt __renderSlotN(parentRef).
func (st *reactivityState) slotCall(slotID string, parentRef ir.Expr) *ir.CallStmt {
	if parentRef == nil {
		// Top-level reactive If/For: use the "__root" sentinel. Platforms
		// translate this to their root container reference.
		parentRef = st.rootRef()
	}
	// Find the synthesized Func on the current owner.
	want := renderFuncName(slotID)
	var fn *ir.Func
	switch o := st.owner.(type) {
	case compOwner:
		for _, f := range o.c.Funcs {
			if f.Name == want {
				fn = f
				break
			}
		}
	case pkgOwner:
		for _, f := range o.pkg.Funcs {
			if f.Name == want {
				fn = f
				break
			}
		}
	}
	return &ir.CallStmt{Call: &ir.Call{
		Type: ir.TypVoid,
		Func: ir.RefTo(fn),
		Args: []ir.CallArg{{Value: parentRef}},
	}}
}

// synthesizeSlotVar creates the per-slot `__slotN list[<node>]` Var and
// attaches it to the current owner. Idempotent — returns the existing
// Var if one was already created.
func (st *reactivityState) synthesizeSlotVar(slotID string) *ir.Var {
	if existing := st.findSlotVar(slotID); existing != nil {
		return existing
	}
	v := &ir.Var{
		Name:        slotID,
		Type:        ir.ListOf(st.slotElemType(slotID)),
		Init:        &ir.ListLit{Type: ir.ListOf(st.slotElemType(slotID)), Elems: nil},
		Synthesized: true,
	}
	st.owner.addVar(v)
	return v
}

// slotIdent references the per-slot `__slotN` Var, creating it on first use.
func (st *reactivityState) slotIdent(slotID string) *ir.Ident {
	v := st.synthesizeSlotVar(slotID)
	return &ir.Ident{
		Name:        slotID,
		Type:        v.Type,
		Sym:         ir.SymRef(v),
		Synthesized: true,
	}
}

// synthesizeRootVar creates the `__root` Var on the current owner
// if it doesn't exist yet. Idempotent. Marked Synthesized so codegen
// can detect it.
func (st *reactivityState) synthesizeRootVar() {
	// The application is no var of the program's: every platform names it.
	if st.rootName() == ir.AppParent {
		return
	}
	if existing := st.findSlotVar(st.rootName()); existing != nil {
		return
	}
	v := &ir.Var{
		Name:        st.rootName(),
		Type:        st.ownerRootType(st.owner),
		Synthesized: true,
	}
	st.owner.addVar(v)
}

// dropUnusedRoots removes each root var no render names: an owner has one for
// any reactive slot, and only a slot at the top of its body renders into it.
func dropUnusedRoots(pkg *ir.Package) {
	isRoot := func(v *ir.Var) bool { return v.Synthesized && v.Name == recordRoot }
	for _, comp := range pkg.Components {
		if slices.ContainsFunc(comp.Vars, isRoot) && !usesRoot(comp) {
			comp.Vars = slices.DeleteFunc(comp.Vars, isRoot)
		}
	}
	if !slices.ContainsFunc(pkg.Vars, isRoot) {
		return
	}
	owned := ownedFuncs(pkg)
	if slices.ContainsFunc(pkg.Body, rendersInto) || slices.ContainsFunc(pkg.Funcs, func(f *ir.Func) bool {
		return !owned[f] && slices.ContainsFunc(f.Block, rendersInto)
	}) {
		return
	}
	pkg.Vars = slices.DeleteFunc(pkg.Vars, isRoot)
}

// rootName is the var the owner's top-level render slots are parented to: a
// component's own `__root`, a window's, or the application for the package
// body.
func (st *reactivityState) rootName() string {
	if o, ok := st.owner.(pkgOwner); ok && o.root != "" {
		return o.root
	}
	return "__root"
}

// rootRef names the container the owner's top-level render slots are
// parented to. The application is no var, so its name carries no symbol --
// a nil *ir.Var in an ir.Symbol is not a nil symbol.
func (st *reactivityState) rootRef() *ir.Ident {
	ref := handleRef(st.rootName(), st.ownerRootType(st.owner))
	if v := st.findSlotVar(st.rootName()); v != nil {
		ref.Sym = ir.SymRef(v)
	}
	return ref
}

func (st *reactivityState) findSlotVar(name string) *ir.Var {
	switch o := st.owner.(type) {
	case compOwner:
		for _, v := range o.c.Vars {
			if v.Name == name {
				return v
			}
		}
	case pkgOwner:
		for _, v := range o.pkg.Vars {
			if v.Name == name {
				return v
			}
		}
	}
	return nil
}

func collectReactiveVars(pkg *ir.Package) map[*ir.Var]bool {
	out := programVars(pkg)
	maps.DeleteFunc(out, func(v *ir.Var, _ bool) bool { return v.Untracked })
	return out
}

func programVars(pkg *ir.Package) map[*ir.Var]bool {
	out := make(map[*ir.Var]bool)
	add := func(vars []*ir.Var) {
		for _, v := range vars {
			if v != nil && !v.IsConst {
				out[v] = true
			}
		}
	}
	add(pkg.Vars)
	for _, comp := range pkg.Components {
		add(comp.Vars)
	}
	return out
}

func (st *reactivityState) collectFromStmts(stmts []ir.Stmt) {
	for _, s := range stmts {
		st.collectFromStmt(s)
	}
}

func (st *reactivityState) collectFromStmt(s ir.Stmt) {
	switch n := s.(type) {
	case *ir.NodeInst:
		st.collectFromNode(n)
	case *ir.If:
		st.collectFromIf(n)
		if n.LoweredSlotID == "" {
			// An arm the build folds away is never rendered, so a prop of a
			// node in it has no node to write: an override's `if direction ==
			// ui.Orientation.horizontal`, spliced with the default, wrote gtk4's
			// unbuilt horizontal box on every write of `disabled`, and GTK
			// reported a NULL widget (cmd/sngl/testdata/c_gtk4_radio_disabled_runs.txt).
			if taken, known := foldedBool(st.pkg, n.Cond); known {
				if taken {
					st.collectFromStmts(n.Body)
				} else {
					st.collectFromStmts(n.Else)
				}
				break
			}
			st.collectFromStmts(n.Body)
			st.collectFromStmts(n.Else)
		} else {
			// Reactive slot: the body is re-rendered wholesale on every
			// re-fire, so its bound props must not register standalone
			// prop-updaters (those would reference per-slot element ids that
			// only exist inside the slot func, leaking into outside handlers).
			// What the body reads reaches it through the instances it holds,
			// or re-fires the slot where it cannot.
			st.registerSlotBodyDeps(n, n.LoweredSlotID)
		}
	case *ir.Match:
		for _, arm := range n.Arms {
			st.collectFromStmts(arm.Body)
		}
	case *ir.For:
		st.collectFromFor(n)
		if n.LoweredSlotID == "" {
			st.collectFromStmts(n.Body)
			st.collectFromStmts(n.Else)
		} else {
			st.registerSlotBodyDeps(n, n.LoweredSlotID)
		}
	case *ir.SlotInst:
		st.collectFromStmts(n.Children)
	case *ir.ErrorBoundary:
		st.collectFromStmts(n.Children)
	case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Toggle, *ir.ContextProvider,
		*ir.Break, *ir.Continue:
		// Non-visual stmts — no reactive props/slots to collect from.
		// Imperative-handler dataflow is tracked at injection time.
	default:
		panic(fmt.Sprintf("collectFromStmt: unhandled %T", n))
	}
}

func (st *reactivityState) collectFromNode(n *ir.NodeInst) {
	// The same question passDeclarative asks to choose CreateComponent over
	// CreateNode, asked here because the answer decides how the prop is
	// written. By this pass a node still targeting a component with a body is
	// one the inliner could not flatten -- a recursive cycle, or an
	// instantiation under a dynamic `for`.
	instance := n.Component.In(st.pkg) != nil && hasRealComponentBody(n.Component.In(st.pkg))
	for prop := range n.ValueProps() {
		deps := st.exprDeps(prop.Value)
		if len(deps) == 0 {
			continue
		}
		if n.ID == "" {
			n.ID = st.freshNodeID(n)
		}
		for v := range deps {
			st.reverseDeps[v] = append(st.reverseDeps[v], reactiveProp{
				NodeID:   n.ID,
				Key:      prop.Name,
				KeyPos:   prop.NamePos,
				Expr:     prop.Value,
				Instance: instance,
				Comp:     n.Component.In(st.pkg),
				Node:     n,
				owner:    st.owner,
			})
		}
	}
	st.collectFromStmts(ir.WidgetChildren(n))
}

func (st *reactivityState) collectFromIf(n *ir.If) {
	deps := st.exprDeps(n.Cond)
	if len(deps) == 0 {
		return
	}
	slot := reactiveSlot{SlotID: st.freshSlotID()}
	for v := range deps {
		st.reverseSlots[v] = append(st.reverseSlots[v], slot)
	}
	n.LoweredSlotID = slot.SlotID
}

func (st *reactivityState) collectFromFor(n *ir.For) {
	// A loop of a stack's pages, on a target that writes a document or a
	// route per page, is decided per document: each holds one copy, and the
	// loop is gone before anything renders it.
	if loopsOverPages(n) {
		return
	}
	deps := st.exprDeps(n.Iter)
	// A loop over a const is a slot too when its body needs one, the way a loop
	// over state is. Left standing, each copy's bound prop got an updater of
	// its own under the one id the lowering gave the body, and a condition in it
	// became a render func reading a loop variable only the host loop binds.
	if len(deps) == 0 && !st.bodyNeedsSlot(n.Body) && !st.bodyNeedsSlot(n.Else) {
		return
	}
	slot := reactiveSlot{SlotID: st.freshSlotID()}
	for v := range deps {
		st.reverseSlots[v] = append(st.reverseSlots[v], slot)
	}
	if len(deps) == 0 {
		st.undriven[slot.SlotID] = true
	}
	n.LoweredSlotID = slot.SlotID
}

// registerSlotBodyDeps subscribes the body of the reactive If/For s, whose
// slot is slotID, to the vars it reads.
//
// The slot re-renders on what its structure reads, and a prop of an instance
// in the body is handed to the instances the site holds instead: a registry
// updater writes each live one through its setter, so the widgets inside are
// patched where they stand (passSlotChildInstances lifts every node that
// reads state into such an instance). That needs one value to be right for
// every copy, so a prop reading something the slot binds -- a loop variable,
// a local -- re-fires the slot as before, and so does any other read the body
// renders from: a plain node's prop, a nested condition or iterable, and a
// #[construct] prop, which only a rebuild can answer. Deduped per var.
func (st *reactivityState) registerSlotBodyDeps(s ir.Stmt, slotID string) {
	bound := boundWithin(s)
	var arms [][]ir.Stmt
	switch n := s.(type) {
	case *ir.If:
		arms = [][]ir.Stmt{n.Body, n.Else}
	case *ir.For:
		arms = [][]ir.Stmt{n.Body, n.Else}
	}
	slotDeps := func(e ir.Expr) {
		for v := range st.exprDeps(e) {
			st.addSlotDep(v, slotID)
		}
	}
	var walk func([]ir.Stmt)
	walk = func(ss []ir.Stmt) {
		for _, s := range ss {
			switch n := s.(type) {
			case *ir.NodeInst:
				live := isInstanceNode(st.pkg, n)
				for p := range n.ValueProps() {
					if !live || p.Name == "" || !componentAbsorbs(n.Component.In(st.pkg), p.Name) || readsAny(st.pkg, p.Value, bound) {
						slotDeps(p.Value)
						continue
					}
					for v := range st.exprDeps(p.Value) {
						st.addLiveDep(v, liveProp{node: n, key: p.Name, expr: p.Value, slotID: slotID, owner: st.owner})
					}
				}
				walk(ir.WidgetChildren(n))
			case *ir.If:
				slotDeps(n.Cond)
				walk(n.Body)
				walk(n.Else)
			case *ir.Match:
				slotDeps(n.Subject)
				for _, arm := range n.Arms {
					for _, p := range arm.Patterns {
						slotDeps(p)
					}
					walk(arm.Body)
				}
			case *ir.For:
				slotDeps(n.Iter)
				walk(n.Body)
				walk(n.Else)
			case *ir.SlotInst:
				walk(n.Children)
			case *ir.ErrorBoundary:
				walk(n.Children)
			}
		}
	}
	for _, arm := range arms {
		walk(arm)
	}
}

// boundWithin is every binding s declares for its own body: loop variables
// and locals, its own and those of what it holds.
func boundWithin(s ir.Stmt) map[ir.Symbol]bool {
	out := map[ir.Symbol]bool{}
	_ = ir.WalkStmts(s, func(x ir.Stmt) error {
		switch n := x.(type) {
		case *ir.For:
			if n.KeySym != nil {
				out[n.KeySym] = true
			}
			if n.ValueSym != nil {
				out[n.ValueSym] = true
			}
		case *ir.LocalVar:
			if n.Sym != nil {
				out[n.Sym] = true
			}
		}
		return nil
	})
	return out
}

// addLiveDep records that a write to v hands p's site its new value.
func (st *reactivityState) addLiveDep(v *ir.Var, p liveProp) {
	for _, q := range st.reverseLive[v] {
		if q.node == p.node && q.key == p.key {
			return
		}
	}
	st.reverseLive[v] = append(st.reverseLive[v], p)
}

// keyLoopInstances keys each component built at run time under a loop that
// tells its copies apart by identity (ir.For.Identity) by the copy it is in,
// so the slot holding the instances keeps each with its copy rather than its
// position: a list that drops its first element hands every later row its own
// instance, not the one before it.
func keyLoopInstances(pkg *ir.Package, stmts []ir.Stmt, loops []*ir.For) {
	for _, s := range stmts {
		if fs, ok := s.(*ir.For); ok {
			keyLoopInstances(pkg, fs.Body, append(slices.Clip(loops), fs))
			keyLoopInstances(pkg, fs.Else, loops)
			continue
		}
		if n, ok := s.(*ir.NodeInst); ok && n.Key == nil && Keyed(loops) &&
			n.Component.In(pkg) != nil && ir.RuntimeInstance(pkg, n.Component.In(pkg)) && hasRealComponentBody(n.Component.In(pkg)) {
			n.Key = CopyIdentity(loops)
		}
		for _, b := range ir.ViewBlocks(s) {
			keyLoopInstances(pkg, *b, loops)
		}
	}
}

// siteInstance is the registry an instantiation in a slot body keeps, made
// by whichever of the render and an updater asks first -- an updater in a
// block walked before the slot's own -- and declared on the slot's owner.
func (st *reactivityState) siteInstance(n *ir.NodeInst, owner reactivityOwner) *slotInstance {
	if si := st.sites[n]; si != nil {
		return si
	}
	saved := st.owner
	st.owner = owner
	si := st.newSlotInstance(n)
	st.owner = saved
	st.sites[n] = si
	return si
}

// liveUpdaters hands every instance each site holds the new value of the
// props that read the var, one loop per site. A site whose slot this update
// re-renders is left to the render, which hands the value itself.
//
//	for var <v> = <live> {
//	    lower.UpdateComponent(<v>, "<prop>", <expr>)
//	}
func (st *reactivityState) liveUpdaters(props []liveProp, slots []reactiveSlot, rewrite map[ir.Symbol]ir.Expr) []ir.Stmt {
	refired := map[string]bool{}
	for _, s := range slots {
		if s.GenFunc != nil {
			refired[s.SlotID] = true
		}
	}
	var order []*ir.NodeInst
	bySite := map[*ir.NodeInst][]liveProp{}
	for _, p := range props {
		if refired[p.slotID] {
			continue
		}
		if bySite[p.node] == nil {
			order = append(order, p.node)
		}
		bySite[p.node] = append(bySite[p.node], p)
	}
	var out []ir.Stmt
	for _, n := range order {
		si := st.siteInstance(n, bySite[n][0].owner)
		update := func(inst ir.Expr) []ir.Stmt {
			var body []ir.Stmt
			for _, p := range bySite[n] {
				body = append(body, &ir.CallStmt{Call: &ir.Call{
					Type: ir.TypVoid,
					Func: ir.RefTo(st.intrinsics[ir.NodeOpUpdateComponent]),
					Args: []ir.CallArg{
						{Value: inst},
						{Value: &ir.Literal{Type: ir.TypString, Value: p.key}},
						{Value: rewriteIdentsToCaptures(st.pkg, deepCloneExpr(p.expr), rewrite)},
					},
				}})
			}
			return body
		}
		if si.keyed() {
			k := &ir.LoopVar{Name: si.live.Name + "_uk", Type: ir.TypString}
			v := &ir.LoopVar{Name: si.live.Name + "_uv", Type: si.elem}
			out = append(out, &ir.For{
				Key: k.Name, KeySym: k, Value: v.Name, ValueSym: v,
				Iter: varRef(si.live), ElemType: si.elem,
				Body: update(&ir.Ident{Name: v.Name, Type: si.elem, Sym: ir.SymRef(v), Synthesized: true}),
			})
			continue
		}
		v := &ir.LoopVar{Name: si.live.Name + "_uv", Type: si.elem}
		out = append(out, &ir.For{
			Key: v.Name, KeySym: v,
			Iter: varRef(si.live), ElemType: si.elem,
			Body: update(&ir.Ident{Name: v.Name, Type: si.elem, Sym: ir.SymRef(v), Synthesized: true}),
		})
	}
	return out
}

// bodyNeedsSlot reports whether a loop body renders anything a slot has to
// reconcile: an expression reading a reactive var -- what registerSlotBodyDeps
// would subscribe the slot to -- or a component built at run time, whose copies
// only a slot keeps a list of. Outside one, each copy was assigned to the one
// field the node's id named and only the last reached the widget tree.
func (st *reactivityState) bodyNeedsSlot(stmts []ir.Stmt) bool {
	found := false
	slotBodyExprs(stmts, func(e ir.Expr) {
		found = found || len(st.exprDeps(e)) > 0
	})
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		n, ok := s.(*ir.NodeInst)
		switch {
		case found:
			return ir.SkipAll
		case !ok:
			return nil
		case n.Component.In(st.pkg) != nil && ir.RuntimeInstance(st.pkg, n.Component.In(st.pkg)) && hasRealComponentBody(n.Component.In(st.pkg)):
			found = true
		}
		return nil
	})
	return found
}

// slotBodyExprs visits the expressions a slot's body renders from: bound
// props, nested conditions and nested iterables, and not handlers.
func slotBodyExprs(stmts []ir.Stmt, addDep func(ir.Expr)) {
	var walk func([]ir.Stmt)
	walk = func(ss []ir.Stmt) {
		for _, s := range ss {
			switch n := s.(type) {
			case *ir.NodeInst:
				for p := range n.ValueProps() {
					addDep(p.Value)
				}
				walk(ir.WidgetChildren(n))
			case *ir.If:
				addDep(n.Cond)
				walk(n.Body)
				walk(n.Else)
			case *ir.Match:
				addDep(n.Subject)
				for _, arm := range n.Arms {
					for _, p := range arm.Patterns {
						addDep(p)
					}
					walk(arm.Body)
				}
			case *ir.For:
				addDep(n.Iter)
				walk(n.Body)
				walk(n.Else)
			case *ir.SlotInst:
				walk(n.Children)
			case *ir.ErrorBoundary:
				walk(n.Children)
			default:
				// Imperative/leaf stmts carry no rendered props.
			}
		}
	}
	walk(stmts)
}

// addSlotDep records that the slot named slotID must re-fire when v mutates,
// without duplicating an existing (v, slotID) entry.
func (st *reactivityState) addSlotDep(v *ir.Var, slotID string) {
	for _, s := range st.reverseSlots[v] {
		if s.SlotID == slotID {
			return
		}
	}
	st.reverseSlots[v] = append(st.reverseSlots[v], reactiveSlot{SlotID: slotID})
}

func (st *reactivityState) freshSlotID() string {
	id := ir.SlotVarPrefix + strconv.Itoa(st.slotCounter)
	st.slotOwners[id] = st.owner
	st.slotCounter++
	return id
}

func (st *reactivityState) exprDeps(e ir.Expr) map[*ir.Var]bool {
	out := make(map[*ir.Var]bool)
	st.gatherDeps(e, out)
	return out
}

// gatherFuncReads unions the reactive vars that a called derived/computed
// func transitively reads into out. fn.Reads gives the vars the body reads
// resolved against the func's own scope (so `this.field` is captured here even
// though a raw body walk would only see a Select); recursing through every
// func the body itself calls extends this across chains of derived funcs.
// visited guards recursive call graphs. nil fn (dynamic/native call) is a
// no-op.
func (st *reactivityState) gatherFuncReads(fn *ir.Func, out map[*ir.Var]bool, visited map[*ir.Func]bool) {
	st.bodies.pkg = st.pkg
	gatherFuncReads(&st.bodies, fn, st.reactiveVars, out, visited)
}

// gatherFuncReads is that without a reactivityState, so passEffect can ask it
// too: an `on` written as a call reads whatever the callee reads, and a bracket
// keyed on one settled on nothing while the pass looked only at the identifiers
// the expression itself spelled.
func gatherFuncReads(bodies *bodyRefs, fn *ir.Func, reactive map[*ir.Var]bool, out map[*ir.Var]bool, visited map[*ir.Func]bool) {
	if fn == nil {
		return
	}
	if visited == nil {
		visited = make(map[*ir.Func]bool)
	}
	if visited[fn] {
		return
	}
	visited[fn] = true
	for _, v := range fn.Reads {
		if reactive[v] {
			out[v] = true
		}
	}
	// Every call the body makes, a lambda's included: `all.filter(func(f) =>
	// f != picked())` reads what picked reads
	// (cmd/sngl/testdata/slot_method_reads_prop_runs.txt).
	for _, callee := range bodies.of(fn).calls {
		gatherFuncReads(bodies, callee, reactive, out, visited)
	}
}

func (st *reactivityState) gatherDeps(e ir.Expr, out map[*ir.Var]bool) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ir.Ident:
		if v, ok := x.Sym.In(st.pkg).(*ir.Var); ok && st.reactiveVars[v] {
			out[v] = true
		}
	case *ir.Binary:
		st.gatherDeps(x.Left, out)
		st.gatherDeps(x.Right, out)
	case *ir.Unary:
		st.gatherDeps(x.Operand, out)
	case *ir.Ternary:
		st.gatherDeps(x.Cond, out)
		st.gatherDeps(x.Then, out)
		st.gatherDeps(x.Else, out)
	case *ir.MatchExpr:
		st.gatherDeps(x.Subject, out)
		for _, arm := range x.Arms {
			for _, p := range arm.Patterns {
				st.gatherDeps(p, out)
			}
			st.gatherDeps(arm.Value, out)
		}
	case *ir.Call:
		if x.Receiver != nil {
			st.gatherDeps(x.Receiver, out)
		}
		for _, a := range x.Args {
			st.gatherDeps(a.Value, out)
			// A const callee cannot keep a function it is handed for later,
			// so one it takes runs inside the call -- `xs.filter(f)` is
			// read whole where it stands -- and what that body reads is the
			// call's.
			if x.Func.In(st.pkg) != nil && x.Func.In(st.pkg).Const {
				st.gatherLambdaReads(a.Value, out)
			}
		}
		// A call to a derived/computed func transitively reads that func's
		// dep set: a reactive `if isLong` where `isLong() => name.length > 3`
		// depends on `name`, so the slot must re-fire when `name` mutates.
		// Func.Reads is the var set the body reads (resolved against the
		// owning scope, covering `this.field` access too); union the
		// reactive ones. Without this, the slot's only "dep" is the func
		// reference itself, which no mutation matches — so it never re-fires.
		st.gatherFuncReads(x.Func.In(st.pkg), out, nil)
	case *ir.Conversion:
		st.gatherDeps(x.Operand, out)
	case *ir.CConvert:
		st.gatherDeps(x.Operand, out)
	case *ir.Select:
		st.gatherDeps(x.Operand, out)
	case *ir.Index:
		st.gatherDeps(x.Operand, out)
		st.gatherDeps(x.Idx, out)
	case *ir.ListLit:
		for _, el := range x.Elems {
			st.gatherDeps(el, out)
		}
	case *ir.MapLitIR:
		for _, en := range x.Entries {
			st.gatherDeps(en.Key, out)
			st.gatherDeps(en.Value, out)
		}
	case *ir.StructLit:
		for _, f := range x.Fields {
			st.gatherDeps(f.Value, out)
		}
	case *ir.Spread:
		st.gatherDeps(x.Operand, out)
	case *ir.Literal, *ir.ContextRead, *ir.SlotEmpty:
		// Terminal — no reactive reads.
	case *ir.Lambda, *ir.Closure:
		// Lambda/Closure: existing reactivity model treats reactive deps
		// as the lexical reads in the enclosing prop expression. Reads
		// inside a lambda body fire when the lambda is invoked, not when
		// the surrounding view re-renders, so they are intentionally not
		// counted as deps of the construction site.
	default:
		panic(fmt.Sprintf("gatherDeps: unhandled %T", x))
	}
}

// gatherLambdaReads adds what the body of the function e writes reads, when e
// is one written in place.
func (st *reactivityState) gatherLambdaReads(e ir.Expr, out map[*ir.Var]bool) {
	var fn *ir.Func
	switch x := e.(type) {
	case *ir.Lambda:
		fn = x.Func
	case *ir.Closure:
		fn = x.Func.In(st.pkg)
		// passLambda has lifted the body, which reads a capture through its
		// state param, so what it reads of the program's is what that state
		// is built from.
		if x.State != nil {
			st.gatherDeps(x.State, out)
		}
	}
	if fn == nil {
		return
	}
	_ = ir.Walk(fn.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if v, ok := x.Sym.In(st.pkg).(*ir.Var); ok && st.reactiveVars[v] {
				out[v] = true
			}
		case *ir.Call:
			st.gatherFuncReads(x.Func.In(st.pkg), out, nil)
		}
		return nil
	})
}

// handlerBodiesIn reports the callback bodies one statement holds in its own
// expressions -- a call's bare argument, a field of the props struct an
// argument holds, a node prop, the right-hand side of an assignment. It stops
// at the first nested statement, so it never enters a body injectIntoStmts is
// about to walk itself, and it takes the outermost callback only, so one
// written inside another is reached by recursing through it rather than
// injected into twice.
//
// This used to be two hand-written descents, reachable only from a CallStmt
// and a LocalVar. A mutation inside a callback held anywhere else got no
// updater, and the widget reading that state never changed -- html's timer,
// whose schedule is armed by `handle = setInterval(func() { ... }, d)`, is an
// assignment and was the case that found it.
func handlerBodiesIn(pkg *ir.Package, s ir.Stmt) []*ir.Func {
	var out []*ir.Func
	root := true
	_ = ir.Walk(s, func(n ir.Node) error {
		if root {
			root = false
			return nil
		}
		if _, isStmt := n.(ir.Stmt); isStmt {
			return ir.SkipDir
		}
		switch x := n.(type) {
		case *ir.Lambda:
			if x.Func != nil {
				out = append(out, x.Func)
			}
			return ir.SkipDir
		case *ir.Closure:
			if x.Func.In(pkg) != nil {
				out = append(out, x.Func.In(pkg))
			}
			return ir.SkipDir
		case *ir.Call:
			// A per-call @error is a body the call carries; the walk goes on
			// into the arguments, and stops at the handler's statements.
			if x.ErrorHandler != nil {
				out = append(out, x.ErrorHandler)
			}
		}
		return nil
	})
	return out
}

// injectIntoStmts walks stmts, splicing updater Assigns after every Assign
// that mutates a tracked Var. Recurses into nested blocks.
func (st *reactivityState) injectIntoStmts(stmts []ir.Stmt) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range stmts {
		out = append(out, s)
		switch n := s.(type) {
		case *ir.If:
			n.Body = st.injectIntoStmts(n.Body)
			n.Else = st.injectIntoStmts(n.Else)
		case *ir.Match:
			for _, arm := range n.Arms {
				arm.Body = st.injectIntoStmts(arm.Body)
			}
		case *ir.For:
			n.Body = st.injectIntoStmts(n.Body)
			n.Else = st.injectIntoStmts(n.Else)
		case *ir.NodeInst:
			if kids := ir.WidgetChildren(n); kids != nil {
				n.Children = st.injectIntoStmts(kids)
			}
			for h := range n.Handlers() {
				h.Func().Block = st.injectIntoStmts(h.Func().Block)
			}
		case *ir.SlotInst:
			n.Children = st.injectIntoStmts(n.Children)
		case *ir.ErrorBoundary:
			n.Children = st.injectIntoStmts(n.Children)
			if n.Handler != nil {
				n.Handler.Block = st.injectIntoStmts(n.Handler.Block)
			}
		case *ir.CallStmt, *ir.LocalVar, *ir.Assign, *ir.Return, *ir.Toggle,
			*ir.ContextProvider, *ir.Break, *ir.Continue:
			// No child statement list of their own. Any callback they hold --
			// a statement-level call's inline handler, the props struct a
			// reconcile builds an instance from -- is reached by the walk
			// below, and updatersFor handles the mutation the statement is.
		default:
			panic(fmt.Sprintf("injectIntoStmts: unhandled %T", n))
		}
		// A callback is a body too, and every statement can carry one in its
		// expressions. Its mutations need the same updaters spliced after them
		// as any other body's, since the state they write is read by the same
		// widgets.
		//
		// Not a closure's: passLambda lifted its body into a package func, the
		// package's funcs are each injected once, and a closure is met wherever
		// it is made, the update spliced after a write of what it reads holding
		// it again (`record_handler_prop` on C wrote the update three times).
		for _, f := range handlerBodiesIn(st.pkg, s) {
			if _, lifted := st.pkg.LiftedCaptures[f]; lifted {
				continue
			}
			f.Block = st.injectIntoStmts(f.Block)
		}
		if updaters := st.updatersFor(s); len(updaters) > 0 {
			out = append(out, updaters...)
		}
	}
	return out
}

// updatersFor returns the list of updaters to splice after s. Empty for stmts
// that don't mutate a tracked Var. Three statement shapes mutate state: a
// plain assignment `x = ...` (*ir.Assign), a toggle `x!!` (*ir.Toggle), and a
// statement-level call to an in-place list method like `tasks.push(x)`
// (*ir.CallStmt) — see mutatingCallReceiver. Each must trigger the dependent
// prop and slot updaters.
func (st *reactivityState) updatersFor(s ir.Stmt) []ir.Stmt {
	var target ir.Expr
	switch n := s.(type) {
	case *ir.Assign:
		target = n.Target
	case *ir.Toggle:
		target = n.Target
	case *ir.CallStmt:
		target = mutatingCallReceiver(st.pkg, n.Call)
		if target == nil {
			return nil
		}
	default:
		return nil
	}
	if st.inTest {
		return st.testWriteUpdates(target)
	}
	v, fieldRewrite := st.assignTargetVar(target)
	if v == nil {
		return nil
	}
	return append(st.memo.bump(v), st.updatesOf(v, fieldRewrite)...)
}

// updatesOf is what a write of v runs after it, from the body being walked.
//
// A writer built at run time that reads v itself is reached by the page's
// refresh as every other reader is, so its own readers are left to that: run
// here as well, each was updated twice.
func (st *reactivityState) updatesOf(v *ir.Var, fieldRewrite map[ir.Symbol]ir.Expr) []ir.Stmt {
	props, slots, live := st.reachable(v)
	if o, ok := st.owner.(compOwner); ok && st.refresh.reaches(o.c, v) {
		props = slices.DeleteFunc(props, func(p reactiveProp) bool { return p.owner == o })
		slots = slices.DeleteFunc(slots, func(s reactiveSlot) bool { return st.slotOwners[s.SlotID] == o })
		live = slices.DeleteFunc(live, func(p liveProp) bool { return p.owner == o })
	}
	out := st.updaterStmts(props, slots, fieldRewrite)
	if live := st.liveUpdaters(live, slots, fieldRewrite); len(live) > 0 {
		// Ahead of the slot re-fires, which a render reading a sibling
		// instance's state would want settled first -- the order props and
		// slots already keep.
		n := len(out)
		for n > 0 && isSlotRefire(st.pkg, out[n-1]) {
			n--
		}
		out = append(out[:n:n], append(live, out[n:]...)...)
	}
	// Last, so every instance reading v is handed it after the writer's own
	// view has settled.
	if call := st.refreshCall(v); call != nil {
		out = append(out, call)
	}
	return out
}

// testWriteUpdates is what a test's write of the page's state or its
// instance's -- `page = "q"`, `c.label = "b"`, `c.items.push(x)` -- runs
// after it: a call of `__wrote_<v>`, a function of the page whose body is the
// updates a handler's write of v runs there. A test is no body of the page's,
// and its emitter spells only the instance's own members through the
// instance, so the updates are written where a handler's are and called
// through the instance, as a test calls a method. Spliced into the test, they
// named nodes the test file has none of.
func (st *reactivityState) testWriteUpdates(target ir.Expr) []ir.Stmt {
	v, _ := st.assignTargetVar(target)
	if v == nil {
		if v = testMemberVar(st.pkg, target); v == nil || !st.reactiveVars[v] {
			return nil
		}
	}
	f, done := st.wrote[v]
	if !done {
		var owner reactivityOwner = pkgOwner{pkg: st.pkg, root: ir.AppParent}
		if st.root != nil {
			owner = compOwner{st.root}
		}
		saved := st.owner
		st.owner = owner
		if body := append(st.memo.bump(v), st.updatesOf(v, nil)...); len(body) > 0 {
			f = &ir.Func{
				Name:        "__wrote_" + v.Name,
				Return:      ir.TypVoid,
				Purity:      ir.PurityMutates,
				Synthesized: true,
				Block:       body,
			}
			owner.addFunc(f)
		}
		st.owner = saved
		st.wrote[v] = f
	}
	if f == nil {
		return nil
	}
	return []ir.Stmt{callOf(f)}
}

// reachable is what a write to v updates from the body being walked: every
// node, slot and instance reading v but, from a component's body or the
// package's, those a component's body writes. A component the build keeps --
// one built at run time, a recursion -- holds its nodes itself, so a write
// elsewhere has no way to them: one instance writing page state another reads
// named the other's nodes and panel instances from its own record, which has
// none, and a window's handler named them from the Model
// (`testdata/page_write_kept_instance.txtar`). Such a reader is reached
// through what holds it instead, by the refresh updatersFor ends with
// (page_refresh.go).
func (st *reactivityState) reachable(v *ir.Var) ([]reactiveProp, []reactiveSlot, []liveProp) {
	// A package func may be any body's code -- a lambda lifted out of one --
	// so only a component's own body, and the package body, which is walked
	// with the application as its root, are held to their own.
	_, inComp := st.owner.(compOwner)
	if o, ok := st.owner.(pkgOwner); ok && o.root == ir.AppParent {
		inComp = true
	}
	// A component the page's refresh reaches holds its nodes and slots
	// itself, so no writer outside it names them, a package func included.
	// The root of a build rooted at a component is the page, whose nodes and
	// slots an instance's writer reaches as it reaches the package body's.
	foreign := func(o reactivityOwner) bool {
		c, other := o.(compOwner)
		return other && st.owner != o && (st.root == nil || c.c != st.root) && (inComp || st.refresh.reaches(c.c, v))
	}
	var props []reactiveProp
	for _, p := range st.reverseDeps[v] {
		if !foreign(p.owner) {
			props = append(props, p)
		}
	}
	var slots []reactiveSlot
	for _, s := range st.reverseSlots[v] {
		if !foreign(st.slotOwners[s.SlotID]) {
			slots = append(slots, s)
		}
	}
	var live []liveProp
	for _, p := range st.reverseLive[v] {
		if !foreign(p.owner) {
			live = append(live, p)
		}
	}
	return props, slots, live
}

// isSlotRefire reports whether s is a call of a slot's render function.
func isSlotRefire(pkg *ir.Package, s ir.Stmt) bool {
	c, ok := s.(*ir.CallStmt)
	return ok && c.Call != nil && c.Call.Func.In(pkg) != nil && c.Call.Func.In(pkg).Lowered.SlotRender
}

// updaterStmts is the body of an update: reassign every dependent prop from
// its own expression, then re-fire every dependent slot. What made the update
// necessary is the caller's business -- an assignment the program wrote, or a
// fetch that answered long after the render that started it.
func (st *reactivityState) updaterStmts(props []reactiveProp, slots []reactiveSlot, fieldRewrite map[ir.Symbol]ir.Expr) []ir.Stmt {
	if len(props) == 0 && len(slots) == 0 {
		return nil
	}
	// Which instances this update rebuilds rather than patches, decided before
	// anything is emitted: a prop update on an instance about to be destroyed
	// writes into a setter whose repaint nobody will see, and one of the two
	// answers has to win per node rather than per prop.
	rebuild, rebuilt := st.rebuildsFor(props)

	// fieldRewrite (non-nil only inside a lifted body) rewrites reads of
	// captured Syms to go through `*state.fieldName`. Loop-invariant: it is
	// the whole updater's context, not one prop's.
	rewrite := fieldRewrite
	if rewrite == nil {
		rewrite = map[ir.Symbol]ir.Expr{}
	}

	var out []ir.Stmt
	for _, p := range props {
		// Deep-copy the prop expression into the updater so the updater never
		// aliases the build-path prop's sub-nodes. This matters for a later
		// NoTernary pass: a shared *ir.Ternary would be lowered in place once
		// (decl + if hoisted into whichever site is walked first), leaving the
		// other site referencing an undeclared temp. rewriteIdentsToCaptures
		// reconstructs every interior node (Binary/Ternary/Call/...) while
		// passing leaf Idents/Literals through unchanged, which is safe since
		// NoTernary only ever replaces Ternary nodes, never leaves.
		//
		nodeRef := func() ir.Expr {
			return handleRef(p.NodeID, handleType(st.pkg, p.Node))
		}
		if p.Instance {
			// A prop the instance cannot absorb is not written through a
			// setter: rebuildsFor has already decided whether this position
			// rebuilds for it or the write is reported.
			if !componentAbsorbs(p.Comp, p.Key) {
				continue
			}
			// An instance this update replaces is handed nothing first. The
			// setter would repaint a node that is about to be removed, and the
			// fresh instance is built from every prop of the site anyway.
			if rebuilt[p.NodeID] {
				continue
			}
			out = append(out, st.propSetter(p, fieldRewrite, func(rewrite map[ir.Symbol]ir.Expr) ir.Stmt {
				return &ir.CallStmt{Call: &ir.Call{
					Type: ir.TypVoid,
					Func: ir.RefTo(st.intrinsics[ir.NodeOpUpdateComponent]),
					Args: []ir.CallArg{
						{Value: nodeRef()},
						{Value: &ir.Literal{Type: ir.TypString, Value: p.Key}},
						{Value: rewriteIdentsToCaptures(st.pkg, p.Expr, rewrite)},
					},
				}}
			}))
			continue
		}
		out = append(out, st.propSetter(p, fieldRewrite, func(rewrite map[ir.Symbol]ir.Expr) ir.Stmt {
			return &ir.Assign{
				Target: &ir.Select{
					Type:    propType(st.pkg, p.Node, p.Key, p.Expr),
					Operand: nodeRef(),
					Field:   p.Key,
				},
				Op:    ast.AssignSet,
				Value: rewriteIdentsToCaptures(st.pkg, p.Expr, rewrite),
			}
		}))
	}
	// After every prop the live instances could absorb, so a rebuild that
	// reads a sibling node's state reads the state this update settled on.
	for _, n := range rebuild {
		out = append(out, st.recreateStatic(n, st.declState(), rewrite)...)
	}
	// Structural updaters: re-fire __renderSlotN for every reactive If/For
	// dependent on this Var.
	for _, slot := range slots {
		if slot.GenFunc == nil {
			continue
		}
		parentRef := slot.ParentRef
		if parentRef == nil {
			parentRef = st.rootRef()
		}
		for _, r := range st.renders {
			if r.fn == slot.GenFunc {
				r.refired = true
			}
		}
		out = append(out, &ir.CallStmt{Call: &ir.Call{
			Type: ir.TypVoid,
			Func: ir.RefTo(slot.GenFunc),
			Args: []ir.CallArg{{Value: cloneIdent(parentRef)}},
		}})
	}
	return out
}

// propSetter hoists write into a function where p's expression holds a
// handler writing state: spliced in place, the update would hold the handler
// it is spliced into (design/families.md). The function is never injected
// into; its handler is the node's own, injected with the body.
//
// write builds the update reading p's expression through rewrite. From the
// owner's own body the function is the owner's and reads its state as the
// owner does. From a lifted body -- a handler passLambda made a closure of,
// reading what it captured through its state -- it is a package function
// taking that state, so it reads the captures as the handler does.
func (st *reactivityState) propSetter(p reactiveProp, fieldRewrite map[ir.Symbol]ir.Expr, write func(map[ir.Symbol]ir.Expr) ir.Stmt) ir.Stmt {
	if !st.holdsWriter(p.Expr) {
		return write(fieldRewrite)
	}
	if len(fieldRewrite) > 0 {
		return st.liftedSetter(p, fieldRewrite, write)
	}
	if !sameScope(p.owner, st.owner) {
		return write(fieldRewrite)
	}
	key := setterKey{p.Node, p.Key, nil}
	f := st.setters[key]
	if f == nil {
		f = &ir.Func{
			Name:        "__set" + strings.TrimLeft(p.NodeID, "_") + "_" + p.Key,
			Return:      ir.TypVoid,
			Purity:      ir.PurityMutates,
			Synthesized: true,
			Block:       []ir.Stmt{write(nil)},
		}
		st.setters[key] = f
		st.setterFuncs[f] = true
		p.owner.addFunc(f)
	}
	return callOf(f)
}

// liftedSetter is propSetter's function for a lifted body: a package function
// taking the body's state, one per prop and lifted function, since each
// lifted function's state is its own struct.
func (st *reactivityState) liftedSetter(p reactiveProp, fieldRewrite map[ir.Symbol]ir.Expr, write func(map[ir.Symbol]ir.Expr) ir.Stmt) ir.Stmt {
	state := liftedStateParam(st.pkg, fieldRewrite)
	var lifted *ir.Func
	for f := range st.pkg.LiftedCaptures {
		if len(f.Params) > 0 && f.Params[0] == state {
			lifted = f
			break
		}
	}
	if lifted == nil {
		return write(fieldRewrite)
	}
	key := setterKey{p.Node, p.Key, lifted}
	f := st.setters[key]
	if f == nil {
		param := *state
		f = &ir.Func{
			Name:        "__set" + strings.TrimLeft(p.NodeID, "_") + "_" + p.Key + "_" + lifted.Name,
			Params:      []*ir.Param{&param},
			Return:      ir.TypVoid,
			Purity:      ir.PurityMutates,
			Synthesized: true,
			Block:       []ir.Stmt{write(captureRewrite(st.pkg.LiftedCaptures[lifted], &param))},
		}
		st.setters[key] = f
		st.setterFuncs[f] = true
		st.pkg.Funcs = append(st.pkg.Funcs, f)
	}
	return &ir.CallStmt{Call: &ir.Call{
		Type: ir.TypVoid,
		Func: ir.RefTo(f),
		Args: []ir.CallArg{{Value: &ir.Ident{Name: state.Name, Sym: ir.SymRef(state), Type: state.Type}}},
	}}
}

// liftedStateParam is the state parameter a lifted body's rewrite reads its
// captures through.
func liftedStateParam(pkg *ir.Package, rewrite map[ir.Symbol]ir.Expr) *ir.Param {
	for _, e := range rewrite {
		if d, ok := e.(*ir.Unary); ok {
			if sel, ok := d.Operand.(*ir.Select); ok {
				if id, ok := sel.Operand.(*ir.Ident); ok {
					if p, ok := id.Sym.In(pkg).(*ir.Param); ok {
						return p
					}
				}
			}
		}
	}
	return nil
}

// The package is walked as the application's body and again for its funcs,
// as owners whose roots differ.
func sameScope(a, b reactivityOwner) bool {
	pa, aPkg := a.(pkgOwner)
	pb, bPkg := b.(pkgOwner)
	if aPkg && bPkg {
		return pa.pkg == pb.pkg
	}
	return a == b
}

type setterKey struct {
	node   *ir.NodeInst
	prop   string
	lifted *ir.Func
}

// holdsWriter reports whether e holds a handler writing tracked state. A
// lifted handler is a Closure, whose body ir.Walk leaves to its Func, so the
// walk goes on into it here.
func (st *reactivityState) holdsWriter(e ir.Expr) bool {
	found := false
	seen := map[*ir.Func]bool{}
	var visit func(n ir.Node) error
	visit = func(n ir.Node) error {
		var target ir.Expr
		switch x := n.(type) {
		case *ir.Closure:
			if x.Func.In(st.pkg) != nil && !seen[x.Func.In(st.pkg)] {
				seen[x.Func.In(st.pkg)] = true
				for _, s := range x.Func.In(st.pkg).Block {
					_ = ir.Walk(s, visit)
				}
			}
		case *ir.Assign:
			target = x.Target
		case *ir.Toggle:
			target = x.Target
		case *ir.CallStmt:
			target = mutatingCallReceiver(st.pkg, x.Call)
		}
		if found {
			return ir.SkipAll
		}
		if target == nil {
			return nil
		}
		if v, _ := st.assignTargetVar(target); v != nil {
			found = true
			return ir.SkipAll
		}
		return nil
	}
	_ = ir.Walk(e, visit)
	return found
}

// rebuildsFor decides, for one update, which instances at a fixed position it
// rebuilds instead of patching, and reports every prop it can do neither for.
// The order is the order the props were collected in, so the emission is
// deterministic; the set is the same answer keyed by node, because two
// #[construct] props of one site are one rebuild.
//
// This is the question reuseOrCreate asks of a prop inside a reactive slot,
// and for the same reason: a prop with no setter has nothing for
// UpdateComponent to call, and the emitted call names a method no backend
// declared -- `m.__n1.SetStart(m.k)` against a record declaring only SetTail,
// `__n1.__set_start(...)` on an object exporting only __set_tail.
//
// #[construct] is how a declaration says the prop is read once while the
// instance is built, and the answer is the same at either position: destroy
// what the position holds and build a fresh one. What differs is that a slot
// re-renders and a fixed position does not, so the rebuild has to put the new
// root back among the old one's siblings itself -- InsertBefore, which is
// optional. A platform without it cannot express the operation at all, and the
// prop is refused there rather than compiled into a program that drops the
// write.
//
// A prop that is unwritable for any other reason is a routing nothing in the
// compiler answers, and is reported. Asked here rather than where the prop was
// collected, because a prop reading a var nothing ever writes needs no update
// and is not a problem -- testdata/test_components.sngl is that shape.
func (st *reactivityState) rebuildsFor(props []reactiveProp) ([]*ir.NodeInst, map[string]bool) {
	var rebuild []*ir.NodeInst
	rebuilt := map[string]bool{}
	for _, p := range props {
		if !p.Instance || componentAbsorbs(p.Comp, p.Key) || propIsConst(p.Comp, p.Key) {
			continue
		}
		if !propIsConstruct(p.Comp, p.Key) {
			st.failf(p.KeyPos, "prop %q of component %s can neither be written after construction nor rebuild the instance; mark it #[construct] if it is read only while the instance is built", p.Key, p.Comp.Name)
			continue
		}
		if !st.caps.InsertBefore {
			st.declinef(p.KeyPos, "#[construct] prop %q of component %s is written from state, which rebuilds the instance where it stands -- and %s cannot put a child back at a position, so there is nowhere to put the new one; move the instantiation inside an `if` or a `for`, which rebuilds by re-rendering", p.Key, p.Comp.Name, st.platformName())
			continue
		}
		if p.Node == nil || rebuilt[p.NodeID] {
			continue
		}
		rebuilt[p.NodeID] = true
		rebuild = append(rebuild, p.Node)
	}
	return rebuild, rebuilt
}

// platformName is the target the refusal names, or a description of the
// capability when the pass was run without one (a unit test, the LSP).
func (st *reactivityState) platformName() string {
	if st.platform == "" {
		return "this platform"
	}
	return st.platform
}

// declState is the declarative state an updater borrows to build a
// CreateComponent call, shared with the reactive-slot lowering so the two
// cannot disagree about the shape of one.
func (st *reactivityState) declState() *declarativeState {
	if st.slotDeclSt == nil {
		st.slotDeclSt = newDeclarativeStateForSlot(st.pkg, st.caps)
	}
	return st.slotDeclSt
}

// mutatingCallReceiver returns the receiver expression of a statement-level
// call that mutates its receiver in place, or nil otherwise. A method like
// list.push returns nothing and is backed by an intrinsic that mutates the
// receiver (see ir.IntrinsicDef.MutatesReceiver), so `tasks.push(x)` -- the
// only form it has -- mutates `tasks` and must fire its reactive updaters,
// exactly as `tasks = ...` would. The mutation semantics
// come from the intrinsic metadata — keyed by the func's intrinsic ID, not by
// method name. For a type-method call the receiver value is Args[0].
func mutatingCallReceiver(pkg *ir.Package, c *ir.Call) ir.Expr {
	if c == nil || c.Func.In(pkg) == nil || c.Func.In(pkg).Intrinsic == "" || len(c.Args) == 0 {
		return nil
	}
	if def, ok := ir.IntrinsicByName(c.Func.In(pkg).Intrinsic); ok && def.MutatesReceiver {
		return c.Args[0].Value
	}
	return nil
}

// assignTargetVar resolves an Assign target to the underlying reactive Var.
// Returns (nil, nil) when the target does not denote a tracked reactive Var.
//
// Two shapes are recognized:
//
//  1. Plain `Ident{Var}` — the original pre-NoLambda form.
//  2. `Unary{Deref, Select{Ident{stateParam}, fieldName}}` — a mutation
//     inside a lifted closure body whose state struct aliases the
//     captured Var as `fieldName`.
//
// For shape (2), the second return value is a rewrite map keyed by every
// captured Symbol of the lifted Func; values are the access expressions
// (`*state.fieldName`) that read the underlying value inside the lifted
// body. Callers use this map to rewrite injected updater expressions —
// reads of captured Vars must route through state.
func (st *reactivityState) assignTargetVar(target ir.Expr) (*ir.Var, map[ir.Symbol]ir.Expr) {
	return mutatedVar(st.pkg, st.reactiveVars, target)
}

// mutatedVar is assignTargetVar without a reactivityState, so a pass running
// before passReactivity can ask the same question of the same shapes. passEffect
// is the other caller: which cell a statement wrote is what says whether a
// bracket's key list may have moved, and answering it its own way is how
// `obj.f = x` and `xs[i] = x` ended no lifetimes.
func mutatedVar(pkg *ir.Package, reactive map[*ir.Var]bool, target ir.Expr) (*ir.Var, map[ir.Symbol]ir.Expr) {
	// A write to a struct field or collection element (`u.score += 10`,
	// `items[i] = x`) mutates the root reactive var; peel the Select/Index
	// chain to that root so the whole-var dep fires its updaters. Reactivity
	// tracks deps at whole-var granularity, so any field/element write must
	// re-render everything reading the var. The lifted-closure access form
	// `(*state.u)` is a Unary, so peeling stops there and the deref branch
	// below resolves it (covering `(*state.u).score` field writes too).
peel:
	for {
		switch n := target.(type) {
		case *ir.Select:
			target = n.Operand
		case *ir.Index:
			target = n.Operand
		default:
			break peel
		}
	}
	if id, ok := target.(*ir.Ident); ok {
		if v, ok := id.Sym.In(pkg).(*ir.Var); ok && reactive[v] {
			return v, nil
		}
		return nil, nil
	}
	deref, ok := target.(*ir.Unary)
	if !ok || deref.Op != ast.UnaryDeref {
		return nil, nil
	}
	sel, ok := deref.Operand.(*ir.Select)
	if !ok {
		return nil, nil
	}
	ident, ok := sel.Operand.(*ir.Ident)
	if !ok {
		return nil, nil
	}
	stateParam, ok := ident.Sym.In(pkg).(*ir.Param)
	if !ok {
		return nil, nil
	}
	if pkg == nil {
		return nil, nil
	}
	for liftedFunc, capMap := range pkg.LiftedCaptures {
		if len(liftedFunc.Params) == 0 || liftedFunc.Params[0] != stateParam {
			continue
		}
		var resolved *ir.Var
		for sym, name := range capMap {
			if name == sel.Field {
				if v, ok := sym.(*ir.Var); ok && reactive[v] {
					resolved = v
				}
				break
			}
		}
		if resolved == nil {
			return nil, nil
		}
		return resolved, captureRewrite(capMap, stateParam)
	}
	return nil, nil
}

// captureRewrite maps every captured Sym to the access expr that reads it
// inside a lifted body whose state is stateParam. The injected updater's value
// expression originally references the reactive Var directly; rewrite those
// Idents to route through state.
func captureRewrite(capMap map[ir.Symbol]string, stateParam *ir.Param) map[ir.Symbol]ir.Expr {
	rewrite := make(map[ir.Symbol]ir.Expr, len(capMap))
	for sym, name := range capMap {
		rewrite[sym] = &ir.Unary{
			Op: ast.UnaryDeref,
			Operand: &ir.Select{
				Operand: &ir.Ident{
					Name: stateParam.Name,
					Sym:  ir.SymRef(stateParam),
					Type: stateParam.Type,
				},
				Field: name,
				Type:  ir.RefOf(sym.SymType()),
			},
			Type: sym.SymType(),
		}
	}
	return rewrite
}

// rewriteIdentsToCaptures returns a copy of e where every Ident whose Sym
// appears in rewrite is replaced by the corresponding access expression.
// Other nodes are reconstructed structurally so the rewrite does not alias
// the original prop expression (the original is still reachable via the
// reactiveProp record and may be used by sibling sites).
func rewriteIdentsToCaptures(pkg *ir.Package, e ir.Expr, rewrite map[ir.Symbol]ir.Expr) ir.Expr {
	switch x := e.(type) {
	case nil:
		return nil
	case *ir.Ident:
		if x.Sym.In(pkg) != nil {
			if access, ok := rewrite[x.Sym.In(pkg)]; ok {
				return cloneExpr(access)
			}
		}
		return x
	case *ir.Binary:
		cp := *x
		cp.Left = rewriteIdentsToCaptures(pkg, x.Left, rewrite)
		cp.Right = rewriteIdentsToCaptures(pkg, x.Right, rewrite)
		return &cp
	case *ir.Unary:
		cp := *x
		cp.Operand = rewriteIdentsToCaptures(pkg, x.Operand, rewrite)
		return &cp
	case *ir.Ternary:
		cp := *x
		cp.Cond = rewriteIdentsToCaptures(pkg, x.Cond, rewrite)
		cp.Then = rewriteIdentsToCaptures(pkg, x.Then, rewrite)
		cp.Else = rewriteIdentsToCaptures(pkg, x.Else, rewrite)
		return &cp
	case *ir.MatchExpr:
		cp := *x
		cp.Subject = rewriteIdentsToCaptures(pkg, x.Subject, rewrite)
		cp.Arms = make([]*ir.MatchArm, len(x.Arms))
		for i, arm := range x.Arms {
			a := *arm
			a.Patterns = make([]ir.Expr, len(arm.Patterns))
			for j, p := range arm.Patterns {
				a.Patterns[j] = rewriteIdentsToCaptures(pkg, p, rewrite)
			}
			a.Value = rewriteIdentsToCaptures(pkg, arm.Value, rewrite)
			cp.Arms[i] = &a
		}
		return &cp
	case *ir.Call:
		cp := *x
		cp.Receiver = rewriteIdentsToCaptures(pkg, x.Receiver, rewrite)
		cp.Args = make([]ir.CallArg, len(x.Args))
		for i, a := range x.Args {
			cp.Args[i] = a
			cp.Args[i].Value = rewriteIdentsToCaptures(pkg, a.Value, rewrite)
		}
		return &cp
	case *ir.Conversion:
		cp := *x
		cp.Operand = rewriteIdentsToCaptures(pkg, x.Operand, rewrite)
		return &cp
	case *ir.CConvert:
		cp := *x
		cp.Operand = rewriteIdentsToCaptures(pkg, x.Operand, rewrite)
		return &cp
	case *ir.Select:
		cp := *x
		cp.Operand = rewriteIdentsToCaptures(pkg, x.Operand, rewrite)
		return &cp
	case *ir.Index:
		cp := *x
		cp.Operand = rewriteIdentsToCaptures(pkg, x.Operand, rewrite)
		cp.Idx = rewriteIdentsToCaptures(pkg, x.Idx, rewrite)
		return &cp
	case *ir.ListLit:
		cp := *x
		cp.Elems = make([]ir.Expr, len(x.Elems))
		for i, el := range x.Elems {
			cp.Elems[i] = rewriteIdentsToCaptures(pkg, el, rewrite)
		}
		return &cp
	case *ir.MapLitIR:
		cp := *x
		cp.Entries = make([]ir.MapEntry, len(x.Entries))
		for i, en := range x.Entries {
			cp.Entries[i] = ir.MapEntry{
				Key:   rewriteIdentsToCaptures(pkg, en.Key, rewrite),
				Value: rewriteIdentsToCaptures(pkg, en.Value, rewrite),
			}
		}
		return &cp
	case *ir.StructLit:
		cp := *x
		cp.Fields = make([]ir.FieldInit, len(x.Fields))
		for i, f := range x.Fields {
			cp.Fields[i] = f
			cp.Fields[i].Value = rewriteIdentsToCaptures(pkg, f.Value, rewrite)
		}
		return &cp
	case *ir.Spread:
		cp := *x
		cp.Operand = rewriteIdentsToCaptures(pkg, x.Operand, rewrite)
		return &cp
	case *ir.Literal, *ir.ContextRead, *ir.SlotEmpty:
		// Terminal — no Idents to rewrite.
		return e
	case *ir.Lambda, *ir.Closure:
		// Lambda/Closure bodies aren't traversed here: this rewriter is
		// called only on reactive prop expressions, which by construction
		// are not lambda-bodied. Pass-through.
		return e
	default:
		panic(fmt.Sprintf("rewriteIdentsToCaptures: unhandled %T", x))
	}
}

// renderFuncName: "__slot<N>" → "__renderSlot<N>".
func renderFuncName(slotID string) string {
	n := strings.TrimPrefix(slotID, ir.SlotVarPrefix)
	return "__renderSlot" + n
}

// synthesizeRenderSlotFunc generates the __renderSlotN(parent) Func, parent
// typed as the container its call site hands it.
// origBody/origElse are the original If.Body/Else or For.Body/Else.
// Exactly one of (cond) or (loop) should be non-nil.
func (st *reactivityState) synthesizeRenderSlotFunc(slotID string, cond ir.Expr, loop *ir.For, origBody, origElse []ir.Stmt) *ir.Func {
	parentParam := &ir.Param{Name: "parent", Type: st.slotParentType(slotID)}
	parentRef := func() *ir.Ident {
		return &ir.Ident{Name: parentParam.Name, Type: parentParam.Type, Sym: ir.SymRef(parentParam), IsElementRef: true}
	}
	elem := st.slotElemType(slotID)
	fn := &ir.Func{
		Name:        renderFuncName(slotID),
		Params:      []*ir.Param{parentParam},
		Return:      ir.TypVoid,
		Synthesized: true,
		Lowered:     ir.FuncLowering{SlotRender: true, SlotLoop: loop != nil},
	}

	r := &slotRender{fn: fn, owner: st.owner, once: map[ir.Stmt]func() []ir.Stmt{}, again: []*ir.Var{st.synthesizeSlotVar(slotID)}}
	st.renders = append(st.renders, r)
	st.rendering = r

	// 1. Teardown: for var __entry = __slotN { lower.RemoveChild(parent, __entry) }
	entryVar := "__entry"
	entrySym := &ir.LoopVar{Name: entryVar, Type: elem}
	teardown := &ir.For{
		Key:    entryVar,
		KeySym: entrySym,
		Iter:   st.slotIdent(slotID),
		Body:   []ir.Stmt{st.childOp(ir.ProtocolRemove, parentRef(), &ir.Ident{Name: entryVar, Type: elem, Sym: ir.SymRef(entrySym), Synthesized: true})},
	}

	// 2. Reset: __slotN = []
	reset := &ir.Assign{
		Target: st.slotIdent(slotID),
		Op:     ast.AssignSet,
		Value:  &ir.ListLit{Type: ir.ListOf(elem), Elems: nil},
	}

	// 3. Re-evaluate and re-render. Reuse one declarative state across
	// every reactive slot in the package so `__nN` widget ids stay
	// monotonic and don't collide between sibling slot Funcs.
	st.declState()
	// Seed slot's counter past any IDs reactivity has assigned so far
	// (collectFromNode in pass-1 may have set NodeInst.IDs that the
	// initial seedCounter didn't see if they came from later passes).
	if st.idCounter > st.slotDeclSt.nextID {
		st.slotDeclSt.nextID = st.idCounter
	}
	placement := st.newSlotPlacement(slotID, st.synthesizeSlotVar(slotID), parentRef())
	restore := st.slotDeclSt.within(hostedBy(st.pkg, parentParam.Type))
	body := st.renderSlotBody(st.slotDeclSt, parentParam, slotID, cond, loop, origBody, origElse)
	restore()
	// Propagate the slot's advanced counter back so subsequent
	// reactivity freshNodeID calls (line 253, line 446) don't reuse
	// __nN values the slot just claimed.
	if st.slotDeclSt.nextID > st.idCounter {
		st.idCounter = st.slotDeclSt.nextID
	}

	// A target that can place a child keeps what it already has and moves only
	// what moved; the teardown-and-rebuild above is what the rest still do.
	if sp := placement; sp != nil {
		if sp.anchor != nil {
			r.again = append(r.again, sp.anchor)
		}
		fn.Block = append(r.unlessOnce(sp.open()...), body...)
		fn.Block = append(fn.Block, r.unlessOnce(st.closeSlotPlacement(sp)...)...)
	} else {
		fn.Block = append(r.unlessOnce(teardown, reset), body...)
	}
	fn.Block = st.guardRender(slotID, fn.Block)
	return fn
}

// guardRender has a slot's render, asked for again while it runs, run again
// after it rather than inside it.
//
//	if __renderingN {
//	    __renderAgainN = true
//	} else {
//	    __renderingN = true
//	    __renderAgainN = true
//	    try {
//	        for __renderAgainN {
//	            __renderAgainN = false
//	            <render>
//	        }
//	    } finally {
//	        __renderingN = false
//	    }
//	}
//
// The guard is cleared in a finally (ir.If.Finally): a render that raises --
// a prop read through a function that raises, caught by the handler whose
// write asked for the render -- left it set, and every later render of the
// slot was taken for a re-entry and drew nothing
// (cmd/sngl/testdata/slot_render_raise_draws_again_runs.txt).
//
// A render builds the instances its body holds, and a query's mounts in the
// instance's constructor: a fetch that answers at once runs the call site's
// @load there, and a @load writing what the slot renders asked for the slot
// again. Re-entered, that render built the instance afresh -- the list it
// would have reused is set only at the render's end -- whose mount answered
// again, until the stack overflowed. Run after, it finds the instance held
// and keyed as before, and stops.
func (st *reactivityState) guardRender(slotID string, render []ir.Stmt) []ir.Stmt {
	n := strings.TrimPrefix(slotID, ir.SlotVarPrefix)
	// Not __slotN_rendering: a backend takes a name with the slot prefix for
	// the slot's own list.
	flag := func(prefix string) *ir.Var {
		v := &ir.Var{Name: prefix + n, Type: ir.TypBool, Init: &ir.Literal{Type: ir.TypBool, Value: "false"}, Synthesized: true}
		st.owner.addVar(v)
		st.rendering.again = append(st.rendering.again, v)
		return v
	}
	rendering, again := flag("__rendering"), flag("__renderAgain")
	ref := func(v *ir.Var) *ir.Ident {
		return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true}
	}
	set := func(v *ir.Var, to bool) ir.Stmt {
		return &ir.Assign{Target: ref(v), Op: ast.AssignSet, Value: &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(to)}}
	}
	loop := &ir.For{Iter: ref(again), Body: append([]ir.Stmt{set(again, false)}, render...)}
	st.rendering.loop = loop
	st.rendering.unlessOnce(loop.Body[0])
	return []ir.Stmt{&ir.If{
		Cond: ref(rendering),
		Body: []ir.Stmt{set(again, true)},
		Else: []ir.Stmt{
			set(rendering, true),
			set(again, true),
			&ir.If{
				Cond:    &ir.Literal{Type: ir.TypBool, Value: "true"},
				Body:    []ir.Stmt{loop},
				Finally: []ir.Stmt{set(rendering, false)},
			},
		},
	}}
}

// renderSlotBody emits the cond/iter-gated create+append sequence for the
// slot's children, with each created top-level NodeInst's ref pushed onto
// __slotN via ListPush.
func (st *reactivityState) renderSlotBody(declSt *declarativeState, parentParam *ir.Param, slotID string, cond ir.Expr, loop *ir.For, origBody, origElse []ir.Stmt) []ir.Stmt {
	listPushFn := ir.IntrinsicMethod("push", "list.push", st.synthesizeSlotVar(slotID).Type, nil)
	// A call, not an assignment to the slot. push mutates its receiver and
	// returns nothing, so `__slotN = list.push(__slotN, n)` says the append
	// twice -- and every Go backend renders the intrinsic as the assignment
	// itself, so the wrapper emitted `x = x = append(...)`. passListLambdas
	// has always built the bare form for exactly that reason; this one had
	// not, and only html's OnSlotAppend hook hid it.
	pushToSlot := func(n *ir.NodeInst) ir.Stmt {
		return &ir.CallStmt{
			Call: &ir.Call{
				Type: ir.TypVoid,
				Func: ir.RefTo(listPushFn),
				Args: []ir.CallArg{
					{Value: st.slotIdent(slotID)},
					{Value: declSt.attachRef(n)},
				},
			},
		}
	}
	var ownerFuncs *[]*ir.Func
	switch o := st.owner.(type) {
	case compOwner:
		ownerFuncs = &o.c.Funcs
	case pkgOwner:
		ownerFuncs = &o.pkg.Funcs
	}
	// The append target is the slot func's `parent` param; carry its Sym so
	// codegen resolves it as the local parameter rather than a Model field.
	parentRef := &ir.Ident{Name: parentParam.Name, Type: parentParam.Type, Sym: ir.SymRef(parentParam), IsElementRef: true}
	// The instantiation sites met while emitting this body, in the order they
	// were reached: each keeps a list of the instances it holds, opened before
	// the body and closed after it.
	var instances []*slotInstance
	// attach is how a node reaches the parent: where the target can place one,
	// with the rest of the slot once the render has listed them.
	attach := func(n *ir.NodeInst) []ir.Stmt {
		if st.caps.placesSlots() {
			return nil
		}
		return declSt.appendChildStmt(parentRef, n)
	}
	emitNodeAt := func(n *ir.NodeInst) []ir.Stmt {
		var sub []ir.Stmt
		if declSt.instanceRecords && isInstanceNode(st.pkg, n) {
			if n.ID == "" {
				n.ID = declSt.freshID(n)
			}
			si := st.siteInstance(n, st.owner)
			instances = append(instances, si)
			sub = st.reuseOrCreate(si, n, declSt)
			sub = append(sub, declSt.componentRootBinding(n)...)
		} else {
			// nil parent: the attachment is this function's business now, so
			// the node lowering must not append one of its own.
			_, sub = lowerNodeForSlot(declSt, n, nil, ownerFuncs)
		}
		sub = append(sub, attach(n)...)
		// What the slot retains is what it later removes from the parent, and
		// RemoveChild takes a node -- so for an instance that is its root, not
		// the instance itself.
		push := pushToSlot(n)
		if st.caps.placesSlots() {
			st.rendering.once[push] = func() []ir.Stmt { return declSt.appendChildStmt(parentRef, n) }
		} else {
			st.rendering.unlessOnce(push)
		}
		return append(sub, push)
	}
	// An instance under a node of the body is the slot's to keep too: built
	// bare, nothing destroyed it when the next render dropped it, so its
	// effects ran on and a test still found its widgets. It is kept across
	// renders as one at the top is, handed to the node built afresh around
	// it: built afresh itself, a query in it asked again on every render, and
	// a render its own answer asked for asked again, without end.
	outerNested := declSt.nestedInstance
	declSt.nestedInstance = func(n *ir.NodeInst) []ir.Stmt {
		si := st.siteInstance(n, st.owner)
		instances = append(instances, si)
		return append(st.reuseOrCreate(si, n, declSt), declSt.componentRootBinding(n)...)
	}
	defer func() { declSt.nestedInstance = outerNested }()
	// Recursively process a body: NodeInsts are realized + pushed onto the
	// slot list. Nested If/For without their own slot (i.e. depending only
	// on loop variables / non-reactive state) are kept structurally; their
	// bodies are walked the same way. Nested If/For that DO carry a slot
	// (nested *reactive* structure on top-level reactive state) still
	// panic.
	var emitStmts func(stmts []ir.Stmt) []ir.Stmt
	emitStmts = func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		for _, s := range stmts {
			switch sx := s.(type) {
			case *ir.NodeInst:
				out = append(out, emitNodeAt(sx)...)
			case *ir.If:
				if sx.LoweredSlotID != "" {
					var pos ast.Pos
					if sx.AST != nil {
						pos = sx.AST.Pos
					}
					st.failf(pos, "a reactive `if` nested inside another reactive `if`/`for` is not yet supported; move it out of the enclosing reactive block or gate it on a non-reactive condition")
				}
				inner := &ir.If{Cond: sx.Cond, Body: emitStmts(sx.Body)}
				if len(sx.Else) > 0 {
					inner.Else = emitStmts(sx.Else)
				}
				out = append(out, inner)
			case *ir.Match:
				inner := *sx
				inner.Arms = make([]*ir.MatchArm, len(sx.Arms))
				for i, arm := range sx.Arms {
					a := *arm
					a.Body = emitStmts(arm.Body)
					inner.Arms[i] = &a
				}
				out = append(out, &inner)
			case *ir.For:
				if sx.LoweredSlotID != "" {
					var pos ast.Pos
					if sx.AST != nil {
						pos = sx.AST.Pos
					}
					st.failf(pos, "a reactive `for` nested inside another reactive `if`/`for` is not yet supported; move it out of the enclosing reactive block or iterate a non-reactive collection")
				}
				inner := &ir.For{
					Key:      sx.Key,
					Value:    sx.Value,
					KeySym:   sx.KeySym,
					ValueSym: sx.ValueSym,
					Iter:     sx.Iter,
					Identity: sx.Identity,
					ElemType: sx.ElemType,
					AST:      sx.AST,
					Body:     emitStmts(sx.Body),
				}
				if len(sx.Else) > 0 {
					inner.Else = emitStmts(sx.Else)
				}
				out = append(out, inner)
			case *ir.ErrorBoundary:
				cp := *sx
				cp.Children = emitStmts(sx.Children)
				out = append(out, &cp)
			default:
				// Non-structural stmt (LocalVar/Assign/CallStmt/etc.) — pass through.
				_ = sx
				out = append(out, s)
			}
		}
		return out
	}
	var structure []ir.Stmt
	if loop != nil {
		// The loop's own symbols, which its body's reads resolve to and what
		// a later pass renames it by (passReservedNames).
		structure = []ir.Stmt{&ir.For{
			Key:      loop.Key,
			Value:    loop.Value,
			KeySym:   loop.KeySym,
			ValueSym: loop.ValueSym,
			Iter:     loop.Iter,
			Identity: loop.Identity,
			ElemType: loop.ElemType,
			AST:      loop.AST,
			Body:     emitStmts(origBody),
		}}
	} else {
		ifStmt := &ir.If{Cond: cond, Body: emitStmts(origBody)}
		if len(origElse) > 0 {
			ifStmt.Else = emitStmts(origElse)
		}
		structure = []ir.Stmt{ifStmt}
	}
	// Wrapped after the walk, because which instantiation sites the body holds
	// is only known once it has been walked.
	var out []ir.Stmt
	for _, si := range instances {
		out = append(out, st.openSlotInstance(si)...)
	}
	out = append(out, structure...)
	for _, si := range instances {
		out = append(out, st.closeSlotInstance(si)...)
	}
	return out
}

// buildRenderSlotFor walks stmts to find the If/For carrying slotID, then
// constructs the corresponding __renderSlotN Func. Returns nil if no
// matching node is present in stmts.
// buildRenderSlotForProbe reports whether the reactive If/For carrying slotID
// is written in stmts, where buildRenderSlotFor would find it.
func (st *reactivityState) buildRenderSlotForProbe(slotID string, stmts []ir.Stmt) bool {
	found := false
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		switch n := s.(type) {
		case *ir.If:
			if n.LoweredSlotID == slotID {
				found = true
				return ir.SkipAll
			}
		case *ir.For:
			if n.LoweredSlotID == slotID {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}

func (st *reactivityState) buildRenderSlotFor(slotID string, stmts []ir.Stmt) *ir.Func {
	var fn *ir.Func
	var walk func([]ir.Stmt)
	walk = func(ss []ir.Stmt) {
		for _, s := range ss {
			if fn != nil {
				return
			}
			switch n := s.(type) {
			case *ir.If:
				if n.LoweredSlotID == slotID {
					fn = st.synthesizeRenderSlotFunc(slotID, n.Cond, nil, n.Body, n.Else)
					fn.Lowered.SlotPos = ir.StmtPos(n)
					return
				}
				walk(n.Body)
				walk(n.Else)
			case *ir.For:
				if n.LoweredSlotID == slotID {
					fn = st.synthesizeRenderSlotFunc(slotID, nil, n, n.Body, n.Else)
					fn.Lowered.SlotPos = ir.StmtPos(n)
					return
				}
				walk(n.Body)
				walk(n.Else)
			case *ir.Match:
				for _, arm := range n.Arms {
					walk(arm.Body)
				}
			case *ir.NodeInst:
				walk(ir.WidgetChildren(n))
				for h := range n.Handlers() {
					walk(h.Func().Block)
				}
			case *ir.SlotInst:
				walk(n.Children)
			case *ir.ErrorBoundary:
				walk(n.Children)
			case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Toggle, *ir.ContextProvider,
				*ir.Break, *ir.Continue:
				// Leaf/non-structural stmts cannot host an If/For with a
				// LoweredSlotID.
			default:
				panic(fmt.Sprintf("buildRenderSlotFor.walk: unhandled %T", n))
			}
		}
	}
	walk(stmts)
	return fn
}

// loopsOverPages reports whether a loop's body is pages, each node carrying a
// page's record (ir.NodeInst.Record) -- what passNavigationHrefs leaves for a
// target that serves each page on its own.
func loopsOverPages(n *ir.For) bool {
	var holds func(stmts []ir.Stmt) bool
	holds = func(stmts []ir.Stmt) bool {
		for _, s := range stmts {
			switch x := s.(type) {
			case *ir.NodeInst:
				if x.Record != nil {
					return true
				}
			case *ir.If:
				if holds(x.Body) || holds(x.Else) {
					return true
				}
			}
		}
		return false
	}
	return holds(n.Body)
}
