// Package build is the compile path behind the CLI: given a checked package it
// resolves the output targets, runs optimize → lower → codegen for each, and
// returns the generated files in memory.
//
// It is a package rather than part of cmd/sngl so that the golden test harness
// compiles a fixture through the same code `sngl generate` runs. Two build
// paths that could disagree is the whole reason it was extracted: the CLI's
// txtar tests assert on generated code, and a harness with its own build loop
// would let the two drift while both stayed green.
//
// Writing files, printing paths and running anything afterwards stay with the
// caller: Emit only computes.
package build

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/golang"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/optimize"
	"duckfam.us/sngl/internal/trust"
	"duckfam.us/sngl/ir"
)

// Options is everything a build needs that is not the package itself.
type Options struct {
	// Name identifies the input in diagnostics — a file path, or a package URI
	// as written. It also names the generated source header.
	Name string
	// Dir is what imports and the projectDir option resolve against.
	Dir string
	// Lang and Platform are a caller-selected target: --platform, and the
	// language it builds a `ui.app` in (or --language). Empty leaves the
	// package's own roots to name the targets.
	Lang, Platform string
	// Targets are the artifacts `--target` names, by `#id`. Empty builds
	// every target the package declares.
	Targets []string
	// Opts are --opt key=value overlays, applied on top of each target's
	// declared options.
	Opts map[string]string
	// Main sets the "main" option, so platforms emit a runnable entry point.
	Main bool
	// OutDir reaches a platform that resolves paths relative to it.
	OutDir string
	// ProjectFS is what a platform reads project files through. Nil serves
	// them off disk relative to Name, which is what the CLI wants; the golden
	// harness passes the fixture's own FS.
	ProjectFS fs.FS
	// Library says the input is a library package the caller named, so the
	// window rule below does not apply to it: `sngl generate sngl:platform/gtk4`
	// is a request for that package's declarations rather than a program to
	// run, and a library has no window by construction.
	Library bool
	// Trust is what the build may run of the project's own code: an
	// evaluated go: or js: package, and a build-time function's reads of the
	// host. Nil refuses all of it.
	Trust *trust.Policy
}

// Result is one target's build.
type Result struct {
	Target Target
	// Pkg is the optimized, lowered IR the files were generated from. An
	// interpreted target has no files and this is what runs.
	Pkg *ir.Package
	// Files are the generated files, keyed by the path relative to the output
	// directory. Empty for an interpreted target.
	Files map[string][]byte
	// Boilerplate names the subset of Files the program had no part in --
	// a project scaffold the platform writes around it. Nothing in a build
	// treats them differently; the golden harness commits the rest and lets
	// a digest stand for these, so a hundred fixtures do not each carry a
	// copy of the same Gradle project.
	Boilerplate map[string]bool
	// Warnings are what the build has to say that did not stop it: a call it
	// was not allowed to evaluate, on a target that calls it at run time.
	Warnings []ir.Diagnostic
}

