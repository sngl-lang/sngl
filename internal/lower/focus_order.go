package lower

import (
	"fmt"
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

var passFocusOrder = pass{
	name:    "FocusOrder",
	enabled: func(c Features) bool { return c.FocusOrder },
	apply:   lowerFocusOrder,
}

// focusSlot is one position in the tab-order sequence: a single static
// focusable node, or the outermost for-loop whose subtree holds any.
type focusSlot struct {
	isLoop  bool
	slotIdx int
	node    *ir.NodeInst // non-nil for static slot
	loop    *loopSlotInfo
}

// A loop slot's cursor is an ordinal over the focusable nodes the loop
// renders, which the view counts into posVar and lenFunc counts for Tab.
type loopSlotInfo struct {
	forStmt   *ir.For
	cursorVar *ir.Var // __focusLoopN_cursor
	posVar    *ir.LoopVar
	lenFunc   *ir.Func
}

func lowerFocusOrder(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	for _, o := range ir.Owners(pkg) {
		if err := refuseFocusReadingSlotArgs(pkg, o.Stmts()); err != nil {
			return err
		}
	}
	for _, comp := range pkg.Components {
		if ir.RuntimeInstance(pkg, comp) {
			if err := refuseFocusInRecursion(pkg, comp); err != nil {
				return err
			}
		}
		lowerFocusInOwner(pkg, comp.Stmts, &comp.Vars, &comp.Funcs)
	}
	lowerFocusInOwner(pkg, pkg.Body, &pkg.Vars, &pkg.Funcs)
	return nil
}

func lowerFocusInOwner(pkg *ir.Package, stmts []ir.Stmt, vars *[]*ir.Var, funcs *[]*ir.Func) {
	slots := gatherFocusSlots(pkg, stmts)
	if len(slots) == 0 {
		return
	}

	focusIDVar := &ir.Var{
		Name:        "__focusID",
		Type:        ir.TypInt,
		Init:        intLiteralLit(0),
		Synthesized: true,
	}
	*vars = append(*vars, focusIDVar)
	focusIDIdent := func() *ir.Ident {
		return &ir.Ident{Name: "__focusID", Type: ir.TypInt, Sym: ir.SymRef(focusIDVar), Synthesized: true}
	}

	for i := range slots {
		s := &slots[i]
		if !s.isLoop {
			continue
		}
		name := fmt.Sprintf("__focusLoop%d_cursor", s.slotIdx)
		cv := &ir.Var{Name: name, Type: ir.TypInt, Init: intLiteralLit(0), Synthesized: true}
		s.loop.cursorVar = cv
		s.loop.posVar = &ir.LoopVar{Name: fmt.Sprintf("__focusPos%d", s.slotIdx), Type: ir.TypInt}
		*vars = append(*vars, cv)
	}

	injectFocusedProps(pkg, stmts, slots, focusIDIdent)

	for i := range slots {
		if slots[i].isLoop {
			fn := buildLoopLenFunc(pkg, slots[i])
			slots[i].loop.lenFunc = fn
			*funcs = append(*funcs, fn)
		}
	}

	shown := focusShownExprs(pkg, stmts, slots)
	someHidden := slices.ContainsFunc(shown, func(e ir.Expr) bool { return e != nil })
	var shownFn *ir.Func
	if someHidden {
		shownFn = buildFocusShown(slots, shown, focusIDIdent)
		*funcs = append(*funcs, shownFn)
	}
	// A lone stop has no other to pass over to, whatever it shows.
	if lone := len(slots) == 1; lone || !someHidden {
		if !lone || slots[0].isLoop {
			*funcs = append(*funcs,
				buildFocusNav("__focusNext", slots, focusIDIdent, true),
				buildFocusNav("__focusPrev", slots, focusIDIdent, false),
			)
		}
		return
	}
	// Some stop may draw nothing, and Tab passes over one that does: a step
	// moves to the adjacent stop, and the step is taken again while the stop
	// reached is not shown -- once per other stop at most, so a screen showing
	// none of them comes back to where it was. Settle moves focus off a stop
	// that stopped being shown, and says whether it did; the target calls it
	// once the program has changed what it shows.
	stepNext := buildFocusNav("__focusStepNext", slots, focusIDIdent, true)
	stepPrev := buildFocusNav("__focusStepPrev", slots, focusIDIdent, false)
	next := buildFocusSkip("__focusNext", stepNext, shownFn, len(slots))
	*funcs = append(*funcs, stepNext, stepPrev, next,
		buildFocusSkip("__focusPrev", stepPrev, shownFn, len(slots)),
		&ir.Func{
			Name:        "__focusSettle",
			Return:      ir.TypBool,
			Synthesized: true,
			Block: []ir.Stmt{
				&ir.If{
					Cond: notExpr(callFocusFunc(shownFn, ir.TypBool)),
					Body: []ir.Stmt{
						&ir.CallStmt{Call: callFocusFunc(next, ir.TypVoid)},
						&ir.Return{Value: &ir.Literal{Type: ir.TypBool, Value: "true"}},
					},
				},
				&ir.Return{Value: &ir.Literal{Type: ir.TypBool, Value: "false"}},
			},
		},
	)
}

// ---- stops that draw nothing ----

// focusShownExprs is, per slot, what says the slot's stop is drawn, or nil
// where it always is. A static stop is drawn where the branches around it are
// taken and its `focus` is enabled -- on bubbletea, the target that orders
// focus, where its Style does not display it none -- and a loop slot where the
// loop renders a stop. A condition the stop's owner cannot read outside its
// view -- one naming a loop's variable, a parameter, or a local the view
// declares -- is left out, so that stop is taken to be drawn.
func focusShownExprs(pkg *ir.Package, stmts []ir.Stmt, slots []focusSlot) []ir.Expr {
	locals := map[*ir.Var]bool{}
	_ = ir.Walk(stmts, func(n ir.Node) error {
		if lv, ok := n.(*ir.LocalVar); ok && lv.Sym != nil {
			locals[lv.Sym] = true
		}
		return nil
	})
	readable := func(e ir.Expr) bool {
		ok := true
		_ = ir.WalkExprs(e, func(x ir.Expr) error {
			id, isID := x.(*ir.Ident)
			if !isID {
				return nil
			}
			switch sym := id.Sym.In(pkg).(type) {
			case *ir.LoopVar, *ir.Param:
				ok = false
			case *ir.Var:
				ok = !locals[sym]
			}
			if !ok {
				return ir.SkipAll
			}
			return nil
		})
		return ok
	}
	static := map[*ir.NodeInst]int{}
	loops := map[*ir.For]int{}
	shown := make([]ir.Expr, len(slots))
	for i, s := range slots {
		if s.isLoop {
			shown[i] = &ir.Binary{Type: ir.TypBool, Op: ast.BinGt, Left: callLoopLen(s.loop), Right: intLiteralLit(0)}
			// A loop's copies are one stop to Tab, so Tab passes over the
			// loop where it passes over every copy, and reaches it otherwise.
			if tabsPast(pkg, slices.Concat(s.loop.forStmt.Body, s.loop.forStmt.Else)) {
				shown[i] = &ir.Literal{Type: ir.TypBool, Value: "false"}
			}
			loops[s.loop.forStmt] = i
		} else {
			static[s.node] = i
		}
	}
	var walk func(stmts []ir.Stmt, conds []ir.Expr)
	walk = func(stmts []ir.Stmt, conds []ir.Expr) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ir.NodeInst:
				if i, ok := static[n]; ok {
					own := conds
					if e := focusEnabledField(n); e != nil {
						if _, known := foldedBool(pkg, e.Value); !known && readable(e.Value) {
							own = append(slices.Clip(conds), e.Value)
						}
					}
					if e := focusTabField(n); e != nil {
						if on, known := foldedBool(pkg, e.Value); known && !on {
							own = []ir.Expr{&ir.Literal{Type: ir.TypBool, Value: "false"}}
						} else if !known && readable(e.Value) {
							own = append(slices.Clip(own), e.Value)
						}
					}
					if len(own) > 0 {
						shown[i] = andAll(own)
					}
				}
				inner := conds
				if h := fitHidden(pkg, n); h != nil && readable(h) {
					inner = append(slices.Clip(conds), notExpr(deepCloneExpr(h)))
				}
				for _, b := range suppliedBodies(n) {
					walk(b, inner)
				}
			case *ir.If:
				if n.FromTernary || !readable(n.Cond) {
					walk(n.Body, conds)
					walk(n.Else, conds)
					continue
				}
				walk(n.Body, append(slices.Clip(conds), deepCloneExpr(n.Cond)))
				walk(n.Else, append(slices.Clip(conds), notExpr(deepCloneExpr(n.Cond))))
			case *ir.For:
				// A loop's stops are drawn where the branches around the
				// loop are taken, which its length does not ask.
				if i, ok := loops[n]; ok && len(conds) > 0 {
					shown[i] = andAll(append(slices.Clip(conds), shown[i]))
				}
			case *ir.Match:
				for _, b := range ir.TransparentBlocks(n) {
					walk(*b, conds)
				}
			case *ir.SlotInst:
				walk(n.Children, conds)
			case *ir.ErrorBoundary:
				walk(n.Children, conds)
			}
		}
	}
	walk(stmts, nil)
	// The stop is the node's whatever its record says, which the view has no
	// use for once read: a stop in a loop is counted while it is displayed
	// none, which is the loop's to answer.
	_ = ir.Walk(stmts, func(node ir.Node) error {
		if n, ok := node.(*ir.NodeInst); ok {
			for _, e := range []*ir.FieldInit{focusEnabledField(n), focusTabField(n)} {
				if e == nil {
					continue
				}
				if _, known := foldedBool(pkg, e.Value); !known {
					e.Value = &ir.Literal{Type: ir.TypBool, Value: "true"}
				}
			}
		}
		return nil
	})
	return shown
}

