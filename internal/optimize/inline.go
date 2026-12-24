package optimize

import (
	"fmt"
	"slices"
	"sync/atomic"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// inlineCall attempts to replace a function call with its inlined body.
// Returns nil if inlining is not applicable.
//
// Purity used to be the first condition. It is what licenses *folding* a call
// -- evaluating it at build time -- and this runs inside foldExpr, so it
// inherited folding's precondition. Inlining asks something else: replacing
// f(a) with the body under a puts the effects exactly where the call already
// was, in the same order, once. A readonly function is as inlinable as a pure
// one, and an async one already was -- purity never implied synchronous, and
// the settle lowering finds the await wherever it lands.
//
// What has to hold is about the arguments, and is checked below.
func inlineCall(call *ir.Call, ctx *evalCtx) ir.Expr {
	f := call.Func.In(ctx.pkg)
	if f == nil {
		return nil
	}
	// A function the output contains keeps its call. Inlining is how a function
	// the output does *not* contain gets there -- nothing emits an imported
	// package's declarations, so a call to one is a call to a name the output
	// lacks, unless it is pure (inlined here) or an intrinsic (emitted by the
	// backend).
	//
	// Applied to non-pure declarations only, because folding still wants to see
	// through a pure wrapper wherever it was written, and because a program's
	// own functions are what its generated code is made of: a computed reading
	// state is readonly, and dissolving it into every prop that names it is a
	// different program to read.
	if f.Purity != ir.PurityPure && f.PkgPath() == "" {
		return nil
	}
	// An owned derived value allocates, and lowering makes it state of the
	// component made once per key (lower.OwnedState); inlined into each read it
	// would allocate per read, and a library override's -- gtk4's picture --
	// is pure by inference, its native having no body to say otherwise.
	if ir.IsOwnedDerived(f) {
		return nil
	}
	// A foreign declaration's body describes the function rather than
	// implementing it, so splicing it into the program says something that is
	// not true -- `#[foreign("js:./api", "add")] func add(a, b) => 0` answers 0
	// to nobody. `pure` is the one thing that licenses the body as the answer:
	// it says the call may be evaluated at build time, which is only possible
	// through the body written here.
	//
	// This is the whole of what purity was guarding, in the one place the guard
	// belongs -- on a declaration that stands for something else, not on every
	// declaration.
	if f.Foreign.Path != "" && f.Purity != ir.PurityPure {
		return nil
	}
	// A declaration marked #[intrinsic] keeps its call. The mark says a
	// backend may substitute its own implementation at the call site, and
	// inlining the SNGL body — which for most of them is a placeholder the
	// backend is expected to replace — would erase the thing it substitutes
	// for. Constant arguments still fold, through the intrinsic itself.
	if f.Intrinsic != "" {
		return nil
	}
	// A function that reaches the build host keeps its call: it is a
	// producer, folded whole where its arguments are known and stored by its
	// own identity (produce). Spliced, the bare intrinsic it wraps is left,
	// which nothing folds -- and a call whose arguments a later fold binds,
	// a page's loop variable, is the one still to be answered.
	if ir.ReachesBuildHost(f, ctx.hostMemoOrNew()) {
		return nil
	}
	if len(f.TypeParams) > 0 {
		return nil // skip generic functions
	}
	if !hasWrittenBody(f) {
		return nil // a signature's placeholder return answers nothing
	}
	// Mutual-recursion guard: if this function is already on the inlining
	// stack (i.e., we reached it via another inlineCall expansion), skip.
	// Without this, isEven→isOdd→isEven→… expands forever when parameters
	// are unbound (no concrete value to short-circuit the ternary).
	if ctx != nil && ctx.inliningFuncs != nil {
		if ctx.inliningFuncs[f] {
			return nil
		}
	}
	value, ok := ctx.inlinedBody(f)
	if !ok {
		return reducedCall(call, f, ctx)
	}
	ret := &ir.Return{Value: value}
	if callsFunc(ctx.pkg, ret.Value, f) {
		return nil // skip directly recursive functions
	}
	// Skip inlining bodies that still contain a ContextRead. NoContext (in
	// lower) is what threads the locale context through wrapper bodies and
	// rewrites ContextRead to Ident(__ctx_<name>); it runs AFTER the first
	// optimize pass. Inlining a ContextRead-bearing body during optimize1
	// would splice the unthreaded ContextRead into the user's call site,
	// where NoContext later sees a bare ContextRead with no wrapper
	// boundary and the optimizer's substituteParams can't reconcile the
	// hidden param. The guard becomes inert after NoContext (post-lower
	// bodies no longer contain ContextRead) so optimize2 can inline freely.
	if containsContextRead(ret.Value) {
		return nil
	}

	subs, ok := callSubs(call, f)
	if !ok {
		return nil
	}

	// A branch the constant arguments settle is not a read: `_intText(x, base)
	// => base == 10 ? string(x) : _baseText(x, base)` reads x once whichever
	// way it goes, and with base 10 it is `string(x)`.
	body := settledBranches(ret.Value, subs, ctx)
	if !argsCopyable(ctx.pkg, subs, func(p *ir.Param) int { return paramReads(ctx.pkg, body, p) }, func(p *ir.Param) bool { return readsOnlyFields(ctx.pkg, body, p) }) {
		return nil
	}

	if !slices.ContainsFunc(call.Args, func(a ir.CallArg) bool { return isStructLit(a.Value) || isConstExpr(a.Value, ctx) }) && ctx.wrapsNatives(f, body) {
		return nil
	}

	// Clone the return expression and substitute parameters.
	result := cloneExpr(body)
	result = substituteParams(ctx.pkg, result, subs)
	// A method on a generic builtin is written at its receiver's T, which
	// the call bound: a lambda in `xs.format()` takes the int it is handed.
	// A static one has no receiver, and the T its call was checked at is in
	// what it answers: `queue.new()` assigned to a queue[Ask] spliced a
	// queue[T].
	recvParam := f.RecvParam
	if recvParam == nil && len(f.Params) > 0 && f.Params[0].Receiver {
		recvParam = f.Params[0]
	}
	if len(f.RecvTypeParams) > 0 {
		b := map[string]*ir.Type{}
		if recvParam != nil {
			if recv := subs[recvParam]; recv != nil {
				ir.BindTypeParams(recvParam.Type, recv.ExprType(), b)
			}
		}
		ir.BindTypeParams(f.Return, call.Type, b)
		if len(b) > 0 {
			result = ir.InstantiateExpr(result, b)
		}
	}
	// After lowering for a target that writes no ternary, one spliced here
	// reaches a language with no way to write it, so it is written as
	// NoTernary writes one with no statement list to hoist into: a library's
	// `func f(s) => (a ? "x" : "") + …`, inlined into a render slot's call
	// placement made, panicked Go's emitter.
	if ctx != nil && ctx.noTernary && containsTernary(result) {
		result = lower.ImmediateTernaries(ctx.pkg, result, "__lti")
	}
	return result
}

// wrapsNatives reports whether body, a library function's, is a nest of the
// host's own calls a name says better: gtk4's `_is(w, t)` is an instance check
// of three casts, and `_gbool(b)` a cast of a conditional, which Go writes as
// a closure called where it stands. A method of a builtin type is spliced whatever it holds,
// since no output declares one.
func (ctx *evalCtx) wrapsNatives(f *ir.Func, body ir.Expr) (wraps bool) {
	if f.PkgPath() == "" || f.RecvParam != nil || len(f.RecvTypeParams) > 0 {
		return false
	}
	if ctx.run != nil {
		if known, ok := ctx.run.wraps[body]; ok {
			return known
		}
		defer func() { ctx.run.wraps[body] = wraps }()
	}
	n := 0
	conditional := func(e ir.Expr) {
		if _, ok := e.(*ir.Ternary); ok {
			n += 2
		}
	}
	_ = ir.WalkExprs(body, func(e ir.Expr) error {
		switch x := e.(type) {
		case *ir.Call:
			if g := x.Func.In(ctx.pkg); g != nil && (g.Foreign.Path != "" || isUnfoldableNative(g)) {
				n++
				if g.IsCCast() && len(x.Args) == 1 {
					conditional(x.Args[0].Value)
				}
			}
		case *ir.CConvert:
			n++
			conditional(x.Operand)
		}
		return nil
	})
	return n > 2
}

// callSubs binds each of f's parameters to what call passes it, its default
// where the call passes nothing; ok is false where a parameter is bound to
// nothing at all.
func callSubs(call *ir.Call, f *ir.Func) (map[*ir.Param]ir.Expr, bool) {
	subs := make(map[*ir.Param]ir.Expr, len(f.Params)+1)
	// A method on a generic built-in says `this` in its body and declares no
	// parameter for it. The receiver reaches the call either beside it or, once
	// the checker has normalized `box.failed()` to `Value.failed(box)`, as the
	// argument in front of the declared ones. Binding it is what makes such a
	// body inlinable at all: without it `xs.contains(2)` spliced in a `this`
	// naming nothing, and `box.failed()` did the same.
	args := call.Args
	if f.RecvParam != nil {
		switch {
		case call.Receiver != nil:
			subs[f.RecvParam] = call.Receiver
		case len(args) == len(f.Params)+1 || len(args) > 0 && call.ReceiverArg && ir.ReceiverOutsideParams(f):
			subs[f.RecvParam] = args[0].Value
			args = args[1:]
		default:
			return nil, false
		}
	}
	// The checker writes the arguments in parameter order, each named one for
	// its parameter, so one the call skipped is the parameter whose name the
	// next argument does not carry (passCallDefaults reads them the same way).
	next := 0
	for _, p := range f.Params {
		switch {
		case next < len(args) && (args[next].Name == "" || args[next].Name == p.Name):
			subs[p] = args[next].Value
			next++
		case p.Default != nil:
			subs[p] = p.Default
		default:
			return nil, false // missing argument
		}
	}
	return subs, next == len(args)
}

// argsCopyable reports whether each argument in subs may be copied to every
// place the body reads its parameter: reads counts those, and onlyFields says
// whether the body reads nothing of it but fields.
//
// The condition purity was standing in for, and standing in the wrong
// place: substitution copies the argument to wherever the parameter is
// read, so a parameter read twice evaluates its argument twice and one
// read nowhere drops it. Both are the argument's problem, not the
// function's -- `double(x) => x + x` is as pure as they come, and
// `double(bump())` counted by two.
//
// And copying a computed argument into every read is a cost when the
// reads are many: a body that reads a parameter a dozen times, spliced
// into one that does the same with its own computed argument, grows by
// the product. html's css reads a Style's lengths that way, and a held
// Style's spliced declarations came to 7KB a line, deep enough that the
// browser's stack gave out. So a computed argument read more than once is
// copied only where it is a path, a literal or a little arithmetic over
// them (cheapToCopy), or a struct literal the body reads a field at a time
// (literalField answers each with that field); otherwise the call stays,
// and evaluates it once.
func argsCopyable(pkg *ir.Package, subs map[*ir.Param]ir.Expr, reads func(*ir.Param) int, onlyFields func(*ir.Param) bool) bool {
	for p, arg := range subs {
		if !effectFree(pkg, arg) {
			if reads(p) != 1 {
				return false
			}
			continue
		}
		if !cheapToCopy(arg) && reads(p) > 1 && !(isStructLit(arg) && onlyFields(p)) {
			return false
		}
	}
	return true
}

// inlineCallStmt is a statement calling a builtin type's method whose body is
// one call, as that call made with the arguments substituted, or nil where it
// is not one. A builtin's method reaches a target only by being inlined -- no
// output declares a method on an int -- and `n.appendFormat(&b)` is a
// statement, which inlineCall, answering a value, never sees.
func inlineCallStmt(call *ir.Call, ctx *evalCtx) *ir.CallStmt {
	f := call.Func.In(ctx.pkg)
	if f == nil || !builtinMethod(ctx.pkg, f) || f.Intrinsic != "" || f.Foreign.Path != "" ||
		len(f.TypeParams) > 0 || !hasWrittenBody(f) || len(f.Block) != 1 {
		return nil
	}
	cs, ok := f.Block[0].(*ir.CallStmt)
	if !ok || cs.Call == nil || callsFunc(ctx.pkg, cs.Call, f) {
		return nil
	}
	if ctx != nil && ctx.inliningFuncs != nil && ctx.inliningFuncs[f] {
		return nil
	}
	subs, ok := callSubs(call, f)
	if !ok {
		return nil
	}
	if !argsCopyable(ctx.pkg, subs, func(p *ir.Param) int { return paramReads(ctx.pkg, cs.Call, p) }, func(p *ir.Param) bool { return readsOnlyFields(ctx.pkg, cs.Call, p) }) {
		return nil
	}
	inlined, ok := substituteParams(ctx.pkg, cloneExpr(cs.Call), subs).(*ir.Call)
	if !ok {
		return nil
	}
	return &ir.CallStmt{AST: cs.AST, Call: inlined}
}

// builtinMethod reports whether f is a library method of a builtin type -- an
// int, a list, a builder -- which no output can declare.
func builtinMethod(pkg *ir.Package, f *ir.Func) bool {
	sd, ok := f.RecvDecl(pkg).(*ir.StructDef)
	return ok && f.PkgPath() != "" && (sd.Builtin != "" || sd.Intrinsic != "")
}

// settledBranches is body with each conditional whose condition the constant
// arguments in subs decide replaced by the branch taken, or body itself where
// they decide none. The result shares body's nodes, and is only read and
// cloned.
func settledBranches(body ir.Expr, subs map[*ir.Param]ir.Expr, ctx *evalCtx) ir.Expr {
	if ctx == nil {
		return body
	}
	consts := map[*ir.Param]ir.Expr{}
	for p, arg := range subs {
		if _, ok := evalExpr(arg, ctx); ok {
			consts[p] = arg
		}
	}
	if len(consts) == 0 {
		return body
	}
	var settle func(e ir.Expr) ir.Expr
	settle = func(e ir.Expr) ir.Expr {
		t, ok := e.(*ir.Ternary)
		if !ok {
			return e
		}
		cond := substituteParams(ctx.pkg, cloneExpr(t.Cond), consts)
		if v, ok := evalExpr(cond, ctx); ok {
			if b, isBool := v.(bool); isBool {
				if b {
					return settle(t.Then)
				}
				return settle(t.Else)
			}
		}
		return e
	}
	return settle(body)
}

// callsFunc reports whether the expression contains a call to the given function.
func callsFunc(pkg *ir.Package, e ir.Expr, target *ir.Func) bool {
	if e == nil {
		return false
	}
	switch x := e.(type) {
	case *ir.Call:
		if x.Func.In(pkg) == target {
			return true
		}
		if callsFunc(pkg, x.Receiver, target) || callsFunc(pkg, x.Callee, target) {
			return true
		}
		for _, a := range x.Args {
			if callsFunc(pkg, a.Value, target) {
				return true
			}
		}
	case *ir.Binary:
		return callsFunc(pkg, x.Left, target) || callsFunc(pkg, x.Right, target)
	case *ir.Unary:
		return callsFunc(pkg, x.Operand, target)
	case *ir.Ternary:
		return callsFunc(pkg, x.Cond, target) || callsFunc(pkg, x.Then, target) || callsFunc(pkg, x.Else, target)
	case *ir.MatchExpr:
		if callsFunc(pkg, x.Subject, target) {
			return true
		}
		for _, arm := range x.Arms {
			if callsFunc(pkg, arm.Value, target) || slices.ContainsFunc(arm.Patterns, func(p ir.Expr) bool { return callsFunc(pkg, p, target) }) {
				return true
			}
		}
	case *ir.Conversion:
		return callsFunc(pkg, x.Operand, target)
	case *ir.CConvert:
		return callsFunc(pkg, x.Operand, target)
	case *ir.Select:
		return callsFunc(pkg, x.Operand, target)
	case *ir.Index:
		return callsFunc(pkg, x.Operand, target) || callsFunc(pkg, x.Idx, target)
	case *ir.ListLit:
		for _, el := range x.Elems {
			if callsFunc(pkg, el, target) {
				return true
			}
		}
	case *ir.StructLit:
		for _, f := range x.Fields {
			if callsFunc(pkg, f.Value, target) {
				return true
			}
		}
	case *ir.Spread:
		return callsFunc(pkg, x.Operand, target)
	case *ir.Lambda:
		for _, s := range x.Func.Block {
			if callsFuncStmt(pkg, s, target) {
				return true
			}
		}
	case *ir.Closure:
		if x.Func.In(pkg) != nil {
			for _, s := range x.Func.In(pkg).Block {
				if callsFuncStmt(pkg, s, target) {
					return true
				}
			}
		}
	case *ir.MapLitIR:
		for _, kv := range x.Entries {
			if callsFunc(pkg, kv.Key, target) || callsFunc(pkg, kv.Value, target) {
				return true
			}
		}
	case *ir.Literal, *ir.Ident, *ir.ContextRead, *ir.SlotEmpty:
		// No nested calls possible.
	default:
		panic(fmt.Sprintf("callsFunc: unhandled expr %T", x))
	}
	return false
}

func callsFuncStmt(pkg *ir.Package, s ir.Stmt, target *ir.Func) bool {
	switch n := s.(type) {
	case *ir.Return:
		return callsFunc(pkg, n.Value, target)
	case *ir.If:
		if callsFunc(pkg, n.Cond, target) {
			return true
		}
		for _, s := range n.Body {
			if callsFuncStmt(pkg, s, target) {
				return true
			}
		}
		for _, s := range n.Else {
			if callsFuncStmt(pkg, s, target) {
				return true
			}
		}
	case *ir.Match:
		if callsFunc(pkg, n.Subject, target) {
			return true
		}
		for _, arm := range n.Arms {
			for _, s := range arm.Body {
				if callsFuncStmt(pkg, s, target) {
					return true
				}
			}
		}
	case *ir.For:
		if callsFunc(pkg, n.Iter, target) {
			return true
		}
		for _, s := range n.Body {
			if callsFuncStmt(pkg, s, target) {
				return true
			}
		}
	case *ir.NodeInst:
		for p := range n.ValueProps() {
			if callsFunc(pkg, p.Value, target) {
				return true
			}
		}
		for _, child := range n.Children {
			if callsFuncStmt(pkg, child, target) {
				return true
			}
		}
		for h := range n.Handlers() {
			for _, s := range h.Func().Block {
				if callsFuncStmt(pkg, s, target) {
					return true
				}
			}
		}
	case *ir.Assign:
		return callsFunc(pkg, n.Value, target)
	case *ir.CallStmt:
		if n.Call != nil {
			return callsFunc(pkg, n.Call.Receiver, target) || callsFuncInArgs(pkg, n.Call.Args, target)
		}
	case *ir.LocalVar:
		return callsFunc(pkg, n.Init, target)
	case *ir.Toggle:
		return callsFunc(pkg, n.Target, target)
	case *ir.ErrorBoundary:
		for _, c := range n.Children {
			if callsFuncStmt(pkg, c, target) {
				return true
			}
		}
	case *ir.ContextProvider:
		if callsFunc(pkg, n.Value, target) {
			return true
		}
		for _, c := range n.Children {
			if callsFuncStmt(pkg, c, target) {
				return true
			}
		}
	case *ir.CanvasRedrawStmt, *ir.Break, *ir.Continue:
		// No func calls.
	default:
		panic(fmt.Sprintf("callsFuncStmt: unhandled stmt %T", n))
	}
	return false
}

func callsFuncInArgs(pkg *ir.Package, args []ir.CallArg, target *ir.Func) bool {
	for _, a := range args {
		if callsFunc(pkg, a.Value, target) {
			return true
		}
	}
	return false
}

// containsContextRead reports whether e (or any subexpression) is a
// *ir.ContextRead. Used by inlineCall to defer inlining a context-reading
// wrapper body until after NoContext (in lower) has threaded the hidden
// context param and rewritten the ContextRead to a plain Ident.
// containsTernary reports whether a ternary is anywhere in e.
func containsTernary(e ir.Expr) bool {
	found := false
	_ = ir.Walk(e, func(n ir.Node) error {
		if _, ok := n.(*ir.Ternary); ok {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

func containsContextRead(e ir.Expr) bool {
	if e == nil {
		return false
	}
	switch x := e.(type) {
	case *ir.ContextRead:
		return true
	case *ir.SlotEmpty:
		return false
	case *ir.Call:
		if containsContextRead(x.Receiver) || containsContextRead(x.Callee) {
			return true
		}
		for _, a := range x.Args {
			if containsContextRead(a.Value) {
				return true
			}
		}
	case *ir.Binary:
		return containsContextRead(x.Left) || containsContextRead(x.Right)
	case *ir.Unary:
		return containsContextRead(x.Operand)
	case *ir.Ternary:
		return containsContextRead(x.Cond) || containsContextRead(x.Then) || containsContextRead(x.Else)
	case *ir.MatchExpr:
		if containsContextRead(x.Subject) {
			return true
		}
		for _, arm := range x.Arms {
			if containsContextRead(arm.Value) || slices.ContainsFunc(arm.Patterns, containsContextRead) {
				return true
			}
		}
	case *ir.Conversion:
		return containsContextRead(x.Operand)
	case *ir.CConvert:
		return containsContextRead(x.Operand)
	case *ir.Select:
		return containsContextRead(x.Operand)
	case *ir.Index:
		return containsContextRead(x.Operand) || containsContextRead(x.Idx)
	case *ir.ListLit:
		if slices.ContainsFunc(x.Elems, containsContextRead) {
			return true
		}
	case *ir.MapLitIR:
		for _, kv := range x.Entries {
			if containsContextRead(kv.Key) || containsContextRead(kv.Value) {
				return true
			}
		}
	case *ir.StructLit:
		for _, f := range x.Fields {
			if containsContextRead(f.Value) {
				return true
			}
		}
	case *ir.Spread:
		return containsContextRead(x.Operand)
	case *ir.Lambda, *ir.Closure:
		// Lambda/closure bodies are opaque to this scan; the body is
		// rewritten when NoContext processes its enclosing func.
	case *ir.Literal, *ir.Ident:
		// No subexpressions.
	default:
		panic(fmt.Sprintf("containsContextRead: unhandled expr %T", x))
	}
	return false
}

// substituteParams walks the expression tree, replacing parameter references
// with the corresponding argument expressions.
// paramReads counts the references to p in e. Substitution copies the argument
// once per reference, so this is how many times the argument would be
// evaluated.
func paramReads(pkg *ir.Package, e ir.Expr, p *ir.Param) int {
	n := 0
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if id, ok := x.(*ir.Ident); ok && id.Sym.In(pkg) == ir.Symbol(p) {
			n++
		}
		return nil
	})
	return n
}

// cheapToCopy reports whether reading e again costs about what reading a
// name does: a name, a literal, a field, constant index or conversion of one,
// or a little arithmetic over those -- `float(i) * math.tau / 6.0`, which an
// unrolled loop then folds to a constant at every copy -- and a struct literal
// of a few such fields, which a body comparing it with a constant folds:
// android's `s == blank` of the Style a call site wrote.
func cheapToCopy(e ir.Expr) bool {
	if sl, ok := e.(*ir.StructLit); ok {
		return len(sl.Fields) <= 16 && !slices.ContainsFunc(sl.Fields, func(f ir.FieldInit) bool {
			return f.Spread || !cheapToCopy(f.Value)
		})
	}
	budget := 8
	var cheap func(ir.Expr) bool
	cheap = func(e ir.Expr) bool {
		if budget--; budget < 0 {
			return false
		}
		switch x := e.(type) {
		case *ir.Ident, *ir.Literal:
			return true
		case *ir.Select:
			return cheap(x.Operand)
		case *ir.Index:
			_, lit := x.Idx.(*ir.Literal)
			return lit && cheap(x.Operand)
		case *ir.Conversion:
			return cheap(x.Operand)
		case *ir.Unary:
			return cheap(x.Operand)
		case *ir.Binary:
			return cheap(x.Left) && cheap(x.Right)
		case *ir.StructLit:
			return cheapToCopy(x)
		}
		return false
	}
	return cheap(e)
}

func isStructLit(e ir.Expr) bool {
	_, ok := e.(*ir.StructLit)
	return ok
}

// readsOnlyFields reports whether every read of p in e selects a field of it.
func readsOnlyFields(pkg *ir.Package, e ir.Expr, p *ir.Param) bool {
	ok := true
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if sel, isSel := x.(*ir.Select); isSel {
			if id, isID := sel.Operand.(*ir.Ident); isID && id.Sym.In(pkg) == ir.Symbol(p) {
				return ir.SkipDir
			}
		}
		if id, isID := x.(*ir.Ident); isID && id.Sym.In(pkg) == ir.Symbol(p) {
			ok = false
			return ir.SkipAll
		}
		return nil
	})
	return ok
}

// effectFree reports whether e can be copied or dropped without changing what
// the program does: every call it contains is pure, and nothing in it writes.
//
// Cost is not its question; inlineCall asks that separately.
func effectFree(pkg *ir.Package, e ir.Expr) bool {
	switch e.(type) {
	case nil, *ir.Literal, *ir.Ident:
		return true
	}
	free := true
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		switch n := x.(type) {
		case *ir.Call:
			// A call with no resolved declaration says nothing about itself.
			if n.Func.In(pkg) == nil || n.Func.In(pkg).Purity != ir.PurityPure {
				free = false
				return ir.SkipAll
			}
		case *ir.Unary:
			// *p reads through an alias, so what it answers depends on when it
			// is evaluated. &x does not: every evaluation names the same cell,
			// which is the whole reason a caller writes one.
			if n.Op == ast.UnaryDeref {
				free = false
				return ir.SkipAll
			}
		case *ir.ContextRead:
			// Threaded into a hidden parameter later; copying one moves it
			// across that rewrite.
			free = false
			return ir.SkipAll
		}
		return nil
	})
	return free
}

