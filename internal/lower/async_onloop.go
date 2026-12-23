package lower

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// AsyncRunIntrinsic is AsyncDoIntrinsic with the caller waiting until its
// argument has run.
const AsyncRunIntrinsic = "async.run"

// IsPost reports whether a call of fn runs what it is handed on the drawing
// thread.
func IsPost(fn *ir.Func) bool {
	return fn != nil && (fn.Intrinsic == AsyncDoIntrinsic || fn.Intrinsic == AsyncRunIntrinsic)
}

// onLoop is block, run whole on a goroutine, with what it does between its
// waits run on the drawing thread while it waits (design/language.md).
func (st *offloadState) onLoop(block []ir.Stmt) []ir.Stmt {
	var out, held []ir.Stmt
	flush := func(rest []ir.Stmt) {
		out = append(out, st.runHeld(held, rest)...)
		held = nil
	}
	for len(block) > 0 {
		s := block[0]
		if !st.leavesLoop(s) {
			held, block = append(held, s), block[1:]
			continue
		}
		if pre, ok := st.settle(s); ok {
			block = append(pre, block[1:]...)
			continue
		}
		flush(block)
		out, block = append(out, st.onLoopWithin(s)), block[1:]
	}
	flush(nil)
	return out
}

func (st *offloadState) leavesLoop(s ir.Stmt) bool {
	if n, ok := s.(*ir.If); ok && n.Guarded() && (n.Catch != nil && n.Catch.Func != nil && st.blockWaits(n.Catch.Func.Block) || st.blockWaits(n.Finally)) {
		return true
	}
	return st.stmtWaits(s)
}

// settle is what s becomes once all it reads of the program is bound ahead of
// it, and false where nothing is left to bind.
func (st *offloadState) settle(s ir.Stmt) ([]ir.Stmt, bool) {
	l := &waitLifter{st: st, is: func(e ir.Expr) bool {
		c, ok := e.(*ir.Call)
		return ok && st.callWaits(c)
	}}
	bind := func(e *ir.Expr) []ir.Stmt {
		if !st.exprWaits(*e) {
			if !st.touches(*e) {
				return nil
			}
			decl, got := st.bindLocal(*e)
			*e = got
			return []ir.Stmt{decl}
		}
		pre, v := l.lift(*e)
		*e = v
		return pre
	}
	with := func(pre []ir.Stmt) ([]ir.Stmt, bool) { return append(pre, s), len(pre) > 0 }
	switch n := s.(type) {
	case *ir.LocalVar:
		c, ok := n.Init.(*ir.Call)
		if !ok || !st.callWaits(c) {
			return with(bind(&n.Init))
		}
		return with(st.settleCall(l, c))
	case *ir.Assign:
		decl, got := st.bindLocal(n.Value)
		n.Value = got
		return []ir.Stmt{decl, n}, true
	case *ir.CallStmt:
		if !st.callWaits(n.Call) {
			pre, v := l.lift(n.Call)
			n.Call = v.(*ir.Call)
			return with(pre)
		}
		return with(st.settleCall(l, n.Call))
	case *ir.Return:
		return with(bind(&n.Value))
	case *ir.If:
		return with(bind(&n.Cond))
	case *ir.Match:
		if slices.ContainsFunc(n.Heads()[len(n.Heads())-patterns(n):], func(e ir.Expr) bool { return st.exprWaits(e) || st.touches(e) }) {
			pre := bind(&n.Subject)
			return append(pre, n.Chain()...), true
		}
		return with(bind(&n.Subject))
	case *ir.For:
		if ir.DeriveIterKind(n) == ir.IterCondition {
			return st.testedInside(n), true
		}
		if n.Iter == nil {
			return nil, false
		}
		if c, ok := n.Iter.(*ir.Call); ok && ir.DeriveIterKind(n) == ir.IterCounted {
			return with(st.settleCall(l, c))
		}
		own := !st.exprWaits(n.Iter) && st.touches(n.Iter) && !ir.SharesNothing(n.Iter.ExprType())
		pre := bind(&n.Iter)
		if own {
			lv := pre[0].(*ir.LocalVar)
			lv.Init = ir.ValueCopy(lv.Init)
		}
		return with(pre)
	}
	return nil, false
}

func patterns(m *ir.Match) int {
	n := 0
	for _, a := range m.Arms {
		n += len(a.Patterns)
	}
	return n
}