func notExpr(e ir.Expr) ir.Expr {
	return &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: e}
}

// andAll is a copy of each of conds, joined by `&&`: a stop's conditions are
// shared with the stops beside it, and a later pass rewrites one in place.
func andAll(conds []ir.Expr) ir.Expr {
	e := deepCloneExpr(conds[0])
	for _, c := range conds[1:] {
		e = &ir.Binary{Type: ir.TypBool, Op: ast.BinAnd, Left: e, Right: deepCloneExpr(c)}
	}
	return e
}

func callFocusFunc(f *ir.Func, t *ir.Type) *ir.Call {
	return &ir.Call{Type: t, Func: ir.RefTo(f)}
}

// buildFocusShown builds __focusShown, whether the stop focus is on is drawn.
func buildFocusShown(slots []focusSlot, shown []ir.Expr, focusIDIdent func() *ir.Ident) *ir.Func {
	if len(slots) == 1 {
		return &ir.Func{Name: "__focusShown", Return: ir.TypBool, Synthesized: true, Block: []ir.Stmt{&ir.Return{Value: shown[0]}}}
	}
	var block []ir.Stmt
	for i := range slots {
		if shown[i] == nil {
			continue
		}
		block = append(block, &ir.If{
			Cond: focusEqExpr(focusIDIdent(), i),
			Body: []ir.Stmt{&ir.Return{Value: shown[i]}},
		})
	}
	block = append(block, &ir.Return{Value: &ir.Literal{Type: ir.TypBool, Value: "true"}})
	return &ir.Func{Name: "__focusShown", Return: ir.TypBool, Synthesized: true, Block: block}
}

