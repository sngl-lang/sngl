package bubbletea

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/golang"
	"duckfam.us/sngl/ir"
)

// Config controls code generation. Field names mirror bubbletea.sngl options.
type Config struct {
	Package string // Go package name (default: "ui")
	Main    bool   // emit a main() function for standalone apps
	// Set by internal/build for a build that becomes a binary.
	Executable bool

	// The artifact's props.
	Name        string
	Icon        string
	Description string
	Version     string

	// Lang globals (lib/language/go/golang.sngl).
	GoVersion  string // Go toolchain version emitted in `sngl run` go.mod (default: "1.23")
	GoModExtra string // Extra text appended to temp test-module go.mod (e.g. replace directive)

	// Internal (set by CLI, not exposed in .sngl).
	Lang string `option:"lang"` // language identifier used to select the executor
}

func (c Config) withDefaults() Config {
	c.Package = golang.PackageName(c.Package, c.Main, c.Executable)
	return c
}

// widgetInfo describes one inlined Widget blueprint primitive. Everything —
// field type, constructor, view/update methods, init cmd — comes from the
// node's `Model` record, never from the stdlib component name.
type widgetInfo struct {
	fieldName   string
	model       modelMeta
	binds       []widgetBind
	placeholder string // Go-quoted-ready raw string; "" = no placeholder setter
	focusExpr   string // Go expr that is true when this widget is focused; "" = no tracking
	node        *ir.NodeInst
	// loop is set for a widget a loop renders, which is a model per copy
	// (loopwidget.go); its binds then name no target, and every path written
	// for one model skips it.
	loop *loopWidget
	// sleeper numbers a widget that ticks itself -- its init is a method of
	// its own, a spinner's Tick -- among the model's others, and is -1 for
	// one that does not (sleep.go).
	sleeper int
}

// widgetBind pairs a two-way bound model field with the user var it syncs to.
// target is the Model field name the user's bind handler assigns to (e.g. "name");
// get is the read-back getter (see emitBindReadBack); set is the write-back
// method appended to the field (e.g. ".SetValue"), or "" for a read-only bind
// (list-backed widgets, whose items come from a data prop not the bind target).
type widgetBind struct {
	target string
	get    string
	set    string
	prop   string
	// handler is the bind's own handler where it does more than write the
	// target -- the effect lowering's marks and settle for an effect keyed
	// on it -- so a write-back runs it rather than assigning alone.
	handler *ir.Func
}

func bindMethod(w widgetInfo, bd widgetBind) string { return "__" + w.fieldName + "_" + bd.prop }

// writeBack writes a widget's value back into the var bd binds, at indent:
// through the bind's handler where it has one, run only when the value
// moved, since an assignment of the same value is a no-op.
func writeBack(w widgetInfo, bd widgetBind, binds []irBind, indent string) string {
	read := bindReadBack(w.fieldName, bd.get)
	if bd.handler == nil {
		return indent + "m." + bd.target + " = " + read + "\n"
	}
	moved := "__v != m." + bd.target
	for _, b := range binds {
		if b.name == bd.target && b.goType == "*time.Time" {
			moved = "!(__v == m." + bd.target + " || __v != nil && m." + bd.target + " != nil && __v.Equal(*m." + bd.target + "))"
		}
	}
	return indent + "if __v := " + read + "; " + moved + " {\n" + indent + "\tm." + bindMethod(w, bd) + "(__v)\n" + indent + "}\n"
}

// bindReadBack builds the Go expression reading a widget's value out of model
// field `field`:
//
//	get = ".Value()"           → m.<field>.Value()
//	get = "tui.SelectedString" → tui.SelectedString(m.<field>)
//
// A "tui." get is the converter wrap, which centralizes a nil guard: a
// list-backed widget's SelectedItem() is nil on an empty list, so the bare
// method chain would panic.
func bindReadBack(field, get string) string {
	if strings.HasPrefix(get, "tui.") {
		return get + "(m." + field + ")"
	}
	return "m." + field + get
}

// widgetSyncGoTypes is the set of Go types a bubbles widget value may
// round-trip through; a bind whose target has any other type is not synced,
// because wiring it would emit type-mismatched Go. An int bind is read-only in
// practice: every push site is additionally gated on `set != ""`.
var widgetSyncGoTypes = map[string]struct{}{
	"string": {},
	"int":    {},
	// An option[date], which tui.DateInput reads and writes.
	"*time.Time": {},
}

func bindGoType(binds []irBind, target string) string {
	for _, b := range binds {
		if b.name == target {
			return b.goType
		}
	}
	return ""
}

// bindTargetSyncs keeps the constructor seed, the Set* setter and the Update
// reverse-sync consistent, so an unsupported bind type never emits
// type-mismatched Go.
func bindTargetSyncs(binds []irBind, target string) bool {
	if target == "" {
		return false
	}
	for _, b := range binds {
		if b.name == target {
			_, ok := widgetSyncGoTypes[b.goType]
			return ok
		}
	}
	return false
}

func CompileIR(ctx *codegen.CodegenCtx, cfg Config) ([]byte, error) {
	cfg = cfg.withDefaults()
	info := analyzeIR(ctx)
	body, imports := emitIR(info, ctx, cfg)
	if info.gc.OffLoop.Used {
		snap, more := emitSnapshotMethods(ctx.Pkg, info)
		body += snap
		imports = append(imports, more...)
	}
	body = golang.PruneStructDecls(body, golang.PayloadPruneCandidates(ctx.Pkg, codegen.TriggerArgs(ctx.Pkg)))
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// The MemSink keeps this returning bytes, which android's go path and the
	// tests consume; the caller's emitter adds the generated-by header, so
	// Source is left empty.
	mem := codegen.NewMemSink()
	tr := &golang.Translator{}
	// A `#[c.native]` call is a call into C, which cgo reaches only through the
	// headers the program's c.link directives name.
	var preamble string
	if links := golang.CLinks(ctx.Pkg); len(links) > 0 {
		preamble = tr.EmitCHeader(links)
	}
	e := tr.NewFileEmitter(mem, codegen.FileOptions{
		Name:        "model.go",
		PackageName: cfg.Package,
		CgoPreamble: preamble,
	})
	// pkg/go/canvas default-aliases to "canvas", but the draw-func selectors
	// reference it as snglcanvas.
	type aliasImporter interface {
		RequireImportAs(path, alias string) string
	}
	for _, p := range imports {
		if p == snglCanvasImportPath {
			if ai, ok := e.(aliasImporter); ok {
				ai.RequireImportAs(p, snglCanvasAlias)
				continue
			}
		}
		e.RequireImport(p)
	}
	if _, err := e.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := e.Close(); err != nil {
		return nil, err
	}
	out := mem.Files()["model.go"]
	if out == nil {
		return nil, fmt.Errorf("bubbletea: emitter produced no model.go")
	}
	return out, nil
}

// emitSnapshotMethods declares the copies a function literal run off the
// event loop takes of the Model where it is made (golang.OffLoopSnapshots):
// state of its own, deep enough that no slice or map is shared with the
// state the loop goes on owning.
func emitSnapshotMethods(pkg *ir.Package, info *irAnalysis) (string, []string) {
	var b strings.Builder
	var imports []string
	copyOf := codegen.LookupIntrinsic("go", ir.ValueCopyIntrinsic)
	b.WriteString("\n// " + golang.SnapshotMethod + " is a copy of the Model sharing no state with it,\n// for work that runs off the event loop.\n")
	fmt.Fprintf(&b, "func (m Model) %s() Model {\n\ts := *m.modelState\n", golang.SnapshotMethod)
	for _, bind := range info.binds {
		if bind.typ == nil || ir.SharesNothing(bind.typ) {
			continue
		}
		field := "s." + bind.name
		code, imps := copyOf(pkg, []ir.Expr{&ir.Ident{Name: bind.name, Type: bind.typ}}, func(ir.Expr) string { return field })
		imports = append(imports, imps...)
		fmt.Fprintf(&b, "\t%s = %s\n", field, code)
	}
	clone := func(field string) {
		imports = append(imports, "maps")
		fmt.Fprintf(&b, "\ts.%s = maps.Clone(s.%s)\n", field, field)
	}
	for _, w := range info.widgets {
		if w.loop != nil {
			clone(w.fieldName)
		}
	}
	for i := range info.timers {
		clone(timerLive(i))
		clone(timerSeq(i))
	}
	if info.NeedsToast {
		imports = append(imports, "slices")
		b.WriteString("\ts.toasts = slices.Clone(s.toasts)\n")
	}
	b.WriteString("\treturn Model{&s}\n}\n\n")
	fmt.Fprintf(&b, "func (m Model) %s() *Model {\n\ts := m.%s()\n\treturn &s\n}\n", golang.SnapshotRefMethod, golang.SnapshotMethod)
	return b.String(), imports
}

type irAnalysis struct {
	*codegen.CommonAnalysis
	deps *codegen.DepTracker
	// tests is whether the package holds a test, whose invokers are its own:
	// a build to ship holds none, and writes none of them.
	tests     bool
	binds     []irBind
	externs   []irExtern
	computeds []irComputed
	widgets   []widgetInfo
	overlays  []overlayInfo
	hasFocus  bool // true when __focusOrder pass injected __focusID/__focusNext/__focusPrev
	// floats is true where a widget's templates hand it the Model's
	// tui.Floats, which an open select draws its popover through.
	floats bool
	// scrolls is each scroll a view draws, and reaches whether one has an
	// `@reachEnd` Update runs (scroll.go).
	scrolls map[*ir.NodeInst]*scrollInfo
	reaches bool
	// sleepers counts the widgets that tick themselves (sleep.go).
	sleepers int
	// keyType is the Go type of the KeyPress the window's `@key` hears, ""
	// where nothing reads one (windowKeyType).
	keyType string
	// settles is true where passFocusOrder declared __focusSettle: some stop
	// may draw nothing, and focus is moved off one once Update has run.
	settles bool
	gc      *golang.GoIRContext
	// loopTimers are the schedules written under a loop (loop_timers.go).
	timers []codegen.LoopTimer
	// owners is triggerOwners' answer for the view, in a test build.
	owners map[*ir.NodeInst]*ir.NodeInst
	// screen is the window, the one Screen the view draws, and nil for a
	// harness that isolated a component.
	screen *codegen.Screen
}

// overlayInfo records one modal/drawer Overlay primitive for Update()'s
// focus-capture logic. closeVar is recovered only when the gate condition is a
// simple assignable var ident, and is "" for a compound one.
type overlayInfo struct {
	openExpr string
	closeVar string
	// closeCode closes an overlay a loop renders: the statement that clears
	// the gate of whichever copy is open.
	closeCode string
}

type irBind struct {
	name        string
	goType      string
	init        string // Go expression
	isConst     bool
	synthesized bool // pass-generated (e.g. NoContext hidden ctx Var); no getter/setter
	typ         *ir.Type
}

type irExtern struct {
	name   string
	goType string
}

type irComputed struct {
	name   string
	goType string
	fn     *ir.Func
}

