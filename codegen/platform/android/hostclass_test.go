package android

import (
	"strings"
	"testing"
)

// A device test launches MainActivity, which the library's activity is
// wherever the program has an app. A test of components written with no app
// reaches no activity component, and the manifest still names .MainActivity:
// the build declares a launcher of its own for the agent, so the APK has the
// class it launches. An app build, and a test of one, declare none of it.
func TestDeviceTestWithNoActivityHasALauncher(t *testing.T) {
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
	out := compileSrcWith(t, src, true, Config{Main: true, deviceAgent: true})
	for _, want := range []string{
		"class MainActivity : ComponentActivity() {",
		"TestAgentBootstrap.start(this)",
		"setContent {",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in\n%s", want, out)
		}
	}
	if plain := compileSrcWith(t, src, true, Config{Main: true}); strings.Contains(plain, "class MainActivity") {
		t.Errorf("a Robolectric test of no app declared a launcher:\n%s", plain)
	}
}
