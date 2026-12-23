package lower

import (
	"duckfam.us/sngl/ir"
)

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
		if fn, ok := id.Sym.In(st.pkg).(*ir.Func); ok && (fn.IsAsync || st.touchesOff(fn)) {
			if _, declared := st.owners[fn]; declared {
				f(id, fn)
			}
		}
		return nil
	})
}

func (st *offloadState) runOffLoop(entries []*ir.Func) {
	name := func(id *ir.Ident, fn *ir.Func) {
		if st.needsOff(fn) {
			cp := st.offCopy(fn)
			id.Name, id.Sym = cp.Name, ir.SymRef(cp)
		}
	}
	for _, fn := range entries {
		st.namesOf(fn.Block, name)
	}
	for _, fn := range st.whole {
		st.namesOf(st.bodies[fn], name)
		if !st.testRun[fn] {
			st.namesOf(fn.Block, name)
		}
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
	for _, fn := range st.offLoop {
		st.runBody(fn)
	}
}

func (st *offloadState) offCopy(fn *ir.Func) *ir.Func {
	if cp := st.offs[fn]; cp != nil {
		return cp
	}
	cp := fn
	if !st.onlyOff[fn] {
		cp = st.copyOf(fn, "__off")
	}
	cp.OffLoop = true
	st.offs[fn], st.offs[cp] = cp, cp
	st.runWhole(cp.Block)
	st.runOnLoop(cp)
	return cp
}

func (st *offloadState) runWhole(block []ir.Stmt) {
	_ = ir.Walk(block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			callee := x.Func.In(st.pkg)
			if _, declared := st.owners[callee]; declared && st.callWaits(x) && st.needsOff(callee) {
				x.Func = ir.RefTo(st.offCopy(callee))
			}
		}
		return nil
	})
}

func (st *offloadState) runBody(fn *ir.Func) {
	st.runWhole(fn.Block)
	st.runOnLoop(fn)
}

// awaitedIn runs whole each literal of block a caller waits for, which a copy
// has of its own (plan found the original's).
func (st *offloadState) awaitedIn(block []ir.Stmt) {
	_ = ir.Walk(block, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && ir.WaitedFor(l.Type) && !st.handedOver(l.Func.Block) && (st.blockWaits(l.Func.Block) || st.touchesOff(l.Func)) {
			st.runBody(l.Func)
		}
		return nil
	})
}

func (st *offloadState) handedOver(block []ir.Stmt) bool {
	found := false
	_ = ir.Walk(block, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && c.Func.In(st.pkg) != nil && c.Func.In(st.pkg).Intrinsic == AsyncRunIntrinsic {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// runLiterals runs whole each literal e, which a goroutine evaluates, calls
// for what it does.
func (st *offloadState) runLiterals(e ir.Expr) {
	_ = ir.Walk(e, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			if l, ok := x.Callee.(*ir.Lambda); ok && returnsNothing(l.Func) && !st.handedOver(l.Func.Block) {
				st.runBody(l.Func)
			}
		}
		return nil
	})
}

// A caller may wait on a goroutine for a function that itself waits for
// nothing: one kept beside others that do.
func (st *offloadState) touchesOff(fn *ir.Func) bool {
	return !st.workOnLoop && len(fn.Block) > 0 && st.touches(fn.Block)
}

func (st *offloadState) needsOff(fn *ir.Func) bool {
	return st.offs[fn] != fn && (returnsNothing(fn) || !st.workOnLoop && st.touches(fn.Block))
}
