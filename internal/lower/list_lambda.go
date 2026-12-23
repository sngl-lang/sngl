package lower

import (
	"fmt"
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passNoListLambdas expands `xs.filter(f)` and `xs.map(f)` into an
// explicit accumulator + for-loop that calls the lambda directly,
// removing the generic `list.filter` / `list.map` builtin from the
// codegen surface. Targets that can't represent `func(any) any`-style
// type-erased lambdas (today: Go) withhold Features.ListLambdas; other
// languages with native filter/map (JS Array, Kotlin Iterable) leave
// the builtin alone.
//
// A literal's body is written in the loop, each value it returns pushed, where
// it holds no lambda of its own, writes no parameter and returns from no loop
// inside it; `calls it` below is what is left.
//
// Each lifted call hoists three statements before the using statement:
//
//	var __list<N> list[T] = []
//	for item<N> = xs {
//	    // filter: if (f)(item<N>) { __list<N> = ListPush(__list<N>, item<N>) }
//	    // map:    __list<N> = ListPush(__list<N>, (f)(item<N>))
//	}
//
// The original call expression is replaced with an Ident referring to
// the temp. Subsequent expression positions (assignments, returns,
// passed args, etc.) read from that fully-built list.
var passNoListLambdas = pass{
	name:    "NoListLambdas",
	enabled: func(c Features) bool { return !c.ListLambdas },
	apply:   lowerListLambdas,
}

func lowerListLambdas(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	// Const-context exprs (initializers, defaults) get folded by the
	// optimizer before lower runs; if a filter/map slips through one there is
	// no statement to hoist before, so it is left for codegen.
	st := &listLambdaState{pkg: pkg}
	for _, f := range pkg.Funcs {
		f.Block = st.transformBlock(f.Block)
	}
	for _, c := range pkg.Components {
		for _, f := range c.Funcs {
			f.Block = st.transformBlock(f.Block)
		}
		c.Stmts = st.viewBlock(c.Stmts)
	}
	pkg.Body = st.viewBlock(pkg.Body)
	return nil
}

type listLambdaState struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	listCounter int
	itemCounter int
	condCounter int
	// view says the block being transformed is a view's: a component's
	// body, the package's, a node's children. A statement hoisted there is a
	// statement of the view, which reactivity makes a render slot when the
	// list read state -- a slot attaching no node -- so a view's own
	// expressions are left for the emitter, which writes the call as an
	// expression of its own; a handler's body is code again.
	view bool
}

// viewBlock transforms a view's block, and code is what its handlers hold.
func (st *listLambdaState) viewBlock(block []ir.Stmt) []ir.Stmt {
	prev := st.view
	st.view = true
	defer func() { st.view = prev }()
	return st.transformBlock(block)
}

// codeBlock transforms a block of code: a handler's body, under a view.
func (st *listLambdaState) codeBlock(block []ir.Stmt) []ir.Stmt {
	prev := st.view
	st.view = false
	defer func() { st.view = prev }()
	return st.transformBlock(block)
}

// hoist is transformExpr, or e as written in a view.
func (st *listLambdaState) hoist(e ir.Expr) ([]ir.Stmt, ir.Expr) {
	if st.view {
		return nil, e
	}
	return st.transformExpr(e)
}

func (st *listLambdaState) freshList() string {
	n := st.listCounter
	st.listCounter++
	return "__list" + strconv.Itoa(n)
}

// condRef names a fresh temp holding the value of a conditional expression
// whose branch needed statements of its own.
func (st *listLambdaState) condRef(t *ir.Type) *ir.Ident {
	name := "__when" + strconv.Itoa(st.condCounter)
	st.condCounter++
	return &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(&ir.Var{Name: name, Type: t, Synthesized: true}), Synthesized: true}
}

// condDecl declares the temp ref names, starting at init.
func (st *listLambdaState) condDecl(ref *ir.Ident, init ir.Expr) ir.Stmt {
	return &ir.LocalVar{Name: ref.Name, Type: ref.Type, Init: init, Sym: ref.Sym.In(st.pkg).(*ir.Var)}
}

// setCond assigns v to the temp ref names.
func setCond(ref *ir.Ident, v ir.Expr) ir.Stmt {
	return &ir.Assign{Target: &ir.Ident{Name: ref.Name, Type: ref.Type, Sym: ref.Sym, Synthesized: true}, Op: ast.AssignSet, Value: v}
}

