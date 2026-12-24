package android

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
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
	// Overrides are the funcs the class's methods call, and OnState those
	// of them that are the state's members, called on it; the rest read no
	// state and are file-level funs.
	Overrides []*ir.Func
	OnState   map[*ir.Func]bool
	// Abstract says the host extends the class, in a sources-only build:
	// it is `abstract class Sngl<Name>`, and the host sets its content.
	Abstract bool
	// Open says an application is `open class <Name>` in a sources-only
	// build: the host's manifest names it or the host extends it, so it is
	// concrete, never Sngl<Name>.
	Open bool
	// Body is the Kotlin for the class's content, "" for none: an
	// activity's body around its composable (activityBodyKt), which onCreate
	// sets once everything else has run.
	Body string
	// Bootstrap is what onCreate runs ahead of the content in a device
	// test: the agent's start.
	Bootstrap string
}

var hostClassName = regexp.MustCompile(`^[A-Za-z]\w*$`)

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
// name, calling the inherited method with what it was handed -- before the
// funcs, after them, or not at all, as their #[kt.override] says -- and each
// func on the process's state, returning the value of one that returns. What
// the class does is its component's funcs: Go adds only what its kind is.
// Its onCreate calls super, sets the self var, runs the funcs naming onCreate
// -- the lib's activity's draws edge to edge and starts the process -- and
// then, for an activity, sets the body as the content; its onDestroy clears
// the self var once those naming it have run. An activity's onCreate takes
// its saved state, a service's nothing. A service extending android.app.Service
// itself, whose onBind is abstract, binds nothing where no func names onBind,
// and a func naming it must say super=never.
func writeHostClassesKt(b *strings.Builder, kc *kotlin.KtIRContext, classes []hostClass) error {
	for _, hc := range classes {
		methods, err := hostOverrides(kc, hc.Overrides, hc.OnState, hc.Decl)
		if err != nil {
			return err
		}
		if hc.Decl.Kind == "application" {
			if err := writeApplicationClassKt(b, kc, hc, methods); err != nil {
				return err
			}
			continue
		}
		backing := "state." + selfBacking(hc.Self.Name)
		if hc.Decl.Kind == "receiver" {
			if err := writeReceiverClassKt(b, kc, hc, methods, backing); err != nil {
				return err
			}
			continue
		}
		before := map[string][]string{}
		after := map[string][]string{}
		// An activity's onCreate is handed its saved state, a service's
		// nothing.
		createParams, createArgs, createShape := onCreateParams, "p0", "an activity's onCreate takes (saved option[android.Bundle])"
		if hc.Decl.Kind == "service" {
			createParams, createArgs, createShape = "", "", "a service's onCreate takes nothing"
		}
		methods = withMethod(methods, "onCreate", createParams, createArgs, true)
		methods = withMethod(methods, "onDestroy", "", "", false)
		for _, o := range methods {
			if o.method == "onCreate" && o.params != createParams {
				return ir.Decline("android", "#[kt.override(\"onCreate\")] on %s takes (%s); %s", hc.Decl.Component, o.params, createShape)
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
		// Service.onBind is abstract: a func calling super there calls nothing
		// kotlinc accepts, and a service naming no onBind is handed one
		// binding nothing. A subclass (MediaSessionService) implements it, so
		// it is left the subclass's.
		bareService := hc.Decl.Kind == "service" && kotlin.IRTypeToKt(kc.Ctx.Pkg, hc.Decl.Base) == "android.app.Service"
		bindsNothing := bareService
		for _, o := range methods {
			if o.method != "onBind" {
				continue
			}
			bindsNothing = false
			if bareService && o.super != "never" {
				return ir.Decline("android", "#[kt.override(\"onBind\")] on %s calls super, and Service.onBind is abstract; write super=never", o.first.Name)
			}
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
			returns, ret := "", ""
			if o.ret != "" {
				returns, ret = ": "+o.ret, "return "
			}
			superCall := fmt.Sprintf("        super.%s(%s)\n", o.method, o.args)
			fmt.Fprintf(b, "    override fun %s(%s)%s {\n", o.method, o.params, returns)
			if o.super == "" {
				b.WriteString(superCall)
			}
			b.WriteString("        val state = SnglProcess.started(this)\n")
			for _, line := range before[o.method] {
				fmt.Fprintf(b, "        %s\n", line)
			}
			for _, call := range o.calls {
				fmt.Fprintf(b, "        %s%s\n", ret, call)
			}
			for _, line := range after[o.method] {
				fmt.Fprintf(b, "        %s\n", line)
			}
			if o.super == "after" {
				b.WriteString(superCall)
			}
			b.WriteString("    }\n")
		}
		if bindsNothing {
			// The signature hostOverrides writes for a func overriding it.
			b.WriteString("\n    override fun onBind(p0: android.content.Intent): android.os.IBinder? = null\n")
		}
		b.WriteString("}\n\n")
	}
	return nil
}

// writeReceiverClassKt writes a broadcast receiver: Android makes one for a
// broadcast, calls onReceive and is done with it, so its self is alive for
// that call, and the process is started from the context it is handed, the
// receiver being none. onReceive is abstract, so there is no super to call.
func writeReceiverClassKt(b *strings.Builder, kc *kotlin.KtIRContext, hc hostClass, methods []*hostOverride, backing string) error {
	const shape = "(ctx android.Context, i android.Intent)"
	if len(methods) != 1 || methods[0].method != "onReceive" {
		return ir.Decline("android", "component %s is a receiver, which overrides onReceive and nothing else: #[kt.override(\"onReceive\", super=never)] on a func of %s", hc.Decl.Component, shape)
	}
	o := methods[0]
	if o.params != "p0: android.content.Context, p1: android.content.Intent" {
		return ir.Decline("android", "#[kt.override(\"onReceive\")] on %s takes (%s); a receiver's onReceive takes %s", hc.Decl.Component, o.params, shape)
	}
	if o.super != "never" {
		return ir.Decline("android", "#[kt.override(\"onReceive\")] on %s calls super, and BroadcastReceiver.onReceive is abstract; write super=never", o.first.Name)
	}
	abstract := ""
	if hc.Abstract {
		abstract = "abstract "
	}
	fmt.Fprintf(b, "%sclass %s : %s() {\n    override fun onReceive(%s) {\n        val state = SnglProcess.started(p0)\n        %s = this\n",
		abstract, hc.className(), kc.Name(kotlin.IRTypeToKt(kc.Ctx.Pkg, hc.Decl.Base)), o.params, backing)
	for _, call := range o.calls {
		fmt.Fprintf(b, "        %s\n", call)
	}
	fmt.Fprintf(b, "        if (%[1]s === this) %[1]s = null\n    }\n}\n\n", backing)
	return nil
}

// writeApplicationClassKt writes the program's Application: onCreate calls
// super, gives the process its context, runs the component's funcs and then
// starts the process, so no func runs before it can reach what the program
// set up. The class holds no state and is alive until the process ends, so it
// sets no self, has no onDestroy, and no method reads state or starts the
// process but onCreate. Each func is a file-level fun taking the
// application, which the class hands `this`.
func writeApplicationClassKt(b *strings.Builder, kc *kotlin.KtIRContext, hc hostClass, methods []*hostOverride) error {
	methods = withMethod(methods, "onCreate", "", "", true)
	for _, o := range methods {
		if o.method == "onCreate" && o.params != "" {
			return ir.Decline("android", "#[kt.override(\"onCreate\")] on %s takes (%s); an application's onCreate takes nothing", hc.Decl.Component, o.params)
		}
	}
	open := ""
	if hc.Open {
		open = "open "
	}
	fmt.Fprintf(b, "%sclass %s : %s() {\n", open, hc.className(), kc.Name(kotlin.IRTypeToKt(kc.Ctx.Pkg, hc.Decl.Base)))
	for i, o := range methods {
		if i > 0 {
			b.WriteString("\n")
		}
		returns, ret := "", ""
		if o.ret != "" {
			returns, ret = ": "+o.ret, "return "
		}
		superCall := fmt.Sprintf("        super.%s(%s)\n", o.method, o.args)
		fmt.Fprintf(b, "    override fun %s(%s)%s {\n", o.method, o.params, returns)
		if o.super == "" {
			b.WriteString(superCall)
		}
		// Only onCreate touches the process: a method Android runs before it
		// (attachBaseContext) has no applicationContext to start it with, and
		// the class's funcs read no state.
		if o.method == "onCreate" && len(o.calls) > 0 {
			b.WriteString("        SnglProcess.context = applicationContext\n")
		}
		for _, call := range o.calls {
			fmt.Fprintf(b, "        %s%s\n", ret, call)
		}
		if o.method == "onCreate" {
			b.WriteString("        SnglProcess.start(this)\n")
		}
		if o.super == "after" {
			b.WriteString(superCall)
		}
		b.WriteString("    }\n")
	}
	b.WriteString("}\n\n")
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
// writeAgentLauncherKt declares where the build reaches no activity: one of
// the two launchers Go still writes (goLauncher), the other a batch
// snapshot's.
const agentLauncher = "MainActivity"

// writeAgentLauncherKt declares the activity a device test launches where the
// build reaches no activity component -- a test of components written with
// no app, whose manifest still names MainActivity. It is what the scaffold's
// MainActivity was for such a build: edge to edge, the process started, the
// agent started, and MainScreen in the theme. An app, and a test of one,
// declare the library's activity instead and never this.
func writeAgentLauncherKt(b *strings.Builder, kc *kotlin.KtIRContext, pkg string) {
	// Light whatever the phone says, as a batch snapshot's: what the agent
	// records does not follow the device.
	bars := kc.Name(pkg+".ui.theme.appBarStyle") + "(dark = false)"
	fmt.Fprintf(b, `class %s : %s() {
    override fun onCreate(p0: %s?) {
        super.onCreate(p0)
        %s(statusBarStyle = %s, navigationBarStyle = %s)
        SnglProcess.start(this)
        %s
        %s {
            %s(dark = false) {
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
// the state holds, whose component the lowering spliced -- once, however
// often it is rendered. A service's own funcs naming a host method are
// methods of the service; every other is a method of the activity it is
// shown in (Func.KtOverrideClass), whichever component declares it, a
// component with no #[kt.self] included. Where the build reaches one
// activity every such func joins it; where it reaches more, one shown in
// none is declined, naming it. A sources-only build's class is abstract, for
// the host to extend, and sets no content: the host does. A test declares the
// class as an app does, which a device test launches and adds its agent to; a
// Robolectric test composes MainScreen in an activity of its own. Each
// activity sets its own view (activityViews) as its content, so an activity
// rendered in another's view is declined, naming both components, the inner
// first: one of the program's rendered in `ui.app`, which writes the
// library's around its window, holds nothing an activity holds.
func hostClasses(selves []*ir.Var, application, secondApplication *ir.Var, overrides []*ir.Func, onState map[*ir.Func]bool, cfg Config, kc *kotlin.KtIRContext, ctx *codegen.CodegenCtx, views []activityView) ([]hostClass, error) {
	var activities []*ir.HostClass
	for _, v := range selves {
		if isActivitySelf(v) {
			activities = append(activities, v.SelfOf)
		}
	}
	for _, view := range views {
		if view.Class == nil {
			continue
		}
		var inner *ir.HostClass
		ir.WalkView(view.View, func(s ir.Stmt) bool {
			if a := ir.ActivityOf(s); a != "" && a != view.Class.Name {
				if i := slices.IndexFunc(activities, func(hc *ir.HostClass) bool { return hc.Name == a }); i >= 0 {
					inner = activities[i]
				}
			}
			return inner == nil
		})
		if inner != nil {
			return nil, ir.Decline("android", "components %s and %s are both activities; %s is rendered inside %s's window, so write it beside it in android.app", inner.Component, view.Class.Component, inner.Component, view.Class.Component)
		}
	}
	if secondApplication != nil {
		return nil, ir.Decline("android", "components %s and %s are both applications (#[android.component(application)]), and an app has one", application.SelfOf.Component, secondApplication.SelfOf.Component)
	}
	// The funcs of a service, a receiver and an application are the class's own: a
	// component that is no class joins the activity.
	hosts := selves
	if application != nil {
		hosts = append(slices.Clone(selves), application)
	}
	declared := map[string]string{}
	for _, v := range hosts {
		hc := v.SelfOf
		if !hostClassName.MatchString(hc.Name) {
			return nil, ir.Decline("android", "component %s names its class %q, and a class's name is a letter and letters, digits and _", hc.Component, hc.Name)
		}
		if first, ok := declared[hc.Name]; ok {
			return nil, ir.Decline("android", "components %s and %s are both the class %s; name one of them otherwise", first, hc.Component, hc.Name)
		}
		declared[hc.Name] = hc.Component
	}
	ownClass := map[*ir.Func]*ir.HostClass{}
	for _, v := range hosts {
		if v.SelfOf.Kind == "activity" {
			continue
		}
		for _, fn := range overrides {
			// Two classes one component names share its funcs' source.
			if fn.AST != nil && slices.Contains(v.SelfOf.Own, fn.AST) && (fn.KtOverrideClass == "" || fn.KtOverrideClass == v.SelfOf.Name) {
				ownClass[fn] = v.SelfOf
			}
		}
	}
	// A func that is no service's or application's joins the activity it is
	// shown in: the one there is, or the one KtOverrideClass names.
	joins := func(fn *ir.Func, activity *ir.HostClass) bool {
		return len(activities) == 1 || fn.KtOverrideClass == activity.Name
	}
	if len(activities) > 1 {
		for _, fn := range overrides {
			if ownClass[fn] == nil && fn.KtOverrideClass == "" {
				return nil, ir.Decline("android", "#[kt.override(%q)] on %s: its component is rendered in no activity, and the app has %d (%s); render it inside the one whose method it overrides", fn.KtOverride, fn.Name, len(activities), activityNames(activities))
			}
		}
	}
	var out []hostClass
	for _, v := range hosts {
		isApp := v.SelfOf.Kind == "application"
		hc := hostClass{Decl: v.SelfOf, Self: v, OnState: onState, Abstract: !cfg.Main && !isApp, Open: !cfg.Main && isApp}
		for _, fn := range overrides {
			if s := ownClass[fn]; s == v.SelfOf || s == nil && v.SelfOf.Kind == "activity" && joins(fn, v.SelfOf) {
				hc.Overrides = append(hc.Overrides, fn)
			}
		}
		if v.SelfOf.Kind == "activity" {
			if cfg.Main {
				for _, view := range views {
					if view.Class == nil || view.Class == v.SelfOf {
						hc.Body = activityBodyKt(classBodyKC(kc, hc), ctx, view.Around, 3, view.Screen)
						break
					}
				}
			}
			if cfg.deviceAgent {
				hc.Bootstrap = agentBootstrap
			}
		}
		out = append(out, hc)
	}
	return out, nil
}

// classBodyKC is kc for an activity's body, which its class's onCreate sets
// as the content: the process's state is `state` there, as in MainScreen, and
// the class's own self var is the instance setting it, `this@<Class>` -- the
// activity the content is shown in, as composedKC reads it in a view.
func classBodyKC(kc *kotlin.KtIRContext, hc hostClass) *kotlin.KtIRContext {
	rewrites := maps.Clone(kc.IdentRewrites)
	if rewrites == nil {
		rewrites = map[string]string{}
	}
	rewrites[hc.Self.Name] = "this@" + hc.className()
	return kc.Rewriting(rewrites, kc.HostValues)
}

// appApplication is the app's application among the self vars of the
// applications a build reaches, and a second where it reaches two the app
// cannot have, which hostClasses declines. Every app reaches the library's
// (`ui.app` and a bare `android.app` both hold it), which yields to a
// program's own: it is dropped, and the build declares nothing of it, so a
// program's application is the app's whether its root is `ui.app` or
// `android.app`. Two of the program's are two.
func appApplication(applications []*ir.Var) (application, second *ir.Var) {
	if slices.ContainsFunc(applications, func(v *ir.Var) bool { return !v.SelfOf.Library }) {
		applications = slices.DeleteFunc(slices.Clone(applications), func(v *ir.Var) bool { return v.SelfOf.Library })
	}
	switch len(applications) {
	case 0:
		return nil, nil
	case 1:
		return applications[0], nil
	}
	return applications[0], applications[1]
}

// applicationOf is the application among classes, nil where the build holds
// none.
func applicationOf(classes []hostClass) *hostClass {
	for i := range classes {
		if classes[i].Decl.Kind == "application" {
			return &classes[i]
		}
	}
	return nil
}

// manifestActivity is the manifest's entry for the activity class named class:
// what selves, the manifest.self entries written in it or shown in it
// (activitySelves), say of it together, two that say one thing differently
// being declined, its children sorted. It is exported where they say so, or say
// nothing and it has a filter.
func manifestActivity(class string, selves []ir.ManifestElement) (ManifestActivity, error) {
	a := ManifestActivity{Name: class}
	if len(selves) == 0 {
		return a, nil
	}
	merged, err := mergeManifest(selves)
	if err != nil {
		return a, err
	}
	e := merged[0]
	sortManifest(e.Children)
	a.Filters = e.Children
	a.Exported = slices.ContainsFunc(e.Children, func(c ir.ManifestElement) bool { return c.Tag == "intent-filter" })
	for _, at := range e.Attrs {
		switch at.Name {
		case "name":
		case "exported":
			a.Exported = at.Value == "true"
		case "supportsPictureInPicture":
			a.SupportsPictureInPicture = at.Value == "true"
		case "configChanges":
			a.ConfigChanges = at.Value
		case "launchMode":
			a.LaunchMode = at.Value
		default:
			if at.Value != "" {
				a.More = append(a.More, at)
			}
		}
	}
	return a, nil
}

// hostOverride is one host method #[kt.override] funcs override: its Kotlin
// parameters, the arguments handing them on, what it returns ("" for
// nothing), when it calls super (Func.KtOverrideSuper), and the calls it
// makes, `state.f(p0)` or for a func reading no state `f(p0)`, in the order
// they run. first is the first func naming it, which every other is held to.
type hostOverride struct {
	method       string
	params, args string
	ret          string
	super        string
	calls        []string
	first        *ir.Func
}

// hostOverrides groups the funcs naming a host method (`#[kt.override]`) by
// the method, in the order each method is first named. A method calls the
// class component's own funcs first (HostClass.Own), then the others in the
// order the build declares them. An activity's onCreate calls super first,
// so a func naming it with another super is declined, as is a func returning
// a value from onCreate or onDestroy (ir.KtOverrideClassMethod), which the
// checker refuses only in a class component's own body. Two funcs naming one
// method with different parameters are refused: the host calls the method
// one way. So are two that disagree on super, or a second beside one
// returning a value, as the checker refuses them in one component
// (ir.KtOverrideConflict): a component that is no class joins its activity's
// methods only here.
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
func hostOverrides(kc *kotlin.KtIRContext, funcs []*ir.Func, onState map[*ir.Func]bool, class *ir.HostClass) ([]*hostOverride, error) {
	var methods []*hostOverride
	byMethod := map[string]*hostOverride{}
	var own, others []*ir.Func
	for _, fn := range funcs {
		if fn.KtOverride == "" {
			continue
		}
		if byMethod[fn.KtOverride] == nil {
			o := &hostOverride{method: fn.KtOverride}
			byMethod[fn.KtOverride] = o
			methods = append(methods, o)
		}
		if fn.AST != nil && slices.Contains(class.Own, fn.AST) {
			own = append(own, fn)
		} else {
			others = append(others, fn)
		}
	}
	for _, fn := range slices.Concat(own, others) {
		fnParams := fn.Params
		if len(fnParams) > 0 && isReceiverParam(fn, fnParams[0]) {
			fnParams = fnParams[1:]
		}
		var params, args, callArgs []string
		if class.Kind == "application" {
			// The fun takes the application it is a func of, first.
			callArgs = append(callArgs, "this")
		}
		for _, p := range fnParams {
			if p.Context != nil {
				arg, err := contextArg(kc, fn, p.Context, class.Provides)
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
		if class.Kind == "activity" && fn.KtOverride == "onCreate" && fn.KtOverrideSuper != "" {
			return nil, ir.Decline("android", "#[kt.override(\"onCreate\", super=%s)] on %s: an activity's onCreate calls super first, then sets its self and runs its funcs, then sets its content", fn.KtOverrideSuper, fn.Name)
		}
		if class.Kind == "application" && fn.KtOverride == "onCreate" && fn.KtOverrideSuper != "" {
			return nil, ir.Decline("android", "#[kt.override(\"onCreate\", super=%s)] on %s: an application's onCreate calls super first, then runs its funcs, then starts the process", fn.KtOverrideSuper, fn.Name)
		}
		if err := ir.KtOverrideClassMethod(fn); err != nil {
			return nil, ir.Decline("android", "%s: %v", fn.Name, err)
		}
		o := byMethod[fn.KtOverride]
		if err := ir.KtOverrideConflict(fn, o.first); err != nil {
			return nil, ir.Decline("android", "%s: %v", fn.Name, err)
		}
		if o.first == nil {
			o.first = fn
			o.params, o.args, o.super = strings.Join(params, ", "), strings.Join(args, ", "), fn.KtOverrideSuper
			if fn.Return != nil {
				o.ret = kotlin.IRTypeToKt(kc.Ctx.Pkg, fn.Return)
			}
		} else if o.params != strings.Join(params, ", ") {
			return nil, ir.Decline("android", "#[kt.override(%q)] on %s takes (%s) where another func overriding it takes (%s): the host calls the method one way", fn.KtOverride, fn.Name, strings.Join(params, ", "), o.params)
		}
		call := fn.Name + "(" + strings.Join(callArgs, ", ") + ")"
		if onState[fn] {
			call = "state." + call
		}
		o.calls = append(o.calls, call)
	}
	return methods, nil
}

// contextArg is what a host method hands fn for ctx: `this` where the class
// provides it with its self var, the raising default for the activity where
// it does not, and a decline for any other context.
func contextArg(kc *kotlin.KtIRContext, fn *ir.Func, ctx *ir.Context, provides []*ir.Context) (string, error) {
	if providesContext(kc.Ctx.Pkg, provides, ctx) {
		return "this", nil
	}
	if isNoHost(kc.Ctx.Pkg, ctx.Default) {
		return kc.EvalExpr(ctx.Default), nil
	}
	return "", ir.Decline("android", "#[kt.override(%q)] on %s reads context %s, which its class does not provide: the host calls the method outside the content, under no provider the content wrote; keep the value in state the override reads", fn.KtOverride, fn.Name, ctx.Name)
}

// providesContext reports whether ctx is among the contexts a class provides.
func providesContext(pkg *ir.Package, provides []*ir.Context, ctx *ir.Context) bool {
	return slices.ContainsFunc(provides, func(p *ir.Context) bool { return ir.Of(pkg, p) == ir.Of(pkg, ctx) })
}

// readsNoHost reports whether a method of classes hands a func the activity
// context's default (contextArg): a func reading android.host in a class
// that does not provide it -- a service's. The read is in the class, not the
// program, so SnglProcess declares noHost for it.
func readsNoHost(pkg *ir.Package, classes []hostClass) bool {
	for _, hc := range classes {
		for _, fn := range hc.Overrides {
			for _, p := range fn.Params {
				if p.Context != nil && !providesContext(pkg, hc.Decl.Provides, p.Context) && isNoHost(pkg, p.Context.Default) {
					return true
				}
			}
		}
	}
	return false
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

// hostCapture is the local a composable holds the Context it is composed
// under in, where what it draws reads the activity (composedKC).
const hostCapture = "__host"

// ambientHostFunc finds the activity a Context is in.
const ambientHostFunc = "_snglHost"

// isActivitySelf reports whether v is the `this` of an activity class.
func isActivitySelf(v *ir.Var) bool {
	return v != nil && v.SelfOf != nil && v.SelfOf.Kind == "activity"
}

// readsActivity reports whether anything under roots reads the activity: the
// self var of an activity class, which its provider hands what it hosts, or
// the activity context's default (noHost), which a reader under no provider
// is left with. Each by its declaration -- the var a #[kt.self] bound, the
// host value the context's default names.
func readsActivity(pkg *ir.Package, roots ...any) bool {
	found := false
	for _, r := range roots {
		_ = ir.Walk(r, func(n ir.Node) error {
			if id, ok := n.(*ir.Ident); ok {
				if v, ok := id.Sym.In(pkg).(*ir.Var); ok && (isActivitySelf(v) || ir.IsHostValue(v) && v.Foreign.Scheme == "kotlin" && v.Foreign.Name == noHostNative) {
					found = true
					return ir.SkipAll
				}
			}
			return nil
		})
	}
	return found
}

// composedKC is kc for what a composable draws, where that reads the
// activity: a view, a handler and an effect are written inside a composable,
// which captures the Context it is composed under (writeHostCaptureKt), and
// each read finds the activity in it where the read runs (ambientHostFunc).
// So what the window shows reads the activity it is shown in -- the one
// Android made, a Robolectric test's own, one of two alive -- whether a
// provider handed it the class's self var or none did, and an @unmount reads
// it while the composition is disposed, after the class's onDestroy has
// cleared the state's self. A func the composable calls takes the value as
// its context parameter, as it takes any provider's.
func composedKC(kc *kotlin.KtIRContext, selves []*ir.Var) *kotlin.KtIRContext {
	ambient := func(t string) string {
		return fmt.Sprintf("%s<%s>(%s)", ambientHostFunc, kc.Name(t), hostCapture)
	}
	rewrites := maps.Clone(kc.IdentRewrites)
	if rewrites == nil {
		rewrites = map[string]string{}
	}
	for _, v := range selves {
		if isActivitySelf(v) {
			rewrites[v.Name] = ambient(kotlin.IRTypeToKt(kc.Ctx.Pkg, v.Type))
		}
	}
	return kc.Rewriting(rewrites, map[string]string{noHostNative: ambient(ktComponentActivity)})
}

// unhostedKC is kc for what runs where the process starts -- a root effect,
// a var's initializer -- which is before any activity is made and under
// none, whichever provider it was written beneath: an activity's self var is
// read as the activity context's default, which raises naming the context.
func unhostedKC(kc *kotlin.KtIRContext, selves []*ir.Var) *kotlin.KtIRContext {
	rewrites := maps.Clone(kc.IdentRewrites)
	if rewrites == nil {
		rewrites = map[string]string{}
	}
	for _, v := range selves {
		if !isActivitySelf(v) {
			continue
		}
		rewrites[v.Name] = noHostNative
		if t := kotlin.IRTypeToKt(kc.Ctx.Pkg, v.Type); t != ktComponentActivity {
			rewrites[v.Name] = "(" + noHostNative + " as " + kc.Name(t) + ")"
		}
	}
	return kc.Rewriting(rewrites, nil)
}

// componentReadsActivity is readsActivity for a component composed on its
// own: its body, its funcs and its vars' initializers, all written inside
// its composable.
func componentReadsActivity(pkg *ir.Package, cc *codegen.ComponentCtx) bool {
	roots := []any{cc.Body}
	for _, fn := range cc.Funcs {
		roots = append(roots, fn)
	}
	for _, fn := range cc.Computeds {
		roots = append(roots, fn)
	}
	for _, v := range cc.Vars {
		if v.Init != nil {
			roots = append(roots, v.Init)
		}
	}
	return readsActivity(pkg, roots...)
}

// writeHostCaptureKt declares hostCapture at the top of a composable.
func writeHostCaptureKt(b *strings.Builder, kc *kotlin.KtIRContext) {
	fmt.Fprintf(b, "    val %s = %s.current\n", hostCapture, kc.Name(ktLocalContext))
}

// writeAmbientHostKt declares ambientHostFunc: the activity context is in,
// itself or what it wraps -- a dialog's content is composed under a wrapper
// of its activity -- as the type the reader's context has, raising as the
// context's default does where none is.
func writeAmbientHostKt(b *strings.Builder, kc *kotlin.KtIRContext) {
	ctx := kc.Name("android.content.Context")
	fmt.Fprintf(b, `inline fun <reified T> %s(context: %s): T {
    var c: %s? = context
    while (c != null) {
        if (c is T) return c
        c = (c as? %s)?.baseContext
    }
    throw IllegalStateException(%q)
}

`, ambientHostFunc, ctx, ctx, kc.Name("android.content.ContextWrapper"), noHostMessage)
}
