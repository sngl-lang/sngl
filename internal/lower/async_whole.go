package lower

import (
	"maps"
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// shows is whether a body writes a node.
type stateUse struct {
	reads, writes map[*ir.Var]bool
	shows         bool
}

func (u stateUse) mutates() bool { return u.shows || len(u.writes) > 0 }

func (u stateUse) add(o stateUse) stateUse {
	for v := range o.reads {
		u.reads[v] = true
	}
	for v := range o.writes {
		u.writes[v] = true
	}
	u.shows = u.shows || o.shows
	return u
}

func newStateUse() stateUse {
	return stateUse{reads: map[*ir.Var]bool{}, writes: map[*ir.Var]bool{}}
}

func (st *offloadState) stateOf(e ir.Expr) *ir.Var {
	for e != nil {
		switch x := e.(type) {
		case *ir.Ident:
			v, _ := x.Sym.In(st.pkg).(*ir.Var)
			if st.state[v] {
				return v
			}
			return nil
		case *ir.Select:
			if id, ok := x.Operand.(*ir.Ident); ok {
				if p, ok := id.Sym.In(st.pkg).(*ir.Param); ok {
					return st.captured[closureField{p, x.Field}]
				}
			}
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		case *ir.Conversion:
			e = x.Operand
		case *ir.Unary:
			e = x.Operand
		default:
			return nil
		}
	}
	return nil
}

type closureField struct {
	state *ir.Param
	field string
}

func (st *offloadState) findState() {
	st.state, st.captured = programVars(st.pkg), map[closureField]*ir.Var{}
	for fn, caps := range st.pkg.LiftedCaptures {
		for sym, field := range caps {
			if v, ok := sym.(*ir.Var); ok && st.state[v] && len(fn.Params) > 0 {
				st.captured[closureField{fn.Params[0], field}] = v
			}
		}
	}
}

func (st *offloadState) useOf(root any) stateUse { return st.use(root, map[*ir.Func]bool{}) }

func (st *offloadState) use(root any, seen map[*ir.Func]bool) stateUse {
	u := newStateUse()
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			for _, fn := range st.calledBy(x) {
				if fn != nil && !seen[fn] {
					seen[fn] = true
					u.add(st.use(fn.Block, seen))
				}
			}
		case *ir.Assign:
			u.shows = u.shows || writesNodeProp(x)
		case ir.Expr:
			if v := st.stateOf(x); v != nil {
				u.reads[v] = true
			}
		}
		for _, place := range placesWritten(st.pkg, n) {
			if v := st.stateOf(place); v != nil {
				u.writes[v] = true
			}
		}
		return nil
	})
	return u
}

func (st *offloadState) calledBy(c *ir.Call) []*ir.Func {
	if fn := c.Func.In(st.pkg); fn != nil {
		return []*ir.Func{fn}
	}
	switch x := c.Callee.(type) {
	case *ir.Lambda:
		return []*ir.Func{x.Func}
	case *ir.Closure:
		return []*ir.Func{x.Func.In(st.pkg)}
	}
	if k, ok := ir.CalleeSlotKey(c.Callee); ok && st.pts != nil {
		return st.pts.Candidates(k)
	}
	return nil
}

// Split, a literal its caller waits for would end at its first wait.
func awaitedLiterals(pkg *ir.Package) map[*ir.Func]bool {
	out := map[*ir.Func]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Closure:
			if ir.WaitedFor(x.Type) {
				out[x.Func.In(pkg)] = true
			}
		case *ir.Lambda:
			if ir.WaitedFor(x.Type) {
				out[x.Func] = true
			}
		}
		return nil
	})
	return out
}