// shortCircuit evaluates `&&` or `||` into a temp, the right operand's
// statements running only where the left one does not decide the answer.
func (st *listLambdaState) shortCircuit(x *ir.Binary, rightPre []ir.Stmt) ([]ir.Stmt, *ir.Ident) {
	ref := st.condRef(x.Type)
	var cond ir.Expr = &ir.Ident{Name: ref.Name, Type: ref.Type, Sym: ref.Sym, Synthesized: true}
	if x.Op == ast.BinOr {
		cond = &ir.Unary{Op: ast.UnaryNot, Operand: cond, Type: ir.TypBool}
	}
	return []ir.Stmt{st.condDecl(ref, x.Left), &ir.If{Cond: cond, Body: append(rightPre, setCond(ref, x.Right))}}, ref
}

func (st *listLambdaState) freshItem() string {
	n := st.itemCounter
	st.itemCounter++
	return "__item" + strconv.Itoa(n)
}

func (st *listLambdaState) transformBlock(block []ir.Stmt) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range block {
		pre, rewritten := st.transformStmt(s)
		out = append(out, pre...)
		if rewritten != nil {
			out = append(out, rewritten)
		}
	}
	return out
}

func (st *listLambdaState) transformStmt(s ir.Stmt) ([]ir.Stmt, ir.Stmt) {
	var pre []ir.Stmt
	switch n := s.(type) {
	case *ir.Assign:
		pre, n.Value = st.transformExpr(n.Value)
	case *ir.LocalVar:
		if n.Init != nil {
			pre, n.Init = st.hoist(n.Init)
		}
	case *ir.Return:
		if n.Value != nil {
			pre, n.Value = st.transformExpr(n.Value)
		}
	case *ir.If:
		pre, n.Cond = st.hoist(n.Cond)
		n.Body = st.transformBlock(n.Body)
		n.Else = st.transformBlock(n.Else)
	case *ir.Match:
		if n.Subject != nil {
			pre, n.Subject = st.hoist(n.Subject)
		}
		for _, arm := range n.Arms {
			arm.Body = st.transformBlock(arm.Body)
		}
	case *ir.For:
		pre, n.Iter = st.hoist(n.Iter)
		n.Body = st.transformBlock(n.Body)
		n.Else = st.transformBlock(n.Else)
	case *ir.NodeInst:
		// A prop is left for the emitter, which writes the call as an
		// expression of its own: hoisted, the loop building it was a
		// statement of the view, which reactivity made a render slot when the
		// list read state -- and the temp it filled stayed declared where the
		// node was built, out of the slot's reach.
		n.Children = st.transformBlock(n.Children)
		for h := range n.Handlers() {
			h.Func().Block = st.codeBlock(h.Func().Block)
		}
	case *ir.SlotInst:
		n.Children = st.transformBlock(n.Children)
	case *ir.ErrorBoundary:
		n.Children = st.transformBlock(n.Children)
		if n.Handler != nil {
			n.Handler.Block = st.codeBlock(n.Handler.Block)
		}
	case *ir.CallStmt:
		if n.Call != nil {
			if n.Call.Receiver != nil {
				p, v := st.transformExpr(n.Call.Receiver)
				pre = append(pre, p...)
				n.Call.Receiver = v
			}
			for i := range n.Call.Args {
				p, v := st.transformExpr(n.Call.Args[i].Value)
				pre = append(pre, p...)
				n.Call.Args[i].Value = v
			}
		}
	case *ir.Toggle:
		pre, n.Target = st.transformExpr(n.Target)
	case *ir.ContextProvider:
		pre, n.Value = st.hoist(n.Value)
		n.Children = st.transformBlock(n.Children)
	case *ir.Break, *ir.Continue:
		// A loop escape holds no list lambda.
	default:
		panic(fmt.Sprintf("listLambdaState.transformStmt: unhandled %T", n))
	}
	return pre, s
}