// buildFocusSkip builds a move that takes step, then takes it again while the
// stop reached is not shown, at most once per other stop.
func buildFocusSkip(name string, step, shown *ir.Func, stops int) *ir.Func {
	again := func() ir.Stmt { return &ir.CallStmt{Call: callFocusFunc(step, ir.TypVoid)} }
	block := []ir.Stmt{again()}
	hidden := notExpr(callFocusFunc(shown, ir.TypBool))
	switch {
	case stops == 2:
		block = append(block, &ir.If{Cond: hidden, Body: []ir.Stmt{again()}})
	case stops > 2:
		tries := &ir.Var{Name: "tries", Type: ir.TypInt, Synthesized: true}
		ref := func() *ir.Ident {
			return &ir.Ident{Name: tries.Name, Type: ir.TypInt, Sym: ir.SymRef(tries), Synthesized: true}
		}
		loop := &ir.For{
			Iter: &ir.Binary{
				Type:  ir.TypBool,
				Op:    ast.BinAnd,
				Left:  &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: ref(), Right: intLiteralLit(stops)},
				Right: hidden,
			},
			Body: []ir.Stmt{again(), focusAdd(ref, 1)},
		}
		block = append(block, &ir.LocalVar{Name: tries.Name, Type: ir.TypInt, Init: intLiteralLit(1), Sym: tries}, loop)
	}
	return &ir.Func{Name: name, Return: ir.TypVoid, Synthesized: true, Block: block}
}

// focusAdd moves a position by n.
func focusAdd(at func() *ir.Ident, n int) ir.Stmt {
	op := ast.AssignAdd
	if n < 0 {
		op, n = ast.AssignSub, -n
	}
	return &ir.Assign{Target: at(), Op: op, Value: intLiteralLit(n)}
}

// refuseFocusInRecursion: Tab and Update reach only the stops the window
// renders, and a recursion renders each level from a function of its own.
func refuseFocusInRecursion(pkg *ir.Package, comp *ir.Component) error {
	slots := gatherFocusSlots(pkg, comp.Stmts)
	if len(slots) == 0 {
		return nil
	}
	var at *ir.NodeInst
	if slots[0].isLoop {
		_ = ir.Walk(slots[0].loop.forStmt.Body, func(node ir.Node) error {
			if n, ok := node.(*ir.NodeInst); ok && nodeEffectiveFocusable(pkg, n) {
				at = n
				return ir.SkipAll
			}
			return nil
		})
	} else {
		at = slots[0].node
	}
	// An inlined primitive is positioned in its platform package.
	pos := ir.StmtPos(at)
	if comp.AST != nil && pos.File != comp.AST.Pos.File {
		pos = comp.AST.Pos
	}
	return ir.Decline("", "%s: the recursive component %q renders a focusable node in its own body; this target's focus order reaches only what the window renders, and a recursion renders each level from a function of its own -- render the focusable nodes outside %q", pos, comp.Name, comp.Name)
}

func suppliedBodies(n *ir.NodeInst) [][]ir.Stmt {
	var out [][]ir.Stmt
	for _, s := range ir.SuppliedContent(n) {
		out = append(out, s.Body)
	}
	return out
}

// refuseFocusReadingSlotArgs: content handed to a recursion is one focus stop,
// whose handler Update runs where it was written, with no slot argument bound.
func refuseFocusReadingSlotArgs(pkg *ir.Package, stmts []ir.Stmt) error {
	var err error
	_ = ir.Walk(stmts, func(node ir.Node) error {
		n, ok := node.(*ir.NodeInst)
		if !ok || err != nil || n.Component.In(pkg) == nil || !ir.RuntimeInstance(pkg, n.Component.In(pkg)) {
			return nil
		}
		for _, s := range ir.SuppliedContent(n) {
			if s.Content == nil || len(s.Content.Params) == 0 {
				continue
			}
			params := map[ir.Symbol]bool{}
			for _, p := range s.Content.Params {
				params[p] = true
			}
			if at, p := focusReadsParam(pkg, s.Body, params); at != nil {
				pos := nodePos(at)
				if p.AST != nil && p.AST.Pos.IsValid() {
					pos = p.AST.Pos.String()
				}
				err = fmt.Errorf("%s: a focusable node in the %q content handed to %q reads the slot argument %q -- %q is a recursion, rendered once per level, and bubbletea gives that content one focus stop and runs its handler where the content was written, where no argument is bound; read the caller's state instead", pos, s.Decl.Name, n.Component.In(pkg).Name, p.Name, n.Component.In(pkg).Name)
				return ir.SkipAll
			}
		}
		return nil
	})
	return err
}

