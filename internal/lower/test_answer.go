package lower

import (
	"slices"

	"duckfam.us/sngl/ir"
)

// passTestAnswer starts each test with every context of ir.TestAnswers the
// program reads set as its library says: as if the first statement of a test
// of a program that makes requests were `t.setContext(http.answer,
// http._closed)`. So no test reaches the network, or waits for a user, unless
// a later statement of its own says so. Each is found by its mark, and the
// context through the reads passCallDefaults wrote at each call, so a program
// that makes none is left alone.
//
// After passCallDefaults, which writes the reads, and before
// passUnprovidedContext, which would fold a context only a test sets to its
// default, and passContext, which lowers the setting.
var passTestAnswer = pass{
	name:    "TestAnswer",
	enabled: func(Features) bool { return true },
	apply: func(pkg *ir.Package, _ Features, opts Options) error {
		if pkg == nil || !opts.Tests {
			return nil
		}
		for _, a := range ir.TestAnswers {
			startTestsAnswering(pkg, a)
		}
		return nil
	},
}

func startTestsAnswering(pkg *ir.Package, a ir.TestAnswer) {
	answer := markedContext(pkg, a.Context)
	if answer == nil || answer.Pkg == nil {
		return
	}
	start := markedFunc(answer.Pkg, a.Start)
	if start == nil {
		return
	}
	for _, fn := range pkg.Funcs {
		if fn == nil || !fn.IsTest || len(fn.Params) == 0 {
			continue
		}
		set := setContextOf(pkg, fn.Params[0])
		if set == nil {
			continue
		}
		fn.Block = append([]ir.Stmt{setContextCall(set, fn.Params[0], answer, start)}, fn.Block...)
	}
}

// markedContext is the context marked kind that something in pkg reads, or
// nil.
func markedContext(pkg *ir.Package, kind ir.BuiltinKind) *ir.Context {
	var found *ir.Context
	roots := []any{pkg}
	for _, fn := range collectReachableExternalFuncs(pkg) {
		roots = append(roots, fn)
	}
	for _, r := range roots {
		_ = ir.Walk(r, func(n ir.Node) error {
			if rd, ok := n.(*ir.ContextRead); ok && rd.Ref.In(pkg) != nil && rd.Ref.In(pkg).Builtin == kind {
				found = rd.Ref.In(pkg)
				return ir.SkipAll
			}
			return nil
		})
		if found != nil {
			return found
		}
	}
	return nil
}

// markedFunc is the function pkg declares marked kind, or nil.
func markedFunc(pkg *ir.Package, kind ir.BuiltinKind) *ir.Func {
	i := slices.IndexFunc(pkg.Funcs, func(f *ir.Func) bool { return f != nil && f.Builtin == kind })
	if i < 0 {
		return nil
	}
	return pkg.Funcs[i]
}

// setContextOf is `setContext` of the test type t is a parameter of, or nil.
func setContextOf(pkg *ir.Package, t *ir.Param) *ir.Func {
	if t.Type == nil {
		return nil
	}
	sd, ok := t.Type.Decl.In(pkg).(*ir.StructDef)
	if !ok || sd.Pkg == nil {
		return nil
	}
	i := slices.IndexFunc(sd.Pkg.Funcs, func(f *ir.Func) bool { return f != nil && f.Intrinsic == ir.TestSetContextID })
	if i < 0 {
		return nil
	}
	return sd.Pkg.Funcs[i]
}

// setContextCall is `t.setContext(ctx, fn)`.
func setContextCall(set *ir.Func, t *ir.Param, ctx *ir.Context, fn *ir.Func) ir.Stmt {
	value := &ir.Conversion{Type: ctx.Typ, Operand: &ir.Ident{Name: fn.Name, Type: fn.SymType(), Sym: ir.SymRef(fn)}}
	return &ir.CallStmt{Call: &ir.Call{
		Type:        ir.TypVoid,
		Func:        ir.RefTo(set),
		ReceiverArg: true,
		TypeArgs:    []*ir.Type{ctx.Typ},
		Args: []ir.CallArg{
			{Value: &ir.Ident{Name: t.Name, Type: t.Type, Sym: ir.SymRef(t)}},
			{Name: "ctx", Value: &ir.ContextRead{Ref: ir.RefTo(ctx), Typ: ctx.Typ}},
			{Name: "value", Value: value},
		},
	}}
}
