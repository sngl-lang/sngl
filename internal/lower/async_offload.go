package lower

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// AsyncStartIntrinsic is sngl:async's `start`: it calls its argument, a
// no-argument closure, and does not wait for it. The closure runs where it is
// started up to its first wait, as an event handler does, so what follows a
// wait is split as a handler's is and passAsyncStart leaves a plain call.
//
// AsyncSpawnIntrinsic runs its first argument, a no-argument closure, off the
// thread that called it. The host language answers it -- in Go a
// `go func(){…}()`. The rest are the ids of the lifetimes it runs for
// (offloadState.lives).
//
// AsyncDoIntrinsic runs its one argument back on the thread the target
// draws on. The *platform* answers that one, because there is no such thread
// in general and no two toolkits reach theirs the same way: fyne queues onto
// the driver, gtk4 onto a GLib idle tick, and Bubble Tea, which lets nothing
// outside Update touch the model, sends the closure to Update as a message.
//
// Neither of those two is declared: only lowering writes them, so no program
// or platform package reaches the drawing thread by hand.
const (
	AsyncStartIntrinsic = "async.start"
	// AsyncComputeIntrinsic is sngl:async's `compute`. passClosedComputes
	// leaves its first argument a literal reading only its parameters, and
	// the arguments after it what those are.
	AsyncComputeIntrinsic = ir.AsyncComputeIntrinsic
	AsyncSpawnIntrinsic   = "async.spawn"
	AsyncDoIntrinsic      = "async.do"
)

// passAsyncOffload moves a blocking call off the thread the target draws on.
//
// It runs when the host language cannot suspend a function (Go), so a call
// that waits waits wherever it was written -- and on a UI target that is the
// goroutine painting the screen. The rewrite splits one body in three:
//
//	loading = true                 // before the first blocking call: stays put
//	start(func() {
//	    __async0 := fetch(url)     // the blocking calls: their own goroutine
//	    do(func() {
//	        result = __async0      // everything after: back on the UI thread
//	        loading = false
//	    })
//	})
//
// The two closures nest, so a value the answer is bound to crosses the split
// by being captured, and nothing has to be plumbed through a channel or a
// callback parameter. That is also why a blocking call keeps its ordinary
// shape in the IR: `x = fetch(u)` is still an assignment, and it is the
// *body* that is rewritten, not the call.
//
// It runs after passReactivity on purpose. By then a state write is followed
// by the updater statements that patch what reads it, and those are exactly
// what has to happen on the UI thread -- they land in the posted closure
// because they sit after the assignment, with no rule of their own.
var passAsyncOffload = pass{
	name:    "NoAsyncCalls",
	seeks:   holdsWait | holdsScheduler,
	enabled: func(c Features) bool { return !c.AsyncCalls },
	apply:   applyAsyncOffload,
}

func applyAsyncOffload(pkg *ir.Package, caps Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	if caps.AsyncPost && !caps.WorkOnLoop {
		literalCallbacks(pkg)
	}
	recolorAsync(pkg)
	st := &offloadState{pkg: pkg, pts: pkg.PointsTo, platform: opts.Platform, thens: map[*ir.Func]*ir.Func{}, waits: map[*ir.Func]*ir.Func{}, offs: map[*ir.Func]*ir.Func{}, ranOnLoop: map[*ir.Func]bool{}, onlyOff: map[*ir.Func]bool{}, props: componentProps(pkg), workOnLoop: caps.WorkOnLoop}
	if !caps.AsyncPost {
		return refuseAsyncOffload(pkg, opts, st)
	}
	entries := st.plan()
	st.runOffLoop(entries)
	for _, fn := range entries {
		block, err := st.transform(fn.Block, nil)
		if err != nil {
			return err
		}
		fn.Block = block
	}
	// The copies made above hold starts of their own, and splitting one may
	// make another copy.
	for len(st.started) > 0 {
		fn := st.started[0]
		st.started = st.started[1:]
		block, err := st.transform(fn.Block, nil)
		if err != nil {
			return err
		}
		fn.Block = block
		entries = append(entries, fn)
	}
	if !caps.Ref {
		boxAcrossWaits(pkg, append(entries, st.copies...))
	}
	if !caps.WorkOnLoop {
		postCallbacks(pkg)
	}
	return nil
}

// boxAcrossWaits boxes each local written across a wait, as passNoRef does one
// a program's own lambda writes.
func boxAcrossWaits(pkg *ir.Package, fns []*ir.Func) {
	reg := newBoxRegistry(pkg)
	for _, sd := range pkg.Structs {
		if elem, ok := strings.CutPrefix(sd.Name, "__ref_"); ok && sd.RefBox {
			reg.byElem[elem] = sd
		}
	}
	boxes := map[ir.Symbol]*ir.StructDef{}
	elems := map[ir.Symbol]*ir.Type{}
	seen := map[ir.Symbol]bool{}
	for _, fn := range fns {
		localParams(pkg, fn)
		var locals []*ir.LocalVar
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if lv, ok := n.(*ir.LocalVar); ok && lv.Sym != nil {
				locals = append(locals, lv)
			}
			return nil
		})
		for _, lv := range locals {
			if !seen[lv.Sym] {
				seen[lv.Sym] = true
				if writesTo(pkg, fn.Block, lv.Sym) != paramUnwritten && readInLambda(pkg, fn.Block, lv.Sym) {
					boxes[lv.Sym], elems[lv.Sym] = reg.boxFor(lv.Type), lv.Type
					lv.Sym.Type = &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(boxes[lv.Sym])}
				}
			}
		}
		_ = ir.RewriteExprs(fn.Block, func(e ir.Expr) (ir.Expr, error) {
			id, ok := e.(*ir.Ident)
			if !ok || boxes[id.Sym.In(pkg)] == nil || id.Type == id.Sym.In(pkg).SymType() {
				return e, nil
			}
			sym := id.Sym.In(pkg)
			return &ir.Select{Operand: &ir.Ident{Name: id.Name, Type: sym.SymType(), Sym: id.Sym}, Field: "value", Type: elems[sym]}, nil
		})
		for _, lv := range locals {
			if def := boxes[lv.Sym]; def != nil {
				lv.Type = lv.Sym.Type
				lv.Init = &ir.StructLit{Type: lv.Type, Def: ir.RefTo(def), Fields: []ir.FieldInit{{Name: "value", Value: orNullLiteral(lv.Init, elems[lv.Sym])}}}
			}
		}
	}
}