func analyzeIR(ctx *codegen.CodegenCtx) *irAnalysis {
	// Set before any body is translated, since it decides how a call to one of
	// these renders, and before ScopedExprCtx clones it. Clones inherit it:
	// ForComponent and WithLocal copy the map reference along.
	ctx.ExprCtx.FreeFuncs = golang.ModelFreeFuncs(ctx.Pkg)
	ctx.ExprCtx.ModelParamFuncs = golang.ModelParamFuncs(ctx.Pkg)
	exprCtx := ctx.ScopedExprCtx()
	gc := golang.NewIRContext(exprCtx)
	// This platform's hand-written receivers are `func (m Model)` -- Update
	// mutates the copy and hands it back -- so passing the Model to something
	// that takes a *Model needs its address here. Every body EmitFuncDef
	// writes clears it again, those being pointer receivers.
	gc.ModelIsValue = true
	gc.OffLoop = &golang.OffLoopSnapshots{}
	info := &irAnalysis{
		CommonAnalysis: ctx.Analysis,
		deps:           ctx.Deps,
		gc:             gc,
		tests:          codegen.BuildsTests(ctx.Pkg),
	}
	pkg := ctx.Pkg
	screen, err := codegen.SoleScreen(pkg, viewStmts(ctx), "bubbletea:Screen", "bubbletea", screenPos)
	if err != nil {
		ctx.Fail(err)
	}
	info.screen = screen
	for _, o := range ir.Owners(pkg) {
		if v := ir.ViewUntracked(pkg, o.Stmts()); v != nil {
			ctx.Fail(ir.Decline("bubbletea", "a view reads %q, which is #[macro.untracked], and a terminal draws the whole view again after every event, so it would show a write that redraws nothing; keep what a view shows in a var that is tracked", v.WrittenName()))
			break
		}
	}

	for _, path := range golang.BaseImports(pkg) {
		gc.RequireImport(path)
	}

	// NoInlineComponents inlined every component but a harness root into the
	// body instantiating it, so there are no remaining child-component vars to
	// collect.
	for _, ov := range ctx.ModelState() {
		// A const is a Model field as well, so `c.<name>` and `m.<name>`
		// reach it; a top-level one also gets a file-scope `var` for the
		// free functions, which are not Model methods.
		goType := golang.BindGoType(pkg, ov.Type(), ov.Init())
		initVal := golang.LowerBindInit(pkg, ov.Type(), ov.Init(), gc)
		if strings.HasPrefix(goType, "time.") {
			gc.RequireImport("time")
		}
		info.binds = append(info.binds, irBind{
			name:        ov.Name(),
			goType:      goType,
			init:        initVal,
			isConst:     ov.IsConst(),
			synthesized: ov.Synthesized(),
			typ:         ov.Type(),
		})
	}

	// AllFuncs is what dedupes the nested component methods registered in both
	// pkg.Funcs and main.Funcs, and it is also the only list that includes a
	// window's own funcs -- the __focusNext/__focusPrev passFocusOrder puts
	// there were called from Update and declared nowhere.
	allFuncs := ctx.AllFuncs()
	seenFn := make(map[*ir.Func]bool, len(allFuncs))
	for _, f := range allFuncs {
		if seenFn[f] {
			continue
		}
		seenFn[f] = true
		if codegen.IsComputed(f) {
			goType := golang.FuncReturnGoType(pkg, f)
			info.computeds = append(info.computeds, irComputed{
				name:   f.Name,
				goType: goType,
				fn:     f,
			})
		}
	}

	for _, o := range ir.Owners(pkg) {
		for _, t := range codegen.CollectTimers(pkg, o.Stmts()) {
			info.timers = append(info.timers, codegen.LoopTimer{ScheduledTimer: t})
		}
	}
	for _, o := range ir.Owners(pkg) {
		info.timers = append(info.timers, codegen.CollectLoopTimers(pkg, o.Stmts())...)
	}
	if len(info.timers) > 0 {
		gc.RequireImport("time")
	}

	// An empty __focused prop (passFocusOrder did not run) means focus
	// tracking is not active.
	view := viewStmts(ctx)
	loopsOf, tempsOf := widgetLoops(view), loopTemps(view)
	codegen.WalkVisualTree(view, func(n *ir.NodeInst, _ int) bool {
		if btIntrinsic(pkg, n) != "Widget" {
			return false
		}
		bp := extractBlueprint(pkg, n)
		if bp.Kind != bpWidget {
			return false
		}
		fieldName := ctx.Namer.Next("widget")
		placeholder := ""
		if s, ok := codegen.IRLiteralString(bp.Placeholder); ok {
			placeholder = s
		}
		// A `:value` bind lowers to a handler named after the prop, and an
		// explicit @input/@change handler carries the same write; take the
		// first whose body assigns to a var, prop-named handler first.
		var binds []widgetBind
		for _, bm := range bp.Binds {
			bd := widgetBind{get: bm.Get, set: bm.Set, prop: bm.Prop}
			for _, hname := range []string{bm.Prop, "input", "change", "select"} {
				if h := codegen.NodeHandler(n, hname); h != nil && h.Func != nil {
					if t := extractIRAssignTarget(h.Func.Block); t != "" {
						bd.target = t
						if h.WriteBack && len(h.Func.Block) > 1 {
							bd.handler = h.Func
						}
						break
					}
				}
			}
			binds = append(binds, bd)
		}
		if bp.Model.Pkg != "" {
			gc.RequireImport(bp.Model.Pkg)
		}
		// A no-token string passes through unchanged, so its output stays
		// byte-identical.
		model := bp.Model
		model.New = expandWidgetTemplate(gc, model.New, n, fieldName)
		model.View = expandWidgetTemplate(gc, model.View, n, fieldName)
		model.Update = expandWidgetTemplate(gc, model.Update, n, fieldName)
		model.Init = expandWidgetTemplate(gc, model.Init, n, fieldName)
		model.Resize = expandWidgetTemplate(gc, model.Resize, n, fieldName)
		// A model string may name a pkg/go/tui helper inline, without the
		// `|conv` token whose path would have required the import.
		for _, s := range []string{model.New, model.View, model.Update, model.Init, model.Resize} {
			if strings.Contains(s, "tui.") {
				gc.RequireImport(tuiImportPath)
				break
			}
		}
		wi := widgetInfo{
			fieldName:   fieldName,
			model:       model,
			binds:       binds,
			placeholder: placeholder,
			focusExpr:   nodeStaticFocusExpr(n, gc),
			node:        n,
			sleeper:     -1,
		}
		if strings.Contains(bp.Model.Init, "${self}") {
			wi.sleeper = info.sleepers
			info.sleepers++
		}
		if loops := loopsOf[n]; len(loops) > 0 && len(bp.Binds) > 0 {
			if lw := newLoopWidget(pkg, n, loops, bp.Binds[0].Prop); lw != nil {
				lw.temps = tempsOf[loops[0]]
				wi.loop, wi.focusExpr = lw, ""
				for i := range wi.binds {
					wi.binds[i].target = ""
				}
			}
		}
		info.widgets = append(info.widgets, wi)
		return false
	})

	collectOverlays(pkg, view, nil, gc, &info.overlays)

	for _, b := range info.binds {
		if b.name == "__focusID" {
			info.hasFocus = true
			break
		}
	}
	info.floats = slices.ContainsFunc(info.widgets, usesFloats)
	collectScrolls(view, ctx.Pkg, info)
	info.settles = info.hasFocus && slices.ContainsFunc(ctx.AllFuncs(), func(f *ir.Func) bool { return f.Name == "__focusSettle" })

	if info.NeedsToast {
		gc.RequireImport("time")
	}

	return info
}

