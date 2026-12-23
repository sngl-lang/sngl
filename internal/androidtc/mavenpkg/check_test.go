package mavenpkg_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	_ "duckfam.us/sngl/codegen/lang"
	_ "duckfam.us/sngl/codegen/platform"
	"duckfam.us/sngl/internal/androidtc/mavenpkg"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

// checks holds src, a package Source wrote, to the checker: the table says
// which component a tag is, what each prop holds and which have no default,
// and sngl:platform/android/manifest declares them, so the two agree only
// where what one writes the other accepts.
func checks(t *testing.T, name, src string) {
	t.Helper()
	fsys := fstest.MapFS{"library.sngl": &fstest.MapFile{Data: []byte(src)}}
	doc, err := build.ParsePackageFS(fsys)
	if err != nil {
		t.Fatalf("%s does not parse: %v\n%s", name, err, src)
	}
	if _, err := build.Check(doc, build.CheckConfig{Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true}); err != nil {
		t.Errorf("%s does not check: %v\n%s", name, err, src)
	}
}

// said is a value a prop of the kind holds that is not its default.
func said(a mavenpkg.AttrSpec, n int) string {
	switch a.Kind {
	case mavenpkg.Bool:
		return "true"
	case mavenpkg.Int:
		return strconv.Itoa(n + 1)
	}
	return a.Prop + strconv.Itoa(n)
}

// element is a declaration of the tag: with every prop said, or with only
// the ones the table says have no default.
func element(spec mavenpkg.TagSpec, every bool, n int) ir.ManifestElement {
	e := ir.ManifestElement{Tag: spec.Tag}
	for _, a := range spec.Attrs {
		if a.Build {
			continue // the build's, no primitive's prop
		}
		if every || a.Required {
			e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: a.Prop, Value: said(a, n)})
		}
	}
	return e
}

// Every tag of the table, with every prop and with as few as the table
// allows, is a package the checker accepts: a Kind or a Required that
// disagrees with manifest.sngl is a prop of another type, or one left unsaid.
func TestSourceChecksAgainstThePrimitives(t *testing.T) {
	for _, every := range []bool{true, false} {
		name := "fewest props"
		if every {
			name = "every prop"
		}
		t.Run(name, func(t *testing.T) {
			var els []ir.ManifestElement
			spec := func(tag string) mavenpkg.TagSpec {
				s, ok := mavenpkg.Spec(tag)
				if !ok {
					t.Fatalf("the table has no <%s>", tag)
				}
				return s
			}
			// A filter holds one of each of its children.
			filter := element(spec("intent-filter"), every, 1)
			for i, tag := range []string{"action", "category", "data"} {
				filter.Children = append(filter.Children, element(spec(tag), every, 2+i))
			}
			children := []ir.ManifestElement{element(spec("meta-data"), every, 0), filter}
			for i, spec := range mavenpkg.Tags() {
				switch spec.Tag {
				case "intent-filter", "action", "category", "data", "package", "intent":
					// Written only in a component, above.
					continue
				}
				e := element(spec, every, i)
				e.From = "g:a:1.0"
				switch spec.Tag {
				case "service", "provider", "receiver":
					e.Children = children
				case "queries":
					intent := ir.ManifestElement{Tag: "intent", Children: filter.Children}
					pkg, _ := mavenpkg.Spec("package")
					e.Children = []ir.ManifestElement{element(pkg, every, 5), intent}
				}
				els = append(els, e)
			}
			src, err := mavenpkg.Package{
				By:        "test",
				Component: "library",
				Doc:       "Every declaration.",
				Root:      "g:a:1.0",
				Libs:      []mavenpkg.Lib{{Coord: "g:a:1.0", SHA256: "none", JVM: true}, {Coord: "g:b:1.0", SHA256: "none"}},
				Elements:  els,
			}.Source()
			if err != nil {
				t.Fatal(err)
			}
			for _, spec := range mavenpkg.Tags() {
				if !strings.Contains(src, "manifest."+spec.Component+"(") && !strings.Contains(src, "manifest."+spec.Component+" {") {
					t.Errorf("the source declares no %s:\n%s", spec.Component, src)
				}
			}
			checks(t, "library.sngl", src)
		})
	}
}

// What the seven real manifests are written as checks too.
func TestGoldensCheck(t *testing.T) {
	files, err := filepath.Glob("testdata/*.golden")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 7 {
		t.Fatalf("%d goldens in testdata, want 7", len(files))
	}
	for _, file := range files {
		t.Run(strings.TrimSuffix(filepath.Base(file), ".golden"), func(t *testing.T) {
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(src), "\nnote: ") {
				t.Fatalf("%s holds a note, which is no source", file)
			}
			checks(t, filepath.Base(file), string(src))
		})
	}
}