func (st *listLambdaState) transformExpr(e ir.Expr) ([]ir.Stmt, ir.Expr) {
	if e == nil {
		return nil, nil
	}
	switch x := e.(type) {
	case *ir.Call:
		// Bottom-up: recurse first so nested filter/map chains lift in
		// inner-to-outer order.
		var pre []ir.Stmt
		if x.Receiver != nil {
			p, v := st.transformExpr(x.Receiver)
			pre = append(pre, p...)
			x.Receiver = v
		}
		for i := range x.Args {
			p, v := st.transformExpr(x.Args[i].Value)
			pre = append(pre, p...)
			x.Args[i].Value = v
		}
		// Now check whether THIS Call matches list.filter / list.map.
		if isListLambdaCall(st.pkg, x) {
			liftPre, replacement := st.liftListLambda(x)
			pre = append(pre, liftPre...)
			return pre, replacement
		}
		return pre, x
	case *ir.Binary:
		var pre []ir.Stmt
		p, l := st.transformExpr(x.Left)
		pre = append(pre, p...)
		x.Left = l
		p, r := st.transformExpr(x.Right)
		x.Right = r
		if len(p) > 0 && (x.Op == ast.BinAnd || x.Op == ast.BinOr) {
			stmts, ref := st.shortCircuit(x, p)
			return append(pre, stmts...), ref
		}
		pre = append(pre, p...)
		return pre, x
	case *ir.Unary:
		p, op := st.transformExpr(x.Operand)
		x.Operand = op
		return p, x
	case *ir.Ternary:
		var pre []ir.Stmt
		p, c := st.transformExpr(x.Cond)
		pre = append(pre, p...)
		x.Cond = c
		tp, t := st.transformExpr(x.Then)
		x.Then = t
		ep, el := st.transformExpr(x.Else)
		x.Else = el
		if len(tp) == 0 && len(ep) == 0 {
			return pre, x
		}
		// A branch's loop runs where the branch is taken: hoisted ahead of
		// the ternary, `d != null ? d.xs.map(f) : []` read d.xs with d null.
		ref := st.condRef(x.Type)
		pre = append(pre, st.condDecl(ref, nil), &ir.If{
			Cond: x.Cond,
			Body: append(tp, setCond(ref, x.Then)),
			Else: append(ep, setCond(ref, x.Else)),
		})
		return pre, ref
	case *ir.MatchExpr:
		var pre []ir.Stmt
		if x.Subject != nil {
			p, s := st.transformExpr(x.Subject)
			pre = append(pre, p...)
			x.Subject = s
		}
		armPre := make([][]ir.Stmt, len(x.Arms))
		lifted := false
		for i, arm := range x.Arms {
			armPre[i], arm.Value = st.transformExpr(arm.Value)
			lifted = lifted || len(armPre[i]) > 0
		}
		if !lifted {
			return pre, x
		}
		// An arm's loop runs where the arm is taken, as a ternary branch's.
		ref := st.condRef(x.Type)
		stmt := &ir.Match{Subject: x.Subject, Exhaustive: x.Exhaustive, FromValue: true}
		if x.AST != nil {
			stmt.AST = &ast.MatchStmt{Pos: x.AST.Pos}
		}
		for i, arm := range x.Arms {
			stmt.Arms = append(stmt.Arms, &ir.MatchArm{
				Pos:      arm.Pos,
				Patterns: arm.Patterns,
				Else:     arm.Else,
				Body:     append(armPre[i], setCond(ref, arm.Value)),
			})
		}
		return append(pre, st.condDecl(ref, nil), stmt), ref
	case *ir.Conversion:
		p, op := st.transformExpr(x.Operand)
		x.Operand = op
		return p, x
	case *ir.CConvert:
		p, op := st.transformExpr(x.Operand)
		x.Operand = op
		return p, x
	case *ir.Select:
		p, op := st.transformExpr(x.Operand)
		x.Operand = op
		return p, x
	case *ir.Index:
		var pre []ir.Stmt
		p, op := st.transformExpr(x.Operand)
		pre = append(pre, p...)
		x.Operand = op
		p, idx := st.transformExpr(x.Idx)
		pre = append(pre, p...)
		x.Idx = idx
		return pre, x
	case *ir.ListLit:
		var pre []ir.Stmt
		for i := range x.Elems {
			p, v := st.transformExpr(x.Elems[i])
			pre = append(pre, p...)
			x.Elems[i] = v
		}
		return pre, x
	case *ir.StructLit:
		var pre []ir.Stmt
		for i := range x.Fields {
			if x.Fields[i].Value != nil {
				p, v := st.transformExpr(x.Fields[i].Value)
				pre = append(pre, p...)
				x.Fields[i].Value = v
			}
		}
		return pre, x
	case *ir.MapLitIR:
		var pre []ir.Stmt
		for i := range x.Entries {
			p, k := st.transformExpr(x.Entries[i].Key)
			pre = append(pre, p...)
			x.Entries[i].Key = k
			p, v := st.transformExpr(x.Entries[i].Value)
			pre = append(pre, p...)
			x.Entries[i].Value = v
		}
		return pre, x
	case *ir.Spread:
		p, op := st.transformExpr(x.Operand)
		x.Operand = op
		return p, x
	case *ir.Lambda:
		if x.Func != nil {
			x.Func.Block = st.transformBlock(x.Func.Block)
		}
		return nil, x
	case *ir.Closure:
		if x.State != nil {
			var pre []ir.Stmt
			for i := range x.State.Fields {
				if x.State.Fields[i].Value != nil {
					p, v := st.transformExpr(x.State.Fields[i].Value)
					pre = append(pre, p...)
					x.State.Fields[i].Value = v
				}
			}
			if x.Func.In(st.pkg) != nil {
				x.Func.In(st.pkg).Block = st.transformBlock(x.Func.In(st.pkg).Block)
			}
			return pre, x
		}
		if x.Func.In(st.pkg) != nil {
			x.Func.In(st.pkg).Block = st.transformBlock(x.Func.In(st.pkg).Block)
		}
		return nil, x
	case *ir.Literal, *ir.Ident, *ir.ContextRead, *ir.SlotEmpty:
		// Terminal — no list-lambda call to lift.
		return nil, e
	default:
		panic(fmt.Sprintf("listLambdaState.transformExpr: unhandled %T", x))
	}
}

