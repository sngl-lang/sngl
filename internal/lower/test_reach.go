package lower

import (
	"fmt"
	"maps"
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A test reaches into a component the one under test renders by its `#id`:
// `c.b.hits`, `c.b.btn.click()`, `c.b.reset()`. Every target's test reaches
// the instance under test's own members by name, and a component the inliner
// spliced into it has none left -- its vars and funcs were cloned into the
// owner under names of their own (`hits__inst0`), and its nodes into the
// owner's body. So each such read is pointed at what the splice made of it:
// the var's clone, read as the instance's own state; the node, selected off
// the instance by the id it now carries; the method's clone, called as the
// instance's own. That is what resolveHandleVarReads does for a program's read of an
// instance's var and repointHandleCalls for its method call, said of a test's
// selects.
//
// A member of a component built at run time is the target's to read, off the
// instance it holds for the copy (codegen.InstanceReads), on a target that
// keeps an instance's state; elsewhere such a component is a recursion, which
// holds no state, and a reach into it is refused.

// splicedInstance is what one spliced node carrying an id became.
type splicedInstance struct {
	comp  *ir.Component
	vars  map[string]*ir.Var
	funcs map[*ir.Func]*ir.Func
	// nodes is the handle of each of the body's own nodes by the id it was
	// written with, those a `for` repeats included: `c.b.row[1]` indexes the
	// copies. A handle rather than the node, because a spliced body may be
	// cloned again -- a population is, where the body inserts it -- and every
	// clone shares the handle, which a rename of the id renames too.
	nodes map[string]*ir.Var
	// handles is each handle the copy's nodes carry, a wrapper's included, by
	// the name the body declared it under: what a read through the handle
	// rebased onto the instance names (`c.one.box`).
	handles map[string]*ir.Var
	// self is the call site's handle where the splice moved it onto the body's
	// root node, which a test names by either id.
	self *ir.Var
	// props is what the call site gave each one-way prop, or its default:
	// the splice substituted it for every read of the prop in the body, and
	// left nothing a test's read of the prop could name.
	props map[string]ir.Expr
}

func (st *inlineCompState) recordInstance(n *ir.NodeInst, symRenames map[ir.Symbol]ir.Symbol, body []ir.Stmt) {
	si := &splicedInstance{comp: n.Component.In(st.pkg), vars: map[string]*ir.Var{}, funcs: map[*ir.Func]*ir.Func{}}
	for from, to := range symRenames {
		switch f := from.(type) {
		case *ir.Var:
			// A handle is a node, which nodes says, and a test reaches it
			// through the instance; read as a var it lost the instance and
			// named the copy's handle bare.
			if t, ok := to.(*ir.Var); ok && !f.NodeHandle {
				si.vars[f.Name] = t
			}
		case *ir.Func:
			if t, ok := to.(*ir.Func); ok {
				si.funcs[f] = t
			}
		}
	}
	si.nodes = bodyNodes(body)
	si.handles = bodyHandles(body)
	si.props = map[string]ir.Expr{}
	for pr := range n.Component.In(st.pkg).ValueProps() {
		if pr.Default != nil {
			si.props[pr.Name] = pr.Default
		}
	}
	for a := range n.ValueProps() {
		if a.Name != "" {
			si.props[a.Name] = a.Read()
		}
	}
	st.insts = append(st.insts, splice{handle: n.Handle, inst: si})
}

// pureSplice is what passInlinePure made of a component: its nodes by the ids
// they were written with, read before the call site's id replaced the root's.
func pureSplice(comp *ir.Component, handle *ir.Var, symRenames map[ir.Symbol]ir.Symbol, before map[string]*ir.Var, body []ir.Stmt) splice {
	si := &splicedInstance{comp: comp, vars: map[string]*ir.Var{}, funcs: map[*ir.Func]*ir.Func{}, nodes: before, self: handle, handles: bodyHandles(body)}
	for from, to := range symRenames {
		if f, ok := from.(*ir.Func); ok {
			if t, ok := to.(*ir.Func); ok {
				si.funcs[f] = t
			}
		}
		if f, ok := from.(*ir.Var); ok && !f.NodeHandle {
			if t, ok := to.(*ir.Var); ok {
				si.vars[f.Name] = t
			}
		}
	}
	after := map[*ir.Var]bool{}
	for _, h := range bodyNodes(body) {
		after[h] = true
	}
	for id, h := range before {
		if !after[h] {
			before[id] = handle
		}
	}
	return splice{handle: handle, inst: si}
}

// splice is one splice of a component, and the handle its call site gave it.
type splice struct {
	handle *ir.Var
	inst   *splicedInstance
}

// bodyNodes is the handle of each node of a body carrying one, by its id, as
// far as the body's own view reaches: a component it renders is a node, and
// what that renders is that component's.
func bodyNodes(stmts []ir.Stmt) map[string]*ir.Var {
	out := map[string]*ir.Var{}
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok && n.ID != "" && n.Handle != nil {
			if _, seen := out[n.ID]; !seen {
				out[n.ID] = n.Handle
			}
		}
		return true
	})
	return out
}

