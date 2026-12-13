package build_test

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	_ "duckfam.us/sngl/codegen/lang"
	_ "duckfam.us/sngl/codegen/platform"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/testutil"
	"duckfam.us/sngl/ir"
)

// compileBudget builds testdata/budget/<dir> for plat, as TestAllocBudget
// does, and answers its files.
func compileBudget(dir, plat string) (map[string][]byte, error) {
	results, err := emitBudget(dir, plat)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, r := range results {
		maps.Copy(files, r.Files)
	}
	return files, nil
}

func emitBudget(dir, plat string) ([]build.Result, error) {
	var fsys fs.FS = os.DirFS("testdata/budget/" + dir)
	lang, plat, err := build.ResolveLangPlat("", plat)
	if err != nil {
		return nil, err
	}
	doc, err := build.ParsePackageFS(fsys)
	if err != nil {
		return nil, err
	}
	pkg, err := build.Check(doc, build.CheckConfig{
		Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true,
		Targets: []ir.StaticTarget{{Platform: plat, Language: lang}},
	})
	if err != nil {
		return nil, err
	}
	return build.Emit(pkg, build.Options{Name: "app.sngl", Dir: ".", OutDir: ".", ProjectFS: fsys, Lang: lang, Platform: plat, Main: true})
}

// libPackageTargets is each target package checker.LibPackage keeps for the
// process and a build reads its capabilities off (codegen.CapsFor).
var libPackageTargets = []struct{ platform, pkgs string }{
	{"html", "platform/html language/js"},
	{"android", "platform/android language/kotlin"},
	{"gtk4", "platform/gtk4 language/go"},
}

// A build leaves the packages checker.LibPackage keeps as it found them: they
// are one instance for the process, which no sweep marks, so a build that took
// a declaration of one for its own (ir.Of of an unmarked declaration) would
// write what the next build reads.
func TestBuildsDoNotWriteLibPackage(t *testing.T) {
	for _, target := range libPackageTargets {
		t.Run(target.platform, func(t *testing.T) {
			var pkgs []*ir.Package
			for name := range strings.FieldsSeq(target.pkgs) {
				p := checker.LibPackage(name)
				if p == nil {
					t.Fatalf("no package sngl:%s", name)
				}
				pkgs = append(pkgs, p)
			}
			// A first build, so that what a target makes once per process is
			// made.
			if _, err := compileBudget("todo", target.platform); err != nil {
				t.Fatal(err)
			}
			f := testutil.Fingerprinter{Skip: func(v reflect.Value) bool {
				return v.Type().Elem().PkgPath() == "duckfam.us/sngl/ast"
			}}
			before := f.Graph(pkgs)
			for _, dir := range []string{"hello", "todo"} {
				if _, err := compileBudget(dir, target.platform); err != nil {
					t.Fatal(err)
				}
			}
			if changed := before.Changed(f.Graph(pkgs)); len(changed) > 0 {
				t.Errorf("building for %s writes %d objects of the packages LibPackage keeps:\n%s", target.platform, len(changed), strings.Join(changed[:min(len(changed), 12)], "\n"))
			}
		})
	}
}

// Builds for one target run at once, each reading the protocol functions its
// lowering splices off the package checker.LibPackage keeps, which -race
// holds to writing none of it, and each builds what it builds alone.
func TestConcurrentBuildsShareLibPackage(t *testing.T) {
	for _, target := range libPackageTargets {
		t.Run(target.platform, func(t *testing.T) {
			dirs := []string{"hello", "todo"}
			const workers = 6
			got := make([][]map[string][]byte, workers)
			var wg sync.WaitGroup
			errs := make(chan error, workers*len(dirs))
			for w := range workers {
				wg.Go(func() {
					got[w] = make([]map[string][]byte, len(dirs))
					for k := range dirs {
						i := (w + k) % len(dirs)
						files, err := compileBudget(dirs[i], target.platform)
						if err != nil {
							errs <- fmt.Errorf("worker %d, %s: %v", w, dirs[i], err)
						}
						got[w][i] = files
					}
				})
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Error(err)
			}
			for i, dir := range dirs {
				want, err := compileBudget(dir, target.platform)
				if err != nil {
					t.Fatalf("%s alone: %v", dir, err)
				}
				for w := range workers {
					if got[w][i] != nil && !maps.EqualFunc(got[w][i], want, slices.Equal) {
						t.Errorf("worker %d built %s differently than a build alone", w, dir)
					}
				}
			}
		})
	}
}

// A build's lowered program names its own load of its target's packages and
// not the one checker.LibPackage keeps, which its capabilities were read off
// (codegen.CapsFor): what lowering splices of the platform's protocol -- the
// handle every node is held as, attach, contents -- is found again on the
// program's load (lower's programProtocol). A gtk4 build held LibPackage's
// Widget in 144 expressions, unmarked and so taken for its own, and cost a
// sixth more once a build of sngl:platform/gtk4 itself had swept that package.
//
// sngl:builtin is not asked about: ir.ListOf makes a list of the library
// published last (ir.Published), which is LibPackage's when its load was.
func TestBuildNamesItsOwnTargetPackages(t *testing.T) {
	for _, target := range libPackageTargets {
		t.Run(target.platform, func(t *testing.T) {
			var pkgs []*ir.Package
			for name := range strings.FieldsSeq(target.pkgs) {
				pkgs = append(pkgs, checker.LibPackage(name))
			}
			held := testutil.GraphOf(pkgs)
			results, err := emitBudget("todo", target.platform)
			if err != nil {
				t.Fatal(err)
			}
			found := map[string]int{}
			note := func(sym ir.Symbol) {
				v := reflect.ValueOf(sym)
				if sym == nil || v.IsNil() {
					return
				}
				d, ok := sym.(interface{ PkgPath() string })
				if _, in := held[v.Pointer()]; in && ok && d.PkgPath() != "sngl:builtin" {
					found[fmt.Sprintf("%T %s of %s", sym, sym.SymName(), d.PkgPath())]++
				}
			}
			for _, r := range results {
				_ = ir.Walk(r.Pkg, func(n ir.Node) error {
					if c, ok := n.(*ir.Call); ok {
						note(c.Func.In(r.Pkg))
					}
					if e, ok := n.(ir.Expr); ok {
						if ty := e.ExprType(); ty != nil {
							note(ty.Decl.In(r.Pkg))
						}
					}
					return nil
				})
			}
			for _, name := range slices.Sorted(maps.Keys(found)) {
				t.Errorf("the build names LibPackage's %s, %d times", name, found[name])
			}
		})
	}
}
