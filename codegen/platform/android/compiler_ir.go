package android

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/ir"
)

// Config controls code generation. Field names match the SNGL option names
// in android.sngl (camelCase → PascalCase via
// codegen.ApplyOptions).
type Config struct {
	// Source-declared options (android.sngl).
	Package        string // Kotlin package name (default: DefaultPackage)
	AppName        string // display name override; empty falls back to stdlib Name
	Main           bool   // emit the project scaffold, not sources alone
	Gradle         *bool  // use Gradle (nil = choose; see UseGradle)
	Jvm            *bool  // build with the JVM kotlinc and d8 (nil = choose; see jvmTools)
	Icon           string // path to icon file (SVG or PNG); empty falls back to stdlib Icon
	IconMonochrome string // SVG drawn for the themed icon; empty tints the icon's foreground
	Color          string // theme/icon background color as hex (#RRGGBB)
	ProjectDir     string // project root directory (for resolving relative icon paths)
	TestRunner     string // "robolectric" (default) or "device"

	// Toolchain selection (see internal/androidtc). Toolchain picks a whole
	// known-good combo by name; the remaining knobs override individual
	// versions within it (an unlisted mix is unvalidated — you're on your own).
	Toolchain     string // combo name, e.g. "stable" (default) or "next"
	Sdk           int    // override compileSdk / targetSdk (0 = combo default)
	MinSdk        int    // override minSdk (0 = default 26)
	GradleVersion string // override Gradle distribution version

	// What the manifest says of the activity showing the program, each
	// written only where it is set.
	SupportsPictureInPicture bool   // android:supportsPictureInPicture
	ConfigChanges            string // android:configChanges, as the manifest joins them
	LaunchMode               string // android:launchMode
	Cleartext                bool   // android:usesCleartextTraffic on the application

	// Set by the build for `sngl build`/`run` and `sngl test`.
	Executable bool
	Test       bool

	// The artifact's props.
	Name        string
	Description string
	Version     string

	// Lang globals (lib/language/go/golang.sngl).
	GoVersion string // Go toolchain version for generated go.mod (default: "1.23")

	// Internal — set by Generate(), not from source.
	GoLib bool // a golib module is in the project to bind, for a `go:` import's bridge
	// Nav is set when the program renders a sngl:ui/nav stack, which is a
	// NavHost and wants navigation-compose and kotlinx.serialization.
	Nav bool
	// bridge is what the program's `go:` imports put into golib.aar and
	// MainScreen.kt (gobridge.go); nil without one. A golib needs gomobile,
	// and so Gradle.
	bridge *goBridge
	// GRPC is set when the program calls a gRPC method, which SnglGrpc
	// carries over OkHttp.
	GRPC bool
	// accent is Color as the program wrote it, before withDefaults fills in
	// the launcher's default: the theme's primary where it is set, and the
	// device's own colors where it is not.
	accent string
	// theme is the app's `theme` option as its member is named: "light",
	// "dark", or "system" (or "", unset), which follows the device.
	theme string
	// settings is whether the program keeps settings, which SnglProcess
	// then opens.
	settings bool
	// secret is whether the program keeps a secret, which SnglProcess then
	// opens on the AndroidKeyStore.
	secret bool
	// sql is whether the program runs a sngl:sql statement, which
	// SnglProcess hands SnglSql the context to find its databases with.
	sql bool
	// assets is whether the program reads pictures out of the app's assets,
	// which SnglProcess hands SnglAssets the context to read them with.
	assets bool
	// goBound are the go: packages gomobile binds beside golib
	// (boundGoPackages), under goBindPrefix when there are any.
	goBound []string
	// activities are the manifest's activities: the app's activity component
	// (#[android.component(activity)]), which MainScreen.kt declares, with
	// its filters, or the launcher Go writes for a device test that reaches
	// none; nil where the build has neither.
	activities []ManifestActivity
	// application is the class of the program's own Application component,
	// which MainScreen.kt declares and the manifest names; "" where the
	// build reaches none.
	application string
	// deviceAgent says the build is a test the on-device agent runs, whose
	// activity starts the agent before it sets its content.
	deviceAgent bool
	// i18n is whether the build writes the i18n runtime, which SnglProcess
	// then loads; a sources-only build leaves it to the host.
	i18n      bool
	defaulted bool
}

// DefaultPackage is the package, namespace and applicationId of an app that
// names none: test.sngl.<app>, from the output's name, or test.sngl.app.
func DefaultPackage(name string) string {
	var seg strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			seg.WriteRune(r)
		}
	}
	id := seg.String()
	if id == "" || id[0] >= '0' && id[0] <= '9' || kotlinHardKeywords[id] {
		id = "app" + id
	}
	return "test.sngl." + id
}

var kotlinHardKeywords = map[string]bool{
	"as": true, "break": true, "class": true, "continue": true, "do": true,
	"else": true, "false": true, "for": true, "fun": true, "if": true,
	"in": true, "interface": true, "is": true, "null": true, "object": true,
	"package": true, "return": true, "super": true, "this": true,
	"throw": true, "true": true, "try": true, "typealias": true,
	"typeof": true, "val": true, "var": true, "when": true, "while": true,
}

func (c Config) withDefaults() Config {
	if !c.defaulted {
		c.accent, c.defaulted = c.Color, true
	}
	if c.Package == "" {
		c.Package = DefaultPackage(c.Name)
	}
	if c.Color == "" {
		c.Color = "#6750A4"
	}
	if c.AppName == "" {
		c.AppName = c.Name
	}
	if c.GoVersion == "" {
		c.GoVersion = "1.23"
	}
	if c.TestRunner == "" {
		c.TestRunner = "robolectric"
	}
	return c
}

// UseGradle reports whether the build goes through Gradle. The gradle option
// decides where it is set. Unset, a generated project is a Gradle one, which
// is what Android Studio opens, and a build or run is gradle-free, which
// needs no JVM; a test still uses Gradle, since the gradle-free build runs no
// Robolectric.
func (c Config) UseGradle() bool {
	if c.Gradle != nil {
		return *c.Gradle
	}
	return !c.Executable || c.Test
}

// jvmTools reports whether a gradle-free build runs the JVM kotlinc and d8
// rather than the native ones, and who asked where that is worth saying. The
// jvm option decides where it is set, as gradle does in UseGradle: true is
// the JVM tools, and false the native ones though a library or the
// environment asks otherwise -- the app's author overriding both, who can
// only be refused by a host with no native build (fetchNative). Unset, the
// build chooses: the JVM tools where SNGL_ANDROID_TOOLS=jvm says so or a
// library the program reaches does (libs, as readProjectTools reads them).
// asked is empty where the native tools are kept and where the environment
// had already said it.
func (c Config) jvmTools(libs []string) (jvm bool, asked string) {
	switch {
	case c.Jvm != nil && !*c.Jvm:
		return false, ""
	case !useNative():
		return true, ""
	case c.Jvm != nil:
		return true, "the target's jvm option"
	case len(libs) > 0:
		asked = libs[0]
		if n := len(libs) - 1; n > 0 {
			asked += fmt.Sprintf(" and %d more", n)
		}
		return true, asked
	}
	return false, ""
}

// defaultMinSdk is the minSdk used when the option is unset. It is an app-level
// choice, not a toolchain-compatibility constraint, so it lives outside the
// combo matrix.
const defaultMinSdk = 26

// composeMinSdk is the lowest API level Compose runs on, and so the lowest
// minSdk the gradle-free build accepts.
const composeMinSdk = 21

// combo resolves the toolchain combo for this config: the named combo (or the
// default), with per-field overrides applied. An unknown Toolchain name falls
// back to the default.
func (c Config) combo() androidtc.Combo {
	tc, ok := androidtc.ByName(c.Toolchain)
	if !ok {
		tc = androidtc.Default()
	}
	if c.Sdk > 0 {
		tc.CompileSdk = c.Sdk
	}
	if c.GradleVersion != "" {
		tc.Gradle = c.GradleVersion
	}
	return tc
}

// minSdk returns the configured minSdk, or the default.
func (c Config) minSdk() int {
	if c.MinSdk > 0 {
		return c.MinSdk
	}
	return defaultMinSdk
}

// comboFromOpts resolves the toolchain combo from raw build options. Used by
// the launcher paths, which receive *ir.StructLit rather than a Config.
func comboFromOpts(opts *ir.StructLit) androidtc.Combo {
	var cfg Config
	_ = codegen.ApplyOptions(&cfg, opts)
	return cfg.combo()
}

func exportName(s string) string {
	if s == "" {
		return s
	}
	runes := []rune(s)
	runes[0] = unicode.ToUpper(runes[0])
	return string(runes)
}

func pkgToPath(pkg string) string {
	return strings.ReplaceAll(pkg, ".", "/")
}

// CompileIR generates a Kotlin source file from IR using CodegenCtx.
func CompileIR(ctx *codegen.CodegenCtx, cfg Config) ([]byte, error) {
	src, err := compileIR(ctx, cfg)
	return src.bytes(), err
}

func compileIR(ctx *codegen.CodegenCtx, cfg Config) (ktSource, error) {
	cfg = cfg.withDefaults()
	pageTypeMethods(ctx, cfg)
	info := analyzeIR(ctx)
	src, _ := emitIR(info, ctx, cfg, false)
	return src, ctx.Err()
}

// CompileTestIR is the test-runner variant of CompileIR. It emits the
// same Compose source plus a hoisted `MainScreenState` class that
// owns every reactive var as `var x by mutableStateOf(...)`. The
// composable becomes `MainScreen(state: MainScreenState = remember
// { MainScreenState() })`; in-tree references to those vars route
// through `state.<name>`. Tests construct a state instance directly
// (`val state = MainScreenState(); composeTestRule.setContent
// { MainScreen(state) }`) and assert / mutate from outside the
// composition.
func CompileTestIR(ctx *codegen.CodegenCtx, cfg Config) ([]byte, error) {
	src, _, err := compileTestIR(ctx, cfg)
	return src.bytes(), err
}

// compileTestIR also returns what MainScreen spells each state member as --
// `state.<name>` -- so the test lowerer reaches the same members through the
// instance a test holds.
func compileTestIR(ctx *codegen.CodegenCtx, cfg Config) (ktSource, map[string]string, error) {
	cfg = cfg.withDefaults()
	pageTypeMethods(ctx, cfg)
	info := analyzeIR(ctx)
	src, members := emitIR(info, ctx, cfg, true)
	return src, members, ctx.Err()
}

// ktSource is a Kotlin file before a FileEmitter assembles it: its package,
// the imports its body requires, and the body.
type ktSource struct {
	pkg     string
	imports []string
	body    string
	// activities are the manifest's entries for the activities the body
	// declares, nil for none.
	activities []ManifestActivity
	// application is the class of the application component the body
	// declares, "" for none.
	application string
	color       bool
}

// write emits src as the file name in sink.
func (src ktSource) write(sink codegen.Sink, name string, lang codegen.LangTranslator, opts codegen.FileOptions) error {
	opts.Name, opts.PackageName = name, src.pkg
	e := lang.NewFileEmitter(sink, opts)
	for _, imp := range src.imports {
		e.RequireImport(imp)
	}
	if _, err := io.WriteString(e, src.body); err != nil {
		e.Close()
		return err
	}
	return e.Close()
}