func (st *offloadState) runByTests(awaited map[*ir.Func]bool, whole []*ir.Func, split map[*ir.Func]bool) map[*ir.Func]bool {
	out := map[*ir.Func]bool{}
	for _, fn := range whole {
		if fn.IsTest || ir.TakesTest(fn) || !awaited[fn] && fn.IsAsync && returnsNothing(fn) && !split[fn] {
			out[fn] = true
			_ = ir.Walk(fn.Block, func(n ir.Node) error {
				switch x := n.(type) {
				case *ir.Lambda:
					out[x.Func] = true
				case *ir.Closure:
					out[x.Func.In(st.pkg)] = true
				}
				return nil
			})
		}
	}
	return out
}

func (st *offloadState) namesOf(root any, f func(*ir.Ident, *ir.Func)) {
	_ = ir.Walk(root, func(n ir.Node) error {
		id, ok := n.(*ir.Ident)
		if !ok || !ir.WaitedFor(id.Type) {
			return nil
		}
		if fn, ok := id.Sym.In(st.pkg).(*ir.Func); ok && fn.IsAsync {
			if _, declared := st.owners[fn]; declared {
				f(id, fn)
			}
		}
		return nil
	})
}

func (st *offloadState) postOffLoop(entries []*ir.Func) error {
	var failed error
	name := func(id *ir.Ident, fn *ir.Func) {
		if failed != nil || !st.useOf(fn.Block).mutates() && !returnsNothing(fn) {
			return
		}
		var cp *ir.Func
		if cp, failed = st.offCopy(fn); failed == nil {
			id.Name, id.Sym = cp.Name, ir.SymRef(cp)
		}
	}
	for _, fn := range entries {
		st.namesOf(fn.Block, name)
	}
	for _, fn := range st.whole {
		st.namesOf(st.bodies[fn], name)
	}
	for _, fn := range st.offLoop {
		st.namesOf(fn.Block, name)
	}
	for _, o := range ir.Owners(st.pkg) {
		for _, v := range o.Vars {
			st.namesOf(v.Init, name)
		}
		st.namesOf(o.Stmts(), name)
	}
	if failed != nil {
		return failed
	}
	for _, fn := range st.offLoop {
		if err := st.postWrites(fn); err != nil {
			return err
		}
	}
	return nil
}

func (st *offloadState) offCopy(fn *ir.Func) (*ir.Func, error) {
	if cp := st.offs[fn]; cp != nil {
		return cp, nil
	}
	cp := st.copyOf(fn, "__off")
	st.offs[fn], st.offs[cp] = cp, cp
	return cp, st.postWrites(cp)
}

// postWrites posts what fn, run whole on a goroutine, writes: what its caller
// does next is posted after it.
func (st *offloadState) postWrites(fn *ir.Func) error {
	if err := st.unpostable(fn, map[*ir.Func]bool{}); err != nil {
		return err
	}
	var failed error
	st.callsMade(fn, func(c *ir.Call, callee *ir.Func, _ bool) {
		if failed != nil || !st.callWaits(c) {
			return
		}
		var cp *ir.Func
		if cp, failed = st.offCopy(callee); failed == nil {
			c.Func = ir.RefTo(cp)
		}
	})
	if failed != nil {
		return failed
	}
	w := &offLoopWrites{pkg: st.pkg, n: st.posts, writes: func(s ir.Stmt) bool { return !st.stmtWaits(s) && st.writesItself(s) }}
	fn.Block = w.block(fn.Block)
	st.posts = w.n
	return nil
}

// A post is still to come when fn reads what it wrote, or wants what a function
// answers as it writes.
func (st *offloadState) unpostable(fn *ir.Func, seen map[*ir.Func]bool) error {
	if seen[fn] {
		return nil
	}
	seen[fn] = true
	if at := st.readsItsWrite(fn.Block, map[*ir.Var]bool{}, map[*ir.Func]bool{fn: true}); at != nil {
		return ir.Decline(st.platform, "%s: this reads what the function wrote before it, and a function that waits and is called through a value or from one writes on %s only once it has ended: read it first, or keep it in a local", *at, platformOrThis(st.platform))
	}
	var failed error
	st.callsMade(fn, func(c *ir.Call, callee *ir.Func, stands bool) {
		switch {
		case failed != nil:
		case st.callWaits(c):
			failed = st.unpostable(callee, seen)
		case !stands:
			failed = ir.Decline(st.platform, "%s: %s writes the program's state for its value, in a function that waits and is called through a value or from one, which %s cannot do from there: call it before", waitingCallPos(st.pkg, &ir.CallStmt{Call: c}), callee.Name, platformOrThis(st.platform))
		}
	})
	return failed
}

