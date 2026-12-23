package optimize

import (
	"duckfam.us/sngl/pkg/go/sngljson"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/internal/opeval"
	"duckfam.us/sngl/ir"
	"duckfam.us/sngl/pkg/go/snglstring"
)

// unprovidedDefault is the default a read of a compile-time context folds to
// ahead of lowering: the context's own, where nothing the build reaches
// provides it. `host` is the case -- with no provider it is the platform the
// build is for, and a condition on it has to fold before the passes that
// lower what its branches hold: left for lowering's
// ConstContext, a `draw.canvas` in the branch another platform takes was
// lowered for this one (cmd/sngl/testdata/canvas_shapes_from_data.txt). Nil
// for a context with a provider, which that pass specializes by value.
func unprovidedDefault(x *ir.ContextRead, ctx *evalCtx) ir.Expr {
	c := x.Ref.In(ctx.pkg)
	if c == nil || !c.Const || ctx.reach == nil || ctx.reach.Provides(x.Ref) {
		return nil
	}
	return c.Default
}

// isConstExpr reports whether the expression can be evaluated at compile time.
func isConstExpr(e ir.Expr, ctx *evalCtx) bool {
	if e == nil {
		return false
	}
	switch x := e.(type) {
	case *ir.Literal:
		return true
	case *ir.ContextRead:
		return unprovidedDefault(x, ctx) != nil
	case *ir.Lambda:
		return lambdaIsConst(x, ctx)
	case *ir.Ident:
		if x.Member != "" {
			return true // an enum member is written, not computed
		}
		if x.Type != nil && x.Type.Kind == ir.TypeNull {
			return true // `null`, the universe's
		}
		// A const the compiler supplies no value for -- i18n's plural keys,
		// whose value is the runtime's -- does not fold.
		if v, ok := x.Sym.In(ctx.pkg).(*ir.Var); ok && v.IsConst && (v.Init != nil || v.Builtin.IsConst()) {
			return true
		}
		if _, _, ok := ir.TargetNode(x.Sym.In(ctx.pkg)); ok {
			return true // a target's identity is its name
		}
		// Any symbol bound by a parent context (loop vars during expansion,
		// component params during call-site inlining) becomes a const for
		// the duration of that scope.
		if x.Sym.In(ctx.pkg) != nil {
			if _, found := ctx.values[x.Sym.In(ctx.pkg)]; found {
				return true
			}
		}
		return false
	case *ir.Binary:
		return isConstExpr(x.Left, ctx) && isConstExpr(x.Right, ctx)
	case *ir.Unary:
		// Reference operations (&x, *p) are never const: the underlying
		// storage is mutable and may be aliased, so the value at any
		// given moment is not knowable at compile time.
		if x.Op == ast.UnaryAddr || x.Op == ast.UnaryDeref {
			return false
		}
		return isConstExpr(x.Operand, ctx)
	case *ir.Ternary:
		return isConstExpr(x.Cond, ctx) && isConstExpr(x.Then, ctx) && isConstExpr(x.Else, ctx)
	case *ir.MatchExpr:
		if x.Subject != nil && !isConstExpr(x.Subject, ctx) {
			return false
		}
		for _, arm := range x.Arms {
			if !isConstExpr(arm.Value, ctx) {
				return false
			}
			for _, p := range arm.Patterns {
				if !isConstExpr(p, ctx) {
					return false
				}
			}
		}
		return true
	case *ir.Call:
		if x.Func.In(ctx.pkg) != nil && x.Func.In(ctx.pkg).Intrinsic != "" {
			if _, ok := ctx.answers[x.Func.In(ctx.pkg).Intrinsic]; ok {
				return true // answered for this fold: the page a document is for
			}
		}
		for _, a := range x.Args {
			if !isConstExpr(a.Value, ctx) {
				return false
			}
		}
		if x.Receiver != nil && !isConstExpr(x.Receiver, ctx) {
			return false
		}
		if x.Func.In(ctx.pkg) != nil && x.Func.In(ctx.pkg).Purity == ir.PurityPure {
			return true
		}
		// Check native import pure functions.
		return isNativePureCall(x, ctx)
	case *ir.Conversion:
		return isConstExpr(x.Operand, ctx)
	case *ir.ListLit:
		for _, el := range x.Elems {
			if !isConstExpr(el, ctx) {
				return false
			}
		}
		return true
	case *ir.Spread:
		return isConstExpr(x.Operand, ctx)
	case *ir.StructLit:
		for _, f := range x.Fields {
			if f.Value == nil || !isConstExpr(f.Value, ctx) {
				return false
			}
		}
		return true
	case *ir.Select:
		return isConstExpr(x.Operand, ctx)
	case *ir.Index:
		return isConstExpr(x.Operand, ctx) && isConstExpr(x.Idx, ctx)
	default:
		return false
	}
}

// nativeCallTarget resolves a call written as `alias.name(...)` against the
// package's native imports. It reads the AST because the checker leaves such a
// call unresolved: there is no ir.Func to point at.
func nativeCallTarget(call *ir.Call, ctx *evalCtx) (name string, ns *ir.NativeImport, ok bool) {
	if call == nil || call.AST == nil {
		return "", nil, false
	}
	sel, ok := call.AST.Func.(*ast.SelectExpr)
	if !ok {
		return "", nil, false
	}
	ident, ok := sel.Operand.(*ast.IdentExpr)
	if !ok {
		return "", nil, false
	}
	ns, ok = ctx.getNativeImports()[ident.Name]
	if !ok {
		return "", nil, false
	}
	return sel.Field, ns, true
}

// isNativePureCall checks if an unresolved call is to a pure native function.
func isNativePureCall(call *ir.Call, ctx *evalCtx) bool {
	if call.Func.In(ctx.pkg) != nil {
		return false // already resolved
	}
	name, ns, ok := nativeCallTarget(call, ctx)
	if !ok {
		return false
	}
	for _, f := range ns.Funcs {
		if f.Name == name && f.Purity == ir.PurityPure {
			return true
		}
	}
	return false
}

