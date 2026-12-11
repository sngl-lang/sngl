package android

import (
	"testing"

	"duckfam.us/sngl/codegen"
)

// TestLaunchComponentIsTheManifestsActivity pins that what `sngl run`, a
// snapshot and the device agent start is the launcher activity the manifest
// names: a program's own activity component (Config.hostActivity) may be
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
			cfg.hostActivity = tc.host
			var files []*codegen.OutputFile
			if tc.gradle {
				files = scaffoldFiles(cfg, reached{}, false, "", false)
			} else {
				files = directBuildFiles(cfg, reached{}, false)
			}
			dir := t.TempDir()
			sink := codegen.NewDirSink(dir)
			for _, f := range files {
				if err := writeOutputFile(sink, f); err != nil {
					t.Fatal(err)
				}
			}
			if got := launchComponent(dir, "us.x"); got != tc.want {
				t.Errorf("launchComponent = %q, want %q", got, tc.want)
			}
		})
	}
}
