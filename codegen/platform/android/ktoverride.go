package android

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// activityBase is the class MainActivity extends where the program overrides
// a host method (`#[kt.override]`), written beside the state its funcs are
// members of. A host with an Activity of its own extends it the same way.
const activityBase = "SnglActivity"

// writeActivityBaseKt writes SnglActivity: one override for each host method
// the state's funcs name, calling the inherited method with what it was
// handed and then each func, in the order declared. It reports whether it
// wrote one. Two funcs naming one method with different parameters are
// refused: the host calls the method one way.
func writeActivityBaseKt(b *strings.Builder, kc *kotlin.KtIRContext, stateFuncs []*ir.Func) (bool, error) {
	type override struct {
		params, args string
		calls        []string
	}
	var methods []string
	byMethod := map[string]*override{}
	for _, fn := range stateFuncs {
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
			o = &override{params: strings.Join(params, ", "), args: strings.Join(args, ", ")}
			byMethod[fn.KtOverride] = o
			methods = append(methods, fn.KtOverride)
		} else if o.params != strings.Join(params, ", ") {
			return false, ir.Decline("android", "#[kt.override(%q)] on %s takes (%s) where another func overriding it takes (%s): the host calls the method one way", fn.KtOverride, fn.Name, strings.Join(params, ", "), o.params)
		}
		o.calls = append(o.calls, fn.Name)
	}
	if len(methods) == 0 {
		return false, nil
	}
	fmt.Fprintf(b, "abstract class %s : %s() {\n", activityBase, kc.Name("androidx.activity.ComponentActivity"))
	for i, m := range methods {
		o := byMethod[m]
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(b, "    override fun %s(%s) {\n", m, o.params)
		fmt.Fprintf(b, "        super.%s(%s)\n", m, o.args)
		b.WriteString("        val state = SnglProcess.started(this)\n")
		for _, call := range o.calls {
			fmt.Fprintf(b, "        state.%s(%s)\n", call, o.args)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n\n")
	return true, nil
}