func substituteParams(pkg *ir.Package, e ir.Expr, subs map[*ir.Param]ir.Expr) ir.Expr {
	return substitution{params: subs}.expr(pkg, e)
}

// substitution is what stands for each parameter, and each local, an
// expression reads.
type substitution struct {
	params map[*ir.Param]ir.Expr
	locals map[ir.Symbol]ir.Expr
}

func (subs substitution) of(sym ir.Symbol) (ir.Expr, bool) {
	if p, ok := sym.(*ir.Param); ok {
		e, bound := subs.params[p]
		return e, bound
	}
	e, bound := subs.locals[sym]
	return e, bound
}

func (subs substitution) expr(pkg *ir.Package, e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *ir.Ident:
		if v, bound := subs.of(x.Sym.In(pkg)); bound {
			return cloneExpr(v)
		}
		return x
	case *ir.Binary:
		x.Left = subs.expr(pkg, x.Left)
		x.Right = subs.expr(pkg, x.Right)
	case *ir.Unary:
		x.Operand = subs.expr(pkg, x.Operand)
	case *ir.Ternary:
		x.Cond = subs.expr(pkg, x.Cond)
		x.Then = subs.expr(pkg, x.Then)
		x.Else = subs.expr(pkg, x.Else)
	case *ir.MatchExpr:
		x.Subject = subs.expr(pkg, x.Subject)
		for _, arm := range x.Arms {
			for i := range arm.Patterns {
				arm.Patterns[i] = subs.expr(pkg, arm.Patterns[i])
			}
			arm.Value = subs.expr(pkg, arm.Value)
		}
	case *ir.Call:
		// A call through a func-typed parameter names it as its callee:
		// `f()` in `func call(f func() T) => f()`.
		x.Callee = subs.expr(pkg, x.Callee)
		x.Receiver = subs.expr(pkg, x.Receiver)
		for i := range x.Args {
			x.Args[i].Value = subs.expr(pkg, x.Args[i].Value)
		}
	case *ir.Conversion:
		x.Operand = subs.expr(pkg, x.Operand)
	case *ir.CConvert:
		x.Operand = subs.expr(pkg, x.Operand)
	case *ir.Select:
		// A field of a struct literal argument is that field's value: copying
		// the whole literal into every field read, for literalField to cut
		// back down, was most of what splicing html's css per node cost.
		if id, ok := x.Operand.(*ir.Ident); ok {
			if arg, ok := subs.of(id.Sym.In(pkg)); ok {
				if sl, ok := arg.(*ir.StructLit); ok {
					if v, written := fieldOf(pkg, sl, x.Field); written {
						return cloneExpr(v)
					} else if v != nil {
						return v
					}
				}
			}
		}
		x.Operand = subs.expr(pkg, x.Operand)
	case *ir.Index:
		x.Operand = subs.expr(pkg, x.Operand)
		x.Idx = subs.expr(pkg, x.Idx)
	case *ir.ListLit:
		for i := range x.Elems {
			x.Elems[i] = subs.expr(pkg, x.Elems[i])
		}
	case *ir.StructLit:
		for i := range x.Fields {
			x.Fields[i].Value = subs.expr(pkg, x.Fields[i].Value)
		}
	case *ir.Spread:
		x.Operand = subs.expr(pkg, x.Operand)
	case *ir.MapLitIR:
		for i := range x.Entries {
			x.Entries[i].Key = subs.expr(pkg, x.Entries[i].Key)
			x.Entries[i].Value = subs.expr(pkg, x.Entries[i].Value)
		}
	case *ir.Literal, *ir.ContextRead, *ir.SlotEmpty:
		// No parameter references.
	case *ir.Lambda:
		// The lambda a body hands to something else closes over the
		// parameters of the func being inlined -- `func() => get(*url)` handed
		// on from an adapter is the whole shape -- so leaving the body alone leaves those references pointing at a
		// declaration the call site is replacing. cloneExpr gives each copy its
		// own body, which is what makes rewriting it here safe.
		if x.Func != nil {
			_ = ir.RewriteExprs(x.Func.Block, func(e ir.Expr) (ir.Expr, error) {
				id, isIdent := e.(*ir.Ident)
				if !isIdent {
					return e, nil
				}
				if rep, bound := subs.of(id.Sym.In(pkg)); bound {
					return cloneExpr(rep), nil
				}
				return e, nil
			})
		}
	case *ir.Closure:
		// Its body is reached where passLambda declared it; its state is made here.
		if x.State != nil {
			subs.expr(pkg, x.State)
		}
	default:
		panic(fmt.Sprintf("substitution: unhandled expr %T", x))
	}
	return e
}

