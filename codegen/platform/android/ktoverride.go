package android

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// activityBase is the class MainActivity extends where the program overrides
// a host method (`#[kt.override]`) and declares no activity of its own
// (hostclass.go), written beside the state its funcs are members of. A host
// with an Activity of its own extends it the same way.
const activityBase = "SnglActivity"

// hostOverride is one host method the state's funcs override: its Kotlin
// parameters, the arguments handing them on, and the calls it makes on the
// state, `f(p0)`, in the order declared.
type hostOverride struct {
	method       string
	params, args string
	calls        []string
}

// hostOverrides groups the funcs naming a host method (`#[kt.override]`) by
// the method, in the order each method is first named. Two funcs naming one
// method with different parameters are refused: the host calls the method
// one way.
//
// A func reading a context takes its value as a parameter the lowering added
// (`__ctx_<name>`), which is not the host method's: the class hands it what
// the method runs under. That is `this` for a context the class provides with
// its self var (provides, `host(self) { … }`). The host calls the method
// outside the content, so a provider the content wrote is not around it, and
// a handler beside the override would read that provider's value where the
// override read the default: a context the class does not provide is
// declined, except the activity (`android.host`, the context whose default is
// noHost), whose default raises where it is read.
func hostOverrides(kc *kotlin.KtIRContext, funcs []*ir.Func, provides []*ir.Context) ([]*hostOverride, error) {
	var methods []*hostOverride
	byMethod := map[string]*hostOverride{}
	for _, fn := range funcs {
		if fn.KtOverride == "" {
			continue
		}
		fnParams := fn.Params
		if len(fnParams) > 0 && isReceiverParam(fn, fnParams[0]) {
			fnParams = fnParams[1:]
		}
		var params, args, callArgs []string
		for _, p := range fnParams {
			if p.Context != nil {
				arg, err := contextArg(kc, fn, p.Context, provides)
				if err != nil {
					return nil, err
				}
				callArgs = append(callArgs, arg)
				continue
			}
			arg := fmt.Sprintf("p%d", len(args))
			params = append(params, arg+": "+kotlin.IRTypeToKt(kc.Ctx.Pkg, p.Type))
			args = append(args, arg)
			callArgs = append(callArgs, arg)
		}
		o := byMethod[fn.KtOverride]
		if o == nil {
			o = &hostOverride{method: fn.KtOverride, params: strings.Join(params, ", "), args: strings.Join(args, ", ")}
			byMethod[fn.KtOverride] = o
			methods = append(methods, o)
		} else if o.params != strings.Join(params, ", ") {
			return nil, ir.Decline("android", "#[kt.override(%q)] on %s takes (%s) where another func overriding it takes (%s): the host calls the method one way", fn.KtOverride, fn.Name, strings.Join(params, ", "), o.params)
		}
		o.calls = append(o.calls, fn.Name+"("+strings.Join(callArgs, ", ")+")")
	}
	return methods, nil
}

// contextArg is what a host method hands fn for ctx: `this` where the class
// provides it with its self var, the raising default for the activity where
// it does not, and a decline for any other context.
func contextArg(kc *kotlin.KtIRContext, fn *ir.Func, ctx *ir.Context, provides []*ir.Context) (string, error) {
	for _, p := range provides {
		if ir.Of(kc.Ctx.Pkg, p) == ir.Of(kc.Ctx.Pkg, ctx) {
			return "this", nil
		}
	}
	if isNoHost(kc.Ctx.Pkg, ctx.Default) {
		return kc.EvalExpr(ctx.Default), nil
	}
	return "", ir.Decline("android", "#[kt.override(%q)] on %s reads context %s, which its class does not provide: the host calls the method outside the content, under no provider the content wrote; keep the value in state the override reads", fn.KtOverride, fn.Name, ctx.Name)
}

// isNoHost reports whether e reads sngl:platform/android's noHost, the
// default that makes a context the activity's.
func isNoHost(pkg *ir.Package, e ir.Expr) bool {
	id, ok := e.(*ir.Ident)
	if !ok {
		return false
	}
	v, ok := id.Sym.In(pkg).(*ir.Var)
	return ok && ir.IsHostValue(v) && v.Foreign.Scheme == "kotlin" && v.Foreign.Name == noHostNative
}

// writeActivityBaseKt writes SnglActivity: one override for each host method
// the state's funcs name, calling the inherited method with what it was
// handed and then each func, in the order declared. It reports whether it
// wrote one.
func writeActivityBaseKt(b *strings.Builder, kc *kotlin.KtIRContext, stateFuncs []*ir.Func) (bool, error) {
	methods, err := hostOverrides(kc, stateFuncs, nil)
	if err != nil || len(methods) == 0 {
		return false, err
	}
	fmt.Fprintf(b, "abstract class %s : %s() {\n", activityBase, kc.Name("androidx.activity.ComponentActivity"))
	for i, o := range methods {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(b, "    override fun %s(%s) {\n", o.method, o.params)
		fmt.Fprintf(b, "        super.%s(%s)\n", o.method, o.args)
		b.WriteString("        val state = SnglProcess.started(this)\n")
		for _, call := range o.calls {
			fmt.Fprintf(b, "        state.%s\n", call)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n\n")
	return true, nil
}