// emitIR renders the model file body — no package clause or import block —
// and the Go import paths it uses. Imports are recorded at their emit sites,
// some structurally here and the rest accumulated on gc and info.gc; the
// caller feeds them to a FileEmitter.
func emitIR(info *irAnalysis, ctx *codegen.CodegenCtx, cfg Config) (string, []string) {
	var b strings.Builder
	gc := info.gc

	// Every model's Init/Update/View shells reference tea. "lipgloss" and "fmt"
	// are not structural — a view rendering only through a bubbles Widget emits
	// neither — so they are required at the end, gated on the rendered body.
	gc.RequireImport("charm.land/bubbletea/v2")
	if cfg.Main {
		gc.RequireImport("os")
		gc.RequireImport("fmt") // main() prints errors via fmt.Fprintf
	}
	helpers := golang.HelpersNeeded(ctx.Pkg)
	for _, imp := range helpers.Imports() {
		gc.RequireImport(imp)
	}
	b.WriteString(helpers.Emit())
	b.WriteString(golang.EmitMergeFuncs(ctx.Pkg, ctx.Pkg.MergeStructs, ctx.Pkg.MergeSets))

	b.WriteString(golang.EmitUnitTypeDecls(info.Units))
	b.WriteString(golang.EmitEnumTypeDecls(ctx.Pkg, info.Enums))

	for _, sd := range info.Structs {
		fmt.Fprintf(&b, "type %s struct {\n", golang.ExportName(sd.Name))
		for _, f := range sd.Fields {
			goType := golang.IRTypeToGo(ctx.Pkg, f.Type)
			for _, p := range golang.TypeImports(ctx.Pkg, f.Type) {
				gc.RequireImport(p)
			}
			fmt.Fprintf(&b, "\t%s %s\n", golang.ExportName(f.Name), goType)
		}
		b.WriteString("}\n\n")
	}

	// The canvas stdlib structs are read by the synthesized draw funcs but are
	// not carried on pkg.Structs for the Go path. Skip a name a user struct
	// already declares.
	if len(ctx.Canvases.All()) > 0 {
		b.WriteString(canvasStdlibDecls(info.Structs))
	}

	if ctx.Pkg.UsesErrorHandling {
		b.WriteString(golang.ErrorEventDecl)
	}

	b.WriteString(golang.PackageConstDecls(ctx.Pkg, gc))

	emitTimerTypes(&b, info.timers)

	if info.hasFocus {
		emitClickDecls(&b)
	}

	if info.NeedsToast {
		b.WriteString("type snglToast struct {\n\tmessage string\n\tvariant string\n}\n\n")
		b.WriteString("type toastDismissMsg struct{}\n\n")
	}

	// Update takes the Model by value and hands back the copy, so what the
	// program holds is behind a pointer every copy shares: a closure made in
	// one Update and called from a later one writes the state that one hands
	// back, not the copy it was made in.
	b.WriteString("// Model is the Bubble Tea model for this SNGL UI.\n")
	b.WriteString("type Model struct {\n\t*modelState\n}\n\n")
	b.WriteString("// modelState is what every copy of a Model shares.\n")
	b.WriteString("type modelState struct {\n")
	for _, bind := range info.binds {
		fmt.Fprintf(&b, "\t%s %s\n", bind.name, bind.goType)
	}
	for _, ext := range info.externs {
		fmt.Fprintf(&b, "\t%s %s // extern\n", golang.ExportName(ext.name), ext.goType)
	}
	if len(info.binds) > 0 {
		b.WriteString("\n")
	}
	for _, w := range info.widgets {
		if w.loop != nil {
			fmt.Fprintf(&b, "\t%s map[string]%s\n", w.fieldName, w.model.Type)
			if marksEdits(w) {
				fmt.Fprintf(&b, "\t%s map[string]bool\n", editedField(w))
			}
			continue
		}
		fmt.Fprintf(&b, "\t%s %s\n", w.fieldName, w.model.Type)
		if marksEdits(w) {
			fmt.Fprintf(&b, "\t%s bool\n", editedField(w))
		}
	}
	if len(info.widgets) > 0 {
		b.WriteString("\n")
	}
	emitTimerFields(&b, info.timers)
	if info.NeedsToast {
		b.WriteString("\ttoasts []snglToast\n")
	}
	if info.hasFocus {
		gc.RequireImport(tuiImportPath)
		emitClickFields(&b, info)
	}
	if info.floats {
		fmt.Fprintf(&b, "\t%s *tui.Floats\n", floatsField)
	}
	emitScrollFields(&b, info)
	emitSleepFields(&b, info)
	if screenKeyHandler(info) != nil {
		fmt.Fprintf(&b, "\t%s bool\n", unheardField)
	}
	if screenSearch(ctx.Pkg, info) != nil {
		gc.RequireImport(textinputImportPath)
		fmt.Fprintf(&b, "\t%s textinput.Model\n", searchField)
	}
	b.WriteString("\twidth, height int\n")
	b.WriteString("}\n\n")

	// Binds are initialized sequentially so a later init can read an earlier
	// field as `m.<name>`; a struct-literal init leaves `m` undefined.
	b.WriteString("// New creates a Model with default bind values.\n")
	if info.tests {
		// A test mounts its Model where it first needs it, and what it set
		// up ahead of that keeps the value it set (mountTestComponent).
		b.WriteString("func New() Model {\n\treturn Model{&modelState{}}.__mount(nil)\n}\n\n")
		b.WriteString("func (m Model) __mount(preset map[string]bool) Model {\n")
	} else {
		b.WriteString("func New() Model {\n")
		b.WriteString("\tm := Model{&modelState{}}\n")
	}
	if info.wakes() {
		fmt.Fprintf(&b, "\tm.%s = make(chan struct{}, 1)\n", wakeField)
	}
	emitTimerInits(&b, info.timers)
	if info.floats {
		fmt.Fprintf(&b, "\tm.%s = tui.NewFloats()\n", floatsField)
	}
	emitScrollInit(&b, info)
	for _, bind := range info.binds {
		if info.tests {
			fmt.Fprintf(&b, "\tif !preset[%q] {\n\t\tm.%s = %s\n\t}\n", bind.name, bind.name, bind.init)
			continue
		}
		fmt.Fprintf(&b, "\tm.%s = %s\n", bind.name, bind.init)
	}
	if sc := screenSearch(ctx.Pkg, info); sc != nil {
		fmt.Fprintf(&b, "\tm.%s = textinput.New()\n", searchField)
		fmt.Fprintf(&b, "\tm.%s.Prompt = \"/ \"\n", searchField)
		if h := codegen.NodeProp(ctx.Pkg, sc, "hint"); h != nil {
			fmt.Fprintf(&b, "\tm.%s.Placeholder = %s\n", searchField, gc.EvalExpr(h))
		}
	}
	firstFocusable := true
	for _, w := range info.widgets {
		if w.loop != nil {
			fmt.Fprintf(&b, "\tm.%s = map[string]%s{}\n", w.fieldName, w.model.Type)
			if marksEdits(w) {
				fmt.Fprintf(&b, "\tm.%s = map[string]bool{}\n", editedField(w))
			}
			continue
		}
		fmt.Fprintf(&b, "\tm.%s = %s\n", w.fieldName, w.model.New)
		if w.placeholder != "" {
			fmt.Fprintf(&b, "\tm.%s.Placeholder = %q\n", w.fieldName, w.placeholder)
		}
		for _, bd := range w.binds {
			if bindTargetSyncs(info.binds, bd.target) && bd.set != "" {
				fmt.Fprintf(&b, "\tm.%s%s(m.%s)\n", w.fieldName, bd.set, bd.target)
			}
		}
		if firstFocusable && w.focusExpr != "" && !info.settles {
			// This widget holds the first focusable slot, where __focusID
			// starts. Mark the slot consumed even without a .Focus() method,
			// or a later widget that has one is wrongly focused.
			if modelHasFocusMethods(w.model.Type) {
				fmt.Fprintf(&b, "\tm.%s.Focus()\n", w.fieldName)
			}
			firstFocusable = false
		}
	}
	// m.width/m.height are still zero here, so resizeWidgets falls back to its
	// defaults; emitting it primes any widget whose default size is 0.
	if widgetsHaveResize(info.widgets) {
		b.WriteString("\tm.resizeWidgets()\n")
	}
	// Focus starts on the first stop drawn, which the state just set says.
	if info.settles {
		b.WriteString("\tm.__focusSettle()\n")
		emitIRFocusSync(&b, info.widgets)
	}
	// Last, so every cell an `on` expression or a mount handler touches already
	// holds its initial value. Init() cannot do this -- it takes the model by
	// value and returns only a tea.Cmd, so a mutation there is discarded -- and
	// the constructor is the one place every driver goes through.
	for _, fn := range modelMountFuncs(ctx) {
		fmt.Fprintf(&b, "\tm.%s()\n", fn.Name)
	}
	b.WriteString("\treturn m\n")
	b.WriteString("}\n\n")

	// SetTerminalSize also resizes the bubbles widgets: the snapshot harness
	// sends no WindowSizeMsg, so this is the only sizing on that path.
	b.WriteString("// SetTerminalSize sets the terminal dimensions and resizes widgets.\n")
	b.WriteString("func (m *Model) SetTerminalSize(w, h int) {\n")
	b.WriteString("\tm.width = w\n")
	b.WriteString("\tm.height = h\n")
	if widgetsHaveResize(info.widgets) {
		b.WriteString("\tm.resizeWidgets()\n")
	}
	b.WriteString("}\n\n")

	// resizeWidgets is called from New(), SetTerminalSize() and the
	// tea.WindowSizeMsg case, so widgets stay sized on every path.
	if widgetsHaveResize(info.widgets) {
		b.WriteString("// resizeWidgets sizes each bubbles widget to the current terminal extent.\n")
		b.WriteString("func (m *Model) resizeWidgets() {\n")
		for _, w := range info.widgets {
			if w.model.Resize == "" {
				continue
			}
			if w.loop != nil {
				fmt.Fprintf(&b, "\tfor key, w := range m.%s {\n\t\tw%s\n\t\tm.%s[key] = w\n\t}\n", w.fieldName, w.model.Resize, w.fieldName)
				continue
			}
			fmt.Fprintf(&b, "\tm.%s%s\n", w.fieldName, w.model.Resize)
		}
		b.WriteString("}\n\n")
	}

	for _, comp := range info.computeds {
		fmt.Fprintf(&b, "func (m Model) %s() %s {\n", comp.name, comp.goType)
		emitted := false
		if comp.fn != nil && len(comp.fn.Block) == 1 {
			if ret, ok := comp.fn.Block[0].(*ir.Return); ok && ret.Value != nil {
				fmt.Fprintf(&b, "\treturn %s\n", gc.EvalExpr(ret.Value))
				emitted = true
			}
		}
		if !emitted {
			if comp.fn != nil {
				for _, stmt := range comp.fn.Block {
					for _, line := range gc.EvalStmt(stmt) {
						fmt.Fprintf(&b, "\t%s\n", line)
					}
				}
			} else {
				b.WriteString("\treturn \"\"\n")
			}
		}
		b.WriteString("}\n\n")
	}

	// Routed through the shared canvas Context translator. They are in no
	// func list, so the generic user-func loop below never meets them and
	// needs no exclusion -- which is what the name match on `_canvasDraw`
	// used to be for.
	inLoop := loopCanvases(ctx)
	emitCanvasSurfaceDecls(&b, ctx.Canvases, inLoop)
	emitCanvasDrawFuncs(&b, ctx.Canvases, inLoop, gc)
	hasCanvas := len(ctx.Canvases.All()) > 0
	if hasCanvas {
		emitCanvasTransmitMethod(&b, ctx, inLoop, gc)
	}

	// Every component this build renders, not only the root: one that
	// survived inlining is emitted from its own declaration, and the funcs
	// its body calls have to come with it. AllFuncs is the deduped base --
	// the loop below dedupes what this adds on top.
	allFuncs := ctx.AllFuncs()
	for _, comp := range ctx.Pkg.Components {
		allFuncs = append(allFuncs, comp.Funcs...)
	}
	componentFuncs := componentFuncSet(ctx.Pkg)
	stateFuncs := golang.ModelStateFuncs(ctx.Pkg)
	seenUserFn := make(map[*ir.Func]bool, len(allFuncs))
	for _, fn := range allFuncs {
		if seenUserFn[fn] {
			continue
		}
		seenUserFn[fn] = true
		if fn.IsTest || codegen.IsComputed(fn) {
			continue
		}
		// golang.LiftsToFreeFunc is the one answer the call site uses too.
		if fn.IsMethod() && golang.LiftsToFreeFunc(ctx.Pkg, fn) {
			emitIRTypeMethod(&b, fn, gc)
			continue
		}
		// stateFuncs is the set ModelFreeFuncs kept from the call sites; see
		// its doc for what a package var costs a free function.
		//
		// A func still carrying a receiver is never one of these, whatever
		// the two sets say. Past LiftsToFreeFunc above the receiver names a
		// component, so the func is a method of the Model the component was
		// inlined into -- which is what the call site spells. componentFuncs
		// misses the inliner's clone, because the clone lives in pkg.Funcs
		// rather than on any component, and a clone that touched no state was
		// not in stateFuncs either: `func (m *main) Paint__inst0` came out
		// beside the `m.paint__inst0(…)` calling it. fyne and gtk4 ask the
		// same question here and always did. A synthesized func is not in
		// ModelFreeFuncs either, so its call sites spell it on m.
		if !fn.IsMethod() && !fn.Synthesized && !componentFuncs[fn] && !stateFuncs[fn] {
			emitIRFreeFunc(&b, fn, gc)
			continue
		}
		emitIRFunc(&b, fn, gc)
	}

	emitIRGettersSetters(&b, info, ctx, gc)

	var widgetInits []string
	seenInit := map[string]bool{}
	for _, w := range info.widgets {
		if w.loop != nil {
			continue
		}
		if w.model.Init != "" && !seenInit[w.model.Init] {
			seenInit[w.model.Init] = true
			widgetInits = append(widgetInits, w.model.Init)
		}
	}

	posts := usesPosts(ctx.Pkg)
	if posts {
		gc.RequireImport("time")
		emitPostDecls(&b, ctx.Pkg.UsesConfirm)
		widgetInits = append(widgetInits, awaitPost)
	}
	if info.wakes() {
		emitSleepDecls(&b)
		widgetInits = append(widgetInits, awaitWake)
	}

	b.WriteString("func (m Model) Init() tea.Cmd {\n")
	if len(info.timers) > 0 {
		b.WriteString("\tvar cmds []tea.Cmd\n")
		for _, wi := range widgetInits {
			fmt.Fprintf(&b, "\tcmds = append(cmds, %s)\n", wi)
		}
		emitTimerSyncCalls(&b, info.timers, "\t")
		if hasCanvas {
			// Out of band, so the kitty image data is not dropped by the cell
			// compositor.
			fmt.Fprintf(&b, "\tcmds = append(cmds, m.%s())\n", canvasTransmitMethodName)
		}
		b.WriteString("\treturn tea.Batch(cmds...)\n")
	} else if hasCanvas {
		base := "nil"
		if len(widgetInits) > 0 {
			base = strings.Join(widgetInits, ", ")
		}
		fmt.Fprintf(&b, "\treturn tea.Batch(%s, m.%s())\n", base, canvasTransmitMethodName)
	} else if len(widgetInits) == 1 {
		fmt.Fprintf(&b, "\treturn %s\n", widgetInits[0])
	} else if len(widgetInits) > 1 {
		fmt.Fprintf(&b, "\treturn tea.Batch(%s)\n", strings.Join(widgetInits, ", "))
	} else {
		b.WriteString("\treturn nil\n")
	}
	b.WriteString("}\n\n")

	var eventInvokers []btEventInvoker
	emitIRUpdate(&b, info, ctx, gc, cfg, func(inv btEventInvoker) {
		eventInvokers = append(eventInvokers, inv)
	})
	// A test's own, so a package with no test to call them, as a build to
	// ship has none, emits none: the Pokédex shipped twenty-six of them,
	// some two hundred lines each.
	if info.tests {
		emitBtEventInvokers(ctx.Pkg, &b, eventInvokers, codegen.TriggerArgs(ctx.Pkg), usesPosts(ctx.Pkg), info.settles)
	}
	emitBtDirectInvokers(ctx.Pkg, &b, viewStmts(ctx), eventInvokers, info, gc, codegen.TriggeredEvents(ctx.Pkg))
	presentIDs, keyedPresent := codegen.NullTestedRefs(ctx.Pkg)
	emitPresenceChecks(&b, ctx.Pkg, viewStmts(ctx), presentIDs, gc)
	emitKeyedPresenceChecks(&b, viewStmts(ctx), keyedPresent, gc)
	emitWidgetPayloadHandlers(ctx.Pkg, &b, info, gc)
	emitTimerSyncs(&b, info.timers, gc)

	emitIRView(&b, info, ctx, gc, cfg)

	for _, cc := range ctx.NonRootComponents() {
		emitIRComponentMethod(&b, cc, ctx, gc, cfg, info.settles, info)
	}

	if cfg.Main {
		b.WriteString("func main() {\n")
		if open := golang.OpenSettings(ctx.Pkg, golang.SettingsFile(cfg.Name)); open != "" {
			gc.RequireImport(golang.SettingsImportPath)
			b.WriteString(open)
		}
		b.WriteString("\tp := tea.NewProgram(New())\n")
		if usesPictures(ctx.Pkg) {
			// Any message draws the view again, which is all a picture that has
			// just arrived needs.
			gc.RequireImport(golang.SnglImageImportPath)
			b.WriteString("\tsnglimage.OnArrive(func() { p.Send(struct{}{}) })\n")
		}
		teardown := ctx.Pkg != nil && ctx.Pkg.Teardown != nil
		if teardown {
			// The final model, not the one handed to NewProgram: bubbletea
			// passes the model by value through every Update, so the state an
			// effect has to release is the one Run gives back.
			b.WriteString("\tfinal, err := p.Run()\n")
		} else {
			b.WriteString("\t_, err := p.Run()\n")
		}
		b.WriteString("\tif err != nil {\n")
		b.WriteString("\t\tfmt.Fprintf(os.Stderr, \"error: %v\\n\", err)\n")
		b.WriteString("\t\tos.Exit(1)\n")
		b.WriteString("\t}\n")
		if teardown {
			b.WriteString("\tif m, ok := final.(Model); ok {\n")
			fmt.Fprintf(&b, "\t\tm.%s()\n", ctx.Pkg.Teardown.Name)
			b.WriteString("\t}\n")
		}
		b.WriteString("}\n")
	}

	body := b.String()
	// lipgloss is emitted via raw view strings (JoinVertical/NewStyle/Color/…)
	// rather than through requireImport at each site. Require it only when the
	// rendered body actually references it — a lone-Widget view emits none.
	if strings.Contains(body, "lipgloss.") {
		gc.RequireImport("charm.land/lipgloss/v2")
	}

	return body, gc.Imports()
}