// cloneExpr creates a deep copy of an expression tree.
func cloneExpr(e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *ir.Literal:
		if ir.SharedLiteral(x) {
			return x
		}
		cp := *x
		return &cp
	case *ir.Ident:
		cp := *x
		return &cp
	case *ir.Binary:
		cp := *x
		cp.Left = cloneExpr(x.Left)
		cp.Right = cloneExpr(x.Right)
		return &cp
	case *ir.Unary:
		cp := *x
		cp.Operand = cloneExpr(x.Operand)
		return &cp
	case *ir.Ternary:
		cp := *x
		cp.Cond = cloneExpr(x.Cond)
		cp.Then = cloneExpr(x.Then)
		cp.Else = cloneExpr(x.Else)
		return &cp
	case *ir.MatchExpr:
		cp := *x
		cp.Subject = cloneExpr(x.Subject)
		cp.Arms = make([]*ir.MatchArm, len(x.Arms))
		for i, arm := range x.Arms {
			a := *arm
			a.Patterns = make([]ir.Expr, len(arm.Patterns))
			for j, p := range arm.Patterns {
				a.Patterns[j] = cloneExpr(p)
			}
			a.Value = cloneExpr(arm.Value)
			cp.Arms[i] = &a
		}
		return &cp
	case *ir.Call:
		cp := *x
		cp.Callee = cloneExpr(x.Callee)
		cp.Receiver = cloneExpr(x.Receiver)
		cp.Args = make([]ir.CallArg, len(x.Args))
		for i, a := range x.Args {
			cp.Args[i] = ir.CallArg{Name: a.Name, NamePos: a.NamePos, Value: cloneExpr(a.Value)}
		}
		return &cp
	case *ir.Conversion:
		cp := *x
		cp.Operand = cloneExpr(x.Operand)
		return &cp
	case *ir.CConvert:
		cp := *x
		cp.Operand = cloneExpr(x.Operand)
		return &cp
	case *ir.Select:
		cp := *x
		cp.Operand = cloneExpr(x.Operand)
		return &cp
	case *ir.Index:
		cp := *x
		cp.Operand = cloneExpr(x.Operand)
		cp.Idx = cloneExpr(x.Idx)
		return &cp
	case *ir.ListLit:
		cp := *x
		cp.Elems = make([]ir.Expr, len(x.Elems))
		for i, el := range x.Elems {
			cp.Elems[i] = cloneExpr(el)
		}
		return &cp
	case *ir.StructLit:
		cp := *x
		cp.Fields = make([]ir.FieldInit, len(x.Fields))
		for i, f := range x.Fields {
			cp.Fields[i] = ir.FieldInit{Name: f.Name, Value: cloneExpr(f.Value), Spread: f.Spread}
		}
		return &cp
	case *ir.Spread:
		cp := *x
		cp.Operand = cloneExpr(x.Operand)
		return &cp
	case *ir.Lambda:
		// The body is not opaque any more — foldNodeInst folds a func-typed
		// prop's lambda so an unrolled loop reaches it — so each copy needs
		// its own. The parameters keep their identity: a reference in the
		// cloned body still names the parameter it was checked against.
		cp := *x
		if x.Func != nil {
			fn := *x.Func
			fn.Block = cloneStmts(x.Func.Block)
			cp.Func = &fn
		}
		return &cp
	case *ir.Closure:
		cp := *x
		if x.State != nil {
			cp.State = cloneExpr(x.State).(*ir.StructLit)
		}
		return &cp
	case *ir.MapLitIR:
		cp := *x
		cp.Entries = make([]ir.MapEntry, len(x.Entries))
		for i, kv := range x.Entries {
			cp.Entries[i] = ir.MapEntry{Key: cloneExpr(kv.Key), Value: cloneExpr(kv.Value)}
		}
		return &cp
	case *ir.ContextRead:
		cp := *x
		return &cp
	case *ir.SlotEmpty:
		cp := *x
		return &cp
	default:
		panic(fmt.Sprintf("cloneExpr: unhandled expr %T", x))
	}
}

