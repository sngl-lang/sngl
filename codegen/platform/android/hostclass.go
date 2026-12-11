package android

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// hostClass is a class component (#[android.component] with its #[kt.self]
// var) as MainScreen.kt declares it: the class Decl says, extending its base,
// with a method for each host method Overrides name.
type hostClass struct {
	Decl *ir.HostClass
	// Self is the build's copy of the #[kt.self] var, which the state holds
	// (selfMemberKt) and the class sets while it is alive.
	Self *ir.Var
	// Overrides are the state's funcs the class's methods call.
	Overrides []*ir.Func
	// Body is the Kotlin for the class's content, "" for none: an
	// activity's body, which onCreate sets once everything else has run.
	Body string
}

// selfBacking is the state's field holding the live instance of the class
// whose `this` the var named name is.
func selfBacking(name string) string { return "__live_" + name }

// selfMemberKt declares the #[kt.self] var v on the state: a field the class
// sets while an instance is alive, and the var as a getter reading it, which
// raises where there is none. Not Compose state: the host makes and destroys
// the instance, and nothing redraws for it.
func selfMemberKt(kc *kotlin.KtIRContext, v *ir.Var) string {
	t := kc.Name(kotlin.IRTypeToKt(kc.Ctx.Pkg, v.Type))
	backing := selfBacking(v.Name)
	return fmt.Sprintf("    var %s: %s? = null\n    val %s: %s get() = %s ?: throw IllegalStateException(%q)\n",
		backing, t, v.Name, t, backing, v.SelfOf.Component+"."+v.SelfOf.SelfVar.Name+": no "+v.SelfOf.Name+" is alive")
}

// writeHostClassesKt writes each class component's class: its base the
// #[kt.self] var's type, and one override for each host method its funcs
// name, calling the inherited method with what it was handed, then each func
// on the process's state, as SnglActivity does. An activity's onCreate is
// always there: it starts the process, sets the self var, runs the funcs
// naming onCreate and then sets the body as the content; its onDestroy
// clears the self var once those naming it have run.
func writeHostClassesKt(b *strings.Builder, kc *kotlin.KtIRContext, classes []hostClass) error {
	for _, hc := range classes {
		methods, err := hostOverrides(kc, hc.Overrides, hc.Decl.Provides)
		if err != nil {
			return err
		}
		backing := "state." + selfBacking(hc.Self.Name)
		before := map[string][]string{}
		after := map[string][]string{}
		if hc.Decl.Kind == "activity" {
			methods = withMethod(methods, "onCreate", "p0: "+kc.Name("android.os.Bundle")+"?", "p0", true)
			methods = withMethod(methods, "onDestroy", "", "", false)
			before["onCreate"] = []string{backing + " = this"}
			if hc.Body != "" {
				after["onCreate"] = []string{kc.Name("androidx.activity.compose.setContent") + " { " + hc.Body + " }"}
			}
			after["onDestroy"] = []string{"if (" + backing + " === this) " + backing + " = null"}
		}
		fmt.Fprintf(b, "class %s : %s() {\n", hc.Decl.Name, kc.Name(kotlin.IRTypeToKt(kc.Ctx.Pkg, hc.Decl.Base)))
		for i, o := range methods {
			if i > 0 {
				b.WriteString("\n")
			}
			fmt.Fprintf(b, "    override fun %s(%s) {\n", o.method, o.params)
			fmt.Fprintf(b, "        super.%s(%s)\n", o.method, o.args)
			b.WriteString("        val state = SnglProcess.started(this)\n")
			for _, line := range before[o.method] {
				fmt.Fprintf(b, "        %s\n", line)
			}
			for _, call := range o.calls {
				fmt.Fprintf(b, "        state.%s\n", call)
			}
			for _, line := range after[o.method] {
				fmt.Fprintf(b, "        %s\n", line)
			}
			b.WriteString("    }\n")
		}
		b.WriteString("}\n\n")
	}
	return nil
}

// withMethod is methods with the host method named method in it: as it is
// where a func already names it, and otherwise taking params and handing on
// args, first or last.
func withMethod(methods []*hostOverride, method, params, args string, first bool) []*hostOverride {
	for _, o := range methods {
		if o.method == method {
			return methods
		}
	}
	o := &hostOverride{method: method, params: params, args: args}
	if first {
		return append([]*hostOverride{o}, methods...)
	}
	return append(methods, o)
}

// hostClasses is the classes a build declares: one for each #[kt.self] var
// the state holds, whose component the lowering spliced. Every func naming a
// host method is a method of the activity, whichever component declares it.
// A test starts no process and makes no class, and a sources-only build's
// host extends SnglActivity, as it does where the program declares no
// activity. Android shows one window, so no build splices an activity twice
// or holds two.
func hostClasses(selves []*ir.Var, stateFuncs []*ir.Func, cfg Config, testMode bool, kc *kotlin.KtIRContext) []hostClass {
	if testMode || !cfg.Main {
		return nil
	}
	var out []hostClass
	for _, v := range selves {
		if v.SelfOf.Kind != "activity" {
			continue
		}
		out = append(out, hostClass{
			Decl:      v.SelfOf,
			Self:      v,
			Overrides: stateFuncs,
			Body:      kc.Name(cfg.Package+".ui.theme.AppTheme") + " { MainScreen() }",
		})
	}
	return out
}
