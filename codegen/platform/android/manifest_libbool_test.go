package android

import (
	"strings"
	"testing"

	"duckfam.us/sngl/internal/androidtc/mavenpkg"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// libraryPackage is the component the maven: scheme writes for coord, whose
// AAR's manifest declares service x.S with attr (an XML attribute, or "" for
// none), renamed name so two stand in one file.
func libraryPackage(t *testing.T, name, coord, attr string) string {
	t.Helper()
	manifest := `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="lib.pkg"><application>` +
		`<service android:name="x.S" ` + attr + `/></application></manifest>`
	els, notes, err := mavenpkg.Read([]byte(manifest), coord)
	if err != nil || len(notes) != 0 {
		t.Fatalf("%s: %v %q", coord, err, notes)
	}
	src, err := mavenpkg.Package{By: "test", Component: "library", Root: coord,
		Libs: []mavenpkg.Lib{{Coord: coord, SHA256: strings.Repeat("a", 64)}}, Elements: els}.Source()
	if err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(src, "const component library")
	return "const component " + name + body
}

// manifestOf is what the manifest of a gradle-free build of the app holding
// components and rendering body says, or the build's decline.
func manifestOf(t *testing.T, components []string, body string) ([]ir.ManifestElement, error) {
	t.Helper()
	src := "import android \"sngl:platform/android\"\nimport manifest \"sngl:platform/android/manifest\"\nimport ui \"sngl:ui\"\n\n" +
		strings.Join(components, "\n") + "\nui.app {\n" + body + "    ui.text(value=\"x\")\n}\n"
	doc, err := parser.Parse("app.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, src)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true, Platforms: androidTarget(), Languages: androidLangs(), Targets: []ir.StaticTarget{{Platform: "android", Language: "kotlin"}}})
	if hasErrors(diags) {
		t.Fatalf("check: %s\n%s", firstError(diags), src)
	}
	b := ir.BuildOf(pkg, "android", "kotlin")
	ir.NoteReachedMarks(b, "android", "kotlin")
	gradle := false
	return manifestElements(b, Config{Package: "test.sngl.app", Gradle: &gradle}.withDefaults())
}

func exportedOf(els []ir.ManifestElement) (string, bool) {
	for _, e := range els {
		if e.Tag == "service" && e.Attr("name") == "x.S" {
			return e.Attr("exported"), true
		}
	}
	return "", false
}

// TestLibraryBoolsAreSaidAsTheirManifestsSay holds a library's bool to what
// its manifest wrote: an explicit false is said, as an explicit true is, so
// two libraries that disagree are declined as Gradle's merger declines them;
// a library silent on it says nothing; and a program node that does not
// write it leaves a library's false standing.
func TestLibraryBoolsAreSaidAsTheirManifestsSay(t *testing.T) {
	yes := libraryPackage(t, "libA", "g:a:1.0", `android:exported="true"`)
	no := libraryPackage(t, "libB", "g:b:1.0", `android:exported="false"`)
	silent := libraryPackage(t, "libC", "g:c:1.0", "")

	if els, err := manifestOf(t, []string{yes, no}, "    libA()\n    libB()\n"); err == nil {
		got, _ := exportedOf(els)
		t.Errorf("one library exports x.S and one un-exports it: merged to exported=%q, want a decline", got)
	} else if !strings.Contains(err.Error(), "exported is") {
		t.Errorf("one library exports x.S and one un-exports it: %v, want the clash", err)
	}

	els, err := manifestOf(t, []string{yes, silent}, "    libA()\n    libC()\n")
	if got, ok := exportedOf(els); err != nil || !ok || got != "true" {
		t.Errorf("one library exports x.S and one is silent: exported=%q (%v), want true", got, err)
	}

	program := "    libB()\n    manifest.application {\n        manifest.service(name=\"x.S\") {\n            manifest.metaData(name=\"m\", value=\"v\")\n        }\n    }\n"
	els, err = manifestOf(t, []string{no}, program)
	if got, ok := exportedOf(els); err != nil || !ok || got != "false" {
		t.Errorf("a library un-exports x.S and the program adds to it: exported=%q (%v), want false", got, err)
	}
}