// settleCall binds what c, which waits, is handed and called through.
func (st *offloadState) settleCall(l *waitLifter, c *ir.Call) []ir.Stmt {
	slots := []*ir.Expr{&c.Receiver, &c.Callee}
	for i := range c.Args {
		slots = append(slots, &c.Args[i].Value)
	}
	if slices.ContainsFunc(slots, func(e *ir.Expr) bool { return *e != nil && st.exprWaits(*e) }) {
		return l.within(func(l *waitLifter) { l.call(c) })
	}
	var pre []ir.Stmt
	for _, s := range slots {
		if *s != nil && !isInstanceArg((*s).ExprType()) && st.touches(*s) {
			decl, got := st.bindLocal(*s)
			pre, *s = append(pre, decl), got
		}
	}
	return pre
}

// testedInside is a loop over a condition as one that tests it in its body.
func (st *offloadState) testedInside(n *ir.For) []ir.Stmt {
	loop := *n
	loop.Iter, loop.IterKind, loop.Else = nil, ir.IterForever, nil
	stop := &ir.If{Cond: &ir.Unary{Op: ast.UnaryNot, Operand: n.Iter, Type: ir.TypBool}, Body: []ir.Stmt{&ir.Break{}}}
	if len(n.Else) == 0 {
		loop.Body = append([]ir.Stmt{stop}, n.Body...)
		return []ir.Stmt{&loop}
	}
	decl, ran := st.bindLocal(&ir.Literal{Type: ir.TypBool, Value: "false"})
	loop.Body = append([]ir.Stmt{stop, &ir.Assign{Target: ran, Value: &ir.Literal{Type: ir.TypBool, Value: "true"}}}, n.Body...)
	return []ir.Stmt{decl, &loop, &ir.If{Cond: &ir.Unary{Op: ast.UnaryNot, Operand: ran, Type: ir.TypBool}, Body: n.Else}}
}

func (st *offloadState) runOnLoop(fn *ir.Func) {
	if fn == nil || st.workOnLoop || st.ranOnLoop[fn] {
		return
	}
	st.ranOnLoop[fn] = true
	outer := st.returns
	st.returns = fn.Return
	fn.Block = st.onLoop(fn.Block)
	st.returns = outer
}

func (st *offloadState) onLoopWithin(s ir.Stmt) ir.Stmt {
	switch n := s.(type) {
	case *ir.If:
		if n.Catch != nil && n.Catch.Func != nil {
			n.Catch.Func.Block = st.onLoop(n.Catch.Func.Block)
		}
		n.Finally = st.onLoop(n.Finally)
	case *ir.CallStmt:
		st.onLoopInCall(n.Call)
	case *ir.LocalVar:
		if c, ok := n.Init.(*ir.Call); ok {
			st.onLoopInCall(c)
		}
	}
	for _, b := range ir.TransparentBlocks(s) {
		*b = st.onLoop(*b)
	}
	return s
}

func (st *offloadState) onLoopInCall(c *ir.Call) {
	st.onLoopHeard(c)
	if l, ok := c.Callee.(*ir.Lambda); ok {
		st.runOnLoop(l.Func)
	}
}

func (st *offloadState) onLoopHeard(c *ir.Call) {
	if c.ErrorMode == ir.ErrorPerCall && c.ErrorHandler != nil {
		st.runOnLoop(c.ErrorHandler.Func)
	}
}

