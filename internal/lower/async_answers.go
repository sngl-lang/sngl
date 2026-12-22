package lower

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// answersToSplit is each function that waits, answers a value and writes the
// program's state, whose writes and the reads after them are the loop's.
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

func (st *offloadState) hasAnswer(e ir.Expr) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			found = found || st.isAnswer(x)
		}
		return nil
	})
	return found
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

// lift binds each call answersToSplit names to a local, and what e evaluates
// before one.
func (st *offloadState) lift(e ir.Expr) ([]ir.Stmt, ir.Expr, error) {
	if !st.hasAnswer(e) {
		return nil, e, nil
	}
	var pre []ir.Stmt
	bind := func(e ir.Expr) ir.Expr {
		decl, got := st.bindLocal(e)
		pre = append(pre, decl)
		return got
	}
	inOrder := func(slots ...*ir.Expr) error {
		last := -1
		for i, s := range slots {
			if *s != nil && st.hasAnswer(*s) {
				last = i
			}
		}
		for i, s := range slots {
			if *s == nil {
				continue
			}
			p, v, err := st.lift(*s)
			if err != nil {
				return err
			}
			pre = append(pre, p...)
			if i < last && !isConstLeaf(v) && !isInstanceArg(v.ExprType()) {
				v = bind(v)
			}
			*s = v
		}
		return nil
	}
	chosen := func(first ir.Expr, when func(got ir.Expr) ir.Expr, other ir.Expr) (ir.Expr, error) {
		got := bind(first)
		p, v, err := st.lift(other)
		if err != nil {
			return nil, err
		}
		pre = append(pre, &ir.If{Cond: when(got), Body: append(p, &ir.Assign{Target: got, Value: v})})
		return got, nil
	}

	var err error
	switch x := e.(type) {
	case *ir.Call:
		slots := []*ir.Expr{&x.Receiver, &x.Callee}
		for i := range x.Args {
			slots = append(slots, &x.Args[i].Value)
		}
		if err = inOrder(slots...); err == nil && st.isAnswer(x) {
			e = bind(x)
		}
	case *ir.Binary:
		if x.Op == ast.BinAnd || x.Op == ast.BinOr {
			var p []ir.Stmt
			p, x.Left, err = st.lift(x.Left)
			pre = append(pre, p...)
			if err != nil || !st.hasAnswer(x.Right) {
				break
			}
			e, err = chosen(x.Left, func(got ir.Expr) ir.Expr {
				if x.Op == ast.BinAnd {
					return got
				}
				return &ir.Unary{Op: ast.UnaryNot, Operand: got, Type: ir.TypBool}
			}, x.Right)
			break
		}
		err = inOrder(&x.Left, &x.Right)
	case *ir.Unary:
		err = inOrder(&x.Operand)
	case *ir.Conversion:
		err = inOrder(&x.Operand)
	case *ir.CConvert:
		err = inOrder(&x.Operand)
	case *ir.Select:
		err = inOrder(&x.Operand)
	case *ir.Spread:
		err = inOrder(&x.Operand)
	case *ir.Index:
		err = inOrder(&x.Operand, &x.Idx)
	case *ir.ListLit:
		var slots []*ir.Expr
		for i := range x.Elems {
			slots = append(slots, &x.Elems[i])
		}
		err = inOrder(slots...)
	case *ir.StructLit:
		var slots []*ir.Expr
		for i := range x.Fields {
			slots = append(slots, &x.Fields[i].Value)
		}
		err = inOrder(slots...)
	case *ir.MapLitIR:
		var slots []*ir.Expr
		for i := range x.Entries {
			slots = append(slots, &x.Entries[i].Key, &x.Entries[i].Value)
		}
		err = inOrder(slots...)
	default:
		s := &ir.LocalVar{Init: e}
		return nil, nil, ir.Decline(st.platform, "%s: this call waits and writes the program's state inside an expression %s cannot go on from: bind what it answers to a var first", waitingCallPos(st.pkg, s), platformOrThis(st.platform))
	}
	return pre, e, err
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
