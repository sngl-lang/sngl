package android

import (
	"slices"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// lowerSrc is src parsed, checked and lowered for android, as compileSrcWith
// does before it generates: the build's package.
func lowerSrc(t *testing.T, src string) *ir.Package {
	t.Helper()
	doc, err := parser.Parse("app.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true, Platforms: androidTarget(), Languages: androidLangs(), Targets: []ir.StaticTarget{{Platform: "android", Language: "kotlin"}}})
	if hasErrors(diags) {
		t.Fatalf("check: %s", firstError(diags))
	}
	gen := &Generator{}
	kotlinLang := codegen.LookupLang("kotlin")
	pkg = ir.BuildOf(pkg, "android", "kotlin")
	if err := lower.DataFamilies(pkg, nil, nil); err != nil {
		t.Fatalf("data families: %v", err)
	}
	if err := lower.Lower(pkg, codegen.CapsOrNone(kotlinLang.LanguageIdentifier(), gen.PlatformIdentifier()), lower.Options{Platform: gen.PlatformIdentifier(), RendersNative: codegen.RendersNativeFunc(gen)}); err != nil {
		t.Fatalf("lower: %v", err)
	}
	return pkg
}

const twoActivities = `import android "sngl:platform/android"
import kt "sngl:language/kotlin"
import ui "sngl:ui"

component hears ui.node {
    var left = 0

    #[kt.override("onUserLeaveHint")]
    func leaving() {
        left += 1
    }

    ui.text(value="left {left}")
}

component page ui.node {
    hears()
}

#[android.component(activity)]
#[android.launcher]
component main(surfaces ...component ui.surface) ui.surface {
    #[kt.self]
    var self android.ComponentActivity

    android.host(self) { android.theme { surfaces } }
}

#[android.component(activity)]
component player(surfaces ...component ui.surface) ui.surface {
    #[kt.self]
    var self android.ComponentActivity

    #[kt.override("onResume")]
    func resumed() {}

    surfaces
}

android.app #phone(package="us.x.two") {
    main { ui.window(title="home") { page() } }
    player { ui.window(title="video") { page() } }
}
`

// windowActivities is ir.ActivityOf of each top-level statement of pkg.Body
// holding a window (an android:Screen node), in order.
func windowActivities(pkg *ir.Package) []string {
	var out []string
	for _, s := range pkg.Body {
		holds := false
		ir.WalkView([]ir.Stmt{s}, func(x ir.Stmt) bool {
			if n, ok := x.(*ir.NodeInst); ok && n.Component.In(pkg) != nil && n.Component.In(pkg).Intrinsic == intrinsicNS+"Screen" {
				holds = true
			}
			return !holds
		})
		if holds {
			out = append(out, ir.ActivityOf(s))
		}
	}
	return out
}

func TestActivityRootsAreRecorded(t *testing.T) {
	pkg := lowerSrc(t, twoActivities)
	if got := windowActivities(pkg); !slices.Equal(got, []string{"Main", "Player"}) {
		t.Errorf("activities of the window roots: %q, want [Main Player]", got)
	}
	themes := 0
	ir.WalkView(pkg.Body, func(x ir.Stmt) bool {
		if n, ok := x.(*ir.NodeInst); ok && n.Component.In(pkg) != nil && n.Component.In(pkg).Name == "theme" && n.Component.In(pkg).PkgPath() != "" {
			themes++
			if got := ir.ActivityOf(n); got != "Main" {
				t.Errorf("the theme node is ActivityOf %q, want Main", got)
			}
		}
		return true
	})
	if themes != 1 {
		t.Errorf("theme nodes: %d, want 1", themes)
	}
}

// overrideFuncs is every func of pkg with a KtOverride: the package's and
// each component's.
func overrideFuncs(pkg *ir.Package) []*ir.Func {
	var out []*ir.Func
	add := func(fs []*ir.Func) {
		for _, f := range fs {
			if f != nil && f.KtOverride != "" {
				out = append(out, f)
			}
		}
	}
	add(pkg.Funcs)
	for _, c := range pkg.Components {
		if c != nil {
			add(c.Funcs)
		}
	}
	return out
}

// TestContentBesideAnActivityJoinsNone: a provider the program writes holds
// an activity's roots and content of no activity; the content is spliced on
// the round after the activity's, and its override is under none.
func TestContentBesideAnActivityJoinsNone(t *testing.T) {
	pkg := lowerSrc(t, `import android "sngl:platform/android"
import kt "sngl:language/kotlin"
import ui "sngl:ui"

component var tone string = "plain"

component hears ui.node {
    var left = 0

    #[kt.override("onUserLeaveHint")]
    func leaving() {
        left += 1
    }

    ui.text(value="left {left} {tone}")
}

component page ui.node {
    hears()
}

#[android.component(activity)]
#[android.launcher]
component main(surfaces ...component ui.surface) ui.surface {
    #[kt.self]
    var self android.ComponentActivity

    android.host(self) { android.theme { surfaces } }
}

android.app #phone(package="us.x.two") {
    tone("loud") {
        main { ui.window(title="home") { ui.text(value="home") } }
        ui.window(title="other") { page() }
    }
}
`)
	var leaving []string
	for _, f := range overrideFuncs(pkg) {
		if f.KtOverride == "onUserLeaveHint" {
			leaving = append(leaving, f.KtOverrideClass)
		}
	}
	if !slices.Equal(leaving, []string{""}) {
		t.Errorf("onUserLeaveHint classes: %q, want [\"\"]", leaving)
	}
}

func TestOverridesJoinTheirActivity(t *testing.T) {
	pkg := lowerSrc(t, twoActivities)
	var leaving, resumed []string
	for _, f := range overrideFuncs(pkg) {
		switch f.KtOverride {
		case "":
			continue
		case "onUserLeaveHint":
			leaving = append(leaving, f.KtOverrideClass)
		case "onResume":
			resumed = append(resumed, f.KtOverrideClass)
		}
		if f.KtOverrideClass == "" {
			t.Errorf("func %s overrides %s and joins no class", f.Name, f.KtOverride)
		}
	}
	slices.Sort(leaving)
	if !slices.Equal(leaving, []string{"Main", "Player"}) {
		t.Errorf("onUserLeaveHint classes: %q, want [Main Player]", leaving)
	}
	if !slices.Equal(resumed, []string{"Player"}) {
		t.Errorf("onResume classes: %q, want [Player]", resumed)
	}
}

func TestOneActivityRecordsItsRoots(t *testing.T) {
	pkg := lowerSrc(t, `import kt "sngl:language/kotlin"
import ui "sngl:ui"

component hears ui.node {
    var left = 0

    #[kt.override("onUserLeaveHint")]
    func leaving() {
        left += 1
    }

    ui.text(value="left {left}")
}

ui.app { hears() }
`)
	if got := windowActivities(pkg); !slices.Equal(got, []string{"MainActivity"}) {
		t.Errorf("activities of the window roots: %q, want [MainActivity]", got)
	}
}