// focusReadsParam is the first focusable node under stmts whose handler, or
// an if or for around it, reads one of params, and the name it read.
func focusReadsParam(pkg *ir.Package, stmts []ir.Stmt, params map[ir.Symbol]bool) (*ir.NodeInst, *ir.Ident) {
	reads := func(root any) *ir.Ident {
		var found *ir.Ident
		_ = ir.Walk(root, func(node ir.Node) error {
			if id, ok := node.(*ir.Ident); ok && id.Sym.In(pkg) != nil && params[id.Sym.In(pkg)] {
				found = id
				return ir.SkipAll
			}
			return nil
		})
		return found
	}
	firstFocusable := func(stmts []ir.Stmt) *ir.NodeInst {
		var found *ir.NodeInst
		_ = ir.Walk(stmts, func(node ir.Node) error {
			if n, ok := node.(*ir.NodeInst); ok && nodeEffectiveFocusable(pkg, n) {
				found = n
				return ir.SkipAll
			}
			return nil
		})
		return found
	}
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if nodeEffectiveFocusable(pkg, n) {
				for h := range n.Handlers() {
					if p := reads(h.Func().Block); p != nil {
						return n, p
					}
				}
			}
			for _, b := range suppliedBodies(n) {
				if at, p := focusReadsParam(pkg, b, params); at != nil {
					return at, p
				}
			}
		case *ir.If:
			if p := reads(n.Cond); p != nil {
				if at := firstFocusable(append(slices.Clip(n.Body), n.Else...)); at != nil {
					return at, p
				}
			}
			for _, b := range [][]ir.Stmt{n.Body, n.Else} {
				if at, p := focusReadsParam(pkg, b, params); at != nil {
					return at, p
				}
			}
		case *ir.Match:
			for _, h := range n.Heads() {
				if p := reads(h); p != nil {
					if at := firstFocusable([]ir.Stmt{n}); at != nil {
						return at, p
					}
				}
			}
			for _, arm := range n.Arms {
				if at, p := focusReadsParam(pkg, arm.Body, params); at != nil {
					return at, p
				}
			}
		case *ir.For:
			if p := reads(n.Iter); p != nil {
				if at := firstFocusable(append(slices.Clip(n.Body), n.Else...)); at != nil {
					return at, p
				}
			}
			for _, b := range [][]ir.Stmt{n.Body, n.Else} {
				if at, p := focusReadsParam(pkg, b, params); at != nil {
					return at, p
				}
			}
		case *ir.ErrorBoundary:
			if at, p := focusReadsParam(pkg, n.Children, params); at != nil {
				return at, p
			}
		}
	}
	return nil, nil
}

// ---- slot gathering ----

func gatherFocusSlots(pkg *ir.Package, stmts []ir.Stmt) []focusSlot {
	var slots []focusSlot
	walkForSlots(pkg, stmts, &slots)
	return slots
}

func walkForSlots(pkg *ir.Package, stmts []ir.Stmt, slots *[]focusSlot) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if nodeEffectiveFocusable(pkg, n) {
				idx := len(*slots)
				*slots = append(*slots, focusSlot{slotIdx: idx, node: n})
			}
			for _, b := range suppliedBodies(n) {
				walkForSlots(pkg, b, slots)
			}
		case *ir.For:
			if hasFocusableNodes(pkg, n.Body) || hasFocusableNodes(pkg, n.Else) {
				idx := len(*slots)
				*slots = append(*slots, focusSlot{
					isLoop:  true,
					slotIdx: idx,
					loop:    &loopSlotInfo{forStmt: n},
				})
			}
		case *ir.If, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				walkForSlots(pkg, *b, slots)
			}
		case *ir.SlotInst:
			walkForSlots(pkg, n.Children, slots)
		case *ir.ErrorBoundary:
			walkForSlots(pkg, n.Children, slots)
		}
	}
}

func hasFocusableNodes(pkg *ir.Package, stmts []ir.Stmt) bool {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if nodeEffectiveFocusable(pkg, n) {
				return true
			}
			if slices.ContainsFunc(suppliedBodies(n), func(stmts []ir.Stmt) bool { return hasFocusableNodes(pkg, stmts) }) {
				return true
			}
		case *ir.For:
			if hasFocusableNodes(pkg, n.Body) || hasFocusableNodes(pkg, n.Else) {
				return true
			}
		case *ir.If, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				if hasFocusableNodes(pkg, *b) {
					return true
				}
			}
		case *ir.SlotInst:
			if hasFocusableNodes(pkg, n.Children) {
				return true
			}
		case *ir.ErrorBoundary:
			if hasFocusableNodes(pkg, n.Children) {
				return true
			}
		}
	}
	return false
}

// ---- prop injection ----

func injectFocusedProps(pkg *ir.Package, stmts []ir.Stmt, slots []focusSlot, focusIDIdent func() *ir.Ident) {
	loopSlots := map[*ir.For]*focusSlot{}
	staticSlots := map[*ir.NodeInst]*focusSlot{}
	for i := range slots {
		s := &slots[i]
		if s.isLoop {
			loopSlots[s.loop.forStmt] = s
		} else {
			staticSlots[s.node] = s
		}
	}
	walkInjectFocused(pkg, stmts, focusIDIdent, loopSlots, staticSlots, nil, nil)
}

// focusCountedProp is the condition under which a loop slot's stop is one:
// its own record enabled and every box between it and the loop drawing what
// it holds. The loop counts it, and the view and Update number it, only
// while the condition holds; with none it always is.
const focusCountedProp = "__focusCounted"