// Emit builds pkg for every resolved target, each from a copy of its own:
// optimize and lower work in place, and the checked package and the library
// it reaches are read by every build after this one.
func Emit(pkg *ir.Package, o Options) ([]Result, error) {
	// A build's rule and not the language's, which is why it is asked here
	// rather than in the checker: `component c { … }` on its own is a
	// perfectly good thing to type-check, and it is only as something to
	// *run* that it has nothing to show. The package body is the
	// application's view, and every node in it is a member of the root tree.
	if !o.Library && !pkg.IsProgram() {
		return nil, fmt.Errorf("%s: a program renders something at the root of a file: the package body is its view, and one that renders nothing has nothing to show", o.Dir)
	}
	if err := ValidateOutputs(pkg); err != nil {
		return nil, err
	}

	targets, err := ResolveTargets(pkg, o.Lang, o.Platform, o.Opts)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", o.Dir, err)
	}
	if targets, err = SelectTargets(targets, o.Targets); err != nil {
		return nil, fmt.Errorf("%s: %w", o.Dir, err)
	}
	if len(targets) == 0 && hasApp(pkg) {
		return nil, fmt.Errorf("%s: a ui.app is built for the platform --platform names, and none is named (available: %v)", o.Dir, codegen.Platforms())
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("%s: nothing to build: the package writes no root (a `ui.app`, or an artifact such as `go.main`)", o.Dir)
	}

	// A pair chosen on the command line builds what is written outside the
	// program's artifacts, each of which says its own.
	for _, t := range targets {
		if !o.Library && (t.Output == nil || t.Output.Node == nil) && pkg.IsProgram() && looseRendersNothing(ir.BuildBody(pkg, nil)) {
			return nil, ir.Decline(t.Lang+"/"+t.Platform, "%s: every root of the program is a target of its own, which --target names; nothing is left for a language and platform chosen on the command line to build", o.Dir)
		}
	}

	// One cache for every target of this compilation: they fold the same
	// source, so a value evaluated for one is the value for all. It is not
	// shared any wider — a folded value has no record of the Go body that
	// produced it, so it must not survive the compilation.
	evalCache := optimize.NewEvalCache()

	results := make([]Result, 0, len(targets))
	for _, target := range targets {
		res, err := emitTarget(pkg, target, evalCache, o)
		if err != nil {
			return nil, err
		}
		results = append(results, res)
	}
	return results, nil
}

// hasApp reports whether the package body holds a generic root, `ui.app`.
func hasApp(pkg *ir.Package) bool {
	for _, st := range pkg.Body {
		if n, ok := st.(*ir.NodeInst); ok && n.Component.In(pkg) != nil && n.Component.In(pkg).Builtin == ir.BuiltinApp {
			return true
		}
	}
	return false
}