func (st *offloadState) callsMade(fn *ir.Func, f func(c *ir.Call, callee *ir.Func, stands bool)) {
	stands := map[*ir.Call]bool{}
	_ = ir.Walk(fn.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.CallStmt:
			stands[x.Call] = true
		case *ir.Call:
			callee := x.Func.In(st.pkg)
			if _, declared := st.owners[callee]; declared && st.useOf(callee.Block).mutates() {
				f(x, callee, stands[x])
			}
		}
		return nil
	})
}

func (st *offloadState) writesItself(s ir.Stmt) bool {
	switch n := s.(type) {
	case *ir.CallStmt:
		return st.useOf(n).mutates()
	case *ir.Assign, *ir.Toggle:
		return writesNodeProp(n) || slices.ContainsFunc(placesWritten(st.pkg, n), func(e ir.Expr) bool { return st.stateOf(e) != nil })
	}
	return false
}

func (st *offloadState) readsItsWrite(block []ir.Stmt, written map[*ir.Var]bool, seen map[*ir.Func]bool) *ast.Pos {
	for i, s := range block {
		if i > 0 && followsWrite(st.pkg, s) {
			continue
		}
		if n, ok := s.(*ir.For); ok {
			for v := range st.useOf(n).writes {
				written[v] = true
			}
		}
		for _, e := range st.evaluates(s) {
			if st.readsAny(e, written, seen) {
				at := waitingCallPos(st.pkg, s)
				return &at
			}
		}
		for _, b := range ir.TransparentBlocks(s) {
			if at := st.readsItsWrite(*b, written, seen); at != nil {
				return at
			}
		}
		for v := range st.useOf(s).writes {
			written[v] = true
		}
	}
	return nil
}

func (st *offloadState) readsAny(e ir.Expr, written map[*ir.Var]bool, seen map[*ir.Func]bool) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			waits := st.callWaits(x)
			for _, fn := range st.calledBy(x) {
				if fn == nil || seen[fn] {
					continue
				}
				if waits {
					seen[fn] = true
					found = found || st.readsItsWrite(fn.Block, maps.Clone(written), seen) != nil
					delete(seen, fn)
					continue
				}
				for v := range st.useOf(fn.Block).reads {
					found = found || written[v]
				}
			}
		case ir.Expr:
			found = found || written[st.stateOf(x)]
		}
		return nil
	})
	return found
}

// evaluates is what a post of s leaves on the goroutine.
func (st *offloadState) evaluates(s ir.Stmt) []ir.Expr {
	switch n := s.(type) {
	case *ir.Assign:
		return []ir.Expr{n.Value}
	case *ir.LocalVar:
		return []ir.Expr{n.Init}
	case *ir.Return:
		return []ir.Expr{n.Value}
	case *ir.If:
		return []ir.Expr{n.Cond}
	case *ir.Match:
		return n.Heads()
	case *ir.For:
		return []ir.Expr{n.Iter}
	case *ir.CallStmt:
		if !st.callWaits(n.Call) {
			var out []ir.Expr
			for _, a := range n.Call.Args {
				if st.stateOf(a.Value) == nil || mutatingCallReceiver(st.pkg, n.Call) != a.Value {
					out = append(out, a.Value)
				}
			}
			return out
		}
		return []ir.Expr{n.Call}
	}
	return nil
}