// bodyHandles is each handle a body's nodes carry, by name, the handle a
// wrapper of passImplicitState carries for its node included.
func bodyHandles(stmts []ir.Stmt) map[string]*ir.Var {
	out := map[string]*ir.Var{}
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok {
			for _, h := range []*ir.Var{n.Handle, n.Wraps} {
				if h == nil {
					continue
				}
				// By the name it has now and the one it was written with,
				// which a test's reach renames from.
				for _, name := range []string{h.Name, h.WrittenName()} {
					if _, seen := out[name]; !seen {
						out[name] = h
					}
				}
			}
		}
		return true
	})
	return out
}

// testReach is each test's instance and, per component a test is handed,
// its body's nodes as they were written, read before the splice replaces
// them.
//
// A build rooted at the component under test -- `sngl test`'s, one per
// component -- holds the instance's own members under their own names. A
// build of the whole program holds the instance where the program renders it:
// spliced like any other, and reached through what the splice made of it,
// which is one instance only where the program renders the component once.
type testReach struct {
	pkg    *ir.Package
	params map[*ir.Param]bool
	root   *ir.Component
	nodes  map[*ir.Component]map[string]*ir.Var
	// handles is the root's handles by name, as bodyHandles has them, taken
	// before anything is spliced into it.
	handles map[string]*ir.Var
	// instanceState is the target's InstanceState: it holds each instance
	// built at run time, and answers a member read through one.
	instanceState bool
}

func testReachRoots(pkg *ir.Package, root *ir.Component, opts Options) *testReach {
	r := &testReach{pkg: pkg, params: testInstances(pkg, opts), root: root, nodes: map[*ir.Component]map[string]*ir.Var{}}
	for p := range r.params {
		if c, ok := p.Type.Decl.In(pkg).(*ir.Component); ok && c == root && r.nodes[c] == nil {
			r.nodes[c] = bodyNodes(c.Stmts)
			r.handles = bodyHandles(c.Stmts)
		}
	}
	return r
}

// takes reports whether a test is handed an instance of comp in a build that
// renders it rather than roots at it.
func (r *testReach) takes(comp *ir.Component) bool {
	if r == nil || comp == r.root {
		return false
	}
	for p := range r.params {
		if p.Type.Decl.In(r.pkg) == comp {
			return true
		}
	}
	return false
}

// resolver answers what a test's select chain names.
type resolver struct {
	*testReach
	pkg *ir.Package
	// byHandle is every splice of a node by its handle, and rendered every
	// splice of a component a test takes in a build that renders it.
	byHandle map[*ir.Var][]*splicedInstance
	rendered map[*ir.Component][]*splicedInstance
	// funcCopies is what copies() gathers, once.
	funcCopies map[*ir.Func][]*ir.Func
}

// testParam is the test's instance e is, or nil.
func (r *resolver) testParam(e ir.Expr) *ir.Param {
	if id, ok := e.(*ir.Ident); ok {
		if p, ok := id.Sym.In(r.pkg).(*ir.Param); ok && r.params[p] {
			return p
		}
	}
	return nil
}