// evalExpr evaluates a constant expression and returns the Go value.
func evalExpr(e ir.Expr, ctx *evalCtx) (any, bool) {
	if e == nil {
		return nil, false
	}
	if !isConstExpr(e, ctx) {
		return nil, false
	}
	switch x := e.(type) {
	case *ir.Lambda:
		return heldLambda(x, ctx)
	case *ir.Literal:
		val := parseLiteral(ctx.pkg, x, ctx.evalCache())
		// parseLiteral returns nil for kinds it can't represent (units, etc.);
		// signal non-foldable so the original literal is preserved.
		if val == nil && x.Type != nil && x.Type.Kind != ir.TypeNull {
			return nil, false
		}
		return val, true
	case *ir.Ident:
		return evalIdent(x, ctx)
	case *ir.ContextRead:
		return evalExpr(unprovidedDefault(x, ctx), ctx)
	case *ir.Binary:
		left, lok := evalExpr(x.Left, ctx)
		right, rok := evalExpr(x.Right, ctx)
		if !lok || !rok {
			return nil, false
		}
		if ls, ok := left.(*interp.Struct); ok {
			if rs, ok := right.(*interp.Struct); ok {
				if !fillOmittedFields(ls, ls.Def, ctx) || !fillOmittedFields(rs, rs.Def, ctx) {
					return nil, false
				}
			}
		}
		if ud := ir.UnitDeclOf(ctx.pkg, x.Type); ud.IsIntUnit() && !countFits(x.Op, left, right) {
			return nil, false
		}
		return evalBinaryOp(x.Op, left, right, numKindOf(x.Type))
	case *ir.Unary:
		operand, ok := evalExpr(x.Operand, ctx)
		if !ok {
			return nil, false
		}
		return evalUnaryOp(x.Op, operand, numKindOf(x.Type))
	case *ir.Ternary:
		cond, ok := evalExpr(x.Cond, ctx)
		if !ok {
			return nil, false
		}
		if b, ok := cond.(bool); ok {
			if b {
				return evalExpr(x.Then, ctx)
			}
			return evalExpr(x.Else, ctx)
		}
		return nil, false
	case *ir.MatchExpr:
		for i, arm := range x.Arms {
			if x.Unasked(i) {
				return evalExpr(arm.Value, ctx)
			}
			test, ok := evalExpr(x.Test(i), ctx)
			if !ok {
				return nil, false
			}
			b, ok := test.(bool)
			if !ok {
				return nil, false
			}
			if b {
				return evalExpr(arm.Value, ctx)
			}
		}
		return nil, false
	case *ir.Call:
		// The format the compiler declared for an enum or a unit is the
		// conversion its body is, folded as one: evaluated as a call, a
		// unit's argument arrives a bare magnitude and was spelled `250`.
		if ir.IsDefaultFormat(x.Func.In(ctx.pkg)) && len(x.Args) == 1 {
			return evalConversion(&ir.Conversion{Type: x.Type, Operand: x.Args[0].Value}, ctx)
		}
		return evalCall(x, ctx)
	case *ir.Conversion:
		return evalConversion(x, ctx)
	case *ir.ListLit:
		result := make([]any, 0, len(x.Elems))
		for _, el := range x.Elems {
			if sp, isSpread := el.(*ir.Spread); isSpread {
				v, ok := evalExpr(sp.Operand, ctx)
				items, isList := v.([]any)
				if !ok || !isList {
					return nil, false
				}
				result = append(result, items...)
				continue
			}
			v, ok := evalExpr(el, ctx)
			if !ok {
				return nil, false
			}
			result = append(result, v)
		}
		return result, true
	case *ir.StructLit:
		// Every field the literal holds, those it leaves out as their
		// defaults, as the interpreter fills them: the optimizer drops a
		// field written as its default, so `#336699` reached a partly
		// constant Style without its `a`, and its hex read 0 there.
		result := interp.NewStruct(x.Def.In(ctx.pkg), x.Type)
		ok := true
		x.EachField(func(f ir.FieldInit) {
			if !ok {
				return
			}
			if f.Spread || f.Name == "" || f.Value == nil {
				ok = false
				return
			}
			v, evaluated := evalExpr(f.Value, ctx)
			if !evaluated {
				ok = false
				return
			}
			result.Set(f.Name, v)
		})
		if !ok {
			return nil, false
		}
		return result, true
	case *ir.MapLitIR:
		result := make(map[string]any, len(x.Entries))
		for _, e := range x.Entries {
			k, ok := evalExpr(e.Key, ctx)
			if !ok {
				return nil, false
			}
			v, ok := evalExpr(e.Value, ctx)
			if !ok {
				return nil, false
			}
			result[fmt.Sprintf("%v", k)] = v
		}
		return result, true
	case *ir.Select:
		recv, ok := evalExpr(x.Operand, ctx)
		if !ok {
			return nil, false
		}
		if x.Field == "length" {
			if n, ok := constLength(x.Operand.ExprType(), recv); ok {
				return n, true
			}
		}
		if s, ok := recv.(*interp.Struct); ok {
			if v, exists := s.Get(x.Field); exists {
				return v, true
			}
			fillOmittedFields(s, s.Def, ctx)
			if v, exists := s.Get(x.Field); exists {
				return v, true
			}
		}
		if m, ok := recv.(map[string]any); ok {
			v, exists := m[x.Field]
			if exists {
				return v, true
			}
		}
		// A base of a multi-base unit; one the value does not carry is zero.
		return interp.UnitAmount(recv, x.Field)
	case *ir.Index:
		operand, ok := evalExpr(x.Operand, ctx)
		if !ok {
			return nil, false
		}
		idx, ok := evalExpr(x.Idx, ctx)
		if !ok {
			return nil, false
		}
		if list, ok := operand.([]any); ok {
			if i, ok := toInt(idx); ok && i >= 0 && i < len(list) {
				return list[i], true
			}
		}
		return nil, false
	default:
		return nil, false
	}
}

func evalIdent(x *ir.Ident, ctx *evalCtx) (any, bool) {
	// An enum member is its name, which is what the interpreter holds for one
	// too. Which enum that name belongs to is the position's type, and
	// irFromValue reads the member back off it.
	if x.Member != "" {
		return x.Member, true
	}
	if x.Type != nil && x.Type.Kind == ir.TypeNull {
		return nil, true
	}
	// Const variable — evaluate its initializer, except where the compiler
	// supplies the value. The build target is keyed off the #[builtin] mark
	// rather than the name, so a declaration named as the compiler's is an
	// ordinary const and folds to whatever it was declared as.
	// A build-target node read as a value is the target's identity, and that
	// is its registered name -- the value `host` folds to at the root.
	if _, name, ok := ir.TargetNode(x.Sym.In(ctx.pkg)); ok {
		return name, true
	}
	if v, ok := x.Sym.In(ctx.pkg).(*ir.Var); ok && v.IsConst {
		switch v.Builtin {
		case ir.BuiltinTargetPlatform:
			return ctx.platform, true
		}
		if val, found := ctx.values[v]; found {
			return val, true
		}
		if v.Init != nil {
			// A const whose initializer reads itself, directly or around a
			// cycle. Unguarded this is evalIdent <-> evalExpr with nothing to
			// stop it: `const a int = a` took the compiler down with a stack
			// overflow, no position and no message.
			//
			// Answered "not constant", which leaves the initializer standing
			// -- what a const the optimizer cannot evaluate already does. It
			// is not the right answer, only a survivable one: the rule that a
			// declaration may not read itself belongs in the checker, where it
			// reaches a program this pass never folds. See design/windows.md.
			//
			// Survivable rests on something in another package. The standing
			// expression reaches JavaScript as `var a = a`, which is benign
			// because `var` hoists; spelled `let` or `const` it is a TDZ
			// ReferenceError and the page breaks on load rather than rendering
			// one value short. cmd/sngl/testdata/const_reads_itself.txt denies
			// both spellings so that modernizing the emitter is caught here.
			if ctx.evaluatingConst[v] {
				return nil, false
			}
			if ctx.evaluatingConst == nil {
				ctx.evaluatingConst = map[*ir.Var]bool{}
			}
			ctx.evaluatingConst[v] = true
			val, ok := evalExpr(v.Init, ctx)
			delete(ctx.evaluatingConst, v)
			if ok {
				ctx.values[v] = val
			}
			return val, ok
		}
	}
	// Loop variable during expansion.
	if val, found := ctx.values[x.Sym.In(ctx.pkg)]; found {
		return val, true
	}
	return nil, false
}