func emitTarget(pkg *ir.Package, target Target, evalCache *optimize.EvalCache, o Options) (res Result, err error) {
	if plat := codegen.LookupPlatform(target.Platform); plat != nil && !slices.Contains(plat.SupportedLangs(), target.Lang) {
		return Result{}, fmt.Errorf("%s: platform %q does not support language %q (supported: %v)", o.Name, target.Platform, target.Lang, plat.SupportedLangs())
	}
	tpkg := ir.BuildOfOutput(pkg, target.Platform, target.Lang, target.Output)

	if target.Options == nil {
		target.Options = &ir.StructLit{}
	}
	// A root the program writes is a program: an artifact is the binary, the
	// site or the app a build makes, so it has its entry whichever command
	// asked for it.
	// `--opt main=false` still asks for the code alone, which is how Kotlin
	// is generated into an Android project of the caller's own: android has
	// no library artifact yet.
	_, asked := codegen.OptionField(target.Options, "main")
	if o.Main || !asked && target.Output != nil && target.Output.Node != nil && !target.Output.Library {
		codegen.SetOptionField(target.Options, "main", true)
	}
	if o.Main {
		codegen.SetOptionField(target.Options, "executable", true)
	}
	if _, ok := codegen.OptionField(target.Options, "projectDir"); !ok {
		codegen.SetOptionField(target.Options, "projectDir", o.Dir)
	}
	PrepareTarget(tpkg, target)
	installRun(tpkg, target)
	if err := installExports(tpkg, target); err != nil {
		return Result{}, err
	}

	// Ahead of the optimizer, which has no reason to keep a bodyless host it
	// cannot render: the emitter reads the host as it was written, and takes
	// it out of the package so nothing after it has to know it was there.
	emitted, err := emitFamilies(tpkg, target, o)
	if err != nil {
		return Result{}, err
	}

	optCfg := &optimize.Config{
		Platform:    target.Platform,
		Language:    target.Lang,
		Dir:         o.Dir,
		App:         codegen.OptionString(target.Options, "name"),
		NoCacheBust: optionBool(pkg, target.Options, "noCacheBust"),
		Cache:       evalCache,
		Trust:       o.Trust,
	}
	start := time.Now()
	if err := optimize.Optimize(tpkg, optCfg); err != nil {
		return Result{}, inDir(o.Dir, err)
	}
	if err := refuseStateIntoBuildCalls(tpkg); err != nil {
		return Result{}, err
	}
	slog.Info("optimize", "dir", o.Dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))

	plat := codegen.LookupPlatform(target.Platform)
	lang := codegen.LookupLang(target.Lang)
	if plat == nil {
		return Result{}, fmt.Errorf("%s: unknown platform %q (available: %v)", o.Name, target.Platform, codegen.Platforms())
	}
	if lang == nil {
		return Result{}, fmt.Errorf("%s: unknown language %q (available: %v)", o.Name, target.Lang, codegen.Langs())
	}

	if IsInterpreted(target) {
		// The interpreter's own capabilities rather than a target's: every
		// gated pass is compensation for something a backend cannot emit, and
		// there is no backend -- in particular Declarative, whose absence
		// dissolves the visual tree the interpreter mounts. What still runs is
		// the desugaring no target does without, such as turning `value=&x`
		// into a prop and a handler, plus passEffect, which is what
		// InterpreterFeatures withholds and says why. No platform, so no
		// override is inlined: a host is asked for `text`, not `Label`.
		icaps := lower.InterpreterFeatures()
		if err := lower.Lower(tpkg, icaps, lower.Options{
			Platform:        target.Platform,
			RootComponent:   codegen.OptionString(target.Options, "rootComponent"),
			ClaimsIntrinsic: codegen.ClaimsIntrinsicFunc(plat), RendersNative: codegen.RendersNativeFunc(plat),
		}); err != nil {
			return Result{}, fmt.Errorf("%s: %w", o.Dir, err)
		}
		if err := refuseBuildOnlyCalls(tpkg, target, false); err != nil {
			return Result{}, err
		}
		ir.ResolveLists(tpkg)
		return Result{Target: target, Pkg: tpkg, Files: emitted, Warnings: optCfg.Warnings}, nil
	}

	feats, err := codegen.CapsFor(target.Lang, target.Platform)
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", o.Dir, err)
	}
	start = time.Now()
	lowerOpts := LowerOptions(pkg, target, plat)
	if err := lower.Lower(tpkg, feats, lowerOpts); err != nil {
		return Result{}, fmt.Errorf("%s: %w", o.Dir, err)
	}
	slog.Info("lower", "dir", o.Dir, "caps", feats.String(), "duration", time.Since(start))

	// Unconditional. It used to run only when the target had capabilities to lower
	// for, on the reading that a build lowering nothing had nothing new to fold --
	// which is not so: an always-on lowering pass may synthesize code after the
	// optimizer has walked every declaration, and the calls inside it are calls
	// nothing has looked at.
	start = time.Now()
	if err := optimize.Optimize(tpkg, optCfg); err != nil {
		return Result{}, inDir(o.Dir, err)
	}
	if err := refuseBuildOnlyCalls(tpkg, target, codegen.PlatformRendersViewStatically(target.Platform, target.Lang)); err != nil {
		return Result{}, err
	}
	lower.SettleTemps(tpkg)
	lower.SpliceCalledLambdas(tpkg)
	if err := lower.DropUnreadLocals(tpkg, feats); err != nil {
		return Result{}, inDir(o.Dir, err)
	}
	lower.DropEmptyFuncs(tpkg)
	if err := optimize.Shake(tpkg, optCfg); err != nil {
		return Result{}, inDir(o.Dir, err)
	}
	lower.ShareLiterals(tpkg, feats, lowerOpts)
	lower.SettleNames(tpkg, feats, lowerOpts)
	lower.SnapshotOffloadedReads(tpkg)
	if err := lower.DropUnreadLocals(tpkg, feats); err != nil {
		return Result{}, inDir(o.Dir, err)
	}
	slog.Info("optimize2", "dir", o.Dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))

	var fileAssets []codegen.FileAsset
	for _, fa := range optCfg.FileAssets {
		fileAssets = append(fileAssets, codegen.FileAsset{SrcPath: fa.SrcPath, OutPath: fa.OutPath, Data: fa.Data})
	}

	// A backend follows references by hand, so every body the build names is
	// its own before one starts.
	ir.ResolveLists(tpkg)
	if target.Lang == "go" {
		golang.SettleTypeNames(tpkg, target.Output != nil && target.Output.Library)
	}
	start = time.Now()
	files, boilerplate, err := generate(o, tpkg, target, fileAssets, optCfg)
	if err != nil {
		return Result{}, err
	}
	slog.Info("codegen", "dir", o.Dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))

	for name, data := range emitted {
		if _, dup := files[name]; dup {
			return Result{}, fmt.Errorf("%s: an emitted family writes %s, which the %s platform also generates", o.Dir, name, target.Platform)
		}
		files[name] = data
	}
	return Result{Target: target, Pkg: tpkg, Files: files, Boilerplate: boilerplate, Warnings: optCfg.Warnings}, nil
}

