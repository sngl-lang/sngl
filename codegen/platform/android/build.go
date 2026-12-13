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
	// The target's jvm option, or a library the native kotlinc cannot build
	// against, makes this build a JVM one, and it says once who asked where
	// the environment had not already.
	libs, err := readProjectTools(dir)
	if err != nil {
		return "", err
	}
	jvm, asked := cfg.jvmTools(libs)
	if asked != "" {
		fmt.Fprintf(os.Stderr, "sngl: building with the JVM tools, asked for by %s\n", asked)
	}
	grpc := fileExists(filepath.Join(dir, "SnglGrpc.kt"))
	tc, err := resolveToolchain(combo, grpc, project, jvm)
	if err != nil {
		return "", fmt.Errorf("resolving toolchain: %w", err)
	}
	// A native kotlinc missing a class builds again on the JVM kotlinc and
	// d8, as a jvm=true build would.
	return buildFallingBack(tc, func(tc *toolchain) (string, error) {
		return directBuild(dir, tc, cfg.minSdk())
	}, func() (*toolchain, error) {
		tc, err := resolveToolchain(combo, grpc, project, true)
		if err != nil {
			return nil, fmt.Errorf("resolving toolchain: %w", err)
		}
		return tc, nil
	})
}