// emitIRTypeMethod emits a method on a user type through the shared Go
// emitter, which is also what decides whether it takes the Model.
func emitIRTypeMethod(b *strings.Builder, fn *ir.Func, gc *golang.GoIRContext) {
	if !codegen.HasBody(fn) {
		return
	}
	defer withoutModel(gc, fn)()
	for _, line := range gc.EmitTypeMethodDef(fn) {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
}

// withoutModel makes a goroutine fn starts take no snapshot where fn has no
// Model in scope to take one of, until what it returns is called.
func withoutModel(gc *golang.GoIRContext, fn *ir.Func) func() {
	held := gc.OffLoop
	if !gc.Ctx.ModelParamFuncs[fn] {
		gc.OffLoop = nil
	}
	return func() { gc.OffLoop = held }
}

// emitIRFreeFunc emits a top-level func under its exported name, which is what
// FreeFuncs told the call sites to expect.
func emitIRFreeFunc(b *strings.Builder, fn *ir.Func, gc *golang.GoIRContext) {
	if !codegen.HasBody(fn) {
		return
	}
	fnCopy := *fn
	fnCopy.Name = gc.FreeFuncName(fn.Name)
	defer withoutModel(gc, fn)()
	for _, line := range gc.EmitFuncDef(&fnCopy) {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
}

// componentFuncSet is every func a component or a window declares. What is
// left in pkg.Funcs is top level: declared beside them rather than inside one,
// so nothing of a component's is in scope for it.
//
// modelMountFuncs is the effect settles New() has to run: the ones owned by
// whoever the Model is.
//
// The lowering appends each as a statement to its owner's body, which every
// mutation-model target executes. A RenderModel's body became View(), which is
// a pure function of the state and skips imperative statements outright, so the
// call reached nothing and no effect on this platform ever mounted.
//
// What has to be excluded is a component that survived inlining: it is not
// part of this Model, so its settle is not a method here to call -- the same
// filter ModelState draws state through. So the question is asked that way
// round, of componentFuncSet, rather than by listing the owners that *are* the
// Model. Those used to be the root declaration and every window; a window owns
// nothing now, so a settle synthesized while walking one is an ordinary package
// func -- and listing owners meant listing none of them, which left New() with
// no `m.__effects0_settle()` in it and no effect mounting on this platform at
// all.
func modelMountFuncs(ctx *codegen.CodegenCtx) []*ir.Func {
	if ctx == nil || ctx.Pkg == nil {
		return nil
	}
	owned := map[*ir.Func]bool{}
	if root := ctx.RootDecl(); root != nil {
		for _, fn := range root.Funcs {
			owned[fn] = true
		}
	}
	// A root declaration's own funcs are in componentFuncSet too, so the
	// explicit set is asked first: the harness that clears the windows to
	// isolate one component still mounts that component's effects.
	surviving := componentFuncSet(ctx.Pkg)
	var out []*ir.Func
	for _, fn := range ctx.Pkg.Mounts {
		if owned[fn] || !surviving[fn] {
			out = append(out, fn)
		}
	}
	return out
}

func componentFuncSet(pkg *ir.Package) map[*ir.Func]bool {
	out := map[*ir.Func]bool{}
	for _, comp := range pkg.Components {
		for _, fn := range comp.Funcs {
			out[fn] = true
		}
	}
	return out
}

func emitIRFunc(b *strings.Builder, fn *ir.Func, gc *golang.GoIRContext) {
	if !codegen.HasBody(fn) {
		return
	}
	// Emit user funcs as Model methods (lowercase name preserved so tests can
	// invoke `c.<name>(...)`). Defer signature/body emission to the Go language
	// driver's EmitFuncDef instead of re-implementing param/return/body here.
	fnCopy := *fn
	fnCopy.Receiver = nil
	fnCopy.Lowered.HostReceiver = "Model"
	for _, line := range gc.EmitFuncDef(&fnCopy) {
		b.WriteString(line)
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
}

func emitIRGettersSetters(b *strings.Builder, info *irAnalysis, ctx *codegen.CodegenCtx, gc *golang.GoIRContext) {
	for _, bind := range info.binds {
		getter, ok := bind.accessor()
		if !ok {
			continue
		}
		// Getter
		fmt.Fprintf(b, "func (m Model) %s() %s {\n", getter, bind.goType)
		fmt.Fprintf(b, "\treturn m.%s\n", bind.name)
		b.WriteString("}\n\n")

		// Setter
		fmt.Fprintf(b, "func (m Model) Set%s(v %s) Model {\n", getter, bind.goType)
		fmt.Fprintf(b, "\tm.%s = v\n", bind.name)
		// Sync bound widgets
		for _, w := range info.widgets {
			for _, bd := range w.binds {
				if bd.target == bind.name && bindTargetSyncs(info.binds, bd.target) && bd.set != "" {
					fmt.Fprintf(b, "\tm.%s%s(m.%s)\n", w.fieldName, bd.set, bind.name)
				}
			}
		}
		// Emit @change handlers from IR vars. ModelState is the enumeration
		// of who owns this Model's state, so a var the inliner hoisted onto
		// the window is in it: read as pkg.Vars plus the root component's, a
		// `@change` on such a var reached the setter as nothing at all.
		for _, ov := range ctx.ModelState() {
			v := ov.Var()
			if v == nil || v.Name != bind.name {
				continue
			}
		}
		b.WriteString("\treturn m\n")
		b.WriteString("}\n\n")

		// Msg/Cmd types
		fmt.Fprintf(b, "type set%sMsg struct{ value %s }\n\n", getter, bind.goType)
		fmt.Fprintf(b, "func Set%sCmd(v %s) tea.Cmd {\n", getter, bind.goType)
		fmt.Fprintf(b, "\treturn func() tea.Msg { return set%sMsg{value: v} }\n", getter)
		b.WriteString("}\n\n")
	}
}

func emitIRUpdate(b *strings.Builder, info *irAnalysis, ctx *codegen.CodegenCtx, gc *golang.GoIRContext, cfg Config, invokerSink btInvokerSink) {
	b.WriteString("func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {\n")
	// Accumulate every command into a batch. Each widget forward and each
	// message handler may produce a command (a timer re-arm, a spinner tick, a
	// textinput blink); a single shared `cmd` would let later assignments clobber
	// earlier ones (e.g. the spinner's unconditional Update silently dropping a
	// gated timer's re-arm tick, freezing the timer after one fire).
	b.WriteString("\tvar cmds []tea.Cmd\n")
	b.WriteString("\tvar cmd tea.Cmd\n")
	b.WriteString("\t_ = cmd\n")
	if ctx.Pkg.UsesConfirm {
		fmt.Fprintf(b, "\tif %s.Hear(msg) {\n\t\treturn m, nil\n\t}\n", questionsVar)
	}
	info.keyType = windowKeyType(info, ctx.Pkg)
	emitScreenKeyFirst(ctx.Pkg, b, info)
	emitScreenSearchKeys(b, info, gc)

	// Overlay focus capture: while any modal/drawer overlay is open, the
	// background UI is frozen — its Tab focus-nav, key-activation handlers, and
	// widget message-forwarding are gated on !overlayOpen, and Escape closes the
	// open overlay rather than reaching the background. `overlayOpen` is the OR
	// of every overlay's `if open` gate condition. _ = overlayOpen guards the
	// no-overlay case (the var is declared but the gates below are absent).
	hasOverlays := len(info.overlays) > 0
	if hasOverlays {
		var openExprs []string
		for _, ov := range info.overlays {
			if ov.openExpr != "" {
				openExprs = append(openExprs, ov.openExpr)
			}
		}
		if len(openExprs) == 0 {
			openExprs = []string{"false"}
		}
		fmt.Fprintf(b, "\toverlayOpen := %s\n", strings.Join(openExprs, " || "))
		b.WriteString("\t_ = overlayOpen\n")
	}

	emitFloatsGuard(b, info)
	b.WriteString("\tswitch msg := msg.(type) {\n")

	// Set messages — consts have no setter, skip them. Synthesized
	// (pass-generated) vars have no public surface either.
	for _, bind := range info.binds {
		getter, ok := bind.accessor()
		if !ok {
			continue
		}
		fmt.Fprintf(b, "\tcase set%sMsg:\n", getter)
		fmt.Fprintf(b, "\t\tm = m.Set%s(msg.value)\n", getter)
	}

	// A closure posted back to the loop, the ones posted behind it, and the
	// wait for the next: each message is a draw, and a thousand answers
	// arriving together were a thousand draws.
	if usesPosts(ctx.Pkg) {
		fmt.Fprintf(b, "\tcase %s:\n\t\tmsg()\n\t\t%s()\n\t\tcmds = append(cmds, %s)\n", postMsgType, drainPosts, awaitPost)
	}

	// Timer ticks
	emitTimerCases(b, info.timers, gc)
	emitWakeCase(b, info, gc)

	// Toast dismiss
	if info.NeedsToast {
		b.WriteString("\tcase toastDismissMsg:\n")
		b.WriteString("\t\tif len(m.toasts) > 0 {\n")
		b.WriteString("\t\t\tm.toasts = m.toasts[1:]\n")
		b.WriteString("\t\t\tif len(m.toasts) > 0 {\n")
		b.WriteString("\t\t\t\tcmds = append(cmds, tea.Tick(3*time.Second, func(time.Time) tea.Msg { return toastDismissMsg{} }))\n")
		b.WriteString("\t\t\t}\n")
		b.WriteString("\t\t}\n")
	}

	// WindowSizeMsg
	b.WriteString("\tcase tea.WindowSizeMsg:\n")
	b.WriteString("\t\tm.width = msg.Width\n")
	b.WriteString("\t\tm.height = msg.Height\n")
	if widgetsHaveResize(info.widgets) {
		b.WriteString("\t\tm.resizeWidgets()\n")
	}

	if info.hasFocus {
		emitClickCase(b, info)
	}
	emitScrollWheel(b, info)

	// KeyPressMsg
	b.WriteString("\tcase tea.KeyPressMsg:\n")
	b.WriteString("\t\tswitch {\n")
	b.WriteString("\t\tcase msg.Code == 'c' && msg.Mod == tea.ModCtrl:\n")
	emitScreenClose(b, info, gc)
	emitScreenBack(ctx.Pkg, b, info, gc, hasOverlays)

	// Escape closes the topmost open overlay. Overlays are listed in source
	// order; the last-declared open one is closed first (a simple modal-over-
	// drawer / last-opened-wins priority). When the overlay's open var was
	// recovered (open=showVar binding), set it false; otherwise the key is still
	// consumed so it never falls through to a background handler.
	if hasOverlays {
		b.WriteString("\t\tcase msg.Code == tea.KeyEsc:\n")
		b.WriteString("\t\t\tswitch {\n")
		for _, ov := range slices.Backward(info.overlays) {
			if ov.openExpr == "" {
				continue
			}
			fmt.Fprintf(b, "\t\t\tcase %s:\n", ov.openExpr)
			if ov.closeVar != "" {
				fmt.Fprintf(b, "\t\t\t\tm.%s = false\n", ov.closeVar)
			} else if ov.closeCode != "" {
				fmt.Fprintf(b, "\t\t\t\t%s\n", ov.closeCode)
			} else {
				// No recoverable open var: consume the key but leave state
				// unchanged (the overlay's gate is a compound expression).
				b.WriteString("\t\t\t\t// overlay open via compound condition; cannot auto-close\n")
			}
		}
		b.WriteString("\t\t\t}\n")
	}

	// Background focus-nav and activation handlers run only when no overlay
	// captures input. With an overlay open the background is frozen.
	caseGuard := ""
	if hasOverlays {
		caseGuard = " && !overlayOpen"
	}
	if info.hasFocus {
		fmt.Fprintf(b, "\t\tcase msg.Code == tea.KeyTab && msg.Mod == 0%s:\n", caseGuard)
		b.WriteString("\t\t\tm.__focusNext()\n")
		emitScrollFollow(b, info, "\t\t\t")
		emitIRFocusSync(b, info.widgets)
		fmt.Fprintf(b, "\t\tcase msg.Code == tea.KeyTab && msg.Mod == tea.ModShift%s:\n", caseGuard)
		b.WriteString("\t\t\tm.__focusPrev()\n")
		emitScrollFollow(b, info, "\t\t\t")
		emitIRFocusSync(b, info.widgets)
	}

	// Button/checkbox enter handlers from IR. The overlay guard is appended to
	// each background case so its activation keys don't fire while frozen;
	// handlers inside an Overlay primitive stay unguarded (see
	// emitIRButtonHandlers) so overlay-content buttons keep working.
	if invokerSink != nil {
		info.owners = triggerOwners(ctx.Pkg, viewStmts(ctx), codegen.TriggeredEvents(ctx.Pkg))
	}
	emitIRButtonHandlers(ctx.Pkg, b, viewStmts(ctx), info, gc, caseGuard, invokerSink)
	emitScrollKeys(b, info)

	b.WriteString("\t\t}\n") // end switch
	b.WriteString("\t}\n")   // end type switch

	// Forward messages to the focused widget, then sync two-way binds back. While
	// an overlay captures input the background widgets are frozen — their message
	// forwarding is wrapped in `if !overlayOpen`. (Widgets nested inside an
	// overlay aren't currently distinguished from background widgets, so an
	// overlay containing a text widget won't receive keys; see report.)
	fwdIndent := "\t"
	if hasOverlays {
		b.WriteString("\tif !overlayOpen {\n")
		fwdIndent = "\t\t"
	}
	for _, w := range info.widgets {
		// A widget with no Update method (e.g. determinate progress, whose
		// view is a pure function of model state) takes no messages and has
		// nothing to sync back — skip its forwarding block entirely. Without
		// the Update RHS the assignment `m.f, cmd = m.f` would be malformed.
		if w.model.Update == "" {
			continue
		}
		if w.loop != nil {
			emitLoopWidgetForward(ctx.Pkg, b, w, info, gc, fwdIndent)
			continue
		}
		if w.focusExpr != "" {
			fmt.Fprintf(b, "%sif %s {\n", fwdIndent, w.focusExpr)
		} else {
			fmt.Fprintf(b, "%s{\n", fwdIndent)
		}
		val, hasInput, hasChange := widgetPayloadEvents(w)
		get := val.get
		picks := choosesOnMove(w)
		blurs := blursToCommit(w)
		enters := entersToCommit(w)
		if hasInput || hasChange && picks || marksEdits(w) {
			fmt.Fprintf(b, "%s\t__prev := %s\n", fwdIndent, bindReadBack(w.fieldName, get))
		}
		fmt.Fprintf(b, "%s\tm.%s, cmd = m.%s%s\n", fwdIndent, w.fieldName, w.fieldName, w.model.Update)
		if w.sleeper >= 0 {
			emitSleeperCmd(b, w, fwdIndent+"\t")
		} else {
			fmt.Fprintf(b, "%s\tcmds = append(cmds, cmd)\n", fwdIndent)
		}
		for _, bd := range w.binds {
			if bindTargetSyncs(info.binds, bd.target) {
				b.WriteString(writeBack(w, bd, info.binds, fwdIndent+"\t"))
			}
		}
		if hasInput {
			fmt.Fprintf(b, "%s\tif __v := %s; __v != __prev {\n%s\t\tm.%s(__v)\n%s\t}\n", fwdIndent, bindReadBack(w.fieldName, get), fwdIndent, widgetEventMethod(w, "input"), fwdIndent)
		}
		switch {
		case hasChange && picks:
			fmt.Fprintf(b, "%s\tif __v := %s; __v != __prev {\n%s\t\tm.%s(__v)\n%s\t}\n", fwdIndent, bindReadBack(w.fieldName, get), fwdIndent, widgetEventMethod(w, "change"), fwdIndent)
		case blurs:
			fmt.Fprintf(b, "%s\tif %s != __prev {\n%s\t\tm.%s = true\n%s\t}\n", fwdIndent, bindReadBack(w.fieldName, get), fwdIndent, editedField(w), fwdIndent)
		case enters:
			if marksEdits(w) {
				fmt.Fprintf(b, "%s\tif %s != __prev {\n%s\t\tm.%s = true\n%s\t}\n", fwdIndent, bindReadBack(w.fieldName, get), fwdIndent, editedField(w), fwdIndent)
			}
			fmt.Fprintf(b, "%s\tif __k, ok := msg.(tea.KeyPressMsg); ok && __k.Code == tea.KeyEnter {\n%s\t\tm.%s()\n%s\t}\n", fwdIndent, fwdIndent, widgetEventMethod(w, "enter"), fwdIndent)
		case hasChange:
			fmt.Fprintf(b, "%s\tif __k, ok := msg.(tea.KeyPressMsg); ok && __k.Code == tea.KeyEnter {\n%s\t\tm.%s(%s)\n%s\t}\n", fwdIndent, fwdIndent, widgetEventMethod(w, "change"), bindReadBack(w.fieldName, get), fwdIndent)
		}
		fmt.Fprintf(b, "%s}\n", fwdIndent)
	}
	if hasOverlays {
		b.WriteString("\t}\n")
	}

	// Toast scheduling
	if info.NeedsToast {
		b.WriteString("\tif len(m.toasts) > 0 && len(cmds) == 0 {\n")
		b.WriteString("\t\tcmds = append(cmds, tea.Tick(3*time.Second, func(time.Time) tea.Msg { return toastDismissMsg{} }))\n")
		b.WriteString("\t}\n")
	}

	if len(ctx.Canvases.All()) > 0 {
		// Re-transmit canvas pixels after each update so reactive canvases reflect
		// new state; the image data goes out of band (the View carries only
		// placeholder cells). The placement is virtual, so re-transmitting causes
		// no flicker.
		fmt.Fprintf(b, "\tcmds = append(cmds, m.%s())\n", canvasTransmitMethodName)
	}
	emitTimerSyncCalls(b, info.timers, "\t")
	// What the message changed may have hidden the stop focus is on. The
	// widgets are told only when focus moved: a textinput's Focus restarts
	// its cursor's blink, which is itself a message.
	if info.settles {
		var sync strings.Builder
		emitIRFocusSync(&sync, info.widgets)
		if sync.Len() == 0 {
			b.WriteString("\tm.__focusSettle()\n")
		} else {
			b.WriteString("\tif m.__focusSettle() {\n")
			b.WriteString(sync.String())
			b.WriteString("\t}\n")
		}
	}
	b.WriteString("\treturn m, tea.Batch(cmds...)\n")
	b.WriteString("}\n\n")
	if info.hasFocus {
		emitPress(b, info)
	}
	emitIsFocused(b, info)
	emitScreenKeyMethod(b, info, gc)
	emitDrawnMethods(b, info)
}

// emitIRButtonHandlers emits the KeyEnter/etc activation cases for the window
// body. bgGuard (e.g. " && !overlayOpen") is appended to every background
// (non-overlay) handler case so background activation is frozen while an overlay
// is open. Handlers inside an Overlay primitive get NO guard — overlay-content
// buttons (e.g. a modal's Close) stay live while the overlay captures input.
func emitIRButtonHandlers(pkg *ir.Package, b *strings.Builder, stmts []ir.Stmt, info *irAnalysis, gc *golang.GoIRContext, bgGuard string, invokerSink btInvokerSink) {
	emitIRButtonHandlersWalk(pkg, b, stmts, loopTemps(stmts), info, gc, bgGuard, false, invokerSink)
}

// btInvokerSink records one (node, event) pair a test can drive. nil where
// there is no test surface to emit.
type btInvokerSink func(inv btEventInvoker)

// emitIRButtonHandlersWalk traverses visual IR emitting KeyEnter cases for
// button/checkbox handlers. A for-loop is a loop slot as a whole, answered by
// emitLoopSlotHandlers, which is handed the view's temps it reads (loopTemps).
// bgGuard is appended to each case unless inOverlay is
// set (overlay-content handlers stay unguarded so they keep working while the
// overlay is open).
func emitIRButtonHandlersWalk(pkg *ir.Package, b *strings.Builder, stmts []ir.Stmt, temps map[*ir.For][]ir.Stmt, info *irAnalysis, gc *golang.GoIRContext, bgGuard string, inOverlay bool, invokerSink btInvokerSink) {
	overlayGuard := bgGuard
	if inOverlay {
		overlayGuard = ""
	}
	overlayGuard += pressGuard(info)
	emitNodeCase := func(n *ir.NodeInst, keyGuard string, block []ir.Stmt) {
		slotIdx := nodeFocusSlotIdx(pkg, n)
		if slotIdx < 0 {
			return
		}
		fmt.Fprintf(b, "\t\tcase %s && m.__focusID == %d%s:\n", keyGuard, slotIdx, overlayGuard)
		for _, line := range handlerLines(gc, block) {
			fmt.Fprintf(b, "\t\t\t%s\n", line)
		}
		syncMutatedInputs(b, block, info)
	}

	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.For:
			emitLoopSlotHandlers(pkg, b, n, temps[n], info, gc, overlayGuard, invokerSink)
		case *ir.If, *ir.Match:
			for _, blk := range ir.TransparentBlocks(n) {
				emitIRButtonHandlersWalk(pkg, b, *blk, temps, info, gc, bgGuard, inOverlay, invokerSink)
			}
		case *ir.ErrorBoundary:
			emitIRButtonHandlersWalk(pkg, b, n.Children, temps, info, gc, bgGuard, inOverlay, invokerSink)
		case *ir.NodeInst:
			// Blueprint-driven activation: an inlined Styled primitive that
			// carries Event records maps each event name to a key. The user's
			// handler for that event name was transferred onto the node during
			// inlining (see inline_pure.go). Emit one Update() case per event,
			// keyed on the mapped tea.Key* constant.
			bp := extractBlueprint(pkg, n)
			for _, ev := range bp.Events {
				h := codegen.NodeHandler(n, ev.On)
				if h == nil || h.Func == nil {
					continue
				}
				guard := teaKeyGuard(ev.Key)
				if guard == "" {
					continue
				}
				emitNodeCase(n, guard, h.Func.Block)
				if id := info.triggerID(n); invokerSink != nil && id != nil {
					if idx := nodeFocusSlotIdx(pkg, n); idx >= 0 {
						invokerSink(btEventInvoker{IDLabel: id.ID, SnglEvent: ev.On, SlotIdx: idx, KeyExpr: teaKeyMsg(ev.Key)})
					}
				}
			}
			// Overlay-content handlers stay live while the overlay is open, so
			// descend into an Overlay primitive with inOverlay set (drops bgGuard).
			childInOverlay := inOverlay || btIntrinsic(pkg, n) == "Overlay"
			for _, s := range ir.SuppliedContent(n) {
				emitIRButtonHandlersWalk(pkg, b, s.Body, temps, info, gc, bgGuard, childInOverlay, invokerSink)
			}
		case *ir.SlotInst:
			// Slot expansion happens elsewhere; no buttons inside the marker.
		case *ir.Assign, *ir.CallStmt, *ir.LocalVar, *ir.Return, *ir.Emit, *ir.Toggle, *ir.CanvasRedrawStmt,
			*ir.Break, *ir.Continue:
			// Imperative stmts — no nested visual children to walk.
		default:
			panic(fmt.Sprintf("bubbletea.emitIRButtonHandlersWalk: unhandled ir.Stmt %T", n))
		}
	}
}

// collectOverlays walks the visual IR finding modal/drawer Overlay primitives.
// Each Overlay's parent is the `if open { Overlay(...) }` gate emitted by the
// modal/drawer platform body, so the enclosing If's condition (threaded in as
// `gate`) is the overlay's open-expr. When that gate is a simple assignable var
// ident (the common `open=showVar` two-way binding), its field name is recorded
// as the close target so Escape can set it false. The view walk dedupes
// overlays the same way (one pendingOverlay per Overlay node), so the order and
// count here match the View's overlay compositing.
func collectOverlays(pkg *ir.Package, stmts []ir.Stmt, gate *ir.If, gc *golang.GoIRContext, out *[]overlayInfo) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.If:
			// Recurse into the body carrying this If as the enclosing gate, so an
			// Overlay directly inside picks up `if open` as its open condition.
			collectOverlays(pkg, n.Body, n, gc, out)
			collectOverlays(pkg, n.Else, gate, gc, out)
		case *ir.Match:
			for i, arm := range n.Arms {
				collectOverlays(pkg, arm.Body, armGate(n, i), gc, out)
			}
		case *ir.For:
			collectLoopOverlays(pkg, n, gate, gc, out)
		case *ir.ErrorBoundary:
			collectOverlays(pkg, n.Children, gate, gc, out)
		case *ir.NodeInst:
			if btIntrinsic(pkg, n) == "Overlay" {
				oi := overlayInfo{}
				if gate != nil && gate.Cond != nil {
					oi.openExpr = gc.EvalExpr(gate.Cond)
					oi.closeVar = overlayCloseVar(pkg, gate.Cond)
				}
				*out = append(*out, oi)
			}
			collectOverlays(pkg, n.Children, gate, gc, out)
		}
	}
}