func walkInjectFocused(pkg *ir.Package,
	stmts []ir.Stmt,
	focusIDIdent func() *ir.Ident,
	loopSlots map[*ir.For]*focusSlot,
	staticSlots map[*ir.NodeInst]*focusSlot,
	inLoop *focusSlot,
	shown []ir.Expr,
) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if inLoop != nil && nodeEffectiveFocusable(pkg, n) {
				own := shown
				if e := focusEnabledField(n); e != nil {
					if _, known := foldedBool(pkg, e.Value); !known {
						own = append(slices.Clip(shown), e.Value)
					}
				}
				if len(own) > 0 {
					n.Props = append(n.Props, ir.Arg{Name: focusCountedProp, Value: andAll(own)})
				}
			}
			if slot, ok := staticSlots[n]; ok {
				n.Props = append(n.Props, ir.Arg{
					Name:  "__focused",
					Value: focusEqExpr(focusIDIdent(), slot.slotIdx),
				})
			} else if inLoop != nil && nodeEffectiveFocusable(pkg, n) {
				ls := inLoop.loop
				n.Props = append(n.Props, ir.Arg{
					Name: "__focused",
					Value: &ir.Binary{
						Type: ir.TypBool,
						Op:   ast.BinAnd,
						Left: focusEqExpr(focusIDIdent(), inLoop.slotIdx),
						Right: &ir.Binary{
							Type:  ir.TypBool,
							Op:    ast.BinEq,
							Left:  &ir.Ident{Name: ls.cursorVar.Name, Type: ir.TypInt, Sym: ir.SymRef(ls.cursorVar), Synthesized: true},
							Right: &ir.Ident{Name: ls.posVar.Name, Type: ir.TypInt, Sym: ir.SymRef(ls.posVar), Synthesized: true},
						},
					},
				})
			}
			inner := shown
			if h := fitHidden(pkg, n); h != nil && inLoop != nil {
				inner = append(slices.Clip(shown), notExpr(h))
			}
			for _, b := range suppliedBodies(n) {
				walkInjectFocused(pkg, b, focusIDIdent, loopSlots, staticSlots, inLoop, inner)
			}

		case *ir.For:
			slot, within := inLoop, shown
			if s, ok := loopSlots[n]; ok {
				slot, within = s, nil
			}
			walkInjectFocused(pkg, n.Body, focusIDIdent, loopSlots, staticSlots, slot, within)
			walkInjectFocused(pkg, n.Else, focusIDIdent, loopSlots, staticSlots, slot, within)

		case *ir.If, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				walkInjectFocused(pkg, *b, focusIDIdent, loopSlots, staticSlots, inLoop, shown)
			}

		case *ir.SlotInst:
			walkInjectFocused(pkg, n.Children, focusIDIdent, loopSlots, staticSlots, inLoop, shown)
		case *ir.ErrorBoundary:
			walkInjectFocused(pkg, n.Children, focusIDIdent, loopSlots, staticSlots, inLoop, shown)
		}
	}
}

func focusEqExpr(left ir.Expr, slotIdx int) *ir.Binary {
	return &ir.Binary{
		Type:  ir.TypBool,
		Op:    ast.BinEq,
		Left:  left,
		Right: intLiteralLit(slotIdx),
	}
}

// buildLoopLenFunc is the slot's loop with each focusable node replaced by an
// increment.
func buildLoopLenFunc(pkg *ir.Package, slot focusSlot) *ir.Func {
	ls := slot.loop
	sym := &ir.Var{Name: "__focusCount", Type: ir.TypInt, Synthesized: true}
	ref := func() *ir.Ident {
		return &ir.Ident{Name: sym.Name, Type: ir.TypInt, Sym: ir.SymRef(sym), Synthesized: true}
	}
	counts := focusCountStmts(pkg, []ir.Stmt{ls.forStmt}, ref)
	var body []ir.Stmt
	if n := oneStopPerElement(counts); n != nil {
		body = []ir.Stmt{&ir.Return{Value: n}}
	} else {
		body = append(body, &ir.LocalVar{Name: sym.Name, Type: ir.TypInt, Init: intLiteralLit(0), Sym: sym})
		body = append(body, counts...)
		body = append(body, &ir.Return{Value: ref()})
	}
	return &ir.Func{
		Name:        fmt.Sprintf("__focusLoop%d_len", slot.slotIdx),
		Return:      ir.TypInt,
		Synthesized: true,
		Block:       body,
	}
}

// oneStopPerElement is the length of the list a count walks where every
// element holds one stop, and nil elsewhere.
func oneStopPerElement(counts []ir.Stmt) ir.Expr {
	if len(counts) != 1 {
		return nil
	}
	loop, ok := counts[0].(*ir.For)
	if !ok || len(loop.Else) > 0 || len(loop.Body) != 1 || loop.Iter == nil {
		return nil
	}
	if _, inc := loop.Body[0].(*ir.Assign); !inc {
		return nil
	}
	if t := loop.Iter.ExprType(); t == nil || t.Kind != ir.TypeList {
		return nil
	}
	if list, ok := loop.Iter.(*ir.ListLit); ok {
		return intLiteralLit(len(list.Elems))
	}
	return callListLength(loop.Iter)
}

