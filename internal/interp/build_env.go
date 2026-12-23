package interp

import (
	"fmt"
	"path/filepath"
	"sync"

	"duckfam.us/sngl/ir"
	goi18n "duckfam.us/sngl/pkg/go/i18n"
)

// BuildEnv creates an Env populated for evaluation in the scope of the given
// package and optional component. When compName is empty, only package-level
// consts/funcs are populated; when set, the named component's vars/consts/
// props/funcs are also seeded and env.Comp/BodyStmts are wired up.
// clock is what `time.now()` answers with, all the way down: a var initializer
// is evaluated here, before BuildEnv returns, so a caller that assigned the
// field afterwards had already read the wall clock. Nil is the wall clock.
func BuildEnv(pkg *ir.Package, compName string, clock Clock) (*Env, error) {
	return BuildSimulatedEnv(pkg, compName, clock, "")
}

// BuildBoundedEnv is BuildEnv for the package scope alone, with each loop and
// run of tail calls held to n turns (SetMaxIterations) -- set before the
// package's initializers run, since one of them may be the loop that never
// ends, which ran ten million turns while the optimizer built an env to fold
// with. A number becomes text as language's runtime writes it (opeval.Text).
func BuildBoundedEnv(pkg *ir.Package, n int, language string) *Env {
	env := newPackageEnv(pkg, language)
	env.maxIterations = n
	seedPackageState(env, pkg)
	return env
}

// BuildSimulatedEnv is BuildEnv for a package PrepareFor specialized for
// platform, whose natives it stubs: each call answers a zero value, or a fresh
// handle where it returns an owned type, and does with its arguments what the
// declaration says. Set before the initializers run, for the reason clock is.
func BuildSimulatedEnv(pkg *ir.Package, compName string, clock Clock, platform string) (*Env, error) {
	return buildEnv(pkg, compName, clock, platform, true)
}

// BuildTestEnv is BuildSimulatedEnv for the component a test takes, whose
// props and vars are left for the test's mount to initialize
// (InitComponentState): what the test sets up first is what they start
// from, and an initializer run twice would open what it owns twice.
func BuildTestEnv(pkg *ir.Package, compName string, clock Clock, platform string) (*Env, error) {
	return buildEnv(pkg, compName, clock, platform, false)
}

func buildEnv(pkg *ir.Package, compName string, clock Clock, platform string, initState bool) (*Env, error) {
	env := newPackageEnv(pkg, "")
	env.Clock = clock
	env.owned().simulated = platform
	if compName == "" {
		seedPackageState(env, pkg)
		return env, nil
	}

	comp := FindComponent(pkg, compName)
	if comp == nil {
		return nil, fmt.Errorf("component %q not found", compName)
	}

	// Seed package-level vars and consts so component bodies and any nested
	// child components can read/write global state. A component-local
	// declaration of the same name is a different symbol, so it binds
	// separately rather than overwriting.
	seedPackageState(env, pkg)

	if initState {
		InitComponentState(env, comp, nil)
	}
	env.Comp = comp
	env.BodyStmts = comp.Stmts
	return env, nil
}

// InitComponentState binds comp's props and vars in env, in order, each to
// what it starts from, but for those preset holds: a test's write ahead of
// the mount set them. Rendered with no call site, so a prop nothing supplies
// starts from its type's zero, as an unbound two-way prop's cell does.
func InitComponentState(env *Env, comp *ir.Component, preset map[ir.Symbol]bool) {
	for p := range comp.ValueProps() {
		if preset[p.Sym] {
			continue
		}
		init := p.Default
		if init == nil {
			init = ir.ZeroExpr(p.Holds())
		}
		env.Set(p.Sym, evalInit(env, init))
	}
	for _, v := range comp.Vars {
		if preset[v] {
			continue
		}
		env.Set(v, evalInit(env, v.Init))
	}
}

// BuildProgramEnv creates an Env for running pkg as a program: its package
// state seeded, and its package body as what mounts.
func BuildProgramEnv(pkg *ir.Package, clock Clock) *Env {
	ir.InstallOverlay(pkg)
	env := newPackageEnv(pkg, "")
	env.Clock = clock
	seedPackageState(env, pkg)
	env.BodyStmts = pkg.Body
	return env
}

// seedPackageState binds the package's vars and consts, each initialized
// once, and before them those of every package the program wrote that it
// imports: their initializers run first, and a var bound nowhere was
// re-evaluated at every read and could not be assigned.
func seedPackageState(env *Env, pkg *ir.Package) {
	seen := map[*ir.Package]bool{pkg: true}
	var imported func(p *ir.Package)
	imported = func(p *ir.Package) {
		for _, imp := range p.Imports {
			if imp == nil || imp.Pkg == nil || imp.Pkg.Library || seen[imp.Pkg] {
				continue
			}
			seen[imp.Pkg] = true
			imported(imp.Pkg)
			seedOwnState(env, imp.Pkg)
		}
	}
	imported(pkg)
	seedOwnState(env, pkg)
}

func seedOwnState(env *Env, pkg *ir.Package) {
	for _, v := range pkg.Vars {
		env.Set(v, evalInit(env, v.Init))
	}
	for _, c := range pkg.Consts {
		env.Set(c, evalInit(env, c.Init))
	}
}