// instOf is what the splice made of the instance e names, or nil: for the
// root, whose members keep their names, and for anything not spliced.
func (r *resolver) instOf(e ir.Expr) *splicedInstance {
	e = unnarrowed(e)
	if p := r.testParam(e); p != nil {
		if c, _ := p.Type.Decl.In(r.pkg).(*ir.Component); c != nil && c != r.root {
			if copies := r.rendered[c]; len(copies) == 1 {
				return copies[0]
			}
		}
		return nil
	}
	if sel, ok := e.(*ir.Select); ok {
		copies := r.byHandle[r.nodeIn(sel.Operand, sel.Field)]
		if len(copies) == 1 {
			return copies[0]
		}
		return layerOf(copies, func(si *splicedInstance) bool { return si.comp == componentOf(r.pkg, sel) })
	}
	return nil
}

// layerOf is the one of copies that holds what is asked for, where they are
// the components one node was spliced from -- a wrapper and the component that
// is its root node, which the wrapper's handle was moved onto -- rather than
// one component rendered more than once.
func layerOf(copies []*splicedInstance, holds func(*splicedInstance) bool) *splicedInstance {
	var found *splicedInstance
	for _, si := range copies {
		if !holds(si) {
			continue
		}
		if found != nil {
			return nil
		}
		found = si
	}
	return found
}

// nodeIn is the handle of the node the instance x renders under the id, or
// nil.
func (r *resolver) nodeIn(x ir.Expr, id string) *ir.Var {
	if si := r.instOf(x); si != nil {
		return si.nodes[id]
	}
	if p := r.testParam(x); p != nil {
		if c, _ := p.Type.Decl.In(r.pkg).(*ir.Component); c != nil {
			if h := r.nodes[c][id]; h != nil {
				return h
			}
		}
		// A node passTestReach made one of the instance's own, reached
		// through the instances around it, carries an id nothing else does.
		var found *ir.Var
		for h := range r.byHandle {
			if h.Name == id {
				if found != nil {
					return nil
				}
				found = h
			}
		}
		return found
	}
	return nil
}

// instance is the test's instance a select chain is rooted at.
func (r *resolver) instance(e ir.Expr) *ir.Ident {
	for {
		switch x := e.(type) {
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		case *ir.Conversion:
			e = x.Operand
		case *ir.Ident:
			if r.testParam(x) != nil {
				return x
			}
			return nil
		default:
			return nil
		}
	}
}

