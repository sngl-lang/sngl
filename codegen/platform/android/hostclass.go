package android

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen"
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
	// Abstract says the host extends the class, in a sources-only build:
	// it is `abstract class Sngl<Name>`, and the host sets its content.
	Abstract bool
	// Body is the Kotlin for the class's content, "" for none: an
	// activity's body around MainScreen (activityBodyKt), which onCreate
	// sets once everything else has run.
	Body string
	// Bootstrap is what onCreate runs ahead of the content in a device
	// test: the agent's start.
	Bootstrap string
}

// className is what the class is declared as: the bound name, or for a host
// to extend Sngl<Name>.
func (hc hostClass) className() string {
	if hc.Abstract {
		return "Sngl" + hc.Decl.Name
	}
	return hc.Decl.Name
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

// onCreateParams is an Activity's onCreate as a func overriding it is
// written: `func f(saved option[android.Bundle])`.
const onCreateParams = "p0: android.os.Bundle?"

// writeHostClassesKt writes each class component's class: its base the
// #[kt.self] var's type, and one override for each host method its funcs
// name, calling the inherited method with what it was handed, then each func
// on the process's state. What the class does is its component's funcs:
// Go adds only what an activity is. Its onCreate sets the self var, runs the
// funcs naming onCreate -- the lib's draws edge to edge and starts the
// process -- and then sets the body as the content; its onDestroy clears the
// self var once those naming it have run.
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
			methods = withMethod(methods, "onCreate", onCreateParams, "p0", true)
			methods = withMethod(methods, "onDestroy", "", "", false)
			for _, o := range methods {
				if o.method == "onCreate" && o.params != onCreateParams {
					return ir.Decline("android", "#[kt.override(\"onCreate\")] on %s takes (%s); an activity's onCreate takes (saved option[android.Bundle])", hc.Decl.Component, o.params)
				}
			}
			before["onCreate"] = []string{backing + " = this"}
			if hc.Bootstrap != "" {
				after["onCreate"] = append(after["onCreate"], hc.Bootstrap)
			}
			if hc.Body != "" {
				after["onCreate"] = append(after["onCreate"], kc.Name("androidx.activity.compose.setContent")+" {\n"+strings.TrimSuffix(hc.Body, "\n")+"\n        }")
			}
			after["onDestroy"] = []string{"if (" + backing + " === this) " + backing + " = null"}
		}
		abstract := ""
		if hc.Abstract {
			abstract = "abstract "
		}
		fmt.Fprintf(b, "%sclass %s : %s() {\n", abstract, hc.className(), kc.Name(kotlin.IRTypeToKt(kc.Ctx.Pkg, hc.Decl.Base)))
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

// agentBootstrap is what a device test's activity runs before it sets its
// content: the on-device agent's start, when the launch carries its port.
const agentBootstrap = `if ((intent?.getIntExtra("SNGL_AGENT_PORT", 0) ?: 0) > 0) TestAgentBootstrap.start(this)`

// agentLauncher is the class a device test's manifest names, which
// writeAgentLauncherKt declares where the build reaches no activity.
const agentLauncher = "MainActivity"

// writeAgentLauncherKt declares the activity a device test launches where the
// build reaches no activity component -- a test of components written with
// no app, whose manifest still names MainActivity. It is what the scaffold's
// MainActivity was for such a build: edge to edge, the process started, the
// agent started, and MainScreen in the theme. An app, and a test of one,
// declare the library's activity instead and never this.
func writeAgentLauncherKt(b *strings.Builder, kc *kotlin.KtIRContext, pkg string) {
	bars := kc.Name("androidx.activity.SystemBarStyle") + ".light(android.graphics.Color.TRANSPARENT, android.graphics.Color.TRANSPARENT)"
	fmt.Fprintf(b, `class %s : %s() {
    override fun onCreate(p0: %s?) {
        super.onCreate(p0)
        %s(statusBarStyle = %s, navigationBarStyle = %s)
        SnglProcess.start(this)
        %s
        %s {
            %s {
                MainScreen()
            }
        }
    }
}

`, agentLauncher, kc.Name("androidx.activity.ComponentActivity"), kc.Name("android.os.Bundle"),
		kc.Name("androidx.activity.enableEdgeToEdge"), bars, bars, agentBootstrap,
		kc.Name("androidx.activity.compose.setContent"), kc.Name(pkg+".ui.theme.AppTheme"))
}

// hostClasses is the classes a build declares: one for each #[kt.self] var
// the state holds, whose component the lowering spliced. Every func naming a
// host method is a method of the activity, whichever component declares it.
// A sources-only build's class is abstract, for the host to extend, and sets
// no content: the host does. A test declares the class as an app does, which
// a device test launches and adds its agent to; a Robolectric test composes
// MainScreen in an activity of its own. Android shows one window, so no build
// splices an activity twice or holds two.
func hostClasses(selves []*ir.Var, stateFuncs []*ir.Func, cfg Config, kc *kotlin.KtIRContext, ctx *codegen.CodegenCtx, around []*ir.NodeInst) []hostClass {
	var out []hostClass
	for _, v := range selves {
		if v.SelfOf.Kind != "activity" {
			continue
		}
		hc := hostClass{Decl: v.SelfOf, Self: v, Overrides: stateFuncs, Abstract: !cfg.Main}
		if cfg.Main {
			hc.Body = activityBodyKt(kc, ctx, around, 3)
		}
		if cfg.deviceAgent {
			hc.Bootstrap = agentBootstrap
		}
		out = append(out, hc)
	}
	return out
}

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