func evalCall(call *ir.Call, ctx *evalCtx) (any, bool) {
	// What this fold answers the intrinsic with: in a document written for
	// one page of a stack, what the stack shows is that page, whatever handle
	// names the stack.
	if call.Func.In(ctx.pkg) != nil && call.Func.In(ctx.pkg).Intrinsic != "" {
		if v, ok := ctx.answers[call.Func.In(ctx.pkg).Intrinsic]; ok {
			return v, true
		}
	}
	// Collect argument values. An argument is consumed as a value and never
	// rebuilt into an expression, so a T promoted to option[T] is its
	// operand's: the wrap evalConversion declines changes nothing here.
	args := make([]any, 0, len(call.Args))
	for _, a := range call.Args {
		e := a.Value
		if c, ok := e.(*ir.Conversion); ok && ir.IsOptionWrap(c) {
			e = c.Operand
		}
		v, ok := evalExpr(e, ctx)
		if !ok {
			return nil, false
		}
		args = append(args, v)
	}

	// Dispatch by intrinsic id before anything name-based: sngl:seq declares
	// `range` as a package function, and the by-name paths below would fold a
	// program's own function of that name too.
	if call.Func.In(ctx.pkg) != nil && call.Func.In(ctx.pkg).Intrinsic != "" {
		if v, ok := evalIntrinsic(call.Func.In(ctx.pkg).Intrinsic, args, ctx.unroll); ok {
			return v, true
		}
		if v, ok := evalListLambda(call.Func.In(ctx.pkg).Intrinsic, args, ctx); ok {
			return v, true
		}
	}

	// Try the generic SNGL-body interpreter for pure user/stdlib funcs. A
	// declaration marked #[intrinsic] is skipped here and retried below: the
	// folder has its own implementation of the id, and most of those bodies
	// are placeholders a backend is expected to replace.
	if canFoldBody(call.Func.In(ctx.pkg)) && call.Func.In(ctx.pkg).Intrinsic == "" {
		if v, ok := interpretCached(call.Func.In(ctx.pkg), args, ctx); ok {
			return v, true
		}
	}

	// Resolved function call. Type-attached methods (including both
	// "x.upper()" and "string.upper(x)" syntaxes) are normalized so that
	// Func.Receiver is set and the receiver value is Args[0].
	// An intrinsic is asked by its id, which is what a package function such
	// as math.sin has in place of a receiver.
	if call.Func.In(ctx.pkg) != nil {
		qualName := call.Func.In(ctx.pkg).Intrinsic
		if qualName == "" && call.Func.In(ctx.pkg).IsMethod() {
			qualName = call.Func.In(ctx.pkg).RecvName() + "." + call.Func.In(ctx.pkg).Name
		}
		if qualName != "" {
			if v, ok := evalQualifiedMethod(qualName, args); ok {
				return v, true
			}
		}
	}

	// One the folder has no answer of its own for, the interpreter's, where
	// the declaration says the answer is the arguments' alone: `color.hex` of
	// a constant color, reached once a function reading a Style is spliced
	// where its node is.
	if call.Func.In(ctx.pkg) != nil && call.Func.In(ctx.pkg).Intrinsic != "" && call.Func.In(ctx.pkg).Purity == ir.PurityPure {
		if v, ok, err := interp.RunIntrinsic(call.Func.In(ctx.pkg).Intrinsic, args); ok && err == nil {
			return v, true
		}
	}

	// An intrinsic the folder does not implement. A body it still has is one
	// the declaration said computes the right answer; the placeholders were
	// dropped after type checking.
	if canFoldBody(call.Func.In(ctx.pkg)) && call.Func.In(ctx.pkg).Intrinsic != "" {
		if v, ok := interpretCached(call.Func.In(ctx.pkg), args, ctx); ok {
			return v, true
		}
	}

	// Native import pure function.
	return evalNativeCall(call, args, ctx)
}

// interpretKey is what a pure function's interpreted answer is kept under: the
// function and the arguments it was handed, which are the whole of what a
// pure body answers from, and the package whose consts it ran against. html
// folds the same Style through css on node after node, and interpreted each
// time that was the cost that sank translating it in SNGL.
type interpretKey struct {
	language string
	fn       *ir.Func
	pkg      *ir.Package
	args     string
}

type interpretedResult struct {
	value any
	// pins holds every declaration args names by address (AppendValueKey).
	pins []any
}

// interpretCached is interpretFunc, answered from the compilation's cache
// where the arguments are constants it can key on. Nothing is kept where the
// fold answers an intrinsic of its own -- a document's page -- which the
// arguments do not say. What it hands back is a copy, so a caller editing the
// value edits nothing a later call is answered with.
func interpretCached(fn *ir.Func, args []any, ctx *evalCtx) (any, bool) {
	key, pins, keyed := interpretKeyOf(fn, args, ctx)
	cache := ctx.evalCache()
	if keyed {
		if res, ok := cache.interpreted.Load(key); ok {
			return interp.CloneValue(res.(interpretedResult).value), true
		}
	}
	ctx.interpDepth++
	v, ok := interpretFunc(fn, args, ctx, ctx.interpDepth)
	ctx.interpDepth--
	if ok && keyed {
		cache.interpreted.Store(key, interpretedResult{value: interp.CloneValue(v), pins: pins})
	}
	return v, ok
}

func interpretKeyOf(fn *ir.Func, args []any, ctx *evalCtx) (interpretKey, []any, bool) {
	if fn.Purity != ir.PurityPure || len(ctx.answers) > 0 {
		return interpretKey{}, nil, false
	}
	var (
		b    []byte
		pins []any
		ok   bool
	)
	pin := func(p any) { pins = append(pins, p) }
	for _, a := range args {
		if b, ok = interp.AppendValueKey(append(b, ';'), a, pin); !ok {
			return interpretKey{}, nil, false
		}
	}
	return interpretKey{fn: fn, pkg: ctx.pkg, language: ctx.textLanguage(), args: string(b)}, pins, true
}

// maxFoldedSequence bounds what a sequence folds to on a target that does not
// unroll loops. A folded sequence is the numbers themselves -- a list literal
// in the IR -- and a target that emits the loop has no use for a literal of
// 200000 elements in a variable it is about to walk. Past this many the call
// stands, and the sequence is computed where it is read.
//
// A static target has no such choice and is not bounded here; see
// maxStaticUnroll for what bounds it.
const maxFoldedSequence = 1024