func newPackageEnv(pkg *ir.Package, language string) *Env {
	env := NewEnv()
	env.language = language
	env.Pkg = pkg
	env.Units = buildUnitTables(pkg)

	// Seed context defaults so ContextRead expressions evaluate to their
	// declared default values before any t.setContext() override is applied.
	if len(pkg.Contexts) > 0 {
		env.ContextVals = make(map[*ir.Context]any, len(pkg.Contexts))
		for _, ctx := range pkg.Contexts {
			if ctx.Default != nil {
				v, err := env.Eval(ctx.Default)
				if err == nil {
					env.ContextVals[ctx] = v
					if ctx.Name == "locale" {
						if s, ok := v.(string); ok {
							env.Locale = s
						}
					}
				}
			}
		}
	}

	// An imported package's consts are seeded first, so a `calc.WIDTH` written
	// here resolves to the same value the imported code reads. They are bound
	// by symbol, so a name this package also declares still wins: its own
	// binding is written after.
	seedImportedConsts(env, pkg, map[*ir.Package]bool{})
	return env
}

// seedImportedConsts binds the consts of every package this one imports,
// transitively, so a const named through a namespace has a value at runtime.
// Depth first, so a package's own imports are seeded before it is.
func seedImportedConsts(env *Env, pkg *ir.Package, seen map[*ir.Package]bool) {
	if pkg == nil || seen[pkg] {
		return
	}
	seen[pkg] = true
	for _, imp := range pkg.Imports {
		if imp == nil || imp.Pkg == nil {
			continue
		}
		seedImportedConsts(env, imp.Pkg, seen)
		for _, c := range imp.Pkg.Consts {
			env.Set(c, evalInit(env, c.Init))
		}
	}
}

func evalInit(env *Env, expr ir.Expr) any {
	if expr == nil {
		return nil
	}
	v, err := env.Eval(expr)
	if err == nil {
		return copyOf(v, expr.ExprType())
	}
	return nil
}

func buildUnitTables(pkg *ir.Package) map[string]*unitTable {
	tables := map[string]*unitTable{}
	add := func(units []*ir.UnitDef) {
		for _, u := range units {
			t := buildUnitTableFromDef(u)
			for suffix := range t.Conversions {
				tables[suffix] = t
			}
		}
	}
	// Precedence, widest last: what the program declares, then what a dot
	// import lifted into its scope, then what an import holds under a name of
	// its own.
	addIfNew := func(units []*ir.UnitDef) {
		for _, u := range units {
			t := buildUnitTableFromDef(u)
			for suffix := range t.Conversions {
				if _, exists := tables[suffix]; !exists {
					tables[suffix] = t
				}
			}
		}
	}
	add(pkg.Units)
	if pkg.Symbols != nil {
		var found []*ir.UnitDef
		pkg.Symbols.EachSymbol(func(sym ir.Symbol) bool {
			if u, ok := sym.(*ir.UnitDef); ok {
				found = append(found, u)
			}
			return true
		})
		addIfNew(found)
	}
	// An aliased import binds a namespace, not the declarations inside it, so
	// the walk above never sees them: `import time "sngl:time"` left the
	// interpreter with no table for `ms`/`s`/`m`/`h` at all, and a duration
	// literal was then its own bare number -- `1m` and `60s` compared as 1
	// against 60 and reported unequal. A dot import worked, which is what hid
	// it.
	for _, imp := range pkg.Imports {
		if imp != nil && imp.Pkg != nil {
			addIfNew(imp.Pkg.Units)
		}
	}
	return tables
}

func buildUnitTableFromDef(u *ir.UnitDef) *unitTable {
	t := &unitTable{
		Decl:        u,
		Conversions: make(map[string]float64),
		BaseOf:      make(map[string]string),
	}
	if len(u.Suffixes) > 0 {
		t.Base = u.Suffixes[0].Name
	}
	for _, s := range u.Suffixes {
		t.Conversions[s.Name] = s.Factor
		t.BaseOf[s.Name] = s.BaseName
	}
	for _, b := range u.Bases() {
		t.Bases = append(t.Bases, b.Name)
	}
	return t
}

func propSym(comp *ir.Component, name string) ir.Symbol {
	if p := comp.PropNamed(name); p != nil && p.Sym != nil {
		return p.Sym
	}
	return nil
}

// FindComponent returns the named component or nil.
func FindComponent(pkg *ir.Package, name string) *ir.Component {
	for _, c := range pkg.Components {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// manifests holds each i18n.manifest.json read, by path: a test run builds a
// package env per test.
var manifests sync.Map // map[string]goi18n.Manifest

// manifestBeside is the i18n.manifest.json in the directory of the source at
// `path`, where every generator finds a package's manifest; nil where there is
// none, or no path. A manifest that does not parse is none, as an absent one
// is: the inlined templates answer.
func manifestBeside(path string) goi18n.Manifest {
	if path == "" {
		return nil
	}
	file := filepath.Join(filepath.Dir(path), "i18n.manifest.json")
	if m, ok := manifests.Load(file); ok {
		return m.(goi18n.Manifest)
	}
	m, err := goi18n.LoadManifestFromFile(file)
	if err != nil {
		m = nil
	}
	manifests.Store(file, m)
	return m
}
