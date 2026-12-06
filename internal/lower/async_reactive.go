package lower

import (
	"fmt"
	"slices"
	"sort"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

var passAsyncReactive = pass{
	name:    "NoAsyncReactive",
	enabled: func(c Features) bool { return !c.AsyncReactive },
	apply:   lowerAsyncReactive,
}

// lowerAsyncReactive runs three phases:
//
//  1. Lower every named reactive async computed to a settle-state-var
//     (__async_X) + kicker ($compute_X). Its callers now read the state var,
//     so a call to one is no longer async.
//  2. Hoist the inline async subexpressions still left inside visual-node
//     props into synthetic anonymous zero-arg computed funcs (__hoist_N).
//  3. Lower the hoists the same way.
//
// Named computeds go first. Hoisting first wrapped a prop's `greeting()` in a
// `__hoist_0` marked async, and lowering `greeting` afterwards left that
// wrapper awaiting a call that had become a plain read -- an `await` outside
// an `async` function in the page. It never showed while the optimizer
// inlined every such computed into the prop, which it does only for one it
// infers pure.
func lowerAsyncReactive(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	if err := lowerAsyncComputeds(pkg); err != nil {
		return err
	}
	if err := hoistInlineAsyncReactive(pkg); err != nil {
		return err
	}
	return lowerAsyncComputeds(pkg)
}

// lowerAsyncComputeds lowers every reactive async computed in pkg.Funcs. A
// snapshot, so the kickers it appends are not visited; a computed already
// lowered is sync and no longer matches.
func lowerAsyncComputeds(pkg *ir.Package) error {
	snapshot := make([]*ir.Func, len(pkg.Funcs))
	copy(snapshot, pkg.Funcs)
	for _, fn := range snapshot {
		if !isReactiveAsyncComputed(fn) {
			continue
		}
		if err := lowerNamedAsyncComputed(pkg, fn); err != nil {
			return err
		}
	}
	return nil
}

// isReactiveAsyncComputed reports whether fn is a named zero-arg computed
// whose single-statement body transitively calls an async function.
// Uses a structural test: a single Return statement with an async-calling value.
// Synthetic hoisted funcs (no AST) are also matched by this structural test.
func isReactiveAsyncComputed(fn *ir.Func) bool {
	if fn == nil || fn.IsTest || len(fn.Params) != 0 || fn.Name == "" {
		return false
	}
	// Checker stores expression bodies as a single Return statement.
	// Synthetic hoisted funcs are also shaped this way.
	if len(fn.Block) != 1 {
		return false
	}
	ret, ok := fn.Block[0].(*ir.Return)
	if !ok || ret.Value == nil {
		return false
	}
	// Must be an async expression body — either from user AST or synthetic hoist.
	// For user-defined computed funcs, additionally require AST body to be set
	// (distinguishes a computed from a regular function with a coincidental
	// single-return body).
	if !ir.ExprHasAsyncCall(ret.Value) {
		return false
	}
	// Accept if: (a) it's a synthetic hoist, or (b) it has AST.Body.
	if fn.AST == nil {
		return fn.Lowered.AsyncHoist
	}
	return fn.AST.Body != nil
}

// hoistInlineAsyncReactive walks every reactive expression context in the
// package's visual nodes (NodeInst props in windows and components) and hoists
// maximal async-bearing subexpressions into synthetic __hoist_N zero-arg
// computed funcs appended to pkg.Funcs.
//
// A subexpression is hoistable if none of its free identifiers are locals
// (*ir.Param or *ir.LoopVar). When a local is captured, the subexpression is
// left alone, for the checker rule to reject.
//
// Hoisting is done depth-first with a maximality rule: the largest valid
// async-bearing subtree is hoisted; its interior is not separately hoisted.
func hoistInlineAsyncReactive(pkg *ir.Package) error {
	h := &hoister{pkg: pkg}
	hoistInStmts(pkg, h, pkg.Body)
	// Walk components.
	for _, comp := range pkg.Components {
		hoistInStmts(pkg, h, comp.Stmts)
	}
	return nil
}

// hoister holds the counter and package reference for the hoisting phase.
type hoister struct {
	pkg     *ir.Package
	counter int
}

// freshHoistName returns the next synthetic hoist name (__hoist_0, __hoist_1, …).
func (h *hoister) freshHoistName() string {
	name := "__hoist_" + strconv.Itoa(h.counter)
	h.counter++
	return name
}

// hoistInStmts walks statement slices looking for NodeInst prop expressions.
func hoistInStmts(pkg *ir.Package, h *hoister, stmts []ir.Stmt) {
	for _, s := range stmts {
		hoistInStmt(pkg, h, s)
	}
}

func hoistInStmt(pkg *ir.Package, h *hoister, s ir.Stmt) {
	switch n := s.(type) {
	case *ir.NodeInst:
		// Hoist each prop value.
		for i := range n.Props {
			n.Props[i].Value = hoistExpr(pkg, h, n.Props[i].Value)
		}
	case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Emit, *ir.Toggle,
		*ir.Break, *ir.Continue:
		// Hoister targets only NodeInst prop expressions; non-visual stmts
		// don't host hoistable async subtrees.
		return
	default:
		if ir.ViewBlocks(s) == nil {
			panic(fmt.Sprintf("hoistInStmt: unhandled %T", n))
		}
	}
	// What the node or the construct around it holds: children, populations,
	// a fallback, a provider's content.
	for _, b := range ir.ViewBlocks(s) {
		hoistInStmts(pkg, h, *b)
	}
}

// hoistExpr attempts to hoist async subexpressions in e. Returns the
// (possibly rewritten) expression. When e itself is hoistable (async and no
// locals), it returns a Call to a new __hoist_N func. Otherwise it recurses
// into children that contain async subexpressions, replacing those.
func hoistExpr(pkg *ir.Package, h *hoister, e ir.Expr) ir.Expr {
	if !ir.ExprHasAsyncCall(e) {
		return e
	}
	// If this entire expression is hoistable, hoist it.
	if !exprHasLocals(pkg, e) {
		return synthesizeHoist(h, e)
	}
	// Cannot hoist the whole expression — recurse into async-bearing children.
	return hoistChildren(pkg, h, e)
}

// synthesizeHoist creates a __hoist_N func whose body returns e, appends it
// to pkg.Funcs, and returns a Call to it.
func synthesizeHoist(h *hoister, e ir.Expr) ir.Expr {
	name := h.freshHoistName()
	retType := e.ExprType()
	fn := &ir.Func{
		Name:    name,
		IsAsync: true,
		Lowered: ir.FuncLowering{AsyncHoist: true},
		Return:  retType,
		Block: []ir.Stmt{
			&ir.Return{Value: e},
		},
		// AST intentionally nil — isReactiveAsyncComputed accepts nil AST for synthetic hoists.
	}
	h.pkg.Funcs = append(h.pkg.Funcs, fn)
	return &ir.Call{
		Type: retType,
		Func: ir.RefTo(fn),
	}
}

// hoistChildren recurses into the children of e that contain async calls,
// hoisting valid subtrees within them. Returns a structurally-equivalent
// expression with those subtrees replaced.
func hoistChildren(pkg *ir.Package, h *hoister, e ir.Expr) ir.Expr {
	switch x := e.(type) {
	case *ir.Binary:
		cp := *x
		cp.Left = hoistExpr(pkg, h, x.Left)
		cp.Right = hoistExpr(pkg, h, x.Right)
		return &cp
	case *ir.Unary:
		cp := *x
		cp.Operand = hoistExpr(pkg, h, x.Operand)
		return &cp
	case *ir.Ternary:
		cp := *x
		cp.Cond = hoistExpr(pkg, h, x.Cond)
		cp.Then = hoistExpr(pkg, h, x.Then)
		cp.Else = hoistExpr(pkg, h, x.Else)
		return &cp
	case *ir.MatchExpr:
		cp := *x
		cp.Subject = hoistExpr(pkg, h, x.Subject)
		cp.Arms = make([]*ir.MatchArm, len(x.Arms))
		for i, arm := range x.Arms {
			a := *arm
			a.Value = hoistExpr(pkg, h, arm.Value)
			cp.Arms[i] = &a
		}
		return &cp
	case *ir.Call:
		cp := *x
		if cp.Receiver != nil {
			cp.Receiver = hoistExpr(pkg, h, x.Receiver)
		}
		cp.Args = make([]ir.CallArg, len(x.Args))
		for i, a := range x.Args {
			cp.Args[i] = a
			cp.Args[i].Value = hoistExpr(pkg, h, a.Value)
		}
		return &cp
	case *ir.Conversion:
		cp := *x
		cp.Operand = hoistExpr(pkg, h, x.Operand)
		return &cp
	case *ir.CConvert:
		cp := *x
		cp.Operand = hoistExpr(pkg, h, x.Operand)
		return &cp
	case *ir.Select:
		cp := *x
		cp.Operand = hoistExpr(pkg, h, x.Operand)
		return &cp
	case *ir.Index:
		cp := *x
		cp.Operand = hoistExpr(pkg, h, x.Operand)
		cp.Idx = hoistExpr(pkg, h, x.Idx)
		return &cp
	case *ir.ListLit:
		cp := *x
		cp.Elems = make([]ir.Expr, len(x.Elems))
		for i, el := range x.Elems {
			cp.Elems[i] = hoistExpr(pkg, h, el)
		}
		return &cp
	case *ir.StructLit:
		cp := *x
		cp.Fields = make([]ir.FieldInit, len(x.Fields))
		for i, f := range x.Fields {
			cp.Fields[i] = f
			cp.Fields[i].Value = hoistExpr(pkg, h, f.Value)
		}
		return &cp
	case *ir.MapLitIR:
		cp := *x
		cp.Entries = make([]ir.MapEntry, len(x.Entries))
		for i, en := range x.Entries {
			cp.Entries[i] = ir.MapEntry{
				Key:   hoistExpr(pkg, h, en.Key),
				Value: hoistExpr(pkg, h, en.Value),
			}
		}
		return &cp
	case *ir.Spread:
		cp := *x
		cp.Operand = hoistExpr(pkg, h, x.Operand)
		return &cp
	default:
		panic(fmt.Sprintf("hoistChildren: unhandled %T", x))
	}
}

// exprHasLocals reports whether e references any local-scoped identifier
// (*ir.Param or *ir.LoopVar). If it does, the expression cannot be hoisted
// into a package-level zero-arg computed.
func exprHasLocals(pkg *ir.Package, e ir.Expr) bool {
	if e == nil {
		return false
	}
	switch x := e.(type) {
	case *ir.Ident:
		switch x.Sym.In(pkg).(type) {
		case *ir.Param, *ir.LoopVar:
			return true
		}
		return false
	case *ir.Binary:
		return exprHasLocals(pkg, x.Left) || exprHasLocals(pkg, x.Right)
	case *ir.Unary:
		return exprHasLocals(pkg, x.Operand)
	case *ir.Ternary:
		return exprHasLocals(pkg, x.Cond) || exprHasLocals(pkg, x.Then) || exprHasLocals(pkg, x.Else)
	case *ir.MatchExpr:
		if exprHasLocals(pkg, x.Subject) {
			return true
		}
		for _, arm := range x.Arms {
			if exprHasLocals(pkg, arm.Value) || slices.ContainsFunc(arm.Patterns, func(e ir.Expr) bool { return exprHasLocals(pkg, e) }) {
				return true
			}
		}
		return false
	case *ir.Call:
		if x.Receiver != nil && exprHasLocals(pkg, x.Receiver) {
			return true
		}
		for _, a := range x.Args {
			if exprHasLocals(pkg, a.Value) {
				return true
			}
		}
		return false
	case *ir.Conversion:
		return exprHasLocals(pkg, x.Operand)
	case *ir.CConvert:
		return exprHasLocals(pkg, x.Operand)
	case *ir.Select:
		return exprHasLocals(pkg, x.Operand)
	case *ir.Index:
		return exprHasLocals(pkg, x.Operand) || exprHasLocals(pkg, x.Idx)
	case *ir.ListLit:
		return slices.ContainsFunc(x.Elems, func(e ir.Expr) bool { return exprHasLocals(pkg, e) })
	case *ir.StructLit:
		for _, f := range x.Fields {
			if exprHasLocals(pkg, f.Value) {
				return true
			}
		}
		return false
	case *ir.Spread:
		return exprHasLocals(pkg, x.Operand)
	case *ir.MapLitIR:
		for _, en := range x.Entries {
			if exprHasLocals(pkg, en.Key) || exprHasLocals(pkg, en.Value) {
				return true
			}
		}
		return false
	case *ir.Literal, *ir.ContextRead, *ir.SlotEmpty:
		return false
	case *ir.Lambda:
		// A lambda is evaluated at invocation time — its internal
		// param refs aren't "locals of the surrounding expression."
		return false
	default:
		panic(fmt.Sprintf("exprHasLocals: unhandled %T", x))
	}
}

func lowerNamedAsyncComputed(pkg *ir.Package, fn *ir.Func) error {
	retType := fn.Return
	if retType == nil {
		return fmt.Errorf("NoAsyncReactive: computed %s has no return type", fn.Name)
	}
	zero := ir.ZeroExpr(retType)
	if zero == nil {
		return fmt.Errorf("NoAsyncReactive: cannot lower %s: no zero value for type %s", fn.Name, retType)
	}

	stateVarName := "__async_" + fn.Name
	syntheticVar := &ir.Var{
		Name: stateVarName,
		Type: retType,
		Init: zero,
	}
	pkg.Vars = append(pkg.Vars, syntheticVar)

	// The kicker's body: __async_foo = <orig body expr>
	origRet := fn.Block[0].(*ir.Return)
	kickerAssign := &ir.Assign{
		Target: &ir.Ident{Name: stateVarName, Sym: ir.SymRef(syntheticVar), Type: retType},
		Op:     ast.AssignSet,
		Value:  origRet.Value,
	}
	kicker := &ir.Func{
		Name:    "$compute_" + fn.Name,
		IsAsync: true,
		Block:   []ir.Stmt{kickerAssign},
		// void return: Return is nil
	}
	pkg.Funcs = append(pkg.Funcs, kicker)

	// Compute reactive deps of the kicker body using the reactivity walker.
	deps := kickerDeps(pkg, origRet.Value)

	// Track the kicker for Tasks 8b/8c.
	pkg.AsyncKickers = append(pkg.AsyncKickers, ir.AsyncKickerEntry{
		Func:         kicker,
		OrigComputed: fn.Name,
		StateVarName: stateVarName,
		Deps:         deps,
	})

	// Rewrite the original computed to a synchronous read.
	fn.Block = []ir.Stmt{
		&ir.Return{
			Value: &ir.Ident{Name: stateVarName, Sym: ir.SymRef(syntheticVar), Type: retType},
		},
	}
	fn.IsAsync = false

	return nil
}

// kickerDeps returns a sorted slice of reactive var names that expr reads.
// It reuses the reactivityState.exprDeps walker from reactivity.go.
func kickerDeps(pkg *ir.Package, expr ir.Expr) []string {
	st := &reactivityState{
		pkg:          pkg,
		reactiveVars: collectReactiveVars(pkg),
		reverseDeps:  make(map[*ir.Var][]reactiveProp),
	}
	depsMap := st.exprDeps(expr)
	names := make([]string, 0, len(depsMap))
	for v := range depsMap {
		names = append(names, v.Name)
	}
	sort.Strings(names)
	return names
}