// stmtCloner copies statements. One that shares loops leaves a loop's body
// and else as they are, for a fold that unrolls the loop to copy per
// iteration (evalCtx.ownCopy); it records the boundary handlers it copies, so
// that the aliases a shared body holds can be repointed once it is copied.
type stmtCloner struct {
	shareLoops bool
	handlers   map[*ir.Func]*ir.Func
}

var deepCloner stmtCloner

func (c *stmtCloner) stmt(s ir.Stmt) ir.Stmt {
	if s == nil {
		return nil
	}
	switch n := s.(type) {
	case *ir.NodeInst:
		cp := *n
		cp.Props = make([]ir.Arg, len(n.Props))
		for i, p := range n.Props {
			if !p.Event {
				p.Value = cloneExpr(p.Value)
				cp.Props[i] = p
				continue
			}
			// The handler's body is folded against whatever the copy is being
			// made for -- an unrolled loop's iteration, an inlined component's
			// arguments -- so each copy needs a body of its own. Sharing one
			// meant the first fold substituted its values into it and every
			// later copy found nothing left to substitute: twenty keypad keys,
			// each reporting the press of the first.
			fn := *p.Func()
			fn.Block = c.stmts(fn.Block)
			cp.Props[i] = p.WithFunc(&fn)
		}
		cp.Children = c.stmts(n.Children)
		cp.Slots = c.slots(n.Slots)
		return &cp
	case *ir.If:
		if n.Catch != nil {
			copiedRedraws.Add(1)
		}
		cp := *n
		cp.Cond = cloneExpr(n.Cond)
		cp.Body = c.stmts(n.Body)
		cp.Else = c.stmts(n.Else)
		cp.Finally = c.stmts(n.Finally)
		return &cp
	case *ir.Match:
		cp := *n
		cp.Subject = cloneExpr(n.Subject)
		cp.Arms = make([]*ir.MatchArm, len(n.Arms))
		for i, arm := range n.Arms {
			a := *arm
			a.Patterns = make([]ir.Expr, len(arm.Patterns))
			for j, p := range arm.Patterns {
				a.Patterns[j] = cloneExpr(p)
			}
			a.Body = c.stmts(arm.Body)
			cp.Arms[i] = &a
		}
		return &cp
	case *ir.For:
		cp := *n
		cp.Iter = cloneExpr(n.Iter)
		if !c.shareLoops {
			cp.Body = c.stmts(n.Body)
			cp.Else = c.stmts(n.Else)
		}
		return &cp
	case *ir.Assign:
		cp := *n
		// The target too: `names["species/{slug}"] = …` in a handler shared
		// its index with the declaration's body, so the first splice's
		// substitution of `slug` wrote its argument into the declaration, and
		// every later splice of it keyed its write by the first one's.
		cp.Target = cloneExpr(n.Target)
		cp.Value = cloneExpr(n.Value)
		return &cp
	case *ir.CallStmt:
		cp := *n
		if n.Call != nil {
			call := *n.Call
			call.Receiver = cloneExpr(n.Call.Receiver)
			call.Args = make([]ir.CallArg, len(n.Call.Args))
			for i, a := range n.Call.Args {
				call.Args[i] = ir.CallArg{Name: a.Name, NamePos: a.NamePos, Value: cloneExpr(a.Value)}
			}
			cp.Call = &call
		}
		return &cp
	case *ir.LocalVar:
		cp := *n
		cp.Init = cloneExpr(n.Init)
		return &cp
	case *ir.Return:
		cp := *n
		cp.Value = cloneExpr(n.Value)
		return &cp
	case *ir.Toggle:
		cp := *n
		cp.Target = cloneExpr(n.Target)
		return &cp
	case *ir.SlotInst:
		cp := *n
		cp.Args = make([]ir.Expr, len(n.Args))
		for i, a := range n.Args {
			cp.Args[i] = cloneExpr(a)
		}
		cp.Children = c.stmts(n.Children)
		cp.Slots = c.slots(n.Slots)
		return &cp
	case *ir.ContextProvider:
		cp := *n
		cp.Value = cloneExpr(n.Value)
		cp.Children = c.stmts(n.Children)
		return &cp
	case *ir.ErrorBoundary:
		cp := *n
		cp.Children = c.stmts(n.Children)
		cp.Failed = c.stmts(n.Failed)
		// The handler is folded per copy as its children are; shared, the
		// first copy's bindings wrote the handler every copy runs.
		if h := n.Handler; h != nil {
			hc := *h
			hc.Block = c.stmts(h.Block)
			cp.Handler = &hc
			if c.shareLoops {
				c.handlers[h] = &hc
				repointCopied(cp.Children, map[*ir.Func]*ir.Func{h: &hc}, nil)
				repointCopied(cp.Failed, map[*ir.Func]*ir.Func{h: &hc}, nil)
			} else {
				ir.RepointHandler(cp.Children, h, &hc)
				ir.RepointHandler(cp.Failed, h, &hc)
			}
		}
		return &cp
	case *ir.CanvasRedrawStmt:
		copiedRedraws.Add(1)
		cp := *n
		return &cp
	case *ir.Break:
		cp := *n
		return &cp
	case *ir.Continue:
		cp := *n
		return &cp
	default:
		panic(fmt.Sprintf("cloneStmt: unhandled stmt %T", n))
	}
}