// evalIntrinsic folds a call by its #[intrinsic] id. An integer sequence has
// to fold here rather than through a SNGL body, because there is no way to
// write one: building a range needs a loop, and a loop needs a range.
// opeval.Sequence is the same implementation the interpreter runs.
func evalIntrinsic(id string, args []any, unbounded bool) (any, bool) {
	ints := func(want int) ([]int, bool) {
		if len(args) != want {
			return nil, false
		}
		out := make([]int, want)
		for i, a := range args {
			v, ok := toInt(a)
			if !ok {
				return nil, false
			}
			out[i] = v
		}
		return out, true
	}
	seq := func(start, end, step int) (any, bool) {
		if !unbounded && opeval.SequenceLen(start, end, step) > maxFoldedSequence {
			return nil, false
		}
		return opeval.Sequence(start, end, step), true
	}
	switch id {
	case ir.NavHrefID:
		return foldNavHref(args)
	case "seq.count":
		if a, ok := ints(1); ok {
			return seq(0, a[0], 1)
		}
	case "seq.range":
		if a, ok := ints(2); ok {
			return seq(a[0], a[1], 1)
		}
	case "seq.step":
		if a, ok := ints(3); ok {
			return seq(a[0], a[1], a[2])
		}
	}
	return nil, false
}

// isUnfoldableNative reports whether f is a declaration the host implements,
// leaving this folder nothing to run.
//
// Purity says a call has no effects. It does not say the folder can produce
// the call's value, and for a native it cannot: the declaration *is* the host
// identifier, and its SNGL signature describes it rather than implementing it.
// Treating one as constant and then failing to evaluate it yields the return
// type's zero -- which is how every constant-colored Compose shape became
// `drawRect(color = null, ...)`, `null` being no `Color` at all and no Kotlin
// that compiles.
//
// A `#[foreign]` `const func` is the deliberate opposite and keeps
// folding: it is marked rather than native, and its body is what runs.
func isUnfoldableNative(f *ir.Func) bool {
	return f.Foreign.Name != "" && !f.Foreign.Marked && len(f.Block) == 0
}

// canFoldBody reports whether f has a SNGL body the folder may run.
func canFoldBody(f *ir.Func) bool {
	return f != nil && len(f.Block) > 0 && f.Purity == ir.PurityPure && hasWrittenBody(f)
}

// hasWrittenBody reports whether f's Block is a body someone wrote rather than
// the `return <zero>` ir.Normalize gives a signature. A bodyless declaration is
// a host function, an intrinsic or an import, and a `const func` one is pure
// by the declaration's word -- so without this the folder ran the placeholder
// and answered zero for a call it had no way to make. A func with no AST was
// built by a pass, and an override's body is swapped in over its base's
// signature; both are real.
func hasWrittenBody(f *ir.Func) bool {
	if f == nil || f.AST == nil || f.SpecializedFor != "" {
		return true
	}
	return f.AST.Body != nil || f.AST.Block.IsDefined()
}

func evalNativeCall(call *ir.Call, args []any, ctx *evalCtx) (any, bool) {
	name, ns, ok := nativeCallTarget(call, ctx)
	if !ok {
		return nil, false
	}

	// Try file: scheme functions.
	for _, f := range ns.Funcs {
		if f.Name == name && f.Foreign.Path == "file" {
			if len(args) == 1 {
				if filename, ok := args[0].(string); ok {
					return evalFileFunc(f.Foreign.Name, ns.ImportPath, filename, ctx)
				}
			}
		}
	}

	// The value model's view of a compile-time result. There is one result —
	// the checked IR — and evalExpr projects it back to a value for the
	// arithmetic, selection and argument rendering that operate on values.
	e, ok := evalPureGoCall(call, name, ns, args, ctx)
	if !ok {
		return nil, false
	}
	return evalExpr(e, ctx)
}

// evalPureGoCall requests the compile-time value of one pure non-file scheme
// function and returns its checked IR.
func evalPureGoCall(call *ir.Call, name string, ns *ir.NativeImport, args []any, ctx *evalCtx) (ir.Expr, bool) {
	if ctx.dir == "" {
		return nil, false
	}
	alias := call.AST.Func.(*ast.SelectExpr).Operand.(*ast.IdentExpr).Name
	qualName := alias + "." + name
	for _, f := range ns.Funcs {
		if f.Name != name || f.Purity != ir.PurityPure || f.Foreign.Path == "file" {
			continue
		}
		scheme := ctx.nativeSchemes[alias]
		result, state, err := requestPureNativeFunc(ctx, scheme, ns.ImportPath, f, args)
		switch state {
		case nativePending:
			// Recorded for the next round; this pass leaves the call
			// unfolded and the round loop starts over with the value
			// in hand.
			return nil, false
		case nativeFailed:
			// Refused rather than failed: tallied per package and reported
			// once, as a warning or as the error that stops the target.
			if ctx.noteRefused(call, scheme, err) {
				return nil, false
			}
			// A failed compile-time evaluation can only be tolerated when
			// the target can recompute the value at runtime instead. That
			// requires the target language to call this scheme natively
			// (go: from a go target, js: from a js target, …). When it
			// can't — html static/none, kotlin, js+go:, etc. — the const
			// is unrecoverable, and silently dropping it renders pages with
			// empty/broken content. Abort the build instead.
			if !schemeRunnableAtRuntime(scheme, ctx.language) && ctx.err == nil {
				ctx.err = fmt.Errorf("%s:// import %q failed to evaluate at build time and the %q target cannot call it at runtime: %w", scheme, qualName, ctx.language, err)
			} else {
				slog.Debug("pure func eval failed", "func", qualName, "err", err)
			}
			return nil, false
		}
		slog.Debug("pure func eval", "func", qualName, "result_type", fmt.Sprintf("%T", result))
		return result, true
	}
	return nil, false
}