// touches reports whether n is for the drawing thread to evaluate.
func (st *offloadState) touches(n any) bool {
	found := false
	_ = ir.Walk(n, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			fn := x.Func.In(st.pkg)
			found = found || fn == nil || fn.Purity != ir.PurityPure
		case *ir.Assign:
			found = found || writesNodeProp(x)
		case *ir.Toggle, *ir.Emit, *ir.CanvasRedrawStmt:
			found = true
		case *ir.Ident:
			switch sym := x.Sym.In(st.pkg).(type) {
			case *ir.Var:
				found = found || st.state[sym]
			case *ir.Param:
				found = found || st.props[sym]
			}
			found = found || x.IsElementRef || x.Type != nil && x.Type.Kind == ir.TypeRef
		}
		if found {
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// runHeld runs stmts on the drawing thread, declaring ahead what rest goes on
// to read of them and leaving after them as one of them would have.
func (st *offloadState) runHeld(stmts, rest []ir.Stmt) []ir.Stmt {
	if !st.touches(stmts) {
		return stmts
	}
	var out, body []ir.Stmt
	for _, s := range stmts {
		lv, ok := s.(*ir.LocalVar)
		if !ok || !readLater(st.pkg, rest, lv) {
			body = append(body, s)
			continue
		}
		decl := *lv
		decl.Init = nil
		if decl.Type == nil {
			decl.Type = lv.Init.ExprType()
		}
		out = append(out, &decl)
		if lv.Init != nil {
			id := &ir.Ident{Name: lv.Name, Type: decl.Type, Synthesized: true}
			if lv.Sym != nil {
				id.Sym = ir.SymRef(lv.Sym)
			}
			body = append(body, &ir.Assign{Target: id, Value: lv.Init})
		}
	}
	ends := !returnsNothing(&ir.Func{Return: st.returns}) && endsHere(st.pkg, body)
	ex := &exits{st: st}
	body = ex.block(body, false)
	if ends {
		ex.answer()
	}
	out = append(out, ex.decls...)
	out = append(out, callStmt(AsyncRunIntrinsic, closure(body)))
	out = append(out, ex.after...)
	if ends {
		out = append(out, &ir.Return{Value: ex.value})
	}
	return out
}

// endsHere reports whether nothing runs after block, which the host has to see
// of a function that answers.
func endsHere(pkg *ir.Package, block []ir.Stmt) bool {
	if len(block) == 0 {
		return false
	}
	switch n := block[len(block)-1].(type) {
	case *ir.CallStmt:
		return ir.IsErrorRaiseFunc(n.Call.Func.In(pkg))
	case *ir.Return:
		return true
	case *ir.If:
		return n.Catch == nil && endsHere(pkg, n.Body) && (len(n.Finally) > 0 || endsHere(pkg, n.Else))
	case *ir.Match:
		return len(n.Arms) > 0 && n.Unasked(len(n.Arms)-1) && !slices.ContainsFunc(n.Arms, func(a *ir.MatchArm) bool { return !endsHere(pkg, a.Body) })
	case *ir.For:
		return n.Iter == nil && !(&ir.Match{Arms: []*ir.MatchArm{{Body: n.Body}}}).BreaksOut()
	}
	return false
}

func readLater(pkg *ir.Package, stmts []ir.Stmt, lv *ir.LocalVar) bool {
	found := false
	_ = ir.Walk(stmts, func(n ir.Node) error {
		id, ok := n.(*ir.Ident)
		if ok && (lv.Sym != nil && id.Sym.In(pkg) == ir.Symbol(lv.Sym) || lv.Sym == nil && id.Name == lv.Name) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// exits turns what leaves the statements a closure holds -- a return, a break
// or a continue of a loop around them -- into a return of the closure and what
// is done after it.
type exits struct {
	st    *offloadState
	decls []ir.Stmt
	after []ir.Stmt
	value ir.Expr
	flags map[string]ir.Expr
}

func (x *exits) block(stmts []ir.Stmt, inLoop bool) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.Return:
			var leave ir.Stmt = &ir.Return{AST: n.AST}
			if n.Value != nil {
				x.answer()
				out = append(out, &ir.Assign{Target: x.value, Value: n.Value})
				leave = &ir.Return{AST: n.AST, Value: x.value}
			}
			out = append(out, x.leave("return", leave)...)
		case *ir.Break:
			if inLoop {
				out = append(out, s)
				continue
			}
			out = append(out, x.leave("break", n)...)
		case *ir.Continue:
			if inLoop {
				out = append(out, s)
				continue
			}
			out = append(out, x.leave("continue", n)...)
		default:
			if loop, ok := n.(*ir.For); ok {
				loop.Body, loop.Else = x.block(loop.Body, true), x.block(loop.Else, inLoop)
			} else {
				for _, b := range ir.TransparentBlocks(n) {
					*b = x.block(*b, inLoop)
				}
			}
			out = append(out, s)
		}
	}
	return out
}

func (x *exits) answer() {
	if x.value != nil {
		return
	}
	name := "__async_got" + strconv.Itoa(x.st.conds)
	x.st.conds++
	sym := &ir.Var{Name: name, Type: x.st.returns, Synthesized: true}
	x.decls = append(x.decls, &ir.LocalVar{Name: name, Type: sym.Type, Sym: sym})
	x.value = &ir.Ident{Name: name, Type: sym.Type, Sym: ir.SymRef(sym), Synthesized: true}
}

func (x *exits) leave(how string, s ir.Stmt) []ir.Stmt {
	flag := x.flags[how]
	if flag == nil {
		var decl ir.Stmt
		decl, flag = x.st.bindLocal(&ir.Literal{Type: ir.TypBool, Value: "false"})
		if x.flags == nil {
			x.flags = map[string]ir.Expr{}
		}
		x.flags[how] = flag
		x.decls = append(x.decls, decl)
		x.after = append(x.after, &ir.If{Cond: flag, Body: []ir.Stmt{s}})
	}
	return []ir.Stmt{&ir.Assign{Target: flag, Value: &ir.Literal{Type: ir.TypBool, Value: "true"}}, &ir.Return{}}
}
