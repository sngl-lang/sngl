package android

import (
	"slices"
	"strings"
	"testing"
)

// themeKt is the Theme.kt writeThemeKt writes for d.
func themeKt(t *testing.T, d scaffoldData) string {
	t.Helper()
	var b strings.Builder
	writeThemeKt(&b, d)
	return b.String()
}

// The theme follows the device's light or dark setting unless the app says
// light or dark, and the bars follow it: a dark phone opened the app white,
// with dark icons over its own dark status bar.
func TestThemeFollowsTheOption(t *testing.T) {
	every := []string{
		"Surface(color = MaterialTheme.colorScheme.background",
		"fun appBarStyle(dark: Boolean? = null): SystemBarStyle",
		"fun AppTheme(dark: Boolean? = null, content: @Composable () -> Unit)",
	}
	for _, tc := range []struct {
		name     string
		d        scaffoldData
		want     []string
		wantNone []string
	}{
		{"system", scaffoldData{Package: "p"}, []string{"isSystemInDarkTheme()", "dynamicDarkColorScheme(", "SystemBarStyle.auto("}, nil},
		{"named system", scaffoldData{Package: "p", Theme: "system"}, []string{"isSystemInDarkTheme()", "SystemBarStyle.auto("}, nil},
		{"light", scaffoldData{Package: "p", Theme: "light"}, []string{"dark ?: false"}, []string{"isSystemInDarkTheme()"}},
		{"dark", scaffoldData{Package: "p", Theme: "dark"}, []string{"dark ?: true"}, []string{"isSystemInDarkTheme()"}},
		{"accent", scaffoldData{Package: "p", Accent: "#336699"}, []string{"AccentDarkColorScheme = darkColorScheme("}, []string{"dynamicDarkColorScheme("}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := themeKt(t, tc.d)
			for _, want := range append(slices.Clone(every), tc.want...) {
				if !strings.Contains(out, want) {
					t.Errorf("no %q in\n%s", want, out)
				}
			}
			for _, deny := range tc.wantNone {
				if strings.Contains(out, deny) {
					t.Errorf("%q in\n%s", deny, out)
				}
			}
		})
	}
}

// The two activities Go writes -- a batch snapshot's and a device test's
// launcher -- draw light whatever the phone says: a recorded picture does
// not follow the phone.
func TestGoActivitiesPinLight(t *testing.T) {
	var snapshot strings.Builder
	writeActivityKt(&snapshot, scaffoldData{Package: "p"}, "Doc0Activity", "p.doc0.MainScreen as Doc0Screen")
	const src = `import ui "sngl:ui"
import test "sngl:test"

component counter ui.node {
    var count = 0
    ui.text(value=string(count))
}

func testStartsAtZero(t test.Test, c counter) {
    t.assert(c.count == 0)
}
`
	launcher := compileSrcWith(t, src, true, Config{Main: true, deviceAgent: true})
	for name, out := range map[string]string{"snapshot": snapshot.String(), "launcher": launcher} {
		if n := strings.Count(out, "appBarStyle(dark = false)"); n != 2 {
			t.Errorf("%s: appBarStyle(dark = false) %d times, want 2, in\n%s", name, n, out)
		}
		if !strings.Contains(out, "AppTheme(dark = false)") {
			t.Errorf("%s: no AppTheme(dark = false) in\n%s", name, out)
		}
		if strings.Contains(out, "SystemBarStyle.light(") {
			t.Errorf("%s: SystemBarStyle.light( in\n%s", name, out)
		}
	}
}