// localParams moves each such parameter to a local: a parameter's own type is
// its callers'.
func localParams(pkg *ir.Package, fn *ir.Func) {
	_, lifted := pkg.LiftedCaptures[fn]
	for i, p := range slices.Backward(fn.Params) {
		// A lifted literal's first is the references it captured.
		if lifted && i == 0 {
			continue
		}
		if writesTo(pkg, fn.Block, p) == paramUnwritten || !readInLambda(pkg, fn.Block, p) {
			continue
		}
		sym := &ir.Var{Name: "__kept_" + p.Name, Type: p.Type, Synthesized: true}
		_ = ir.RewriteExprs(fn.Block, func(e ir.Expr) (ir.Expr, error) {
			if id, ok := e.(*ir.Ident); ok && id.Sym.In(pkg) == ir.Symbol(p) {
				return &ir.Ident{Name: sym.Name, Type: id.Type, Sym: ir.SymRef(sym)}, nil
			}
			return e, nil
		})
		init := &ir.Ident{Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}
		fn.Block = slices.Insert(fn.Block, 0, ir.Stmt(&ir.LocalVar{Name: sym.Name, Type: p.Type, Init: init, Sym: sym}))
	}
}

func readInLambda(pkg *ir.Package, block []ir.Stmt, sym ir.Symbol) bool {
	found := false
	_ = ir.Walk(block, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok {
			_ = ir.Walk(l.Func.Block, func(n ir.Node) error {
				id, ok := n.(*ir.Ident)
				found = found || ok && id.Sym.In(pkg) == sym
				return nil
			})
			return ir.SkipDir
		}
		return nil
	})
	return found
}

// refuseAsyncOffload reports the first blocking call in a build whose target
// cannot get back to the thread it draws on.
//
// Silence is the wrong answer twice over: the call would run on that thread
// and freeze the interface, which is the whole thing the mark exists to
// prevent, and the program would look like it worked. The refusal names the
// platform because that is what has to change.
func refuseAsyncOffload(pkg *ir.Package, opts Options, st *offloadState) error {
	for _, block := range allBlocks(pkg) {
		for _, s := range *block {
			if !st.stmtWaits(s) {
				continue
			}
			return ir.Decline(opts.Platform, "%s: this call blocks and %s has no way to run anything back on the thread it draws on, so there is nowhere for the answer to land -- the call would freeze the interface", waitingCallPos(pkg, s), platformOrThis(opts.Platform))
		}
	}
	return nil
}

// waitingCallPos is where s makes the call that waits, or s's own position:
// a statement a pass synthesized -- the binding a match's subject became --
// has none, and the call it holds was written somewhere.
func waitingCallPos(pkg *ir.Package, s ir.Stmt) ast.Pos {
	var at ast.Pos
	_ = ir.Walk(s, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && at.Line == 0 && c.AST != nil && c.Func.In(pkg) != nil && c.Func.In(pkg).IsAsync {
			at = c.AST.Pos
		}
		return nil
	})
	if at.Line == 0 {
		return ir.StmtPos(s)
	}
	return at
}

func platformOrThis(name string) string {
	if name == "" {
		return "this platform"
	}
	return name
}

// recolorAsync runs the checker's fixpoint again over the functions lowering
// has since created.
//
// An event handler reaches the checker as an argument of its node and becomes an
// ir.Func only in passInstanceEvents and passDeclarative, so the coloring that
// ran over the program's declarations never saw it -- the same gap that let a
// JS effect's @mount emit an `await` inside a function nobody wrote `async` on.
// A pass that synthesizes a body has to color what it synthesized, and this is
// the last pass that could.
func recolorAsync(pkg *ir.Package) {
	funcs := offloadableFuncs(pkg)
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && l.Func != nil {
			funcs = append(funcs, l.Func)
		}
		return nil
	})
	for {
		changed := false
		for _, fn := range funcs {
			if !fn.IsAsync && ir.BlockHasFuncvarAsyncCall(fn.Block, pkg.PointsTo) {
				fn.IsAsync = true
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

// plan returns the functions whose bodies are split: each that waits and
// returns nothing, but for one whose caller needs it ended when the call does.
func (st *offloadState) plan() []*ir.Func {
	split := map[*ir.Func]bool{}
	var order []*ir.Func
	bodies := offloadableFuncs(st.pkg)
	whole := wholeBodies(st.pkg, bodies)
	st.whole = whole
	awaited := awaitedLiterals(st.pkg)
	st.findState()
	for _, fn := range bodies {
		// A bodyless declaration is the blocking function itself, not a place
		// one is called from.
		if fn.IsAsync && returnsNothing(fn) && len(fn.Block) > 0 && !fn.IsTest && !ir.TakesTest(fn) && !awaited[fn] {
			split[fn] = true
			order = append(order, fn)
		}
	}
	st.owners = map[*ir.Func]ir.Owner{}
	for _, o := range ir.Owners(st.pkg) {
		for _, fn := range o.Funcs {
			st.owners[fn] = o
		}
	}
	st.answers = st.answersToSplit(bodies)

	for {
		inline, elsewhere := map[*ir.Func]bool{}, map[*ir.Func]bool{}
		for _, fn := range whole {
			if !split[fn] {
				st.callsOf(fn.Block, split, func(c *ir.Call) {
					elsewhere[c.Func.In(st.pkg)] = true
					if st.answers[fn] && !raises(c) {
						inline[c.Func.In(st.pkg)] = true
					}
				})
			}
		}
		for _, fn := range order {
			if split[fn] {
				st.callsOf(fn.Block, split, func(c *ir.Call) {
					if raises(c) {
						elsewhere[c.Func.In(st.pkg)] = true
					} else {
						inline[c.Func.In(st.pkg)] = true
					}
				})
			}
		}
		changed := false
		for _, fn := range order {
			if split[fn] && elsewhere[fn] && !inline[fn] && !st.heldAsValue(fn) {
				split[fn] = false
				changed = true
			}
		}
		if !changed {
			break
		}
	}

	st.bodies = map[*ir.Func][]ir.Stmt{}
	var entries []*ir.Func
	for _, fn := range order {
		if split[fn] {
			entries = append(entries, fn)
			if _, declared := st.owners[fn]; declared {
				st.bodies[fn] = ir.CloneStmtsSharingDecls(fn.Block)
			}
		}
	}
	for fn := range st.answers {
		st.bodies[fn] = ir.CloneStmtsSharingDecls(fn.Block)
	}
	tests := st.runByTests(awaited, whole, split)
	st.testRun = tests
	for _, fn := range whole {
		if awaited[fn] && !tests[fn] && (st.blockWaits(fn.Block) || st.touchesOff(fn)) {
			st.offLoop = append(st.offLoop, fn)
		}
	}
	for _, fn := range whole {
		if !tests[fn] {
			continue
		}
		st.namesOf(fn.Block, func(id *ir.Ident, named *ir.Func) {
			if split[named] {
				cp := st.waitingCopy(named, split)
				id.Name, id.Sym = cp.Name, ir.SymRef(cp)
			}
		})
	}
	off := map[*ir.Func]bool{}
	for _, fn := range st.offLoop {
		off[fn] = true
	}
	redirect := func(c *ir.Call) { c.Func = ir.RefTo(st.waitingCopy(c.Func.In(st.pkg), split)) }
	for _, fn := range whole {
		if !split[fn] && !off[fn] {
			st.callsOf(fn.Block, split, redirect)
		}
	}
	calls := maps.Clone(st.answers)
	for _, fn := range order {
		calls[fn] = true
		st.onlyOff[fn] = !split[fn]
	}
	for fn := range tests {
		st.callsOf(fn.Block, st.onlyOff, func(c *ir.Call) { st.onlyOff[c.Func.In(st.pkg)] = false })
	}
	raising := func(c *ir.Call) {
		if fn := c.Func.In(st.pkg); raises(c) && st.needsOff(fn) {
			c.Func = ir.RefTo(st.offCopy(fn))
		}
	}
	for _, fn := range entries {
		st.callsOf(fn.Block, calls, raising)
	}
	for _, fn := range bodies {
		st.callsOf(st.bodies[fn], calls, raising)
	}
	return entries
}

func componentProps(pkg *ir.Package) map[*ir.Param]bool {
	out := map[*ir.Param]bool{}
	for _, c := range pkg.Components {
		for _, p := range c.Props {
			if p.Sym != nil {
				out[p.Sym] = true
			}
		}
	}
	return out
}

func wholeBodies(pkg *ir.Package, bodies []*ir.Func) []*ir.Func {
	out := slices.Clone(bodies)
	seen := map[*ir.Func]bool{}
	for _, fn := range bodies {
		seen[fn] = true
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && l.Func != nil && !seen[l.Func] {
			seen[l.Func] = true
			out = append(out, l.Func)
		}
		return nil
	})
	return out
}

func (st *offloadState) callsOf(block []ir.Stmt, set map[*ir.Func]bool, f func(*ir.Call)) {
	_ = ir.Walk(block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			if fn := x.Func.In(st.pkg); fn != nil && set[fn] {
				if _, declared := st.owners[fn]; declared {
					f(x)
				}
			}
		}
		return nil
	})
}

