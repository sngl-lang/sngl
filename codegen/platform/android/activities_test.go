package android

import (
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/ast"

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
component main(surfaces ...component ui.surface) ui.surface {
    #[kt.self]
    var self android.ComponentActivity

    android.launcher()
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
component main(surfaces ...component ui.surface) ui.surface {
    #[kt.self]
    var self android.ComponentActivity

    android.launcher()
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

// TestOneActivityHasOneView: a build reaching one activity is cut into one
// view, MainScreen, which is what activityContent parts the body into, as it
// was before an app could show several.
func TestOneActivityHasOneView(t *testing.T) {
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
	var activities []*ir.HostClass
	for _, v := range pkg.Vars {
		if isActivitySelf(v) {
			activities = append(activities, v.SelfOf)
		}
	}
	if len(activities) != 1 {
		t.Fatalf("activities: %d, want 1", len(activities))
	}
	views, beside, err := activityViews(pkg, pkg.Body, activities, noLauncher, func(ir.Stmt) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	view, around, err := activityContent(pkg, pkg.Body)
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || len(beside) != 0 {
		t.Fatalf("views %d, beside %d; want one view and nothing beside", len(views), len(beside))
	}
	v := views[0]
	if v.Class != nil || v.Screen != "MainScreen" {
		t.Errorf("the view is of %v, composed as %q; want no class and MainScreen", v.Class, v.Screen)
	}
	if !slices.Equal(v.View, view) || !slices.Equal(v.Around, around) {
		t.Errorf("the view is not activityContent's: view %d/%d statements, around %d/%d nodes", len(v.View), len(view), len(v.Around), len(around))
	}
	if len(around) == 0 {
		t.Errorf("activityContent found nothing around the window; the test reads nothing")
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

// TestNothingIsDroppedBetweenActivities: with two activities, a statement of
// none that is no root effect is declined even where it draws nothing, and
// one with no position of its own is placed at the app's host.
func TestNothingIsDroppedBetweenActivities(t *testing.T) {
	pkg := &ir.Package{Outputs: []*ir.Output{{AST: &ast.VisualNode{Pos: ast.Pos{File: "app.sngl", Line: 7, Column: 1}}}}}
	activities := []*ir.HostClass{{Name: "Main", Component: "main"}, {Name: "Player", Component: "player"}}
	_, _, err := activityViews(pkg, []ir.Stmt{&ir.If{}}, activities, noLauncher, func(ir.Stmt) bool { return false })
	if !ir.IsDeclined(err) {
		t.Fatalf("activityViews: %v, want a decline", err)
	}
	if want := "app.sngl:7:1: this is drawn in no activity, and the app has 2 (main, player)"; !strings.Contains(err.Error(), want) {
		t.Errorf("decline %q does not say %q", err, want)
	}
}

func noLauncher(*ir.HostClass) bool { return false }