func evalConversion(conv *ir.Conversion, ctx *evalCtx) (any, bool) {
	// A T promoted to option[T] is not a value change: the option holds the
	// operand's value, and irFromValue writes the wrap back wherever an
	// option is what the position holds. Refused, no struct with a set option
	// field folded, nor anything reading one -- every ui.Style.
	if ir.IsOptionWrap(conv) {
		return evalExpr(conv.Operand, ctx)
	}
	if conv.Type.Kind == ir.TypeString {
		if s, ok := multiBaseUnitString(ctx, conv.Operand); ok {
			return s, true
		}
	}
	operand, ok := evalExpr(conv.Operand, ctx)
	if !ok {
		return nil, false
	}
	if ud := ir.UnitDeclOf(ctx.pkg, conv.Type); ud != nil && !ud.IsSingleBase() {
		if src := conv.Operand.ExprType(); src != nil && src.Kind == ir.TypeInt {
			return interp.UnitZero(ud, &ctx.evalCache().units), true
		}
	}
	switch conv.Type.Kind {
	case ir.TypeString:
		// A folded unit arrives as the bare float64 its magnitude is, so
		// without this the constant `"{500ms}"` was "500" on every target
		// while the same read off a var was the target's own spelling.
		if s, ok := unitConversionString(ctx, conv, operand); ok {
			return s, true
		}
		return opeval.Text(operand, conv.Operand.ExprType(), ctx.textLanguage()), true
	case ir.TypeInt:
		// Numeric operands go through the shared width-aware converter so a
		// folded int8(x)/uint64(x) matches the interpreter exactly. String
		// operands parse first, then apply the target width.
		if r, ok := opeval.ConvertInt(operand, conv.Type.Bits, conv.Type.Unsigned); ok {
			return r, true
		}
		if s, ok := operand.(string); ok {
			i, err := strconv.Atoi(s)
			if err != nil {
				return nil, false
			}
			r, _ := opeval.ConvertInt(i, conv.Type.Bits, conv.Type.Unsigned)
			return r, true
		}
	case ir.TypeFloat:
		if r, ok := opeval.ConvertFloat(operand, conv.Type.Bits); ok {
			return r, true
		}
		if s, ok := operand.(string); ok {
			f, err := strconv.ParseFloat(s, 64)
			if err != nil {
				return nil, false
			}
			r, _ := opeval.ConvertFloat(f, conv.Type.Bits)
			return r, true
		}
	case ir.TypeBool:
		if b, ok := operand.(bool); ok {
			return b, true
		}
	case ir.TypeList, ir.TypeStruct, ir.TypeOption:
		// Compound-type conversions are widening or narrowing within a
		// compatible Go shape ([]any / map[string]any). Pass through.
		return operand, true
	}
	return nil, false
}

// parseLiteral converts an IR literal to a Go value.
func parseLiteral(pkg *ir.Package, lit *ir.Literal, cache *EvalCache) any {
	if lit.Type == nil {
		return nil
	}
	switch lit.Type.Kind {
	case ir.TypeBool:
		return lit.Value == "true"
	case ir.TypeNull:
		return nil
	case ir.TypeInt:
		n, err := strconv.Atoi(lit.Value)
		if err != nil {
			return nil
		}
		return n
	case ir.TypeFloat:
		f, err := strconv.ParseFloat(lit.Value, 64)
		if err != nil {
			return 0.0
		}
		return f
	case ir.TypeString:
		return lit.Value
	case ir.TypeUnit:
		// A unit value is its magnitude in the unit's base, so it evaluates
		// like the number it is. Without this a unit literal was simply
		// unevaluable, and anything holding one went with it -- most visibly a
		// constant list, so `for var p = [20ms, 400ms]` did not unroll on a
		// target that writes every iteration into its output, and rendered one
		// element with its variable bound to nothing.
		// Only a single-base unit: a magnitude is spellable again in the one
		// base it reduces to, and a multi-base one -- `measurement`, whose
		// value is a record of px/em/vw/vh/pct -- is not. Reducing one of
		// those anyway dropped the unit on the way back and every rem and vw
		// in a style came out as a bare number.
		ud := ir.UnitDeclOf(pkg, lit.Type)
		if ud == nil {
			return nil
		}
		// A multi-base one is the interpreter's value, a magnitude per base,
		// which irFromValue spells back base by base; it used to be
		// unevaluable, and so was a struct or list holding one -- a constant
		// view loop over rows carrying an indent unrolled to one copy with its
		// variable bound to nothing (testdata/html_unroll_measurement.txtar).
		if !ud.IsSingleBase() {
			v, _ := interp.UnitLiteralValue(lit, &cache.units)
			return v
		}
		mag, _, ok := ir.UnitMagnitude(lit)
		if !ok {
			return nil
		}
		if ud.IsIntUnit() {
			return int(mag)
		}
		return mag
	}
	return nil
}

// irLiteral converts a Go value back to an IR Literal.
// For strings, Raw stores the unquoted content (the formatter adds %q quoting).
func irLiteral(pkg *ir.Package, val any, typ *ir.Type) *ir.Literal {
	// A unit target comes first: the magnitude arrives as a float64 like any
	// other number, and matching on the value alone would spell it back as a
	// bare float and lose the unit.
	if lit := unitLiteral(pkg, val, typ); lit != nil {
		return lit
	}
	switch v := val.(type) {
	case string:
		return &ir.Literal{Type: ir.TypString, Value: v}
	case int:
		return &ir.Literal{Type: intLitType(typ), Value: intToStr(v)}
	case uint64:
		return &ir.Literal{Type: intLitType(typ), Value: strconv.FormatUint(v, 10)}
	case float64:
		t := floatLitType(typ)
		// Spelled at the width it is stored at: a folded float32 has already
		// been rounded to one, and printing it back at float64 precision gives
		// `0.20000000298023224f` where the value is 0.2.
		if t.Bits == 32 {
			return &ir.Literal{Type: t, Value: strconv.FormatFloat(v, 'g', -1, 32)}
		}
		return &ir.Literal{Type: t, Value: floatToStr(v)}
	case bool:
		raw := "false"
		if v {
			raw = "true"
		}
		return &ir.Literal{Type: ir.TypBool, Value: raw}
	case nil:
		return &ir.Literal{Type: ir.TypNull, Value: "null"}
	}
	return nil
}

// unitLiteral spells a magnitude back as a literal of the unit type it came
// from, in that unit's base: 1s evaluates to 1000 and returns as `1000ms`.
// Normalizing to the base rather than the written suffix is what a unit value
// already is -- its magnitude per base, not its own spelling.
func unitLiteral(pkg *ir.Package, val any, typ *ir.Type) *ir.Literal {
	ud := ir.UnitDeclOf(pkg, typ)
	if ud == nil || !ud.IsSingleBase() {
		return nil
	}
	var mag float64
	switch v := val.(type) {
	case float64:
		mag = v
	case int:
		mag = float64(v)
	default:
		return nil
	}
	bases := ud.Bases()
	if len(bases) != 1 {
		return nil
	}
	return &ir.Literal{Type: typ, Value: ir.FormatUnitMagnitude(mag), Suffix: bases[0].Name}
}

// intLitType returns typ when it is an integer type (preserving a sized
// width/signedness), else plain int. Keeps folded constants at the width the
// checker assigned so codegen still emits e.g. a BigInt literal for uint64.
func intLitType(typ *ir.Type) *ir.Type {
	if typ != nil && typ.Kind == ir.TypeInt {
		return typ
	}
	return ir.TypInt
}

// floatLitType mirrors intLitType for float widths.
func floatLitType(typ *ir.Type) *ir.Type {
	if typ != nil && typ.Kind == ir.TypeFloat {
		return typ
	}
	return ir.TypFloat
}

// --- Arithmetic and comparison helpers (operate on Go values) ---

// numKindOf maps a result type to the opeval width descriptor. A nil or
// non-numeric type yields the zero NumKind (default int semantics).
func numKindOf(t *ir.Type) opeval.NumKind {
	if t == nil || !t.IsNumeric() {
		return opeval.NumKind{}
	}
	return opeval.NumKind{Bits: t.Bits, Unsigned: t.Unsigned, Float: t.Kind == ir.TypeFloat}
}