func focusCountStmts(pkg *ir.Package, stmts []ir.Stmt, count func() *ir.Ident) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if nodeEffectiveFocusable(pkg, n) {
				inc := focusAdd(count, 1)
				if c := n.Prop(focusCountedProp); c != nil {
					inc = &ir.If{Cond: deepCloneExpr(c), Body: []ir.Stmt{inc}}
				}
				out = append(out, inc)
			}
			for _, b := range suppliedBodies(n) {
				out = append(out, focusCountStmts(pkg, b, count)...)
			}
		case *ir.For:
			body, els := focusCountStmts(pkg, n.Body, count), focusCountStmts(pkg, n.Else, count)
			if len(body) == 0 && len(els) == 0 {
				continue
			}
			loop := *n
			loop.Iter = deepCloneExpr(n.Iter)
			loop.Body, loop.Else = body, els
			out = append(out, &loop)
		case *ir.If:
			if n.FromTernary {
				continue
			}
			body, els := focusCountStmts(pkg, n.Body, count), focusCountStmts(pkg, n.Else, count)
			if len(body) == 0 && len(els) == 0 {
				continue
			}
			out = append(out, &ir.If{Cond: deepCloneExpr(n.Cond), Body: body, Else: els})
		case *ir.Match:
			if n.FromValue {
				continue
			}
			arms := make([][]ir.Stmt, len(n.Arms))
			counts := false
			for i, arm := range n.Arms {
				arms[i] = focusCountStmts(pkg, arm.Body, count)
				counts = counts || len(arms[i]) > 0
			}
			if !counts {
				continue
			}
			m := n.Over(func(i int, _ []ir.Stmt) []ir.Stmt { return arms[i] })
			m.Subject = deepCloneExpr(n.Subject)
			out = append(out, m)
		case *ir.ErrorBoundary:
			out = append(out, focusCountStmts(pkg, n.Children, count)...)
		case *ir.ContextProvider:
			out = append(out, focusCountStmts(pkg, n.Children, count)...)
		}
	}
	return out
}

func callLoopLen(ls *loopSlotInfo) *ir.Call {
	return &ir.Call{Type: ir.TypInt, Func: ir.RefTo(ls.lenFunc)}
}

// ---- navigation functions ----

// buildFocusNav builds __focusNext (forward=true) or __focusPrev (forward=false).
func buildFocusNav(name string, slots []focusSlot, focusIDIdent func() *ir.Ident, forward bool) *ir.Func {
	n := len(slots)
	var bodies [][]ir.Stmt
	for i, slot := range slots {
		var adjacent int
		if forward {
			adjacent = (i + 1) % n
		} else {
			adjacent = (i + n - 1) % n
		}

		var body []ir.Stmt
		if !slot.isLoop {
			body = stmtsMoveTo(slots, adjacent, focusIDIdent, !forward)
		} else {
			// Loop slot: try to advance/retreat cursor within the loop first.
			ls := slot.loop
			cursorIdent := func() *ir.Ident {
				return &ir.Ident{
					Name:        ls.cursorVar.Name,
					Type:        ir.TypInt,
					Sym:         ir.SymRef(ls.cursorVar),
					Synthesized: true,
				}
			}

			var innerCond ir.Expr
			var innerAdvance ir.Stmt
			var elseBody []ir.Stmt

			if forward {
				// cursor + 1 < len  →  advance cursor
				innerCond = &ir.Binary{
					Type: ir.TypBool,
					Op:   ast.BinLt,
					Left: &ir.Binary{
						Type:  ir.TypInt,
						Op:    ast.BinAdd,
						Left:  cursorIdent(),
						Right: intLiteralLit(1),
					},
					Right: callLoopLen(ls),
				}
				innerAdvance = focusAdd(cursorIdent, 1)
				// else: exit loop forward → go to adjacent slot (enter at start)
				elseBody = stmtsMoveTo(slots, adjacent, focusIDIdent, false)
			} else {
				// cursor > 0  →  retreat cursor
				innerCond = &ir.Binary{
					Type:  ir.TypBool,
					Op:    ast.BinGt,
					Left:  cursorIdent(),
					Right: intLiteralLit(0),
				}
				innerAdvance = focusAdd(cursorIdent, -1)
				// else: exit loop backward → go to adjacent slot (enter at end if loop)
				elseBody = stmtsMoveTo(slots, adjacent, focusIDIdent, true)
			}

			body = []ir.Stmt{&ir.If{
				Cond: innerCond,
				Body: []ir.Stmt{innerAdvance},
				Else: elseBody,
			}}
		}

		bodies = append(bodies, body)
	}

	return &ir.Func{
		Name:        name,
		Return:      ir.TypVoid,
		Synthesized: true,
		Block:       focusNavBlock(slots, bodies, focusIDIdent, forward),
	}
}

// focusNavBlock picks the move out of each stop. A stop beside another that
// is no loop moves by one, so only the rest have an arm of their own: a loop,
// the stop entering one, and the end the order wraps at.
func focusNavBlock(slots []focusSlot, bodies [][]ir.Stmt, focusIDIdent func() *ir.Ident, forward bool) []ir.Stmt {
	n, by := len(slots), 1
	if !forward {
		by = -1
	}
	if n == 1 {
		if !slots[0].isLoop {
			return nil
		}
		return bodies[0]
	}
	var plain []int
	for i, slot := range slots {
		if to := i + by; !slot.isLoop && to >= 0 && to < n && !slots[to].isLoop {
			plain = append(plain, i)
		}
	}
	rest := []ir.Stmt{focusAdd(focusIDIdent, by)}
	if len(plain) < 2 {
		last := n - 1
		plain, rest = []int{last}, bodies[last]
	}
	var arms []*ir.MatchArm
	for i := range slots {
		if !slices.Contains(plain, i) {
			arms = append(arms, &ir.MatchArm{Patterns: []ir.Expr{intLiteralLit(i)}, Body: bodies[i]})
		}
	}
	if len(arms) == 1 {
		return []ir.Stmt{&ir.If{Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinEq, Left: focusIDIdent(), Right: arms[0].Patterns[0]}, Body: arms[0].Body, Else: rest}}
	}
	arms = append(arms, &ir.MatchArm{Else: true, Body: rest})
	return []ir.Stmt{&ir.Match{Subject: focusIDIdent(), Arms: arms}}
}

