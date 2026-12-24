package lower

import (
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passStartedValues hands each `async.start` a literal: `start(f)` is
// `start(func() { f() })`, so f is called as any function is, and one held in
// the program's state is read on the drawing thread.
var passStartedValues = pass{
	name:    "StartedValues",
	enabled: func(Features) bool { return true },
	apply:   applyStartedValues,
}

func applyStartedValues(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	return ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) {
		c, ok := e.(*ir.Call)
		if !ok || !isStart(pkg, c) {
			return e, nil
		}
		f := c.Args[0].Value
		if callbackFunc(pkg, f) != nil {
			return e, nil
		}
		call := &ir.Call{AST: c.AST, Callee: f, Type: ir.TypVoid}
		if id, ok := f.(*ir.Ident); ok {
			if fn, ok := id.Sym.In(pkg).(*ir.Func); ok {
				call.Callee, call.Func = nil, ir.RefTo(fn)
			}
		}
		started := *c
		started.Frozen = false
		started.Args = []ir.CallArg{{Name: c.Args[0].Name, Value: thunk([]ir.Stmt{&ir.CallStmt{Call: call}})}}
		return &started, nil
	})
}

// passAsyncStart makes each `async.start(f)` that waits for nothing the plain
// call `f()` it is. Without suspension that is every one: passAsyncOffload has
// split what waits. A language that suspends keeps the one that waits, to call
// without awaiting.
var passAsyncStart = pass{
	name:    "AsyncStart",
	seeks:   holdsStart,
	keeps:   true,
	enabled: func(Features) bool { return true },
	apply:   applyAsyncStart,
}

func applyAsyncStart(pkg *ir.Package, caps Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		cs, ok := n.(*ir.CallStmt)
		if !ok || !isStart(pkg, cs.Call) {
			return nil
		}
		f := cs.Call.Args[0].Value
		fn := callbackFunc(pkg, f)
		if caps.AsyncCalls && (fn == nil || fn.IsAsync || ir.BlockHasFuncvarAsyncCall(fn.Block, pkg.PointsTo)) {
			return nil
		}
		if l, ok := f.(*ir.Lambda); ok && len(l.Func.Block) == 1 {
			if only, ok := l.Func.Block[0].(*ir.CallStmt); ok {
				cs.Call = only.Call
				return nil
			}
		}
		cs.Call = &ir.Call{AST: cs.Call.AST, Callee: f, Type: ir.TypVoid}
		return nil
	})
	return nil
}

func isStart(pkg *ir.Package, c *ir.Call) bool {
	return c != nil && c.Func.In(pkg) != nil && c.Func.In(pkg).Intrinsic == AsyncStartIntrinsic && len(c.Args) == 1
}

// startedIn hands f each function literal block starts.
func startedIn(pkg *ir.Package, block []ir.Stmt, f func(*ir.Func)) {
	_ = ir.Walk(block, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && isStart(pkg, c) {
			if l, ok := c.Args[0].Value.(*ir.Lambda); ok {
				f(l.Func)
			}
		}
		return nil
	})
}

// ownScheduler reports whether fn is a scheduler the program declares. The
// library's call back on the thread their platform draws on, which is what
// `schedules` says; a program's may be `time.AfterFunc`, which calls back on a
// goroutine of its own.
func ownScheduler(fn *ir.Func) bool {
	return fn != nil && fn.NativeSchedules && (fn.Pkg == nil || !fn.Pkg.Library)
}

// ownCallbacks hands f each function a program's scheduler is given to call
// that answers nothing, and the slot it is written in.
func ownCallbacks(pkg *ir.Package, f func(slot *ir.Expr, sig *ir.FuncSig)) {
	_ = ir.Walk(pkg, func(n ir.Node) error {
		c, ok := n.(*ir.Call)
		if !ok || !ownScheduler(c.Func.In(pkg)) {
			return nil
		}
		for i, a := range c.Args {
			if a.Value == nil {
				continue
			}
			if t := a.Value.ExprType(); t != nil && t.Sig != nil && returnsNothing(&ir.Func{Return: t.Sig.Return}) {
				f(&c.Args[i].Value, t.Sig)
			}
		}
		return nil
	})
}

// literalCallbacks makes each such function a literal calling it, whose body
// postCallbacks can post.
func literalCallbacks(pkg *ir.Package) {
	ownCallbacks(pkg, func(slot *ir.Expr, sig *ir.FuncSig) {
		if callbackFunc(pkg, *slot) != nil {
			return
		}
		call := &ir.Call{Callee: *slot, Type: ir.TypVoid}
		if id, ok := (*slot).(*ir.Ident); ok {
			if fn, ok := id.Sym.In(pkg).(*ir.Func); ok {
				call.Callee, call.Func = nil, ir.RefTo(fn)
			}
		}
		l := &ir.Lambda{Type: (*slot).ExprType(), Func: &ir.Func{Return: ir.TypVoid}}
		for i, p := range sig.Params {
			param := &ir.Param{Name: "__cb_arg" + strconv.Itoa(i), Type: p.Type}
			l.Func.Params = append(l.Func.Params, param)
			call.Args = append(call.Args, ir.CallArg{Value: &ir.Ident{Name: param.Name, Type: p.Type, Sym: ir.SymRef(param)}})
		}
		l.Func.Block = []ir.Stmt{&ir.CallStmt{Call: call}}
		*slot = l
	})
}

// postCallbacks hands the drawing thread what a program's scheduler calls.
func postCallbacks(pkg *ir.Package) {
	ownCallbacks(pkg, func(slot *ir.Expr, _ *ir.FuncSig) {
		if fn := callbackFunc(pkg, *slot); fn != nil && len(fn.Block) > 0 {
			fn.Block = []ir.Stmt{callStmt(AsyncDoIntrinsic, closure(fn.Block))}
		}
	})
}

// callPos is the call's own position rather than the statement's. allBlocks
// hands over a view body before the handler bodies hanging off it, so a post
// written inside a `@click` inside a `vbox` was reported at the vbox.
func callPos(c *ir.Call, s ir.Stmt) ast.Pos {
	if c.AST != nil {
		return c.AST.Pos
	}
	return ir.StmtPos(s)
}

func describeBuild(opts Options) string {
	switch {
	case opts.Language != "" && opts.Platform != "":
		return opts.Language + " on " + opts.Platform
	case opts.Language != "":
		return opts.Language
	case opts.Platform != "":
		return opts.Platform
	}
	return "this build"
}