// varAt is the inliner's: the copy of each var a splice made, by the handle
// that copy's node carries, which a read through a node of an instance names.
func repointTestReaches(pkg *ir.Package, reach *testReach, splices []splice, triggers map[*ir.Call]ir.Call, valueTriggers bool, varAt map[*ir.Var]map[string]*ir.Var, copyCells map[*ir.Var]copyCell) error {
	if len(reach.params) == 0 {
		return nil
	}
	r := &resolver{testReach: reach, pkg: pkg, byHandle: map[*ir.Var][]*splicedInstance{}, rendered: map[*ir.Component][]*splicedInstance{}}
	for _, sp := range splices {
		if sp.handle != nil {
			r.byHandle[sp.handle] = append(r.byHandle[sp.handle], sp.inst)
		}
		if reach.takes(sp.inst.comp) {
			r.rendered[sp.inst.comp] = append(r.rendered[sp.inst.comp], sp.inst)
		}
	}
	// Only a build rooted at a test's component is one its tests run
	// against. A build of the whole program emits no test, so a read it cannot
	// answer is left for the build that roots at the component to refuse.
	var bad error
	fail := func(e ir.Expr, format string, args ...any) {
		if bad == nil && reach.root != nil {
			bad = fmt.Errorf("%s: %s", exprPos(e), fmt.Sprintf(format, args...))
		}
	}
	// Each trigger call's receiver as the test's earlier passes left it,
	// which is what an event restored to it is raised on.
	receivers := map[*ir.Call]ir.Expr{}
	for call := range triggers {
		if call.Func.In(pkg) != nil && call.Func.In(pkg).Trigger != "" && len(call.Args) > 0 {
			receivers[call] = call.Args[0].Value
		}
	}
	// A node passTestReach flattened onto the test's own instance is named
	// there by the id it renamed the node to, which only it carries
	// (`c.name__reach0`): the handle of that name, where one has it.
	byName := map[string]*ir.Var{}
	for h := range varAt {
		if _, dup := byName[h.Name]; dup {
			byName[h.Name] = nil
			continue
		}
		byName[h.Name] = h
	}
	// varThrough is the copy of a var the splice of the node op names made.
	varThrough := func(op *ir.Select, field string) *ir.Var {
		var h *ir.Var
		if osi := r.instOf(op.Operand); osi != nil {
			h = osi.handles[op.Field]
		} else if id, ok := op.Operand.(*ir.Ident); ok && r.testParam(id) != nil {
			h = r.handles[op.Field]
			if h == nil {
				h = byName[op.Field]
			}
		}
		return varAt[h][field]
	}
	for _, fn := range pkg.Funcs {
		if fn == nil || !fn.IsTest {
			continue
		}
		_ = ir.Rewrite(fn.Block, func(n ir.Node) (ir.Node, error) {
			switch x := n.(type) {
			case *ir.Binary:
				if lit := r.droppedNullTest(x); lit != nil {
					return lit, ir.SkipDir
				}
			case *ir.Call:
				r.repointCall(x, fail)
			case *ir.Select:
				// `c.one.box.value`, a var read through a node of the
				// instance -- an unbound two-way prop's cell, or a var of an
				// instance passTestReach flattened (`c.k__reach0.count`) --
				// is the copy the splice of that node made, which the
				// instance holds. A var of an instance test reach recorded
				// is read through its record below, which knows where the
				// program keeps it: an instance spliced into a component
				// made a runtime record holds it in the record
				// (test_reach_library_sites.txtar's `c.b.hits`).
				if op, ok := x.Operand.(*ir.Select); ok && !r.instOf(op).holds(x.Field) {
					if c := varThrough(op, x.Field); c != nil {
						if inst := r.instance(op); inst != nil {
							return &ir.Select{AST: x.AST, Type: x.Type, Operand: inst, Field: c.Name}, ir.SkipDir
						}
					}
				}
				si := r.instOf(x.Operand)
				if si == nil {
					if e, err := r.cellRead(x, varThrough, copyCells); err != nil {
						fail(x, "%s", err)
						return n, nil
					} else if e != nil {
						return e, ir.SkipDir
					}
					r.refuseUnspliced(x.Operand, x.Field, fail)
					return n, nil
				}
				if h := si.nodes[x.Field]; h != nil && h == si.self {
					return x.Operand, nil
				}
				if v := si.vars[x.Field]; v != nil {
					return &ir.Ident{Name: v.Name, Type: x.Type, Sym: ir.SymRef(v)}, ir.SkipDir
				}
				if e := si.props[x.Field]; e != nil && si.nodes[x.Field] == nil {
					return ir.CloneExprSharingDecls(e), ir.SkipDir
				}
				if h := si.nodes[x.Field]; h != nil && len(r.byHandle[h]) == 0 {
					return &ir.Select{AST: x.AST, Type: x.Type, Operand: r.instance(x), Field: h.Name, Ref: x.Ref}, ir.SkipDir
				}
				if r.dropped(si, x.Field) && x.Type != nil && x.Type.Kind == ir.TypeList {
					return &ir.ListLit{Type: x.Type}, ir.SkipDir
				}
			}
			return n, nil
		})
	}
	restoreUnreachedTriggers(pkg, reach.root, triggers, receivers, valueTriggers, fail)
	return bad
}

// repointCall points a method called through a spliced instance at the
// method's clone, called as the instance's own -- and again where that
// instance was itself spliced: a select's trigger copied onto the chooser
// that renders it, and onto what renders the chooser, `c.inner.pick.change`.
func (r *resolver) repointCall(c *ir.Call, fail func(ir.Expr, string, ...any)) {
	for range 16 {
		was := c.Func.In(r.pkg)
		r.repointCallOnce(c, fail)
		if c.Func.In(r.pkg) == was {
			// A copy a later splice copied again -- the trigger a select's
			// splice copied onto chooser, and chooser's splice onto what
			// renders it -- where the test names the node itself, as one
			// flattened onto the root: the one copy of the copy.
			next := r.copies()[c.Func.In(r.pkg)]
			if len(next) != 1 && c.Func.In(r.pkg) != nil && c.Func.In(r.pkg).Trigger != "" {
				next = r.keptCopies(c.Func.In(r.pkg))
			}
			if len(next) == 1 && c.Func.In(r.pkg) != nil {
				if r.onModel(next[0]) {
					r.onInstance(c)
				}
				c.Func = ir.RefTo(next[0])
				continue
			}
			return
		}
	}
}