func raises(c *ir.Call) bool { return c.ErrorMode != ir.ErrorNone }

func (st *offloadState) heldAsValue(fn *ir.Func) bool {
	held := false
	_ = ir.Walk(st.pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Closure:
			held = held || x.Func.In(st.pkg) == fn
		case *ir.Ident:
			held = held || x.Sym.In(st.pkg) == ir.Symbol(fn)
		}
		if held {
			return ir.SkipAll
		}
		return nil
	})
	return held
}

func (st *offloadState) waitingCopy(fn *ir.Func, split map[*ir.Func]bool) *ir.Func {
	if cp := st.waits[fn]; cp != nil {
		return cp
	}
	cp := st.copyOf(fn, waitSuffix)
	st.waits[fn] = cp
	st.callsOf(cp.Block, split, func(c *ir.Call) { c.Func = ir.RefTo(st.waitingCopy(c.Func.In(st.pkg), split)) })
	return cp
}

const waitSuffix = "__wait"

func (st *offloadState) copyOf(fn *ir.Func, suffix string) *ir.Func {
	cp := *fn
	cp.Name = fn.Name + suffix
	cp.Params = slices.Clone(fn.Params)
	body, split := st.bodies[fn]
	if !split {
		body = fn.Block
	}
	cp.Block = ir.CloneStmtsSharingDecls(body)
	if suffix != waitSuffix {
		st.awaitedIn(cp.Block)
	}
	startedIn(st.pkg, cp.Block, func(fn *ir.Func) { st.started = append(st.started, fn) })
	if caps, ok := st.pkg.LiftedCaptures[fn]; ok {
		st.pkg.LiftedCaptures[&cp] = caps
	}
	st.owners[&cp] = st.owners[fn]
	st.owners[fn].AddFuncs(&cp)
	return &cp
}

const doneParam = "__async_done"

func (st *offloadState) afterCall(fn *ir.Func) (*ir.Func, error) {
	if cp := st.thens[fn]; cp != nil {
		return cp, nil
	}
	cp := st.copyOf(fn, "__then")
	st.thens[fn] = cp
	st.copies = append(st.copies, cp)
	done := &ir.Param{Name: doneParam, Type: thunkType()}
	if st.answers[fn] {
		done.Type = ir.FuncOf([]*ir.Param{{Name: "answer", Type: fn.Return}}, ir.TypVoid)
	}
	cp.Params = append(cp.Params, done)
	if st.answers[fn] {
		cp.Return = ir.TypVoid
		block, err := st.transform(st.handBack(cp.Block, done), nil)
		cp.Block = block
		return cp, err
	}
	end := func() []ir.Stmt { return []ir.Stmt{callValue(doneParam, done)} }
	block, err := st.transform(beforeReturns(cp.Block, end), end)
	if err != nil {
		return nil, err
	}
	cp.Block = block
	return cp, nil
}

func beforeReturns(block []ir.Stmt, end after) []ir.Stmt {
	leaves := map[ir.Stmt]bool{}
	_ = ir.Walk(block, func(n ir.Node) error {
		switch n := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Return:
			leaves[n] = true
		}
		return nil
	})
	return ir.RewriteBlocks(block, func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		for _, s := range stmts {
			if leaves[s] {
				out = append(out, end()...)
			}
			out = append(out, s)
		}
		return out
	})
}

