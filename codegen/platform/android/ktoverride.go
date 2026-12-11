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
// parameters, the arguments handing them on, and the funcs it calls, in the
// order declared.
type hostOverride struct {
	method       string
	params, args string
	calls        []string
}

// hostOverrides groups the funcs naming a host method (`#[kt.override]`) by
// the method, in the order each method is first named. Two funcs naming one
// method with different parameters are refused: the host calls the method
// one way.
func hostOverrides(kc *kotlin.KtIRContext, funcs []*ir.Func) ([]*hostOverride, error) {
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
		params := make([]string, len(fnParams))
		args := make([]string, len(fnParams))
		for i, p := range fnParams {
			params[i] = fmt.Sprintf("p%d: %s", i, kotlin.IRTypeToKt(kc.Ctx.Pkg, p.Type))
			args[i] = fmt.Sprintf("p%d", i)
		}
		o := byMethod[fn.KtOverride]
		if o == nil {
			o = &hostOverride{method: fn.KtOverride, params: strings.Join(params, ", "), args: strings.Join(args, ", ")}
			byMethod[fn.KtOverride] = o
			methods = append(methods, o)
		} else if o.params != strings.Join(params, ", ") {
			return nil, ir.Decline("android", "#[kt.override(%q)] on %s takes (%s) where another func overriding it takes (%s): the host calls the method one way", fn.KtOverride, fn.Name, strings.Join(params, ", "), o.params)
		}
		o.calls = append(o.calls, fn.Name)
	}
	return methods, nil
}

// writeActivityBaseKt writes SnglActivity: one override for each host method
// the state's funcs name, calling the inherited method with what it was
// handed and then each func, in the order declared. It reports whether it
// wrote one.
func writeActivityBaseKt(b *strings.Builder, kc *kotlin.KtIRContext, stateFuncs []*ir.Func) (bool, error) {
	methods, err := hostOverrides(kc, stateFuncs)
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
			fmt.Fprintf(b, "        state.%s(%s)\n", call, o.args)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n\n")
	return true, nil
}