// overlayCloseVar returns the Model field name to set false to close an overlay
// whose `if open` gate condition is `cond`. It recovers a target only for a bare
// assignable var ident (the `open=showVar` binding); for any compound or
// non-var condition it returns "" — the overlay still freezes the background and
// Escape is still consumed, but the open var isn't auto-cleared (see report).
func overlayCloseVar(pkg *ir.Package, cond ir.Expr) string {
	id, ok := cond.(*ir.Ident)
	if !ok {
		return ""
	}
	if _, ok := id.Sym.In(pkg).(*ir.Var); ok {
		return id.Name
	}
	return ""
}

// teaKeyGuard maps an Event record's `key` string to a bubbletea key-message
// guard expression. Returns "" for an unknown key (the case is skipped).
// btEventInvoker is one (#id, @event) pair a test can drive. Firing it sends
// the key that activates the widget through Update, which is this platform's
// real input path -- a TUI has no pointer, and a button is activated by
// pressing a key while it holds focus.
type btEventInvoker struct {
	IDLabel   string // the #id a program wrote
	SnglEvent string // the event a test writes, e.g. "click"
	SlotIdx   int    // the focus slot the widget occupies
	KeyExpr   string // the tea key message that activates it
	// Cursor is the loop slot's cursor field, for a node a loop renders: its
	// copies are ordinals of that slot, and Copies is a Go expression of each
	// copy's ordinal and key (ir.CopyProp), in render order. Empty for a node
	// outside a loop.
	Cursor, Copies string
	// Keyed says a test indexes the node, so its copies carry keys.
	Keyed bool
}

// teaKeyMsg is the message a press of key arrives as. It pairs with
// teaKeyGuard: one says how Update recognizes the key, the other how a test
// produces it, and they name the same constant.
func teaKeyMsg(key string) string {
	guard := teaKeyGuard(key)
	const prefix = "msg.Code == "
	if !strings.HasPrefix(guard, prefix) {
		return ""
	}
	return "tea.KeyPressMsg{Code: " + strings.TrimPrefix(guard, prefix) + "}"
}