// offloadableFuncs is every body the target may enter from its own thread: the
// declared functions, plus the handlers hanging off nodes, vars and timers.
//
// The handlers are not optional. Which of the two a handler is by the time this
// pass runs depends on the platform and on where the node sits -- fyne with a
// top-level window lifts it into a Model method, and fyne with a window inside
// a component leaves it a handler that the generator names itself. A
// list of Funcs alone offloaded the first and silently blocked the second.
//
// A lambda is deliberately not here, with one exception. One is a value, and
// what calls it is the code it was handed to: `xs.map(f)` with a blocking f
// wants the blocking f, not a goroutine per element. A callee that *says* it
// schedules is that exception -- nativeCallbackFuncs below.
func offloadableFuncs(pkg *ir.Package) []*ir.Func {
	var out []*ir.Func
	seen := map[*ir.Func]bool{}
	add := func(fn *ir.Func) {
		if fn != nil && !seen[fn] {
			seen[fn] = true
			out = append(out, fn)
		}
	}
	// Declared funcs first and handlers after, across all owners, rather than
	// both per owner: passAsyncOffload numbers its goroutine helpers
	// __async_offN off this order, and interleaving them renamed helpers in a
	// program whose second owner also offloads.
	owners := ir.Owners(pkg)
	for _, o := range owners {
		for _, fn := range o.Funcs {
			add(fn)
		}
	}
	for _, o := range owners {
		collectHandlerFuncs(o.Stmts(), add)
	}
	// Last, for the numbering reason above: a callback is reached through an
	// expression rather than through an owner, so it has no place in that walk
	// and appending keeps every other helper's number where it was.
	nativeCallbackFuncs(pkg, add)
	return out
}

// nativeCallbackFuncs is every lambda handed to a call that says it schedules.
//
// It is the exception to the rule above, and the `schedules` flag is what makes
// it one: what calls an ordinary lambda is code this pass can read, and a
// native has no body here to read at all. A host scheduler calls its callback
// from the loop it owns, which is the thread the target draws on --
// `time.AfterFunc` and gtk4's `sngl_every` behind `time.timer` are that -- so a
// blocking call in a tick is exactly the work this pass exists to move off it.
//
// The flag is asked for rather than inferred from the call's shape, which is
// the rule the whole of #[foreign] follows: a foreign declaration describes an
// identifier and does not implement it, so nothing here can find out when the
// host runs an argument. Inferring it from "the callee is a native" would also
// be wrong the other way -- a native that runs its callback inline would get a
// goroutine nobody asked for.
//
// A scheduler whose declaration forgets the flag gets the old bug rather than a
// new one: the callback is not an entry point, so a blocking call in it stays
// on the drawing thread exactly as it did before any of this existed. That is
// silent, which is why testdata/timer_tick_async_offload.txtar denies it.
func nativeCallbackFuncs(pkg *ir.Package, add func(*ir.Func)) {
	_ = ir.Walk(pkg, func(n ir.Node) error {
		c, ok := n.(*ir.Call)
		if !ok || c.Func.In(pkg) == nil {
			return nil
		}
		if id := c.Func.In(pkg).Intrinsic; id == ir.NodeOpCreateComponent || id == ir.NodeOpUpdateComponent {
			handedToInstance(c, add)
			return nil
		}
		if !schedulesItsCallback(c.Func.In(pkg)) {
			return nil
		}
		for _, a := range c.Args {
			if fn := callbackFunc(pkg, a.Value); fn != nil {
				add(fn)
			}
		}
		return nil
	})
}

func handedToInstance(c *ir.Call, add func(*ir.Func)) {
	for _, a := range c.Args {
		props := []ir.Expr{a.Value}
		if lit, ok := a.Value.(*ir.StructLit); ok {
			props = props[:0]
			for _, f := range lit.Fields {
				props = append(props, f.Value)
			}
		}
		for _, p := range props {
			if l, ok := p.(*ir.Lambda); ok {
				add(l.Func)
			}
		}
	}
}

// schedulesItsCallback answers the question the flag exists for, and
// AsyncDoIntrinsic is the second thing it is true of: a post runs its closure
// from the loop the platform owns, which is the same thread a native scheduler
// calls back on.
//
// AsyncStartIntrinsic is another: nothing waits for what it calls.
//
// AttachHandler is the last: an instance built at run time attaches its
// handlers with it, where the view walk finds none.
//
// Only the calls standing before this pass runs are read, so the posts it goes
// on to generate are not candidates.
func schedulesItsCallback(fn *ir.Func) bool {
	return fn.NativeSchedules || fn.Intrinsic == AsyncStartIntrinsic || fn.Intrinsic == AsyncDoIntrinsic || fn.Intrinsic == ir.NodeOpAttachHandler
}

// LeavesTheLoop reports whether a call of fn runs a function it is handed
// somewhere other than the code that made the call: a goroutine's work, or a
// native that says it schedules its callback.
func LeavesTheLoop(fn *ir.Func) bool {
	return fn != nil && (fn.Intrinsic == AsyncSpawnIntrinsic || fn.NativeSchedules)
}

// callbackFunc is the body behind a callback argument, through whatever the
// checker wrapped it in.
//
// Matching a bare *ir.Lambda is what this did, and the whole failure mode of
// missing one is silent: the tick stops being an entry point and a blocking
// call in it goes back onto the drawing thread with the generated code still
// compiling. C wraps the tick of its timers in an ir.CConvert.
//
// A callback passed *by name* is the case this does not cover, and the flag
// then protects nothing: an *ir.Ident bound to a func var is none of the three.
// gtk4's `every(int(d), tick)` is covered only because inlining has made `tick`
// a literal lambda by the time this runs, and fyne's `after(d, rearm)` is not
// covered at all -- its tick reaches the pass through the AsyncDoIntrinsic
// arm instead. Resolving an ident through pkg.PointsTo is what closing it
// would take.
func callbackFunc(pkg *ir.Package, e ir.Expr) *ir.Func {
	for {
		switch x := e.(type) {
		case *ir.Lambda:
			return x.Func
		case *ir.Closure:
			return x.Func.In(pkg)
		case *ir.Conversion:
			e = x.Operand
		case *ir.CConvert:
			e = x.Operand
		default:
			return nil
		}
	}
}