// keptCopies is each trigger of the root or the package copied from fn,
// through any number of splices (FuncLowering.CopyOf), where fn itself is in
// no component the build keeps: a select's trigger copied onto the wrapper
// passImplicitState put around it, and the wrapper's onto the root, by
// splices whose handles were made fresh, so neither recorded the copy by the
// handle the test reads.
func (r *resolver) keptCopies(fn *ir.Func) []*ir.Func {
	if r.onModel(fn) || slices.ContainsFunc(r.pkg.Components, func(c *ir.Component) bool { return slices.Contains(c.Funcs, fn) }) {
		return nil
	}
	var out []*ir.Func
	var kept []*ir.Func
	if r.root != nil {
		kept = r.root.Funcs
	}
	for _, k := range slices.Concat(kept, r.pkg.Funcs) {
		for f := k.Lowered.CopyOf; f != nil; f = f.Lowered.CopyOf {
			if f == fn {
				out = append(out, k)
				break
			}
		}
	}
	return out
}

// onModel reports whether fn is a function of the root or of the package,
// which a test calls on the instance it holds: a menu item's `@select {
// dexesAsk.refresh() }`, which a test's read of the menu's items copies, came
// out as `c.refresh__inst12(c.dexesAsk)`, handed the node a field the Model
// does not hold where its receiver is the Model itself
// (cmd/sngl/testdata/menu_item_calls_its_window_node_runs.txt).
func (r *resolver) onModel(fn *ir.Func) bool {
	return r.root != nil && slices.Contains(r.root.Funcs, fn) || slices.Contains(r.pkg.Funcs, fn)
}

// onInstance hands c's receiver the test's instance its receiver is read
// through, where it hands one.
func (r *resolver) onInstance(c *ir.Call) {
	switch {
	case c.Receiver != nil:
		if inst := r.instance(c.Receiver); inst != nil {
			c.Receiver = inst
		}
	case len(c.Args) > 0 && len(c.Func.In(r.pkg).Params) > 0 && c.Func.In(r.pkg).Params[0].Receiver:
		if inst := r.instance(c.Args[0].Value); inst != nil {
			c.Args = slices.Clone(c.Args)
			c.Args[0].Value = inst
		}
	}
}

// copies is every func a splice copied, and the copies each splice made.
func (r *resolver) copies() map[*ir.Func][]*ir.Func {
	if r.funcCopies == nil {
		r.funcCopies = map[*ir.Func][]*ir.Func{}
		for _, sis := range slices.Concat(slices.Collect(maps.Values(r.byHandle)), slices.Collect(maps.Values(r.rendered))) {
			for _, si := range sis {
				for from, to := range si.funcs {
					if !slices.Contains(r.funcCopies[from], to) {
						r.funcCopies[from] = append(r.funcCopies[from], to)
					}
				}
			}
		}
	}
	return r.funcCopies
}

