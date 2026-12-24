package build_test

import (
	"os"
	"testing"

	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// TestCensusHoldsAcrossPasses builds programs with the constructs lowering
// skips passes for counted again after each pass that says it leaves the
// count standing: a pass adding one it did not name would have a later pass
// skipped that had work to do.
func TestCensusHoldsAcrossPasses(t *testing.T) {
	lower.CheckCensus = true
	defer func() { lower.CheckCensus = false }()
	for _, dir := range []string{"testdata/budget/hello", "testdata/budget/todo", "testdata/census"} {
		fsys := os.DirFS(dir)
		for _, plat := range []string{"html", "android", "fyne", "gtk4", "bubbletea", "win32"} {
			lang, plat, err := build.ResolveLangPlat("", plat)
			if err != nil {
				t.Fatal(err)
			}
			doc, err := build.ParsePackageFS(fsys)
			if err != nil {
				t.Fatal(err)
			}
			pkg, err := build.Check(doc, build.CheckConfig{Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true,
				Targets: []ir.StaticTarget{{Platform: plat, Language: lang}}})
			if err != nil {
				t.Fatalf("%s for %s: %v", dir, plat, err)
			}
			if _, err := build.Emit(pkg, build.Options{Name: "app.sngl", Dir: ".", OutDir: ".", ProjectFS: fsys, Lang: lang, Platform: plat, Main: true}); err != nil {
				t.Errorf("%s for %s: %v", dir, plat, err)
			}
		}
	}
}
