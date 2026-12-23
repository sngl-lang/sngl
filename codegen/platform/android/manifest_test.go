package android

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenpkg"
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

// filter is an <intent-filter> holding an <action> of each name.
func filter(actions ...string) ir.ManifestElement {
	f := ir.ManifestElement{Tag: "intent-filter"}
	for _, a := range actions {
		f.Children = append(f.Children, el("action", "", "name", a))
	}
	return f
}

// withChildren is e holding children.
func withChildren(e ir.ManifestElement, children ...ir.ManifestElement) ir.ManifestElement {
	e.Children = children
	return e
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

// TestManifestShapeDeclines declines what no manifest holds, each as an
// ir.Declined: an element the table does not know, an intent filter of
// nothing, a child a component does not hold, and a child of a leaf.
func TestManifestShapeDeclines(t *testing.T) {
	within := func(parent ir.ManifestElement, child ir.ManifestElement) ir.ManifestElement {
		parent.Children = []ir.ManifestElement{child}
		return parent
	}
	for want, e := range map[string]ir.ManifestElement{
		"<gadget> is no element a manifest declaration is written as":                       el("gadget", "", "name", "g"),
		"an <intent-filter> is written in the provider, receiver or service it is of":       filter("a"),
		"a <provider> holds a <meta-data> or an <intent-filter>, not a <uses-permission>":   within(el("provider", "", "name", "p"), el("uses-permission", "", "name", "u")),
		"a <meta-data> holds no other declaration":                                          within(el("meta-data", "", "name", "m"), el("meta-data", "", "name", "n")),
		"an <action> is written in the <intent-filter> it is of":                            el("action", "", "name", "a"),
		"a <data> holds no other declaration":                                               within(el("receiver", "", "name", "r"), withChildren(filter(), el("action", "", "name", "a"), within(el("data", "", "scheme", "s"), el("action", "", "name", "b")))),
		"an <intent-filter> holds an <action>, a <category> or a <data>, not a <meta-data>": within(el("receiver", "", "name", "r"), withChildren(filter(), el("action", "", "name", "a"), el("meta-data", "", "name", "m"))),
		"an <intent-filter> names one <action> or more":                                     within(el("receiver", "", "name", "r"), withChildren(filter(), el("category", "", "name", "c"))),
	} {
		pkg := &ir.Package{}
		pkg.Reached.Manifest = []ir.ManifestElement{e}
		_, err := manifestElements(pkg, Config{Package: "test.sngl.app"}.withDefaults())
		if _, ok := errors.AsType[ir.Declined](err); !ok || !strings.Contains(err.Error(), want) {
			t.Errorf("want a decline saying %q, got %v", want, err)
		}
	}
	held := within(el("receiver", "", "name", "r"), withChildren(filter(), el("action", "", "name", "a"), el("category", "", "name", "c"), el("data", "", "scheme", "s")))
	if err := checkManifestShape([]ir.ManifestElement{held, el("meta-data", "", "name", "m")}, ""); err != nil {
		t.Errorf("a receiver holding an intent filter is declined: %v", err)
	}
}

// TestIntentFilterIsItsContent makes one entry of two filters of one
// content, keeps two that differ, and writes a filter's children each a line,
// actions, then categories, then data.
func TestIntentFilterIsItsContent(t *testing.T) {
	ac := func(category string) ir.ManifestElement {
		return withChildren(filter(), el("action", "", "name", "A"), el("category", "", "name", category))
	}
	r := el("receiver", "", "name", "r")
	got, err := mergeManifest([]ir.ManifestElement{withChildren(r, ac("C")), withChildren(r, ac("C"))})
	if err != nil || len(got) != 1 || len(got[0].Children) != 1 {
		t.Errorf("two filters of one content: %+v (%v), want one receiver holding one", got, err)
	}
	got, err = mergeManifest([]ir.ManifestElement{withChildren(r, ac("C"), ac("D"))})
	if err != nil || len(got) != 1 || len(got[0].Children) != 2 {
		t.Errorf("two filters that differ: %+v (%v), want one receiver holding two", got, err)
	}
	view := withChildren(ir.ManifestElement{Tag: "intent-filter"},
		el("data", "", "scheme", "https"),
		el("category", "", "name", "DEFAULT"),
		el("data", "", "host", "example.com"),
		el("action", "", "name", "VIEW"),
		el("category", "", "name", "BROWSABLE"),
	)
	els := []ir.ManifestElement{withChildren(el("receiver", "", "name", ".R"), view)}
	if err := checkManifestShape(els, ""); err != nil {
		t.Fatal(err)
	}
	sortManifest(els)
	var b strings.Builder
	writeManifestElement(&b, els[0], "us.x", "        ")
	want := `
        <receiver
            android:name=".R"
            android:exported="false">
            <intent-filter>
                <action android:name="VIEW" />
                <category android:name="BROWSABLE" />
                <category android:name="DEFAULT" />
                <data android:host="example.com" />
                <data android:scheme="https" />
            </intent-filter>
        </receiver>`
	if b.String() != want {
		t.Errorf("wrote:%s\nwant:%s", b.String(), want)
	}
}

// sortManifestAllocs is what sortManifest allocates sorting n intent filters,
// each an action and a category, written in reverse of their order.
func sortManifestAllocs(t *testing.T, n int) float64 {
	t.Helper()
	orig := make([]ir.ManifestElement, n)
	for i := range orig {
		name := fmt.Sprintf("a%03d", n-i)
		orig[i] = withChildren(filter(), el("category", "", "name", "C"), el("action", "", "name", name))
	}
	els := make([]ir.ManifestElement, n)
	return testing.AllocsPerRun(20, func() {
		copy(els, orig)
		sortManifest(els)
	})
}

// sortManifest computes each element's identity once, not on every
// comparison: an intent filter's identity sorts and joins its children's, and
// a comparator computing it allocated O(n log n) times per build.
func TestSortManifestKeysOnce(t *testing.T) {
	for _, n := range []int{16, 64} {
		// Per filter: its children's key slice, the action's and category's
		// identities, then the filter's: its children's identities, their
		// slice and the join. Plus the top level's key slice.
		const perFilter = 7
		got := sortManifestAllocs(t, n)
		t.Logf("sorting %d filters: %.0f allocations", n, got)
		if got > float64(perFilter*n+1) {
			t.Errorf("sorting %d filters allocates %.0f times, want at most %d", n, got, perFilter*n+1)
		}
	}
}

// TestMergeManifestNamesAMark says of the side a mark declared, which is
// written at no node, that a mark declared it.
func TestMergeManifestNamesAMark(t *testing.T) {
	at := el("service", "", "name", "s", "exported", "true")
	at.Pos.File, at.Pos.Line, at.Pos.Column = "a.sngl", 3, 5
	_, err := mergeManifest([]ir.ManifestElement{el("service", "", "name", "s", "exported", "false"), at})
	want := `<service android:name="s">: exported is "false" declared by #[android.service] and "true" at a.sngl:3:5; a manifest entry says one`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("want %q, got %v", want, err)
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
		// The program's, among what the toolchain's own libraries declare.
		names := slices.DeleteFunc(elementNames(got), func(n string) bool { return !slices.Contains([]string{"r1", "r2", "r3"}, n) })
		if !slices.Equal(names, tc.want) {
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

// TestMergeManifestTakesTheProgramsWord takes what the program wrote over
// what a library's manifest says of the same entry, whichever was found
// first, as an app's manifest stands over a library's: no decline. What
// only the library says stays.
func TestMergeManifestTakesTheProgramsWord(t *testing.T) {
	lib := ir.ManifestElement{Tag: "receiver", From: "g:a:1.0", Attrs: attrs("name", "r", "exported", "true", "permission", "lib.P"), Children: []ir.ManifestElement{filter("a")}}
	own := el("receiver", "", "name", "r", "exported", "false", "permission", "")
	for name, els := range map[string][]ir.ManifestElement{
		"the library first": {lib, own},
		"the program first": {own, lib},
	} {
		got, err := mergeManifest(els)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(got) != 1 {
			t.Errorf("%s: merged into %d elements, want 1", name, len(got))
			continue
		}
		if e := got[0].Attr("exported"); e != "false" {
			t.Errorf("%s: exported is %q, want the program's false", name, e)
		}
		if p := got[0].Attr("permission"); p != "lib.P" {
			t.Errorf("%s: permission is %q, want the library's, which the program left unset", name, p)
		}
		if len(got[0].Children) != 1 {
			t.Errorf("%s: the entry holds %d children, want the library's one", name, len(got[0].Children))
		}
	}
	// A bool the node leaves out is not among its attributes (the reach
	// reads only the bools written), so it says nothing and the library's
	// stands; one it writes, false included, is the program's word.
	said := el("receiver", "g:a:1.0", "name", "r", "exported", "true", "enabled", "true", "permission", "lib.P", "directBootAware", "true")
	for _, tc := range []struct {
		name string
		own  ir.ManifestElement
		want map[string]string
	}{
		{"a node that says only the name", el("receiver", "", "name", "r", "enabled", "", "permission", ""),
			map[string]string{"exported": "true", "directBootAware": "true", "enabled": "true", "permission": "lib.P"}},
		{"a node that says exported=false", el("receiver", "", "name", "r", "exported", "false", "enabled", "", "permission", ""),
			map[string]string{"exported": "false", "directBootAware": "true", "enabled": "true", "permission": "lib.P"}},
	} {
		for _, els := range [][]ir.ManifestElement{{said, tc.own}, {tc.own, said}} {
			merged, err := mergeManifest(els)
			if err != nil || len(merged) != 1 {
				t.Fatalf("%s: %+v (%v)", tc.name, merged, err)
			}
			for prop, want := range tc.want {
				if got := merged[0].Attr(prop); got != want {
					t.Errorf("%s: %s is %q, want %q", tc.name, prop, got, want)
				}
			}
		}
	}
	// Two libraries of which one is silent on a bool are no clash.
	silent := el("provider", "g:b:1.0", "name", "p", "authority", "a")
	loud := el("provider", "g:c:1.0", "name", "p", "authority", "a", "multiprocess", "true")
	if merged, err := mergeManifest([]ir.ManifestElement{silent, loud}); err != nil || len(merged) != 1 || merged[0].Attr("multiprocess") != "true" {
		t.Errorf("a library silent on multiprocess and one saying true: %+v (%v), want one entry saying true", merged, err)
	}
	factory := func(name, from string) ir.ManifestElement { return el("application", from, "name", name) }
	got, err := mergeManifest([]ir.ManifestElement{factory("lib.F", "g:a:1.0"), factory("x.F", "")})
	if err != nil || len(got) != 1 || got[0].Attr("name") != "x.F" {
		t.Errorf("the application's factory is %+v (%v), want the program's x.F", got, err)
	}
}

// TestMergeManifestDeclinesTwoOfAKind still declines two libraries that
// disagree, and two declarations of the program's, naming both: a library
// by its coordinate.
func TestMergeManifestDeclinesTwoOfAKind(t *testing.T) {
	a, b := el("service", "g:a:1.0", "name", "s", "permission", "a"), el("service", "g:b:1.0", "name", "s", "permission", "b")
	_, err := mergeManifest([]ir.ManifestElement{a, b})
	want := `<service android:name="s">: permission is "a" declared by g:a:1.0 and "b" declared by g:b:1.0; a manifest entry says one`
	if _, ok := errors.AsType[ir.Declined](err); !ok || !strings.Contains(err.Error(), want) {
		t.Errorf("two libraries: want a decline saying %q, got %v", want, err)
	}
	// The program's word stands over both, and they no longer clash.
	own := el("service", "", "name", "s", "permission", "mine")
	for name, els := range map[string][]ir.ManifestElement{"last": {a, b, own}, "between": {a, own, b}, "first": {own, a, b}} {
		got, err := mergeManifest(els)
		if err != nil || len(got) != 1 || got[0].Attr("permission") != "mine" {
			t.Errorf("the program's %s: got %+v (%v), want its permission", name, got, err)
		}
	}
	x, y := el("service", "", "name", "s", "permission", "a"), el("service", "", "name", "s", "permission", "b")
	x.Pos.File, x.Pos.Line, x.Pos.Column = "a.sngl", 1, 1
	y.Pos.File, y.Pos.Line, y.Pos.Column = "a.sngl", 2, 1
	if _, err := mergeManifest([]ir.ManifestElement{x, y}); err == nil || !strings.Contains(err.Error(), `"a" at a.sngl:1:1 and "b" at a.sngl:2:1`) {
		t.Errorf("two of the program's: want a decline naming both, got %v", err)
	}
}

// TestToolchainManifestsAreManifests holds what resolvelibs recorded of the
// toolchain's libraries (androidtc.LibManifests) to what a hand-written
// declaration is held to: each library's are a shape a manifest holds, and
// every attribute is one its tag has.
func TestToolchainManifestsAreManifests(t *testing.T) {
	var check func(from string, els []ir.ManifestElement)
	check = func(from string, els []ir.ManifestElement) {
		for _, e := range els {
			spec, ok := mavenpkg.Spec(e.Tag)
			if !ok {
				continue // checkManifestShape says so
			}
			for _, a := range e.Attrs {
				if _, ok := spec.Attr(a.Name); !ok {
					t.Errorf("%s: a <%s> has no %s", from, e.Tag, a.Name)
				}
			}
			check(from, e.Children)
		}
	}
	if len(androidtc.LibManifests()) == 0 {
		t.Fatal("no library's manifest is recorded, so nothing is held")
	}
	for _, m := range androidtc.LibManifests() {
		from := m.Group + ":" + m.Module + ":" + m.Version
		if err := checkManifestShape(m.Elements, ""); err != nil {
			t.Errorf("%s: %v", from, err)
		}
		check(from, m.Elements)
	}
}

// TestManifestHoldsTheToolchains writes what the libraries a gradle-free
// build is built with declare, each combo its own versions' and once, and
// none of it in a Gradle build, whose libraries say their own.
func TestManifestHoldsTheToolchains(t *testing.T) {
	for _, tc := range []struct {
		toolchain string
		gradle    bool
	}{{"stable", false}, {"next", false}, {"stable", true}} {
		got, err := manifestElements(&ir.Package{}, Config{Package: "test.sngl.app", Toolchain: tc.toolchain, Gradle: &tc.gradle}.withDefaults())
		if err != nil {
			t.Fatalf("%s gradle=%t: %v", tc.toolchain, tc.gradle, err)
		}
		if tc.gradle {
			if len(got) != 0 {
				t.Errorf("a Gradle build declares %v", elementNames(got))
			}
			continue
		}
		var provider *ir.ManifestElement
		for i := range got {
			if got[i].Tag == "provider" && got[i].Attr("name") == "androidx.startup.InitializationProvider" {
				provider = &got[i]
			}
		}
		if provider == nil {
			t.Fatalf("%s: the manifest has no startup provider: %v", tc.toolchain, elementNames(got))
		}
		want := []string{"androidx.emoji2.text.EmojiCompatInitializer", "androidx.lifecycle.ProcessLifecycleInitializer", "androidx.profileinstaller.ProfileInstallerInitializer"}
		if names := elementNames(provider.Children); !slices.Equal(names, want) {
			t.Errorf("%s: the startup provider holds %v, want %v", tc.toolchain, names, want)
		}
	}
	// A program that raises a library past the table's version is built with
	// a library whose manifest nobody read: the table's entry for the old
	// version goes with its files, and the others stay.
	gradle := false
	pkg := &ir.Package{}
	pkg.Reached.Libraries = []ir.AndroidLibrary{declared("androidx.lifecycle:lifecycle-process:2.8.9", sumA)}
	got, err := manifestElements(pkg, Config{Package: "test.sngl.app", Gradle: &gradle}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	var initializers []string
	for _, e := range got {
		if e.Tag == "provider" {
			initializers = elementNames(e.Children)
		}
	}
	if want := []string{"androidx.emoji2.text.EmojiCompatInitializer", "androidx.profileinstaller.ProfileInstallerInitializer"}; !slices.Equal(initializers, want) {
		t.Errorf("with lifecycle-process raised, the startup provider holds %v, want %v", initializers, want)
	}
}

// The <application> is the build's columns joined with what the libraries
// say of it: the class first, then the factory a library names, one attribute
// each. A test's application is the test, which names none.
func TestApplicationElementJoinsTheBuilds(t *testing.T) {
	d := scaffoldData{
		Package: "us.x", AppName: "X", MinSdk: 26, TargetSdk: 35, Application: "CogFeed",
		Elements: []ir.ManifestElement{el("application", "androidx.core:core:1.13.1", "name", "androidx.core.app.CoreComponentFactory")},
	}
	const want = "\n    <application\n        android:name=\".CogFeed\"\n        android:appComponentFactory=\"androidx.core.app.CoreComponentFactory\"\n        android:theme=\"@style/Theme.App\"\n        android:allowBackup=\"true\""
	var b strings.Builder
	writeManifestXML(&b, d)
	if !strings.Contains(b.String(), want) {
		t.Errorf("want %q in:\n%s", want, b.String())
	}
	// cleartext is written after the factory and before the theme, only where set;
	// the theme, always, last of the columns, before allowBackup.
	d.Cleartext = true
	const wantClear = "\n    <application\n        android:name=\".CogFeed\"\n        android:appComponentFactory=\"androidx.core.app.CoreComponentFactory\"\n        android:usesCleartextTraffic=\"true\"\n        android:theme=\"@style/Theme.App\"\n        android:allowBackup=\"true\""
	b.Reset()
	writeManifestXML(&b, d)
	if !strings.Contains(b.String(), wantClear) {
		t.Errorf("want %q in:\n%s", wantClear, b.String())
	}
	d.Cleartext = false
	d.TestMode = true
	if slices.ContainsFunc(applicationElement(d).Attrs, func(a ir.ManifestAttr) bool { return a.Name == "class" }) {
		t.Errorf("a test's application names a class: %v", applicationElement(d).Attrs)
	}
}

// An activity's filters are written in it, an element each: Go's launcher is
// the MAIN/LAUNCHER filter, byte for byte what the manifest always said of
// the launcher (android_service_manifest.txt's want.xml).
func TestActivityFiltersAreWritten(t *testing.T) {
	d := scaffoldData{Package: "us.x", Activities: []ManifestActivity{goLauncher("MainActivity")}}
	const want = `
        <activity
            android:name=".MainActivity"
            android:exported="true">
            <intent-filter>
                <action android:name="android.intent.action.MAIN" />
                <category android:name="android.intent.category.LAUNCHER" />
            </intent-filter>
        </activity>`
	var b strings.Builder
	writeManifestXML(&b, d)
	if !strings.Contains(b.String(), want) {
		t.Errorf("want %q in:\n%s", want, b.String())
	}
	if !isLauncher(goLauncher("X").Filters) {
		t.Errorf("Go's launcher is no launcher")
	}
}

// A manifest lists every activity, each with what its own settings say.
func TestManifestListsActivities(t *testing.T) {
	d := scaffoldData{Package: "us.x", AppName: "X", MinSdk: 26, TargetSdk: 35, Application: "SnglApplication", Activities: []ManifestActivity{
		{Name: "Main", Exported: true, Filters: []ir.ManifestElement{launcherFilter()}},
		{Name: "Player", SupportsPictureInPicture: true, LaunchMode: "singleTask"},
	}}
	var b strings.Builder
	writeManifestXML(&b, d)
	got := b.String()
	if n := strings.Count(got, `android:name=".SnglApplication"`); n != 1 {
		t.Errorf("application named %d times in:\n%s", n, got)
	}
	const main = `
        <activity
            android:name=".Main"
            android:exported="true">
            <intent-filter>
                <action android:name="android.intent.action.MAIN" />
                <category android:name="android.intent.category.LAUNCHER" />
            </intent-filter>
        </activity>`
	const player = `
        <activity
            android:name=".Player"
            android:exported="false"
            android:supportsPictureInPicture="true"
            android:launchMode="singleTask">
        </activity>`
	if !strings.Contains(got, main) {
		t.Errorf("want %q in:\n%s", main, got)
	}
	if !strings.Contains(got, player) {
		t.Errorf("want %q in:\n%s", player, got)
	}
	if n := strings.Count(got, "android.intent.category.LAUNCHER"); n != 1 {
		t.Errorf("%d launcher categories, want 1", n)
	}
}

// An activity's entry is its mark's; the launcher takes the app's options
// where its mark left one unset, and no other activity does.
func TestManifestActivityDefaults(t *testing.T) {
	cfg := Config{LaunchMode: "singleTop", ConfigChanges: "orientation", SupportsPictureInPicture: true}
	launcher := func(o ir.ActivityOptions) *ir.HostClass {
		return &ir.HostClass{Name: "A", Kind: "activity", Filters: []ir.ManifestElement{launcherFilter()}, Activity: o}
	}
	a, err := manifestActivity(launcher(ir.ActivityOptions{}), nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if a.LaunchMode != "singleTop" || a.ConfigChanges != "orientation" || !a.SupportsPictureInPicture {
		t.Errorf("launcher with empty options: %+v", a)
	}
	a, _ = manifestActivity(launcher(ir.ActivityOptions{LaunchMode: "singleTask", ConfigChanges: "x"}), nil, cfg)
	if a.LaunchMode != "singleTask" {
		t.Errorf("a mark's launchMode lost: %q", a.LaunchMode)
	}
	if a.ConfigChanges != "x" {
		t.Errorf("a mark's configChanges lost: %q", a.ConfigChanges)
	}
	a, _ = manifestActivity(&ir.HostClass{Name: "B", Kind: "activity"}, nil, cfg)
	if a.LaunchMode != "" || a.ConfigChanges != "" || a.SupportsPictureInPicture || a.Exported {
		t.Errorf("a non-launcher took the app's options: %+v", a)
	}
	a, _ = manifestActivity(&ir.HostClass{Name: "C", Kind: "activity", Filters: []ir.ManifestElement{launcherFilter()}}, nil, Config{})
	if !a.Exported {
		t.Errorf("ExportedSet false with a filter is not exported")
	}
	a, _ = manifestActivity(launcher(ir.ActivityOptions{ExportedSet: true, Exported: false}), nil, cfg)
	if a.Exported {
		t.Errorf("exported=false with a filter is exported")
	}
	a, _ = manifestActivity(&ir.HostClass{Name: "D", Kind: "activity", Activity: ir.ActivityOptions{ExportedSet: true, Exported: true}}, nil, cfg)
	if !a.Exported {
		t.Errorf("exported=true without a filter is not exported")
	}
}
