package lower

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// singleHalves builds what a settle ends and begins of each bracket of g no loop repeats.
//
// Where the scope settles again, the position and its key are read once a
// pass, ahead of every handler, as the interpreter describes the whole tree
// before it ends or begins anything:
//
//	__effectN_want = false
//	<the if chain> { __effectN_want = true; __effectN_next = <on> }
//	if __effectN_live && (!__effectN_want || __effectN_key != __effectN_next) {
//	    __effectN_live = false
//	    __effectN_unmount()
//	}
//	... every other bracket's ...
//	if __effectN_want && !__effectN_live {
//	    __effectN_live = true
//	    __effectN_key = __effectN_next
//	    __effectN_mount()
//	}
//
// want is only kept under an `if`, next only for a bracket with a key, and
// neither where nothing runs between the two halves to move them.
func (st *effectState) singleHalves(g *effectGroup) {
	// ran says a handler of the pass may run before the bracket's up reads
	// its key.
	ran := false
	for _, fx := range g.fxs {
		ran = ran || fx.unmount != nil
	}
	for _, fx := range g.fxs {
		if fx.single {
			st.singleHalf(g, fx, ran)
		}
		ran = ran || fx.mount != nil || fx.enter != nil
	}
}

func (st *effectState) singleHalf(g *effectGroup, fx *loweredEffect, ran bool) {
	o := &ir.Owner{Comp: fx.comp}
	begin := func(key ir.Expr) []ir.Stmt {
		var out []ir.Stmt
		if g.called || fx.tear != nil {
			out = append(out, st.setFlag(fx.live, true))
		}
		if fx.keyVar != nil {
			out = append(out, &ir.Assign{Target: st.varIdent(fx.keyVar), Op: ast.AssignSet, Value: key})
		}
		if fx.mount != nil {
			out = append(out, startOf(fx.mount))
		}
		return out
	}
	if !g.called {
		fx.begins = st.positionBlock(fx.prefix, fx.frames, begin(deepCloneExpr(fx.on)))
		return
	}

	not := func(e ir.Expr) ir.Expr { return &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: e} }
	join := func(op ast.BinaryOp, a, b ir.Expr) ir.Expr {
		if a == nil {
			return b
		}
		if b == nil {
			return a
		}
		return &ir.Binary{Type: ir.TypBool, Op: op, Left: a, Right: b}
	}
	if !ran && len(fx.frames) == 0 {
		cond := not(st.varIdent(fx.live))
		if fx.on == nil {
			fx.begins = []ir.Stmt{&ir.If{Cond: cond, Body: begin(nil)}}
			return
		}
		next := &ir.Var{Name: fx.prefix + "_next", Type: fx.elem, Synthesized: true}
		fx.begins = []ir.Stmt{
			&ir.LocalVar{Name: next.Name, Type: next.Type, Sym: next, Init: deepCloneExpr(fx.on)},
			&ir.If{
				Cond: join(ast.BinOr, cond, rebuildDiffers(st.pkg, st.varIdent(fx.keyVar), st.varIdent(next), fx.elem)),
				Body: begin(st.varIdent(next)),
			},
		}
		return
	}

	var describe, down []ir.Stmt
	var want, gone, differs ir.Expr
	var key ir.Expr
	if len(fx.frames) > 0 {
		v := st.flagVar(o, fx.prefix+"_want")
		down = append(down, st.setFlag(v, false))
		describe = append(describe, st.setFlag(v, true))
		want, gone = st.varIdent(v), not(st.varIdent(v))
	}
	if fx.on != nil {
		next := &ir.Var{Name: fx.prefix + "_next", Type: fx.elem, Init: ir.ZeroExpr(fx.elem), Synthesized: true}
		st.addVar(o, next)
		describe = append(describe, &ir.Assign{Target: st.varIdent(next), Op: ast.AssignSet, Value: deepCloneExpr(fx.on)})
		key = st.varIdent(next)
		differs = rebuildDiffers(st.pkg, st.varIdent(fx.keyVar), st.varIdent(next), fx.elem)
	}
	down = append(down, st.positionBlock(fx.prefix, fx.frames, describe)...)
	if stale := join(ast.BinOr, gone, differs); stale != nil {
		end := []ir.Stmt{st.setFlag(fx.live, false)}
		if fx.unmount != nil {
			end = append(end, startOf(fx.unmount))
		}
		down = append(down, &ir.If{Cond: join(ast.BinAnd, st.varIdent(fx.live), stale), Body: end})
	}
	fx.ends = down
	fx.begins = []ir.Stmt{&ir.If{Cond: join(ast.BinAnd, want, not(st.varIdent(fx.live))), Body: begin(key)}}
}

// singleTear ends the one lifetime fx holds, if it holds one.
func (st *effectState) singleTear(fx *loweredEffect) *ir.Func {
	return &ir.Func{
		Name:        fx.prefix + "_teardown",
		Return:      ir.TypVoid,
		Purity:      ir.PurityMutates,
		Synthesized: true,
		Block: []ir.Stmt{&ir.If{
			Cond: st.varIdent(fx.live),
			Body: []ir.Stmt{st.setFlag(fx.live, false), startOf(fx.unmount)},
		}},
	}
}