// countFits reports whether left op right, a value of an int unit, is a count
// every target holds. An int's own arithmetic would wrap it.
func countFits(op ast.BinaryOp, left, right any) bool {
	v, err := opeval.Arith(op, left, right, opeval.NumKind{Float: true})
	if err != nil {
		return false
	}
	f, ok := v.(float64)
	return ok && math.Abs(f) <= ir.MaxUnitCount
}

func evalBinaryOp(op ast.BinaryOp, left, right any, kind opeval.NumKind) (any, bool) {
	if v, ok, isUnit := interp.UnitBinary(op, left, right); isUnit {
		return v, ok
	}
	switch op {
	case ast.BinEq, ast.BinNeq:
		eq, ok := interp.Equal(left, right)
		if !ok {
			return nil, false
		}
		return eq == (op == ast.BinEq), true
	case ast.BinAnd:
		lb, lok := left.(bool)
		rb, rok := right.(bool)
		if lok && rok {
			return lb && rb, true
		}
	case ast.BinOr:
		lb, lok := left.(bool)
		rb, rok := right.(bool)
		if lok && rok {
			return lb || rb, true
		}
	case ast.BinAdd:
		if ls, ok := left.(string); ok {
			if rs, ok := right.(string); ok {
				return ls + rs, true
			}
		}
		return numericOp(op, left, right, kind)
	case ast.BinSub, ast.BinMul, ast.BinDiv, ast.BinMod:
		return numericOp(op, left, right, kind)
	case ast.BinLt, ast.BinLte, ast.BinGt, ast.BinGte:
		return compareOp(op, left, right)
	}
	return nil, false
}

func numericOp(op ast.BinaryOp, left, right any, kind opeval.NumKind) (any, bool) {
	// Arithmetic semantics live in internal/opeval, shared with the
	// interpreter so folded and interpreted results can't diverge (#8/#10).
	// A non-nil error (div/mod by zero, non-numeric) means "not foldable".
	v, err := opeval.Arith(op, left, right, kind)
	if err != nil {
		return nil, false
	}
	return v, true
}
func compareOp(op ast.BinaryOp, left, right any) (any, bool) {
	li, lok := toInt(left)
	ri, rok := toInt(right)
	if lok && rok {
		switch op {
		case ast.BinLt:
			return li < ri, true
		case ast.BinLte:
			return li <= ri, true
		case ast.BinGt:
			return li > ri, true
		case ast.BinGte:
			return li >= ri, true
		}
	}
	lf, lok := toFloat(left)
	rf, rok := toFloat(right)
	if lok && rok {
		switch op {
		case ast.BinLt:
			return lf < rf, true
		case ast.BinLte:
			return lf <= rf, true
		case ast.BinGt:
			return lf > rf, true
		case ast.BinGte:
			return lf >= rf, true
		}
	}
	if ls, ok := left.(string); ok {
		if rs, ok := right.(string); ok {
			switch op {
			case ast.BinLt:
				return ls < rs, true
			case ast.BinLte:
				return ls <= rs, true
			case ast.BinGt:
				return ls > rs, true
			case ast.BinGte:
				return ls >= rs, true
			}
		}
	}
	return nil, false
}

func evalUnaryOp(op ast.UnaryOp, operand any, kind opeval.NumKind) (any, bool) {
	switch op {
	case ast.UnaryNot:
		if b, ok := operand.(bool); ok {
			return !b, true
		}
	case ast.UnaryNeg:
		// Negation is 0 - operand at the result width, shared with the
		// interpreter so sized-integer wrap folds identically.
		v, err := opeval.Arith(ast.BinSub, 0, operand, kind)
		if err != nil {
			return nil, false
		}
		return v, true
	}
	return nil, false
}

func evalQualifiedMethod(qualName string, args []any) (any, bool) {
	switch qualName {
	case "int.min", "int.max":
		if m, ok := foldIntExtreme(args, qualName == "int.min"); ok {
			return m, true
		}
	case "int.abs":
		x, ok := toInt(args[0])
		if ok {
			if x < 0 {
				return -x, true
			}
			return x, true
		}
	case "float.min", "float.max":
		if m, ok := foldFloatExtreme(args, qualName == "float.min"); ok {
			return m, true
		}
	case "float.abs":
		x, ok := toFloat(args[0])
		if ok {
			return math.Abs(x), true
		}
	case "float.floor":
		x, ok := toFloat(args[0])
		if ok {
			return int(math.Floor(x)), true
		}
	case "float.ceil":
		x, ok := toFloat(args[0])
		if ok {
			return int(math.Ceil(x)), true
		}
	case "float.round":
		x, ok := toFloat(args[0])
		if ok {
			return int(math.Round(x)), true
		}
	case "http.pathEscape":
		if s, ok := args[0].(string); ok {
			return sngljson.Escape(s), true
		}
	case "math.sqrt":
		x, ok := toFloat(args[0])
		if ok {
			return math.Sqrt(x), true
		}
	case "math.sin":
		x, ok := toFloat(args[0])
		if ok {
			return math.Sin(x), true
		}
	case "math.cos":
		x, ok := toFloat(args[0])
		if ok {
			return math.Cos(x), true
		}
	case "math.tan":
		x, ok := toFloat(args[0])
		if ok {
			return math.Tan(x), true
		}
	case "math.asin":
		x, ok := toFloat(args[0])
		if ok {
			return math.Asin(x), true
		}
	case "math.acos":
		x, ok := toFloat(args[0])
		if ok {
			return math.Acos(x), true
		}
	case "math.atan":
		x, ok := toFloat(args[0])
		if ok {
			return math.Atan(x), true
		}
	case "math.atan2":
		y, yok := toFloat(args[0])
		x, xok := toFloat(args[1])
		if yok && xok {
			return math.Atan2(y, x), true
		}
	case "math.pow":
		x, xok := toFloat(args[0])
		y, yok := toFloat(args[1])
		if xok && yok {
			return math.Pow(x, y), true
		}
	case "string.length":
		if s, ok := args[0].(string); ok {
			// Rune count, not byte count — SNGL strings are runes (bugs.md #16).
			return utf8.RuneCountInString(s), true
		}
	case ir.ValueCopyIntrinsic:
		if len(args) == 1 {
			return interp.DeepCopy(args[0]), true
		}
	case "list.length":
		if l, ok := args[0].([]any); ok {
			return len(l), true
		}
	case "string.fromCodePoint":
		if c, ok := toInt(args[0]); ok {
			return interp.FromCodePoint(c), true
		}
	case "string.upper":
		if s, ok := args[0].(string); ok {
			return strings.ToUpper(s), true
		}
	case "string.lower":
		if s, ok := args[0].(string); ok {
			return strings.ToLower(s), true
		}
	case "string.trim":
		if s, ok := args[0].(string); ok {
			return strings.TrimSpace(s), true
		}
	case "string.contains":
		s, sok := args[0].(string)
		sub, subok := args[1].(string)
		if sok && subok {
			return strings.Contains(s, sub), true
		}
	case "string.replace":
		s, sok := args[0].(string)
		old, ook := args[1].(string)
		new_, nok := args[2].(string)
		if sok && ook && nok {
			return strings.ReplaceAll(s, old, new_), true
		}
	case "string.indexOf":
		s, sok := args[0].(string)
		sub, subok := args[1].(string)
		if sok && subok {
			return strings.Index(s, sub), true
		}
	case "string.substring":
		s, sok := args[0].(string)
		start, stok := toInt(args[1])
		end, eok := toInt(args[2])
		if sok && stok && eok {
			return snglstring.Substring(s, start, end), true
		}
	case "string.startsWith":
		s, sok := args[0].(string)
		pre, pok := args[1].(string)
		if sok && pok {
			return strings.HasPrefix(s, pre), true
		}
	case "string.endsWith":
		s, sok := args[0].(string)
		suf, sufok := args[1].(string)
		if sok && sufok {
			return strings.HasSuffix(s, suf), true
		}
	}
	return nil, false
}

