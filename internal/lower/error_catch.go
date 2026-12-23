package lower

import (
	"fmt"
	"strconv"

	"duckfam.us/sngl/ir"
)

// passErrorCatch makes each handler body holding a call resolved to a
// boundary's or window's @error one catch block (ir.If.Catch), so the raise
// unwinds as the host's exception through every caller between and ends the
// handler. A per-call @error is caught at its own call instead (catchAtCall),
// and its raising arguments are bound to temps first: the handler answers for
// the call, not for what was evaluated before it.
//
// Always on: a raise is a raise on every target.
var passErrorCatch = pass{
	name:    "ErrorCatch",
	enabled: func(Features) bool { return true },
	apply:   lowerErrorCatch,
}

func lowerErrorCatch(pkg *ir.Package, caps Features, _ Options) error {
	blocks := imperativeBlocks(pkg)
	spawned := spawnedBlocks(pkg)
	st := &errorCatchState{pkg: pkg, temps: newDeclCounter(pkg)}
	for _, block := range blocks {
		st.temps.in(block)
		st.perCall(block)
	}
	for _, block := range blocks {
		target, err := terminateTarget(*block)
		if err != nil {
			return err
		}
		if target == nil {
			continue
		}
		coverRaises(*block)
		if spawned[block] && !caps.WorkOnLoop {
			target = postedHandler(target)
		}
		*block = []ir.Stmt{catchBlock(*block, target)}
	}
	return nil
}

type errorCatchState struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	// temps numbers the bound arguments, per declaration.
	temps *declCounter
}

func catchBlock(body []ir.Stmt, h *ir.EventHandler) *ir.If {
	return &ir.If{Cond: &ir.Literal{Type: ir.TypBool, Value: "true"}, Body: body, Catch: h}
}

func (st *errorCatchState) perCall(block *[]ir.Stmt) {
	out := make([]ir.Stmt, 0, len(*block))
	for _, s := range *block {
		switch n := s.(type) {
		case *ir.If, *ir.For, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				st.perCall(b)
			}
		case *ir.CallStmt:
			c := n.Call
			if c != nil && c.ErrorMode == ir.ErrorPerCall && c.ErrorHandler != nil && !ir.IsErrorRaiseFunc(c.Func.In(st.pkg)) {
				out = append(out, st.bindRaisingArgs(c)...)
			}
		}
		out = append(out, s)
	}
	*block = out
}

// bindRaisingArgs moves the call's arguments into temps when one of them may
// raise, every argument so the order they are evaluated in is kept.
func (st *errorCatchState) bindRaisingArgs(c *ir.Call) []ir.Stmt {
	raises := false
	for _, a := range c.Args {
		if exprMayRaise(a.Value) {
			raises = true
			break
		}
	}
	if !raises {
		return nil
	}
	pre := make([]ir.Stmt, 0, len(c.Args))
	for i := range c.Args {
		v := c.Args[i].Value
		name := "__arg" + strconv.Itoa(st.temps.next())
		typ := v.ExprType()
		sym := &ir.Var{Name: name, Type: typ, Synthesized: true}
		pre = append(pre, &ir.LocalVar{Name: name, Type: typ, Init: v, Sym: sym})
		c.Args[i].Value = &ir.Ident{Name: name, Sym: ir.SymRef(sym), Type: typ}
	}
	return pre
}

// exprMayRaise reports whether e makes a call effect analysis resolved, short
// of a lambda body: a lambda is a value, and what it raises is its caller's.
func exprMayRaise(e ir.Expr) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Call:
			if x.ErrorMode != ir.ErrorNone {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}

// terminateTarget is the handler every raise the block resolved to a boundary
// or window answers to, reading through ifs and loops and into per-call
// handlers, whose raises are the statement's. Nil when there is none.
func terminateTarget(block []ir.Stmt) (*ir.EventHandler, error) {
	var target *ir.EventHandler
	var err error
	visitCoveredCalls(block, func(c *ir.Call) {
		if c.ErrorMode != ir.ErrorInvokeAndTerminate || c.ResolvedHandler == nil || err != nil {
			return
		}
		switch {
		case target == nil:
			target = c.ResolvedHandler
		case target != c.ResolvedHandler:
			// One handler body sits under one boundary, so every raise in it
			// resolves to the same place; two would need two catch points
			// and a decision about which statements each covers.
			err = fmt.Errorf("%s: one handler body resolves raises to two different handlers", ir.StmtPos(block[0]))
		}
	})
	return target, err
}

func coverRaises(block []ir.Stmt) {
	visitCoveredCalls(block, func(c *ir.Call) {
		if c.ErrorMode == ir.ErrorInvokeAndTerminate {
			c.ErrorMode = ir.ErrorBubble
		}
	})
}

// visitCoveredCalls calls f with every call the block makes: in its
// statements, in the blocks they hold and in the per-call handlers the walk
// reaches through their calls, but not in a lambda body, which is a block of
// its own.
func visitCoveredCalls(block []ir.Stmt, f func(*ir.Call)) {
	for _, s := range block {
		_ = ir.Walk(s, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Lambda:
				return ir.SkipDir
			case *ir.Call:
				f(x)
			}
			return nil
		})
	}
}

// spawnedBlocks is the lambda bodies passAsyncOffload handed to async.start:
// the half of a handler that runs off the thread the target draws on.
func spawnedBlocks(pkg *ir.Package) map[*[]ir.Stmt]bool {
	out := map[*[]ir.Stmt]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		c, ok := n.(*ir.Call)
		if !ok || c.Func.In(pkg) == nil || c.Func.In(pkg).Intrinsic != AsyncStartIntrinsic {
			return nil
		}
		for _, a := range c.Args {
			if l, ok := a.Value.(*ir.Lambda); ok && l.Func != nil {
				out[&l.Func.Block] = true
			}
		}
		return nil
	})
	return out
}

// postedHandler is h run back on the drawing thread: a catch in the spawned
// half recovers there, and the handler writes the model and its widgets.
func postedHandler(h *ir.EventHandler) *ir.EventHandler {
	if h.Func == nil {
		return h
	}
	fn := *h.Func
	fn.Block = []ir.Stmt{callStmt(AsyncDoIntrinsic, closure(h.Func.Block))}
	posted := *h
	posted.Func = &fn
	return &posted
}