// emitBtEventInvokers writes one Model method per (id, event) pair. Each sets
// focus to the widget, sends the activating key through Update, and restores
// focus -- so the handler runs by the same route a keypress takes, including
// whatever else Update does with the message.
//
// Update takes and returns a Model by value, so the result is assigned back
// through the pointer receiver; a test holds an addressable local, which is
// what makes `c.incClick()` legal.
//
// What a test passes is taken and not read: the key is the input, and what it
// produces is what the override reads off the widget's state -- a checkbox's
// press is its `checked` flipped, whatever the test asked for.
//
// Where the program posts back to its loop, the commands the key's Update
// returns run as a waiting test runs the Model's (keepCmd): a click that
// added a copy armed that copy's tick, and dropping the command left the
// schedule marked live with nothing to tick it.
//
// A widget Tab passes over takes its key from an invoker as from a click,
// which says so in pressing, where the model has stops that may not be shown.
func emitBtEventInvokers(pkg *ir.Package, b *strings.Builder, invokers []btEventInvoker, args map[string][]*ir.Type, posts, pressing bool) {
	seen := map[string]bool{}
	for _, inv := range invokers {
		name := inv.IDLabel + golang.ExportName(inv.SnglEvent)
		if seen[name] || inv.KeyExpr == "" {
			continue
		}
		seen[name] = true
		params := make([]string, 0, len(args[inv.IDLabel+"."+inv.SnglEvent]))
		for _, t := range args[inv.IDLabel+"."+inv.SnglEvent] {
			params = append(params, "_ "+golang.IRTypeToGo(pkg, t))
		}
		if inv.Cursor != "" {
			emitBtLoopInvokers(b, inv, name, params, posts, pressing)
			continue
		}
		fmt.Fprintf(b, "// %s activates the #%s widget the way a keypress does; for tests.\n", name, inv.IDLabel)
		fmt.Fprintf(b, "func (m *Model) %s(%s) {\n", name, strings.Join(params, ", "))
		fmt.Fprintf(b, "\tprev := m.__focusID\n")
		fmt.Fprintf(b, "\tm.__focusID = %d\n", inv.SlotIdx)
		invokerUpdate(b, inv.KeyExpr, pressing)
		fmt.Fprintf(b, "\tm.__focusID = prev\n")
		drawAfterUpdate(b)
		keepCmd(b, posts)
		b.WriteString("}\n\n")
	}
}

// invokerUpdate sends an invoker's key through Update.
func invokerUpdate(b *strings.Builder, key string, pressing bool) {
	if pressing {
		fmt.Fprintf(b, "\tm.%s = true\n", pressingField)
	}
	fmt.Fprintf(b, "\tnm, cmd := m.Update(%s)\n", key)
	b.WriteString("\t*m = nm.(Model)\n")
	if pressing {
		fmt.Fprintf(b, "\tm.%s = false\n", pressingField)
	}
}

// emitBtDirectInvokers writes an invoker for each event a test fires on a
// layout, which no key reaches: one this platform has no input for, as a
// scroll's `@reachEnd` on a terminal that draws a scroll as its content. The invoker runs the
// node's handler as Update would on the key, which is what the interpreter
// does with a trigger. A node a loop renders is left alone: which copy's
// handler to run is the cursor's to say, and only a key moves it.
func emitBtDirectInvokers(pkg *ir.Package, b *strings.Builder, stmts []ir.Stmt, keyed []btEventInvoker, info *irAnalysis, gc *golang.GoIRContext, triggered map[string]bool) {
	done := map[string]bool{}
	for _, inv := range keyed {
		done[inv.IDLabel+"."+inv.SnglEvent] = true
	}
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if _, ok := s.(*ir.For); ok {
			return false
		}
		n, ok := s.(*ir.NodeInst)
		// A window's back is esc, while it can go back.
		if ok && programID(n) && btIntrinsic(pkg, n) == "Screen" && screenGoesBack(pkg, n) != nil && triggered[n.ID+".back"] && !done[n.ID+".back"] {
			done[n.ID+".back"] = true
			name := n.ID + "Back"
			fmt.Fprintf(b, "// %s presses esc, the #%s window's way back; for tests.\n", name, n.ID)
			fmt.Fprintf(b, "func (m *Model) %s() {\n", name)
			b.WriteString("\tnm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})\n")
			b.WriteString("\t*m = nm.(Model)\n")
			drawAfterUpdate(b)
			b.WriteString("}\n\n")
		}
		// A key is pressed, as the terminal would press it: the window's
		// handler hears the test's own KeyPress, and the key goes on through
		// Update unless it stopped it, which the test's stop is told of.
		if ok && programID(n) && btIntrinsic(pkg, n) == "Screen" && triggered[n.ID+".key"] && !done[n.ID+".key"] && info.keyType != "" {
			done[n.ID+".key"] = true
			name := n.ID + "Key"
			gc.RequireImport(tuiImportPath)
			fmt.Fprintf(b, "// %s presses the key e names in the #%s window; for tests.\n", name, n.ID)
			fmt.Fprintf(b, "func (m *Model) %s(e %s, stop func()) {\n", name, info.keyType)
			if screenKeyHandler(info) != nil {
				fmt.Fprintf(b, "\tif m.%s(e) {\n\t\tstop()\n\t\treturn\n\t}\n", screenKeyMethod)
				fmt.Fprintf(b, "\tm.%s = true\n", unheardField)
			}
			b.WriteString("\tnm, _ := m.Update(tui.KeyPress(e.Key, e.Ctrl, e.Alt, e.Shift, e.Meta))\n")
			if screenKeyHandler(info) != nil {
				fmt.Fprintf(b, "\tm.%s = false\n", unheardField)
			}
			b.WriteString("\t*m = nm.(Model)\n")
			drawAfterUpdate(b)
			b.WriteString("}\n\n")
		}
		if ok && programID(n) && btIntrinsic(pkg, n) == "Screen" {
			return true
		}
		// A layout takes no input, so nothing else answers its events; a
		// control's are its keys' and its widget's.
		if !ok || !programID(n) || extractBlueprint(pkg, n).Kind != bpLayout {
			return true
		}
		for _, h := range n.Handlers {
			key := n.ID + "." + h.Name
			if h.Func == nil || len(h.Func.Params) > 0 || !triggered[key] || done[key] {
				continue
			}
			done[key] = true
			name := n.ID + golang.ExportName(h.Name)
			fmt.Fprintf(b, "// %s runs the #%s node's @%s handler, which no key reaches; for tests.\n", name, n.ID, h.Name)
			fmt.Fprintf(b, "func (m *Model) %s() {\n", name)
			for _, stmt := range h.Func.Block {
				for _, line := range gc.EvalStmt(stmt) {
					fmt.Fprintf(b, "\t%s\n", line)
				}
			}
			syncMutatedInputs(b, h.Func.Block, info)
			drawAfterUpdate(b)
			b.WriteString("}\n\n")
		}
		return true
	})
}

// emitBtLoopInvokers writes the invokers of a node a loop renders: a copy is
// driven by putting the slot's cursor on that copy's ordinal, which the loop
// is walked to find as View counts it. The plain invoker drives the last copy
// -- what a test reaches when it names a node written once that the lowering
// put under a loop, a tab's panel -- and the `At` one, for a node a test
// indexes, the copy with a key. What a test passes is taken and not read, as
// every invoker here takes it: the key press is the input.
func emitBtLoopInvokers(b *strings.Builder, inv btEventInvoker, name string, params []string, posts, pressing bool) {
	drive := func(method string, lead []string, find string) {
		fmt.Fprintf(b, "func (m *Model) %s(%s) {\n", method, strings.Join(append(lead, params...), ", "))
		fmt.Fprintf(b, "\tcopies := %s\n\tpos := -1\n", inv.Copies)
		b.WriteString(find)
		b.WriteString("\tif pos < 0 {\n\t\treturn\n\t}\n")
		fmt.Fprintf(b, "\tprev, prevAt := m.__focusID, m.%s\n", inv.Cursor)
		fmt.Fprintf(b, "\tm.__focusID, m.%s = %d, pos\n", inv.Cursor, inv.SlotIdx)
		invokerUpdate(b, inv.KeyExpr, pressing)
		fmt.Fprintf(b, "\tm.__focusID, m.%s = prev, prevAt\n", inv.Cursor)
		drawAfterUpdate(b)
		keepCmd(b, posts)
		b.WriteString("}\n\n")
	}
	fmt.Fprintf(b, "// %s activates the last copy of #%s the way a keypress does; for tests.\n", name, inv.IDLabel)
	drive(name, nil, "\tif len(copies) > 0 {\n\t\tpos = copies[len(copies)-1].pos\n\t}\n")
	if !inv.Keyed {
		return
	}
	at := codegen.InvokerAt(name)
	fmt.Fprintf(b, "// %s activates the copy of #%s with the key the way a keypress does; for tests.\n", at, inv.IDLabel)
	drive(at, []string{"key string"}, "\tfor _, c := range copies {\n\t\tif c.key == key {\n\t\t\tpos = c.pos\n\t\t}\n\t}\n")
}

// widgetValue is the value a widget's events carry: how it is read back from
// the widget and written into it, and its Go type.
type widgetValue struct {
	get, set, goType string
}

// widgetValues are the binds a widget's events carry the value of: a text
// field's text, and tui.DateInput's date as the *time.Time an option[date]
// is in Go.
var widgetValues = []widgetValue{
	{get: ".Value()", set: ".SetValue", goType: "string"},
	{get: ".Date()", set: ".SetDate", goType: "*time.Time"},
}

// widgetPayloadEvents reports which of a widget's payload events the program
// handles, and the value they carry. @input fires when an Update changed the
// value; @change, on Enter in a single-line field, is the commit, and in a
// select is the cursor moving to another choice (choosesOnMove). Only a
// widget bound through one of widgetValues carries a value.
func widgetPayloadEvents(w widgetInfo) (val widgetValue, input, change bool) {
	if w.node == nil {
		return widgetValue{}, false, false
	}
	for _, bd := range w.binds {
		for _, wv := range widgetValues {
			if bd.get == wv.get && bd.set == wv.set {
				val = wv
			}
		}
		if val.get != "" {
			break
		}
	}
	if val.get == "" {
		return widgetValue{}, false, false
	}
	has := func(event string) bool {
		h := codegen.NodeHandler(w.node, event)
		return h != nil && h.Func != nil
	}
	return val, has("input"), has("change") && commits(w)
}

// commits reports whether a widget has a commit for @change to fire on: Enter
// in a single-line field, a select's cursor moving, or focus leaving an edited
// textarea.
func commits(w widgetInfo) bool {
	return w.model.Type == "textinput.Model" || w.model.Type == "tui.DateInput" || choosesOnMove(w) || commitsOnBlur(w)
}

// commitsOnBlur reports whether a widget commits only when focus leaves it
// after an edit, Enter being a line of its text. A loop's copies share one
// field and have no mark of their own, so they do not.
func commitsOnBlur(w widgetInfo) bool { return w.model.Type == "textarea.Model" && w.loop == nil }

// entersToCommit reports whether w is a single-line field whose Enter the
// program hears: it commits an edit made since the last commit, then submits.
func entersToCommit(w widgetInfo) bool {
	if w.model.Type != "textinput.Model" {
		return false
	}
	_, _, change := widgetPayloadEvents(w)
	return change || submits(w)
}

// marksEdits reports whether w's @change commits only an edit, which an
// Update's change of the value marks and the commit clears. A loop's copies
// are marked by their key.
func marksEdits(w widgetInfo) bool {
	_, _, change := widgetPayloadEvents(w)
	return change && (commitsOnBlur(w) || w.model.Type == "textinput.Model")
}

// editedField is the mark an Update's edit sets on a widget that marksEdits
// and its commit clears, so a program's write, which no Update forwards to
// the widget, commits nothing.
func editedField(w widgetInfo) string { return "__" + w.fieldName + "_edited" }

// blursToCommit reports whether w has an @change that focus leaving fires
// and Enter does not. An input's focus leaving commits too, through the same
// mark as its Enter (emitIRFocusSync).
func blursToCommit(w widgetInfo) bool {
	_, _, change := widgetPayloadEvents(w)
	return change && commitsOnBlur(w)
}

// submits reports whether Enter in a single-line field runs a @submit the
// program wrote, after the @change it commits.
func submits(w widgetInfo) bool {
	if w.node == nil || w.model.Type != "textinput.Model" {
		return false
	}
	h := codegen.NodeHandler(w.node, "submit")
	return h != nil && h.Func != nil
}

// choosesOnMove reports whether a widget's value is the row its cursor is on,
// so that moving it is the choice and @change fires on it rather than on
// Enter.
func choosesOnMove(w widgetInfo) bool { return w.model.Type == "tui.Select" }

func widgetEventMethod(w widgetInfo, event string) string {
	return "__" + w.fieldName + "_" + event
}

