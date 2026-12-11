package android

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/ir"
)

// attrs is name, value, name, value, … as a manifest element's attributes.
func attrs(pairs ...string) []ir.ManifestAttr {
	var out []ir.ManifestAttr
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, ir.ManifestAttr{Name: pairs[i], Value: pairs[i+1]})
	}
	return out
}

func el(tag, from string, pairs ...string) ir.ManifestElement {
	return ir.ManifestElement{Tag: tag, From: from, Attrs: attrs(pairs...)}
}

func elementNames(els []ir.ManifestElement) []string {
	var out []string
	for _, e := range els {
		out = append(out, e.Attr("name"))
	}
	return out
}

// TestMergeManifest makes one entry of two that name one element: an
// attribute one of them left unset takes the other's value, and what each
// holds is held by the one.
func TestMergeManifest(t *testing.T) {
	got, err := mergeManifest([]ir.ManifestElement{
		{Tag: "provider", Attrs: attrs("name", "p", "authority", "a", "exported", "false", "enabled", ""), Children: []ir.ManifestElement{el("meta-data", "", "name", "one", "value", "v", "resource", "")}},
		{Tag: "provider", Attrs: attrs("name", "p", "authority", "a", "exported", "false", "enabled", "@bool/x"), Children: []ir.ManifestElement{el("meta-data", "", "name", "two", "value", "v", "resource", "")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("merged into %d elements, want 1: %+v", len(got), got)
	}
	if e := got[0].Attr("enabled"); e != "@bool/x" {
		t.Errorf("enabled is %q, want the one that was set", e)
	}
	if names := elementNames(got[0].Children); !slices.Equal(names, []string{"one", "two"}) {
		t.Errorf("children are %v, want [one two]", names)
	}
}

// TestMergeManifestDeclines declines two that say different things of one
// element, a bool as much as a string: no one entry says both.
func TestMergeManifestDeclines(t *testing.T) {
	for name, els := range map[string][]ir.ManifestElement{
		"exported":  {el("provider", "", "name", "p", "authority", "a", "exported", "false"), el("provider", "", "name", "p", "authority", "a", "exported", "true")},
		"authority": {el("provider", "", "name", "p", "authority", "a", "exported", "false"), el("provider", "", "name", "p", "authority", "b", "exported", "false")},
	} {
		_, err := mergeManifest(els)
		if _, ok := errors.AsType[ir.Declined](err); !ok {
			t.Errorf("%s: want a decline, got %v", name, err)
			continue
		}
		if !strings.Contains(err.Error(), `<provider android:name="p">: `+name+" is ") {
			t.Errorf("%s: the decline does not name the entry and the attribute: %v", name, err)
		}
	}
}

// TestManifestFollowsSelection writes a declaration a library brought only
// where the build is built with that library at that version, and a Gradle
// build, whose AARs say their own, writes only what was written by hand.
func TestManifestFollowsSelection(t *testing.T) {
	receiver := func(name, from string) ir.ManifestElement {
		return el("receiver", from, "name", name, "exported", "false", "enabled", "", "permission", "", "directBootAware", "false")
	}
	pkg := &ir.Package{}
	pkg.Reached.Manifest = []ir.ManifestElement{receiver("r1", "g:a:1.0"), receiver("r2", "g:a:1.1"), receiver("r3", "")}
	pkg.Reached.Libraries = []ir.AndroidLibrary{declared("g:a:1.0", sumA), declared("g:a:1.1", sumB)}
	for _, tc := range []struct {
		gradle bool
		want   []string
	}{
		{false, []string{"r2", "r3"}},
		{true, []string{"r3"}},
	} {
		got, err := manifestElements(pkg, Config{Package: "test.sngl.app", Gradle: &tc.gradle}.withDefaults())
		if err != nil {
			t.Fatalf("gradle=%t: %v", tc.gradle, err)
		}
		if names := elementNames(got); !slices.Equal(names, tc.want) {
			t.Errorf("gradle=%t: the manifest declares %v, want %v", tc.gradle, names, tc.want)
		}
	}
}

// TestWriteManifestElementEscapes writes a value as XML holds it, and
// ${applicationId} as the app's package.
func TestWriteManifestElementEscapes(t *testing.T) {
	var b strings.Builder
	writeManifestElement(&b, el("meta-data", "", "name", `a&b"c`, "value", "${applicationId}.x", "resource", ""), "us.x", "        ")
	want := "\n" + `        <meta-data android:name="a&amp;b&quot;c" android:value="us.x.x" />`
	if b.String() != want {
		t.Errorf("wrote %q, want %q", b.String(), want)
	}
}
