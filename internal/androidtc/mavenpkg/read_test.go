package mavenpkg

import (
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/ir"
)

var update = flag.Bool("update", false, "rewrite testdata/*.golden")

const small = `<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:tools="http://schemas.android.com/tools" package="lib.pkg">
  <uses-sdk android:minSdkVersion="28"/>
  <uses-permission android:name="p.ONE" android:maxSdkVersion="28"/>
  <application android:appComponentFactory="lib.pkg.Factory">
    <provider android:name="androidx.startup.InitializationProvider" android:authorities="${applicationId}.androidx-startup" android:exported="false" tools:node="merge">
      <meta-data android:name="lib.pkg.Init" android:value="androidx.startup"/>
    </provider>
    <receiver android:name=".Outer$Inner" android:exported="true" tools:targetApi="n">
      <intent-filter><action android:name="A"/><action android:name="B"/></intent-filter>
    </receiver>
    <service android:name="Bare" android:process=":remote"/>
    <activity android:name=".Shown"/>
  </application>
</manifest>`

// one is the element of tag in els, which holds exactly one.
func one(t *testing.T, els []ir.ManifestElement, tag string) ir.ManifestElement {
	t.Helper()
	var found []ir.ManifestElement
	for _, e := range els {
		if e.Tag == tag {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d <%s> elements, want 1: %+v", len(found), tag, els)
	}
	return found[0]
}

// filterOf is an <intent-filter> of one action and, where it is not "", one
// category, as Read spells one.
func filterOf(action, category string) ir.ManifestElement {
	f := ir.ManifestElement{Tag: "intent-filter", Children: []ir.ManifestElement{{Tag: "action", Attrs: attrs("name", action)}}}
	if category != "" {
		f.Children = append(f.Children, ir.ManifestElement{Tag: "category", Attrs: attrs("name", category)})
	}
	return f
}

func attrs(pairs ...string) []ir.ManifestAttr {
	var out []ir.ManifestAttr
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, ir.ManifestAttr{Name: pairs[i], Value: pairs[i+1]})
	}
	return out
}

func TestReadResolvesNames(t *testing.T) {
	els, notes, err := Read([]byte(small), "g:a:1.0")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range els {
		if e.From != "g:a:1.0" {
			t.Errorf("<%s> is from %q, want g:a:1.0", e.Tag, e.From)
		}
		for _, c := range e.Children {
			if c.From != "" {
				t.Errorf("a <%s> in a <%s> is from %q, want none", c.Tag, e.Tag, c.From)
			}
		}
	}
	if len(els) != 4 {
		t.Errorf("%d elements, want 4: %+v", len(els), els)
	}
	receiver := one(t, els, "receiver")
	if got := receiver.Attr("name"); got != "lib.pkg.Outer$Inner" {
		t.Errorf("receiver name = %q", got)
	}
	if got := receiver.Attr("exported"); got != "true" {
		t.Errorf("receiver exported = %q", got)
	}
	wantFilters := []ir.ManifestElement{
		filterOf("A", ""),
		filterOf("B", ""),
	}
	if !slices.EqualFunc(receiver.Children, wantFilters, sameElement) {
		t.Errorf("receiver children = %+v, want %+v", receiver.Children, wantFilters)
	}
	provider := one(t, els, "provider")
	if got := provider.Attr("name"); got != "androidx.startup.InitializationProvider" {
		t.Errorf("provider name = %q", got)
	}
	if got := provider.Attr("authority"); got != "${applicationId}.androidx-startup" {
		t.Errorf("provider authority = %q", got)
	}
	wantMeta := []ir.ManifestElement{{Tag: "meta-data", Attrs: attrs("name", "lib.pkg.Init", "value", "androidx.startup")}}
	if !slices.EqualFunc(provider.Children, wantMeta, sameElement) {
		t.Errorf("provider children = %+v, want %+v", provider.Children, wantMeta)
	}
	permission := one(t, els, "uses-permission")
	if permission.Attr("name") != "p.ONE" || permission.Attr("maxSdk") != "28" {
		t.Errorf("uses-permission = %+v", permission)
	}
	if got := one(t, els, "application").Attr("name"); got != "lib.pkg.Factory" {
		t.Errorf("application name = %q", got)
	}
	wantNotes := []string{
		"g:a:1.0: declares minSdkVersion 28, above 26",
		`g:a:1.0: left out android:process on <service android:name="lib.pkg.Bare">`,
		`g:a:1.0: left out <activity android:name="lib.pkg.Shown">`,
	}
	if !slices.Equal(notes, wantNotes) {
		t.Errorf("notes:\n%s\nwant:\n%s", strings.Join(notes, "\n"), strings.Join(wantNotes, "\n"))
	}
}