// emitWidgetPayloadHandlers writes, for each text widget's @input and
// @change, the handler as a Model method taking the text, and -- for a widget
// a test can name -- an invoker that puts the text in the widget and runs it,
// as typing and committing would.
//
// The payload is bound as a struct holding the one field every text event
// carries: the event types are declarations nothing else here emits.
func emitWidgetPayloadHandlers(pkg *ir.Package, b *strings.Builder, info *irAnalysis, gc *golang.GoIRContext) {
	for _, w := range info.widgets {
		if w.loop != nil {
			emitLoopWidgetMethods(pkg, b, w, gc)
			emitLoopWidgetInvokers(b, w, info, gc)
		}
	}
	for _, w := range info.widgets {
		val, hasInput, hasChange := widgetPayloadEvents(w)
		get := val.get
		if strings.Contains(val.goType, "time.") {
			gc.RequireImport("time")
		}
		if w.loop != nil {
			continue
		}
		for _, bd := range w.binds {
			if bd.handler == nil || !bindTargetSyncs(info.binds, bd.target) {
				continue
			}
			hgc := gc
			fmt.Fprintf(b, "func (m *Model) %s(__v %s) {\n", bindMethod(w, bd), bindGoType(info.binds, bd.target))
			if len(bd.handler.Params) > 0 {
				name := bd.handler.Params[0].Name
				hgc = gc.WithLocal(name)
				fmt.Fprintf(b, "\t%s := __v\n\t_ = %s\n", name, name)
			}
			for _, stmt := range bd.handler.Block {
				for _, line := range hgc.EvalStmt(stmt) {
					fmt.Fprintf(b, "\t%s\n", line)
				}
			}
			b.WriteString("}\n\n")
		}
		// A widget whose only subscriber is its binding -- a cell the call
		// site left unbound, or a `:value` with no handler -- still takes a
		// test's value: into the widget, and back into the var the way
		// Update writes it.
		named := w.node.ID != "" && !strings.HasPrefix(w.node.ID, "__n")
		for _, ev := range []struct {
			name string
			want bool
		}{
			{"input", get != "" && !hasInput && val.goType == "string" && !choosesOnMove(w)},
			{"change", get != "" && !hasChange && commits(w)},
		} {
			if !ev.want || !named || !info.tests {
				continue
			}
			fmt.Fprintf(b, "// %s%s puts v in the #%s widget; for tests.\n", w.node.ID, golang.ExportName(ev.name), w.node.ID)
			fmt.Fprintf(b, "func (m *Model) %s%s(v %s) {\n", w.node.ID, golang.ExportName(ev.name), val.goType)
			fmt.Fprintf(b, "\tm.%s%s(v)\n", w.fieldName, val.set)
			for _, bd := range w.binds {
				if bindTargetSyncs(info.binds, bd.target) {
					b.WriteString(writeBack(w, bd, info.binds, "\t"))
				}
			}
			if ev.name == "input" && marksEdits(w) {
				fmt.Fprintf(b, "\tm.%s = true\n", editedField(w))
			}
			b.WriteString("}\n\n")
		}
		for _, ev := range []struct {
			name string
			on   bool
		}{{"input", hasInput}, {"change", hasChange}} {
			if !ev.on {
				continue
			}
			h := codegen.NodeHandler(w.node, ev.name)
			hgc := gc
			fmt.Fprintf(b, "func (m *Model) %s(__v %s) {\n", widgetEventMethod(w, ev.name), val.goType)
			if ev.name == "change" && marksEdits(w) {
				fmt.Fprintf(b, "\tm.%s = false\n", editedField(w))
			}
			if len(h.Func.Params) > 0 {
				name := h.Func.Params[0].Name
				hgc = gc.WithLocal(name)
				fmt.Fprintf(b, "\t%s := __v\n\t_ = %s\n", name, name)
			}
			for _, stmt := range h.Func.Block {
				for _, line := range hgc.EvalStmt(stmt) {
					fmt.Fprintf(b, "\t%s\n", line)
				}
			}
			syncMutatedInputs(b, h.Func.Block, info)
			drawAfterUpdate(b)
			b.WriteString("}\n\n")
			if w.node.ID == "" || strings.HasPrefix(w.node.ID, "__n") || !info.tests {
				continue
			}
			fmt.Fprintf(b, "// %s%s types v into the #%s widget and runs its @%s; for tests.\n", w.node.ID, golang.ExportName(ev.name), w.node.ID, ev.name)
			fmt.Fprintf(b, "func (m *Model) %s%s(v %s) {\n", w.node.ID, golang.ExportName(ev.name), val.goType)
			fmt.Fprintf(b, "\tm.%s%s(v)\n", w.fieldName, val.set)
			// What Update writes back from the widget before it runs the
			// handler, so a handler reading the bound var reads the text.
			for _, bd := range w.binds {
				if bindTargetSyncs(info.binds, bd.target) {
					b.WriteString(writeBack(w, bd, info.binds, "\t"))
				}
			}
			if ev.name == "input" && marksEdits(w) {
				fmt.Fprintf(b, "\tm.%s = true\n", editedField(w))
			}
			fmt.Fprintf(b, "\tm.%s(v)\n}\n\n", widgetEventMethod(w, ev.name))
		}
		if entersToCommit(w) && w.loop == nil {
			emitEnter(b, w, info, gc)
		}
	}
}

// emitEnter writes what Enter in a single-line field runs -- the commit of an
// edit, then the @submit -- and, for a field a test names, its submit
// invoker, which presses it.
func emitEnter(b *strings.Builder, w widgetInfo, info *irAnalysis, gc *golang.GoIRContext) {
	val, _, _ := widgetPayloadEvents(w)
	if submits(w) {
		h := codegen.NodeHandler(w.node, "submit")
		fmt.Fprintf(b, "func (m *Model) %s() {\n", widgetEventMethod(w, "submit"))
		for _, stmt := range h.Func.Block {
			for _, line := range gc.EvalStmt(stmt) {
				fmt.Fprintf(b, "\t%s\n", line)
			}
		}
		syncMutatedInputs(b, h.Func.Block, info)
		drawAfterUpdate(b)
		b.WriteString("}\n\n")
	}
	fmt.Fprintf(b, "func (m *Model) %s() {\n", widgetEventMethod(w, "enter"))
	if marksEdits(w) {
		fmt.Fprintf(b, "\tif m.%s {\n\t\tm.%s(%s)\n\t}\n", editedField(w), widgetEventMethod(w, "change"), bindReadBack(w.fieldName, val.get))
	}
	if submits(w) {
		fmt.Fprintf(b, "\tm.%s()\n", widgetEventMethod(w, "submit"))
	}
	b.WriteString("}\n\n")
	if w.node.ID == "" || strings.HasPrefix(w.node.ID, "__n") || !info.tests || !submits(w) {
		return
	}
	fmt.Fprintf(b, "// %sSubmit presses Enter in the #%s widget; for tests.\n", w.node.ID, w.node.ID)
	fmt.Fprintf(b, "func (m *Model) %sSubmit() {\n\tm.%s()\n}\n\n", w.node.ID, widgetEventMethod(w, "enter"))
}

func teaKeyGuard(key string) string {
	switch key {
	case "enter":
		return "msg.Code == tea.KeyEnter"
	case "space":
		return "msg.Code == tea.KeySpace"
	case "tab":
		return "msg.Code == tea.KeyTab"
	case "esc", "escape":
		return "msg.Code == tea.KeyEsc"
	case "up":
		return "msg.Code == tea.KeyUp"
	case "down":
		return "msg.Code == tea.KeyDown"
	case "left":
		return "msg.Code == tea.KeyLeft"
	case "right":
		return "msg.Code == tea.KeyRight"
	default:
		return ""
	}
}

func emitIRFocusSync(b *strings.Builder, widgets []widgetInfo) {
	for _, w := range widgets {
		if w.loop != nil && modelHasFocusMethods(w.model.Type) {
			fmt.Fprintf(b, "\t\t\tm.%s()\n", loopFocusMethod(w))
			continue
		}
		if w.focusExpr == "" || !modelHasFocusMethods(w.model.Type) {
			continue
		}
		fmt.Fprintf(b, "\t\t\tif %s {\n", w.focusExpr)
		fmt.Fprintf(b, "\t\t\t\tm.%s.Focus()\n", w.fieldName)
		b.WriteString("\t\t\t} else {\n")
		fmt.Fprintf(b, "\t\t\t\tm.%s.Blur()\n", w.fieldName)
		if blursToCommit(w) || marksEdits(w) && w.model.Type == "textinput.Model" {
			val, _, _ := widgetPayloadEvents(w)
			fmt.Fprintf(b, "\t\t\t\tif m.%s {\n\t\t\t\t\tm.%s(%s)\n\t\t\t\t}\n", editedField(w), widgetEventMethod(w, "change"), bindReadBack(w.fieldName, val.get))
		}
		b.WriteString("\t\t\t}\n")
	}
}

// modelHasFocusMethods reports whether a bubbles model type exposes
// Focus()/Blur() methods. textinput and textarea track an internal focus flag
// (and only blink/accept keys while focused); the SNGL focus machinery drives
// that via explicit Focus()/Blur() calls, and a tui.Select draws its button so
// and closes its popover on Blur. list-backed widgets (menu/tree) have no
// such methods — they always accept navigation messages and
// are gated purely by the focus-conditioned Update forwarding — so emitting
// Focus()/Blur() against them would not compile. Widgets absent from this set
// still participate in focus routing; they just skip the method calls.
func modelHasFocusMethods(modelType string) bool {
	switch modelType {
	case "textinput.Model", "textarea.Model", "tui.Select":
		return true
	default:
		return false
	}
}

// nodeStaticFocusExpr returns a Go expression (suitable for an `if` guard) that
// is true when the given node is focused. It reads the __focused prop injected
// by passFocusOrder and evaluates it against the model. For loop-body nodes
// whose __focused expression references a loop-local variable (non-static), it
// returns "" to indicate the focus expression is not available outside the loop.
func nodeStaticFocusExpr(n *ir.NodeInst, gc *golang.GoIRContext) string {
	fp := codegen.NodeProp(gc.Ctx.Pkg, n, "__focused")
	if fp == nil {
		return ""
	}
	// For loop-body items, __focused = __focusID==S && cursor==loopKey. The
	// loopKey is a loop-local variable not in scope at the input-dispatch site,
	// so we can't generate a valid expression there. Detect this by checking
	// whether the top-level binary op is BinAnd (compound condition).
	if bin, ok := fp.(*ir.Binary); ok && bin.Op == ast.BinAnd {
		return "" // loop-body input — not supported at static dispatch site
	}
	return gc.EvalExpr(fp)
}

// nodeFocusSlotIdx extracts the slot index from a static __focused prop
// (i.e. __focusID == S) on a NodeInst. Returns -1 if absent or compound.
func nodeFocusSlotIdx(pkg *ir.Package, n *ir.NodeInst) int {
	fp := codegen.NodeProp(pkg, n, "__focused")
	if fp == nil {
		return -1
	}
	bin, ok := fp.(*ir.Binary)
	if !ok || bin.Op != ast.BinEq {
		return -1
	}
	lit, ok := bin.Right.(*ir.Literal)
	if !ok {
		return -1
	}
	id, err := strconv.Atoi(lit.Value)
	if err != nil {
		return -1
	}
	return id
}

func syncMutatedInputs(b *strings.Builder, stmts []ir.Stmt, info *irAnalysis) {
	mutated := make(map[string]bool)
	for _, stmt := range stmts {
		for v := range codegen.MutatedFields(nil, info.deps, stmt) {
			mutated[v.SymName()] = true
		}
	}
	for _, w := range info.widgets {
		for _, bd := range w.binds {
			if mutated[bd.target] && bindTargetSyncs(info.binds, bd.target) && bd.set != "" {
				fmt.Fprintf(b, "\t\t\tm.%s%s(m.%s)\n", w.fieldName, bd.set, bd.target)
			}
		}
	}
}

// widgetsHaveResize reports whether any widget declares a resize template, which
// gates emission of the resizeWidgets() method and its call sites. An empty
// method (or calls to a non-existent method) would be dead/invalid code.
func widgetsHaveResize(widgets []widgetInfo) bool {
	for _, w := range widgets {
		if w.model.Resize != "" {
			return true
		}
	}
	return false
}

func extractIRAssignTarget(stmts []ir.Stmt) string {
	if len(stmts) == 0 {
		return ""
	}
	if assign, ok := stmts[0].(*ir.Assign); ok {
		if ident, ok := assign.Target.(*ir.Ident); ok {
			return ident.Name
		}
	}
	return ""
}

// emitScreenClose is ctrl+c: the window's close on a terminal, the
// counterpart of a window manager's. With the window on screen it runs the
// Screen's `@closed` -- which the override reports as `visible = false` before
// the window's own handler -- and the program ends when the window is off
// screen after that, or was already. A harness that isolated a component has
// no window, and ctrl+c quits.
func emitScreenClose(b *strings.Builder, info *irAnalysis, gc *golang.GoIRContext) {
	sc := info.screen
	shown := ""
	if sc != nil {
		shown = sc.Shown(gc.Ctx.Pkg, gc.EvalExpr)
	}
	if shown == "" {
		if sc != nil {
			emitScreenClosedHandler(b, sc.Node, info, gc, "\t\t\t")
		}
		b.WriteString("\t\t\treturn m, tea.Quit\n")
		return
	}
	fmt.Fprintf(b, "\t\t\tif %s {\n", shown)
	emitScreenClosedHandler(b, sc.Node, info, gc, "\t\t\t\t")
	b.WriteString("\t\t\t}\n")
	fmt.Fprintf(b, "\t\t\tif !(%s) {\n", shown)
	b.WriteString("\t\t\t\treturn m, tea.Quit\n")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t\treturn m, nil\n")
}

