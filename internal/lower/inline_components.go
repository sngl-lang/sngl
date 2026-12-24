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

// passNoInlineComponents inlines every non-recursive, non-native user-defined
// component other than a harness root into the body that instantiates it.
// After the pass, codegen sees only the harness root, the components built at
// run time, and any recursive cycles.
var passNoInlineComponents = pass{
	name:    "NoInlineComponents",
	enabled: func(c Features) bool { return !c.InlineComponents },
	apply:   lowerInlineComponents,
}

func lowerInlineComponents(pkg *ir.Package, feats Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	// main is nil for every ordinary build: the visual tree lives in the
	// package's own body. It is a component only where a harness made one the
	// whole program.
	main := rootComponent(pkg, opts)
	if main == nil && len(pkg.Body) == 0 {
		// No root to inline into. Every component is its own entry point, so
		// there is nothing to flatten and nothing is unreachable -- running
		// the pass anyway would retain an empty keep set and drop them all.
		return nil
	}
	cycles := findRecursiveCycles(pkg, opts)
	reactive := programVars(pkg)
	onList := make(map[*ir.Component]bool, len(pkg.Components))
	for _, c := range pkg.Components {
		onList[c] = true
	}
	st := &inlineCompState{pkg: pkg, main: main, cycles: cycles, reactive: reactive, platform: opts.Platform, language: opts.Language, placed: feats.Placement, instanceState: feats.InstanceState, copyInstances: feats.CopyInstances, declarative: feats.Declarative, nativeEffects: feats.Effects, genericComponents: feats.GenericComponents, compares: ir.BoundReach{Unbound: ir.ComparesParam}, onList: onList, names: namesOrOwn(opts.names), demoted: map[*ir.Func]bool{}, handleCells: opts.handleCells, varAt: map[*ir.Var]map[string]*ir.Var{}, copyCells: map[*ir.Var]copyCell{}, handleOrigin: map[*ir.Var]*ir.Var{}, compInsts: map[*ir.Component][]componentInstance{}, methods: map[*ir.Var]map[*ir.Func][]*ir.Func{}, methodOwner: map[*ir.Func]*[]*ir.Func{}, methodOf: map[*ir.Func]handleMethod{}, classSpliced: map[*ir.Component]*classInstance{}}
	st.readAbroad = handlesReadAbroad(pkg)
	st.reach = testReachRoots(pkg, main, opts)
	st.reach.instanceState = feats.InstanceState
	if err := st.run(); err != nil {
		return err
	}
	ambiguous := repointHandleCalls(pkg, st.methods, st.methodOwner)
	clearDemotedReceivers(pkg, st.demoted)
	for c := range unreachedCycles(pkg, main, cycles) {
		delete(st.keep, c)
	}
	dropNestedMethods(pkg, st.keep)
	pkg.Components = retainComponents(pkg.Components, st.keep)
	// After the drop: a component spliced everywhere it was written still
	// holds the reads as written, which no copy is.
	if err := st.resolveHandleVarReads(); err != nil {
		return err
	}
	if err := refuseBuiltInstanceReads(pkg, st.platform); err != nil {
		return err
	}
	if err := refuseAmbiguousHandleCalls(pkg, ambiguous); err != nil {
		return err
	}
	if err := refuseUnsplicedHandleCalls(pkg); err != nil {
		return err
	}
	for _, c := range pkg.Components {
		if c != main {
			contextProps(pkg, c)
		}
	}
	// A splice here can leave a temp an earlier one held unread.
	pruneHeld(pkg)
	if err := uniqueNodeIDs(pkg); err != nil {
		return err
	}
	var spliced []splice
	if opts.splices != nil {
		spliced = *opts.splices
	}
	return repointTestReaches(pkg, st.reach, append(spliced, st.insts...), opts.triggers, feats.ValueTriggers, st.varAt, st.copyCells)
}

// unreachedCycles is every recursive component nothing the program renders
// instantiates. A cycle is kept up front so its body survives the walk, but
// one nothing reaches was never elected a runtime instance, and its body still
// holds the insertions no backend renders.
func unreachedCycles(pkg *ir.Package, main *ir.Component, cycles map[*ir.Component]bool) map[*ir.Component]bool {
	if len(cycles) == 0 {
		return nil
	}
	owned := map[*ir.Component]ir.Owner{}
	var roots []ir.Owner
	for _, o := range ir.Owners(pkg) {
		switch {
		case o.Comp == nil:
			roots = append(roots, o)
		case o.Comp == main:
			roots = append(roots, o)
			owned[o.Comp] = o
		default:
			owned[o.Comp] = o
		}
	}
	reached := map[*ir.Component]bool{}
	var queue []ir.Owner
	visit := func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			if inst, ok := n.(*ir.NodeInst); ok && inst.Component.In(pkg) != nil && !reached[inst.Component.In(pkg)] {
				reached[inst.Component.In(pkg)] = true
				if o, ok := owned[inst.Component.In(pkg)]; ok {
					queue = append(queue, o)
				}
			}
			return nil
		})
	}
	walkOwner := func(o ir.Owner) {
		visit(o.Stmts())
		for _, f := range o.Funcs {
			if f != nil {
				visit(f.Block)
			}
		}
	}
	for _, o := range roots {
		walkOwner(o)
	}
	for len(queue) > 0 {
		o := queue[0]
		queue = queue[1:]
		walkOwner(o)
	}
	out := map[*ir.Component]bool{}
	for c := range cycles {
		if c != main && !reached[c] {
			out[c] = true
		}
	}
	return out
}

// dropNestedMethods removes from pkg.Funcs the methods of every component the
// inliner is about to drop.
//
// The checker registers a nested method in both pkg.Funcs and its component's
// Funcs -- the same *ir.Func in each, which is why this matches by pointer.
// Dropping the declaration and leaving the members behind left every Go
// target emitting the original method of a component whose props no longer
// exist anywhere: each instance got its own clone with the arguments folded
// in, hoisted onto the owner it was inlined into, while the original still
// read the bare prop names and named nothing the Model declares.
//
// A component something instantiates at run time is kept, so its methods stay
// and the instance record emits them.
func dropNestedMethods(pkg *ir.Package, keep map[*ir.Component]bool) {
	dropped := make(map[*ir.Func]bool)
	for _, c := range pkg.Components {
		if keep[c] {
			continue
		}
		for _, f := range c.Funcs {
			dropped[f] = true
		}
	}
	if len(dropped) == 0 {
		return
	}
	out := pkg.Funcs[:0]
	for _, f := range pkg.Funcs {
		if !dropped[f] {
			out = append(out, f)
		}
	}
	pkg.Funcs = out
}

// uniqueNodeIDs makes each id name one node again.
//
// An id is the program's name for a node, and splicing a body puts a copy of
// every id in it into the caller -- so two instances of one component named one
// node twice. The callee's state is renamed per instance for exactly this
// reason; its ids were not, and a backend resolving the name answered for
// whichever node it reached first: two instances of a counter shared one
// element, and bumping either updated the same one.
//
// The first occurrence keeps the name. A program addresses a node by the name
// it wrote, and with a single instance -- overwhelmingly the common case --
// that name is unambiguous and must survive; a test naming `#inc` means the
// `#inc` there is. With several instances the program has no way to say which
// it meant, so the later ones are the ones that give up the name.
//
// Renaming here rather than while splicing, because "is this id ambiguous" is a
// question about the finished owner and not about any one instance: the splice
// that introduces a duplicate cannot tell it is doing so.
func uniqueNodeIDs(pkg *ir.Package) error {
	if pkg == nil {
		return nil
	}
	owners := ir.Owners(pkg)
	// The package's own names are held against every owner, not just against
	// the package. passHoistState moves a single-window program's state onto
	// the package while the nodes stay on the window, so the var and the id
	// that collide are reached under two different owners -- and html emits
	// both into one page regardless.
	shared := ownerNames(packageOwner(owners))
	for _, o := range owners {
		reads := handleIdents(pkg, o.Stmts())
		// The owner's own names are taken before any id is. A node id shares
		// one emitted namespace with the vars, consts and funcs the owner
		// declares -- html spells a state var `state.label` and a node handle
		// by its bare id, so `#label` beside `var label` came out as
		// `state.label.textContent = …`, writing through the var's cell as if
		// it were the element. The id is the one of the two that can move: a
		// var's name is read by everything the program wrote, while a handle
		// is reached through its binding.
		seen := ownerNames(o)
		for name := range shared {
			seen[name] = 1
		}
		rendered := map[*ir.Var]*ir.NodeInst{}
		var dup error
		// Every body the owner has, because an id is ambiguous wherever the
		// two nodes that share it are written.
		_ = ir.Walk(o.Stmts(), func(node ir.Node) error {
			n, ok := node.(*ir.NodeInst)
			if !ok || n.ID == "" {
				return nil
			}
			// The rename is keyed by *name*, because what it repairs is the
			// emitted namespace: html addresses a node by its id, and two
			// unrelated components each writing `#bar` collide there whether or
			// not they are related.
			k := seen[n.ID]
			seen[n.ID] = k + 1
			if k > 0 {
				renameNodeID(n, n.ID+"__"+strconv.Itoa(k), reads)
			}
			// The refusal is keyed by *symbol*, which is a narrower question
			// and a different one. A read is an ident bound to one var: two
			// unrelated `#bar`s are two vars and each read says which it
			// meant, and a splice gives each copy of a body its own handles,
			// so each copy's reads say which copy they mean. The one handle
			// copies still share is one read outside the component that
			// declares it (handlesReadAbroad), and a read of that names every
			// copy -- keyed by name instead, an innocent `quiet()` rendered
			// twice was refused for a `#bar` that `reader()` read.
			if n.Handle == nil {
				return nil
			}
			if first, ok := rendered[n.Handle]; ok {
				// A prop read is no read here: passNodePropReads answered it
				// in the body before the splice, so each copy reads its own.
				if r := reads[n.Handle]; len(r) > 0 && dup == nil {
					dup = fmt.Errorf("%s: `#%s` is read here, and %s renders more than one of it -- the read cannot say which; give each copy its own id, or pass the value it is read for as a prop", identPos(r[0]), n.Handle.WrittenName(), nodePos(first))
				}
				return nil
			}
			rendered[n.Handle] = n
			return nil
		})
		if dup != nil {
			return dup
		}
	}
	return nil
}

// packageOwner is the owner that is not a component, which is the package
// itself. ir.Owners always yields one.
func packageOwner(owners []ir.Owner) ir.Owner {
	for _, o := range owners {
		if o.Comp == nil {
			return o
		}
	}
	return ir.Owner{}
}

// ownerNames is the names an owner's own declarations already hold in the
// emitted namespace, as the seen-count a node id is measured against: at one
// each, so the first id to want one is already a duplicate and moves.
func ownerNames(o ir.Owner) map[string]int {
	out := map[string]int{}
	for _, v := range o.Vars {
		out[v.Name] = 1
	}
	for _, v := range o.Consts {
		out[v.Name] = 1
	}
	for _, f := range o.Funcs {
		out[f.Name] = 1
	}
	return out
}

// renameNodeID moves a node id and everything that spells it: the handle the
// checker bound, and every read of that handle. An emitter spells a read from
// the ident's own Name, so renaming the node alone left `tag__1` in the tree
// and `tag` in the code that reads it -- one name for the element and another
// for the reference to it, on every target.
func renameNodeID(n *ir.NodeInst, name string, reads map[*ir.Var][]*ir.Ident) {
	n.ID = name
	if n.Handle == nil {
		return
	}
	if n.Handle.Written == "" {
		n.Handle.Written = n.Handle.Name
	}
	for _, id := range reads[n.Handle] {
		id.Name = name
	}
	n.Handle.Name = name
}

// writtenID is the id the program wrote for n.
func writtenID(n *ir.NodeInst) string {
	if n.Handle != nil && n.Handle.Written != "" {
		return n.Handle.Written
	}
	return n.ID
}

// handleIdents is every read of every `#id` handle, keyed by the binding and in
// the order the walk reached them. All of them, because a rename has to reach
// each one; in order, because the duplicate diagnostic points at the first, and
// a read may come after the copy that makes it ambiguous. Collecting them ahead
// of the walk that renames is what lets that walk be the only other one.
func handleIdents(pkg *ir.Package, stmts []ir.Stmt) map[*ir.Var][]*ir.Ident {
	out := map[*ir.Var][]*ir.Ident{}
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		id, ok := e.(*ir.Ident)
		if !ok {
			return nil
		}
		if v, ok := id.Sym.In(pkg).(*ir.Var); ok && v.NodeHandle {
			out[v] = append(out[v], id)
		}
		return nil
	})
	return out
}

// identPos is where an ident was written, or "<unknown>" for one a pass
// synthesized.
func identPos(id *ir.Ident) string {
	if id == nil || id.AST == nil {
		return "<unknown>"
	}
	if p := id.AST.ExprPos(); p != nil && p.IsValid() {
		return p.String()
	}
	return "<unknown>"
}