// collectHandlerFuncs walks a view body for the handlers hanging off its nodes.
// It mirrors blockCollector.viewIn, which answers the same question in block
// pointers rather than functions.
func collectHandlerFuncs(stmts []ir.Stmt, add func(*ir.Func)) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			for h := range n.Handlers() {
				add(h.Func())
			}
			// A handler that crossed into an instance is a func-typed prop by
			// now, not a handler: passInstanceEvents turns the event
			// the call site subscribed to into a prop whose value is the
			// lambda. Which of the two shapes a click arrives in depends on
			// the platform and on whether the node is an instance, so a pass
			// reading only Handlers offloads some programs and silently
			// blocks others.
			for p := range n.ValueProps() {
				if lam, ok := p.Value.(*ir.Lambda); ok {
					add(lam.Func)
				}
			}
		case *ir.ErrorBoundary:
			if n.Handler != nil {
				add(n.Handler)
			}
		}
		// Slots in name order: this order numbers __async_offN.
		for _, b := range ir.ViewBlocks(s) {
			collectHandlerFuncs(*b, add)
		}
	}
}

func returnsNothing(fn *ir.Func) bool {
	return fn.Return == nil || fn.Return.Kind == ir.TypeVoid
}

// offloadState carries the points-to information alongside the counter,
// because deciding whether a statement blocks is not a question about the
// statement alone: a call through a funcvar names no ir.Func, and the only
// record of what it may reach is the analysis the checker already ran.
type offloadState struct {
	testRun map[*ir.Func]bool
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	n    int
	args int
	pts  *ir.PointsToInfo

	platform string
	conds    int
	conts    int

	owners    map[*ir.Func]ir.Owner
	answers   map[*ir.Func]bool
	bodies    map[*ir.Func][]ir.Stmt
	copies    []*ir.Func
	started   []*ir.Func
	thens     map[*ir.Func]*ir.Func
	waits     map[*ir.Func]*ir.Func
	offs      map[*ir.Func]*ir.Func
	onlyOff   map[*ir.Func]bool
	ranOnLoop map[*ir.Func]bool
	returns   *ir.Type

	workOnLoop bool
	props      map[*ir.Param]bool
	state      map[*ir.Var]bool
	captured   map[closureField]*ir.Var
	offLoop    []*ir.Func
	whole      []*ir.Func
	posts      int
}

func (st *offloadState) fresh() string {
	name := "__async_off" + strconv.Itoa(st.n)
	st.n++
	return name
}

// asyncArgPrefix names the temps bindArgs reads arguments into.
const asyncArgPrefix = "__async_arg"

// freshArg names a temp bindArgs binds an argument to.
func (st *offloadState) freshArg() string {
	name := asyncArgPrefix + strconv.Itoa(st.args)
	st.args++
	return name
}

// after makes fresh statements at each call, since each path out of a block
// ends in its own. Nil is nothing.
type after func() []ir.Stmt

func (st *offloadState) transform(block []ir.Stmt, then after) ([]ir.Stmt, error) {
	i := slices.IndexFunc(block, st.stmtWaits)
	if i < 0 {
		if then == nil || neverEnds(block) {
			return block, nil
		}
		return append(slices.Clip(block), then()...), nil
	}
	out := append([]ir.Stmt(nil), block[:i]...)
	rest := block[i+1:]
	again := func(stmts ...ir.Stmt) ([]ir.Stmt, error) {
		tail, err := st.transform(append(stmts, rest...), then)
		return append(out, tail...), err
	}
	if heard := st.hearAfter(block[i]); heard != nil {
		return again(heard...)
	}
	switch n := block[i].(type) {
	case *ir.If:
		if n.Guarded() {
			return st.startWhole(out, n, rest, then)
		}
		if st.exprWaits(n.Cond) {
			pre, then, err := st.sharedTail(rest, then)
			if err != nil {
				return nil, err
			}
			yes, err := st.transform(n.Body, then)
			if err != nil {
				return nil, err
			}
			no, err := st.transform(n.Else, then)
			if err != nil {
				return nil, err
			}
			chosen, err := st.choose(n, n.Cond, yes, no)
			return append(append(out, pre...), chosen...), err
		}
		pre, then, err := st.sharedTail(rest, then)
		if err != nil {
			return nil, err
		}
		branched := *n
		if branched.Body, err = st.transform(n.Body, then); err != nil {
			return nil, err
		}
		if branched.Else, err = st.transform(n.Else, then); err != nil {
			return nil, err
		}
		return append(append(out, pre...), &branched), nil
	case *ir.Match:
		if n.Headless() && slices.ContainsFunc(n.Heads(), st.exprWaits) {
			return again(n.Chain()...)
		}
		if st.exprWaits(n.Subject) {
			decl, subject := st.bindLocal(n.Subject)
			settled := *n
			settled.Subject = subject
			return again(decl, &settled)
		}
		pre, then, err := st.sharedTail(rest, then)
		if err != nil {
			return nil, err
		}
		branched := *n
		branched.Arms = nil
		for _, arm := range n.Arms {
			a := *arm
			if a.Body, err = st.transform(arm.Body, then); err != nil {
				return nil, err
			}
			branched.Arms = append(branched.Arms, &a)
		}
		if then != nil && (len(n.Arms) == 0 || !n.Unasked(len(n.Arms)-1)) {
			branched.Arms = append(branched.Arms, &ir.MatchArm{Else: true, Body: then()})
		}
		return append(append(out, pre...), &branched), nil
	case *ir.For:
		return st.startWhole(out, n, rest, then)
	case *ir.LocalVar, *ir.Assign:
		value := answerOf(n)
		c, ok := (*value).(*ir.Call)
		if !ok || !st.isAnswer(c) {
			pre, lifted := (&waitLifter{st: st, is: st.isAnswer}).lift(*value)
			if len(pre) > 0 {
				*value = lifted
				return again(append(pre, n)...)
			}
			if pre := st.liftOutOfState(value); len(pre) > 0 {
				return again(append(pre, n)...)
			}
			break
		}
		if pre := st.settleArgs(c); len(pre) > 0 {
			return again(append(pre, n)...)
		}
		called, err := st.answerCall(n, c, rest, then)
		return append(out, called...), err
	case *ir.CallStmt:
		if st.selectArms(n.Call) != nil {
			return st.startWhole(out, n, rest, then)
		}
		if pre := st.settleArgs(n.Call); len(pre) > 0 {
			return again(append(pre, n)...)
		}
		if st.isAnswer(n.Call) {
			called, err := st.answerCall(n, n.Call, rest, then)
			return append(out, called...), err
		}
		fn := n.Call.Func.In(st.pkg)
		if _, split := st.bodies[fn]; !split || st.answers[fn] {
			break
		}
		if len(rest) == 0 && then == nil {
			return append(out, n), nil
		}
		tail, err := st.transform(rest, then)
		if err != nil {
			return nil, err
		}
		called, err := st.callThen(n.Call, thunk(tail))
		return append(out, called...), err
	}

	// A call after one whose answer is written may read it.
	var bg, post []ir.Stmt
	end := i
	made := map[ir.Symbol]bool{}
	for end < len(block) && len(post) == 0 {
		s := block[end]
		waits := st.flat(s) && (end == i || !st.startsFromState(s))
		if !waits && !st.staysOff(block[end:], made) {
			break
		}
		b, p, err := st.split(s)
		if err != nil {
			return nil, err
		}
		if lv, ok := s.(*ir.LocalVar); ok && lv.Sym != nil {
			made[lv.Sym] = true
		}
		bg, post = append(bg, b...), append(post, p...)
		end++
	}
	if end == i {
		_, _, err := st.split(block[i])
		return nil, err
	}
	tail, err := st.transform(block[end:], then)
	if err != nil {
		return nil, err
	}
	post = append(post, tail...)
	if len(post) > 0 {
		bg = append(bg, callStmt(AsyncDoIntrinsic, closure(post)))
	}
	pre := st.bindArgs(block[i])
	return append(append(out, pre...), st.start(bg, pre)), nil
}