// bytes is src assembled, with no generated-by header.
func (src ktSource) bytes() []byte {
	const name = "MainScreen.kt"
	mem := codegen.NewMemSink()
	if err := src.write(mem, name, &kotlin.Translator{}, codegen.FileOptions{}); err != nil {
		return nil
	}
	return mem.Files()[name]
}

// irAnalysis is the IR-based replacement for analysisResult.
type irAndroidAnalysis struct {
	*codegen.CommonAnalysis
	binds     []irAndroidBind
	computeds []irAndroidComputed
	// selves are the #[kt.self] vars: each the `this` of a class the host
	// makes, which the state holds while one is alive rather than as Compose
	// state (selfMemberKt).
	selves []*ir.Var
	// application is the self var of the program's own Application, in
	// neither binds nor selves: the class holds no state, so nothing on the
	// process's state names it. secondApplication is a second one, which the
	// build declines (hostClasses).
	application, secondApplication *ir.Var
	// shared names the binds a composable other than MainScreen reads. Those
	// are declared at file level rather than remembered in MainScreen: a
	// component built at run time is a composable of its own, and a local of
	// MainScreen's is nothing it can name.
	shared map[string]bool
}

type irAndroidBind struct {
	name   string
	ktType string
	init   string  // pre-computed literal init (used for simple values)
	initEx ir.Expr // raw IR when init is anything but a scalar literal
	isList bool
	// sealed says the type is a sealed class, an enum carrying payloads,
	// whose initializer is one variant: inferred from it, the state could
	// hold that variant and no other.
	sealed    bool
	untracked bool
}

// stateTypeArg returns an explicit type argument ("<String?>") for
// mutableStateOf when Kotlin would infer the wrong type from the initializer:
// a nullable var, whatever it starts as, and a `null` initializer. The bind's
// ktType already carries the nullable form (option[T] → "T?").
func stateTypeArg(bind irAndroidBind, initVal string) string {
	// An option var starts from whatever its initializer is, which may be a
	// value: Kotlin infers the state's type from it, and a later write of null
	// does not compile. `datepicker(value=d)` keeps such a cell.
	if strings.HasSuffix(bind.ktType, "?") || bind.sealed {
		return "<" + bind.ktType + ">"
	}
	// A lambda's parameter types are not inferred from the cell it starts.
	if strings.Contains(bind.ktType, "->") {
		return "<" + bind.ktType + ">"
	}
	if strings.TrimSpace(initVal) == "null" {
		t := bind.ktType
		if t == "" {
			t = "Any?"
		}
		if !strings.HasSuffix(t, "?") {
			t += "?"
		}
		return "<" + t + ">"
	}
	return ""
}

// listStateInitKt renders the right-hand side of a list-typed state
// declaration: a SnapshotStateList built from the var's initializer.
func listStateInitKt(kc *kotlin.KtIRContext, bind irAndroidBind, initVal string) string {
	listOf := func() string {
		if bind.untracked {
			return "mutableListOf"
		}
		return kc.Name(ktMutableStateListOf)
	}
	if ll, ok := bind.initEx.(*ir.ListLit); ok && len(ll.Elems) == 0 {
		return listOf() + "<" + listElementTypeKt(bind.ktType) + ">()"
	}
	elems := initVal
	if strings.HasPrefix(elems, "listOf(") && strings.HasSuffix(elems, ")") {
		elems = elems[len("listOf(") : len(elems)-1]
	} else if bind.initEx != nil && strings.TrimSpace(initVal) != "" {
		if bind.untracked {
			return initVal + ".toMutableList()"
		}
		return initVal + "." + kc.Name(ktToMutableStateList) + "()"
	}
	if elems == "" {
		return listOf() + "<" + listElementTypeKt(bind.ktType) + ">()"
	}
	return listOf() + "(" + elems + ")"
}

// A plain local would start again at each recomposition, and derivedStateOf
// keep its first answer over a var that is no state.
const (
	untrackedCellKt = "SnglUntracked"
	untrackedReadKt = "SnglUntrackedRead"
	untrackedKtDecl = `class ` + untrackedCellKt + `<T>(private var v: T) {
    operator fun getValue(owner: Any?, property: kotlin.reflect.KProperty<*>): T = v
    operator fun setValue(owner: Any?, property: kotlin.reflect.KProperty<*>, value: T) { v = value }
}

class ` + untrackedReadKt + `<T>(private val read: () -> T) {
    operator fun getValue(owner: Any?, property: kotlin.reflect.KProperty<*>): T = read()
}

`
)

func composesUntracked(ctx *codegen.CodegenCtx) bool {
	for _, cc := range ctx.NonRootComponents() {
		if slices.ContainsFunc(cc.Vars, func(v *ir.Var) bool { return v.Untracked }) ||
			slices.ContainsFunc(cc.Computeds, func(fn *ir.Func) bool { return readsUntracked(ctx.Pkg, fn) }) {
			return true
		}
	}
	return false
}

func readsUntracked(pkg *ir.Package, fn *ir.Func) bool {
	return ir.ReadsUntracked(pkg, &ir.Call{Func: ir.RefTo(fn)})
}

func untrackedTypeKt(bind irAndroidBind) string {
	if bind.isList {
		return "MutableList<" + listElementTypeKt(bind.ktType) + ">"
	}
	return bind.ktType
}

func untrackedInitKt(kc *kotlin.KtIRContext, bind irAndroidBind, initVal string) string {
	if bind.isList {
		return listStateInitKt(kc, bind, initVal)
	}
	return initVal
}

