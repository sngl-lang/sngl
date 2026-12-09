package codegen

import (
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// ScheduledTimer is one placed timer primitive: the schedule it describes,
// read off the node where it was written.
//
// Collected here rather than lowered into a side list because a schedule is
// only special to the three platforms that emit one. html, fyne and gtk4
// override `timer` with an `effect` and never see a ScheduledTimer at all,
// which is the shape the rest of the compiler should have: a family is
// codegen's to make special.
type ScheduledTimer struct {
	Interval ir.Expr
	// Enabled is the primitive's own gate ANDed with the conditions of every
	// `if` it was written inside.
	Enabled ir.Expr
	Handler *ir.Func
	// Pre is what Interval and Enabled read that the view computes ahead of
	// the timer (readAhead): a gate folded from an `if` whose condition a
	// lowering hoisted a temp out of. A target arming its schedules outside
	// the view computes these before it asks them.
	Pre []ir.Stmt
}

// CollectTimers is every schedule a statement list describes, in the order
// the tree holds them.
//
// The gate chain is how a timer keeps the meaning of where it was written on
// a target that has no tree to read at run time: bubbletea arms its schedules
// from Init(), outside the view entirely, so a timer under a branch has to
// carry that branch as an expression. A loop body is not walked: a
// timer there is a schedule per iteration, which stands in the tree as the node
// it is for a target that runs its loops, and is CollectLoopTimers' for one
// that arms schedules outside the tree.
//
// A primitive with no @tick handler describes no schedule and is skipped: the
// interval would arm a deadline with nothing to run.
//
// A window is not descended into. ir.Owners reports one as an owner in its own
// right, so every caller reaches a window's body on its own turn, and
// descending here would collect its schedules a second time.
func CollectTimers(pkg *ir.Package, stmts []ir.Stmt) []ScheduledTimer {
	var out []ScheduledTimer
	collectTimers(pkg, stmts, nil, nil, &out)
	return out
}

// collectTimers walks stmts under gates; computed is as collectLoopTimers'.
func collectTimers(pkg *ir.Package, stmts []ir.Stmt, gates []ir.Expr, computed []ir.Stmt, out *[]ScheduledTimer) {
	for _, s := range stmts {
		if computes(pkg, s) {
			computed = append(computed[:len(computed):len(computed)], s)
			continue
		}
		switch n := s.(type) {
		case *ir.NodeInst:
			if ir.IsTimerPrimitive(n.Component.In(pkg)) {
				if t, ok := timerOf(n, gates, computed); ok {
					*out = append(*out, t)
				}
				continue
			}
			collectTimers(pkg, n.Children, gates, computed, out)
		case *ir.If:
			collectTimers(pkg, n.Body, append(gates[:len(gates):len(gates)], n.Cond), computed, out)
			collectTimers(pkg, n.Else, append(gates[:len(gates):len(gates)], notExpr(n.Cond)), computed, out)
		case *ir.Match:
			for i, arm := range n.Arms {
				collectTimers(pkg, arm.Body, append(gates[:len(gates):len(gates)], n.Taken(i)), computed, out)
			}
		case *ir.SlotInst:
			collectTimers(pkg, n.Children, gates, computed, out)
		case *ir.ErrorBoundary:
			collectTimers(pkg, n.Children, gates, computed, out)
		}
	}
}

// LoopTimer is a schedule written under loops: one per copy of them, which
// CollectTimers leaves standing in the tree for a target that runs its loops.
// Loops are the enclosing view loops, outermost first.
type LoopTimer struct {
	ScheduledTimer
	Loops []*ir.For
	// Pre is, for each of Loops, what its Iter reads that the view computes
	// ahead of it: a temp a lowering hoisted out of the iteration (NoTernary's
	// `var __ltN` and the value-only if assigning it, as a conditional `tab`
	// among a `tabs`' items becomes) and whatever that temp reads in turn, in
	// the order written. A target arming its schedules outside the view walks
	// the loops again there, so it computes these first.
	Pre [][]ir.Stmt
}

// CollectLoopTimers is every schedule stmts describe under a loop, for a target
// that arms its schedules outside the tree and so has to keep one per copy of
// the loops around it. The gates are the conditions around it, inside the
// loops and out.
func CollectLoopTimers(pkg *ir.Package, stmts []ir.Stmt) []LoopTimer {
	var out []LoopTimer
	collectLoopTimers(pkg, stmts, nil, nil, nil, nil, &out)
	return out
}

// collectLoopTimers walks stmts under loops (each with its pre) and gates.
// computed is every statement before this point, in this list and around it,
// that the view runs to compute a value rather than to render (computes).
func collectLoopTimers(pkg *ir.Package, stmts []ir.Stmt, gates []ir.Expr, loops []*ir.For, pre [][]ir.Stmt, computed []ir.Stmt, out *[]LoopTimer) {
	for _, s := range stmts {
		if computes(pkg, s) {
			computed = append(computed[:len(computed):len(computed)], s)
			continue
		}
		switch n := s.(type) {
		case *ir.NodeInst:
			if ir.IsTimerPrimitive(n.Component.In(pkg)) {
				if t, ok := timerOf(n, gates, computed); ok && len(loops) > 0 {
					*out = append(*out, LoopTimer{ScheduledTimer: t, Loops: loops, Pre: pre})
				}
				continue
			}
			collectLoopTimers(pkg, n.Children, gates, loops, pre, computed, out)
		case *ir.For:
			collectLoopTimers(pkg, n.Body, gates, append(loops[:len(loops):len(loops)], n), append(pre[:len(pre):len(pre)], readAhead(computed, n.Iter)), computed, out)
		case *ir.If:
			collectLoopTimers(pkg, n.Body, append(gates[:len(gates):len(gates)], n.Cond), loops, pre, computed, out)
			collectLoopTimers(pkg, n.Else, append(gates[:len(gates):len(gates)], notExpr(n.Cond)), loops, pre, computed, out)
		case *ir.Match:
			for i, arm := range n.Arms {
				collectLoopTimers(pkg, arm.Body, append(gates[:len(gates):len(gates)], n.Taken(i)), loops, pre, computed, out)
			}
		case *ir.SlotInst:
			collectLoopTimers(pkg, n.Children, gates, loops, pre, computed, out)
		case *ir.ErrorBoundary:
			collectLoopTimers(pkg, n.Children, gates, loops, pre, computed, out)
		}
	}
}

// computes is whether a view runs s to compute a value rather than rendering
// it: a local's declaration, the value-only if or match NoTernary assigns it
// from, or a write of a local a lowering synthesized.
func computes(pkg *ir.Package, s ir.Stmt) bool {
	switch n := s.(type) {
	case *ir.LocalVar:
		return true
	case *ir.Assign:
		id, ok := n.Target.(*ir.Ident)
		if !ok {
			return false
		}
		v, ok := id.Sym.In(pkg).(*ir.Var)
		return ok && v.Synthesized
	}
	return ir.ComputesValue(s)
}

// readAhead is what of computed es need, in order: each statement writing a
// name one of es reads, and in turn each writing a name one of those reads.
func readAhead(computed []ir.Stmt, es ...ir.Expr) []ir.Stmt {
	need := map[string]bool{}
	for _, e := range es {
		if e != nil {
			readNames(e, need)
		}
	}
	var keep []ir.Stmt
	for _, s := range slices.Backward(computed) {
		if !writesAny(s, need) {
			continue
		}
		keep = append(keep, s)
		readNames(s, need)
	}
	for i, j := 0, len(keep)-1; i < j; i, j = i+1, j-1 {
		keep[i], keep[j] = keep[j], keep[i]
	}
	return keep
}

func readNames(n any, into map[string]bool) {
	_ = ir.Walk(n, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			into[id.Name] = true
		}
		return nil
	})
}