// isListLambdaCall reports whether n is a `xs.filter(f)` / `xs.map(f)`
// method call. The checker normalizes these as Func.Receiver == "list"
// (or "*" for cross-type generic methods) with Args[0] holding the
// receiver value.
func isListLambdaCall(pkg *ir.Package, n *ir.Call) bool {
	if n == nil || n.Func.In(pkg) == nil {
		return false
	}
	if n.Func.In(pkg).RecvName() != "list" && n.Func.In(pkg).RecvName() != "*" {
		return false
	}
	if n.Func.In(pkg).Name != "filter" && n.Func.In(pkg).Name != "map" {
		return false
	}
	if len(n.Args) < 2 {
		return false
	}
	// Receiver must be a list with a known element type — otherwise we
	// can't declare the temp. Fall back to the codegen path.
	rt := n.Args[0].Value.ExprType()
	if rt == nil || rt.Kind != ir.TypeList || len(rt.Elems) == 0 {
		return false
	}
	return true
}

// liftListLambda emits the temp-list declaration, the for-loop that
// populates it, and returns an Ident referencing the temp. The
// returned pre-stmts must be placed before the using statement.
func (st *listLambdaState) liftListLambda(n *ir.Call) ([]ir.Stmt, ir.Expr) {
	xs := n.Args[0].Value
	fn := n.Args[1].Value
	elemT := xs.ExprType().Elems[0]

	var outElemT *ir.Type
	switch n.Func.In(st.pkg).Name {
	case "filter":
		outElemT = elemT
	case "map":
		// map's result type is list[U]; pick U from n.Type.
		outElemT = n.Type.Elems[0]
	}
	outListT := ir.ListOf(outElemT)

	tempName := st.freshList()

	// var __list<N> list[T] = []
	tempSym := &ir.Var{Name: tempName, Type: outListT, Synthesized: true}
	declStmt := &ir.LocalVar{
		Name: tempName,
		Type: outListT,
		Init: &ir.ListLit{Type: outListT},
		Sym:  tempSym,
	}

	// Ident{__item<N>} typed as elemT for use in lambda call + push.
	itemSym := &ir.LoopVar{Name: st.freshItem(), Type: elemT}
	itemIdent := func() *ir.Ident {
		return &ir.Ident{Name: itemSym.Name, Type: elemT, Sym: ir.SymRef(itemSym), Synthesized: true}
	}

	// Call to the user's lambda: (f)(item<N>)
	lambdaCall := &ir.Call{
		Type:   funcReturnType(fn),
		Callee: fn,
		Args:   []ir.CallArg{{Value: itemIdent()}},
	}
	// A named function handed over is called by name: as a callee expression
	// the Go emitters spell a package function as a Model field. A component
	// method is called the way a sibling call is, its receiver left to be
	// supplied.
	if id, ok := fn.(*ir.Ident); ok {
		if decl, ok := id.Sym.In(st.pkg).(*ir.Func); ok {
			params := decl.Params
			if decl.IsMethod() && len(params) > 0 && params[0].Receiver {
				params = params[1:]
			}
			if (!decl.IsMethod() || len(params) < len(decl.Params)) && len(params) > 0 {
				lambdaCall.Callee = nil
				lambdaCall.Func = ir.RefTo(decl)
				lambdaCall.Args[0].Name = params[0].Name
			}
		}
	}

	// `__list<N>.push(<pushed>)` as a CallStmt: push mutates its receiver and
	// returns nothing, so the call is the whole statement. It was already
	// built this way when push still returned a list, because every Go backend
	// renders the intrinsic as the assignment itself and wrapping it in an
	// Assign double-emitted the `=`.
	pushFn := ir.IntrinsicMethod("push", "list.push", outListT, nil)
	tempIdent := func() *ir.Ident {
		return &ir.Ident{Name: tempName, Type: outListT, Sym: ir.SymRef(tempSym), Synthesized: true}
	}

	pushStmt := func(pushed ir.Expr) ir.Stmt {
		return &ir.CallStmt{
			Call: &ir.Call{
				Type: ir.TypVoid,
				Func: ir.RefTo(pushFn),
				Args: []ir.CallArg{
					{Value: tempIdent()},
					{Value: pushed},
				},
			},
		}
	}

	var perItem func(result ir.Expr) ir.Stmt
	switch n.Func.In(st.pkg).Name {
	case "filter":
		// if (f)(item<N>) { __list<N>.push(item<N>) }
		perItem = func(result ir.Expr) ir.Stmt {
			return &ir.If{Cond: result, Body: []ir.Stmt{pushStmt(itemIdent())}}
		}
	case "map":
		// __list<N>.push((f)(item<N>))
		perItem = pushStmt
	}
	loopBody, spliced := st.splicedLambda(fn, itemSym, perItem)
	if !spliced {
		loopBody = []ir.Stmt{perItem(lambdaCall)}
	}

	loop := &ir.For{
		Key:      itemSym.Name,
		KeySym:   itemSym,
		Iter:     xs,
		ElemType: elemT,
		Body:     loopBody,
	}

	return []ir.Stmt{declStmt, loop}, tempIdent()
}