// copyStmts is cloneStmts' recursion: the copy alone, without repointing
// what the copy names.
func copyStmts(stmts []ir.Stmt) []ir.Stmt { return deepCloner.stmts(stmts) }

func (c *stmtCloner) stmts(stmts []ir.Stmt) []ir.Stmt {
	if stmts == nil {
		return nil
	}
	out := make([]ir.Stmt, len(stmts))
	for i, s := range stmts {
		out[i] = c.stmt(s)
	}
	return out
}

// slots copies each population's body and keeps its parameters, which a
// splice binds by pointer.
func (c *stmtCloner) slots(slots map[string]*ir.SlotContent) map[string]*ir.SlotContent {
	if slots == nil {
		return nil
	}
	out := make(map[string]*ir.SlotContent, len(slots))
	for name, sc := range slots {
		out[name] = &ir.SlotContent{Params: sc.Params, Body: c.stmts(sc.Body)}
	}
	return out
}

// copiedRedraws counts CanvasRedrawStmts and catch blocks copied -- a catch
// block's handler is shared by the copy, and may hold a redraw -- so
// cloneStmts knows whether a copy holds one to repoint without walking every
// copy to find out. Read
// before and after; another goroutine's copy can only make it walk for
// nothing.
var copiedRedraws atomic.Int64

