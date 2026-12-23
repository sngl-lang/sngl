package lower

import (
	"slices"

	"duckfam.us/sngl/ir"
)

// slotFlows makes the flow itself the render slot when a reactive `if` or
// `for` sits among its spans, for a target with no container a span can be
// rendered into (no Features.InlineSlots).
func (st *reactivityState) slotFlows(stmts []ir.Stmt) []ir.Stmt {
	for i, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if st.hostsReactiveSpans(n) {
				stmts[i] = flowSlot(n)
				continue
			}
			n.Children = st.slotFlows(n.Children)
		case *ir.If, *ir.Match, *ir.For, *ir.ErrorBoundary, *ir.ContextProvider:
			for _, b := range ir.TransparentBlocks(n) {
				*b = st.slotFlows(*b)
			}
		case *ir.SlotInst:
			n.Children = st.slotFlows(n.Children)
		}
	}
	return stmts
}

func flowSlot(n *ir.NodeInst) ir.Stmt {
	return &ir.For{
		Iter:     &ir.ListLit{Type: ir.ListOf(ir.TypInt), Elems: []ir.Expr{&ir.Literal{Type: ir.TypInt, Value: "0"}}},
		ElemType: ir.TypInt,
		Body:     []ir.Stmt{n},
	}
}

func (st *reactivityState) hostsReactiveSpans(n *ir.NodeInst) bool {
	return n.Component.In(st.pkg) != nil && !ir.IsSpanFamily(n.Component.In(st.pkg).Family.In(st.pkg)) && !ir.IsShapeContainer(n) &&
		holdsSpan(st.pkg, n.Children) && st.reactiveAmongSpans(n.Children, false)
}

func isSpanNode(pkg *ir.Package, n *ir.NodeInst) bool {
	return n.Component.In(pkg) != nil && ir.IsSpanFamily(n.Component.In(pkg).Family.In(pkg))
}

// reactiveAmongSpans reports whether stmts' own content -- not what a widget
// among them holds -- has a reactive `if` or `for` over spans, or a span
// holding one.
func (st *reactivityState) reactiveAmongSpans(stmts []ir.Stmt, inSpan bool) bool {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if isSpanNode(st.pkg, n) && st.reactiveAmongSpans(n.Children, true) {
				return true
			}
		case *ir.If:
			if len(st.exprDeps(n.Cond)) > 0 && (inSpan || holdsSpan(st.pkg, n.Body) || holdsSpan(st.pkg, n.Else)) {
				return true
			}
			if st.reactiveAmongSpans(n.Body, inSpan) || st.reactiveAmongSpans(n.Else, inSpan) {
				return true
			}
		case *ir.Match:
			reactive := slices.ContainsFunc(n.Heads(), func(h ir.Expr) bool { return len(st.exprDeps(h)) > 0 })
			for _, b := range n.ArmBlocks() {
				if reactive && (inSpan || holdsSpan(st.pkg, *b)) || st.reactiveAmongSpans(*b, inSpan) {
					return true
				}
			}
		case *ir.For:
			reactive := len(st.exprDeps(n.Iter)) > 0 || st.bodyNeedsSlot(n.Body)
			if reactive && (inSpan || holdsSpan(st.pkg, n.Body)) {
				return true
			}
			if st.reactiveAmongSpans(n.Body, inSpan) {
				return true
			}
		}
	}
	return false
}

func holdsSpan(pkg *ir.Package, stmts []ir.Stmt) bool {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if isSpanNode(pkg, n) {
				return true
			}
		case *ir.If, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				if holdsSpan(pkg, *b) {
					return true
				}
			}
		case *ir.For:
			if holdsSpan(pkg, n.Body) {
				return true
			}
		}
	}
	return false
}

// constructSlots makes a render slot of each primitive written where nothing
// re-renders it whose #[construct] prop reads state: the prop cannot be
// written once the element is built, so a change rebuilds the element, which
// is what a slot's re-render does. It runs before liftSlotBodies, which lifts
// the primitive into an instance like any slot body that reads state, so what
// else it reads is patched rather than rebuilt (synthesize).
func (st *slotChildSynth) constructSlots(stmts []ir.Stmt) []ir.Stmt {
	for i, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if st.constructReadsState(n) {
				stmts[i] = flowSlot(n)
				continue
			}
			n.Children = st.constructSlots(n.Children)
			for _, name := range ir.SlotNames(n.Slots) {
				n.Slots[name].Body = st.constructSlots(n.Slots[name].Body)
			}
		case *ir.If:
			if !st.readsCells(n.Cond) {
				n.Body = st.constructSlots(n.Body)
				n.Else = st.constructSlots(n.Else)
			}
		case *ir.For:
			if !st.readsCells(n.Iter) && !st.armReadsCells(n.Body) && !st.armReadsCells(n.Else) {
				n.Body = st.constructSlots(n.Body)
				n.Else = st.constructSlots(n.Else)
			}
		case *ir.ErrorBoundary:
			n.Children = st.constructSlots(n.Children)
		case *ir.ContextProvider:
			n.Children = st.constructSlots(n.Children)
		case *ir.SlotInst:
			n.Children = st.constructSlots(n.Children)
		}
	}
	return stmts
}

func (st *slotChildSynth) constructReadsState(n *ir.NodeInst) bool {
	if isInstanceNode(st.pkg, n) {
		return false
	}
	for p := range n.ValueProps() {
		if p.Name != "" && propIsConstruct(n.Component.In(st.pkg), p.Name) && st.readsCells(p.Value) {
			return true
		}
	}
	return false
}