func (r *resolver) repointCallOnce(c *ir.Call, fail func(ir.Expr, string, ...any)) {
	if c.Func.In(r.pkg) == nil || c.Event != "" {
		return
	}
	recv, asArg := c.Receiver, false
	if recv == nil && len(c.Args) > 0 && len(c.Func.In(r.pkg).Params) > 0 && c.Func.In(r.pkg).Params[0].Receiver {
		recv, asArg = c.Args[0].Value, true
	}
	if recv == nil {
		return
	}
	si := r.instOf(recv)
	if si == nil {
		r.refuseUnspliced(recv, c.Func.In(r.pkg).Name, fail)
		return
	}
	clone := si.funcs[c.Func.In(r.pkg)]
	if clone == nil {
		// A component copied for one site (passTestReach) holds a copy of
		// each of its funcs, which a test still names by the original.
		for from, to := range si.funcs {
			if from.Name == c.Func.In(r.pkg).Name {
				clone = to
			}
		}
	}
	if clone == nil {
		return
	}
	c.Func = ir.RefTo(clone)
	// A clone spliced into the package body is no method of anything any
	// more (dropReceiver), and is called with nothing in the receiver's place.
	if len(clone.Params) == 0 || !clone.Params[0].Receiver {
		c.Receiver = nil
		if asArg {
			c.Args = slices.Delete(slices.Clone(c.Args), 0, 1)
		}
		return
	}
	var inst ir.Expr = r.instance(recv)
	// A node an instance that was itself spliced renders, `c.inner.pick`:
	// the clone is that instance's method, which its own splice copied
	// again, so the call is the instance's for repointCall's next step --
	// unless the clone is already the Model's (onModel), whose receiver is
	// the test's instance.
	if sel, ok := unnarrowed(recv).(*ir.Select); ok && r.instOf(sel.Operand) != nil && !r.onModel(clone) {
		inst = sel.Operand
	}
	if asArg {
		c.Args[0].Value = inst
	} else {
		c.Receiver = inst
	}
}

// cellRead is a test's read of a var through one copy of a spliced instance
// whose vars are a cell per copy -- `c.r[1].taps` -- as the copy reads it:
// its cell under the copy's key, or the var's initializer where nothing wrote
// one. Nil where x is no such read.
func (r *resolver) cellRead(x *ir.Select, varThrough func(*ir.Select, string) *ir.Var, copyCells map[*ir.Var]copyCell) (ir.Expr, error) {
	operand := unnarrowed(x.Operand)
	var idxs []ir.Expr
	for ix, ok := operand.(*ir.Index); ok; ix, ok = operand.(*ir.Index) {
		idxs = append([]ir.Expr{ix.Idx}, idxs...)
		operand = unnarrowed(ix.Operand)
	}
	var v *ir.Var
	if si := r.instOf(operand); si != nil {
		v = si.vars[x.Field]
	}
	if op, ok := operand.(*ir.Select); ok && v == nil {
		v = varThrough(op, x.Field)
	}
	cell, ok := copyCells[v]
	if !ok || len(idxs) != len(cell.loops) {
		return nil, nil
	}
	init := cell.start
	if init == nil {
		init = ir.ZeroExpr(x.Type)
	}
	inst := r.instance(operand)
	owner := componentOf(r.pkg, inst)
	if owner == nil {
		return nil, nil
	}
	env := loopBindings(r.pkg, cell.loops, idxs)
	start := rebaseOnInstanceUnder(r.pkg, ir.CloneExprSharingDecls(init), owner, inst, env)
	if start == nil {
		return nil, fmt.Errorf("`%s` starts from what the copy was handed, which a test cannot name; read it once the copy has written it", x.Field)
	}
	key := ir.CopyKey(idxs)
	if Keyed(cell.loops) {
		key = nil
		for i, fs := range cell.loops {
			var part ir.Expr = &ir.Conversion{Type: ir.TypString, Operand: idxs[i]}
			if fs.Identity != nil {
				// The copy at the test's index, known by its identity: what
				// the loop's identity reads of the element there.
				if part = rebaseOnInstanceUnder(r.pkg, ir.CloneExprSharingDecls(fs.Identity), owner, inst, env); part == nil {
					return nil, fmt.Errorf("`%s` is kept by the identity of its copy, which a test cannot name here", x.Field)
				}
			}
			if key == nil {
				key = part
				continue
			}
			key = &ir.Binary{Type: ir.TypString, Op: ast.BinAdd, Left: &ir.Binary{Type: ir.TypString, Op: ast.BinAdd, Left: key, Right: stringLit(IdentitySep)}, Right: part}
		}
	}
	return cellGet(v, start, key), nil
}