// stmtsMoveTo returns statements that set __focusID to slotIdx.
// A loop is entered at its first stop, or at its last where enterEnd says so.
func stmtsMoveTo(slots []focusSlot, slotIdx int, focusIDIdent func() *ir.Ident, enterEnd bool) []ir.Stmt {
	var move []ir.Stmt
	if len(slots) > 1 {
		move = append(move, &ir.Assign{Target: focusIDIdent(), Op: ast.AssignSet, Value: intLiteralLit(slotIdx)})
	}
	if !slots[slotIdx].isLoop {
		return move
	}
	ls := slots[slotIdx].loop
	var at ir.Expr = intLiteralLit(0)
	if enterEnd {
		at = &ir.Binary{Type: ir.TypInt, Op: ast.BinSub, Left: callLoopLen(ls), Right: intLiteralLit(1)}
	}
	return append(move, &ir.Assign{
		Target: &ir.Ident{Name: ls.cursorVar.Name, Type: ir.TypInt, Sym: ir.SymRef(ls.cursorVar), Synthesized: true},
		Op:     ast.AssignSet,
		Value:  at,
	})
}

// callListLength builds a Call for list.length, instantiated at the element
// type of the list being measured.
func callListLength(iter ir.Expr) *ir.Call {
	return &ir.Call{
		Type: ir.TypInt,
		Func: ir.RefTo(ir.IntrinsicMethod("length", "list.length", iter.ExprType(), ir.TypInt)),
		Args: []ir.CallArg{{Value: iter}},
	}
}

// listElem is the element type of a list expression, or nil for anything else
// -- Instantiate then leaves the type variable in place.
func listElem(e ir.Expr) *ir.Type {
	if e == nil {
		return nil
	}
	t := e.ExprType()
	if t == nil || t.Kind != ir.TypeList || len(t.Elems) != 1 {
		return nil
	}
	return t.Elems[0]
}

// ---- focusable detection (unchanged) ----

// nodeEffectiveFocusable returns true when a NodeInst's effective focusable
// value is true. Checks the explicit prop first; falls back to the component's
// default for that prop.
func nodeEffectiveFocusable(pkg *ir.Package, n *ir.NodeInst) bool {
	// Blueprint primitives (inlined Styled/Widget) declare focusability via a
	// `focus=Focus{enabled=true}` record rather than a bare `focusable` prop.
	// One that may be enabled is a stop, which focusShownExprs passes over
	// while it is not.
	if n.HasProp("focus") {
		e := focusEnabledField(n)
		if e == nil {
			return false
		}
		on, known := foldedBool(pkg, e.Value)
		return on || !known
	}
	for p := range n.ValueProps() {
		if p.Name == "focusable" {
			if lit, ok := p.Value.(*ir.Literal); ok {
				return lit.Value == "true"
			}
			return true
		}
	}
	if n.Component.In(pkg) == nil {
		return false
	}
	for p := range n.Component.In(pkg).ValueProps() {
		if p.Name == "focusable" && p.Default != nil {
			if lit, ok := p.Default.(*ir.Literal); ok {
				return lit.Value == "true"
			}
		}
	}
	return false
}

// fitHidden is whether n hides what it holds, as its `fit` record says on
// bubbletea -- a box displayed none draws none of its children -- or nil
// where it has none, or the build can read that it does not.
func fitHidden(pkg *ir.Package, n *ir.NodeInst) ir.Expr {
	e := recordField(pkg, n.Prop("fit"), "hidden")
	if e == nil {
		return nil
	}
	if on, known := foldedBool(pkg, e); known && !on {
		return nil
	}
	return deepCloneExpr(e)
}

// recordField is what record e holds in field name: a literal's, or the
// literal a function returning one returns, its parameters bound to the call's
// arguments -- a call the optimizer left standing, its argument a ternary. Nil
// where neither says.
func recordField(pkg *ir.Package, e ir.Expr, name string) ir.Expr {
	switch x := e.(type) {
	case *ir.StructLit:
		return x.Field(name)
	case *ir.Call:
		f := x.Func.In(pkg)
		if f == nil || len(f.Block) != 1 || len(x.Args) != len(f.Params) {
			return nil
		}
		ret, ok := f.Block[0].(*ir.Return)
		if !ok {
			return nil
		}
		lit, ok := ret.Value.(*ir.StructLit)
		if !ok {
			return nil
		}
		v := lit.Field(name)
		if v == nil {
			return nil
		}
		bindings := map[string]ir.Expr{}
		for i, a := range x.Args {
			p := f.Params[i].Name
			if a.Name != "" {
				p = a.Name
			}
			bindings[p] = a.Value
		}
		out := substituteParams(pkg, []ir.Stmt{&ir.Return{Value: deepCloneExpr(v)}}, bindings)
		return out[0].(*ir.Return).Value
	}
	return nil
}

// focusEnabledField is the `enabled` field of n's `focus` record, nil where n
// carries none or its record is not a literal.
func focusEnabledField(n *ir.NodeInst) *ir.FieldInit {
	return focusField(n, "enabled")
}

