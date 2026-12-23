package lower

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

func (st *offloadState) answersToSplit(bodies []*ir.Func) map[*ir.Func]bool {
	var asking []*ir.Func
	for _, fn := range bodies {
		if _, declared := st.owners[fn]; declared && fn.IsAsync && !returnsNothing(fn) && len(fn.Block) > 0 && !fn.IsTest && !ir.TakesTest(fn) {
			asking = append(asking, fn)
		}
	}
	out := map[*ir.Func]bool{}
	for _, fn := range asking {
		if st.useOf(fn.Block).mutates() {
			out[fn] = true
		}
	}
	return out
}

func (st *offloadState) isAnswer(e ir.Expr) bool {
	c, ok := e.(*ir.Call)
	return ok && !c.Detached && st.answers[c.Func.In(st.pkg)] && !raises(c)
}

func answerOf(s ir.Stmt) *ir.Expr {
	switch n := s.(type) {
	case *ir.LocalVar:
		return &n.Init
	case *ir.Assign:
		return &n.Value
	}
	return nil
}

// waitLifter binds each call is names to a local, and what an expression
// evaluates before one.
type waitLifter struct {
	st  *offloadState
	is  func(ir.Expr) bool
	pre []ir.Stmt
}

func (l *waitLifter) has(e ir.Expr) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		if _, ok := n.(*ir.Lambda); ok {
			return ir.SkipDir
		}
		if e, ok := n.(ir.Expr); ok {
			found = found || l.is(e)
		}
		return nil
	})
	return found
}

func (l *waitLifter) lift(e ir.Expr) ([]ir.Stmt, ir.Expr) {
	in := &waitLifter{st: l.st, is: l.is}
	e = in.expr(e)
	return in.pre, e
}

// within is what f binds, lifting into a lifter of its own.
func (l *waitLifter) within(f func(*waitLifter)) []ir.Stmt {
	in := &waitLifter{st: l.st, is: l.is}
	f(in)
	return in.pre
// call leaves the place c writes where it is: bound, the write would land in
// a copy.
func (l *waitLifter) call(c *ir.Call) {
	slots := []*ir.Expr{&c.Receiver, &c.Callee}
	if _, literal := c.Callee.(*ir.Lambda); literal {
		slots = slots[:1]
	}
	written := mutatingCallReceiver(l.st.pkg, c)
	for i := range c.Args {
		if c.Args[i].Value != written {
			slots = append(slots, &c.Args[i].Value)
		}
	}
	l.inOrder(slots...)
}

}

func (l *waitLifter) bind(e ir.Expr) ir.Expr {
	decl, got := l.st.bindLocal(e)
	l.pre = append(l.pre, decl)
	return got
}

func (l *waitLifter) inOrder(slots ...*ir.Expr) {
	last := -1
	for i, s := range slots {
		if *s != nil && l.has(*s) {
			last = i
		}
	}
	for i, s := range slots {
		if *s == nil {
			continue
		}
		v := l.expr(*s)
		if i < last && !isConstLeaf(v) && !isInstanceArg(v.ExprType()) {
			v = l.bind(v)
		}
		*s = v
	}
}

// choose is got, which one of the two then holds.
func (l *waitLifter) choose(got, cond, yes, no ir.Expr) ir.Expr {
	arm := func(e ir.Expr) []ir.Stmt {
		if e == nil {
			return nil
		}
		pre, v := l.lift(e)
		return append(pre, &ir.Assign{Target: got, Value: v})
	}
	l.pre = append(l.pre, &ir.If{Cond: cond, Body: arm(yes), Else: arm(no)})
	return got
}

func (l *waitLifter) expr(e ir.Expr) ir.Expr {
	if !l.has(e) {
		return e
	}
	switch x := e.(type) {
	case *ir.Call:
		l.call(x)
		if l.is(x) {
			return l.bind(x)
		}
	case *ir.Binary:
		if x.Op != ast.BinAnd && x.Op != ast.BinOr || !l.has(x.Right) {
			l.inOrder(&x.Left, &x.Right)
			break
		}
		got := l.bind(l.expr(x.Left))
		if x.Op == ast.BinAnd {
			return l.choose(got, got, x.Right, nil)
		}
		return l.choose(got, &ir.Unary{Op: ast.UnaryNot, Operand: got, Type: ir.TypBool}, x.Right, nil)
	case *ir.Ternary:
		x.Cond = l.expr(x.Cond)
		if !l.has(x.Then) && !l.has(x.Else) {
			break
		}
		decl, got := l.st.bindLocal(x)
		decl.(*ir.LocalVar).Init = nil
		l.pre = append(l.pre, decl)
		return l.choose(got, x.Cond, x.Then, x.Else)
	case *ir.MatchExpr:
		if x.Subject != nil && !isConstLeaf(x.Subject) {
			x.Subject = l.bind(l.expr(x.Subject))
		}
		return l.expr(x.TernaryChain())
	case *ir.Unary:
		l.inOrder(&x.Operand)
	case *ir.Conversion:
		l.inOrder(&x.Operand)
	case *ir.CConvert:
		l.inOrder(&x.Operand)
	case *ir.Select:
		l.inOrder(&x.Operand)
	case *ir.Spread:
		l.inOrder(&x.Operand)
	case *ir.Index:
		l.inOrder(&x.Operand, &x.Idx)
	case *ir.ListLit:
		var slots []*ir.Expr
		for i := range x.Elems {
			slots = append(slots, &x.Elems[i])
		}
		l.inOrder(slots...)
	case *ir.StructLit:
		var slots []*ir.Expr
		for i := range x.Fields {
			slots = append(slots, &x.Fields[i].Value)
		}
		l.inOrder(slots...)
	case *ir.MapLitIR:
		var slots []*ir.Expr
		for i := range x.Entries {
			slots = append(slots, &x.Entries[i].Key, &x.Entries[i].Value)
		}
		l.inOrder(slots...)
	}
	return e
}

func (st *offloadState) answerCall(s ir.Stmt, c *ir.Call, rest []ir.Stmt, then after) ([]ir.Stmt, error) {
	name := st.fresh()
	t := c.Func.In(st.pkg).Return
	got := &ir.Param{Name: name, Type: t}
	if into := answerOf(s); into != nil {
		*into = &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(got), Synthesized: true}
		rest = append([]ir.Stmt{s}, rest...)
	}
	tail, err := st.transform(rest, then)
	if err != nil {
		return nil, err
	}
	l := thunk(tail)
	l.Func.Params = []*ir.Param{got}
	l.Type = ir.FuncOf(l.Func.Params, ir.TypVoid)
	return st.callThen(c, l)
}

func (st *offloadState) handBack(block []ir.Stmt, done *ir.Param) []ir.Stmt {
	returns := map[ir.Stmt]bool{}
	_ = ir.Walk(block, func(n ir.Node) error {
		switch n := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Return:
			returns[n] = true
		}
		return nil
	})
	return ir.RewriteBlocks(block, func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		for _, s := range stmts {
			if !returns[s] {
				out = append(out, s)
				continue
			}
			ret := s.(*ir.Return)
			got := ret.Value
			if st.exprWaits(got) {
				var decl ir.Stmt
				decl, got = st.bindLocal(got)
				out = append(out, decl)
			}
			out = append(out, &ir.CallStmt{Call: &ir.Call{
				Callee: &ir.Ident{Name: done.Name, Type: done.Type, Sym: ir.SymRef(done), Synthesized: true},
				Args:   []ir.CallArg{{Value: got}},
				Type:   ir.TypVoid,
			}}, &ir.Return{AST: ret.AST})
		}
		return out
	})
}