func (st *offloadState) startsFromState(s ir.Stmt) bool {
	found := false
	_ = ir.WalkExprs(s, func(e ir.Expr) error {
		c, ok := e.(*ir.Call)
		if !ok || !st.callWaits(c) {
			return nil
		}
		found = found || c.Func.In(st.pkg) == nil && st.stateOf(c.Callee) != nil
		for _, a := range c.Args {
			found = found || a.Value != nil && !isInstanceArg(a.Value.ExprType()) && len(st.useOf(a.Value).reads) > 0
		}
		return nil
	})
	return found
}

// liftOutOfState binds the calls value waits on ahead of it where it reads
// state besides, which only the drawing thread may.
func (st *offloadState) liftOutOfState(value *ir.Expr) []ir.Stmt {
	reads := false
	_ = ir.WalkExprs(*value, func(e ir.Expr) error {
		if c, ok := e.(*ir.Call); ok && st.callWaits(c) {
			return ir.SkipDir
		}
		reads = reads || len(st.useOf(e).reads) > 0 && !st.exprWaits(e)
		return nil
	})
	if !reads || !st.exprWaits(*value) {
		return nil
	}
	pre, lifted := (&waitLifter{st: st, is: func(e ir.Expr) bool {
		c, ok := e.(*ir.Call)
		return ok && st.callWaits(c)
	}}).lift(*value)
	*value = lifted
	return pre
}

func (st *offloadState) flat(s ir.Stmt) bool {
	if !st.stmtWaits(s) {
		return false
	}
	switch n := s.(type) {
	case *ir.CallStmt:
		if fn := n.Call.Func.In(st.pkg); st.isAnswer(n.Call) || st.bodies[fn] != nil && !st.answers[fn] {
			return false
		}
		return !slices.ContainsFunc(n.Call.Args, func(a ir.CallArg) bool { return st.exprWaits(a.Value) })
	case *ir.Assign, *ir.LocalVar:
		return !(&waitLifter{is: st.isAnswer}).has(*answerOf(n))
	}
	return false
}

func (st *offloadState) callThen(c *ir.Call, done *ir.Lambda) ([]ir.Stmt, error) {
	cp, err := st.afterCall(c.Func.In(st.pkg))
	if err != nil {
		return nil, err
	}
	call := *c
	call.Func, call.Type = ir.RefTo(cp), ir.TypVoid
	arg := ir.CallArg{Value: done}
	if len(call.Args) > 0 && call.Args[len(call.Args)-1].Name != "" {
		arg.Name = doneParam
	}
	call.Args = append(slices.Clone(call.Args), arg)
	return []ir.Stmt{&ir.CallStmt{Call: &call}}, nil
}

func (st *offloadState) sharedTail(rest []ir.Stmt, then after) ([]ir.Stmt, after, error) {
	if len(rest) == 0 {
		return nil, then, nil
	}
	tail, err := st.transform(rest, then)
	if err != nil {
		return nil, nil, err
	}
	pre, then := st.shared(tail)
	return pre, then, nil
}

func (st *offloadState) choose(n *ir.If, cond ir.Expr, yes, no []ir.Stmt) ([]ir.Stmt, error) {
	branch := func(cond ir.Expr) []ir.Stmt {
		b := *n
		b.Cond, b.Body, b.Else = cond, yes, no
		return []ir.Stmt{&b}
	}
	if !st.exprWaits(cond) {
		return branch(cond), nil
	}
	switch x := cond.(type) {
	case *ir.Unary:
		if x.Op == ast.UnaryNot {
			return st.choose(n, x.Operand, no, yes)
		}
	case *ir.Binary:
		if x.Op != ast.BinAnd && x.Op != ast.BinOr {
			break
		}
		var pre, right []ir.Stmt
		var err error
		if x.Op == ast.BinAnd {
			var other after
			pre, other = st.shared(no)
			if right, err = st.choose(n, x.Right, yes, other()); err != nil {
				return nil, err
			}
			yes, no = right, other()
		} else {
			var other after
			pre, other = st.shared(yes)
			if right, err = st.choose(n, x.Right, other(), no); err != nil {
				return nil, err
			}
			yes, no = other(), right
		}
		left, err := st.choose(n, x.Left, yes, no)
		return append(pre, left...), err
	}
	decl, got := st.bindLocal(cond)
	return st.transform([]ir.Stmt{decl}, func() []ir.Stmt { return branch(got) })
}

func (st *offloadState) shared(block []ir.Stmt) ([]ir.Stmt, after) {
	if len(block) == 0 {
		return nil, func() []ir.Stmt { return nil }
	}
	name := "__async_then" + strconv.Itoa(st.conts)
	st.conts++
	sym := &ir.Var{Name: name, Type: thunkType(), Synthesized: true}
	decl := &ir.LocalVar{Name: name, Type: sym.Type, Init: thunk(block), Sym: sym}
	return []ir.Stmt{decl}, func() []ir.Stmt { return []ir.Stmt{callValue(name, sym)} }
}

