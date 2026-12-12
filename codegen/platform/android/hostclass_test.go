package android

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

var (
	update = flag.Bool("update", false, "rebuild each testdata/run_records build whose digest moved, and rewrite its record")
	verify = flag.Bool("verify", false, "rebuild every testdata/run_records build, whatever its record says")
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

// serviceApp is a program rendering the service %s, whose base is %s.
const serviceApp = `import android "sngl:platform/android"
import kt "sngl:language/kotlin"
import ui "sngl:ui"

#[kt.native("androidx.media3.session.MediaSessionService")]
struct MediaSessionService {}

#[android.component(service)]
component playback ui.node {
    #[kt.self]
    var self %s
%s}

ui.app {
    playback()
    ui.text(value="x")
}
`

// Service.onBind is abstract: a service on android.app.Service that names no
// onBind of its own is handed one binding nothing, or kotlinc refuses the
// class. A subclass (MediaSessionService) implements onBind itself, and a
// generated one would hide it, so it gets none.
func TestServiceWithNoOnBindBindsNothing(t *testing.T) {
	out := compileSrcWith(t, fmt.Sprintf(serviceApp, "android.Service", ""), false, Config{Main: true})
	want := "class Playback : Service() {\n" +
		"    override fun onCreate() {\n" +
		"        super.onCreate()\n" +
		"        val state = SnglProcess.started(this)\n" +
		"        state.__live_self__inst0 = this\n" +
		"    }\n" +
		"\n" +
		"    override fun onDestroy() {\n" +
		"        super.onDestroy()\n" +
		"        val state = SnglProcess.started(this)\n" +
		"        if (state.__live_self__inst0 === this) state.__live_self__inst0 = null\n" +
		"    }\n" +
		"\n" +
		"    override fun onBind(p0: android.content.Intent): android.os.IBinder? = null\n" +
		"}\n"
	if !strings.Contains(out, want) {
		t.Errorf("no\n%s\nin\n%s", want, out)
	}

	sub := compileSrcWith(t, fmt.Sprintf(serviceApp, "MediaSessionService", ""), false, Config{Main: true})
	if !strings.Contains(sub, "class Playback : MediaSessionService() {") {
		t.Fatalf("no MediaSessionService class in\n%s", sub)
	}
	if strings.Contains(sub, "onBind") {
		t.Errorf("a MediaSessionService was handed an onBind:\n%s", sub)
	}
}

// A func overriding a Service's onBind that calls super calls an abstract
// method, which kotlinc refuses: declined, saying to write super=never.
func TestServiceOnBindCallingSuperDeclined(t *testing.T) {
	for _, super := range []string{"", ", super=before"} {
		body := "\n    #[kt.override(\"onBind\"" + super + ")]\n    func bound(intent android.Intent) option[android.Binder] {\n        return null\n    }\n"
		_, err := compileSrcErr(t, fmt.Sprintf(serviceApp, "android.Service", body), false, Config{Main: true})
		if !ir.IsDeclined(err) || !strings.Contains(err.Error(), "Service.onBind is abstract; write super=never") {
			t.Errorf("super%q: want a decline saying to write super=never, got %v", super, err)
		}
	}
	// A subclass's onBind is concrete, and calling it is fine.
	body := "\n    #[kt.override(\"onBind\")]\n    func bound(intent android.Intent) option[android.Binder] {\n        return null\n    }\n"
	out := compileSrcWith(t, fmt.Sprintf(serviceApp, "MediaSessionService", body), false, Config{Main: true})
	if !strings.Contains(out, "super.onBind(p0)") {
		t.Errorf("a MediaSessionService's onBind does not call super:\n%s", out)
	}
}

// sourcesOnlyHost is the host's own Activity in TestSourcesOnlyClassIsExtended:
// it extends the class a sources-only build declares and sets the content,
// which that class leaves to it.
const sourcesOnlyHost = `package test.sngl.app

import android.os.Bundle
import androidx.activity.compose.setContent
import test.sngl.app.ui.theme.AppTheme

class MainActivity : SnglMainActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent {
            AppTheme {
                MainScreen()
            }
        }
    }
}
`

// TestSourcesOnlyClassIsExtended builds what a sources-only build (main=false)
// writes into a host's project: the app's activity is `abstract class
// SnglMainActivity`, carrying the component's overrides -- the library's
// onCreate func and a program component's onResume -- and setting no content,
// and a host Activity extending it and setting the content compiles with it
// into an APK.
//
// The build is recorded in testdata/run_records as a digest of the project it
// compiled: a plain run compares the digest and builds nothing. -update
// rebuilds it when it moved and -verify always, on a host with the Android
// toolchain.
func TestSourcesOnlyClassIsExtended(t *testing.T) {
	const src = `import kt "sngl:language/kotlin"
import ui "sngl:ui"

component resumes ui.node {
    var times = 0

    #[kt.override("onResume")]
    func again() {
        times += 1
    }

    ui.text(value="{times}")
}

ui.app {
    resumes()
}
`
	doc, err := parser.Parse("app.sngl", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true, Platforms: androidTarget(), Languages: androidLangs(), Targets: []ir.StaticTarget{{Platform: "android", Language: "kotlin"}}})
	if hasErrors(diags) {
		t.Fatalf("check: %s", firstError(diags))
	}
	results, err := build.Emit(pkg, build.Options{Name: "app.sngl", Dir: t.TempDir(), Platform: "android", Lang: "kotlin", Opts: map[string]string{"main": "false", "gradle": "false"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("want one target, got %d", len(results))
	}
	screen := string(results[0].Files["MainScreen.kt"])
	for _, want := range []string{"abstract class SnglMainActivity : ComponentActivity() {", "override fun onResume() {", "state.created__inst", "open class SnglApplication : Application() {"} {
		if !strings.Contains(screen, want) {
			t.Fatalf("no %q in a sources-only MainScreen.kt:\n%s", want, screen)
		}
	}
	// The application is the host's to name or extend, so it is concrete.
	if strings.Contains(screen, "abstract class SnglSnglApplication") {
		t.Fatalf("a sources-only application is abstract:\n%s", screen)
	}
	if strings.Contains(screen, "setContent") {
		t.Fatalf("a sources-only activity sets its content, which is its host's:\n%s", screen)
	}

	// The host's project: the scaffold a direct build writes, the sources
	// over it, and the host's Activity, which the manifest names.
	dir := t.TempDir()
	noGradle := false
	sink := codegen.NewDirSink(dir)
	// The host's manifest names the sources' application.
	for _, f := range directBuildFiles(Config{Package: "test.sngl.app", Gradle: &noGradle, application: "SnglApplication"}.withDefaults(), reached{}) {
		if err := writeOutputFile(sink, f); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range results[0].Files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "MainActivity.kt"), []byte(sourcesOnlyHost), 0o644); err != nil {
		t.Fatal(err)
	}

	files := map[string][]byte{}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)], err = os.ReadFile(path)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasPrefix(string(files[name]), "// Code generated by sngl") {
			// The header names the input's path, which is a temp dir.
			files[name] = files[name][strings.IndexByte(string(files[name]), '\n')+1:]
		}
		fmt.Fprintf(h, "%d\x00%s%d\x00%s", len(name), name, len(files[name]), files[name])
	}
	digest := "sha256:" + hex.EncodeToString(h.Sum(nil)[:16])
	record := filepath.Join("testdata", "run_records", "sources_only_class")
	have, readErr := os.ReadFile(record)
	switch matched := readErr == nil && string(have) == digest+"\n"; {
	case *verify:
	case matched:
		return
	case *update:
	case readErr != nil:
		t.Fatalf("%s: no record of this build; rerun with -update -- `go tool verify -update` rerecords every package's", record)
	default:
		t.Fatalf("%s: the sources or the host changed since they were built; rerun with -update -- `go tool verify -update` rerecords every package's", record)
	}
	if _, err := (&Generator{}).Build(dir, codegen.OptionsFromMap(map[string]any{"package": "test.sngl.app", "gradle": false})); err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(record, []byte(digest+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