// evalFileFunc evaluates file: scheme functions (path, contents, names).
func evalFileFunc(funcName, dirPath, filename string, ctx *evalCtx) (any, bool) {
	if funcName == "names" {
		return fileNames(dirPath, filename)
	}
	f := ctx.evalCache().file(dirPath, filename)
	if f.err != nil {
		// A symlink out of the asset directory is not a file that is
		// missing: left unfolded, the call would render nothing in silence.
		if strings.Contains(f.err.Error(), "path escapes") {
			ctx.fail(fmt.Errorf("file: %s in %s is a link to something outside it", filename, dirPath))
		}
		return nil, false
	}

	switch funcName {
	case "path":
		outRel := filename
		if !ctx.noCacheBust {
			dir, _ := path.Split(filename)
			outRel = dir + f.hashed
		}
		outPath := "assets/" + outRel
		url := "/" + outPath
		ctx.fileAssets = append(ctx.fileAssets, FileAsset{
			SrcPath: filepath.Join(dirPath, filename),
			OutPath: outPath,
			Data:    f.data,
		})
		return url, true

	case "contents":
		return string(f.data), true
	}
	return nil, false
}

// fileNames is file:'s names(pattern): the names in dirPath that pattern
// matches, sorted, as the list[string] the declaration returns. A pattern
// reaching outside the directory matches nothing rather than listing a
// directory the import was not allowed to name.
func fileNames(dirPath, pattern string) (any, bool) {
	if _, err := filepath.Match(pattern, ""); err != nil || strings.ContainsAny(pattern, `/\\`) {
		return nil, false
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, false
	}
	out := []any{}
	for _, e := range entries {
		if ok, _ := filepath.Match(pattern, e.Name()); ok {
			out = append(out, e.Name())
		}
	}
	return out, true
}

// --- Helper functions ---

// constLength folds the `.length` select the checker types as int on a list,
// a map or a string. Asked of the operand's type, since a map value may hold a
// "length" key.
func constLength(t *ir.Type, v any) (int, bool) {
	if t == nil {
		return 0, false
	}
	switch t.Kind {
	case ir.TypeList:
		if l, ok := v.([]any); ok {
			return len(l), true
		}
	case ir.TypeMap:
		if m, ok := v.(map[string]any); ok {
			return len(m), true
		}
	case ir.TypeString:
		if s, ok := v.(string); ok {
			return utf8.RuneCountInString(s), true
		}
	}
	return 0, false
}