// refuseUnspliced reports a test reaching through x for a member of a
// component nothing spliced: one built at run time, or one the program
// renders more than once, neither of which a select can name one instance of.
func (r *resolver) refuseUnspliced(x ir.Expr, member string, fail func(ir.Expr, string, ...any)) {
	comp := componentOf(r.pkg, x)
	x = unnarrowed(x)
	if comp == nil || comp == r.root || !reachesInto(comp, member) {
		return
	}
	if r.testParam(x) != nil {
		return
	}
	sel, ok := x.(*ir.Select)
	if !ok {
		return
	}
	h := r.nodeIn(sel.Operand, sel.Field)
	if h == nil {
		return
	}
	if len(r.byHandle[h]) > 1 {
		fail(x, "`#%s` is rendered more than once, so a test cannot say which copy's %s it means; give each copy its own id", h.WrittenName(), member)
		return
	}
	if !r.instanceState {
		fail(x, "`#%s` is a recursion on this target, which keeps no state of an instance's own, so there is no one instance whose %s a test can reach", h.WrittenName(), member)
	}
}

// reachesInto reports whether member names something comp declares that a
// splice would have moved: a var, a func or a node its body renders.
func reachesInto(comp *ir.Component, member string) bool {
	if len(comp.Stmts) == 0 {
		return false
	}
	for _, v := range comp.Vars {
		if v.Name == member {
			return true
		}
	}
	for _, f := range comp.Funcs {
		if f.Name == member {
			return true
		}
	}
	_, ok := bodyNodes(comp.Stmts)[member]
	return ok
}

func exprPos(e ir.Expr) string {
	switch x := e.(type) {
	case *ir.Select:
		if x.AST != nil {
			return x.AST.Pos.String()
		}
	case *ir.Ident:
		if x.AST != nil {
			return x.AST.Pos.String()
		}
	case *ir.Call:
		if x.AST != nil {
			return x.AST.Pos.String()
		}
	}
	return "<unknown>"
}

// unnarrowed is e without the conversion a null test narrows an option ref
// by, which names the same instance.
func unnarrowed(e ir.Expr) ir.Expr {
	for conv, ok := e.(*ir.Conversion); ok; conv, ok = e.(*ir.Conversion) {
		e = conv.Operand
	}
	return e
}

// dropped reports whether id names a node the component's body writes that
// this splice of it does not hold: the fallback of a slot its call site
// filled, which renders nowhere in this instance.
func (r *resolver) dropped(si *splicedInstance, id string) bool {
	if _, kept := si.nodes[id]; kept {
		return false
	}
	_, declared := bodyNodes(si.comp.Stmts)[id]
	return declared
}

// droppedNullTest is the answer to a null test of a node the splice dropped,
// or nil: it is never rendered, so it is null.
func (r *resolver) droppedNullTest(b *ir.Binary) *ir.Literal {
	if b.Op != ast.BinEq && b.Op != ast.BinNeq {
		return nil
	}
	ref, other := b.Left, b.Right
	if isNullLit(ref) {
		ref, other = other, ref
	}
	sel, ok := unnarrowed(ref).(*ir.Select)
	if !ok || !isNullLit(other) {
		return nil
	}
	si := r.instOf(sel.Operand)
	if si == nil || !r.dropped(si, sel.Field) {
		return nil
	}
	return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(b.Op == ast.BinEq)}
}

func isNullLit(e ir.Expr) bool {
	lit, ok := unnarrowed(e).(*ir.Literal)
	return ok && lit.Type != nil && lit.Type.Kind == ir.TypeNull
}

// instanceReceiver is recv read through the instance fn is a method of, where
// fn is a method of a component built at run time (nameInstance), or nil.
func instanceReceiver(pkg *ir.Package, fn *ir.Func, recv ir.Expr) ir.Expr {
	if recv == nil || !slices.ContainsFunc(pkg.Components, func(c *ir.Component) bool {
		return ir.RuntimeInstance(pkg, c) && slices.Contains(c.Funcs, fn)
	}) {
		return nil
	}
	return nameInstance(pkg, fn, recv)
}

