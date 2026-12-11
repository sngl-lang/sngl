package android

import (
	"fmt"
	"os"
	"path/filepath"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/golib"
	"duckfam.us/sngl/internal/jdk"
	"duckfam.us/sngl/ir"
)

// Build answers `android.buildApk`, android's build command, and the
// snapshotters. It compiles generated sources into a
// signed debug APK, optionally running gomobile bind first if a Go module
// is present.
func (g *Generator) Build(dir string, opts *ir.StructLit) (string, error) {
	var cfg Config
	if err := codegen.ApplyOptions(&cfg, opts); err != nil {
		return "", fmt.Errorf("android: %w", err)
	}
	cfg = cfg.withDefaults()
	// A golib (a `go:` import's bridge) is bound by gomobile first.
	goLibDir := filepath.Join(dir, "golib")
	cfg.GoLib = dirExists(goLibDir)
	useGradle := cfg.UseGradle()
	combo := cfg.combo()

	if cfg.GoLib {
		// gomobile shells out to the Android toolchain (javac for the AAR);
		// pin a version-compatible JDK when one was found, else inherit.
		env := os.Environ()
		if home, reason := jdk.CompatibleHome(combo.JDKMin, combo.JDKMax); reason == "" {
			env = jdk.Env(home)
		}
		if err := golib.Bind(dir, env); err != nil {
			return "", err
		}
	}

	if useGradle {
		// A Gradle build of a directory that is not a Gradle project fails
		// here, naming the file it looked for, rather than inside gradlew.
		if _, err := readPackage(dir); err != nil {
			return "", err
		}
		if err := gradleBuild(dir, combo); err != nil {
			return "", err
		}
		return filepath.Join(dir, "app", "build", "outputs", "apk", "debug", "app-debug.apk"), nil
	}

	project, err := readProjectLibs(dir)
	if err != nil {
		return "", err
	}
	// A library the native kotlinc cannot build against makes this build a
	// JVM one, and says so where the environment had not already.
	jvm, err := readProjectTools(dir)
	if err != nil {
		return "", err
	}
	if len(jvm) > 0 && useNative() {
		also := ""
		if n := len(jvm) - 1; n > 0 {
			also = fmt.Sprintf(" and %d more", n)
		}
		fmt.Fprintf(os.Stderr, "sngl: building with the JVM tools, asked for by %s%s\n", jvm[0], also)
	}
	tc, err := resolveToolchain(combo, fileExists(filepath.Join(dir, "SnglGrpc.kt")), project, len(jvm) > 0)
	if err != nil {
		return "", fmt.Errorf("resolving toolchain: %w", err)
	}
	return directBuild(dir, tc, cfg.minSdk())
}