// focusTabField is the `tab` field of n's `focus` record: whether Tab reaches
// the stop, nil where the record leaves it at its default, which is that it
// does.
func focusTabField(n *ir.NodeInst) *ir.FieldInit {
	return focusField(n, "tab")
}

func focusField(n *ir.NodeInst, name string) *ir.FieldInit {
	for p := range n.ValueProps() {
		if p.Name != "focus" {
			continue
		}
		if sl, ok := p.Value.(*ir.StructLit); ok {
			for i := range sl.Fields {
				if sl.Fields[i].Name == name {
					return &sl.Fields[i]
				}
			}
		}
	}
	return nil
}

// tabsPast is whether Tab passes over every stop under stmts: each one's
// `tab` the build reads as false.
func tabsPast(pkg *ir.Package, stmts []ir.Stmt) bool {
	stops, past := 0, 0
	_ = ir.Walk(stmts, func(node ir.Node) error {
		if n, ok := node.(*ir.NodeInst); ok && nodeEffectiveFocusable(pkg, n) {
			stops++
			if e := focusTabField(n); e != nil {
				if on, known := foldedBool(pkg, e.Value); known && !on {
					past++
				}
			}
		}
		return nil
	})
	return stops > 0 && past == stops
}

// foldedBool is what e says where the build can read it here: a literal, the
// negation of one, an `&&` or `||` a literal side decides, a comparison of
// two ints or bools its literals settle, or an equality between two members
// of one enum, or a null -- what an override's `style.display != ui.Display.none` is once
// a Style literal's field is read into it, and on C once passEnum has made the
// members ints; and what a recursion's `depth < 2` is, spliced at its last
// level. The optimizer folds the rest, after the lowering.
func foldedBool(pkg *ir.Package, e ir.Expr) (value, known bool) {
	switch x := e.(type) {
	case *ir.Literal:
		if x.Type != nil && x.Type.Kind == ir.TypeBool {
			return x.Value == "true", true
		}
	case *ir.Unary:
		if x.Op == ast.UnaryNot {
			v, ok := foldedBool(pkg, x.Operand)
			return !v, ok
		}
	case *ir.Binary:
		switch x.Op {
		case ast.BinOr, ast.BinAnd:
			// A literal side that decides it decides it whatever the other
			// says: `canGoBack || true`.
			l, lok := foldedBool(pkg, x.Left)
			r, rok := foldedBool(pkg, x.Right)
			decides := x.Op == ast.BinOr
			if lok && l == decides || rok && r == decides {
				return decides, true
			}
			return !decides, lok && rok
		case ast.BinEq, ast.BinNeq, ast.BinLt, ast.BinLte, ast.BinGt, ast.BinGte:
			return foldedComparison(pkg, x)
		}
	}
	return false, false
}

// foldedComparison is foldedBool of a comparison.
func foldedComparison(pkg *ir.Package, x *ir.Binary) (value, known bool) {
	if l, ok := foldedInt(x.Left); ok {
		r, ok := foldedInt(x.Right)
		if !ok {
			return false, false
		}
		switch x.Op {
		case ast.BinLt:
			return l < r, true
		case ast.BinLte:
			return l <= r, true
		case ast.BinGt:
			return l > r, true
		case ast.BinGte:
			return l >= r, true
		}
		return (l == r) == (x.Op == ast.BinEq), true
	}
	if x.Op != ast.BinEq && x.Op != ast.BinNeq {
		return false, false
	}
	if l, ok := foldedBool(pkg, x.Left); ok {
		r, ok := foldedBool(pkg, x.Right)
		return (l == r) == (x.Op == ast.BinEq), ok
	}
	left, right := unwrapOption(x.Left), unwrapOption(x.Right)
	l, lok := enumMember(pkg, left)
	r, rok := enumMember(pkg, right)
	lnull, rnull := holdsNull(left), holdsNull(right)
	if !lok && !lnull || !rok && !rnull || lok && rok && !left.ExprType().Equal(right.ExprType()) {
		return false, false
	}
	return (lnull == rnull && l == r) == (x.Op == ast.BinEq), true
}

// unwrapOption is the value e puts in an option, or e where it puts none.
func unwrapOption(e ir.Expr) ir.Expr {
	if conv, ok := e.(*ir.Conversion); ok && ir.IsOptionWrap(conv) {
		return conv.Operand
	}
	return e
}

// foldedInt is the int e's literals settle: one, or a sum or difference of
// them, as a recursion's `depth + 1` is once spliced.
func foldedInt(e ir.Expr) (int, bool) {
	switch x := e.(type) {
	case *ir.Literal:
		if x.Type != nil && x.Type.Kind == ir.TypeInt {
			n, err := strconv.Atoi(x.Value)
			return n, err == nil
		}
	case *ir.Binary:
		if x.Op != ast.BinAdd && x.Op != ast.BinSub {
			return 0, false
		}
		l, lok := foldedInt(x.Left)
		r, rok := foldedInt(x.Right)
		if !lok || !rok {
			return 0, false
		}
		if x.Op == ast.BinSub {
			return l - r, true
		}
		return l + r, true
	}
	return 0, false
}

// enumMember is the member e names, where e names one of a plain enum.
func enumMember(pkg *ir.Package, e ir.Expr) (string, bool) {
	id, ok := e.(*ir.Ident)
	if !ok || id.Member == "" || id.Type == nil || id.Type.Kind != ir.TypeEnum || ir.PayloadEnum(pkg, id.Type) != nil {
		return "", false
	}
	return id.Member, true
}
