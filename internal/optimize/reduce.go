package optimize

import (
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// reducedCall is a call of a library function the interpreter cannot answer,
// because its body builds a host value, as the one expression its body comes to
// once the arguments are bound: bubbletea's `boxLook({padding=4px}, true)` is
// `newStyle().paddingTop(1)…`. Nil where a branch is left unsettled, or where
// the expression would evaluate a computed value more than once.
func reducedCall(call *ir.Call, f *ir.Func, ctx *evalCtx) ir.Expr {
	if ctx == nil || f.PkgPath() == "" || f.Purity != ir.PurityPure || f.RecvParam != nil || len(f.RecvTypeParams) > 0 {
		return nil
	}
	body := ctx.bodyOf(f)
	if len(body) < 2 || !reducible(body) || !bodyUsesNativeCall(ctx.pkg, f) {
		return nil
	}
	subs, ok := callSubs(call, f)
	if !ok {
		return nil
	}
	r := &reducer{ctx: ctx, params: map[*ir.Param]ir.Expr{}, locals: map[ir.Symbol]ir.Expr{}, costly: map[ir.Symbol]ir.Expr{}}
	for p, arg := range subs {
		if !effectFree(ctx.pkg, arg) {
			return nil
		}
		r.params[p] = r.hold(cloneExpr(arg))
	}
	guarded := ctx.inliningFuncs[f]
	ctx.inliningFuncs[f] = true
	defer func() {
		if !guarded {
			delete(ctx.inliningFuncs, f)
		}
	}()
	value, ok := r.run(body)
	if !ok || value == nil {
		return nil
	}
	value, ok = r.release(value)
	if !ok || containsContextRead(value) || ctx.noTernary && containsTernary(value) {
		return nil
	}
	return value
}

// reducible reports whether body is only locals, assignments, branches
// and returns, which is all a reducer runs.
func reducible(body []ir.Stmt) bool {
	for _, s := range body {
		switch n := s.(type) {
		case *ir.LocalVar:
			if n.Sym == nil || n.CanvasNode != nil {
				return false
			}
		case *ir.Assign:
			if n.Op != ast.AssignSet {
				return false
			}
		case *ir.Return:
			if n.Value == nil {
				return false
			}
		case *ir.If:
			if n.Guarded() || !reducible(n.Body) || !reducible(n.Else) {
				return false
			}
		case *ir.Match:
			if slices.ContainsFunc(n.Arms, func(a *ir.MatchArm) bool { return !reducible(a.Body) }) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// reducer runs a body on expressions. A value that costs something to evaluate
// stands in them under a symbol of its own until the body is done, so that a
// branch not taken does not count as reading it.
type reducer struct {
	ctx    *evalCtx
	params map[*ir.Param]ir.Expr
	locals map[ir.Symbol]ir.Expr
	costly map[ir.Symbol]ir.Expr
}

// hold is e with each part of it that costs something under a symbol.
func (r *reducer) hold(e ir.Expr) ir.Expr {
	switch x := e.(type) {
	case nil:
		return nil
	case *ir.StructLit:
		if !slices.ContainsFunc(x.Fields, func(f ir.FieldInit) bool { return f.Spread }) {
			for i := range x.Fields {
				x.Fields[i].Value = r.hold(x.Fields[i].Value)
			}
			return x
		}
	case *ir.Conversion:
		x.Operand = r.hold(x.Operand)
		return x
	}
	if cheapToCopy(e) {
		return e
	}
	v := &ir.Var{Name: "held", Type: e.ExprType()}
	r.costly[v] = e
	return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.RefTo[ir.Symbol](v)}
}

// value is e, an expression of the body, folded under what the body has bound.
func (r *reducer) value(e ir.Expr) ir.Expr {
	return foldExpr(r.bound().expr(r.ctx.pkg, cloneExpr(e)), r.ctx)
}

func (r *reducer) bound() substitution {
	return substitution{params: r.params, locals: r.locals}
}

// decides answers e, a condition, where it comes to whether something is null
// and that can be told by looking, without a copy of e folded to say it.
func (r *reducer) decides(e ir.Expr) (answer, ok bool) {
	b, isBinary := e.(*ir.Binary)
	if !isBinary {
		if id, isIdent := e.(*ir.Ident); isIdent {
			v, _ := r.bound().of(id.Sym.In(r.ctx.pkg))
			return lower.BoolLiteral(v)
		}
		return false, false
	}
	switch b.Op {
	case ast.BinAnd, ast.BinOr:
		left, ok := r.decides(b.Left)
		if !ok || left == (b.Op == ast.BinOr) {
			return left, ok
		}
		return r.decides(b.Right)
	case ast.BinEq, ast.BinNeq:
		if !ir.IsNullLiteral(b.Right) {
			return false, false
		}
		null, ok := r.isNull(b.Left)
		return null == (b.Op == ast.BinEq), ok
	}
	return false, false
}

func (r *reducer) isNull(e ir.Expr) (null, ok bool) {
	field := ""
	if sel, isField := e.(*ir.Select); isField {
		e, field = sel.Operand, sel.Field
	}
	id, isIdent := e.(*ir.Ident)
	if !isIdent {
		return false, false
	}
	v, bound := r.bound().of(id.Sym.In(r.ctx.pkg))
	if !bound {
		return false, false
	}
	if field != "" {
		if v = heldIn(v, field); v == nil {
			return false, false
		}
	}
	if ir.IsNullLiteral(v) {
		return true, true
	}
	c, isConversion := v.(*ir.Conversion)
	return false, isConversion && ir.IsOptionWrap(c)
}

// heldIn is what e, a struct literal, holds in field, to be looked at only.
func heldIn(e ir.Expr, field string) ir.Expr {
	lit, ok := e.(*ir.StructLit)
	if !ok || slices.ContainsFunc(lit.Fields, func(f ir.FieldInit) bool { return f.Spread }) {
		return nil
	}
	if i := slices.IndexFunc(lit.Fields, func(f ir.FieldInit) bool { return f.Name == field }); i >= 0 {
		return lit.Fields[i].Value
	}
	if d := lit.LeftOut(field); d != nil {
		return ir.FieldZero(lit.Type, d)
	}
	return nil
}

func (r *reducer) replace(e ir.Expr, with func(ir.Symbol) (ir.Expr, bool)) ir.Expr {
	e, _ = ir.RewriteExpr(e, func(n ir.Node) (ir.Node, error) {
		if id, ok := n.(*ir.Ident); ok {
			if v, ok := with(id.Sym.In(r.ctx.pkg)); ok {
				return v, nil
			}
		}
		return n, nil
	})
	return e
}

// run answers what stmts return, or nil where control passes their end; ok is
// false where they do something no expression says.
func (r *reducer) run(stmts []ir.Stmt) (ret ir.Expr, ok bool) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.LocalVar:
			init := n.Init
			if init == nil {
				if init = ir.ZeroExpr(n.Type); init == nil {
					return nil, false
				}
			}
			r.locals[n.Sym] = r.hold(r.value(init))
		case *ir.Assign:
			if !r.assign(n) {
				return nil, false
			}
		case *ir.Return:
			return r.value(n.Value), true
		case *ir.If:
			cond, settled := r.decides(n.Cond)
			if !settled {
				cond, settled = lower.BoolLiteral(r.value(n.Cond))
			}
			if !settled {
				return nil, false
			}
			branch := n.Else
			if cond {
				branch = n.Body
			}
			if ret, ok := r.run(branch); ret != nil || !ok {
				return ret, ok
			}
		case *ir.Match:
			arms := n.MatchArms
			arms.Subject = r.value(n.Subject)
			arms.Arms = make([]*ir.MatchArm, len(n.Arms))
			for i, arm := range n.Arms {
				cp := *arm
				cp.Patterns = make([]ir.Expr, len(arm.Patterns))
				for j, p := range arm.Patterns {
					cp.Patterns[j] = r.value(p)
				}
				arms.Arms[i] = &cp
			}
			i := foldMatchArms(&arms, r.ctx)
			if i < 0 {
				return nil, false
			}
			if ret, ok := r.run(n.Arms[i].Body); ret != nil || !ok {
				return ret, ok
			}
		}
	}
	return nil, true
}