func sameElement(a, b ir.ManifestElement) bool {
	return a.Tag == b.Tag && a.From == b.From && slices.Equal(a.Attrs, b.Attrs) && slices.EqualFunc(a.Children, b.Children, sameElement)
}

func TestReadLeavesOut(t *testing.T) {
	const head = `<manifest xmlns:android="http://schemas.android.com/apk/res/android" xmlns:tools="http://schemas.android.com/tools" package="x">`
	for _, tc := range []struct{ name, body, note string }{
		{"replace", `<application><provider android:name=".P" android:authorities="a" tools:node="replace"/></application>`,
			`tools:node="replace" on <provider android:name="x.P">`},
		{"placeholder", `<application><provider android:name=".P" android:authorities="${host}.p"/></application>`,
			`${host} in <provider android:name="x.P">`},
		{"placeholder in a child", `<application><provider android:name=".P" android:authorities="a"><meta-data android:name="n" android:value="${host}"/></provider></application>`,
			`${host} in <provider android:name="x.P">`},
		{"queries", `<queries><package android:name="other"/></queries>`,
			`<queries>`},
		{"filter with data", `<application><receiver android:name=".R"><intent-filter><action android:name="A"/><data android:scheme="https"/></intent-filter></receiver></application>`,
			`an <intent-filter> with <data> on <receiver android:name="x.R">`},
		{"filter with two categories", `<application><receiver android:name=".R"><intent-filter><action android:name="A"/><category android:name="C"/><category android:name="D"/></intent-filter></receiver></application>`,
			`an <intent-filter> with several categories on <receiver android:name="x.R">`},
		{"filter with no action", `<application><receiver android:name=".R"><intent-filter><category android:name="C"/></intent-filter></receiver></application>`,
			`an <intent-filter> with no <action> on <receiver android:name="x.R">`},
		{"attribute of a filter", `<application><receiver android:name=".R"><intent-filter android:priority="5"><action android:name="A"/></intent-filter></receiver></application>`,
			`android:priority on an <intent-filter> on <receiver android:name="x.R">`},
		{"attribute of the application", `<application android:appComponentFactory=".F" android:label="l"/>`,
			`android:label on <application>`},
		{"child with no row", `<application><provider android:name=".P" android:authorities="a"><grant-uri-permission android:path="/"/></provider></application>`,
			`<grant-uri-permission> in <provider android:name="x.P">`},
		{"attribute of a child", `<application><service android:name=".S"><meta-data android:name="n" android:foo="1"/></service></application>`,
			`android:foo on <meta-data android:name="n"> in <service android:name="x.S">`},
		{"a bool that is a resource", `<application><service android:name=".S" android:exported="@bool/open"/></application>`,
			`android:exported="@bool/open" on <service android:name="x.S">`},
		{"an int that is none", `<uses-permission android:name="p" android:maxSdkVersion="@integer/max"/>`,
			`android:maxSdkVersion="@integer/max" on <uses-permission android:name="p">`},
		{"provider of nothing", `<application><provider android:name=".P"/></application>`,
			`<provider android:name="x.P"> with no android:authorities`},
		{"permission of no level", `<permission android:name="x.P"/>`,
			`<permission android:name="x.P"> with no android:protectionLevel`},
		{"placeholder of the application", `<application android:appComponentFactory="${factory}"><service android:name=".S" android:process=":p"/></application>`,
			"${factory} in <application>\ng:a:1.0: left out android:process on <service android:name=\"x.S\">"},
		{"nameless", `<application><service android:exported="true"/></application>`,
			`<service> with no android:name`},
		{"element with a name and no row", `<uses-feature android:name="android.hardware.camera"/>`,
			`<uses-feature android:name="android.hardware.camera">`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			els, notes, err := Read([]byte(head+tc.body+`</manifest>`), "g:a:1.0")
			if err != nil {
				t.Fatal(err)
			}
			if len(els) != 0 {
				t.Errorf("elements = %+v, want none", els)
			}
			if want := strings.Split("g:a:1.0: left out "+tc.note, "\n"); !slices.Equal(notes, want) {
				t.Errorf("notes = %q, want %q", notes, want)
			}
		})
	}
}