// emitScreenBack is esc while the window can go back: its `@back`, where it
// was given a way back (screenGoesBack). An open overlay takes esc first.
func emitScreenBack(pkg *ir.Package, b *strings.Builder, info *irAnalysis, gc *golang.GoIRContext, hasOverlays bool) {
	if info.screen == nil {
		return
	}
	can := screenGoesBack(pkg, info.screen.Node)
	h := codegen.NodeHandler(info.screen.Node, "back")
	if can == nil || h == nil || h.Func == nil {
		return
	}
	guard := ""
	if hasOverlays {
		guard = " && !overlayOpen"
	}
	fmt.Fprintf(b, "\t\tcase msg.Code == tea.KeyEsc && (%s)%s:\n", gc.EvalExpr(can), guard)
	for _, line := range handlerLines(gc, h.Func.Block) {
		fmt.Fprintf(b, "\t\t\t%s\n", line)
	}
	syncMutatedInputs(b, h.Func.Block, info)
}

// screenKeyMethod is the Model method running the window's `@key`.
const screenKeyMethod = "__windowKey"

// screenKeyHandler is the window's `@key`, nil where it handles none.
func screenKeyHandler(info *irAnalysis) *ir.EventHandler {
	if info.screen == nil {
		return nil
	}
	h := codegen.NodeHandler(info.screen.Node, "key")
	if h == nil || h.Func == nil || len(h.Func.Block) == 0 {
		return nil
	}
	return h
}

// unheardField says the key Update is sent is no key the window hears: a
// click's pressing a stop, which pressed none, or a test's the window's
// handler already heard (emitBtDirectInvokers).
const unheardField = "__unheard"

// windowKeyType is the Go type of the KeyPress the window's `@key` hears:
// its handler's parameter's, else the one a test hands the trigger, else ""
// where neither names it and so nothing reads one.
func windowKeyType(info *irAnalysis, pkg *ir.Package) string {
	h := screenKeyHandler(info)
	if h == nil {
		return ""
	}
	if ps := h.Func.Params; len(ps) > 0 {
		return golang.IRTypeToGo(pkg, ps[0].Type)
	}
	for k, ts := range codegen.TriggerArgs(pkg) {
		if strings.HasSuffix(k, ".key") && len(ts) > 0 {
			return golang.IRTypeToGo(pkg, ts[0])
		}
	}
	return ""
}

// emitScreenKeyFirst writes what Update does with a key before anything else
// sees it: the window's `@key` hears it, and a handler that called stop leaves
// msg nil, so no case of the switch and no widget it is forwarded to takes it.
// ctrl+c, the close, is no key the window hears (tui.KeyName).
func emitScreenKeyFirst(pkg *ir.Package, b *strings.Builder, info *irAnalysis) {
	if screenKeyHandler(info) == nil {
		return
	}
	editing := screenEditing(pkg, info)
	arg := ""
	if info.keyType != "" {
		arg = fmt.Sprintf("%s{\n", info.keyType) +
			"\t\t\tKey:     __k,\n" +
			"\t\t\tCtrl:    __kp.Mod&tea.ModCtrl != 0,\n" +
			"\t\t\tAlt:     __kp.Mod&tea.ModAlt != 0,\n" +
			"\t\t\tShift:   __kp.Mod&tea.ModShift != 0,\n" +
			"\t\t\tMeta:    __kp.Mod&(tea.ModMeta|tea.ModSuper) != 0,\n" +
			"\t\t\tEditing: " + editing + ",\n" +
			"\t\t}"
	}
	info.gc.RequireImport(tuiImportPath)
	fmt.Fprintf(b, "\tif __kp, ok := msg.(tea.KeyPressMsg); ok && !m.%s {\n", unheardField)
	fmt.Fprintf(b, "\t\tif __k := tui.KeyName(__kp); __k != \"\" && m.%s(%s) {\n", screenKeyMethod, arg)
	b.WriteString("\t\t\tmsg = nil\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
}

// screenEditing is the Go expression saying focus is on a stop that takes
// what is typed, a text field.
func screenEditing(pkg *ir.Package, info *irAnalysis) string {
	var typing []string
	for _, w := range info.widgets {
		if !typingStop(pkg, w.node) {
			continue
		}
		if w.loop != nil {
			if lf, ok := nodeLoopFocus(pkg, w.node); ok {
				typing = append(typing, fmt.Sprintf("m.__focusID == %d", lf.slot))
			}
		} else if w.focusExpr != "" {
			typing = append(typing, w.focusExpr)
		}
	}
	if len(typing) == 0 {
		return "false"
	}
	slices.Sort(typing)
	return strings.Join(slices.Compact(typing), " || ")
}

// typingStop says the focus stop n takes what is typed (`Focus.typing`).
func typingStop(pkg *ir.Package, n *ir.NodeInst) bool {
	sl, ok := codegen.NodeProp(pkg, n, "focus").(*ir.StructLit)
	if !ok {
		return false
	}
	b, _ := codegen.IRLiteralBool(structField(sl, "typing"))
	return b
}

// emitScreenKeyMethod writes the method running the window's `@key`, which
// reports whether the handler stopped the key.
func emitScreenKeyMethod(b *strings.Builder, info *irAnalysis, gc *golang.GoIRContext) {
	h := screenKeyHandler(info)
	if h == nil {
		return
	}
	hgc := gc
	ps := h.Func.Params
	param := ""
	if info.keyType != "" {
		name := "_"
		if len(ps) > 0 {
			name = ps[0].Name
			hgc = hgc.WithLocal(name)
		}
		param = name + " " + info.keyType
	}
	fmt.Fprintf(b, "// %s runs the window's @key, before anything in it hears the key.\n", screenKeyMethod)
	fmt.Fprintf(b, "func (m *Model) %s(%s) bool {\n", screenKeyMethod, param)
	b.WriteString("\t__stopped := false\n")
	if len(ps) > 1 {
		hgc = hgc.WithLocal(ps[1].Name)
		fmt.Fprintf(b, "\t%s := func() { __stopped = true }\n\t_ = %s\n", ps[1].Name, ps[1].Name)
	}
	// The body is a closure's, so a return in it ends the handler and not
	// the method, which answers whether it stopped the key.
	b.WriteString("\tfunc() {\n")
	for _, stmt := range h.Func.Block {
		for _, line := range hgc.EvalStmt(stmt) {
			fmt.Fprintf(b, "\t\t%s\n", line)
		}
	}
	b.WriteString("\t}()\n")
	syncMutatedInputs(b, h.Func.Block, info)
	b.WriteString("\treturn __stopped\n")
	b.WriteString("}\n\n")
}

func emitScreenClosedHandler(b *strings.Builder, n *ir.NodeInst, info *irAnalysis, gc *golang.GoIRContext, indent string) {
	h := codegen.NodeHandler(n, "closed")
	if h == nil || h.Func == nil {
		return
	}
	for _, line := range handlerLines(gc, h.Func.Block) {
		fmt.Fprintf(b, "%s%s\n", indent, line)
	}
	syncMutatedInputs(b, h.Func.Block, info)
}

// searchField is the Model's textinput a searchable window's search line is.
const searchField = "__search"

// textinputImportPath is the bubbles package the search line's widget is.
const textinputImportPath = "charm.land/bubbles/v2/textinput"

// screenSearch is the SearchLine among the window's content where it is
// searchable, and nil otherwise.
func screenSearch(pkg *ir.Package, info *irAnalysis) *ir.NodeInst {
	if info.screen == nil {
		return nil
	}
	return searchLineIn(pkg, info.screen.Node.Children)
}

// searchLineIn is the first SearchLine in stmts, under an `if` or not.
func searchLineIn(pkg *ir.Package, stmts []ir.Stmt) *ir.NodeInst {
	var found *ir.NodeInst
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if found != nil {
			return false
		}
		if n, ok := s.(*ir.NodeInst); ok && btIntrinsic(pkg, n) == searchLineTag {
			found = n
			return false
		}
		return true
	})
	return found
}

// searchLineTag is bubbletea.sngl's `SearchLine`, which says a window
// searches and draws nothing where it is written.
const searchLineTag = "SearchLine"

// emitScreenSearchKeys writes what Update does with a key a searchable
// window's search line answers, after the window's `@key` has heard it and
// before anything else sees it: `/` where no field takes typing opens the
// line, and while it is open esc closes it, Enter submits it, and every other
// key but ctrl+c is typed into it. Each leaves msg nil, so no case of the
// switch and no widget takes the key as well.
func emitScreenSearchKeys(b *strings.Builder, info *irAnalysis, gc *golang.GoIRContext) {
	sc := screenSearch(gc.Ctx.Pkg, info)
	if sc == nil {
		return
	}
	searching, query := "false", `""`
	if e := codegen.NodeProp(gc.Ctx.Pkg, sc, "searching"); e != nil {
		searching = gc.EvalExpr(e)
	}
	if e := codegen.NodeProp(gc.Ctx.Pkg, sc, "query"); e != nil {
		query = gc.EvalExpr(e)
	}
	b.WriteString("\tif __kp, ok := msg.(tea.KeyPressMsg); ok && !(__kp.Code == 'c' && __kp.Mod == tea.ModCtrl) {\n")
	b.WriteString("\t\tswitch {\n")
	fmt.Fprintf(b, "\t\tcase (%s) && __kp.Code == tea.KeyEsc:\n", searching)
	emitScreenParamHandler(b, sc, "searchOpen", "false", info, gc, "\t\t\t")
	b.WriteString("\t\t\tmsg = nil\n")
	fmt.Fprintf(b, "\t\tcase (%s) && __kp.Code == tea.KeyEnter:\n", searching)
	emitScreenParamHandler(b, sc, "search", "m."+searchField+".Value()", info, gc, "\t\t\t")
	b.WriteString("\t\t\tmsg = nil\n")
	fmt.Fprintf(b, "\t\tcase %s:\n", searching)
	fmt.Fprintf(b, "\t\t\tif m.%s.Value() != %s {\n\t\t\t\tm.%s.SetValue(%s)\n\t\t\t}\n", searchField, query, searchField, query)
	fmt.Fprintf(b, "\t\t\tif !m.%s.Focused() {\n\t\t\t\tcmds = append(cmds, m.%s.Focus())\n\t\t\t}\n", searchField, searchField)
	fmt.Fprintf(b, "\t\t\tm.%s, cmd = m.%s.Update(__kp)\n", searchField, searchField)
	b.WriteString("\t\t\tcmds = append(cmds, cmd)\n")
	fmt.Fprintf(b, "\t\t\tif __v := m.%s.Value(); __v != %s {\n", searchField, query)
	emitScreenParamHandler(b, sc, "searchInput", "__v", info, gc, "\t\t\t\t")
	b.WriteString("\t\t\t}\n")
	b.WriteString("\t\t\tmsg = nil\n")
	fmt.Fprintf(b, "\t\tcase __kp.Text == \"/\" && !(%s):\n", screenEditing(gc.Ctx.Pkg, info))
	emitScreenParamHandler(b, sc, "searchOpen", "true", info, gc, "\t\t\t")
	fmt.Fprintf(b, "\t\t\tm.%s.SetValue(%s)\n", searchField, query)
	fmt.Fprintf(b, "\t\t\tcmds = append(cmds, m.%s.Focus())\n", searchField)
	b.WriteString("\t\t\tmsg = nil\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
}

// emitScreenParamHandler writes the Screen's handler of event, which takes one
// parameter, bound to the Go expression arg, in a block of its own.
func emitScreenParamHandler(b *strings.Builder, n *ir.NodeInst, event, arg string, info *irAnalysis, gc *golang.GoIRContext, indent string) {
	h := codegen.NodeHandler(n, event)
	if h == nil || h.Func == nil || len(h.Func.Block) == 0 {
		return
	}
	hgc := gc
	fmt.Fprintf(b, "%s{\n", indent)
	if ps := h.Func.Params; len(ps) > 0 {
		hgc = hgc.WithLocal(ps[0].Name)
		fmt.Fprintf(b, "%s\t%s := %s\n%s\t_ = %s\n", indent, ps[0].Name, arg, indent, ps[0].Name)
	}
	for _, stmt := range h.Func.Block {
		for _, line := range hgc.EvalStmt(stmt) {
			fmt.Fprintf(b, "%s\t%s\n", indent, line)
		}
	}
	syncMutatedInputs(b, h.Func.Block, info)
	fmt.Fprintf(b, "%s}\n", indent)
}

// accessor is the name of bind's getter, and its setter, Msg and Cmd after it;
// ok=false where it has none. A const is read-only, and pass-generated state
// (a NoContext hidden ctx var) has no public surface: the Model reads and
// writes both as m.<name>, and so does a test. So does it a var whose name has
// no lower-case letter to raise -- `_heard`, `Total` -- which would be its own
// getter's name, and a method may not share its field's.
func (bind irBind) accessor() (string, bool) {
	getter := golang.ExportName(bind.name)
	if bind.isConst || bind.synthesized || getter == bind.name {
		return "", false
	}
	return getter, true
}