func (st *offloadState) bindLocal(e ir.Expr) (ir.Stmt, ir.Expr) {
	name := "__async_got" + strconv.Itoa(st.conds)
	st.conds++
	t := e.ExprType()
	sym := &ir.Var{Name: name, Type: t, Synthesized: true}
	return &ir.LocalVar{Name: name, Type: t, Init: e, Sym: sym}, &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(sym), Synthesized: true}
}

func (st *offloadState) settleArgs(c *ir.Call) []ir.Stmt {
	var pre []ir.Stmt
	for i, a := range c.Args {
		if st.exprWaits(a.Value) {
			decl, got := st.bindLocal(a.Value)
			pre = append(pre, decl)
			c.Args[i].Value = got
		}
	}
	return pre
}

// hearAfter is s with the error handler of the call it makes, where that
// handler waits, run after the call rather than by it. Nil where none does.
func (st *offloadState) hearAfter(s ir.Stmt) []ir.Stmt {
	var c *ir.Call
	if n, ok := s.(*ir.CallStmt); ok {
		c = n.Call
	} else if v := answerOf(s); v != nil {
		c, _ = (*v).(*ir.Call)
	}
	if c == nil || c.ErrorMode != ir.ErrorPerCall || c.ErrorHandler == nil || !st.blockWaits(c.ErrorHandler.Block) {
		return nil
	}
	fn := *c.ErrorHandler
	c.ErrorHandler = &fn
	body := deepCloneStmts(fn.Block)
	decl, raised := st.bindLocal(&ir.Literal{Type: ir.TypBool, Value: "false"})
	pre := []ir.Stmt{decl}
	fn.Block = []ir.Stmt{&ir.Assign{Target: raised, Value: &ir.Literal{Type: ir.TypBool, Value: "true"}}}
	keep := func(e ir.Expr) ir.Expr {
		kept, got := st.bindLocal(e)
		kept.(*ir.LocalVar).Init = nil
		pre = append(pre, kept)
		fn.Block = append(fn.Block, &ir.Assign{Target: got, Value: e})
		return got
	}
	// A field at a time: a local of type error has no type in Go, and no zero
	// in C.
	fields, whole := map[string]ir.Expr{}, map[ir.Symbol]ir.Expr{}
	caught := func(e ir.Expr) ir.Symbol {
		if id, ok := e.(*ir.Ident); ok {
			if p, ok := id.Sym.In(st.pkg).(*ir.Param); ok && slices.Contains(fn.Params, p) {
				return p
			}
		}
		return nil
	}
	_ = ir.RewriteExprs(body, func(e ir.Expr) (ir.Expr, error) {
		if x, ok := e.(*ir.Select); ok && caught(x.Operand) != nil {
			if fields[x.Field] == nil {
				fields[x.Field] = keep(x)
			}
			return fields[x.Field], nil
		}
		if p := caught(e); p != nil {
			if whole[p] == nil {
				whole[p] = keep(e)
			}
			return whole[p], nil
		}
		return e, nil
	})
	if ir.BlockReturns(body) {
		body = []ir.Stmt{&ir.CallStmt{Call: &ir.Call{Callee: &ir.Lambda{Type: thunkType(), Func: &ir.Func{Block: body, Return: ir.TypVoid, IsAsync: true}}, Type: ir.TypVoid}}}
	}
	return append(pre, s, &ir.If{Cond: raised, Body: body})
}

func (st *offloadState) startWhole(out []ir.Stmt, s ir.Stmt, rest []ir.Stmt, then after) ([]ir.Stmt, error) {
	tail, err := st.transform(rest, then)
	if err != nil {
		return nil, err
	}
	bg := []ir.Stmt{s}
	st.runWhole(bg)
	if !st.workOnLoop {
		bg = st.onLoop(bg)
	}
	if len(tail) > 0 {
		bg = append(bg, callStmt(AsyncDoIntrinsic, closure(tail)))
	}
	return append(out, st.start(bg, nil)), nil
}

func neverEnds(block []ir.Stmt) bool {
	if len(block) == 0 {
		return false
	}
	switch n := block[len(block)-1].(type) {
	case *ir.Return:
		return true
	case *ir.If:
		return !n.Guarded() && neverEnds(n.Body) && neverEnds(n.Else)
	}
	return false
}

// split says which half of the rewrite one statement's work belongs to. A
// blocking call's *result* is the only thing that has to cross: the call runs
// on the goroutine, and whatever the answer is bound to is written back.
func (st *offloadState) split(s ir.Stmt) (bg, post []ir.Stmt, err error) {
	switch n := s.(type) {
	case *ir.CallStmt:
		// Nothing is bound, so nothing crosses.
		st.onLoopHeard(n.Call)
		st.runLiterals(n.Call)
		return []ir.Stmt{n}, nil, nil
	case *ir.LocalVar:
		// A local declared here is read only by what follows, and what
		// follows is nested inside this closure. Lexical capture carries it.
		st.runLiterals(n.Init)
		return []ir.Stmt{n}, nil, nil
	case *ir.Assign:
		st.runLiterals(n.Value)
		name := st.fresh()
		t := n.Value.ExprType()
		sym := &ir.Var{Name: name, Type: t, Synthesized: true}
		tmp := &ir.LocalVar{Name: name, Type: t, Init: n.Value, Sym: sym}
		back := &ir.Assign{
			AST:    n.AST,
			Target: n.Target,
			Op:     n.Op,
			Value:  &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(sym), Synthesized: true},
		}
		return []ir.Stmt{tmp}, []ir.Stmt{back}, nil
	// An ir.Return is deliberately not here. An entry point returns nothing --
	// that is what makes it one -- so a `return` in its body carries no value,
	// and a case for one would be a branch no program can reach.
	default:
		return nil, nil, ir.Decline(st.platform, "%s: a blocking call here has no answer to hand back -- it is only supported in a call statement or on the right of an assignment", waitingCallPos(st.pkg, s))
	}
}

func thunkType() *ir.Type {
	return &ir.Type{Kind: ir.TypeFunc, Sig: &ir.FuncSig{Return: ir.TypVoid}}
}

