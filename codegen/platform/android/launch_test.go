package android

import (
	"errors"
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// TestLaunchComponentIsTheManifestsActivity pins that what `sngl run`, a
// snapshot and the device agent start is the launcher activity the manifest
// names: a program's own activity component (Config.activities) may be
// called anything, `#[kt.self]` with no name naming it after the component.
func TestLaunchComponentIsTheManifestsActivity(t *testing.T) {
	noGradle := false
	for _, tc := range []struct {
		name, host, want string
		gradle           bool
	}{
		{"scaffold", "", "us.x/.MainActivity", false},
		{"program's activity", "Host", "us.x/.Host", false},
		{"program's activity, gradle", "Host", "us.x/.Host", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Package: "us.x", Gradle: &noGradle}.withDefaults()
			if tc.host != "" {
				cfg.activities = []ManifestActivity{goLauncher(tc.host)}
			}
			var files []*codegen.OutputFile
			if tc.gradle {
				files = scaffoldFiles(cfg, reached{}, "", false)
			} else {
				files = directBuildFiles(cfg, reached{})
			}
			dir := t.TempDir()
			sink := codegen.NewDirSink(dir)
			for _, f := range files {
				if err := writeOutputFile(sink, f); err != nil {
					t.Fatal(err)
				}
			}
			got, err := launchComponent(dir, "us.x")
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("launchComponent = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestLaunchComponentDeclinesNoLauncher pins that an app none of whose
// activities carries the MAIN/LAUNCHER filter is declined rather than started
// as MainActivity, and so is a directory with no manifest.
func TestLaunchComponentDeclinesNoLauncher(t *testing.T) {
	noGradle := false
	cfg := Config{Package: "us.x", Gradle: &noGradle}.withDefaults()
	cfg.activities = []ManifestActivity{{Name: "Quiet"}}
	dir := t.TempDir()
	sink := codegen.NewDirSink(dir)
	for _, f := range directBuildFiles(cfg, reached{}) {
		if err := writeOutputFile(sink, f); err != nil {
			t.Fatal(err)
		}
	}
	for name, d := range map[string]string{"no launcher": dir, "no manifest": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			got, err := launchComponent(d, "us.x")
			var declined ir.Declined
			if !errors.As(err, &declined) || declined.DeclinedBy() != "android" {
				t.Fatalf("launchComponent = %q, %v; want an android decline", got, err)
			}
			for _, w := range []string{"no activity in", "MAIN/LAUNCHER"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err, w)
				}
			}
		})
	}
}

// TestLauncherActivityNeedsOneFilter pins that MAIN and LAUNCHER are read
// from one intent filter, as isLauncher reads them.
func TestLauncherActivityNeedsOneFilter(t *testing.T) {
	split := `<manifest><application><activity android:name=".A" xmlns:android="http://schemas.android.com/apk/res/android">
<intent-filter><action android:name="android.intent.action.MAIN"/></intent-filter>
<intent-filter><category android:name="android.intent.category.LAUNCHER"/></intent-filter>
</activity></application></manifest>`
	if got := launcherActivity([]byte(split)); got != "" {
		t.Errorf("launcherActivity over split filters = %q, want none", got)
	}
}