type inlineCompState struct {
	pkg  *ir.Package
	main *ir.Component
	// carried is each node a splice's body renders with the splice's own
	// handle, the call site's id an override's root took: a splice of it is
	// the same instance's, and recorded once.
	carried map[*ir.NodeInst]bool
	// readHandles is every node handle an identifier in the package reads,
	// gathered the first time handleRead asks.
	readHandles map[*ir.Var]bool
	// triggeredIDs is every id a test fires an event on, gathered the first
	// time triggered asks.
	triggeredIDs map[string]bool
	// readAbroad is every handle read outside the component that declares it,
	// which a splice leaves shared (handlesReadAbroad).
	readAbroad map[*ir.Var]bool
	// onList is pkg.Components as the pass found it: what the prune at the end
	// is allowed to keep.
	onList map[*ir.Component]bool
	// hoist is where an inlined callee's own declarations land. Set per
	// container as run() walks.
	hoist hoistTarget
	// activity is the class of the activity the walk is inside: the one whose
	// node's children and slots it walks, or whose spliced roots it walks on a
	// later round (ir.ActivityOf). A #[kt.override] func spliced here joins it.
	activity string
	// captureOnly, while spliceNestedCaptures runs, is the set of nested
	// components that round may splice. Nil for the main walk.
	captureOnly map[*ir.Component]bool
	cycles      map[*ir.Component]bool
	keep        map[*ir.Component]bool
	reactive    map[*ir.Var]bool
	platform    string
	// declarative is whether the target builds its nodes from a description,
	// as html and android do; their runtime instances build a stateful callee.
	declarative bool
	// placed is Features.Placement: every node is a protocol's, and a test
	// reads an instance it reaches through the node that carries its id.
	placed bool
	// copyInstances is Features.CopyInstances: a program's component under a
	// `for` is built per copy whether or not it keeps state.
	copyInstances bool
	// instanceState is Features.InstanceState: whether a component built at run
	// time keeps its own state on this target.
	instanceState bool
	// genericComponents is Features.GenericComponents: whether the target
	// emits a generic component once for every instantiation. Where it does
	// not, compInsts is each generic component's copies (instantiateRuntime),
	// and taken the names a copy may not take.
	genericComponents bool
	codecs            ir.CodecReach
	compares          ir.BoundReach
	compInsts         map[*ir.Component][]componentInstance
	taken             map[string]bool
	// names is passInlinePure's as well; see Options.names.
	names renamer
	// demoted is the clones dropReceiver made receiverless, so the call sites
	// renameIdents repointed at them can give their receiver up too.
	demoted map[*ir.Func]bool
	// handleCells is Options.handleCells: the cell behind each prop a read
	// through a handle names, by the handle as written.
	handleCells map[*ir.Var]map[string]*ir.Var
	// varAt is the copy of each var a splice made, by the handle its call
	// site's node carries and the name a read through it uses, for
	// resolveHandleVarReads and a test's reads through an instance.
	varAt map[*ir.Var]map[string]*ir.Var
	// copyCells is each var a splice under loops keeps a cell per copy of.
	copyCells map[*ir.Var]copyCell
	// handleOrigin is the handle each clone a splice made was cloned from.
	handleOrigin map[*ir.Var]*ir.Var
	// methods is, per node handle, each method of the component splicing that
	// node cloned and the clones, for repointHandleCalls.
	methods map[*ir.Var]map[*ir.Func][]*ir.Func
	// methodOwner is the funcs of the owner each of those clones was hoisted
	// onto, and methodOf the handle and method each is a clone of: a component
	// built at run time whose body spliced a node is spliced whole somewhere
	// else too, and the copy of the clone it holds is that owner's.
	methodOwner map[*ir.Func]*[]*ir.Func
	methodOf    map[*ir.Func]handleMethod
	// insts is what each spliced node carrying an id became, for a test
	// reaching into it (repointTestReaches).
	insts []splice
	reach *testReach
	// effect is sngl:builtin's `effect`, for restartOnEntry.
	effect *ir.Component
	// nativeEffects is Features.Effects: the platform brackets a lifetime
	// itself, and an Enter bracket runs only in the settle passEffect writes.
	nativeEffects bool
	// language is the build's, which a class component's class is in or is
	// not (foreignClass).
	language string
	// classSpliced is each class component (ir.HostClass) spliced already:
	// the process's one instance of it, which a second render is, and what
	// its splice made, for a second render's #id to reach.
	classSpliced map[*ir.Component]*classInstance
}

// classInstance is the one splice of a class component: the copy of each of
// its vars by name and of each of its funcs, and the funcs of the owner the
// copies were hoisted onto.
type classInstance struct {
	vars  map[string]*ir.Var
	funcs map[*ir.Func]*ir.Func
	owner *[]*ir.Func
}

// nameHint is how a second render of hc's component is a class of its own,
// where the component takes a name (HostClass.NameProp).
func nameHint(hc *ir.HostClass) string {
	if hc.NameProp == "" {
		return ""
	}
	return ", or give it another " + hc.NameProp
}

// foreignClass reports whether hc's class is in another language than the
// build's (ir.ForeignHostClass).
func (st *inlineCompState) foreignClass(hc *ir.HostClass) bool {
	return ir.ForeignHostClass(st.pkg, hc, st.language)
}

// reachInstance makes h, the #id of a second render of a class component,
// the one instance's: a read through it is a read of the instance's copy
// (resolveHandleVarReads), and a call through it a call of the instance's
// method (repointHandleCalls), as a read through the first render's id is.
func (st *inlineCompState) reachInstance(h *ir.Var, inst *classInstance) {
	if st.varAt[h] == nil {
		st.varAt[h] = map[string]*ir.Var{}
	}
	maps.Copy(st.varAt[h], inst.vars)
	for decl, clone := range inst.funcs {
		st.recordMethod(h, decl, clone, inst.owner)
	}
}

// Pointers rather than values because the append must be visible to the owner.
type hoistTarget struct {
	vars  *[]*ir.Var
	funcs *[]*ir.Func
	// method says a func hoisted here is still one: a component-body func is a
	// method and a package-level func is not, which is the pair of spellings
	// every backend already distinguishes. A callee's helper spliced into a
	// window or into the package body has to give up its receiver with the
	// declaration it was a method of, which this pass has just dropped --
	// left standing, route mode skipped it for having one and emitted
	// `s.Keep__inst0(…)` against a file that declared nothing of the name.
	method bool
	// comp is the component a method hoisted here is one of.
	comp *ir.Component
}

func componentHoist(c *ir.Component) hoistTarget {
	return hoistTarget{vars: &c.Vars, funcs: &c.Funcs, method: true, comp: c}
}

// packageHoist is the package's own declarations, where what a callee spliced
// into the package body declares goes.
func packageHoist(pkg *ir.Package) hoistTarget {
	return hoistTarget{vars: &pkg.Vars, funcs: &pkg.Funcs}
}

// rehomeReceiver makes fn, a method of the component spliced into comp, a
// method of comp: it reads the state the splice renamed onto comp, and a call
// of it is made on comp's instance. Left a method of the spliced component, a
// test build rooted at a component called `b.reset()` on `badge` itself
// (passNoImplicitRecv hands a method its receiver's component), which C
// writes as no value: test_reach_runs.txt's sitecall on gtk4 C and win32 C.
func rehomeReceiver(pkg *ir.Package, fn *ir.Func, comp *ir.Component) {
	if comp == nil || fn.Receiver == nil {
		return
	}
	from, ok := fn.Receiver.Decl.In(pkg).(*ir.Component)
	if !ok || from == comp {
		return
	}
	t := comp.SymType()
	fn.Receiver = t
	params := map[ir.Symbol]ir.Symbol{}
	fn.Params = slices.Clone(fn.Params)
	for i, p := range fn.Params {
		if p != nil && p.Receiver {
			cp := *p
			cp.Type = t
			fn.Params[i] = &cp
			params[p] = &cp
		}
	}
	fn.Block = renameIdents(pkg, fn.Block, nil, params)
}

// dropReceiver makes fn an ordinary func rather than a method of a component
// that no longer exists. The body needs no rewriting: it reaches the state it
// reads through the renamed clones above and never through `this`.
//
// ir.Param.Receiver is the flag rather than the name, as the checker sets it
// on exactly the synthetic parameter it prepended.
func dropReceiver(fn *ir.Func) {
	fn.Receiver = nil
	fn.RecvParam = nil
	fn.Params = slices.DeleteFunc(slices.Clone(fn.Params), func(p *ir.Param) bool {
		return p != nil && p.Receiver
	})
}

func (st *inlineCompState) run() error {
	st.keep = map[*ir.Component]bool{}
	if st.main != nil {
		st.keep[st.main] = true
	}
	for c := range st.cycles {
		st.keep[c] = true
	}
	if err := st.spliceNestedCaptures(); err != nil {
		return err
	}
	for {
		ch, anyFuncCh := false, false
		if st.main != nil {
			st.hoist = componentHoist(st.main)
			body, mch, err := st.inlineStmts(st.main.Stmts)
			if err != nil {
				return err
			}
			st.main.Stmts = body
			ch = mch
			// Indexed: inlining a call inside a func body appends to this very
			// slice, and the appended clones need walking too.
			for i := 0; i < len(st.main.Funcs); i++ {
				fbody, fch, err := st.inlineStmts(st.main.Funcs[i].Block)
				if err != nil {
					return err
				}
				st.main.Funcs[i].Block = fbody
				anyFuncCh = anyFuncCh || fch
			}
		}
		// The package's own body, which is where a root-family component is
		// instantiated: `main()` at the top of a file is a NodeInst here and
		// nowhere else, and its windows reach a backend only once it has been
		// spliced in.
		st.hoist = packageHoist(st.pkg)
		pbody, pch, err := st.inlineStmts(st.pkg.Body)
		if err != nil {
			return err
		}
		st.pkg.Body = pbody
		// A component that survives is a root the backend reads its body from,
		// so what is inlinable *inside* that body has to be inlined too. Only
		// main and the package body were walked -- every root a *program* declares,
		// and none of the ones this pass elects. An imported component is one:
		// nothing inlines it, so it reached codegen holding the bodied callees
		// its body wrote, and `sngl:ui/markup`'s `list` written there emitted a
		// node no backend has heard of.
		//
		// A cycle is excluded, and that is the pre-existing behavior kept
		// rather than a case answered: a recursive component is on the keep
		// list whether or not anything renders it, so walking one elects a
		// runtime instance for a recursion the optimizer may already have
		// unrolled away -- a factory in the page for a declaration nothing
		// instantiates (`testdata/recursive_component_page_scope.txtar` denies
		// exactly that). What a bodied callee inside a recursive body does is
		// the same gap one construct over and is its own question.
		//
		// Indexed, because a splice here may elect another one.
		anyKeptCh := false
		for i := 0; i < len(st.pkg.Components); i++ {
			c := st.pkg.Components[i]
			if c == nil || c == st.main || !st.keep[c] || st.cycles[c] {
				continue
			}
			st.hoist = componentHoist(c)
			body, cch, err := st.inlineStmts(c.Stmts)
			if err != nil {
				return err
			}
			c.Stmts = body
			anyKeptCh = anyKeptCh || cch
			for j := 0; j < len(c.Funcs); j++ {
				fbody, fch, err := st.inlineStmts(c.Funcs[j].Block)
				if err != nil {
					return err
				}
				c.Funcs[j].Block = fbody
				anyKeptCh = anyKeptCh || fch
			}
		}
		if !ch && !anyFuncCh && !pch && !anyKeptCh {
			break
		}
	}
	if !st.instanceState {
		if err := st.refuseStateInCycles(); err != nil {
			return err
		}
		return st.refuseCanvasInCycles()
	}
	if !st.declarative {
		return st.refuseStatefulCalleesInCycles()
	}
	return nil
}