// computedCalcKt renders the whole `derivedStateOf(...)` call for a computed,
// using the supplied context (which controls state-var prefixing). `indent` is
// the leading whitespace of the declaration line, so a multi-line body closes
// its brace under the declaration.
//
// A body that is a single `return expr` renders as a lambda holding that
// expression. Anything else is a statement sequence, and a lambda cannot hold
// one that returns: `return` inside the non-inline `derivedStateOf` lambda is
// not a Kotlin expression-value but a non-local return, which is a compile
// error. An anonymous function is the shape that both takes statements and
// keeps `return` local, so a body with a local var, an `if`, a `for` or an
// early return emits as `derivedStateOf(fun(): T { ... })`.
func computedCalcKt(comp irAndroidComputed, cfg Config, kc *kotlin.KtIRContext, indent string) string {
	derived := untrackedReadKt + "<" + comp.ktType + ">"
	if comp.fn == nil || !readsUntracked(kc.Ctx.Pkg, comp.fn) {
		derived = kc.Name(ktDerivedStateOf)
	}
	// Only a computed the gomobile module actually emits is called through it;
	// a component's computed is rendered here from Compose state, because that
	// module has no Model for its body to read component state through.
	if comp.fn == nil || len(comp.fn.Block) == 0 {
		return derived + " { " + ktComputedZero(kc.Ctx.Pkg, comp) + " }"
	}
	if len(comp.fn.Block) == 1 {
		if ret, ok := comp.fn.Block[0].(*ir.Return); ok && ret.Value != nil {
			if v := kc.EvalExpr(ret.Value); v != "" {
				return derived + " { " + v + " }"
			}
		}
	}
	retType := comp.ktType
	if retType == "" {
		retType = "Any"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s(fun(): %s {\n", derived, retType)
	for _, stmt := range comp.fn.Block {
		for _, line := range kc.EvalStmt(stmt) {
			fmt.Fprintf(&b, "%s    %s\n", indent, line)
		}
	}
	fmt.Fprintf(&b, "%s})", indent)
	return b.String()
}

// computedGetterKt declares a computed as a property whose getter runs the
// body, for the state class a test reads it through.
func computedGetterKt(comp irAndroidComputed, kc *kotlin.KtIRContext, indent string) string {
	retType := comp.ktType
	if retType == "" {
		retType = "Any"
	}
	head := fmt.Sprintf("%sval %s: %s get()", indent, comp.name, retType)
	if comp.fn == nil || len(comp.fn.Block) == 0 {
		return head + " = " + ktComputedZero(kc.Ctx.Pkg, comp) + "\n"
	}
	if len(comp.fn.Block) == 1 {
		if ret, ok := comp.fn.Block[0].(*ir.Return); ok && ret.Value != nil {
			if v := kc.EvalExpr(ret.Value); v != "" {
				return head + " = " + v + "\n"
			}
		}
	}
	var b strings.Builder
	b.WriteString(head + " {\n")
	for _, stmt := range comp.fn.Block {
		for _, line := range kc.EvalStmt(stmt) {
			fmt.Fprintf(&b, "%s    %s\n", indent, line)
		}
	}
	fmt.Fprintf(&b, "%s}\n", indent)
	return b.String()
}

// ktComputedZero is the value for a computed with no body to evaluate — typed
// from its return type, because `derivedStateOf { "" }` on an Int computed is
// a Kotlin type error rather than a wrong number.
func ktComputedZero(pkg *ir.Package, comp irAndroidComputed) string {
	if comp.fn != nil {
		return kotlin.KtZeroFor(pkg, comp.fn.Return)
	}
	return `""`
}

type irAndroidComputed struct {
	name   string
	ktType string
	fn     *ir.Func
}

// bindForVar describes one reactive var as Compose state. Shared by the main
// component's binds and by a surviving component's own vars, which are the
// same declaration reached through a different scope.
func bindForVar(pkg *ir.Package, v *ir.Var) irAndroidBind {
	bind := bindFor(pkg, v.Name, v.Type, v.Init)
	bind.untracked = v.Untracked
	return bind
}

// bindFor is bindForVar for a binding with no declaration behind it --
// a document's route parameters, which the slot population declares and the
// request fills.
func bindFor(pkg *ir.Package, name string, typ *ir.Type, init ir.Expr) irAndroidBind {
	ktType := kotlin.IRTypeToKt(pkg, typ)
	initVal := irBindInitKt(pkg, typ, init)
	isList := typ != nil && typ.Kind == ir.TypeList
	// Judged on the node, not on the text IRLiteralToKt returned: a composite
	// whose fields all failed to emit still looks emitted.
	var initEx ir.Expr
	if _, isLit := init.(*ir.Literal); init != nil && !isLit {
		initEx = init
	}
	// An empty map arrives as `mapOf()` either way and Kotlin infers
	// Map<Nothing, Nothing> from both spellings -- see #176.
	if isList && (initVal == `""` || initVal == "emptyList()") {
		initVal = ""
	}
	return irAndroidBind{
		name:   name,
		ktType: ktType,
		init:   initVal,
		initEx: initEx,
		isList: isList,
		sealed: ir.PayloadEnum(pkg, typ) != nil,
	}
}

// componentOwnedFuncs is the set of funcs declared by a component that
// survived inlining. Each is emitted as a local fun of that component's
// composable rather than beside it: it reads the component's state, and on
// Compose that state is a `remember`ed local, so a top-level fun would name
// what nothing declared.
func componentOwnedFuncs(ctx *codegen.CodegenCtx) map[*ir.Func]bool {
	owned := map[*ir.Func]bool{}
	for _, cc := range ctx.NonRootComponents() {
		for _, fn := range cc.Funcs {
			owned[fn] = true
		}
	}
	return owned
}

func analyzeIR(ctx *codegen.CodegenCtx) *irAndroidAnalysis {
	info := &irAndroidAnalysis{
		CommonAnalysis: ctx.Analysis,
	}

	var applications []*ir.Var
	for _, ov := range ctx.ModelState() {
		if ov.IsConst() {
			continue
		}
		if v := ov.Var(); v != nil && v.SelfOf != nil {
			if v.SelfOf.Kind == "application" {
				applications = append(applications, v)
			} else {
				info.selves = append(info.selves, v)
			}
			continue
		}
		bind := bindFor(ctx.Pkg, ov.Name(), ov.Type(), ov.Init())
		bind.untracked = ov.Var() != nil && ov.Var().Untracked
		info.binds = append(info.binds, bind)
	}
	info.application, info.secondApplication = appApplication(applications)
	info.shared = sharedPageState(ctx)

	// A surviving component's own funcs are declared inside its composable,
	// where its state is, so they are not the main composable's to hoist.
	owned := componentOwnedFuncs(ctx)

	allFuncs := ctx.AllFuncs()
	for _, f := range allFuncs {
		if codegen.IsComputed(f) && !owned[f] {
			info.computeds = append(info.computeds, irAndroidComputed{
				name:   f.Name,
				ktType: irFuncReturnKt(ctx.Pkg, f),
				fn:     f,
			})
		}
	}

	return info
}

func emitIR(info *irAndroidAnalysis, ctx *codegen.CodegenCtx, cfg Config, testMode bool) (ktSource, map[string]string) {
	exprCtx := ctx.ScopedExprCtx()
	kc := kotlin.NewIRContext(exprCtx)
	kc.Package = cfg.Package
	nav, err := collectAndroidNav(ctx)
	if err != nil {
		ctx.Fail(err)
	}
	if cfg.bridge != nil {
		if err := cfg.bridge.declineParamWrites(); err != nil {
			ctx.Fail(err)
		}
	}
	// The package body is the view, one per activity, and the Screen in each
	// is its window: a harness that isolated a component has none, and draws
	// that component's body in its place. Each activity's own body around its
	// window is its class's to compose.
	var activityDecls []*ir.HostClass
	for _, v := range info.selves {
		if isActivitySelf(v) {
			activityDecls = append(activityDecls, v.SelfOf)
		}
	}
	views, beside, err := buildViews(ctx, activityDecls)
	if err != nil {
		ctx.Fail(err)
		views = []activityView{{Screen: mainScreen}}
	}
	// An activity's composable is named as no component's is: kotlinc would
	// refuse the two as conflicting overloads.
	for _, v := range views {
		if v.Class == nil {
			continue
		}
		for _, comp := range ctx.NonRootComponents() {
			if exportName(comp.Component.Name) == v.Screen {
				ctx.Fail(ir.Decline("android", "activity %s and %s both make the composable %s; rename one", v.Class.Component, comp.Component.Name, v.Screen))
			}
		}
	}
	viewStacks := make([][]*navStackK, len(views))
	var allStacks []*navStackK
	for i, v := range views {
		viewStacks[i] = nav.stacksIn(v.View)
		allStacks = append(allStacks, viewStacks[i]...)
	}

	// Collect the non-computed user funcs we'll emit as
	// MainScreenState members in test mode. Need this list in two
	// places: (1) to register `name → state.name` rewrites so call
	// sites in the composable route through `state`, and (2) to
	// actually emit them inside the class body below.
	// A component's own funcs, which belong inside the composable rather than
	// beside it -- see the emission below.
	mainOwnFuncs := map[*ir.Func]bool{}
	if main := ctx.RootDecl(); main != nil {
		for _, fn := range main.Funcs {
			mainOwnFuncs[fn] = true
		}
	}
	// And the package's own funcs that reach package state. MainScreen holds
	// that state as `remember`ed locals -- ctx.ModelState() is what it
	// declares -- so a func reading one has to be declared inside it; beside
	// it, `log__inst0 = log__inst0 + "!"` names something no file-scope
	// declaration binds.
	// A func of a component composed on its own stays in that composable,
	// beside the component's state, and reaches the page's as the
	// composable does: through the file.
	stateReaching := codegen.PackageStateFuncs(ctx.Pkg)
	composedOwn := componentOwnedFuncs(ctx)
	for fn := range stateReaching {
		if composedOwn[fn] {
			delete(stateReaching, fn)
			continue
		}
		mainOwnFuncs[fn] = true
	}
	// Two sets, not one: a func belongs inside exactly one composable, and the
	// main one emits only its own. Merging them put every component's func in
	// MainScreen as well as in the composable that owns its state.
	componentOwnFuncs := componentOwnedFuncs(ctx)
	for fn := range mainOwnFuncs {
		componentOwnFuncs[fn] = true
	}

	// The reactive state the class holds: a func reaching one of these is what
	// the class's scope is for.
	stateNames := map[string]struct{}{}
	for _, bind := range info.binds {
		stateNames[bind.name] = struct{}{}
	}
	for _, comp := range info.computeds {
		stateNames[comp.name] = struct{}{}
	}
	for _, v := range info.selves {
		stateNames[v.Name] = struct{}{}
	}
	scoped := stateScopedFuncs(ctx, stateNames, stateReaching)
	// An application's funcs read no state (the checker refuses it) and take
	// the application, so they are file-level funs whatever the component.
	if app := info.application; app != nil {
		for fn := range scoped {
			if fn.AST != nil && slices.Contains(app.SelfOf.Own, fn.AST) {
				delete(scoped, fn)
			}
		}
	}

	var stateFuncs []*ir.Func
	{
		composed := componentOwnedFuncs(ctx)
		allFuncs := ctx.AllFuncs()
		for _, fn := range allFuncs {
			if fn.IsTest || codegen.IsComputed(fn) {
				continue
			}
			// A func of a component composed on its own is a local fun of
			// that composable, beside the state it reads; on the class it
			// named state the class does not hold.
			if composed[fn] && !mainOwnFuncs[fn] {
				continue
			}
			// A method on a struct or an enum is an extension function and
			// belongs nowhere near the state class -- it is called on a value
			// of that type. A *component's* func has a receiver too (the
			// component it was written in), and that one is exactly what the
			// class holds: its state is the class's fields. Excluding both
			// left a component's func emitted by nobody in test mode, which
			// is what `press__inst0` was.
			if fn.OnType() {
				continue
			}
			if !scoped[fn] {
				continue
			}
			stateFuncs = append(stateFuncs, fn)
		}
	}
	stateMembers := make(map[*ir.Func]bool, len(stateFuncs))
	for _, fn := range stateFuncs {
		stateMembers[fn] = true
	}
	// What the state's members read of a stack the state keeps, ahead of
	// MainScreen and the class writing it.
	inState := slices.Clone(stateFuncs)
	for _, comp := range info.computeds {
		inState = append(inState, comp.fn)
	}
	markEntriesInState(ctx.Pkg, allStacks, inState)
	// The activity reaches the process's state and nothing else, so a func
	// a host method runs that is a composable's own -- its component is
	// under an `if` or a `for` -- would be written and never called.
	// One reading no state at all is a file-level fun, which the class calls
	// as it is.
	composedFuncs := componentOwnedFuncs(ctx)
	var overrides []*ir.Func
	for _, fn := range ctx.AllFuncs() {
		if fn.KtOverride == "" || fn.IsTest {
			continue
		}
		if composedFuncs[fn] && !stateMembers[fn] {
			ctx.Fail(ir.Decline("android", "#[kt.override(%q)] on %s: its component is rendered conditionally or repeated, and the host reaches only a component that is always there; render it unconditionally and decide inside it", fn.KtOverride, fn.Name))
			continue
		}
		overrides = append(overrides, fn)
	}
	// Ahead of the classes: an activity's body is written with them
	// (activityBodyKt), in its onCreate, where the process's state is.
	var testRewrites map[string]string
	{
		// Route every reactive var through the hoisted state object
		// so handler bodies, computed expressions, and view-tree
		// reads all produce `state.<name>` references.
		rewrites := map[string]string{}
		for _, bind := range info.binds {
			rewrites[bind.name] = "state." + bind.name
		}
		// Computeds are hoisted onto MainScreenState in test mode (so the test
		// accessor can read `c.<name>`), hence view sites read `state.<name>`.
		for _, comp := range info.computeds {
			rewrites[comp.name] = "state." + comp.name
		}
		for _, v := range info.selves {
			rewrites[v.Name] = "state." + v.Name
		}
		// Component-level user funcs live on MainScreenState too —
		// callers in the composable invoke them via `state.<name>()`.
		for _, fn := range stateFuncs {
			rewrites[fn.Name] = "state." + fn.Name
		}
		kc.IdentRewrites = rewrites
		kc.StateVars = map[ir.Symbol]bool{}
		for _, ov := range ctx.ModelState() {
			kc.StateVars[ov.Sym] = true
		}
		testRewrites = maps.Clone(rewrites)
	}

	// A class component is one instance for the process, which the host
	// makes, so one composed on its own -- under an `if` or a `for` -- is one
	// per showing that no host makes.
	for _, cc := range ctx.NonRootComponents() {
		if hc := cc.Component.HostClass; hc != nil {
			ctx.Fail(ir.Decline("android", "component %s is the host class %s, one instance for the process, and it is rendered conditionally or repeated; render it unconditionally and decide inside it", hc.Component, hc.Name))
		}
	}
	classes, err := hostClasses(info.selves, info.application, info.secondApplication, overrides, stateMembers, cfg, kc, ctx, views)
	if err != nil {
		ctx.Fail(err)
	}

	// What is composed reads the activity as the one it is shown in, and
	// what runs where the process starts as none at all (composedKC,
	// unhostedKC). Each is a context of its own only where the program reads
	// the activity there, so a program reading none is written as it was.
	// Root effects are what is beside every activity and those at the top
	// of each one's view.
	rootEffects := rootEffectNodes(ctx, beside)
	for _, v := range views {
		rootEffects = append(rootEffects, rootEffectNodes(ctx, v.View)...)
	}
	hostCaptured := make([]bool, len(views))
	screenKCs := make([]*kotlin.KtIRContext, len(views))
	ambientHost := false
	for i, v := range views {
		var composed []any
		for _, s := range v.View {
			if n, ok := s.(*ir.NodeInst); !ok || !slices.Contains(rootEffects, n) {
				composed = append(composed, s)
			}
		}
		hostCaptured[i] = readsActivity(ctx.Pkg, composed...)
		screenKCs[i] = kc
		if hostCaptured[i] {
			screenKCs[i] = composedKC(kc, info.selves)
		}
		ambientHost = ambientHost || hostCaptured[i]
	}
	for _, comp := range ctx.NonRootComponents() {
		ambientHost = ambientHost || componentReadsActivity(ctx.Pkg, comp)
	}
	var unhosted []any
	for _, bind := range info.binds {
		if bind.initEx != nil {
			unhosted = append(unhosted, bind.initEx)
		}
	}
	if !testMode {
		for _, n := range rootEffects {
			unhosted = append(unhosted, n)
		}
	}
	startsUnhosted := slices.ContainsFunc(info.selves, isActivitySelf) && readsActivity(ctx.Pkg, unhosted...)

	// Pass 1: what the program declares, ahead of every import, so a Compose
	// name the file imports is aliased around it rather than capturing it.
	reserveDeclared(kc, ctx.Pkg)
	// Conditional imports derived from IR analysis (no code scanning needed).
	if info.NeedsToast {
		kc.RequireImport("android.widget.Toast")
	}
	// i18n import is registered dynamically by kc.RequireImport during
	// body rendering whenever an I18n.* call is emitted.

	// Pass 2: render body. kc.RequireImport fires for any i18n calls.
	var body strings.Builder

	// A multi-base unit is a data class of per-base magnitudes, the same
	// shape Go gives it. A single-base one is a plain number and declares
	// nothing.
	body.WriteString(kotlin.EmitUnitDataClasses(info.Units))

	declaredStructs := map[string]struct{}{}
	for _, sd := range info.Structs {
		if sd.Builtin == ir.BuiltinColor {
			continue
		}
		declaredStructs[exportName(sd.Name)] = struct{}{}
		// A struct a page's params reach travels in its route.
		if nav.serializable[sd] {
			body.WriteString("@Serializable\n")
		}
		// A data class needs a field, and a struct with none -- `struct
		// Empty {}`, the empty `meta` a nav record carries -- is still a value
		// that compares equal to every other of its type.
		if len(sd.Fields) == 0 {
			name := exportName(sd.Name)
			fmt.Fprintf(&body, "class %s {\n    override fun equals(other: Any?) = other is %s\n    override fun hashCode() = 0\n    override fun toString() = \"%s()\"\n}\n\n", name, name, name)
			continue
		}
		fmt.Fprintf(&body, "data class %s(\n", exportName(sd.Name))
		for i, f := range sd.Fields {
			ft := f.Type
			if ft != nil && ft.Kind == ir.TypeFunc && ft.Sig != nil && info.AsyncFields[sd.Name+"."+f.Name] {
				async, sig := *ft, *ft.Sig
				sig.Color = ir.ColorAsync
				async.Sig = &sig
				ft = &async
			}
			ktType := kotlin.IRTypeToKt(ctx.Pkg, ft)
			def := " = " + kotlin.KtFieldZero(ctx.Pkg, f.Type)
			if f.Default != nil {
				// A literal default is emitted as written, and so is a struct
				// literal of them -- `fill color = color{a=0}` is the one
				// Style writes, and a transparent fill is not the type's
				// zero. Anything else is an expression a data class header
				// cannot hold — `false` is a constant declaration whose own
				// initializer is `0 != 0` — so the field takes the type's
				// Kotlin zero.
				lit := kotlin.KtFieldZero(ctx.Pkg, f.Type)
				switch d := f.Default.(type) {
				case *ir.Literal:
					if s := kotlin.IRLiteralToKt(ctx.Pkg, f.Default); s != "" {
						lit = s
					}
				case *ir.StructLit:
					if s := literalStructLit(ctx.Pkg, d); s != "" {
						lit = s
					}
				}
				def = " = " + lit
			}
			comma := ","
			if i == len(sd.Fields)-1 {
				comma = ""
			}
			fmt.Fprintf(&body, "    var %s: %s%s%s\n", kotlin.SafeIdent(f.Name), ktType, def, comma)
		}
		body.WriteString(")\n\n")
	}

	// Color is SNGL's; ComposeColor is the aliased framework import.
	//
	// declaredStructs is keyed by *emitted* name, because that is where the
	// collision is: SNGL's own struct is `color`, so a switch over the source
	// spelling matched nothing and the class was emitted twice.
	hasCanvas := packageHasCanvas(ctx.Canvases)
	colorRuntime := false
	if hasCanvas || namesColor(info.Structs) || programNamesColor(ctx.Pkg) {
		if _, ok := declaredStructs["Color"]; !ok {
			colorRuntime = true
			fmt.Fprintf(&body, "typealias Color = %s.Color\n\n", colorPackage(cfg))
		}
	}

	// The objects a `go:` import is reached through (gobridge/SnglGo.kt),
	// imported by name, so Kotlin spells a Go call as Go does.
	if cfg.bridge != nil {
		cfg.bridge.importInto(kc, cfg.Package)
	}

	// Canvas2D stdlib struct (Style). Stdlib-only structs
	// aren't carried on pkg.Structs, so materialize them here (analogous to
	// canvasutil for the Go platforms) whenever the program contains a canvas.
	if hasCanvas {
		body.WriteString(canvasKotlinDecls(kc, declaredStructs))
	}

	// ErrorEvent is emitted when any error-handling construct is present
	// (see bubbletea comment). The stdlib struct is not flowed through
	// user output, so materialize it here.
	if ctx.Pkg.UsesErrorHandling {
		body.WriteString("data class ErrorEvent(val message: String = \"\", val kind: String = \"\")\n\n")
		body.WriteString("class SnglRaise(val event: ErrorEvent) : RuntimeException(event.message)\n\n")
	}

	// string(float) is a helper rather than a method call: Kotlin's own
	// Double.toString writes a fraction a whole number does not have.
	body.WriteString(kotlin.FloatStringDecl)
	body.WriteString("\n")
	body.WriteString(kotlin.SplitDecl)
	body.WriteString("\n")

	if composesUntracked(ctx) {
		body.WriteString(untrackedKtDecl)
	}

	// Struct-merge helpers for opaque spreads (flatten_struct_spread lowering).
	if mf := kotlin.EmitMergeFuncs(ctx.Pkg, ctx.Pkg.MergeStructs, ctx.Pkg.MergeSets); mf != "" {
		body.WriteString(mf)
	}

	declaredEnums := map[string]bool{}
	for _, ed := range info.Enums {
		// Two inline enums written alike are one class (kotlin.EnumName).
		name := kotlin.EnumName(ed)
		if declaredEnums[name] {
			continue
		}
		declaredEnums[name] = true
		body.WriteString(kotlin.EnumDecl(ctx.Pkg, ed))
		body.WriteString("\n")
	}

	for _, c := range ctx.Pkg.Consts {
		if c.Init == nil {
			continue
		}
		fmt.Fprintf(&body, "val %s: %s = %s\n\n", c.Name, kotlin.IRTypeToKt(ctx.Pkg, c.Type), kc.EvalExpr(c.Init))
	}

	nav.emitNavDecls(&body, kc)
	if testMode && len(ir.IndexedRefIDs(ctx.Pkg)) > 0 {
		fmt.Fprintf(&body, "val %s = %s<String>(%q)\n\n", kotlin.CopySemanticsKey, kc.Name(ktSemanticsKey), kotlin.CopySemanticsKey)
	}
	var present map[string]bool
	if testMode {
		var keyed map[string]bool
		present, keyed = codegen.NullTestedRefs(ctx.Pkg)
		instances := keyedInstanceIDs(ctx.Pkg)
		for id := range keyed {
			if instances[id] {
				present[id] = true
			}
		}
	}
	if len(present) > 0 {
		fmt.Fprintf(&body, "val %s = %s<Any, String>()\n\n", kotlin.PresentRegistry, kc.Name("androidx.compose.runtime.mutableStateMapOf"))
	}
	var reads []codegen.InstanceRead
	if testMode {
		reads = codegen.InstanceReads(ctx.Pkg)
	}
	if len(reads) > 0 {
		fmt.Fprintf(&body, "val %s = mutableMapOf<String, Map<String, (List<Any?>) -> Any?>>()\n\n", kotlin.InstanceRegistry)
	}

	// The page's state: a MainScreenState class with the binds as `var x by
	// mutableStateOf(...)`. The composable takes one as a parameter -- the
	// process's in an app, so it outlives every activity, and a test's own in a
	// test, which holds it for assertions and writes from outside the
	// composition.
	{
		// A composable other than MainScreen that reads the page's state is
		// handed no `state`, so the file holds the one the test made, which
		// each new one replaces. Its reads spell `state.x` as MainScreen's do.
		shared := len(info.shared) > 0
		if shared {
			body.WriteString("lateinit var state: MainScreenState\n\n")
		}
		// A test's is made where the test mounts it, from what the test set up
		// ahead of that: each property it set starts from what it set.
		if testMode {
			body.WriteString("@Suppress(\"UNCHECKED_CAST\")\nprivate fun <T> __snglPre(pre: Map<String, Any?>, key: String, init: () -> T): T =\n    if (key in pre) pre[key] as T else init()\n\n")
			body.WriteString("class MainScreenState(__pre: Map<String, Any?> = emptyMap()) {\n")
		} else {
			body.WriteString("class MainScreenState {\n")
		}
		if shared {
			body.WriteString("    init { state = this }\n")
		}
		if len(present) > 0 {
			fmt.Fprintf(&body, "    init { %s.clear() }\n", kotlin.PresentRegistry)
		}
		if len(reads) > 0 {
			fmt.Fprintf(&body, "    init { %s.clear() }\n", kotlin.InstanceRegistry)
		}
		// Init expressions inside the class body resolve sibling state vars
		// via implicit `this`, NOT the `state` parameter (which doesn't exist
		// here). Use a rewrite-free context so e.g. `__ctx_locale__inst1 =
		// __ctx_locale` rather than `state.__ctx_locale`, requiring its
		// imports of the file all the same.
		classKC := kc.Unrewritten()
		// An initializer runs where the state is made, before any activity.
		initKC := classKC
		if startsUnhosted {
			initKC = unhostedKC(classKC, info.selves)
		}
		for _, bind := range info.binds {
			initVal := bind.init
			if bind.initEx != nil {
				initVal = initKC.EvalExpr(bind.initEx)
			}
			switch {
			case bind.untracked && testMode:
				fmt.Fprintf(&body, "    var %s: %s = __snglPre(__pre, %q) { %s }\n", bind.name, untrackedTypeKt(bind), bind.name, untrackedInitKt(kc, bind, initVal))
			case bind.untracked:
				fmt.Fprintf(&body, "    var %s: %s = %s\n", bind.name, untrackedTypeKt(bind), untrackedInitKt(kc, bind, initVal))
			case bind.isList && testMode:
				elem := listElementTypeKt(bind.ktType)
				fmt.Fprintf(&body, "    val %s = if (%q in __pre) (__pre[%q] as List<%s>).%s() else %s\n", bind.name, bind.name, bind.name, elem, kc.Name(ktToMutableStateList), listStateInitKt(kc, bind, initVal))
			case bind.isList:
				fmt.Fprintf(&body, "    val %s = %s\n", bind.name, listStateInitKt(kc, bind, initVal))
			case testMode:
				stateDelegate(kc)
				fmt.Fprintf(&body, "    var %s by %s%s(__snglPre(__pre, %q) { %s })\n", bind.name, kc.Name(ktMutableStateOf), stateTypeArg(bind, initVal), bind.name, initVal)
			default:
				stateDelegate(kc)
				fmt.Fprintf(&body, "    var %s by %s%s(%s)\n", bind.name, kc.Name(ktMutableStateOf), stateTypeArg(bind, initVal), initVal)
			}
		}
		for _, v := range info.selves {
			body.WriteString(selfMemberKt(kc, v))
		}
		// Getters, not derivedStateOf: one read outside any composition and
		// then invalidated leaves Compose never idle, so waitForIdle hangs.
		for _, comp := range info.computeds {
			body.WriteString(computedGetterKt(comp, classKC, "    "))
		}
		// Component-level user funcs become members of the state
		// class so their bodies resolve reactive vars via implicit
		// `this` rather than the out-of-scope `state` parameter
		// they'd see as top-level functions. Use a fresh context
		// with no IdentRewrites: inside the class, `__ctx_locale`
		// resolves via implicit `this`, not `state.__ctx_locale`.
		if len(stateFuncs) > 0 {
			memberKC := kc.Unrewritten()
			for _, fn := range stateFuncs {
				emitIRKtMemberFunc(&body, fn, memberKC)
			}
		}
		emitNavStateMembers(ctx.Pkg, &body, allStacks, classKC)
		body.WriteString("}\n\n")
	}
	// The effects above the window bracket the application, which is the
	// process: they mount when it starts rather than with an activity's
	// composition, and a test, which starts no process, mounts none.
	var mounts strings.Builder
	rc := &irComposeContext{kc: kc, ctx: ctx, buf: &mounts, indent: 2}
	if startsUnhosted {
		rc.kc = unhostedKC(kc, info.selves)
	}
	// A test starts no process of its own, and a device runner's activity
	// that starts this one makes the state and mounts nothing.
	if !testMode {
		for _, n := range rootEffects {
			rc.renderRootEffect(n)
		}
	}
	writeProcessKt(&body, kc, cfg, mounts.String(), startsUnhosted || readsNoHost(kc.Ctx.Pkg, classes))
	var activities []ManifestActivity
	application := ""
	if len(classes) > 0 {
		if err := writeHostClassesKt(&body, kc, classes); err != nil {
			ctx.Fail(err)
		}
	}
	if app := applicationOf(classes); app != nil {
		application = app.Decl.Name
	}
	for i := range classes {
		if classes[i].Decl.Kind != "activity" {
			continue
		}
		a, err := manifestActivity(classes[i].Decl, cfg)
		if err != nil {
			ctx.Fail(err)
		}
		activities = append(activities, a)
	}
	// The agent's launcher, which Go writes, says what the app says of it.
	// An activity component whose class is named like it says what its mark
	// does (manifestActivity), so this is the one Go writes, not a name.
	if len(activities) == 0 && cfg.Main && cfg.deviceAgent {
		writeAgentLauncherKt(&body, kc, cfg.Package)
		a := goLauncher(agentLauncher)
		a.SupportsPictureInPicture = cfg.SupportsPictureInPicture
		a.ConfigChanges = cfg.ConfigChanges
		a.LaunchMode = cfg.LaunchMode
		activities = append(activities, a)
	}

	if ambientHost {
		writeAmbientHostKt(&body, kc)
	}

	// One composable per activity's view, the launcher's MainScreen. Each
	// holds at most one window (SoleScreen) and finishes its activity when
	// the program closes it (closeWithWindow).
	screens := make([]*codegen.Screen, len(views))
	var launcherScreen *codegen.Screen
	for i, v := range views {
		if i > 0 {
			body.WriteString("\n")
		}
		screens[i] = emitScreenComposable(&body, v, screenComposable{
			info: info, ctx: ctx, kc: kc, screenKC: screenKCs[i], cfg: cfg, testMode: testMode,
			nav: nav, stacks: viewStacks[i], present: present, reads: reads,
			rootEffects: rootEffects, hostCaptured: hostCaptured[i],
		})
		if v.Screen == mainScreen {
			launcherScreen = screens[i]
		}
	}

	// User component composables, each handed the window its body holds, or
	// the launcher's.
	for _, comp := range ctx.NonRootComponents() {
		screen := launcherScreen
		for _, s := range screens {
			if s != nil && s.Owner == comp.Component {
				screen = s
			}
		}
		emitIRComponentComposable(&body, comp, ctx, kc, cfg, cfg.combo(), screen, nav, present, reads)
	}

	// User functions. In test mode the state class holds them,
	// with one exception: a method on a struct or an enum is an extension
	// function either way -- the class is the component's state and a method
	// on a value of a user type has nothing to do with it. Skipped in both
	// places, `Calc.pending` was declared by nobody while every call site
	// spelled it.
	allFuncs := ctx.AllFuncs()
	for _, fn := range allFuncs {
		if fn.IsTest || codegen.IsComputed(fn) {
			continue
		}
		if stateMembers[fn] {
			continue
		}
		// A method on a user type is called as one -- `state.pending()` --
		// so it is an extension function, and the receiver passNoImplicitRecv
		// put in front of the parameters is Kotlin's own `this`. A
		// component's own func is not that: it is called by bare name from
		// the composable, and the component is no Kotlin type to extend.
		if fn.OnType() {
			emitIRKtMethod(&body, fn, kc)
			continue
		}
		// A component's func reads and writes the component's state, and
		// on Compose that state is a `remember`ed local of the composable.
		// So it is a local fun of the composable too; emitted at top level
		// it named a `state` nothing had declared.
		//
		// One that touches no such state is not that, and putting it there
		// anyway is not free: a method on a user type is an extension
		// function at top level, so `Calc.pending` calling the pure
		// `format` found it only inside the composable, or as
		// `state.format` in test mode.
		if componentOwnFuncs[fn] && scoped[fn] {
			continue
		}
		if app := info.application; app != nil && fn.AST != nil && slices.Contains(app.SelfOf.Own, fn.AST) {
			// The class hands each func the application it is, as `this`.
			applied := *fn
			applied.Params = append([]*ir.Param{{Name: app.Name, Type: app.Type}}, fn.Params...)
			emitIRKtFunc(&body, &applied, kc)
			continue
		}
		emitIRKtFunc(&body, fn, kc)
	}

	// An intent call is read once every body is emitted, the emitter having
	// noted the calls it wrote.
	if err := checkIntents(ctx.Pkg, classes, cfg); err != nil {
		ctx.Fail(err)
	}

	// The imports were collected during pass 1 and dynamically during pass 2;
	// the FileEmitter puts them and the package clause above the body.
	return ktSource{
		pkg:         cfg.Package,
		imports:     kc.Imports(),
		body:        kotlin.PruneLibraryDataClasses(body.String(), ctx.Pkg),
		activities:  activities,
		application: application,
		color:       colorRuntime,
	}, testRewrites
}

// screenComposable is what emitScreenComposable writes an activity's
// composable with besides its view.
type screenComposable struct {
	info         *irAndroidAnalysis
	ctx          *codegen.CodegenCtx
	kc, screenKC *kotlin.KtIRContext
	cfg          Config
	testMode     bool
	nav          *androidNav
	stacks       []*navStackK
	present      map[string]bool
	reads        []codegen.InstanceRead
	rootEffects  []*ir.NodeInst
	hostCaptured bool
}

// emitScreenComposable writes the composable v draws, named v.Screen, taking
// the process's state (a test's own, in a test), and answers the window it
// draws, nil for none. A test ends with the composition it mounted, which is
// MainScreen's, so only MainScreen calls the teardown.
func emitScreenComposable(body *strings.Builder, v activityView, sc screenComposable) *codegen.Screen {
	kc, ctx := sc.kc, sc.ctx
	fmt.Fprintf(body, "@OptIn(%s::class)\n", kc.Name(ktExperimentalMaterial3Api))
	fmt.Fprintf(body, "@%s\n", kc.Name(ktComposable))
	if sc.testMode {
		fmt.Fprintf(body, "fun %s(state: MainScreenState = %s { MainScreenState() }) {\n", v.Screen, kc.Name(ktRemember))
	} else {
		// Started where it was not -- a host's own Application that does not
		// start it -- by the first screen drawn, which is a no-op past the
		// first.
		fmt.Fprintf(body, "fun %s(state: MainScreenState = SnglProcess.started(%s.current)) {\n", v.Screen, kc.Name(ktLocalContext))
	}

	if sc.info.NeedsToast {
		fmt.Fprintf(body, "    val context = %s.current\n", kc.Name(ktLocalContext))
	}
	if sc.hostCaptured {
		writeHostCaptureKt(body, kc)
	}

	// The stacks come before the computeds and funcs that go to a page or read
	// one's current: Kotlin declares a local where it is written, and a local
	// fun naming a controller declared below it does not compile.
	emitNavState(ctx.Pkg, body, sc.stacks, kc, true)

	// A test is an application, which ends with the composition the test
	// mounted. Remembered first, so it is forgotten last: every @unmount and
	// timer below has gone when Teardown releases what lives as long as the
	// application. An app's application is the process, which the system
	// ends without notice, so nothing there calls it.
	if td := ctx.Pkg.Teardown; sc.testMode && td != nil && v.Screen == mainScreen {
		fmt.Fprintf(body, "    %s(Unit) {\n", kc.Name(ktDisposableEffect))
		body.WriteString("        onDispose {\n")
		for _, line := range kc.EvalStmt(&ir.CallStmt{Call: &ir.Call{Type: ir.TypVoid, Func: ir.RefTo(td)}}) {
			fmt.Fprintf(body, "            %s\n", line)
		}
		body.WriteString("        }\n")
		body.WriteString("    }\n\n")
	}

	// Visual tree
	cc := &irComposeContext{
		nav:     sc.nav,
		present: sc.present,
		reads:   sc.reads,
		kc:      sc.screenKC,
		ctx:     ctx,
		buf:     body,
		indent:  1,
		combo:   sc.cfg.combo(),
		// This one renders the window's own content. A sub-component's
		// composable never does, so the cutout padding belongs here alone.
		atRoot: true,
		icon:   launcherIcon(sc.cfg),
	}

	screen, err := codegen.SoleScreen(ctx.Pkg, v.View, intrinsicNS+"Screen", "android", screenPos)
	if err != nil {
		ctx.Fail(err)
	}
	cc.screen = screen
	if !sc.testMode {
		cc.closeWithWindow()
	}
	switch {
	case screen == nil && ctx.Harness() != nil:
		cc.renderContent(v.View)
	case screen == nil:
		// No window, which only a package that is not a program has: nothing
		// is on screen.
	default:
		for _, s := range v.View {
			if n, ok := s.(*ir.NodeInst); ok && slices.Contains(sc.rootEffects, n) {
				continue
			}
			cc.renderStmt(s)
		}
	}
	if ctx.Pkg.UsesConfirm {
		body.WriteString("    SnglConfirm.Dialog()\n")
	}

	body.WriteString("}\n")
	return screen
}

func emitIRComponentComposable(b *strings.Builder, cc *codegen.ComponentCtx, ctx *codegen.CodegenCtx, kc *kotlin.KtIRContext, cfg Config, combo androidtc.Combo, screen *codegen.Screen, nav *androidNav, present map[string]bool, reads []codegen.InstanceRead) {
	fmt.Fprintf(b, "\n@%s\n", kc.Name(ktComposable))
	held := slices.DeleteFunc(slices.Clone(cc.Props), func(p *ir.Prop) bool { return !ctx.Pkg.HeldProps[p.Sym] })
	if len(held) > 0 {
		b.WriteString("@Suppress(\"NAME_SHADOWING\")\n")
	}
	var params []string
	for _, p := range cc.Props {
		ktType := kotlin.IRTypeToKt(ctx.Pkg, p.Type)
		def := ""
		if p.Default != nil {
			if _, ok := p.Default.(*ir.Literal); ok {
				def = " = " + kotlin.IRLiteralToKt(ctx.Pkg, p.Default)
			} else if ir.IsConst(p.Default) && !namesParam(ctx.Pkg, p.Default) {
				// A bodyless declaration's call site omits a defaulted prop and
				// leaves its default to the body, which is this composable.
				def = " = " + kc.EvalExpr(p.Default)
			}
		}
		params = append(params, p.Name+": "+ktType+def)
	}
	scoped := map[*ir.SlotDecl]string{}
	for d, r := range slotReceivers(ctx.Pkg, cc.Body) {
		if r != "" {
			scoped[d] = kc.Name(r)
		}
	}
	params = append(params, slotParams(ctx.Pkg, cc.Component, kc.Name(ktComposable), scoped)...)
	params = append(params, eventParams(ctx.Pkg, cc.Component)...)
	for _, p := range held {
		params = append(params, liveParam(p.Name)+": (() -> "+kotlin.IRTypeToKt(ctx.Pkg, p.Type)+")? = null")
	}
	own := readsOf(reads, cc.Component)
	if len(own) > 0 {
		params = append(params, kotlin.InstanceKeyParam+`: String = ""`)
	}
	if takesTestTag(cc.Component) {
		params = append(params, testTagParam+`: String = ""`)
	}
	fmt.Fprintf(b, "fun %s(%s) {\n", exportName(cc.Component.Name), strings.Join(params, ", "))
	emitHeldProps(b, held, kc)
	emitCapturedProps(b, ctx.Pkg, cc, held, kc)

	// Its signature is written outside it, and what it holds inside, where
	// a read of the activity is of the one it is composed in (composedKC).
	compKC := kc
	if componentReadsActivity(ctx.Pkg, cc) {
		compKC = composedKC(kc, nil)
		writeHostCaptureKt(b, kc)
	}
	compKC = compKC.ForComponent(cc.Component)
	for _, p := range cc.Props {
		compKC = compKC.WithLocal(p.Name)
	}

	// The component's own state, computeds and funcs, declared inside the
	// composable. An instance of a component is a place in the composition,
	// and `remember` is what gives that place a cell of its own -- so two
	// rows of a list, or two frames of a recursion, hold two counters. Emitted
	// beside the composable instead, every one of these named a binding
	// nothing had declared.
	decls := 0
	declare := func(v *ir.Var) {
		if v.IsConst {
			return
		}
		bind := bindForVar(ctx.Pkg, v)
		initVal := bind.init
		if bind.initEx != nil {
			initVal = compKC.EvalExpr(bind.initEx)
		}
		if bind.untracked {
			fmt.Fprintf(b, "    var %s by %s<%[3]s<%[4]s>> { %[3]s<%[4]s>(%[5]s) }\n", bind.name, kc.Name(ktRemember), untrackedCellKt, untrackedTypeKt(bind), untrackedInitKt(kc, bind, initVal))
		} else if bind.isList {
			fmt.Fprintf(b, "    val %s = %s { %s }\n", bind.name, kc.Name(ktRemember), listStateInitKt(kc, bind, initVal))
		} else {
			stateDelegate(kc)
			fmt.Fprintf(b, "    var %s by %s { %s%s(%s) }\n", bind.name, kc.Name(ktRemember), kc.Name(ktMutableStateOf), stateTypeArg(bind, initVal), initVal)
		}
		decls++
	}
	// Kotlin has a local function declared before what calls it.
	var calling []*ir.Var
	for _, v := range cc.Vars {
		if namesFunc(ctx.Pkg, v.Init, cc.Funcs) {
			calling = append(calling, v)
			continue
		}
		declare(v)
	}
	// Before the computeds and funcs, which may read a stack, as MainScreen's.
	emitNavState(ctx.Pkg, b, nav.stacksIn(cc.Body), compKC, false)
	for _, fn := range cc.Computeds {
		comp := irAndroidComputed{name: fn.Name, ktType: irFuncReturnKt(ctx.Pkg, fn), fn: fn}
		stateDelegate(kc)
		calc := computedCalcKt(comp, cfg, compKC, "    ")
		if !readsUntracked(ctx.Pkg, fn) {
			keys := ""
			if props := propsRead(ctx.Pkg, cc, fn); len(props) > 0 {
				keys = "(" + strings.Join(props, ", ") + ")"
			}
			calc = kc.Name(ktRemember) + keys + " { " + calc + " }"
		}
		fmt.Fprintf(b, "    val %s by %s\n", comp.name, calc)
		decls++
	}
	for _, fn := range calleesFirst(ctx.Pkg, cc.Funcs) {
		if fn.IsTest || codegen.IsComputed(fn) {
			continue
		}
		var local strings.Builder
		emitIRKtFunc(&local, fn, compKC)
		for line := range strings.SplitSeq(strings.TrimRight(local.String(), "\n"), "\n") {
			if line == "" {
				b.WriteString("\n")
				continue
			}
			fmt.Fprintf(b, "    %s\n", line)
		}
		decls++
	}
	for _, v := range calling {
		declare(v)
	}
	if decls > 0 {
		b.WriteString("\n")
	}
	emitPropReports(b, cc, ctx.Pkg.PropReports, kc)
	emitInstanceRegistration(b, own, cc, kc)

	vc := &irComposeContext{
		nav:     nav,
		present: present,
		reads:   reads,
		kc:      compKC,
		ctx:     ctx,
		buf:     b,
		indent:  1,
		combo:   combo,
		// The window, where it is under a reactive `if` and so in a
		// composable of its own.
		screen:        screen,
		rootTagged:    takesTestTag(cc.Component),
		slotReceivers: scoped,
	}

	for _, s := range cc.Body {
		vc.renderStmt(s)
	}

	b.WriteString("}\n")
}

// namesFunc reports whether init calls one of funcs or holds it as a value.
func namesFunc(pkg *ir.Package, init ir.Expr, funcs []*ir.Func) bool {
	found := false
	_ = ir.Walk(init, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Call:
			found = found || slices.Contains(funcs, x.Func.In(pkg))
		case *ir.Ident:
			fn, ok := x.Sym.In(pkg).(*ir.Func)
			found = found || ok && slices.Contains(funcs, fn)
		}
		return nil
	})
	return found
}

// emitCapturedProps shadows each prop a var's lambda reads with one kept
// current: the lambda is remembered with the first composition's parameter.
func emitCapturedProps(b *strings.Builder, pkg *ir.Package, cc *codegen.ComponentCtx, held []*ir.Prop, kc *kotlin.KtIRContext) {
	read := map[string]bool{}
	for _, v := range cc.Vars {
		_ = ir.Walk(v.Init, func(n ir.Node) error {
			l, ok := n.(*ir.Lambda)
			if !ok || l.Func == nil {
				return nil
			}
			_ = ir.Walk(l.Func.Block, func(n ir.Node) error {
				if id, ok := n.(*ir.Ident); ok {
					if p, ok := id.Sym.In(pkg).(*ir.Param); ok && !p.Event && !slices.Contains(l.Func.Params, p) {
						read[id.Name] = true
					}
				}
				return nil
			})
			return ir.SkipDir
		})
	}
	for _, p := range cc.Props {
		if read[p.Name] && !slices.Contains(held, p) {
			stateDelegate(kc)
			fmt.Fprintf(b, "    val %s by %s(%[1]s)\n", p.Name, kc.Name(ktRT+"rememberUpdatedState"))
		}
	}
}

// liveParam names the parameter a call site hands a held prop's live value by.
func liveParam(prop string) string { return "__live_" + prop }

// The fallback is for a copy whose place its caller has removed.
func emitHeldProps(b *strings.Builder, held []*ir.Prop, kc *kotlin.KtIRContext) {
	for _, p := range held {
		stateDelegate(kc)
		live := liveParam(p.Name)
		fmt.Fprintf(b, "    val %s by %s { if (%s == null) %[1]s else runCatching(%[3]s).getOrDefault(%[1]s) }\n", p.Name, kc.Name(ktDerivedStateOf), live)
	}
}

// readsOf is each distinct member reads reads or calls through an instance of
// comp.
func readsOf(reads []codegen.InstanceRead, comp *ir.Component) []codegen.InstanceRead {
	var out []codegen.InstanceRead
	seen := map[string]bool{}
	for _, r := range reads {
		if r.Comp != comp || seen[r.Member] {
			continue
		}
		seen[r.Member] = true
		out = append(out, r)
	}
	return out
}

// emitInstanceRegistration has a composable whose members a test reads
// register a closure for each in kotlin.InstanceRegistry while it is
// composed, under the entry its call site hands it: its state is the
// composable's own, which nothing outside the composition can name.
func emitInstanceRegistration(b *strings.Builder, reads []codegen.InstanceRead, cc *codegen.ComponentCtx, kc *kotlin.KtIRContext) {
	if len(reads) == 0 {
		return
	}
	key := kotlin.InstanceKeyParam
	// The entry is removed only while it is this composition's: a copy a
	// keyed loop moved registers under the name another copy is leaving,
	// whose dispose may run after it.
	keys := []string{key}
	for _, r := range reads {
		var props []string
		switch {
		case r.Func != nil:
			props = propsRead(kc.Ctx.Pkg, cc, r.Func)
		case r.Var == nil:
			props = []string{r.Member}
		}
		for _, p := range props {
			if !slices.Contains(keys, p) {
				keys = append(keys, p)
			}
		}
	}
	fmt.Fprintf(b, "    %s(%s) {\n", kc.Name(ktDisposableEffect), strings.Join(keys, ", "))
	fmt.Fprintf(b, "        val __entry = mapOf<String, (List<Any?>) -> Any?>(\n")
	for _, r := range reads {
		// A computed is a derived value the composable remembers, read by
		// name rather than called.
		if r.Func != nil && codegen.IsComputed(r.Func) {
			fmt.Fprintf(b, "            %q to { _ -> %s },\n", r.Member, r.Func.Name)
			continue
		}
		if r.Func != nil {
			var args []string
			i := 0
			for _, p := range r.Func.Params {
				if p.Receiver {
					continue
				}
				args = append(args, fmt.Sprintf("a[%d] as %s", i, kotlin.IRTypeToKt(kc.Ctx.Pkg, p.Type)))
				i++
			}
			fmt.Fprintf(b, "            %q to { a -> %s(%s) },\n", r.Member, r.Func.Name, strings.Join(args, ", "))
			continue
		}
		name := r.Member
		if r.Var != nil {
			name = r.Var.Name
		}
		fmt.Fprintf(b, "            %q to { _ -> %s },\n", r.Member, name)
	}
	b.WriteString("        )\n")
	fmt.Fprintf(b, "        %s[%s] = __entry\n", kotlin.InstanceRegistry, key)
	fmt.Fprintf(b, "        onDispose { if (%s[%s] === __entry) %s.remove(%s) }\n    }\n\n", kotlin.InstanceRegistry, key, kotlin.InstanceRegistry, key)
}

// emitIRKtMemberFunc emits a user func as a method inside a class
// body (Android test mode: members of MainScreenState). The body is
// translated with `kc`'s scope; reads of class members resolve via
// implicit `this` because `kc.IdentRewrites` is intentionally not
// set on the caller-provided context here.
func emitIRKtMemberFunc(b *strings.Builder, fn *ir.Func, kc *kotlin.KtIRContext) {
	// passNoImplicitRecv's receiver param is the component the func was
	// written in, whose state is this class's fields -- so it is `this` here
	// as it is in the composable, and never something a call site passes.
	// Left in, the class declared `fun press__inst0(this: Any, k: Key)`.
	fnParams := fn.Params
	if len(fnParams) > 0 && isReceiverParam(fn, fnParams[0]) {
		fnParams = fnParams[1:]
	}
	params := make([]string, len(fnParams))
	for i, p := range fnParams {
		ktType := kotlin.IRTypeToKt(kc.Ctx.Pkg, p.Type)
		params[i] = kotlin.SafeIdent(p.Name) + ": " + ktType
	}
	paramStr := strings.Join(params, ", ")

	retType := ""
	if fn.Return != nil && fn.Return.Kind != ir.TypeVoid {
		retType = ": " + kotlin.IRTypeToKt(kc.Ctx.Pkg, fn.Return)
	}

	localKC := kc
	for _, p := range fnParams {
		localKC = localKC.WithLocal(p.Name)
	}
	for _, name := range codegen.BodyLocals(fn.Block) {
		localKC = localKC.WithLocal(name)
	}

	if len(fn.Block) == 1 {
		if ret, ok := fn.Block[0].(*ir.Return); ok && ret.Value != nil {
			body := localKC.EvalExpr(ret.Value)
			fmt.Fprintf(b, "    %sfun %s(%s)%s = %s\n", ktSuspend(fn), fn.Name, paramStr, retType, body)
			return
		}
	}

	if codegen.HasBody(fn) {
		fmt.Fprintf(b, "    %sfun %s(%s)%s {\n", ktSuspend(fn), fn.Name, paramStr, retType)
		for _, stmt := range fn.Block {
			for _, line := range localKC.EvalStmt(stmt) {
				fmt.Fprintf(b, "        %s\n", line)
			}
		}
		b.WriteString("    }\n")
	}
}

// ktSuspend is the modifier an async function is declared with: a call that
// waits is a call of a suspend function, made from another or from a
// coroutine the caller started.
func ktSuspend(fn *ir.Func) string {
	if fn.IsAsync {
		return "suspend "
	}
	return ""
}

// isReceiverParam reports whether p is fn's receiver, which the checker marks
// whatever the declaration called it.
func isReceiverParam(fn *ir.Func, p *ir.Param) bool {
	return fn.IsMethod() && p.Receiver
}

// emitIRKtMethod emits a method on a type as a Kotlin extension
// function. The explicit receiver parameter is dropped: the body already
// names it `this`, which is what an extension's receiver is called.
//
// Skipping every func with a receiver left `Calc.pending` undeclared while
// `state.pending()` was emitted at two call sites.
func emitIRKtMethod(b *strings.Builder, fn *ir.Func, kc *kotlin.KtIRContext) {
	recv := exportName(fn.RecvName())
	if len(fn.Params) > 0 && isReceiverParam(fn, fn.Params[0]) {
		recv = kotlin.IRTypeToKt(kc.Ctx.Pkg, fn.Params[0].Type)
	}
	fnCopy := *fn
	fnCopy.Name = recv + "." + fn.Name
	// Dropped here rather than left to emitIRKtFunc, which decides by asking
	// fn.Receiver -- and this copy is about to stop having one.
	localKC := kc
	if len(fnCopy.Params) > 0 && isReceiverParam(fn, fnCopy.Params[0]) {
		// The body names the receiver whatever the declaration called it
		// (`func Op.symbol(o Op)`), and an extension's receiver is `this`.
		localKC = localKC.WithReceiver(fnCopy.Params[0])
		fnCopy.Params = fnCopy.Params[1:]
	}
	fnCopy.Receiver = nil
	emitIRKtFunc(b, &fnCopy, localKC)
}

func emitIRKtFunc(b *strings.Builder, fn *ir.Func, kc *kotlin.KtIRContext) {
	// A declaration that *is* a Kotlin identifier is not emitted: every call
	// to it became a call to that identifier, so a declaration here would be
	// read by nobody -- and it is written as a stub over the zero value, which
	// reads exactly like a real implementation. The same rule JavaScript got
	// for `#[js.native]`.
	if fn.Foreign.Name != "" && !fn.Foreign.Marked {
		return
	}
	// passNoImplicitRecv puts the receiver in front of the parameters as
	// `this`, which is a Kotlin keyword and never what the call site passes:
	// an extension takes it as the receiver, and a component's func is called
	// by name from inside the composable that holds its state.
	fnParams := fn.Params
	if len(fnParams) > 0 && isReceiverParam(fn, fnParams[0]) {
		fnParams = fnParams[1:]
	}
	params := make([]string, len(fnParams))
	for i, p := range fnParams {
		ktType := kotlin.IRTypeToKt(kc.Ctx.Pkg, p.Type)
		params[i] = kotlin.SafeIdent(p.Name) + ": " + ktType
	}
	paramStr := strings.Join(params, ", ")

	retType := ""
	if fn.Return != nil && fn.Return.Kind != ir.TypeVoid {
		retType = ": " + kotlin.IRTypeToKt(kc.Ctx.Pkg, fn.Return)
	}

	localKC := kc
	for _, p := range fnParams {
		localKC = localKC.WithLocal(p.Name)
	}
	for _, name := range codegen.BodyLocals(fn.Block) {
		localKC = localKC.WithLocal(name)
	}

	// Expression body
	if len(fn.Block) == 1 {
		if ret, ok := fn.Block[0].(*ir.Return); ok && ret.Value != nil {
			body := localKC.EvalExpr(ret.Value)
			fmt.Fprintf(b, "\n%sfun %s(%s)%s = %s\n", ktSuspend(fn), fn.Name, paramStr, retType, body)
			return
		}
	}

	// Block body
	if codegen.HasBody(fn) {
		fmt.Fprintf(b, "\n%sfun %s(%s)%s {\n", ktSuspend(fn), fn.Name, paramStr, retType)
		for _, stmt := range fn.Block {
			for _, line := range localKC.EvalStmt(stmt) {
				fmt.Fprintf(b, "    %s\n", line)
			}
		}
		b.WriteString("}\n")
	}
}

// --- helpers ---

func irBindInitKt(pkg *ir.Package, typ *ir.Type, init ir.Expr) string {
	if init == nil {
		return ktZeroValue(pkg, typ)
	}
	return kotlin.IRLiteralToKt(pkg, init)
}

func irFuncReturnKt(pkg *ir.Package, f *ir.Func) string {
	if f.Return != nil {
		return kotlin.IRTypeToKt(pkg, f.Return)
	}
	if len(f.Block) == 1 {
		if ret, ok := f.Block[0].(*ir.Return); ok && ret.Value != nil {
			if t := ret.Value.ExprType(); t != nil {
				return kotlin.IRTypeToKt(pkg, t)
			}
		}
	}
	return "Any"
}

func ktZeroValue(pkg *ir.Package, t *ir.Type) string {
	if t == nil {
		return `""`
	}
	switch t.Kind {
	case ir.TypeInt:
		return "0"
	case ir.TypeFloat:
		return "0.0"
	case ir.TypeBool:
		return "false"
	case ir.TypeString:
		return `""`
	case ir.TypeList:
		return ""
	case ir.TypeEnum:
		// The language's zero, which for an enum is its first member. An empty
		// string is not one, and a constructor call carrying it did not
		// type-check.
		return kotlin.KtZeroFor(pkg, t)
	default:
		return `""`
	}
}

func listElementTypeKt(ktType string) string {
	if strings.HasPrefix(ktType, "List<") && strings.HasSuffix(ktType, ">") {
		return ktType[5 : len(ktType)-1]
	}
	return "Any"
}

// literalStructLit renders a struct literal whose every field is a literal as
// a Kotlin constructor call, or "" for anything else -- a data class header
// takes an expression naming nothing else this file declares, and only this
// shape is one.
func literalStructLit(pkg *ir.Package, n *ir.StructLit) string {
	name := ""
	switch {
	case ir.IsBuilder(n.Type):
		return "StringBuilder()"
	case n.Type != nil && ir.IsColorStruct(n.Type):
		name = "Color"
	case n.Def.In(pkg) != nil:
		name = exportName(n.Def.In(pkg).Name)
		// A struct another language declares -- a `go:` import's, which the
		// bridge writes as a data class in its own package -- is constructed
		// under the name its type is written with, as a literal in a body is
		// (KtIRContext.StructLit): bare, a field of one defaulted to a
		// `QueueEntry()` this file does not declare.
		if fd := n.Def.In(pkg); fd.Foreign.Name != "" && !fd.Foreign.Marked {
			name = fd.Foreign.Name
		}
	default:
		return ""
	}
	var args []string
	for _, f := range n.Fields {
		lit, ok := f.Value.(*ir.Literal)
		if !ok || f.Name == "" {
			return ""
		}
		v := kotlin.IRLiteralToKt(pkg, lit)
		if v == "" {
			return ""
		}
		args = append(args, f.Name+" = "+v)
	}
	return name + "(" + strings.Join(args, ", ") + ")"
}

// needsStateScope reports whether a func has to be a member of the hoisted
// state class rather than a top-level function.
//
// A component's own func does: its body names the component's vars. So does a
// func that reads or writes reactive state -- Reads/Writes are transitive, so
// a helper reaching one through another helper is included too.
//
// It is asked on both sides, because a func has to be in exactly one place and
// the two questions are the same one: whether a body owns a func decides where
// it goes, and being *listed* as a body's does not -- every package func is a
// window's by the time this runs.
//
// The body is walked rather than `fn.Reads`/`fn.Writes` asked: those are
// effect analysis's and are empty for a func the lowering synthesized, so
// `step__mark__inst0` -- which assigns the composable's `log__inst0` -- read
// as touching nothing and was emitted beside the composable.
//
// A walk of one body answers for that body and not for what it calls, so the
// transitive half is `reaches` -- codegen.PackageStateFuncs, which closes the
// same question over the call graph. A receiver used to stand in for it: a
// component's func carried one, so `step__inst0`, whose body names no state
// and only calls `step__mark__inst0`, was inside the composable for having a
// receiver rather than for reaching state. The inliner drops that receiver
// when it hoists the clone to the package, and Kotlin then had `step__inst0`
// at file scope calling a local `fun` of MainScreen.
//
// Everything else does not, and hoisting it anyway is not free: a method on a
// user type is an extension function at top level, so a `Calc.pending` calling
// the pure `format` found it only as `state.format`, against a `state` nothing
// in that scope declares.
// stateScopedFuncs is every func that has to be declared where the screen's
// state is in scope: one needsStateScope says reads it, and then, to a fixed
// point, one calling such a func -- which is spelled through the scope as
// `state.f(…)` in test mode and is a local fun of the composable otherwise,
// so a caller declared outside it names something nothing binds there. A
// method on a user type is an extension function at top level and reaches no
// state, so calling one confers nothing.
func stateScopedFuncs(ctx *codegen.CodegenCtx, state map[string]struct{}, reaches map[*ir.Func]bool) map[*ir.Func]bool {
	funcs := ctx.AllFuncs()
	scoped := map[*ir.Func]bool{}
	for _, fn := range funcs {
		if fn.OnType() {
			continue
		}
		if needsStateScope(ctx.Pkg, fn, state, reaches) {
			scoped[fn] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range funcs {
			if scoped[fn] || fn.OnType() {
				continue
			}
			_ = ir.WalkExprs(fn.Block, func(e ir.Expr) error {
				if c, ok := e.(*ir.Call); ok && scoped[c.Func.In(ctx.Pkg)] {
					scoped[fn] = true
				}
				return nil
			})
			if scoped[fn] {
				changed = true
			}
		}
	}
	return scoped
}

func needsStateScope(pkg *ir.Package, fn *ir.Func, state map[string]struct{}, reaches map[*ir.Func]bool) bool {
	if fn.OnComponent() || reaches[fn] {
		return true
	}
	// State is matched by name, so what fn binds itself is no read of it: a
	// parameter, a loop's variable or a local named like a var of the page --
	// `display(name string)` beside a page's `name` -- put a pure function
	// on the state class, where a composable built on its own called it
	// through a `state` it does not have.
	own := map[ir.Symbol]bool{}
	_ = ir.Walk(fn.Block, func(n ir.Node) error {
		if lv, ok := n.(*ir.LocalVar); ok && lv.Sym != nil {
			own[lv.Sym] = true
		}
		return nil
	})
	found := false
	ir.WalkExprs(fn.Block, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok {
			switch id.Sym.In(pkg).(type) {
			case *ir.Param, *ir.LoopVar:
				return nil
			}
			if own[id.Sym.In(pkg)] {
				return nil
			}
			if _, isState := state[id.Name]; isState {
				found = true
			}
		}
		return nil
	})
	return found
}

// sharedPageState is the page's state a composable other than MainScreen reads
// or writes, itself or through a package function it calls (composedCallees),
// and what those vars' initializers read, by name.
func sharedPageState(ctx *codegen.CodegenCtx) map[string]bool {
	page := map[ir.Symbol]bool{}
	for _, ov := range ctx.ModelState() {
		page[ov.Sym] = true
	}
	out := map[string]bool{}
	visit := func(root any) {
		_ = ir.Walk(root, func(nd ir.Node) error {
			if id, ok := nd.(*ir.Ident); ok && id.Sym.In(ctx.Pkg) != nil && page[id.Sym.In(ctx.Pkg)] {
				out[id.Name] = true
			}
			return nil
		})
	}
	for _, root := range composedRoots(ctx) {
		visit(root)
	}
	for fn := range composedCallees(ctx) {
		visit(fn.Block)
	}
	// A file-level declaration is initialized at file level, so what its
	// initializer reads has to be declared there too.
	for changed := true; changed; {
		changed = false
		for _, ov := range ctx.ModelState() {
			if !out[ov.Name()] {
				continue
			}
			n := len(out)
			visit(ov.Init())
			changed = changed || len(out) > n
		}
	}
	return out
}

// emitPropReports marks the reports whose key reads a prop and settles them
// when the prop changes. Elsewhere the prop's setter does (settleOnSet); a
// composable has none, and is called again with the new value, so the change
// is seen when it is applied. The first value is the one the brackets began
// with, and reports nothing, as a setter handed what the prop holds does not.
func emitPropReports(b *strings.Builder, cc *codegen.ComponentCtx, reports map[*ir.Param][]ir.PropReport, kc *kotlin.KtIRContext) {
	for _, p := range cc.Props {
		rs := reports[p.Sym]
		if len(rs) == 0 {
			continue
		}
		seen := "__prop_" + p.Name + "_seen"
		fmt.Fprintf(b, "    val %s = %s { arrayOf<Any?>(%s) }\n", seen, kc.Name(ktRemember), p.Name)
		fmt.Fprintf(b, "    %s(%s) {\n", kc.Name(ktDisposableEffect), p.Name)
		fmt.Fprintf(b, "        if (%s[0] != %s) {\n", seen, p.Name)
		fmt.Fprintf(b, "            %s[0] = %s\n", seen, p.Name)
		var settles []*ir.Func
		for _, r := range rs {
			fmt.Fprintf(b, "            %s = true\n", r.Dirty.Name)
			if !slices.Contains(settles, r.Settle) {
				settles = append(settles, r.Settle)
			}
		}
		for _, settle := range settles {
			fmt.Fprintf(b, "            %s()\n", settle.Name)
		}
		b.WriteString("        }\n        onDispose {}\n    }\n\n")
	}
}

// composedRoots is what the composables other than MainScreen run: their
// bodies, vars' initializers, computeds and funcs.
func composedRoots(ctx *codegen.CodegenCtx) []any {
	var roots []any
	for _, cc := range ctx.NonRootComponents() {
		roots = append(roots, cc.Body)
		for _, v := range cc.Vars {
			if v != nil && v.Init != nil {
				roots = append(roots, v.Init)
			}
		}
		for _, fns := range [][]*ir.Func{cc.Funcs, cc.Computeds} {
			for _, fn := range fns {
				if fn != nil {
					roots = append(roots, fn.Block)
				}
			}
		}
	}
	return roots
}

// propsRead is what a remembered reader of fn is keyed on: a prop is a
// parameter, which derivedStateOf does not observe.
func propsRead(pkg *ir.Package, cc *codegen.ComponentCtx, fn *ir.Func) []string {
	read := map[ir.Symbol]bool{}
	seen := map[*ir.Func]bool{fn: true}
	queue := []*ir.Func{fn}
	for len(queue) > 0 {
		at := queue[0]
		queue = queue[1:]
		_ = ir.Walk(at.Block, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Ident:
				read[x.Sym.In(pkg)] = true
			case *ir.Call:
				if f := x.Func.In(pkg); f != nil && !seen[f] && slices.Contains(cc.Component.Funcs, f) {
					seen[f] = true
					queue = append(queue, f)
				}
			}
			return nil
		})
	}
	var out []string
	for _, p := range cc.Component.Props {
		if p.Sym != nil && read[p.Sym] {
			out = append(out, p.Name)
		}
	}
	return out
}