func toInt(v any) (int, bool) {
	if n, ok := v.(int); ok {
		return n, true
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

func intToStr(v int) string {
	return strconv.Itoa(v)
}

func floatToStr(v float64) string {
	return fmt.Sprintf("%v", v)
}

func (ctx *evalCtx) textLanguage() string {
	if ctx.platform == "html" && ctx.language != "go" {
		return "js"
	}
	return ctx.language
}

// unitConversionString spells a folded unit value the way its target
// displays one. Only a single-base unit reaches it: evalLiteral declines to
// reduce a multi-base value to a number at all, so one never folds.
func unitConversionString(ctx *evalCtx, conv *ir.Conversion, operand any) (string, bool) {
	if conv.Operand == nil {
		return "", false
	}
	ud := ir.UnitDeclOf(ctx.pkg, conv.Operand.ExprType())
	if ud == nil || !ud.IsSingleBase() {
		return "", false
	}
	var mag float64
	switch v := operand.(type) {
	case float64:
		mag = v
	case int:
		mag = float64(v)
	default:
		return "", false
	}
	return opeval.UnitText(mag, ud.Bases()[0].Name, ud.HasIntBase(), ctx.textLanguage()), true
}

// multiBaseUnitString displays a constant multi-base unit value, which
// evalLiteral declines to reduce to a number and so never reaches
// unitConversionString.
func multiBaseUnitString(ctx *evalCtx, e ir.Expr) (string, bool) {
	ud := ir.UnitDeclOf(ctx.pkg, e.ExprType())
	if ud == nil || ud.IsSingleBase() {
		return "", false
	}
	amounts := map[string]float64{}
	if !unitAmounts(ctx.pkg, e, 1, amounts, map[*ir.Var]bool{}) {
		return "", false
	}
	var terms []string
	for _, b := range ud.Bases() {
		if m := amounts[b.Name]; m != 0 {
			terms = append(terms, opeval.UnitText(m, b.Name, b.Integer, ctx.textLanguage()))
		}
	}
	if len(terms) == 0 {
		return ir.FormatUnitZero(ud), true
	}
	return strings.Join(terms, ir.UnitTermSep), true
}

// unitAmounts adds sign times e's magnitude per base into out, for the
// literals, consts, sums and differences a constant unit value is written as.
func unitAmounts(pkg *ir.Package, e ir.Expr, sign float64, out map[string]float64, seen map[*ir.Var]bool) bool {
	switch x := e.(type) {
	case *ir.Literal:
		mag, base, ok := ir.UnitMagnitude(x)
		if ok {
			out[base] += sign * mag
		}
		return ok
	case *ir.Ident:
		v, ok := x.Sym.In(pkg).(*ir.Var)
		if !ok || !v.IsConst || v.Init == nil || seen[v] {
			return false
		}
		seen[v] = true
		defer delete(seen, v)
		return unitAmounts(pkg, v.Init, sign, out, seen)
	case *ir.Binary:
		switch x.Op {
		case ast.BinAdd:
			return unitAmounts(pkg, x.Left, sign, out, seen) && unitAmounts(pkg, x.Right, sign, out, seen)
		case ast.BinSub:
			return unitAmounts(pkg, x.Left, sign, out, seen) && unitAmounts(pkg, x.Right, -sign, out, seen)
		}
	}
	return false
}

// foldNavHref is `nav.href(to, params)` where both are known: the page's href
// with each `{name}` filled from the params' field of that name, escaped as a
// path segment -- what html's emitter writes for one it is handed at run time.
// A float field is left to run time, whose spelling of one is the target's.
func foldNavHref(args []any) (any, bool) {
	if len(args) < 1 {
		return nil, false
	}
	rec, ok := args[0].(*interp.Struct)
	if !ok {
		return nil, false
	}
	hv, _ := rec.Get("href")
	href, ok := hv.(string)
	if !ok {
		return nil, false
	}
	var params *interp.Struct
	if len(args) > 1 && args[1] != nil {
		if params, ok = args[1].(*interp.Struct); !ok {
			return nil, false
		}
	}
	filled, ok := ir.FillHref(href, func(name string) (string, bool) {
		if params == nil {
			return "", false
		}
		v, ok := params.Get(name)
		if !ok {
			return "", false
		}
		switch x := v.(type) {
		case string:
			return url.PathEscape(x), true
		case int64:
			return strconv.FormatInt(x, 10), true
		case int:
			return strconv.Itoa(x), true
		case bool:
			return strconv.FormatBool(x), true
		}
		return "", false
	})
	return filled, ok
}

// variadicOperands is a min or max call's first argument followed by the
// elements of the list its variadic rest arrived as. A call checked before
// the rest was variadic -- or folded from IR that kept two arguments -- hands
// the second operand bare, and that is an operand too.
func variadicOperands(args []any) []any {
	if len(args) == 0 {
		return nil
	}
	out := []any{args[0]}
	for _, a := range args[1:] {
		if xs, ok := a.([]any); ok {
			out = append(out, xs...)
		} else {
			out = append(out, a)
		}
	}
	return out
}

func foldIntExtreme(args []any, least bool) (int, bool) {
	ops := variadicOperands(args)
	if len(ops) == 0 {
		return 0, false
	}
	m, ok := toInt(ops[0])
	if !ok {
		return 0, false
	}
	for _, o := range ops[1:] {
		x, ok := toInt(o)
		if !ok {
			return 0, false
		}
		if (least && x < m) || (!least && x > m) {
			m = x
		}
	}
	return m, true
}

func foldFloatExtreme(args []any, least bool) (float64, bool) {
	ops := variadicOperands(args)
	if len(ops) == 0 {
		return 0, false
	}
	m, ok := toFloat(ops[0])
	if !ok {
		return 0, false
	}
	for _, o := range ops[1:] {
		x, ok := toFloat(o)
		if !ok {
			return 0, false
		}
		if least {
			m = math.Min(m, x)
		} else {
			m = math.Max(m, x)
		}
	}
	return m, true
}

// constLambda is a function literal held as a value: the literal itself,
// which irFromValue spells back where the value lands. A record a page holds
// carries its handlers so -- a data component's event fields -- and a loop
// over such records unrolls with each copy calling its own.
type constLambda struct{ lam *ir.Lambda }

// lambdaIsConst reports whether a function literal can stand as a value here:
// only in a document's fold (evalCtx.unroll), where the program's own lambdas
// were folded before lowering and what the value is needed for is unrolling a
// loop over records holding one. Anywhere else a lambda is folded in place,
// body and all.
func lambdaIsConst(lam *ir.Lambda, ctx *evalCtx) bool {
	return lam.Func != nil && ctx.unroll
}

// heldLambda is lam as a value: a copy in which every symbol the fold has
// bound for this scope -- a loop variable being unrolled, a parameter being
// substituted -- reads the value bound, which is what a closure made here
// would have captured, and which the spelled-back literal would otherwise
// name with nothing declaring it.
func heldLambda(lam *ir.Lambda, ctx *evalCtx) (any, bool) {
	cp, _ := ir.CloneExprSharingDecls(lam).(*ir.Lambda)
	if cp == nil || cp.Func == nil {
		return nil, false
	}
	ok := true
	_ = ir.RewriteExprs(cp.Func, func(e ir.Expr) (ir.Expr, error) {
		id, isIdent := e.(*ir.Ident)
		if !isIdent || id.Sym.In(ctx.pkg) == nil {
			return e, nil
		}
		v, bound := ctx.values[id.Sym.In(ctx.pkg)]
		if !bound {
			return e, nil
		}
		repl := irFromValue(ctx.pkg, v, id.Type)
		if repl == nil {
			ok = false
			return e, ir.SkipAll
		}
		return repl, nil
	})
	if !ok {
		return nil, false
	}
	return constLambda{cp}, true
}

// evalListLambda folds `list.map` and `list.filter` over a list with a held
// function whose body is one expression, by evaluating it per element. A data
// slot's list is written this way where its records stand under a `for`.
func evalListLambda(id string, args []any, ctx *evalCtx) (any, bool) {
	if (id != "list.map" && id != "list.filter") || len(args) != 2 {
		return nil, false
	}
	// A nil is an absent list -- a Go value's empty slice -- not an
	// unevaluable one, as loopItems reads it.
	items, isList := args[0].([]any)
	if args[0] == nil {
		isList = true
	}
	fn, isFn := args[1].(constLambda)
	if !isList || !isFn || len(fn.lam.Func.Params) != 1 || len(fn.lam.Func.Block) != 1 {
		return nil, false
	}
	ret, isRet := fn.lam.Func.Block[0].(*ir.Return)
	if !isRet || ret.Value == nil {
		return nil, false
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		child := ctx.child()
		child.values[fn.lam.Func.Params[0]] = item
		v, ok := evalExpr(ret.Value, child)
		if !ok {
			return nil, false
		}
		if id == "list.map" {
			out = append(out, v)
			continue
		}
		if keep, isBool := v.(bool); !isBool {
			return nil, false
		} else if keep {
			out = append(out, item)
		}
	}
	return out, true
}

// fillOmittedFields gives each field a literal left out what the declaration
// means by omitting it (ir.StructLit.Field), so a read of one folds and two
// literals compare. It reports whether every field now has a value.
func fillOmittedFields(s *interp.Struct, def *ir.StructDef, ctx *evalCtx) bool {
	if def == nil {
		def = expectedStructDef(ctx.pkg, s.Type)
	}
	if def == nil {
		return false
	}
	complete := true
	for _, f := range def.Fields {
		if _, ok := s.Get(f.Name); ok {
			continue
		}
		init := f.Default
		if init == nil {
			init = ir.ZeroExpr(f.Type)
		}
		if init == nil {
			complete = false
			continue
		}
		v, ok := evalExpr(init, ctx)
		if !ok {
			complete = false
			continue
		}
		s.Fields = append(s.Fields, interp.Field{Name: f.Name, Value: v})
	}
	return complete
}

// completeStruct fills s's omitted fields, and those of every struct it
// holds, for the interpreter, which reads a field a literal left out as nil.
func completeStruct(s *interp.Struct, def *ir.StructDef, ctx *evalCtx) {
	if s.Def != nil {
		def = s.Def
	}
	fillOmittedFields(s, def, ctx)
	for _, f := range s.Fields {
		if inner, ok := f.Value.(*interp.Struct); ok {
			completeStruct(inner, expectedStructDef(ctx.pkg, structFieldType(def, f.Name)), ctx)
		}
	}
}