// inDir places err in dir, unless it already says where it happened.
func inDir(dir string, err error) error {
	var d ir.Diagnostic
	if errors.As(err, &d) && d.Pos.IsValid() {
		return err
	}
	return fmt.Errorf("%s: %w", dir, err)
}

func generate(o Options, pkg *ir.Package, target Target, fileAssets []codegen.FileAsset, optCfg *optimize.Config) (map[string][]byte, map[string]bool, error) {
	lang := codegen.LookupLang(target.Lang)
	plat := codegen.LookupPlatform(target.Platform)

	if !slices.Contains(plat.SupportedLangs(), target.Lang) {
		return nil, nil, fmt.Errorf("%s: platform %q does not support language %q (supported: %v)", o.Name, target.Platform, target.Lang, plat.SupportedLangs())
	}

	if err := Refuse(pkg, target); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", o.Name, err)
	}

	projectFS := o.ProjectFS
	if projectFS == nil {
		projectFS = ProjectFS(filepath.Dir(o.Name))
	}

	req := &codegen.Request{
		Pkg:        pkg,
		Lang:       lang,
		Options:    target.Options,
		Source:     filepath.Base(o.Name),
		FileAssets: fileAssets,
		ProjectFS:  projectFS,
		Maps:       optionBool(pkg, target.Options, "maps"),
		OutDir:     o.OutDir,
	}
	req.Fold = func() codegen.Fold { return optimize.NewFold(pkg, optCfg) }
	mem := codegen.NewMemSink()
	if err := codegen.Generate(plat, req, mem); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", o.Name, err)
	}
	files := mem.Files()
	return files, mem.Boilerplate(), nil
}

// PrepareTarget is what target's options make of pkg before it is optimized:
// the root a harness renders, no tests for a build that runs none, and C called
// as Go's `cgo` option says (ApplyCgo). Before
// optimize, not after: the root decides what the inliner flattens into what,
// so the isolation has to be in place before anything moves. `sngl dump` does
// the same, or it lowers a tree no build makes.
func PrepareTarget(pkg *ir.Package, target Target) {
	IsolateRootComponent(pkg, codegen.OptionString(target.Options, "rootComponent"))
	if !optionBool(pkg, target.Options, "test") && !IsInterpreted(target) {
		dropTests(pkg)
	}
	ApplyCgo(pkg, target)
}

// LowerOptions is what lower.Lower is handed for target on plat.
func LowerOptions(pkg *ir.Package, target Target, plat codegen.PlatformGenerator) lower.Options {
	return lower.Options{
		Platform:        target.Platform,
		Language:        target.Lang,
		RootComponent:   codegen.OptionString(target.Options, "rootComponent"),
		Tests:           optionBool(pkg, target.Options, "test"),
		ClaimsIntrinsic: codegen.ClaimsIntrinsicFunc(plat),
		RendersNative:   codegen.RendersNativeFunc(plat),
		CalledEntries:   codegen.CalledEntriesFunc(plat, target.Lang, target.Options),
	}
}

