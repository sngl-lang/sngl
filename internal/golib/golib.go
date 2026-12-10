// Package golib turns the golib module an android build generates -- the
// bridge to its `go:` imports (codegen/platform/android/gobridge.go) -- into
// the golib.aar its app module depends on. Every path that runs Gradle on a generated project calls Bind
// first: `sngl build` and `run`, a golden's verification, a test agent.
package golib

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/gotool"
)

// Bind runs gomobile bind on dir/golib, when the project has one, writing
// dir/app/golib.aar, which is where app/build.gradle.kts's
// `files("golib.aar")` resolves, or dir/golib.aar in a project with no app
// module. env is the environment gomobile runs in --
// a JDK Gradle accepts, the Android SDK and NDK.
func Bind(dir string, env []string) error {
	src := filepath.Join(dir, "golib")
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		return nil
	}
	// The host go.mod, read once for the tools and the replaces both.
	host := codegen.HostGoModFile()
	tools := gotool.New(host, env)
	gomobile, how, err := tools.Command(mobileModule + "/cmd/gomobile")
	if err != nil {
		return fmt.Errorf("gomobile (via %s): %w", how, err)
	}
	slog.Info("gomobile", "path", gomobile, "via", how)
	// gomobile runs gobind from PATH, found as gomobile was.
	gobind, how, err := tools.Command(mobileModule + "/cmd/gobind")
	if err != nil {
		return fmt.Errorf("gobind (via %s): %w", how, err)
	}
	if err := prepare(src, env, codegen.GoModReplaces(host), tools.Version(mobileModule)); err != nil {
		return err
	}
	env = withPath(env, filepath.Dir(gobind))
	aar := filepath.Join(dir, "app", "golib.aar")
	if info, err := os.Stat(filepath.Dir(aar)); err != nil || !info.IsDir() {
		aar = filepath.Join(dir, "golib.aar")
	}
	args := []string{"bind", "-target", "android", "-androidapi", androidAPI,
		// Android 15 devices with 16 KB pages refuse, or warn about, a library
		// whose LOAD segments are aligned to 4 KB, the linker's default.
		"-ldflags=-extldflags=-Wl,-z,max-page-size=16384",
		"-javapkg", JavaPackage, "-o", aar, "."}
	if list, err := os.ReadFile(filepath.Join(src, BindList)); err == nil {
		args = append(args, strings.Fields(string(list))...)
	}
	slog.Info("exec", "cmd", "gomobile bind", "dir", src)
	bind := exec.Command(gomobile, args...)
	bind.Dir = src
	bind.Env = env
	if out, err := bind.CombinedOutput(); err != nil {
		return fmt.Errorf("gomobile bind: %w\n%s", err, out)
	}
	return nil
}

// JavaPackage is the Java package golib and the packages bound beside it are
// bound under (-javapkg).
const JavaPackage = "go"

// BindList is the file in golib naming the packages bound beside it, one per
// line: the program's `go:` imports gomobile can bind.
const BindList = "bind"

// androidAPI is the API level golib is built for: the lowest Compose runs on,
// and so the lowest minSdk an app sngl generates can have. gomobile's own
// default, 16, is below what a current NDK supports.
const androidAPI = "21"

// mobileModule is the module gomobile, gobind and the bind package golib
// imports are in.
const mobileModule = "golang.org/x/mobile"

// withPath is env with dir first on its PATH.
func withPath(env []string, dir string) []string {
	p := os.Getenv("PATH")
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			p = v
			continue
		}
		out = append(out, kv)
	}
	return append(out, "PATH="+dir+string(os.PathListSeparator)+p)
}

// prepare makes golib a module gomobile can bind. Its generated go.mod
// requires the program's module at no version, since a generated file cannot
// know where the program is; the build can, as every other temporary module
// sngl builds does (codegen.GoModReplaces), so the replace is added here.
// gomobile binds through golang.org/x/mobile, which the module has to
// require too, and tidy writes the go.sum the build checks against.
func prepare(dir string, env []string, replaces []string, version string) error {
	modPath := filepath.Join(dir, "go.mod")
	mod, err := os.ReadFile(modPath)
	if err != nil {
		return err
	}
	if !strings.Contains(string(mod), "\nreplace ") {
		if len(replaces) > 0 {
			mod = append(mod, "\n"+strings.Join(replaces, "\n")+"\n"...)
			if err := os.WriteFile(modPath, mod, 0o644); err != nil {
				return err
			}
		}
	}
	// gomobile finds x/mobile through the module's tool directive, which
	// tidy keeps where a plain requirement nothing imports would be dropped,
	// at the host's version where it has one.
	gobind := mobileModule + "/cmd/gobind"
	if version != "" {
		gobind += "@" + version
	}
	for _, args := range [][]string{
		{"get", "-tool", gobind},
		{"mod", "tidy"},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("golib: go %s: %w\n%s", strings.Join(args, " "), err, out)
		}
	}
	return nil
}
