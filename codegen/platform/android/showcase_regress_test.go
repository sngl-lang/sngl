package android

import (
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// androidTarget is the registered-platform set these tests check against.
// Without it the checker never merges this platform's `component sngl.X`
// extension bodies, so the stdlib components stay abstract and codegen sees a
// tree the real CLI never produces. (Naming this platform directly rather than
// through internal/testtargets: that package imports codegen/platform, which
// this internal test package is part of.)
func androidTarget() []ir.Platform { return []ir.Platform{&Generator{}} }

// androidLangs is what a config naming `Language: "kotlin"` has to provide.
// This platform's own source imports `sngl:language/kotlin` to describe
// Compose, and that resolves against this list whatever language the build is
// for -- see codegen.CollectLangs.
func androidLangs() []ir.Language { return codegen.CollectLangs() }

// compileSrc compiles a program to Kotlin via CompileIR (non-test mode) or
// CompileTestIR (test mode), returning the generated MainScreen.kt source.
func compileSrc(t *testing.T, src string, testMode bool) string {
	t.Helper()
	return compileSrcWith(t, src, testMode, Config{})
}

// compileSrcWith is compileSrc built with cfg.
func compileSrcWith(t *testing.T, src string, testMode bool, cfg Config) string {
	t.Helper()
	out, err := compileSrcErr(t, src, testMode, cfg)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return out
}

// compileSrcErr is compileSrcWith returning what the generator returned
// rather than failing on it: a decline is the generator's answer.
func compileSrcErr(t *testing.T, src string, testMode bool, cfg Config) (string, error) {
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
	// A data slot is the records its population renders, as a build reads it
	// ahead of the lowering; left as the empty default, a radio walked nothing.
	if err := lower.DataFamilies(pkg, nil, nil); err != nil {
		t.Fatalf("data families: %v", err)
	}
	if err := lower.Lower(pkg, codegen.CapsOrNone(kotlinLang.LanguageIdentifier(), gen.PlatformIdentifier()), lower.Options{Platform: gen.PlatformIdentifier(), RendersNative: codegen.RendersNativeFunc(gen)}); err != nil {
		t.Fatalf("lower: %v", err)
	}
	ctx := codegen.NewCodegenCtx(&codegen.Request{Doc: doc, Pkg: pkg}, "android")
	var out []byte
	if testMode {
		out, err = CompileTestIR(ctx, cfg)
	} else {
		out, err = CompileIR(ctx, cfg)
	}
	return string(out), err
}

// TestStructFieldDefaults guards that data-class fields get usable Kotlin
// defaults. Previously a field with a source default emitted `= ` (the IR
// placeholder carries no value), producing a syntax error; a `null` default
// rendered empty. Regression for the struct-default fix.
func TestStructFieldDefaults(t *testing.T) {
	src := `import . "sngl:ui"
import ui "sngl:ui"
struct User {
    name string = ""
    age int = 0
    admin bool = false
}
struct TreeNode {
    value int = 0
    left option[TreeNode] = null
    right option[TreeNode] = null
}
ui.app {
    var u = User{}
    var t = TreeNode{}
    vbox { text(value=u.name) text(value=string(t.value)) }
}`
	out := compileSrc(t, src, false)
	for _, want := range []string{
		`var age: Int = 0`,
		`var admin: Boolean = false`,
		`var name: String = ""`,
		`var value: Int = 0`,
		`var left: TreeNode? = null`,
		`var right: TreeNode? = null`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "= ,") || strings.Contains(out, "= \n") {
		t.Errorf("empty field default emitted:\n%s", out)
	}
}

// TestNullStateTyped guards that an option var initialized to null emits a
// typed mutableStateOf so Kotlin can infer the type. Regression for the
// null-state fix.
func TestNullStateTyped(t *testing.T) {
	src := `import . "sngl:ui"
import ui "sngl:ui"
struct User { name string = "" }
ui.app {
    var nickname option[string] = null
    var picked option[User] = null
    vbox { text(value="x") }
}`
	out := compileSrc(t, src, false)
	if !strings.Contains(out, "mutableStateOf<String?>(null)") {
		t.Errorf("expected typed null state for nickname:\n%s", out)
	}
	if !strings.Contains(out, "mutableStateOf<User?>(null)") {
		t.Errorf("expected typed null state for picked:\n%s", out)
	}
}

// TestColorToComposeColor guards that color values convert to a Compose Color
// constructor with 0..255 channels, never android.graphics.Color.parseColor of
// a Color struct. Regression for the color-conversion fix.
func TestColorToComposeColor(t *testing.T) {
	src := `import . "sngl:ui"
import ui "sngl:ui"
ui.app {
    vbox {
        text(value="hi", style={color=#216})
    }
}`
	out := compileSrc(t, src, false)
	if strings.Contains(out, "parseColor") {
		t.Errorf("parseColor should not appear:\n%s", out)
	}
	if !strings.Contains(out, "Color(red = ") {
		t.Errorf("expected Color(red = ...) form:\n%s", out)
	}
}

// TestAlertToast guards that Alert.toast maps to Android Toast, not a bogus
// String.toast extension. Regression for the toast fix.
func TestAlertToast(t *testing.T) {
	src := `import . "sngl:ui"
import . "sngl:dialog"
import ui "sngl:ui"
ui.app {
    vbox { button(text="go", @click { Alert.toast("done", "success") }) }
}`
	out := compileSrc(t, src, false)
	if strings.Contains(out, ".toast(") {
		t.Errorf("bogus String.toast extension emitted:\n%s", out)
	}
	if !strings.Contains(out, "Toast.makeText(context,") {
		t.Errorf("expected Toast.makeText(context, ...):\n%s", out)
	}
}

// TestTestModeStateHoisting guards the test-mode scope fixes: computeds become
// MainScreenState members (so the test accessor reads c.<name>) and are read as
// state.<name> at view sites; null state in the class is typed; class init
// exprs reference siblings bare (not via the out-of-scope `state` param); and
// timer active-var references route through state.
func TestTestModeStateHoisting(t *testing.T) {
	src := `import . "sngl:ui"
import ui "sngl:ui"
ui.app {
    var count = 0
    var nick option[string] = null
    func doubled() => count * 2
    vbox { text(value=string(doubled)) }
}`
	out := compileSrc(t, src, true)
	if !strings.Contains(out, "class MainScreenState") {
		t.Fatalf("expected MainScreenState class:\n%s", out)
	}
	// computed is a member of the state class (bare ref inside the class)...
	if !strings.Contains(out, "val doubled: Int get() = (count * 2)") {
		t.Errorf("expected computed as state member with bare ref:\n%s", out)
	}
	// ...and read via state.<name> at view sites.
	if !strings.Contains(out, "state.doubled") {
		t.Errorf("expected state.doubled at view site:\n%s", out)
	}
	if !strings.Contains(out, `mutableStateOf<String?>(__snglPre(__pre, "nick") { null })`) {
		t.Errorf("expected typed null state in class:\n%s", out)
	}
}

// TestSelectRadioDatepickerWidgets guards that the select, radio, and
// datepicker components render real Compose widgets (not the old TODO stubs /
// bare Text). select must write its two-way :value on selection.
func TestSelectRadioDatepickerWidgets(t *testing.T) {
	src := `import . "sngl:ui"
import . "sngl:time"
import . "sngl:dialog"
import ui "sngl:ui"
ui.app {
    var fruit = ""
    var size = "medium"
    var dob option[date] = date("2000-01-01")
    vbox {
        select(placeholder="File.pick", :value=fruit) {
            choice(label="Apple", value="Apple")
            choice(label="Banana", value="Banana")
        }
        radio(direction=horizontal, :value=size) {
            choice(label="small", value="small")
            choice(label="medium", value="medium")
            choice(label="large", value="large")
        }
        datepicker(placeholder="Birthday", :value=dob)
    }
}`
	out := compileSrc(t, src, false)
	if strings.Contains(out, "TODO") {
		t.Errorf("widget rendered as a TODO stub:\n%s", out)
	}
	// select: a read-only field showing the bound value's label, whose
	// choice -- picked, or its label set as the box's text -- writes the
	// value back.
	// The value is held where it is raised: the override's `at` is assigned
	// in a loop, so no sealed local (lower.sealedScalars).
	if !strings.Contains(out, "OutlinedTextField(value = choiceLabel__string(") || !strings.Contains(out, "var __held_value = listOf(") || !strings.Contains(out, "fruit = __held_value") || !strings.Contains(out, ".snglChooses(") {
		t.Errorf("select not rendered as a value-bound read-only field:\n%s", out)
	}
	// radio: a RadioButton per option, selected reflects the bound value.
	if !strings.Contains(out, "RadioButton(selected = (state.size == opt.value)") {
		t.Errorf("radio not rendered as RadioButton group:\n%s", out)
	}
	// datepicker: SnglDateField, the field a date is typed or picked in,
	// handed the bound option[date] itself and writing a pick back to it --
	// through the temp the pick is held in where it is raised, since a date
	// is no scalar a handler could not reach (lower.sealedScalars).
	if !strings.Contains(out, "SnglDateField(value = state.dob") || !strings.Contains(out, "var __held_value: String? = v") || !strings.Contains(out, "state.dob = __held_value") {
		t.Errorf("datepicker not rendered as a value-bound SnglDateField:\n%s", out)
	}
}

// TestFeedbackIntrinsicsFromDeclarations covers the four stdlib components
// whose android override is a declared #[intrinsic] rather than a Go switch
// case. `tabs` also guards the bound `selected` index reaching the strip
// (SnglTabs, which holds the TabRow): the switch it replaced passed a literal
// 0, so a program could not select a tab. Each `tab` is a Material Tab in the
// row.
func TestFeedbackIntrinsicsFromDeclarations(t *testing.T) {
	src := `import . "sngl:ui"
import ui "sngl:ui"
ui.app {
    var idx = 0
    vbox {
        divider
        spinner(label="Loading...")
        card(variant="outlined") {
            text(value="in a card")
        }
        tabs(:selected=idx) {
            tab(label="One") {
                text(value="one")
            }
            tab(label="Two") {
                text(value="two")
            }
        }
    }
}`
	out := compileSrc(t, src, false)
	for _, want := range []string{
		"HorizontalDivider(modifier = ",
		"CircularProgressIndicator(modifier = ",
		"Card(modifier = ",
		"SnglTabs(modifier = ",
		"selected = state.idx, ",
		"Tab(modifier = Modifier, selected = ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q:\n%s", want, out)
		}
	}
}