func thunk(body []ir.Stmt) *ir.Lambda {
	return &ir.Lambda{Type: thunkType(), Func: &ir.Func{Block: body, Return: ir.TypVoid}}
}

func callValue(name string, sym ir.Symbol) ir.Stmt {
	return &ir.CallStmt{Call: &ir.Call{
		Callee: &ir.Ident{Name: name, Type: sym.SymType(), Sym: ir.RefTo(sym), Synthesized: true},
		Type:   ir.TypVoid,
	}}
}

func closure(body []ir.Stmt) *ir.Lambda {
	return &ir.Lambda{Func: &ir.Func{Block: body}}
}

func callStmt(id string, arg ir.Expr) *ir.CallStmt {
	return &ir.CallStmt{Call: &ir.Call{
		Func: ir.RefTo(&ir.Func{Name: id, Intrinsic: id, Return: ir.TypVoid}),
		Args: []ir.CallArg{{Value: arg}},
		Type: ir.TypVoid,
	}}
}

func (st *offloadState) stmtWaits(s ir.Stmt) bool { return ir.StmtWaits(s, st.callWaits) }

func (st *offloadState) blockWaits(stmts []ir.Stmt) bool { return ir.BlockWaits(stmts, st.callWaits) }

func (st *offloadState) exprWaits(e ir.Expr) bool { return ir.ExprWaits(e, st.callWaits) }

// callWaits is whether x itself waits -- a call of an async function, or
// through a func value an async function may flow into -- leaving aside what
// its operands wait on.
func (st *offloadState) callWaits(x *ir.Call) bool {
	if x.Func.In(st.pkg) != nil && x.Func.In(st.pkg).IsAsync || ir.CallsAsyncValue(x) {
		return true
	}
	// A call through a funcvar names no ir.Func at all -- the callee is
	// the variable -- so the flag is not there to read, and the answer is
	// the slot color the checker's points-to analysis left behind. Asking
	// only for the flag left `greeting = handler()` on the drawing thread
	// with no goroutine and no diagnostic, which is the exact failure the
	// mark exists to prevent.
	if x.Func.In(st.pkg) == nil && x.Callee != nil && st.pts != nil {
		if k, ok := ir.CalleeSlotKey(x.Callee); ok {
			if color, present := st.pts.SlotColor[k]; present {
				if color == ir.ColorAsync {
					return true
				}
			} else {
				for _, fn := range st.pts.Candidates(k) {
					if fn.IsAsync {
						return true
					}
				}
			}
		}
	}
	return false
}

// bindArgs binds each argument of the calls s waits on to a temp declared
// ahead of it, and returns those declarations: they run where the statement
// was written, on the drawing thread, and the goroutine reads only the temps.
// Read on the goroutine, an argument naming the program's state -- an effect's
// key, which the next settle overwrites -- is a data race that may also read
// the wrong value. An argument that itself waits stays, since it has to run on
// the goroutine, and so does a constant.
//
// Only the first waiting statement is asked: a later one may read what an
// earlier one answered.
func (st *offloadState) bindArgs(s ir.Stmt) []ir.Stmt {
	var root *ir.Expr
	switch n := s.(type) {
	case *ir.CallStmt:
		e := ir.Expr(n.Call)
		root = &e
		defer func() { n.Call = e.(*ir.Call) }()
	case *ir.Assign:
		root = &n.Value
	case *ir.LocalVar:
		root = &n.Init
	case *ir.Return:
		root = &n.Value
	default:
		return nil
	}
	var pre []ir.Stmt
	var visit func(e ir.Expr)
	visit = func(e ir.Expr) {
		c, ok := e.(*ir.Call)
		if !ok {
			switch x := e.(type) {
			case *ir.Binary:
				visit(x.Left)
				visit(x.Right)
			case *ir.Unary:
				visit(x.Operand)
			case *ir.Conversion:
				visit(x.Operand)
			case *ir.CConvert:
				visit(x.Operand)
			case *ir.Select:
				visit(x.Operand)
			case *ir.StructLit:
				for _, f := range x.Fields {
					visit(f.Value)
				}
			}
			return
		}
		if !st.callWaits(c) {
			for _, a := range c.Args {
				visit(a.Value)
			}
			return
		}
		// So is the value a call through a var calls: a prop's cell, which a
		// setter on the drawing thread may write while the goroutine reads it.
		if c.Func.In(st.pkg) == nil && st.readsPlace(c.Callee) {
			name, t := st.freshArg(), c.Callee.ExprType()
			sym := &ir.Var{Name: name, Type: t, Synthesized: true}
			pre = append(pre, &ir.LocalVar{Name: name, Type: t, Init: c.Callee, Sym: sym})
			c.Callee = &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(sym), Synthesized: true}
		}
		for i, a := range c.Args {
			// What a compute runs is closed, and reads nothing to bind.
			if a.Value == nil || st.exprWaits(a.Value) || isConstLeaf(a.Value) || i == 0 && isCompute(st.pkg, c) {
				continue
			}
			t := a.Value.ExprType()
			if isInstanceArg(t) {
				continue
			}
			name := st.freshArg()
			sym := &ir.Var{Name: name, Type: t, Synthesized: true}
			// Read into `_` too: the optimizer reduces a call of a function
			// literal ignoring its parameter to the literal's body, and the
			// temp it was handed is then read by nothing.
			pre = append(pre,
				&ir.LocalVar{Name: name, Type: t, Init: a.Value, Sym: sym},
				&ir.Assign{Target: &ir.Ident{Name: "_", Type: t, Synthesized: true}, Value: &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(sym), Synthesized: true}},
			)
			c.Args[i].Value = &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(sym), Synthesized: true}
		}
	}
	visit(*root)
	return pre
}

func (st *offloadState) readsPlace(e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Ident:
		_, isVar := x.Sym.In(st.pkg).(*ir.Var)
		return isVar
	case *ir.Index:
		return st.stateOf(e) != nil && !st.exprWaits(e)
	case *ir.Select:
		return st.stateOf(e) != nil && !st.exprWaits(e)
	}
	return false
}

// isInstanceArg is a method's receiver: the model itself, which no temp holds.
func isInstanceArg(t *ir.Type) bool {
	return t != nil && (t.Kind == ir.TypeComponent || t.Kind == ir.TypeInstance)
}

func isConstLeaf(e ir.Expr) bool {
	_, ok := e.(*ir.Literal)
	return ok || ir.IsNullLiteral(e)
}