// refuseCanvasInCycles: a canvas's surface and kitty image are kept per copy
// of the loop the view walks, and that walk never enters a recursion.
func (st *inlineCompState) refuseCanvasInCycles() error {
	firstCanvas := func(stmts []ir.Stmt) *ir.NodeInst {
		var found *ir.NodeInst
		_ = ir.Walk(stmts, func(node ir.Node) error {
			if n, ok := node.(*ir.NodeInst); ok && ir.IsShapeContainer(n) {
				found = n
				return ir.SkipAll
			}
			return nil
		})
		return found
	}
	for _, c := range st.pkg.Components {
		if c == nil || !st.cycles[c] {
			continue
		}
		if n := firstCanvas(c.Stmts); n != nil {
			return ir.Decline("", "%s: a canvas in the recursive component %q is drawn once per level, and this target keeps one surface per canvas it can reach from the page -- draw it in what renders %q", nodePos(n), c.Name, c.Name)
		}
	}
	var err error
	for _, o := range ir.Owners(st.pkg) {
		_ = ir.Walk(o.Stmts(), func(node ir.Node) error {
			n, ok := node.(*ir.NodeInst)
			if !ok || err != nil || n.Component.In(st.pkg) == nil || !st.cycles[n.Component.In(st.pkg)] {
				return nil
			}
			for _, s := range ir.SuppliedContent(n) {
				if at := firstCanvas(s.Body); at != nil {
					err = ir.Decline("", "%s: a canvas handed to the recursive component %q is drawn once per level, and this target keeps one surface per canvas it can reach from the page -- draw it outside %q", nodePos(at), n.Component.In(st.pkg).Name, n.Component.In(st.pkg).Name)
					return ir.SkipAll
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// usedVar is the first of c's vars its body or funcs read or write. One nothing
// names is state nobody observes, and costs the target nothing.
func usedVar(pkg *ir.Package, c *ir.Component) *ir.Var {
	own := map[*ir.Var]bool{}
	for _, v := range c.Vars {
		own[v] = true
	}
	var found *ir.Var
	visit := func(nd ir.Node) error {
		if id, ok := nd.(*ir.Ident); ok {
			if v, ok := id.Sym.In(pkg).(*ir.Var); ok && own[v] && found == nil {
				found = v
				return ir.SkipAll
			}
		}
		return nil
	}
	_ = ir.Walk(c.Stmts, visit)
	for _, fn := range c.Funcs {
		if found == nil && fn != nil {
			_ = ir.Walk(fn.Block, visit)
		}
	}
	return found
}

func varPos(v *ir.Var) string {
	if v.AST != nil {
		if p := v.AST.StmtPos(); p != nil && p.IsValid() {
			return p.String()
		}
	}
	return v.Name
}

// refuseStateInCycles refuses state or a lifetime inside a recursion on a
// target that keeps no state of an instance's own: such a target splices a
// stateful component where it is written, and a cycle is never spliced.
func (st *inlineCompState) refuseStateInCycles() error {
	for _, c := range st.pkg.Components {
		if c == nil || !st.cycles[c] {
			continue
		}
		if v := usedVar(st.pkg, c); v != nil {
			return ir.Decline("", "%s: the recursive component %q declares state of its own (%q); this target keeps a component's state only by splicing it where it is written, and a recursion is never spliced -- keep the state in what renders %q and pass it in as props", varPos(v), c.Name, v.Name, c.Name)
		}
		// A component that is not spliced renders as a function of the Model,
		// whose methods are the Model's and cannot read the props the render
		// function is handed.
		if fn := propReadingFunc(st.pkg, c); fn != nil {
			pos := compPos(c)
			if fn.AST != nil {
				pos = fn.AST.Pos.String()
			}
			return ir.Decline("", "%s: the recursive component %q declares %q, which reads its props; this target makes a component's functions the program's own by splicing it where it is written, and a recursion is never spliced -- pass what %q reads as its arguments, or compute it where %q is rendered", pos, c.Name, fn.Name, fn.Name, c.Name)
		}
		found, lifetime := st.statefulInCycle(c)
		if lifetime != nil {
			// A timer is the platform override's primitive by now, positioned in
			// that package; the declaration is the nearest place the program wrote.
			pos := ir.StmtPos(lifetime)
			if c.AST != nil && pos.File != c.AST.Pos.File {
				pos = c.AST.Pos
			}
			return ir.Decline("", "%s: the recursive component %q places a timer or effect in its own body; this target keeps a lifetime's handle only by splicing it where it is written, and a recursion is never spliced -- place it in what renders %q", pos, c.Name, c.Name)
		}
		if found != nil {
			return statefulCalleeDecline(st.pkg, found, c)
		}
	}
	return nil
}

// refuseStatefulCalleesInCycles is what a target keeping an instance's state
// that is not declarative -- fyne, gtk4, win32 -- still cannot answer: a recursion
// is a runtime instance there, with state of its own, but a stateful component
// written in its body was rendered through a method no instance declares, and
// the program did not compile.
func (st *inlineCompState) refuseStatefulCalleesInCycles() error {
	for _, c := range st.pkg.Components {
		if c == nil || !st.cycles[c] {
			continue
		}
		if found, _ := st.statefulInCycle(c); found != nil {
			return statefulCalleeDecline(st.pkg, found, c)
		}
	}
	return nil
}

// statefulInCycle is the first node in the recursive component c's body that
// keeps state of its own: a timer or effect (lifetime), or a component with
// vars or a lifetime (found).
func (st *inlineCompState) statefulInCycle(c *ir.Component) (found, lifetime *ir.NodeInst) {
	_ = ir.WalkStmts(c.Stmts, func(s ir.Stmt) error {
		n, ok := s.(*ir.NodeInst)
		if !ok || found != nil || n.Component.In(st.pkg) == nil || st.cycles[n.Component.In(st.pkg)] {
			return nil
		}
		if ir.IsTimerPrimitive(n.Component.In(st.pkg)) || isEffectNode(st.pkg, n) {
			if lifetime == nil {
				lifetime = n
			}
			return nil
		}
		if len(n.Component.In(st.pkg).Vars) > 0 || holdsLifetime(st.pkg, n.Component.In(st.pkg).Stmts) {
			found = n
			return ir.SkipAll
		}
		return nil
	})
	return found, lifetime
}

func statefulCalleeDecline(pkg *ir.Package, found *ir.NodeInst, c *ir.Component) error {
	return ir.Decline("", "%s: %q has state of its own and is written in the recursive component %q; this target keeps a component's state only by splicing it where it is written, and a recursion is never spliced -- keep the state in what renders %q and pass it in as props", nodePos(found), found.Component.In(pkg).Name, c.Name, c.Name)
}

// propReadingFunc is a function c declares that reads one of c's props.
func propReadingFunc(pkg *ir.Package, c *ir.Component) *ir.Func {
	props := map[ir.Symbol]bool{}
	for p := range c.ValueProps() {
		if p != nil && p.Sym != nil {
			props[p.Sym] = true
		}
	}
	for _, fn := range c.Funcs {
		if fn == nil {
			continue
		}
		found := false
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if id, ok := n.(*ir.Ident); ok && id.Sym.In(pkg) != nil && props[id.Sym.In(pkg)] {
				found = true
				return ir.SkipAll
			}
			return nil
		})
		if found {
			return fn
		}
	}
	return nil
}

// rootComponent returns the component a harness has made the program's entry
// point, or nil -- which is every ordinary build, where a window is the root.
//
// A test build names the component under test, because that is what the
// harness renders: left to itself, the inliner would flatten it into the
// program's own root and rename its state per instance. CodegenCtx.RootDecl
// is the same answer for codegen.
func rootComponent(pkg *ir.Package, opts Options) *ir.Component {
	if opts.RootComponent == "" {
		return nil
	}
	for _, c := range pkg.Components {
		if c.Name == opts.RootComponent {
			return c
		}
	}
	return nil
}

// findRecursiveCycles returns the set of components participating in any
// call cycle (including self-recursion). Edges follow NodeInst.Component.
func findRecursiveCycles(pkg *ir.Package, opts Options) map[*ir.Component]bool {
	edges := map[*ir.Component]map[*ir.Component]bool{}
	for _, c := range pkg.Components {
		edges[c] = map[*ir.Component]bool{}
		collectCalleeEdges(pkg, c, edges[c])
	}
	return tarjanCycles(edges)
}

// collectCalleeEdges records every component root instantiates, wherever in
// what root owns the instantiation is written.
//
// ir.Walk suits this exactly: it stops at NodeInst.Component, which is the
// edge being collected rather than a body to follow.
func collectCalleeEdges(pkg *ir.Package, root any, out map[*ir.Component]bool) {
	_ = ir.Walk(root, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok && inst.Component.In(pkg) != nil {
			out[inst.Component.In(pkg)] = true
		}
		return nil
	})
}

// tarjanCycles runs Tarjan's SCC algorithm and returns the set of nodes
// in any non-trivial SCC (size > 1, or size 1 with a self-edge).
func tarjanCycles(edges map[*ir.Component]map[*ir.Component]bool) map[*ir.Component]bool {
	cycles := map[*ir.Component]bool{}
	idx := 0
	indices := map[*ir.Component]int{}
	lowlinks := map[*ir.Component]int{}
	onStack := map[*ir.Component]bool{}
	var stack []*ir.Component

	var strongconnect func(v *ir.Component)
	strongconnect = func(v *ir.Component) {
		indices[v] = idx
		lowlinks[v] = idx
		idx++
		stack = append(stack, v)
		onStack[v] = true
		for w := range edges[v] {
			if _, seen := indices[w]; !seen {
				strongconnect(w)
				if lowlinks[w] < lowlinks[v] {
					lowlinks[v] = lowlinks[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlinks[v] {
					lowlinks[v] = indices[w]
				}
			}
		}
		if lowlinks[v] == indices[v] {
			var scc []*ir.Component
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				scc = append(scc, w)
				if w == v {
					break
				}
			}
			if len(scc) > 1 {
				for _, n := range scc {
					cycles[n] = true
				}
			} else if edges[scc[0]][scc[0]] {
				cycles[scc[0]] = true
			}
		}
	}
	for v := range edges {
		if _, seen := indices[v]; !seen {
			strongconnect(v)
		}
	}
	return cycles
}

// retainComponents returns a new slice containing only components in keep,
// preserving relative order.
func retainComponents(in []*ir.Component, keep map[*ir.Component]bool) []*ir.Component {
	out := make([]*ir.Component, 0, len(in))
	for _, c := range in {
		if keep[c] {
			out = append(out, c)
		}
	}
	return out
}

// --- inliner helpers ---

// renameIdents rewrites Ident.Name via renames and repoints Ident.Sym via
// symRenames. Repointing Sym is essential: after inlining, the cloned
// vars/funcs live in main, and downstream passes (notably reactivity) collect
// those clones and match dependencies by Sym pointer. Leaving Sym at the
// original decl makes a reactive `if` referencing an inlined var resolve to a
// var no longer in scope, so the dependency is missed and the branch loses
// reactivity. Mutates exprs in place; caller passes a deep clone.
func renameIdents(pkg *ir.Package, stmts []ir.Stmt, renames map[ir.Symbol]string, symRenames map[ir.Symbol]ir.Symbol) []ir.Stmt {
	if len(renames) == 0 && len(symRenames) == 0 {
		return stmts
	}
	w := newExprWalker(func(e ir.Expr) ir.Expr {
		// A call names its callee on Call.Func, not through an Ident, so
		// repointing idents alone left `bump()` inside an inlined body calling
		// the original declaration -- whose body still reads the component's
		// own vars, which after inlining exist only under the instance's
		// names. The clone that was correct went uncalled and the caller got
		// the one that was not. Returned unchanged so the walk still descends
		// into the arguments.
		if call, ok := e.(*ir.Call); ok && call.Func.In(pkg) != nil {
			if newSym, ok2 := symRenames[call.Func.In(pkg)]; ok2 {
				if fn, ok3 := newSym.(*ir.Func); ok3 {
					call.Func = ir.RefTo(fn)
				}
			}
			return e
		}
		id, ok := e.(*ir.Ident)
		if !ok || id.Sym.In(pkg) == nil {
			return e
		}
		old := id.Sym.In(pkg)
		if newName, ok2 := renames[old]; ok2 {
			id.Name = newName
		}
		if newSym, ok2 := symRenames[old]; ok2 {
			id.Sym = ir.RefTo(newSym)
		}
		return e
	})
	return w.stmts(stmts)
}

func renameInExpr(pkg *ir.Package, e ir.Expr, renames map[ir.Symbol]string, symRenames map[ir.Symbol]ir.Symbol) ir.Expr {
	if e == nil {
		return nil
	}
	tmp := []ir.Stmt{&ir.LocalVar{Init: e}}
	tmp = renameIdents(pkg, tmp, renames, symRenames)
	return tmp[0].(*ir.LocalVar).Init
}

func substituteParamsExpr(pkg *ir.Package, e ir.Expr, bindings map[string]ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	tmp := []ir.Stmt{&ir.LocalVar{Init: e}}
	tmp = substituteParams(pkg, tmp, bindings)
	return tmp[0].(*ir.LocalVar).Init
}

func (st *inlineCompState) inlinable(comp *ir.Component) bool {
	if comp == nil || (st.main != nil && comp == st.main) {
		return false
	}
	if st.captureOnly != nil && !st.captureOnly[comp] {
		return false
	}
	if st.cycles[comp] {
		return false
	}
	// Platform primitives and stdlib wrappers with no body cannot be inlined.
	// Asked of what the declaration holds now, not of comp.Bodyless: that says
	// how it was written, and stays true once specializeComp has swapped an
	// override's body in -- every `ui.text` a target implements is bodyless
	// and has a body to splice by here.
	if len(comp.Stmts) == 0 && len(comp.Vars) == 0 && len(comp.Funcs) == 0 {
		return false
	}
	return true
}

// rendersNothing reports whether comp puts nothing in the rendered tree.
//
// Conservative: anything it cannot account for renders something, so a body
// shape not thought of costs an instance election rather than a wrong inline.
// It does not ask what a nested node renders, because a stdlib component is
// still abstract here -- a descent reads `text` as rendering nothing.
func (st *inlineCompState) rendersNothing(comp *ir.Component) bool {
	if comp == nil {
		return false
	}
	renders := false
	_ = ir.Walk(comp.Stmts, func(node ir.Node) error {
		if renders {
			return nil
		}
		switch n := node.(type) {
		case *ir.NodeInst:
			if !isEffectNode(st.pkg, n) {
				renders = true
			}
		case *ir.SlotInst, *ir.ErrorBoundary:
			renders = true
		}
		return nil
	})
	return !renders
}

func (st *inlineCompState) inlineStmts(stmts []ir.Stmt) ([]ir.Stmt, bool, error) {
	return st.inlineStmtsCtx(stmts, reactiveCtx{})
}

// reactiveCtx is what the statements below a control-flow construct are written
// inside: `in` is whether a node here needs reconciling, `repeated` whether the
// position holds one copy of the body or many. A `for` sets `repeated` whatever
// it iterates -- what makes one hoisted var wrong is the copies, and a loop over
// a const has as many as a loop over state.
type reactiveCtx struct {
	in       bool
	repeated bool
	// loops are the view loops enclosing the position, outermost first: what a
	// copy is a copy of, for a target that keys a copy's state by it.
	loops []*ir.For
	// drawn is whether the position is inside a canvas, whose shapes are
	// spliced into its draw routine: a shape built at run time has nowhere to
	// be built there, so one with state is spliced per copy on every target.
	drawn bool
}

// perCopy reports whether an instantiation of c here is built at run time, one
// per copy: every one in a reactive position, and under any `for` one whose
// state is its own -- its vars, or a lifetime it holds, whose handle and key
// one splice would share between the copies -- or a library component's it
// would splice, which nothing builds at run time in its place.
func (rc reactiveCtx) perCopy(pkg *ir.Package, n *ir.NodeInst) bool {
	c := n.Component.In(pkg)
	return rc.in || rc.repeated && c != nil && (ownsState(pkg, n) || holdsLifetime(pkg, c.Stmts) || splicesLibraryState(pkg, c.Stmts) || callsOwnNode(pkg, c))
}

// callsOwnNode reports whether c calls a method through the `#id` of a node it
// renders, a wrapper's among them. Spliced under a `for`, every copy's call
// names the one handle, and the node is each copy's: a query in a tab's
// panel with the sign that asks again beside it, whose state is the query
// wrapper's and none of the panel's own
// (cmd/sngl/testdata/handle_call_in_built_block_runs.txt).
func callsOwnNode(pkg *ir.Package, c *ir.Component) bool {
	handles := map[*ir.Var]bool{}
	ir.WalkView(c.Stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok {
			for _, h := range []*ir.Var{n.Handle, n.Wraps} {
				if h != nil {
					handles[h] = true
				}
			}
		}
		return true
	})
	if len(handles) == 0 {
		return false
	}
	found := false
	_ = ir.Walk(c, func(n ir.Node) error {
		if call, ok := n.(*ir.Call); ok && call.Func.In(pkg) != nil {
			if h, _ := handleReceiver(pkg, call); h != nil && handles[h] {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}

// ownsState reports whether n's component keeps state of its own there. A
// context's var does only where the value n is handed cannot be read twice,
// since a splice reads a rereadable one in its place.
func ownsState(pkg *ir.Package, n *ir.NodeInst) bool {
	if n.Component.In(pkg) == nil {
		return false
	}
	return slices.ContainsFunc(n.Component.In(pkg).Vars, func(v *ir.Var) bool {
		if !v.Provided {
			return true
		}
		val := v.Init
		if a := n.PropArg(v.Name); a != nil {
			val = a.Value
		}
		return !substitutable(pkg, v, val)
	})
}

func (st *inlineCompState) inlineStmtsCtx(stmts []ir.Stmt, rc reactiveCtx) ([]ir.Stmt, bool, error) {
	changed := false
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		repl, ch, err := st.inlineStmtCtx(s, rc)
		if err != nil {
			return nil, false, err
		}
		changed = changed || ch
		out = append(out, repl...)
	}
	return out, changed, nil
}

func (st *inlineCompState) inlineStmtCtx(s ir.Stmt, rc reactiveCtx) ([]ir.Stmt, bool, error) {
	// A root of an activity's spliced body is walked inside that activity: on
	// the round after the splice its node is gone, and only the roots say.
	if a := ir.ActivityOf(s); a != "" && a != st.activity {
		was := st.activity
		st.activity = a
		defer func() { st.activity = was }()
	}
	switch n := s.(type) {
	case *ir.NodeInst:
		// What an activity's node holds is that activity's content.
		was := st.activity
		if comp := n.Component.In(st.pkg); comp != nil && comp.HostClass != nil && comp.HostClass.Kind == "activity" {
			st.activity = comp.HostClass.Name
		}
		childRC := rc
		// A page a target answers itself is mounted and unmounted as its
		// stack moves, which is what a reactive `if` does: what it renders is
		// built per showing, so a component with state there starts again.
		// Lowered by passNavigation, it already is an `if`.
		if n.Component.In(st.pkg) != nil && n.Component.In(st.pkg).Builtin == ir.BuiltinNavPage {
			childRC = reactiveCtx{in: true, repeated: rc.repeated, loops: rc.loops, drawn: rc.drawn}
		} else if n.Record != nil {
			// A target's own primitive standing for a page, which it writes
			// as a document or a route of its own (html): a rendering root,
			// so a loop of pages is not a position its body is repeated in.
			childRC = reactiveCtx{}
		}
		childRC.drawn = childRC.drawn || ir.IsShapeContainer(n)
		ch, chCh, err := st.inlineStmtsCtx(n.Children, childRC)
		if err != nil {
			return nil, false, err
		}
		n.Children = ch
		slotsCh, err := st.inlineSlotContents(n.Slots, childRC)
		if err != nil {
			return nil, false, err
		}
		st.activity = was
		chCh = chCh || slotsCh
		anyHandlerCh := false
		for h := range n.Handlers() {
			hbody, hCh, err := st.inlineStmtsCtx(h.Func().Block, reactiveCtx{})
			if err != nil {
				return nil, false, err
			}
			h.Func().Block = hbody
			anyHandlerCh = anyHandlerCh || hCh
		}
		// A class component (ir.HostClass) is one instance for the process,
		// which the host makes: spliced where it is first rendered, and every
		// other unconditional render of it is that instance, so it is dropped
		// -- a service draws nothing, and its state and funcs are spliced
		// once. Where it would be one per showing -- under a reactive `if`,
		// a `for`, or in a component built at run time -- it is built at run
		// time too, which the platform declines. A second render's #id is the
		// instance's (reachInstance); one handing the instance props, content,
		// handlers, bindings or a ref is declined rather than dropped with
		// them.
		if comp := n.Component.In(st.pkg); st.captureOnly == nil && comp != nil && comp.HostClass != nil {
			// A class in another language than the build's is a class of
			// another target: this one has no host to make it. A service
			// draws nothing, so its render is dropped as the render of a
			// library another platform links is (ir.LibraryProps), unless
			// the program reads it -- through its #id, a binding or a ref --
			// which here would read state nothing holds. An activity holds
			// what it shows, which dropped with it would be a program that
			// silently showed less.
			if st.foreignClass(comp.HostClass) {
				hc := comp.HostClass
				switch {
				case hc.Kind == "activity":
					return nil, false, ir.Decline(st.platform, "%s: component %s is the %s %s %s, a class of another target, which a %s build has no host to make; render it under that target's root", nodePos(n), comp.HostClass.Component, ir.HostClassLanguage(st.pkg, hc), hc.Kind, hc.Name, st.platform)
				case st.handleRead(st.spliceHandle(n)) || n.HasBindings() || n.Ref != nil:
					return nil, false, ir.Decline(st.platform, "%s: component %s is the %s %s %s, a class of another target, which a %s build has no host to make, and the program reads it here; read it only where that target is built", nodePos(n), comp.HostClass.Component, ir.HostClassLanguage(st.pkg, hc), hc.Kind, hc.Name, st.platform)
				}
				return nil, true, nil
			}
			if at := st.pkg.Reached.UnreadClass; at != "" && comp.HostClass.NameProp != "" {
				return nil, false, ir.Decline(st.platform, "%s: %s is the name of a class, which the build reads where the node is written, and this is no constant there; write it out, or name a const that does", at, comp.HostClass.NameProp)
			}
			if rc.in || rc.repeated || st.hoist.comp != nil && st.hoist.comp != st.main {
				if err := st.instantiateRuntime(n); err != nil {
					return nil, false, err
				}
				st.keep[comp] = true
				ir.MarkRuntimeInstance(st.pkg, comp)
				return []ir.Stmt{n}, chCh || anyHandlerCh, nil
			}
			if inst := st.classSpliced[comp]; inst != nil {
				if len(n.Props) > 0 || len(n.Slots) > 0 || len(n.Children) > 0 || n.Ref != nil {
					return nil, false, ir.Decline(st.platform, "%s: component %s is the host class %s, one instance for the process, rendered already; a second render hands it props, content or handlers the one instance would not have: render it once%s", nodePos(n), comp.HostClass.Component, comp.HostClass.Name, nameHint(comp.HostClass))
				}
				if h := st.spliceHandle(n); h != nil {
					st.reachInstance(h, inst)
				}
				return nil, true, nil
			}
		}
		// Skip inlining when this NodeInst sits inside a reactive control-flow
		// construct, or when its target is part of a recursive cycle. Either
		// case will be lowered to a CreateComponent intrinsic call by later
		// passes (passReactivity / passDeclarative).
		//
		// Renders nothing is the exception: no node here to reconcile, and
		// passEffect already reads the enclosing `if` as the bracket's
		// position. Not under a `for` -- the body is spliced once and its state
		// hoisted once, so the copies would share one var.
		if rc.in && !rc.repeated && st.inlinable(n.Component.In(st.pkg)) && st.rendersNothing(n.Component.In(st.pkg)) {
			varStart := len(*st.hoist.vars)
			spliced, err := st.expandCall(n)
			if err != nil {
				return nil, false, err
			}
			if enter := st.restartOnEntry(slices.Clone((*st.hoist.vars)[varStart:]), nil); enter != nil {
				spliced = append([]ir.Stmt{enter}, spliced...)
			}
			return spliced, true, nil
		}
		if st.captureOnly != nil && st.captureOnly[n.Component.In(st.pkg)] && rc.perCopy(st.pkg, n) {
			where := "inside a reactive if or for"
			if !rc.in {
				where = "inside a for and declares state of its own"
			}
			return nil, false, fmt.Errorf("%s: %q reads the state of the body it is declared in and is instantiated %s, where each copy needs state of its own -- capture would hand every copy the one cell the owner holds; lift it to a top-level component and pass what it reads as props", nodePos(n), n.Component.In(st.pkg).Name, where)
		}
		// A target that keeps no state of an instance's own is given the state
		// where the component is written instead, one cell per copy. Its
		// functions too: built at run time, a component is a render function
		// of the Model there, and its functions the Model's, which cannot read
		// the props the render function is handed.
		//
		// What it renders counts as its own: the splice of a stateful callee
		// into a declaration built at run time gives it the callee's state.
		if !st.instanceState && st.captureOnly == nil && n.Component.In(st.pkg) != nil && !st.cycles[n.Component.In(st.pkg)] && st.inlinable(n.Component.In(st.pkg)) && st.keepsState(n.Component.In(st.pkg), map[*ir.Component]bool{}) {
			return st.expandPerCopy(n, rc)
		}
		// Nor does its focus order reach a render function of the Model, so a
		// component rendering a focus stop is spliced too.
		if !st.instanceState && st.captureOnly == nil && n.Component.In(st.pkg) != nil && rc.perCopy(st.pkg, n) && !st.cycles[n.Component.In(st.pkg)] && st.inlinable(n.Component.In(st.pkg)) && rendersFocusStop(st.pkg, n.Component.In(st.pkg), map[*ir.Component]bool{}) {
			return st.expandPerCopy(n, rc)
		}
		// A library declaration with no state of its own is spliced even here:
		// nothing emits a library body as a component built at run time, and
		// with nothing to keep per copy there is no instance to build. It
		// reaches this position only when it could not be substituted earlier
		// -- `ui.window`, whose methods keep passInlinePure off it, composed
		// under a reactive `if` on bubbletea, where the implicit-state wrapper
		// around it was spliced per copy.
		if rc.perCopy(st.pkg, n) && st.captureOnly == nil && n.Component.In(st.pkg) != nil && n.Component.In(st.pkg).PkgPath() != "" && !ownsState(st.pkg, n) && !holdsLifetime(st.pkg, n.Component.In(st.pkg).Stmts) && !st.cycles[n.Component.In(st.pkg)] && st.inlinable(n.Component.In(st.pkg)) {
			spliced, err := st.expandCall(n)
			if err != nil {
				return nil, false, err
			}
			return spliced, true, nil
		}
		// Left to the main walk: a capturing body cannot be the runtime
		// instance this branch elects, and the pre-pass already refused it.
		//
		// A component with state of its own under any `for` is one too, and
		// not only under a reactive one: spliced, its vars are hoisted once and
		// every copy writes the same cell -- a timer's handle overwritten by the
		// second mount, so the first schedule can never be stopped. That a
		// const iterable cannot change says how many copies there are, not
		// that they may share state.
		if rc.drawn && st.captureOnly == nil && n.Component.In(st.pkg) != nil && rc.perCopy(st.pkg, n) && !st.cycles[n.Component.In(st.pkg)] && st.inlinable(n.Component.In(st.pkg)) {
			return st.expandPerCopy(n, rc)
		}
		// A target granting CopyInstances keeps a program's component in a
		// loop's body as an instance per copy, state or none.
		copied := st.copyInstances && redrawnLoop(rc.loops) && copiable(st.pkg, n.Component.In(st.pkg)) && st.inlinable(n.Component.In(st.pkg))
		if st.captureOnly == nil && n.Component.In(st.pkg) != nil && (rc.perCopy(st.pkg, n) || copied || st.cycles[n.Component.In(st.pkg)]) {
			if err := st.instantiateRuntime(n); err != nil {
				return nil, false, err
			}
			st.keep[n.Component.In(st.pkg)] = true
			// The one place that knows: this instantiation is built while the
			// program runs, so the declaration needs a runtime of its own.
			ir.MarkRuntimeInstance(st.pkg, n.Component.In(st.pkg))
			if st.cycles[n.Component.In(st.pkg)] {
				st.markCycleRuntime(n.Component.In(st.pkg))
			}
			return []ir.Stmt{n}, chCh || anyHandlerCh, nil
		}
		if !st.inlinable(n.Component.In(st.pkg)) {
			// The node survives, so the declaration behind it does too: the
			// backend will read that body, and the passes after this one have
			// to have lowered it. Dropping it from pkg.Components here is what
			// left an imported component's canvas un-lowered. Only what the
			// list already carries -- a primitive was never on it, and putting
			// one there would have the package declaring `text` and `button`.
			if st.captureOnly == nil && n.Component.In(st.pkg) != nil && st.onList[n.Component.In(st.pkg)] {
				st.keep[n.Component.In(st.pkg)] = true
			}
			return []ir.Stmt{n}, chCh || anyHandlerCh, nil
		}
		// Its functions are hoisted out of the loops around it, so a prop
		// bound to a loop variable reaches them as a parameter.
		if len(n.Component.In(st.pkg).Funcs) > 0 {
			return st.expandPerCopy(n, rc)
		}
		spliced, err := st.expandCall(n)
		if err != nil {
			return nil, false, err
		}
		return spliced, true, nil
	case *ir.If:
		inner := reactiveCtx{in: rc.in || dependsOnReactiveVar(st.pkg, n.Cond, st.reactive), repeated: rc.repeated, loops: rc.loops, drawn: rc.drawn}
		// A record's content, in its container's loop over the records, is
		// rendered by one iteration of it, so that loop keys none of its
		// copies -- of a stateful card under a `for` in a tab's panel, the
		// cells a test's `c.card[0].size` reads by the card's index alone
		// (cmd/sngl/testdata/tabs_panel_cells_runs.txt).
		withBody := inner
		withBody.loops = ir.BlockLoops(n, &n.Body, rc.loops)
		body, ch1, err := st.inlineStmtsCtx(n.Body, withBody)
		if err != nil {
			return nil, false, err
		}
		els, ch2, err := st.inlineStmtsCtx(n.Else, inner)
		if err != nil {
			return nil, false, err
		}
		n.Body = body
		n.Else = els
		return []ir.Stmt{n}, ch1 || ch2, nil
	case *ir.Match:
		inner := reactiveCtx{in: rc.in || dependsOnReactiveVar(st.pkg, n.Subject, st.reactive), repeated: rc.repeated, loops: rc.loops, drawn: rc.drawn}
		for _, arm := range n.Arms {
			for _, p := range arm.Patterns {
				inner.in = inner.in || dependsOnReactiveVar(st.pkg, p, st.reactive)
			}
		}
		changed := false
		for _, arm := range n.Arms {
			body, ch, err := st.inlineStmtsCtx(arm.Body, inner)
			if err != nil {
				return nil, false, err
			}
			arm.Body = body
			changed = changed || ch
		}
		return []ir.Stmt{n}, changed, nil
	case *ir.For:
		inner := reactiveCtx{in: rc.in || dependsOnReactiveVar(st.pkg, n.Iter, st.reactive), repeated: true, loops: append(slices.Clip(rc.loops), n), drawn: rc.drawn}
		body, ch1, err := st.inlineStmtsCtx(n.Body, inner)
		if err != nil {
			return nil, false, err
		}
		// A schedule per copy is keyed by the copy, like a cell.
		if !st.instanceState && placesTimer(st.pkg, body) {
			loopIndex(n, len(rc.loops))
		}
		els, ch2, err := st.inlineStmtsCtx(n.Else, inner)
		if err != nil {
			return nil, false, err
		}
		n.Body = body
		n.Else = els
		return []ir.Stmt{n}, ch1 || ch2, nil
	case *ir.SlotInst:
		ch, chCh, err := st.inlineStmtsCtx(n.Children, rc)
		if err != nil {
			return nil, false, err
		}
		n.Children = ch
		slotsCh, err := st.inlineSlotContents(n.Slots, rc)
		if err != nil {
			return nil, false, err
		}
		return []ir.Stmt{n}, chCh || slotsCh, nil
	case *ir.ErrorBoundary:
		ch, chCh, err := st.inlineStmtsCtx(n.Children, rc)
		if err != nil {
			return nil, false, err
		}
		n.Children = ch
		hCh := false
		if n.Handler != nil {
			body, b, err := st.inlineStmtsCtx(n.Handler.Block, reactiveCtx{})
			if err != nil {
				return nil, false, err
			}
			n.Handler.Block = body
			hCh = b
		}
		return []ir.Stmt{n}, chCh || hCh, nil
	case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Toggle, *ir.ContextProvider,
		*ir.Break, *ir.Continue:
		// Leaf/imperative stmts — no NodeInsts to inline.
		return []ir.Stmt{s}, false, nil
	default:
		panic(fmt.Sprintf("inlineCompState.inlineStmt: unhandled %T", n))
	}
}

func (st *inlineCompState) inlineSlotContents(slots map[string]*ir.SlotContent, rc reactiveCtx) (bool, error) {
	changed := false
	for _, name := range ir.SlotNames(slots) {
		sc := slots[name]
		if sc == nil {
			continue
		}
		body, ch, err := st.inlineStmtsCtx(sc.Body, rc)
		if err != nil {
			return false, err
		}
		sc.Body = body
		changed = changed || ch
	}
	return changed, nil
}

// walkExprIdents calls visit on every *ir.Ident reachable from e.
func walkExprIdents(e ir.Expr, visit func(*ir.Ident)) {
	if e == nil {
		return
	}
	switch n := e.(type) {
	case *ir.Ident:
		visit(n)
	case *ir.Select:
		walkExprIdents(n.Operand, visit)
	case *ir.Index:
		walkExprIdents(n.Operand, visit)
		walkExprIdents(n.Idx, visit)
	case *ir.Binary:
		walkExprIdents(n.Left, visit)
		walkExprIdents(n.Right, visit)
	case *ir.Unary:
		walkExprIdents(n.Operand, visit)
	case *ir.Ternary:
		walkExprIdents(n.Cond, visit)
		walkExprIdents(n.Then, visit)
		walkExprIdents(n.Else, visit)
	case *ir.MatchExpr:
		walkExprIdents(n.Subject, visit)
		for _, arm := range n.Arms {
			for _, p := range arm.Patterns {
				walkExprIdents(p, visit)
			}
			walkExprIdents(arm.Value, visit)
		}
	case *ir.Conversion:
		walkExprIdents(n.Operand, visit)
	case *ir.CConvert:
		walkExprIdents(n.Operand, visit)
	case *ir.Call:
		if n.Receiver != nil {
			walkExprIdents(n.Receiver, visit)
		}
		for _, a := range n.Args {
			walkExprIdents(a.Value, visit)
		}
	case *ir.ListLit:
		for _, el := range n.Elems {
			walkExprIdents(el, visit)
		}
	case *ir.StructLit:
		for _, f := range n.Fields {
			walkExprIdents(f.Value, visit)
		}
	case *ir.MapLitIR:
		for _, en := range n.Entries {
			walkExprIdents(en.Key, visit)
			walkExprIdents(en.Value, visit)
		}
	case *ir.Spread:
		walkExprIdents(n.Operand, visit)
	}
}

// dependsOnReactiveVar reports whether an expression reads any var
// from the reactive set. Used to identify *ir.If/*ir.For whose body
// must be left as a runtime construct rather than statically inlined.
func dependsOnReactiveVar(pkg *ir.Package, e ir.Expr, reactive map[*ir.Var]bool) bool {
	if e == nil || len(reactive) == 0 {
		return false
	}
	found := false
	walkExprIdents(e, func(id *ir.Ident) {
		if v, ok := id.Sym.In(pkg).(*ir.Var); ok && reactive[v] {
			found = true
		}
	})
	return found
}

func (st *inlineCompState) expandCall(n *ir.NodeInst) ([]ir.Stmt, error) {
	comp := n.Component.In(st.pkg)
	renames := map[ir.Symbol]string{}
	symRenames := map[ir.Symbol]ir.Symbol{}

	hoist := st.hoist
	varStart := len(*hoist.vars)
	provided := providedContextVars(st.pkg, comp, n)
	typeArgs := spliceTypeArgs(st.pkg, comp, n)
	for _, v := range comp.Vars {
		if _, ok := provided[v]; ok {
			continue
		}
		clone := cloneHoistedVar(comp, v, st.names.next(v.Name, "inst"), typeArgs)
		renames[v] = clone.Name
		symRenames[v] = clone
		// The clone is as reactive as the original. st.reactive was computed
		// once, before this pass created any of these, so a `for` iterating an
		// inlined component's own state read as non-reactive -- and the
		// instantiation inside it was inlined too, giving every element of the
		// loop one shared cell for what the component declared per instance.
		if st.reactive[v] {
			st.reactive[clone] = true
		}
		// And it holds what the original held: the points-to result is keyed
		// by declaration, so a clone is a slot nothing has analyzed.
		carryPointsTo(st.pkg, ir.SlotVarKey(v), ir.SlotVarKey(clone))
		*hoist.vars = append(*hoist.vars, clone)
	}
	funcStart := len(*hoist.funcs)
	for _, f := range comp.Funcs {
		clone := spliceCopy(f, typeArgs)
		clone.Lowered.Library = f.Lowered.Library || inLibrary(comp)
		// A #[kt.override] func is a func a Kotlin host class also calls. A
		// build for a target that emits no Kotlin has no host to call it, so
		// the clone is an ordinary func there: the shaker no longer roots it,
		// and it is generated only where the program reaches it.
		if st.language != "" && st.language != "kotlin" {
			clone.KtOverride, clone.KtOverrideSuper = "", ""
		}
		clone.Name = st.names.next(f.Name, "inst")
		if f.Trigger != "" {
			clone.Lowered.CopyOf = f
		}
		// A clone of a node's method this component's body already spliced
		// is the node's method again, in the owner this splice lands in.
		if m, ok := st.methodOf[f]; ok {
			st.recordMethod(m.handle, m.decl, clone, hoist.funcs)
		}
		renames[f] = clone.Name
		symRenames[f] = clone
		// The class an override is a method of: its own component's where that
		// is one, else the activity whose content this instance renders in.
		if clone.KtOverride != "" {
			if comp.HostClass != nil {
				clone.KtOverrideClass = comp.HostClass.Name
			} else if st.activity != "" {
				clone.KtOverrideClass = st.activity
			}
		}
		if !hoist.method {
			dropReceiver(clone)
			st.demoted[clone] = true
		} else {
			rehomeReceiver(st.pkg, clone, hoist.comp)
		}
		carryPointsTo(st.pkg, ir.SlotReturnKey(f), ir.SlotReturnKey(clone))
		*hoist.funcs = append(*hoist.funcs, clone)
		// A wrapper passImplicitState put around a node is reached by the
		// node's handle (Wraps), and a test's trigger of the node's event is
		// a method the wrapper's splice copies.
		for _, h := range []*ir.Var{n.Handle, n.Wraps} {
			if h != nil {
				st.recordMethod(h, f, clone, hoist.funcs)
			}
		}
	}

	// A class component is spliced once, and a second render reaches what
	// this splice made.
	if comp.HostClass != nil && st.captureOnly == nil {
		inst := &classInstance{vars: map[string]*ir.Var{}, funcs: map[*ir.Func]*ir.Func{}, owner: hoist.funcs}
		for _, v := range comp.Vars {
			if c, ok := symRenames[v].(*ir.Var); ok {
				inst.vars[v.Name] = c
			}
		}
		for _, f := range comp.Funcs {
			inst.funcs[f] = symRenames[f].(*ir.Func)
		}
		st.classSpliced[comp] = inst
	}

	// The node a wrapper renders takes the handle the call site's splice gave
	// the wrapper (Wraps): the wrapper is written per call site, and its node
	// is the one the call site's component calls through the handle.
	if inner := wrappedNode(st.pkg, n); inner != nil && inner.Handle != nil && inner.Handle != n.Wraps {
		symRenames[inner.Handle] = n.Wraps
	}
	// Every handle the body declares is the copy's own, as its state is: the
	// checker declares one per body, so every copy shared it, and a read or a
	// call through it in one copy -- gtk4's input asking its own entry for its
	// text, an openapi adapter's `refresh` calling its query's -- could not say
	// which copy's node it meant. A node passImplicitState moved into a
	// wrapper is the body's still, through the wrapper's Wraps. What the call
	// site gave, its own handle carried onto the body, is the call site's. One
	// a component outside reads stays shared, since the reads of it are not in
	// this splice. A test reaches the copy's through the splice's nodes.
	for _, h := range ownNodeHandles(comp) {
		if _, ok := symRenames[h]; ok {
			continue
		}
		if h == n.Handle || h == n.Wraps || st.readAbroad[h] {
			continue
		}
		clone := *h
		symRenames[h] = &clone
		st.handleOrigin[&clone] = st.origin(h)
	}
	// The copy of each var this splice made is the one a read through the
	// call site's handle means (resolveHandleVarReads): `k.count` reads the
	// copy of `count` this instance holds. A wrapper passImplicitState made
	// carries its node's handle as Wraps, and its cells are read by the name
	// of the prop each stands behind.
	if at := st.spliceHandle(n); at != nil {
		record := func(field string, v *ir.Var) {
			if c, ok := symRenames[v].(*ir.Var); ok {
				if st.varAt[at] == nil {
					st.varAt[at] = map[string]*ir.Var{}
				}
				st.varAt[at][field] = c
			}
		}
		for _, v := range comp.Vars {
			record(v.Name, v)
		}
		if inner := wrappedNode(st.pkg, n); inner != nil && inner.Handle != nil {
			for field, cell := range st.handleCells[st.origin(inner.Handle)] {
				record(field, cell)
			}
		}
	}

	// Apply renames to every hoisted block.
	for i := varStart; i < len(*hoist.vars); i++ {
		if (*hoist.vars)[i].Init != nil {
			(*hoist.vars)[i].Init = renameInExpr(st.pkg, (*hoist.vars)[i].Init, renames, symRenames)
		}
	}
	for i := funcStart; i < len(*hoist.funcs); i++ {
		fn := (*hoist.funcs)[i]
		fn.Block = renameIdents(st.pkg, fn.Block, renames, symRenames)
		fn.Reads = renameVarList(fn.Reads, symRenames)
		fn.Writes = renameVarList(fn.Writes, symRenames)
	}
	body := renameIdents(st.pkg, bindLoopIdentities(st.pkg, splicedBody(comp, typeArgs)), renames, symRenames)
	body = st.spliceLifted(body, varStart, funcStart, symRenames)
	repointNodeHandles(body, symRenames)
	st.pointSpliceCalls(comp, symRenames, body, (*hoist.funcs)[funcStart:])

	bindings := map[string]ir.Expr{}
	for p := range comp.ValueProps() {
		// A prop left out with no default is bound to its zero, not left
		// unbound: the parameter's name would stand in the inlined body, and
		// a platform override reading one -- `style` on a `rect(x, y, w, h)`
		// -- emitted an identifier nothing declares.
		if val := n.PropValue(p); val != nil {
			bindings[p.Name] = val
		}
	}
	// Before the props, as passInlinePure names them: a loop over a data slot
	// is still a loop over the slot's prop here.
	pressRecords := NameRecordPresses(st.pkg, body, n)
	body = dropEmptyLoops(st.pkg, substituteParams(st.pkg, body, bindings))

	// Prop refs may appear in the hoisted callee-scope Vars/Funcs too.
	for i := varStart; i < len(*hoist.vars); i++ {
		(*hoist.vars)[i].Init = answerSlotEmptyIn((*hoist.vars)[i].Init, n)
		(*hoist.vars)[i].Init = substituteParamsExpr(st.pkg, (*hoist.vars)[i].Init, bindings)
		(*hoist.vars)[i].Init = substituteVarsExpr(st.pkg, (*hoist.vars)[i].Init, provided)
	}
	taken := callsiteNames(st.pkg, n)
	for i := funcStart; i < len(*hoist.funcs); i++ {
		fn := (*hoist.funcs)[i]
		freshenMethodParams(st.pkg, fn, taken, st.names)
		// A prop is substituted by name, and a method's parameter of the
		// prop's name is the method's: select's trigger takes the `value`
		// it is to choose, and read as the prop it chose the bound one.
		bindings := unshadowed(fn, bindings)
		fn.Block = substituteParams(st.pkg, fn.Block, bindings)
		fn.Reads = withSubstitutedReads(st.pkg, fn.Reads, fn.Block, bindings)
		fn.Block = substituteVars(st.pkg, fn.Block, provided)
		// A method that read only its component's props was pure, and bound
		// to the caller's var it reads state: `picked() => chosen != "" ?
		// chosen : "fig"`, left pure, was folded at the var's first value.
		if fn.Purity == ir.PurityPure && readsVar(st.pkg, fn.Block) {
			fn.Purity = ir.PurityReadonly
		}
	}
	// After the props, as passInlinePure does: a provided value is the
	// caller's expression.
	body = substituteVars(st.pkg, body, provided)
	// The caller's handlers land inside the body's own, so a parameter of the
	// body's sharing a name they read is renamed first (freshenShadowingParams).
	body = freshenShadowingParams(st.pkg, body, taken, st.names)
	pressRecords()
	// Events before slots: an emit in spliced slot content names the caller's
	// event, and would otherwise be matched against the callee's handlers.
	body = substituteEvents(st.pkg, body, n)
	// A method fires the instance's events as the body does -- `open` writing
	// a bound `visible` is an emit of it by now -- so the call site's handlers
	// answer there too. Left as it was, the clone emitted an event nothing
	// declared a handler for.
	for i := funcStart; i < len(*hoist.funcs); i++ {
		(*hoist.funcs)[i].Block = substituteEventsInFunc(st.pkg, (*hoist.funcs)[i], n)
	}
	for _, v := range (*hoist.vars)[varStart:] {
		substituteEventsInInit(st.pkg, v, n)
	}
	body = substituteSlots(st.pkg, body, n)
	body = calleeReadsInContent(st.pkg, body, calleeProps(comp, bindings), renames, symRenames)
	// A library body -- a builtin node this target composes, and the
	// override it renders -- was written in the library, and a diagnostic
	// about what it became belongs where the program wrote the node.
	if comp.PkgPath() != "" {
		ir.AttachNodeSite(body, n)
	}
	// An override's body renders the node the id names, as passInlinePure
	// splices one; an override reading a context is spliced here instead. So
	// does a library component's whose handle something reads: fyne's own
	// Select, rendered by a select override this pass splices, is the widget
	// a trigger's `sel.setSelected(…)` names, and left on the Select the id
	// named a field nothing built. One nothing reads stays where it was, and
	// so does one with methods of its own: its handle is the instance a call
	// of one is made on (an openapi adapter's `query.refresh()`).
	override := comp.PkgPath() != "" && comp.SpecializedFor != ""
	// And one a test fires an event on, which a target that enters an event
	// at the node carrying the id finds nowhere else: a table's `reachEnd` is
	// its list's scroll's, two splices down, and android scrolls the node its
	// tag names.
	carry := override || (comp.PkgPath() != "" && len(comp.Funcs) == 0 && (st.handleRead(n.Handle) || st.triggered(n.ID)))
	// A placed program's instance with methods of its own is spliced with
	// its methods hoisted and no node of its own, so a test reading it by
	// its `#id` -- `c.always != null` -- reads the node it renders, which
	// carries the id: placement holds a node by its id alone. Only one
	// rendering a single node, which the id can name, and not one the
	// program reads, whose handle is the instance its methods are called on.
	carry = carry || st.placed && comp.PkgPath() == "" && ownMethods(comp) > 0 && singleNode(body) && !st.handleRead(n.Handle)
	if carry && n.ID != "" {
		var methods []any
		for _, fn := range (*hoist.funcs)[funcStart:] {
			methods = append(methods, fn)
		}
		if was, ok := ir.AttachNodeIDFrom(body, n.ID, n.Handle, methods...); ok && was != "" && was != n.ID {
			followTestNodeID(st.pkg, was, n.ID)
		}
	}
	instances := n.Instances
	if n.ID != "" && !override {
		instances = append(slices.Clip(instances), n.ID)
	}
	// An activity's roots say whose they are, which a later round's walk and
	// the codegen read (ir.ActivityOf): the node is gone once spliced.
	if hc := comp.HostClass; hc != nil && hc.Kind == "activity" {
		instances = append(slices.Clip(instances), ir.ActivityRoot(hc.Name))
	}
	if len(instances) > 0 {
		for _, s := range body {
			if root := ir.InstancesOf(s); root != nil {
				*root = append(slices.Clone(instances), *root...)
			}
		}
	}
	// A node an enclosing splice handed its id to -- an override's root,
	// carrying the call site's `#pick` -- is that instance's, and a second
	// record of the handle read as the program rendering it twice.
	if (n.ID != "" || st.reach.takes(comp)) && !st.carried[n] {
		st.recordInstance(n, symRenames, body)
		if n.Handle != nil {
			_ = ir.Walk(body, func(x ir.Node) error {
				if ni, ok := x.(*ir.NodeInst); ok && ni.Handle == n.Handle {
					if st.carried == nil {
						st.carried = map[*ir.NodeInst]bool{}
					}
					st.carried[ni] = true
				}
				return nil
			})
		}
	}

	return body, nil
}

// readsVar reports whether block reads a var that is not const.
func readsVar(pkg *ir.Package, block []ir.Stmt) bool {
	found := false
	_ = ir.Walk(block, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			if v, ok := id.Sym.In(pkg).(*ir.Var); ok && !v.IsConst {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}

// spliceLifted gives a splice its own copy of every function passLambda
// lifted out of the component that captures state the splice renamed. A
// lifted function is the package's, so every splice of the component shared
// one, and its captures (ir.Package.LiftedCaptures) named the component's
// declarations rather than the splice's: a handler's write of `language` was
// a write of no var the program held, and passReactivity injected no update
// after it (cmd/sngl/testdata/record_handler_prop_runs.txt on C). The copy's
// captures name the splice's vars, and a lifted function another one's body
// makes a closure of is copied with it.
func (st *inlineCompState) spliceLifted(body []ir.Stmt, varStart, funcStart int, symRenames map[ir.Symbol]ir.Symbol) []ir.Stmt {
	if len(st.pkg.LiftedCaptures) == 0 {
		return body
	}
	copies := map[*ir.Func]*ir.Func{}
	var copyOf func(f *ir.Func) *ir.Func
	var repoint func(stmts []ir.Stmt) []ir.Stmt
	// needs is whether f, or a lifted function its body makes a closure of,
	// captures a renamed declaration.
	needs := map[*ir.Func]bool{}
	var needsCopy func(f *ir.Func) bool
	needsCopy = func(f *ir.Func) bool {
		if v, ok := needs[f]; ok {
			return v
		}
		needs[f] = false
		caps, lifted := st.pkg.LiftedCaptures[f]
		if !lifted {
			return false
		}
		found := false
		for sym := range caps {
			if _, ok := symRenames[sym]; ok {
				found = true
			}
		}
		// A function of the component's it calls is the splice's copy too,
		// which reads the splice's props: `all.filter(func(f) => f !=
		// picked())` called the component's own `picked`, whose prop read
		// the build folded to the prop's default.
		for _, s := range f.Block {
			_ = ir.Walk(s, func(n ir.Node) error {
				switch x := n.(type) {
				case *ir.Closure:
					if x.Func.In(st.pkg) != nil && needsCopy(x.Func.In(st.pkg)) {
						found = true
					}
				case *ir.Call:
					if _, ok := symRenames[x.Func.In(st.pkg)]; ok && x.Func.In(st.pkg) != nil {
						found = true
					}
				}
				return nil
			})
		}
		needs[f] = found
		return found
	}
	copyOf = func(f *ir.Func) *ir.Func {
		if c, ok := copies[f]; ok {
			return c
		}
		c := cloneFuncShallow(f)
		c.Name = st.names.next(f.Name, "inst")
		copies[f] = c
		params := map[ir.Symbol]ir.Symbol{}
		c.Params = make([]*ir.Param, len(f.Params))
		for i, p := range f.Params {
			cp := *p
			c.Params[i] = &cp
			params[p] = &cp
		}
		maps.Copy(params, symRenames)
		c.Block = repoint(renameIdents(st.pkg, deepCloneStmts(f.Block), nil, params))
		caps := map[ir.Symbol]string{}
		for sym, name := range st.pkg.LiftedCaptures[f] {
			if to, ok := symRenames[sym]; ok {
				sym = to
			}
			caps[sym] = name
		}
		st.pkg.LiftedCaptures[c] = caps
		st.pkg.Funcs = append(st.pkg.Funcs, c)
		return c
	}
	w := newExprWalker(func(e ir.Expr) ir.Expr {
		if c, ok := e.(*ir.Closure); ok && c.Func.In(st.pkg) != nil && needsCopy(c.Func.In(st.pkg)) {
			c.Func = ir.RefTo(copyOf(c.Func.In(st.pkg)))
		}
		return e
	})
	repoint = w.stmts
	for _, v := range (*st.hoist.vars)[varStart:] {
		if v.Init != nil {
			v.Init = w.expr(v.Init)
		}
	}
	for _, fn := range (*st.hoist.funcs)[funcStart:] {
		fn.Block = repoint(fn.Block)
	}
	return repoint(body)
}

// calleeReadsInContent is body, the callee's spliced around the call site's
// slot content, with the content's reads of the callee bound as the body's
// were. The content is the caller's, but the context lowering handed it the
// value of a provider the callee wraps the slot in as the callee wrote it
// (collectSlotEnv): `picked`, a var the splice renamed `picked__inst0`, or
// `level`, a prop it bound to the call site's argument. Both by symbol, so the
// caller's own names stand, a prop of the caller's named like the callee's
// included.
// handleMethod is a method of the node a handle names.
type handleMethod struct {
	handle *ir.Var
	decl   *ir.Func
}

// recordMethod notes clone as a copy of the method decl of the node handle
// names, hoisted onto owner's funcs.
func (st *inlineCompState) recordMethod(handle *ir.Var, decl, clone *ir.Func, owner *[]*ir.Func) {
	if st.methods[handle] == nil {
		st.methods[handle] = map[*ir.Func][]*ir.Func{}
	}
	st.methods[handle][decl] = append(st.methods[handle][decl], clone)
	st.methodOwner[clone] = owner
	st.methodOf[clone] = handleMethod{handle: handle, decl: decl}
}

// pointSpliceCalls points each call this splice copied through a handle at the
// copy it made of the method that call means, where comp's body already
// spliced the node and holds the clone of its method among its own: the
// splice's own copy is the one it means, wherever else comp is spliced.
// Left to repointHandleCalls, two splices of one component onto one owner
// held two such copies and neither call could say which.
func (st *inlineCompState) pointSpliceCalls(comp *ir.Component, symRenames map[ir.Symbol]ir.Symbol, body []ir.Stmt, funcs []*ir.Func) {
	copies := map[handleMethod]*ir.Func{}
	for _, f := range comp.Funcs {
		if m, ok := st.methodOf[f]; ok {
			if c, ok := symRenames[f].(*ir.Func); ok {
				copies[m] = c
			}
		}
	}
	if len(copies) == 0 {
		return
	}
	point := func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			call, ok := n.(*ir.Call)
			if !ok || call.Func.In(st.pkg) == nil {
				return nil
			}
			h, asArg := handleReceiver(st.pkg, call)
			if h == nil {
				return nil
			}
			if c, ok := copies[handleMethod{handle: h, decl: call.Func.In(st.pkg)}]; ok {
				pointCallAt(call, c, asArg)
			}
			return nil
		})
	}
	point(body)
	for _, f := range funcs {
		point(f)
	}
}

// ownNodeHandles is every handle a `#id` in comp's own body declares, the
// nodes its children slots hold included; a caller's slot content is not
// spliced in yet, so none of the caller's is among them.
func ownNodeHandles(comp *ir.Component) []*ir.Var {
	var out []*ir.Var
	seen := map[*ir.Var]bool{}
	_ = ir.Walk(comp.Stmts, func(node ir.Node) error {
		n, ok := node.(*ir.NodeInst)
		if !ok {
			return nil
		}
		for _, h := range []*ir.Var{n.Handle, n.Wraps} {
			if h != nil && !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
		return nil
	})
	return out
}

// handlesReadAbroad is every handle read somewhere other than the component
// whose body declares it: by the package, or by another component.
func handlesReadAbroad(pkg *ir.Package) map[*ir.Var]bool {
	out := map[*ir.Var]bool{}
	reads := func(root any, own map[*ir.Var]bool) {
		_ = ir.WalkExprs(root, func(e ir.Expr) error {
			if id, ok := e.(*ir.Ident); ok {
				if v, ok := id.Sym.In(pkg).(*ir.Var); ok && v.NodeHandle && !own[v] {
					out[v] = true
				}
			}
			return nil
		})
	}
	// A component's methods are the package's funcs too, and read as its.
	methods := map[*ir.Func]bool{}
	for _, c := range pkg.Components {
		for _, f := range c.Funcs {
			methods[f] = true
		}
	}
	reads(pkg.Body, nil)
	for _, f := range pkg.Funcs {
		if !methods[f] {
			reads(f, nil)
		}
	}
	for _, c := range pkg.Components {
		own := map[*ir.Var]bool{}
		for _, h := range ownNodeHandles(c) {
			own[h] = true
		}
		reads(c, own)
	}
	return out
}

// repointNodeHandles points each node of a spliced body at the copy of its
// handle symRenames made, as renameIdents points the reads of it.
func repointNodeHandles(body []ir.Stmt, symRenames map[ir.Symbol]ir.Symbol) {
	_ = ir.Walk(body, func(node ir.Node) error {
		if n, ok := node.(*ir.NodeInst); ok {
			if h, ok := symRenames[n.Handle].(*ir.Var); ok && n.Handle != nil {
				n.Handle = h
			}
			if h, ok := symRenames[n.Wraps].(*ir.Var); ok && n.Wraps != nil {
				n.Wraps = h
			}
		}
		return nil
	})
}

func calleeReadsInContent(pkg *ir.Package, body []ir.Stmt, props map[ir.Symbol]ir.Expr, renames map[ir.Symbol]string, symRenames map[ir.Symbol]ir.Symbol) []ir.Stmt {
	body = renameIdents(pkg, body, renames, symRenames)
	if len(props) == 0 {
		return body
	}
	return newExprWalker(func(e ir.Expr) ir.Expr {
		if id, ok := e.(*ir.Ident); ok && id.Sym.In(pkg) != nil {
			if v, ok := props[id.Sym.In(pkg)]; ok {
				return deepCloneExpr(v)
			}
		}
		return e
	}).stmts(body)
}

// calleeProps is what bindings binds each of comp's props to, keyed by the
// param the prop is read by.
func calleeProps(comp *ir.Component, bindings map[string]ir.Expr) map[ir.Symbol]ir.Expr {
	props := map[ir.Symbol]ir.Expr{}
	for p := range comp.ValueProps() {
		if v, ok := bindings[p.Name]; ok && p.Sym != nil {
			props[p.Sym] = v
		}
	}
	return props
}

// carryPointsTo copies one slot's candidates and color onto a second key, for
// a declaration a pass has cloned. A key with nothing recorded is left absent,
// so "no candidates" and "not a funcvar slot" stay distinguishable.
func carryPointsTo(pkg *ir.Package, from, to ir.PointsToKey) {
	if pkg == nil || pkg.PointsTo == nil {
		return
	}
	if cands, ok := pkg.PointsTo.Sites[from]; ok {
		pkg.PointsTo.Sites[to] = append([]*ir.Func{}, cands...)
	}
	if col, ok := pkg.PointsTo.SlotColor[from]; ok {
		pkg.PointsTo.SlotColor[to] = col
	}
}

func cloneVarShallow(v *ir.Var) *ir.Var {
	c := *v
	return &c
}

// spliceTypeArgs is what n's call site bound comp's type parameters to, where
// comp is the declaration n names; nil otherwise. A generic component's body
// is spliced at those types: what it declares names them, and left naming T,
// a backend that copies generics per instantiation erased it.
func spliceTypeArgs(pkg *ir.Package, comp *ir.Component, n *ir.NodeInst) map[string]*ir.Type {
	if n == nil || n.Component.In(pkg) != comp {
		return nil
	}
	return ir.ComponentBindings(n)
}

// splicedBody is a fresh copy of comp's body at typeArgs.
func splicedBody(comp *ir.Component, typeArgs map[string]*ir.Type) []ir.Stmt {
	return deepCloneStmts(ir.InstantiateStmts(comp.Stmts, typeArgs))
}

func inLibrary(comp *ir.Component) bool { return strings.HasPrefix(comp.PkgPath(), "sngl:") }

// cloneHoistedVar is a copy of a component's var to hoist onto the owner
// splicing it, named name, at typeArgs.
func cloneHoistedVar(comp *ir.Component, v *ir.Var, name string, typeArgs map[string]*ir.Type) *ir.Var {
	clone := cloneVarShallow(v)
	clone.Name = name
	clone.Library = v.Library || inLibrary(comp)
	clone.Init = deepCloneExpr(v.Init)
	if typeArgs != nil {
		clone.Type = v.Type.Substitute(typeArgs)
		if clone.Init != nil {
			clone.Init = ir.SubstituteExprTypes(clone.Init, typeArgs)
		}
	}
	return clone
}

// renameVarList is vs with each var its clone renames, in a list of its own:
// the clone shares the original's slice.
// withSubstitutedReads is reads plus the vars the props' values bring into
// block: a method reading its component's prop reads, once spliced, whatever
// the call site handed the prop -- the caller's `var chosen` behind
// `rest()`'s `chosen` -- and the reactivity pass learns what a call reads
// from Func.Reads, so a slot over `rest()` re-rendered on nothing the caller
// wrote (cmd/sngl/testdata/slot_method_reads_prop_runs.txt).
func withSubstitutedReads(pkg *ir.Package, reads []*ir.Var, block []ir.Stmt, bindings map[string]ir.Expr) []*ir.Var {
	brought := map[*ir.Var]bool{}
	for _, val := range bindings {
		_ = ir.WalkExprs(val, func(e ir.Expr) error {
			if id, ok := e.(*ir.Ident); ok {
				if v, ok := id.Sym.In(pkg).(*ir.Var); ok && !v.NodeHandle {
					brought[v] = true
				}
			}
			return nil
		})
	}
	if len(brought) == 0 {
		return reads
	}
	_ = ir.WalkExprs(block, func(e ir.Expr) error {
		id, ok := e.(*ir.Ident)
		if !ok {
			return nil
		}
		if v, ok := id.Sym.In(pkg).(*ir.Var); ok && brought[v] && !slices.Contains(reads, v) {
			reads = append(slices.Clip(reads), v)
		}
		return nil
	})
	return reads
}

func renameVarList(vs []*ir.Var, symRenames map[ir.Symbol]ir.Symbol) []*ir.Var {
	if len(vs) == 0 {
		return vs
	}
	out := make([]*ir.Var, len(vs))
	for i, v := range vs {
		out[i] = v
		if r, ok := symRenames[v].(*ir.Var); ok {
			out[i] = r
		}
	}
	return out
}

func cloneFuncShallow(f *ir.Func) *ir.Func {
	c := *f
	c.Block = nil
	return &c
}

// clearDemotedReceivers drops the receiver at every call site that names a func
// dropReceiver made receiverless.
//
// Once the whole pass has run, rather than as each call is spliced: a call
// reaches its callee through ir.Call.Func, which renameIdents repoints, so the
// site that needs fixing may be in a body inlined after the declaration was.
//
// passNoImplicitRecv has made most calls' receiver their first argument, which
// goes too: what a component's caller writes in its slot calls the component's
// own method through its #id, `card #c { button(@click { c.open() }) }`, and
// the splice points that call at the clone as it does the component's own.
func clearDemotedReceivers(pkg *ir.Package, demoted map[*ir.Func]bool) {
	if len(demoted) == 0 {
		return
	}
	drop := func(n ir.Node) error {
		if call, ok := n.(*ir.Call); ok && demoted[call.Func.In(pkg)] {
			call.Receiver = nil
			if len(call.Args) == len(call.Func.In(pkg).Params)+1 {
				call.Args = call.Args[1:]
			}
		}
		return nil
	}
	_ = ir.Walk(pkg, drop)
	// A closure's function is a reference the walk does not follow: a handler
	// under a boundary calling `submit()`.
	for _, fn := range closureFuncs(pkg, pkg) {
		_ = ir.Walk(fn, drop)
	}
}

// expandPerCopy splices a component with state of its own where it is written,
// and under a `for` gives each of its vars a cell per copy (perCopyCells).
func (st *inlineCompState) expandPerCopy(n *ir.NodeInst, rc reactiveCtx) ([]ir.Stmt, bool, error) {
	varStart, funcStart := len(*st.hoist.vars), len(*st.hoist.funcs)
	body, err := st.expandCall(n)
	if err != nil {
		return body, true, err
	}
	vars := slices.Clone((*st.hoist.vars)[varStart:])
	inits := map[*ir.Var]ir.Expr{}
	for _, v := range vars {
		inits[v] = v.Init
	}
	var enter *ir.NodeInst
	if rc.in {
		if enter = st.restartOnEntry(vars, rc.loops); enter != nil {
			body = append([]ir.Stmt{enter}, body...)
		}
	}
	if len(rc.loops) == 0 {
		return body, true, nil
	}
	funcs := slices.Clone((*st.hoist.funcs)[funcStart:])
	if st.effect == nil {
		st.effect = effectComponent(st.pkg)
	}
	rec := &loopRecorders{effect: st.effect, pkg: st.pkg, name: func(base string) string { return st.names.next(base, "inst") }}
	body, err = perCopyCells(st.pkg, nodePos(n), body, vars, funcs, rc.loops, rec)
	if err == nil {
		for v, init := range rec.inits {
			st.copyCells[v] = copyCell{init: init, start: inits[v], loops: slices.Clone(rc.loops)}
		}
		if enter == nil && rc.in && len(rec.vars) > 0 && Keyed(rc.loops) {
			enter = &ir.NodeInst{Name: "effect", Component: ir.RefTo(st.effect), Enter: true, Props: []ir.Arg{{Name: ir.EffectOn, Value: CopyIdentity(rc.loops)}}}
			body = append([]ir.Stmt{enter}, body...)
		}
		if enter != nil {
			enter.CopyCells = slices.Concat(vars, rec.vars)
		}
	}
	*st.hoist.vars = append(*st.hoist.vars, rec.vars...)
	return body, true, err
}

// restartOnEntry is an Enter effect giving each of vars its initializer each
// time the instance's position is taken, where the instance stands: spliced,
// its vars are the owner's, and would keep what the last showing left them,
// where a target building the instance there starts it afresh. Each is
// declared from its type's zero instead, since the first entry initializes
// it, and an initializer run twice makes an owned value twice. Under loops
// the effect is keyed by the copy, which the cells already are. A platform
// bracketing lifetimes itself keeps it as a bracket of its own, ahead of the
// instance's, since it never runs the settle passEffect would lower it into.
func (st *inlineCompState) restartOnEntry(vars []*ir.Var, loops []*ir.For) *ir.NodeInst {
	var block []ir.Stmt
	for _, v := range vars {
		if v.IsConst || v.NodeHandle {
			continue
		}
		zero, init := ir.ZeroExpr(v.Type), v.Init
		if init == nil {
			init = zero
		}
		if init == nil {
			continue
		}
		block = append(block, &ir.Assign{Target: &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v)}, Op: ast.AssignSet, Value: deepCloneExpr(init)})
		if zero != nil {
			v.Init = zero
		}
	}
	if len(block) == 0 {
		return nil
	}
	if st.effect == nil {
		st.effect = effectComponent(st.pkg)
	}
	n := &ir.NodeInst{Name: "effect", Component: ir.RefTo(st.effect), Enter: true, Props: []ir.Arg{
		ir.Handle(ir.EffectMount, &ir.Func{Pkg: st.pkg, Block: block}),
	}}
	if len(loops) > 0 {
		n.Props = append(n.Props, ir.Arg{Name: ir.EffectOn, Value: CopyIdentity(loops)})
	}
	return n
}

// keepsState reports whether c, or a component it renders that would be
// spliced into it, declares a var or a function or holds a lifetime.
func (st *inlineCompState) keepsState(c *ir.Component, seen map[*ir.Component]bool) bool {
	if seen[c] {
		return false
	}
	seen[c] = true
	if len(c.Vars) > 0 || len(c.Funcs) > 0 || holdsLifetime(st.pkg, c.Stmts) {
		return true
	}
	return places(c.Stmts, func(n *ir.NodeInst) bool {
		return n.Component.In(st.pkg) != nil && !st.cycles[n.Component.In(st.pkg)] && st.inlinable(n.Component.In(st.pkg)) && st.keepsState(n.Component.In(st.pkg), seen)
	})
}

// rendersFocusStop reports whether c's body, or a component it renders, holds
// a focusable node.
func rendersFocusStop(pkg *ir.Package, c *ir.Component, seen map[*ir.Component]bool) bool {
	if seen[c] {
		return false
	}
	seen[c] = true
	if hasFocusableNodes(pkg, c.Stmts) {
		return true
	}
	found := false
	ir.WalkView(c.Stmts, func(s ir.Stmt) bool {
		if inst, ok := s.(*ir.NodeInst); ok && inst.Component.In(pkg) != nil && !found && rendersFocusStop(pkg, inst.Component.In(pkg), seen) {
			found = true
		}
		return !found
	})
	return found
}

// triggered reports whether a test fires an event on the node of this id.
func (st *inlineCompState) triggered(id string) bool {
	if st.triggeredIDs == nil {
		st.triggeredIDs = ir.TriggeredIDs(st.pkg)
	}
	return st.triggeredIDs[id]
}

// singleNode reports whether body renders one node and nothing else.
func singleNode(body []ir.Stmt) bool {
	n := 0
	for _, s := range body {
		switch s.(type) {
		case *ir.NodeInst:
			n++
		case *ir.LocalVar, *ir.CallStmt:
		default:
			return false
		}
	}
	return n == 1
}

// handleRead reports whether an identifier in the package reads h.
func (st *inlineCompState) handleRead(h *ir.Var) bool {
	if h == nil {
		return false
	}
	if st.readHandles == nil {
		st.readHandles = map[*ir.Var]bool{}
		_ = ir.Walk(st.pkg, func(n ir.Node) error {
			if id, ok := n.(*ir.Ident); ok {
				if v, ok := id.Sym.In(st.pkg).(*ir.Var); ok && v.NodeHandle {
					st.readHandles[v] = true
				}
			}
			return nil
		})
	}
	return st.readHandles[h]
}

// origin is the handle h was cloned from as the program wrote it, h itself
// where no splice cloned it.
func (st *inlineCompState) origin(h *ir.Var) *ir.Var {
	for {
		o, ok := st.handleOrigin[h]
		if !ok {
			return h
		}
		h = o
	}
}

// spliceHandle is the handle a read of n's instance is written through: the
// call site's, or the one a wrapper carries for the node inside it.
func (st *inlineCompState) spliceHandle(n *ir.NodeInst) *ir.Var {
	if n.Wraps != nil {
		return n.Wraps
	}
	return n.Handle
}

// refuseBuiltInstanceReads declines a view that shows a var of an instance
// built at run time beside it: nothing redraws the view when the instance
// writes the var, and a view lifted into a component of its own has no name
// for the instance. A handler runs when it is asked to, so it may read one.
func refuseBuiltInstanceReads(pkg *ir.Package, platform string) error {
	built := map[ir.Symbol]*ir.Component{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok && inst.Handle != nil {
			if c := inst.Component.In(pkg); c != nil && len(c.Stmts) > 0 {
				built[inst.Handle] = c
			}
		}
		return nil
	})
	if len(built) == 0 {
		return nil
	}
	var bad error
	check := func(e ir.Expr) {
		_ = ir.Walk(e, func(n ir.Node) error {
			sel, ok := n.(*ir.Select)
			if _, lambda := n.(*ir.Lambda); lambda {
				return ir.SkipDir
			}
			if !ok || bad != nil {
				return nil
			}
			id, ok := sel.Operand.(*ir.Ident)
			if !ok {
				return nil
			}
			h := id.Sym.In(pkg)
			c := built[h]
			if c == nil || !slices.ContainsFunc(c.Vars, func(v *ir.Var) bool { return v.Name == sel.Field && !v.IsConst }) {
				return nil
			}
			name := h.(*ir.Var).WrittenName()
			bad = ir.Decline(platform, "%s: `#%s` is built at run time here, so a view beside it cannot follow its `%s`; hold `%s` where both can read it and pass it to `#%s`", exprPos(sel), name, sel.Field, sel.Field, name)
			return nil
		})
	}
	view := func(body []ir.Stmt) {
		ir.WalkView(body, func(s ir.Stmt) bool {
			if n, ok := s.(*ir.NodeInst); ok {
				for _, p := range n.Props {
					check(p.Value)
				}
			} else {
				for _, e := range stmtOwnExprs(s) {
					check(e)
				}
			}
			return bad == nil
		})
	}
	for _, c := range pkg.Components {
		view(c.Stmts)
	}
	view(pkg.Body)
	return bad
}

// resolveHandleVarReads answers each read of an instance's var through the
// handle of the node that renders it -- `k.count`, or `box.value` for an
// unbound two-way prop's cell -- with the copy the splice of that node made.
// Each copy of a body has a handle of its own, so a read in each says which
// copy it means. A cell no splice answered is in a component built at run
// time, which keeps it as its own.
func (st *inlineCompState) resolveHandleVarReads() error {
	if len(st.varAt) == 0 && len(st.handleCells) == 0 {
		return nil
	}
	var bad error
	aliases := map[*ir.Var]*ir.Var{}
	err := ir.Rewrite(st.pkg, func(n ir.Node) (ir.Node, error) {
		sel, ok := n.(*ir.Select)
		if !ok {
			return n, nil
		}
		id, ok := sel.Operand.(*ir.Ident)
		if !ok {
			return n, nil
		}
		h, ok := id.Sym.In(st.pkg).(*ir.Var)
		if !ok || !h.NodeHandle {
			return n, nil
		}
		if c := st.varAt[h][sel.Field]; c != nil {
			if _, perCopy := st.copyCells[c]; perCopy {
				if aliases[c] == nil {
					alias := *c
					aliases[c] = &alias
				}
				c = aliases[c]
			}
			return &ir.Ident{Name: c.Name, Type: sel.Type, Sym: ir.SymRef(c), AST: identAt(sel)}, ir.SkipDir
		}
		if st.handleCells[st.origin(h)][sel.Field] != nil && bad == nil {
			bad = ir.Decline(st.platform, "%s: `#%s` is built at run time here, so a read of its unbound :%s cannot reach it; bind :%s to a var and read that", exprPos(sel), h.WrittenName(), sel.Field, sel.Field)
		}
		return n, nil
	})
	if err != nil {
		return err
	}
	if err := st.keyAliasesByCopy(aliases); err != nil {
		return err
	}
	return bad
}

// copyCell is what a cell per copy starts at, and the loops around the splice
// it was made for: init reads the splice's other vars through their cells,
// start as the initializer was written.
type copyCell struct {
	init, start ir.Expr
	loops       []*ir.For
}

// keyAliasesByCopy points each use of an alias at its var's cell for the copy
// the use stands in. The uses a splice wrote already go through the cell, so
// an alias is what tells one written through a handle apart from them.
func (st *inlineCompState) keyAliasesByCopy(aliases map[*ir.Var]*ir.Var) error {
	if len(aliases) == 0 {
		return nil
	}
	at := map[int]map[*ir.Var]ir.Expr{}
	cellOf := map[*ir.Var]*ir.Var{}
	for c, alias := range aliases {
		cell := st.copyCells[c]
		depth := len(cell.loops)
		if at[depth] == nil {
			at[depth] = map[*ir.Var]ir.Expr{}
		}
		at[depth][alias] = cell.init
		cellOf[alias] = c
	}
	temps, seen := new(int), map[string]bool{}
	var visit func(root any, loops []*ir.For)
	visit = func(root any, loops []*ir.For) {
		_ = ir.Walk(root, func(n ir.Node) error {
			fs, ok := n.(*ir.For)
			if !ok {
				return nil
			}
			inside := append(slices.Clone(loops), fs)
			if cells := at[len(inside)]; cells != nil {
				fs.Body = rewriteCells(st.pkg, fs.Body, cells, nil, temps, func() ir.Expr { return CopyIdentity(inside) })
				uniqueCellTemps(st.pkg, fs.Body, seen)
			}
			visit(fs.Body, inside)
			visit(fs.Else, loops)
			return ir.SkipDir
		})
	}
	visit(st.pkg, nil)
	return ir.WalkExprs(st.pkg, func(e ir.Expr) error {
		id, ok := e.(*ir.Ident)
		if !ok {
			return nil
		}
		alias, _ := id.Sym.In(st.pkg).(*ir.Var)
		c := cellOf[alias]
		if c == nil {
			return nil
		}
		if id.Type != alias.Type {
			return ir.Decline(st.platform, "%s: `%s` is kept per copy of the loop around it, and this read stands outside that loop", exprPos(id), c.WrittenName())
		}
		id.Sym = ir.SymRef(c)
		return nil
	})
}

// identAt is an ident positioned where sel's operand was written.
func identAt(sel *ir.Select) *ast.IdentExpr {
	if sel.AST == nil {
		return nil
	}
	at := &ast.IdentExpr{Pos: sel.AST.Pos, Name: sel.AST.Field}
	if sel.AST.Operand != nil {
		if p := sel.AST.Operand.ExprPos(); p != nil && p.IsValid() {
			at.Pos = *p
		}
	}
	return at
}

// redrawnLoop reports whether one of loops, outermost first, iterates something
// that can change. Copies over constants alone are built once, so an instance
// per copy would keep nothing a splice does not.
func redrawnLoop(loops []*ir.For) bool {
	values := map[ir.Symbol]bool{}
	for _, l := range loops {
		if l.Iter == nil || !ir.ReadsAlikeBut(l.Iter, values) {
			return true
		}
		for _, v := range []*ir.LoopVar{l.KeySym, l.ValueSym} {
			if v != nil {
				values[v] = true
			}
		}
	}
	return false
}

// copiable reports whether a target granting CopyInstances builds c per copy
// of a loop's body rather than splicing it: one of the program's that keeps
// nothing -- no vars, functions, lifetimes or type parameters -- raises
// nothing, which an instance answers only at boundaries it writes itself, and
// renders only library nodes and components copiable themselves. A component
// rendering one that keeps something is spliced, as before, so that one is
// built per copy where the loop is.
func copiable(pkg *ir.Package, c *ir.Component) bool {
	return copiableIn(pkg, c, map[*ir.Component]bool{})
}

func copiableIn(pkg *ir.Package, c *ir.Component, seen map[*ir.Component]bool) bool {
	if c == nil || c.PkgPath() != "" {
		return false
	}
	if seen[c] {
		return true
	}
	seen[c] = true
	if len(c.Vars) > 0 || len(c.Funcs) > 0 || len(c.TypeParams) > 0 || holdsLifetime(pkg, c.Stmts) {
		return false
	}
	ok := true
	_ = ir.Walk(c.Stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			if comp := x.Component.In(pkg); comp != nil && comp.PkgPath() == "" && !copiableIn(pkg, comp, seen) {
				ok = false
			}
		case *ir.Call:
			if x.ErrorMode == ir.ErrorPropagateNative {
				ok = false
			}
		}
		if !ok {
			return ir.SkipAll
		}
		return nil
	})
	return ok
}