// composedCallees is every package function a composable other than MainScreen
// calls, and what those call in turn. Such a composable reaches the page only
// through the file, so these are declared there in an app, where they would
// otherwise be local funs of MainScreen, and what they read is shared. A
// computed among them is a getter there rather than MainScreen's remembered
// derivedStateOf.
func composedCallees(ctx *codegen.CodegenCtx) map[*ir.Func]bool {
	pkgFunc := map[*ir.Func]bool{}
	for _, fn := range ctx.Pkg.Funcs {
		if fn != nil && !fn.OnType() && !fn.IsTest {
			pkgFunc[fn] = true
		}
	}
	out := map[*ir.Func]bool{}
	var queue []*ir.Func
	collect := func(root any) {
		_ = ir.Walk(root, func(nd ir.Node) error {
			if c, ok := nd.(*ir.Call); ok && pkgFunc[c.Func.In(ctx.Pkg)] && !out[c.Func.In(ctx.Pkg)] {
				out[c.Func.In(ctx.Pkg)] = true
				queue = append(queue, c.Func.In(ctx.Pkg))
			}
			return nil
		})
	}
	for _, root := range composedRoots(ctx) {
		collect(root)
	}
	for len(queue) > 0 {
		fn := queue[0]
		queue = queue[1:]
		collect(fn.Block)
	}
	return out
}