// assign writes a local, or a field of one holding a struct literal.
func (r *reducer) assign(n *ir.Assign) bool {
	target := n.Target
	sel, isField := target.(*ir.Select)
	if isField {
		target = sel.Operand
	}
	id, ok := target.(*ir.Ident)
	if !ok {
		return false
	}
	sym := id.Sym.In(r.ctx.pkg)
	was, ok := r.locals[sym]
	if !ok {
		return false
	}
	value := r.hold(r.value(n.Value))
	if !isField {
		r.locals[sym] = value
		return true
	}
	lit, ok := was.(*ir.StructLit)
	if !ok || slices.ContainsFunc(lit.Fields, func(f ir.FieldInit) bool { return f.Spread }) {
		return false
	}
	i := slices.IndexFunc(lit.Fields, func(f ir.FieldInit) bool { return f.Name == sel.Field })
	if i < 0 {
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: sel.Field, Value: value})
	} else {
		lit.Fields[i].Value = value
	}
	return true
}

// release puts each costly value back where it is read, or answers false where
// one is read twice and is more than a small constant.
func (r *reducer) release(e ir.Expr) (ir.Expr, bool) {
	reads := map[ir.Symbol]int{}
	for {
		again := false
		e = r.replace(e, func(sym ir.Symbol) (ir.Expr, bool) {
			v, ok := r.costly[sym]
			if ok {
				reads[sym]++
				again = true
			}
			return cloneExpr(v), ok
		})
		if !again {
			break
		}
		if tooMany(reads, r.costly) {
			return nil, false
		}
	}
	return e, true
}

func tooMany(reads map[ir.Symbol]int, costly map[ir.Symbol]ir.Expr) bool {
	for sym, n := range reads {
		if n > 1 && !smallConstant(costly[sym]) {
			return true
		}
	}
	return false
}

// smallConstant reports whether e is a call or two of constants, which says
// itself better twice than a call of the function it came out of does.
func smallConstant(e ir.Expr) bool {
	n := 0
	small := true
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		n++
		switch x.(type) {
		case *ir.Literal, *ir.Call, *ir.Conversion, *ir.StructLit:
		default:
			small = false
		}
		return nil
	})
	return small && n <= 8
}