// nameInstance gives the node building the component fn is a method of an id
// of its own, beside the one the test reaches the node by, and answers recv
// read through it, or nil where no one node builds it: a wrapper
// passImplicitState put in a select's place moved the select's `#id` onto the
// select, and the wrapper's instance, whose method the trigger is, had none,
// so no Model field held it for a test to call through. Its own, because the
// select's is its widget's: gtk4 holds that as `__named_<id>` too.
func nameInstance(pkg *ir.Package, fn *ir.Func, recv ir.Expr) ir.Expr {
	// One copy a loop renders, `c.pick[1]`, is that copy of the instances.
	var at []*ir.Index
	e := unnarrowed(recv)
	for {
		ix, ok := e.(*ir.Index)
		if !ok {
			break
		}
		at = append(at, ix)
		e = unnarrowed(ix.Operand)
	}
	sel, ok := e.(*ir.Select)
	if !ok {
		return nil
	}
	var sites []*ir.NodeInst
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if ni, ok := n.(*ir.NodeInst); ok && ni.Component.In(pkg) != nil && slices.Contains(ni.Component.In(pkg).Funcs, fn) {
			sites = append(sites, ni)
		}
		return nil
	})
	id := sel.Field + "__state"
	if len(sites) != 1 || sites[0].ID != "" && sites[0].ID != id {
		return nil
	}
	sites[0].ID = id
	read := *sel
	read.Field = id
	t := sites[0].Component.In(pkg).SymType()
	for range at {
		t = ir.ListOf(t)
	}
	read.Type = t
	out := ir.Expr(&read)
	for _, a := range slices.Backward(at) {
		ix := *a
		ix.Operand = out
		t = t.Elems[0]
		ix.Type = t
		out = &ix
	}
	return out
}

// throughCopy reports whether e reads one copy of what a loop renders.
func throughCopy(e ir.Expr) bool {
	found := false
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if _, ok := x.(*ir.Index); ok {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// unreachedTrigger says a test's raise of event, which the target overrides,
// reaches no node: there is no invoker to fall back to that takes what the
// override takes.
func unreachedTrigger(event string) string {
	return fmt.Sprintf("the test raises `%s` through the target's override of the event, which a test reaches on this target only where no loop repeats the node, nor an instance built at run time holds it inside another (#318)", event)
}

// restoreUnreachedTriggers handles each trigger call whose copy is no method
// of the component the test is rooted at, nor a function of the package. One
// a component built at run time holds -- the wrapper gtk4 puts a select in
// under a reactive `if` -- is called through the instance the Model holds.
// Any other is refused (unreachedTrigger), and given back the event the test
// wrote so the rest of the build reads as written.
func restoreUnreachedTriggers(pkg *ir.Package, root *ir.Component, triggers map[*ir.Call]ir.Call, receivers map[*ir.Call]ir.Expr, valueTriggers bool, fail func(ir.Expr, string, ...any)) {
	for call, was := range triggers {
		fn := call.Func.In(pkg)
		if fn == nil || fn.Trigger == "" || slices.Contains(pkg.Funcs, fn) || root != nil && slices.Contains(root.Funcs, fn) {
			continue
		}
		// A method of a component built at run time, called through the
		// node's `#id`, is reached through the instance the Model holds,
		// as a test's `c.b.reset()` is (codegen.LowerInstanceReads).
		if r := instanceReceiver(pkg, fn, receivers[call]); r != nil {
			if call.Receiver == nil && len(call.Args) > 0 && len(fn.Params) > 0 && fn.Params[0].Receiver {
				call.Args = slices.Clone(call.Args)
				call.Args[0].Value = r
			} else {
				call.Receiver = r
			}
			continue
		}
		// The target overrides the event, and its invoker, which the event
		// restored would reach, takes what the target's control takes: a
		// typed select's took its value as a label, and the test did not
		// compile, or chose nothing.
		// A target whose test raises the event with the value itself
		// (ValueTriggers) reaches the node the event names, but not one
		// copy of the ones a loop renders: android's raise of `c.row[1]`'s
		// select chose nothing.
		if !valueTriggers || throughCopy(receivers[call]) {
			fail(call, "%s", unreachedTrigger(fn.Trigger))
		}
		*call = was
		if r, ok := receivers[call]; ok {
			call.Receiver = r
		}
	}
}

// holds reports whether si, an instance test reach recorded, holds a var
// named field of its own.
func (si *splicedInstance) holds(field string) bool {
	return si != nil && si.vars[field] != nil
}