// pageTypeMethods makes each method on a type that reaches the page's state a
// function of the page, taking its receiver first, and points every call and
// reference at it. MainScreen holds that state as remembered locals, and the
// test build as members of its state class, so the method is declared in
// whichever holds it and called as the page's other functions are, where an
// extension is declared at top level. A static method is one too, whatever
// it reads: it has no value to extend, and as an extension it was called on
// its first argument, `n.zero()` for `Money.zero(n)`.
func pageTypeMethods(ctx *codegen.CodegenCtx, cfg Config) {
	moved := map[*ir.Func]*ir.Func{}
	reaching := codegen.PackageStateFuncs(ctx.Pkg)
	for i, fn := range ctx.Pkg.Funcs {
		if !fn.IsStatic() && (!fn.OnType() || !reaching[fn]) {
			continue
		}
		page := *fn
		page.Name = fn.RecvName() + "_" + fn.Name
		page.Receiver = nil
		moved[fn] = &page
		ctx.Pkg.Funcs[i] = &page
	}
	if len(moved) == 0 {
		return
	}
	_ = ir.Walk(ctx.Pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Call:
			if page, ok := moved[x.Func.In(ctx.Pkg)]; ok {
				x.Func = ir.RefTo(page)
			}
		case *ir.Ident:
			if fn, ok := x.Sym.In(ctx.Pkg).(*ir.Func); ok && moved[fn] != nil {
				x.Sym = ir.SymRef(moved[fn])
				x.Name = moved[fn].Name
			}
		}
		return nil
	})
}