// What is left out is one element: the ones beside it are read.
func TestReadKeepsTheRest(t *testing.T) {
	els, notes, err := Read([]byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="x">
  <application android:label="l">
    <service android:name=".Kept"/>
    <service android:name=".Dropped" android:process=":p"/>
    <meta-data android:name="top" android:resource="@xml/top"/>
  </application>
</manifest>`), "g:a:1.0")
	if err != nil {
		t.Fatal(err)
	}
	want := []ir.ManifestElement{
		{Tag: "service", From: "g:a:1.0", Attrs: attrs("name", "x.Kept")},
		{Tag: "meta-data", From: "g:a:1.0", Attrs: attrs("name", "top", "resource", "@xml/top")},
	}
	if !slices.EqualFunc(els, want, sameElement) {
		t.Errorf("elements = %+v, want %+v", els, want)
	}
	wantNotes := []string{
		"g:a:1.0: left out android:label on <application>",
		`g:a:1.0: left out android:process on <service android:name="x.Dropped">`,
	}
	if !slices.Equal(notes, wantNotes) {
		t.Errorf("notes = %q, want %q", notes, wantNotes)
	}
}

// A filter's actions are each a filter of its one category.
func TestReadSplitsAFilter(t *testing.T) {
	els, notes, err := Read([]byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="x">
  <uses-sdk android:minSdkVersion="26"/>
  <application>
    <service android:name=".S">
      <intent-filter><action android:name="A"/><category android:name="C"/><action android:name="B"/></intent-filter>
    </service>
  </application>
</manifest>`), "g:a:1.0")
	if err != nil || len(notes) != 0 {
		t.Fatalf("err = %v, notes = %q", err, notes)
	}
	want := []ir.ManifestElement{
		filterOf("A", "C"),
		filterOf("B", "C"),
	}
	if got := one(t, els, "service").Children; !slices.EqualFunc(got, want, sameElement) {
		t.Errorf("children = %+v, want %+v", got, want)
	}
}

// A minSdkVersion that is no number cannot be held to the app's, and says so.
func TestReadNotesAMinSdkThatIsNoNumber(t *testing.T) {
	els, notes, err := Read([]byte(`<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="x">
  <uses-sdk android:minSdkVersion="@integer/min"/>
  <uses-permission android:name="p"/>
</manifest>`), "g:a:1.0")
	if err != nil {
		t.Fatal(err)
	}
	if len(els) != 1 {
		t.Errorf("elements = %+v, want the permission", els)
	}
	if want := []string{`g:a:1.0: left out android:minSdkVersion="@integer/min" on <uses-sdk>`}; !slices.Equal(notes, want) {
		t.Errorf("notes = %q, want %q", notes, want)
	}
}

func TestReadDeclinesWhatIsNoManifest(t *testing.T) {
	for _, src := range []string{``, `<manifest`, `<resources/>`} {
		if _, _, err := Read([]byte(src), "g:a:1.0"); err == nil || !strings.Contains(err.Error(), "g:a:1.0") {
			t.Errorf("Read(%q) = %v, want an error naming the library", src, err)
		}
	}
}

// coords are the libraries whose manifests are testdata/*.xml.
var coords = map[string]string{
	"work-runtime-2.10.0":     "androidx.work:work-runtime:2.10.0",
	"room-runtime-2.6.1":      "androidx.room:room-runtime:2.6.1",
	"startup-runtime-1.1.1":   "androidx.startup:startup-runtime:1.1.1",
	"core-1.13.1":             "androidx.core:core:1.13.1",
	"emoji2-1.3.0":            "androidx.emoji2:emoji2:1.3.0",
	"lifecycle-process-2.8.3": "androidx.lifecycle:lifecycle-process:2.8.3",
	"profileinstaller-1.3.1":  "androidx.profileinstaller:profileinstaller:1.3.1",
}

func TestReadManifestGoldens(t *testing.T) {
	files, err := filepath.Glob("testdata/*.xml")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(coords) {
		t.Fatalf("%d manifests in testdata, want %d", len(files), len(coords))
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".xml")
		t.Run(name, func(t *testing.T) {
			coord, ok := coords[name]
			if !ok {
				t.Fatalf("no coordinate for %s", file)
			}
			manifest, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			els, notes, err := Read(manifest, coord)
			if err != nil {
				t.Fatal(err)
			}
			got, err := Package{By: "test", Component: "library", Root: coord, Elements: els}.Source()
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range notes {
				got += "note: " + n + "\n"
			}
			golden := strings.TrimSuffix(file, ".xml") + ".golden"
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("%s:\n%s\nwant:\n%s", golden, got, want)
			}
		})
	}
}