// IsolateRootComponent makes comp the program's only entry point, and is what
// the "rootComponent" option means: a harness renders the component it names
// rather than the program around it. Left in place, the inliner flattens that
// component into the program's own root and renames its state per instance, so
// the Model carries `n__inst0` where a test asks for `n` (#136).
//
// A name no component answers to is left alone: the option is a request.
func IsolateRootComponent(pkg *ir.Package, comp string) {
	if comp == "" || pkg == nil {
		return
	}
	if !slices.ContainsFunc(pkg.Components, func(c *ir.Component) bool { return c.Name == comp }) {
		return
	}
	pkg.Body = nil
	// Recorded rather than left implicit: with the body gone, this is the
	// only thing left that says which declaration the program renders, and
	// AnalyzeCommon runs from the package alone.
	pkg.RootComponent = comp
	for _, c := range pkg.Components {
		if c.Name == comp {
			bindRootProps(pkg, c)
		}
	}
}

// bindRootProps makes each prop of a component rendered with no call site a
// var of it holding the prop's default, or its type's zero where nothing
// supplies one, as the interpreter's mount binds it. One that renders itself
// is left alone: its own call sites bind the props, and a var there is state
// a recursion has nowhere to keep.
func bindRootProps(pkg *ir.Package, comp *ir.Component) {
	if rendersItself(pkg, comp) {
		return
	}
	vars := map[ir.Symbol]*ir.Var{}
	var bound []*ir.Var
	for p := range comp.ValueProps() {
		if p.Sym == nil {
			continue
		}
		init := p.Default
		if init == nil {
			init = ir.ZeroExpr(p.Holds())
		} else {
			init = ir.CloneExprSharingDecls(init)
		}
		v := &ir.Var{Type: p.Holds(), Init: init, IsConst: p.Const}
		v.Name = p.Name
		v.Pkg = comp.Pkg
		vars[p.Sym] = v
		bound = append(bound, v)
	}
	if len(vars) == 0 {
		return
	}
	// Ahead of the component's own, whose initializers may read them.
	comp.Vars = append(bound, comp.Vars...)
	comp.Props = slices.Collect(comp.Events())
	_ = ir.Walk(comp, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && id.Sym.In(pkg) != nil {
			if v, ok := vars[id.Sym.In(pkg)]; ok {
				id.Sym = ir.SymRef(v)
			}
		}
		return nil
	})
}

// rendersItself reports whether comp renders an instance of itself, directly
// or through the components it renders.
func rendersItself(pkg *ir.Package, comp *ir.Component) bool {
	seen := map[*ir.Component]bool{}
	work := []*ir.Component{comp}
	for len(work) > 0 {
		c := work[len(work)-1]
		work = work[:len(work)-1]
		found := false
		_ = ir.Walk(c, func(n ir.Node) error {
			inst, ok := n.(*ir.NodeInst)
			if !ok || inst.Component.In(pkg) == nil {
				return nil
			}
			if inst.Component.In(pkg) == comp {
				found = true
				return ir.SkipAll
			}
			if !seen[inst.Component.In(pkg)] {
				seen[inst.Component.In(pkg)] = true
				work = append(work, inst.Component.In(pkg))
			}
			return nil
		})
		if found {
			return true
		}
	}
	return false
}

// dropTests takes a build's test functions out of a package built to ship.
// No target emits one, but each was a root of the optimizer's shake, so what
// only a test called -- the Pokédex's `tackleAndGrowl`, its `lineOf` -- was
// emitted beside the program.
func dropTests(pkg *ir.Package) {
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(f *ir.Func) bool { return f != nil && f.IsTest })
}

// Refused is a program a target cannot build: it reaches something the
// target's language writes nothing for. A test run skips it, as it does a
// component the platform does not implement. It is the target declining a
// valid program (ir.Declined), which is how the pipeline fuzzer tells it
// from a fault.
type Refused struct {
	Target string // "platform/lang"
	Reason string
}

