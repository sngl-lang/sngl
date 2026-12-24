package checker

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// checkComputed holds what `async.compute` is handed to work another thread
// may do. The literal's reads are copied where the call is made
// (lower.passClosedComputes), so it may read any var; what it calls reads
// where it runs, and so is a const func.
func (c *checker) checkComputed(pkg *ir.Package) {
	_ = ir.Walk(pkg, func(n ir.Node) error {
		call, ok := n.(*ir.Call)
		if !ok || call.Func.In(c.pkg) == nil || call.Func.In(c.pkg).Intrinsic != ir.AsyncComputeIntrinsic || len(call.Args) != 1 {
			return nil
		}
		if carriesFuncs(call.Type) {
			c.error(callExprPos(call), "async.compute answers a function: only values come back from another thread")
			return nil
		}
		switch f := call.Args[0].Value.(type) {
		case *ir.Lambda:
			c.checkComputedBody(f)
		case *ir.Ident:
			if fn, ok := f.Sym.In(c.pkg).(*ir.Func); ok {
				if !fn.Const {
					name := funcDeclName(fn)
					c.error(identPos(f), "async.compute runs %s, which is not const (declare it const func %s)", name, name)
				}
				return nil
			}
			c.error(callExprPos(call), "async.compute takes a function literal or a const func, not a function held in a variable")
		default:
			c.error(callExprPos(call), "async.compute takes a function literal or a const func")
		}
		return nil
	})
}

func (c *checker) checkComputedBody(l *ir.Lambda) {
	report := func(pos ast.Pos, format string, args ...any) {
		c.error(pos, "async.compute "+format, args...)
	}
	_ = ir.Walk(l.Func.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if v, ok := x.Sym.In(c.pkg).(*ir.Var); ok && !v.IsConst && carriesFuncs(x.ExprType()) {
				report(identPos(x), "reads %q, which holds a function: only values go to another thread", v.Name)
				return nil
			}
			switch s := x.Sym.In(c.pkg).(type) {
			case *ir.Context:
				report(identPos(x), "reads context %q, which another thread may not", s.Name)
			case *ir.Var:
				if s.NodeHandle {
					report(identPos(x), "reads node %q, which another thread may not", s.Name)
				}
			}
		case *ir.Call:
			fn := x.Func.In(c.pkg)
			if fn == nil {
				if _, ok := x.Callee.(*ir.Lambda); !ok && x.Callee != nil {
					report(callExprPos(x), "calls a function value, which may read what another thread may not")
				}
				return nil
			}
			if !fn.Const {
				name := funcDeclName(fn)
				report(callExprPos(x), "calls %s, which is not const (declare it const func %s)", name, name)
			}
		}
		return nil
	})
}