// cloneStmts creates a deep copy of stmts. A redraw in the copy that names a
// canvas the copy also holds names that canvas's copy: an html document and a
// loop's iteration are each a clone, and a redraw left naming the original
// redrew a canvas no document holds -- which is nothing.
func cloneStmts(stmts []ir.Stmt) []ir.Stmt {
	before := copiedRedraws.Load()
	out := copyStmts(stmts)
	if copiedRedraws.Load() != before {
		repointRedraws(stmts, out)
	}
	return out
}

// repointRedraws pairs the nodes of orig and its copy in walk order -- the
// copy is structural, so the orders agree -- and points each redraw in the
// copy at the copy of the canvas it names, where that canvas was copied.
func repointRedraws(orig, cp []ir.Stmt) {
	nodes := func(stmts []ir.Stmt) []*ir.NodeInst {
		var out []*ir.NodeInst
		_ = ir.Walk(stmts, func(n ir.Node) error {
			if ni, ok := n.(*ir.NodeInst); ok {
				out = append(out, ni)
			}
			return nil
		})
		return out
	}
	from, to := nodes(orig), nodes(cp)
	if len(from) != len(to) {
		return
	}
	copyOf := make(map[*ir.NodeInst]*ir.NodeInst, len(from))
	for i, n := range from {
		copyOf[n] = to[i]
	}
	var repoint func(root any)
	seen := map[*ir.Func]bool{}
	repoint = func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.CanvasRedrawStmt:
				if c, ok := copyOf[x.Canvas]; ok {
					x.Canvas = c
				}
			case *ir.If:
				// A catch block's handler is an alias the walk does not
				// follow, and once a fallback-less boundary is spliced away it
				// is the handler's only route: a redraw a window's @error
				// makes is in it.
				if h := x.Catch; h != nil && !seen[h] {
					seen[h] = true
					repoint(h.Block)
				}
			}
			return nil
		})
	}
	repoint(cp)
}

// inlineLambdaCall replaces a call of a function literal with its result,
// where the literal is the callee as written: a closure a context provided,
// called where the context was read. The arguments are held to what
// inlineCall asks of them, and a body reading a context is left alone: the
// literal reads the provider where it was written, not where it is called.
func inlineLambdaCall(pkg *ir.Package, call *ir.Call) ir.Expr {
	lam, ok := call.Callee.(*ir.Lambda)
	if !ok || call.Func.In(pkg) != nil || lam.Func == nil || len(lam.Func.Block) != 1 || len(call.Args) != len(lam.Func.Params) {
		return nil
	}
	ret, ok := lam.Func.Block[0].(*ir.Return)
	if !ok || ret.Value == nil || containsContextRead(ret.Value) {
		return nil
	}
	subs := make(map[*ir.Param]ir.Expr, len(call.Args))
	for i, p := range lam.Func.Params {
		arg := call.Args[i].Value
		if !effectFree(pkg, arg) && paramReads(pkg, ret.Value, p) != 1 {
			return nil
		}
		subs[p] = arg
	}
	return substituteParams(pkg, cloneExpr(ret.Value), subs)
}
