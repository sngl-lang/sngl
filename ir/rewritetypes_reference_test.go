package ir_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	_ "duckfam.us/sngl/codegen/lang"
	_ "duckfam.us/sngl/codegen/platform"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

// RewriteTypes steps through memory by offsets reflect worked out once per
// type; it hands its callback the types a walk through reflect does, as many
// times each, over what a build of each program holds.
func TestRewriteTypesVisitsAsReflectDoes(t *testing.T) {
	for _, dir := range []string{"../internal/build/testdata/budget/todo", "../examples/showcase"} {
		for _, plat := range []string{"html", "gtk4", "android"} {
			t.Run(filepath.Base(dir)+"/"+plat, func(t *testing.T) {
				var fsys fs.FS = os.DirFS(dir)
				lang, plat, err := build.ResolveLangPlat("", plat)
				if err != nil {
					t.Fatal(err)
				}
				doc, err := build.ParsePackageFS(fsys)
				if err != nil {
					t.Fatal(err)
				}
				pkg, err := build.Check(doc, build.CheckConfig{
					Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true,
					Targets: []ir.StaticTarget{{Platform: plat, Language: lang}},
				})
				if err != nil {
					t.Fatal(err)
				}
				results, err := build.Emit(pkg, build.Options{Name: "app.sngl", Dir: ".", OutDir: ".", ProjectFS: fsys, Lang: lang, Platform: plat, Main: true})
				if err != nil {
					t.Fatal(err)
				}
				for _, root := range []*ir.Package{ir.BuildOf(pkg, plat, lang), results[0].Pkg} {
					visits := func(walk func(any, func(*ir.Type) *ir.Type)) (seen []*ir.Type) {
						walk(root, func(t *ir.Type) *ir.Type { seen = append(seen, t); return nil })
						return seen
					}
					want, got := visits(ir.ReflectRewriteTypes), visits(ir.RewriteTypes)
					if len(want) < 100 {
						t.Fatalf("the reference visits %d types", len(want))
					}
					// A map is ranged over in no order, so the two are held to
					// the same visits rather than the same sequence.
					count := func(ts []*ir.Type) map[*ir.Type]int {
						m := map[*ir.Type]int{}
						for _, t := range ts {
							m[t]++
						}
						return m
					}
					w, g := count(want), count(got)
					if len(want) != len(got) || len(w) != len(g) || slices.ContainsFunc(want, func(t *ir.Type) bool { return w[t] != g[t] }) {
						t.Errorf("RewriteTypes visits %d types (%d distinct), the walk through reflect %d (%d)", len(got), len(g), len(want), len(w))
					}
				}
			})
		}
	}
}
