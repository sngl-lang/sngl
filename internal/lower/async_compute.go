package lower

import (
	"maps"
	"strconv"

	"duckfam.us/sngl/ir"
)

// passClosedComputes closes what each `async.compute` runs: a literal reading
// what is around it becomes one with a parameter for each thing read, and the
// call is handed copies of those. A target then moves a function and values to
// another thread, and passAsyncOffload reads the values on the drawing one, as
// it does any waiting call's arguments.
var passClosedComputes = pass{
	name:    "ClosedComputes",
	enabled: func(Features) bool { return true },
	apply:   applyClosedComputes,
}

func applyClosedComputes(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	return ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) {
		c, ok := e.(*ir.Call)
		if !ok || !isCompute(pkg, c) || len(c.Args) != 1 {
			return e, nil
		}
		l, ok := c.Args[0].Value.(*ir.Lambda)
		if !ok {
			call := &ir.Call{AST: c.AST, Callee: c.Args[0].Value, Type: c.Type}
			if id, ok := c.Args[0].Value.(*ir.Ident); ok {
				if fn, ok := id.Sym.In(pkg).(*ir.Func); ok {
					call.Callee, call.Func = nil, ir.RefTo(fn)
				}
			}
			l = &ir.Lambda{Type: c.Args[0].Value.ExprType(), Func: &ir.Func{Return: c.Type, Block: []ir.Stmt{&ir.Return{Value: call}}}}
		}
		fn := *l.Func
		fn.Frozen = false
		fn.Block = deepCloneStmts(l.Func.Block)
		closed := *c
		closed.Frozen = false
		closed.Args = nil
		params := map[ir.Symbol]*ir.Param{}
		var values []ir.CallArg
		var sig []*ir.Param
		for i, captured := range analyzeCaptures(pkg, fn.Block, fn.Params) {
			t := captured.Sym.SymType()
			p := &ir.Param{Name: "__compute_arg" + strconv.Itoa(i), Type: t}
			params[captured.Sym] = p
			sig = append(sig, p)
			values = append(values, ir.CallArg{Value: ir.ValueCopy(&ir.Ident{Name: captured.Sym.SymName(), Type: t, Sym: ir.SymRef(captured.Sym)})})
		}
		if err := ir.RewriteExprs(fn.Block, func(e ir.Expr) (ir.Expr, error) {
			if id, ok := e.(*ir.Ident); ok {
				if p := params[id.Sym.In(pkg)]; p != nil {
					return &ir.Ident{AST: id.AST, Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}, nil
				}
			}
			return e, nil
		}); err != nil {
			return nil, err
		}
		fn.Params = sig
		lit := &ir.Lambda{Type: &ir.Type{Kind: ir.TypeFunc, Sig: &ir.FuncSig{Params: sig, Return: c.Type}}, Func: &fn}
		closed.Args = append([]ir.CallArg{{Value: lit}}, values...)
		return &closed, nil
	})
}

func isCompute(pkg *ir.Package, c *ir.Call) bool {
	fn := c.Func.In(pkg)
	return fn != nil && fn.Intrinsic == AsyncComputeIntrinsic
}

// staysOff reports whether the first of rest, which waits for nothing, is
// worked out where the wait before it was: it computes from what was made
// there, so going back to the drawing thread for it is a switch for nothing.
// One worth no goroutine of its own stays only on the way to another wait.
func (st *offloadState) staysOff(rest []ir.Stmt, made map[ir.Symbol]bool) bool {
	if st.workOnLoop || !st.computes(rest[0], made) {
		return false
	}
	if st.callsBody(*answerOf(rest[0])) {
		return true
	}
	here := maps.Clone(made)
	for _, s := range rest {
		if st.flat(s) {
			return !st.startsFromState(s)
		}
		lv, ok := s.(*ir.LocalVar)
		if !ok || !st.computes(s, here) {
			return false
		}
		here[lv.Sym] = true
	}
	return false
}

func (st *offloadState) computes(s ir.Stmt, made map[ir.Symbol]bool) bool {
	switch n := s.(type) {
	case *ir.LocalVar:
		if n.Sym == nil {
			return false
		}
	case *ir.Assign:
	default:
		return false
	}
	value := *answerOf(s)
	if value == nil || value.ExprType() == nil {
		return false
	}
	own := boundWithin(s)
	pure := true
	_ = ir.WalkExprs(s, func(e ir.Expr) error {
		if a, ok := s.(*ir.Assign); ok && e == a.Target {
			return ir.SkipDir
		}
		switch x := e.(type) {
		case *ir.Ident:
			switch sym := x.Sym.In(st.pkg).(type) {
			case *ir.Var:
				pure = pure && (sym.IsConst && !sym.NodeHandle || made[sym] || own[sym])
			case *ir.Param, *ir.LoopVar:
				pure = pure && own[sym]
			case *ir.Func:
				pure = pure && (sym.Const || sym.Purity == ir.PurityPure)
			default:
				pure = false
			}
		case *ir.Call:
			fn := x.Func.In(st.pkg)
			pure = pure && fn != nil && (fn.Const || fn.Purity == ir.PurityPure) && x.ErrorHandler == nil
		case *ir.Lambda, *ir.Closure:
			pure = false
		}
		return nil
	})
	return pure
}

// callsBody reports whether e calls a function the program or the library
// wrote, which may take any time, rather than an operation of the target's.
func (st *offloadState) callsBody(e ir.Expr) bool {
	found := false
	_ = ir.WalkExprs(e, func(e ir.Expr) error {
		if c, ok := e.(*ir.Call); ok {
			fn := c.Func.In(st.pkg)
			found = found || fn != nil && fn.Intrinsic == "" && len(fn.Block) > 0
		}
		return nil
	})
	return found
}