// calleesFirst orders a composable's local funs so each is declared ahead of
// those that call it, keeping the written order otherwise: a local function
// may not be referenced above its declaration, and a lowering appends what it
// synthesizes -- passEffect's settle and notes, which a handler calls -- after
// the funcs that call it. A cycle cannot be declared locally either way, and
// is left in the order it was met.
func calleesFirst(pkg *ir.Package, fns []*ir.Func) []*ir.Func {
	in := make(map[*ir.Func]bool, len(fns))
	for _, fn := range fns {
		in[fn] = true
	}
	out := make([]*ir.Func, 0, len(fns))
	state := map[*ir.Func]int{} // 1 visiting, 2 done
	var visit func(fn *ir.Func)
	visit = func(fn *ir.Func) {
		if state[fn] != 0 {
			return
		}
		state[fn] = 1
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if c, ok := n.(*ir.Call); ok && c.Func.In(pkg) != nil && in[c.Func.In(pkg)] && c.Func.In(pkg) != fn {
				visit(c.Func.In(pkg))
			}
			return nil
		})
		state[fn] = 2
		out = append(out, fn)
	}
	for _, fn := range fns {
		visit(fn)
	}
	return out
}

// namesParam reports whether e names a parameter, which a Kotlin default may
// do only of one declared before it.
func namesParam(pkg *ir.Package, e ir.Expr) bool {
	found := false
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if id, ok := x.(*ir.Ident); ok {
			if _, ok := id.Sym.In(pkg).(*ir.Param); ok {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}
