package android

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/jdk"
	"duckfam.us/sngl/ir"
)

// goBindPrefix is the Java package gomobile binds the program's Go packages
// under (-javapkg), so a bound package named like one of the app's -- `ui` --
// does not collide with it: core/auth's Store is Kotlin's go.auth.Store.
const goBindPrefix = "go"

// bindListFile, in golib, lists the packages bound beside it, one per line.
const bindListFile = "bind"

// mobileVersion is the golang.org/x/mobile golib requires: gomobile refuses
// to bind a module without it ("missing golang.org/x/mobile dependency").
const mobileVersion = "v0.0.0-20261202152028-1141fba19917"

// boundGoPackages are the program's go: imports gomobile can bind (the
// importer's NativeImport.Bindable), which are bound beside golib so Kotlin
// can call their types and implement their interfaces. One gomobile cannot
// bind is left out; golib still calls it.
func boundGoPackages(pkg *ir.Package) []string {
	var out []string
	for _, imp := range pkg.Imports {
		if imp.Native == nil || !strings.HasPrefix(imp.Path, "go:") || !imp.Native.Bindable() {
			continue
		}
		if !slices.Contains(out, imp.Native.ImportPath) {
			out = append(out, imp.Native.ImportPath)
		}
	}
	slices.Sort(out)
	return out
}

// golibClass is the class Kotlin calls golib's functions through.
func golibClass(cfg Config) string {
	if len(cfg.goBound) > 0 {
		return goBindPrefix + ".golib.Golib"
	}
	return "golib.Golib"
}

// gomobileBind runs "gomobile bind" on the Go module at goLibDir, producing
// an AAR at aarPath that exposes the module's exported functions to Kotlin,
// and the packages golib's bind list names beside it. golib imports the
// program's own Go packages, so it is joined to the program's module
// (projectDir's) by a workspace, as a package of it would be. The native
// library is built for the app's minSdk: gomobile's own default, API 16, is
// older than any NDK the toolchain fetches supports.
func gomobileBind(goLibDir, aarPath, projectDir string, minSdk int, combo androidtc.Combo) error {
	gomobile, err := exec.LookPath("gomobile")
	if err != nil {
		return fmt.Errorf("gomobile not found in PATH (install with: go install golang.org/x/mobile/cmd/gomobile@latest)")
	}
	if root := goModuleRoot(projectDir); root != "" && !fileExists(filepath.Join(goLibDir, "go.work")) {
		if err := goCmd(goLibDir, "work", "init", ".", root); err != nil {
			return err
		}
	}
	if err := goCmd(goLibDir, "get", "golang.org/x/mobile/bind@"+mobileVersion); err != nil {
		return err
	}
	var pkgs []string
	if data, err := os.ReadFile(filepath.Join(goLibDir, bindListFile)); err == nil {
		pkgs = strings.Fields(string(data))
	}

	fmt.Fprintln(os.Stderr, "sngl: running gomobile bind...")
	args := []string{"bind", "-target", "android", "-androidapi", strconv.Itoa(minSdk), "-o", aarPath}
	if len(pkgs) > 0 {
		args = append(args, "-javapkg", goBindPrefix)
	}
	args = append(args, ".")
	args = append(args, pkgs...)
	bind := exec.Command(gomobile, args...)
	bind.Dir = goLibDir
	// gomobile bind shells out to the Android toolchain (javac/gradle for the
	// AAR); pin a version-compatible JDK when one was found, else inherit.
	if home, reason := jdk.CompatibleHome(combo.JDKMin, combo.JDKMax); reason == "" {
		bind.Env = jdk.Env(home)
	}
	bind.Stdout = os.Stderr
	bind.Stderr = os.Stderr
	if err := bind.Run(); err != nil {
		return fmt.Errorf("gomobile bind failed: %w", err)
	}
	return nil
}

// goModuleRoot is the directory of the go.mod dir is in, or "".
func goModuleRoot(dir string) string {
	if dir == "" {
		return ""
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		if fileExists(filepath.Join(dir, "go.mod")) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func goCmd(dir string, args ...string) error {
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

// javaMethodName is what gobind names a Go function's Java method: the name
// with its leading capitals lowered -- the last kept where a lowercase letter
// follows, so URLPath is urlPath (golang.org/x/mobile/bind's lowerFirst) --
// and a Java keyword escaped, so New is new_.
func javaMethodName(goName string) string {
	r := []rune(goName)
	i := 0
	for i < len(r) && unicode.IsUpper(r[i]) {
		i++
	}
	var name string
	switch {
	case i == 0:
		name = goName
	case i == len(r):
		name = strings.ToLower(goName)
	default:
		if i > 1 {
			i--
		}
		name = strings.ToLower(string(r[:i])) + string(r[i:])
	}
	// gobind's javaNameReplacer: a Java keyword takes a trailing underscore.
	if javaKeywords[name] {
		name += "_"
	}
	return name
}

// javaKeywords are the words gobind's javaNameReplacer escapes.
var javaKeywords = map[string]bool{}

func init() {
	for w := range strings.FieldsSeq(`abstract assert boolean break byte case catch char
		class const continue default do double else enum extends final finally
		float for goto if implements import instanceof int interface long native
		new package private protected public return short static strictfp super
		switch synchronized this throw throws transient try void volatile while
		false null true`) {
		javaKeywords[w] = true
	}
}