func writesAny(s ir.Stmt, names map[string]bool) bool {
	if v, ok := s.(*ir.LocalVar); ok {
		return names[v.Name]
	}
	found := false
	_ = ir.Walk(s, func(n ir.Node) error {
		if a, ok := n.(*ir.Assign); ok {
			if id, ok := a.Target.(*ir.Ident); ok && names[id.Name] {
				found = true
			}
		}
		return nil
	})
	return found
}

func timerOf(n *ir.NodeInst, gates []ir.Expr, computed []ir.Stmt) (ScheduledTimer, bool) {
	var tick *ir.Func
	for i := range n.Handlers {
		if n.Handlers[i].Name == ir.TimerTickEvent {
			tick = n.Handlers[i].Func
		}
	}
	if tick == nil {
		return ScheduledTimer{}, false
	}
	t := ScheduledTimer{Handler: tick}
	for _, p := range n.Props {
		switch p.Name {
		case ir.TimerIntervalProp:
			t.Interval = p.Value
		case ir.TimerEnabledProp:
			t.Enabled = p.Value
		}
	}
	seen := map[string]bool{}
	for _, g := range gates {
		if key, ok := ir.ExprKey(g); ok {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		t.Enabled = andExpr(t.Enabled, g)
	}
	t.Pre = readAhead(computed, t.Interval, t.Enabled)
	return t, true
}

func andExpr(a, b ir.Expr) ir.Expr {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return &ir.Binary{Type: ir.TypBool, Op: ast.BinAnd, Left: a, Right: b}
}

func notExpr(e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	return &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: e}
}

// WithoutSchedules is stmts with the timer primitives dropped: what a platform
// renders, once CollectTimers has read what it schedules.
//
// Shallow, and that is the whole of it -- a nested one is skipped where the
// emitter meets it. What a *list* has to be free of is the ones that would
// otherwise be counted: a container decides between one child and several by
// the length of this slice, and a schedule placed beside a widget is not a
// second widget.
//
// The slice is returned unchanged when it holds none, which is every list in
// every program that never wrote a timer.
func WithoutSchedules(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	keep := true
	for _, s := range stmts {
		if n, ok := s.(*ir.NodeInst); ok && ir.IsTimerPrimitive(n.Component.In(pkg)) {
			keep = false
			break
		}
	}
	if keep {
		return stmts
	}
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		if n, ok := s.(*ir.NodeInst); ok && ir.IsTimerPrimitive(n.Component.In(pkg)) {
			continue
		}
		out = append(out, s)
	}
	return out
}