func (r *Refused) Error() string      { return r.Reason }
func (r *Refused) DeclinedBy() string { return r.Target }

// Refuse is the first reason pkg cannot be built for target, or nil.
func Refuse(pkg *ir.Package, target Target) error {
	if err := refuseGRPC(pkg, target); err != nil {
		return err
	}
	return refuseSQL(pkg, target)
}

// refuseSQL refuses a program running a sngl:sql statement on a language
// whose generator writes none, and on Kotlin one written for an engine but
// SQLite, the one android carries.
func refuseSQL(pkg *ir.Package, target Target) error {
	implemented := codegen.LangImplements(target.Lang, ir.SQLQueryIntrinsic)
	var err error
	reachedCalls(pkg, func(c *ir.Call) {
		if err != nil || !ir.IsSQL(c.Func.In(pkg)) {
			return
		}
		switch {
		case !implemented:
			err = &Refused{target.Platform + "/" + target.Lang, fmt.Sprintf("the program queries a database, which %s/%s cannot yet: only the Go targets and android can", target.Platform, target.Lang)}
		case target.Lang == "kotlin" && ir.SQLEngine(c) != "" && ir.SQLEngine(c) != "sqlite":
			err = &Refused{target.Platform + "/" + target.Lang, fmt.Sprintf("the program queries %s, and %s/%s reaches SQLite alone", ir.SQLEngine(c), target.Platform, target.Lang)}
		}
	})
	return err
}

// reachedCalls hands visit every call pkg makes, and every call made by a
// function or a component it reaches in another package: an imported
// package's statements are lowered into the program only later, and what a
// `sql:` import writes runs the program's queries there.
func reachedCalls(pkg *ir.Package, visit func(*ir.Call)) {
	seen := map[any]bool{}
	var walk func(root any)
	follow := func(x any) {
		if x == nil || seen[x] {
			return
		}
		walk(x)
	}
	walk = func(root any) {
		seen[root] = true
		_ = ir.Walk(root, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Call:
				visit(x)
				if x.Func.In(pkg) != nil {
					follow(x.Func.In(pkg))
				}
			case *ir.Ident:
				if f, ok := x.Sym.In(pkg).(*ir.Func); ok && f != nil {
					follow(f)
				}
			case *ir.NodeInst:
				if x.Component.In(pkg) != nil {
					follow(x.Component.In(pkg))
				}
			}
			return nil
		})
	}
	walk(pkg)
}

// refuseGRPC refuses a program calling a gRPC service, or making the
// async.queue only a gRPC call reads, on a language that writes neither yet,
// which would otherwise reach the generator with nothing to emit for it.
func refuseGRPC(pkg *ir.Package, target Target) error {
	if codegen.LangImplements(target.Lang, ir.GRPCCallIntrinsic) {
		return nil
	}
	var err error
	reachedCalls(pkg, func(c *ir.Call) {
		if err != nil || c.Func.In(pkg) == nil {
			return
		}
		switch {
		case ir.IsGRPC(c.Func.In(pkg)):
			err = &Refused{target.Platform + "/" + target.Lang, fmt.Sprintf("the program calls a gRPC service, which %s/%s cannot yet: only the Go targets and android can", target.Platform, target.Lang)}
		case strings.HasPrefix(c.Func.In(pkg).Intrinsic, "async.queue"):
			err = &Refused{target.Platform + "/" + target.Lang, fmt.Sprintf("the program makes an async.queue, which %s/%s cannot yet: only the Go targets and android can", target.Platform, target.Lang)}
		}
	})
	return err
}

// looseRendersNothing reports whether what is written outside the program's
// artifacts renders nothing: a root effect or timer is a lifetime of each
// artifact beside it, not a root of its own (ir.RendersNothing).
func looseRendersNothing(body []ir.Stmt) bool {
	e, ok := ir.RendersNothing(body)
	if !ok {
		return false
	}
	lit, isLit := e.(*ir.Literal)
	return isLit && lit.Value == "true"
}