// splicedLambda is the body of the lambda fn run on item, each value it
// returns handed to perItem, and false where fn is no lambda or has to stay
// one. item takes the parameter's name.
func (st *listLambdaState) splicedLambda(fn ir.Expr, item *ir.LoopVar, perItem func(ir.Expr) ir.Stmt) ([]ir.Stmt, bool) {
	lam, ok := fn.(*ir.Lambda)
	if !ok || lam.Func == nil || len(lam.Func.Params) != 1 || lam.Func.Params[0].Name == "" {
		return nil, false
	}
	param := lam.Func.Params[0]
	var reads []*ir.Ident
	keeps := false
	for _, s := range lam.Func.Block {
		_ = ir.Walk(s, func(n ir.Node) error {
			switch n := n.(type) {
			case *ir.Lambda:
				keeps = true
				return ir.SkipAll
			case *ir.Call:
				keeps = keeps || len(n.Args) > 0 && mutatesReceiver(n.Func.In(st.pkg)) && exprRoot(st.pkg, n.Args[0].Value) == ir.Symbol(param)
			case *ir.Assign:
				keeps = keeps || exprRoot(st.pkg, n.Target) == ir.Symbol(param)
			case *ir.Ident:
				if n.Sym.In(st.pkg) == ir.Symbol(param) {
					reads = append(reads, n)
				}
			}
			return nil
		})
	}
	if keeps {
		return nil, false
	}
	was := item.Name
	item.Name = param.Name
	body, ok := returnsTo(lam.Func.Block, perItem)
	if !ok {
		item.Name = was
		return nil, false
	}
	for _, id := range reads {
		id.Sym = ir.SymRef(item)
	}
	return body, true
}

// returnsTo is stmts with each value returned handed to use instead, and false
// where one is returned from anywhere but the end of a branch.
func returnsTo(stmts []ir.Stmt, use func(ir.Expr) ir.Stmt) ([]ir.Stmt, bool) {
	for i, s := range stmts {
		if r, ok := s.(*ir.Return); ok {
			return append(slices.Clone(stmts[:i]), use(r.Value)), r.Value != nil
		}
		if !returns([]ir.Stmt{s}) {
			continue
		}
		branch, ok := s.(*ir.If)
		if !ok || branch.Catch != nil || branch.Finally != nil {
			return nil, false
		}
		rest := branch.Else
		if len(rest) == 0 {
			rest = stmts[i+1:]
		} else if i+1 < len(stmts) {
			return nil, false
		}
		then, ok := returnsTo(branch.Body, use)
		if !ok {
			return nil, false
		}
		other, ok := returnsTo(rest, use)
		if !ok {
			return nil, false
		}
		return append(slices.Clone(stmts[:i]), &ir.If{Cond: branch.Cond, Body: then, Else: other}), true
	}
	return nil, false
}

// funcReturnType is the result of a function-valued expression: a lambda's
// declared return, or what its function type says. The checker typed the
// argument of a map or a filter as a function, so one of the two is there.
func funcReturnType(e ir.Expr) *ir.Type {
	if lam, ok := e.(*ir.Lambda); ok && lam.Func != nil && lam.Func.Return != nil {
		return lam.Func.Return
	}
	return e.ExprType().Sig.Return
}
