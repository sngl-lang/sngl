package gotool

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

// write lays out files under dir, each key a slash path.
func write(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func parse(t *testing.T, gomod string) *modfile.File {
	t.Helper()
	data, err := os.ReadFile(gomod)
	if err != nil {
		t.Fatal(err)
	}
	mf, err := modfile.Parse(gomod, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return mf
}

const hello = "package main\n\nfunc main() {}\n"

// offline is the environment a resolution that must not reach the network
// runs in: a test that passes there took no @latest.
func offline(t *testing.T, path string) []string {
	t.Helper()
	// sngl's cache moves to the test's; Go's stays the real one, which
	// moving XDG_CACHE_HOME would move too.
	cache, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	return append(os.Environ(), "GOPROXY=off", "PATH="+path, "GOCACHE="+strings.TrimSpace(string(cache)))
}

// goPath is the directory the go command is in, the one PATH entry every
// test keeps.
func goPath(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Dir(goBin)
}

// A tool of the host module itself is built from its source.
func TestCommandToolDirective(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		"go.mod":            "module example.com/host\n\ngo 1.24\n\ntool example.com/host/cmd/hello\n",
		"cmd/hello/main.go": hello,
	})
	got, how, err := New(parse(t, filepath.Join(dir, "go.mod")), offline(t, goPath(t))).Command("example.com/host/cmd/hello")
	if err != nil {
		t.Fatal(err)
	}
	if how != ViaTool || filepath.Base(got) != "hello" {
		t.Errorf("Command = %s via %s, want hello via %s", got, how, ViaTool)
	}
}

// A command in a module the host requires, with no tool directive, is built
// at the version the host requires -- here a replace, so offline.
func TestCommandRequiredModule(t *testing.T) {
	root := t.TempDir()
	write(t, root, map[string]string{
		"tools/go.mod":            "module example.com/tools\n\ngo 1.24\n",
		"tools/cmd/hello/main.go": hello,
		"host/go.mod":             "module example.com/host\n\ngo 1.24\n\nrequire example.com/tools v0.0.0\n\nreplace example.com/tools => ../tools\n",
	})
	// On PATH too, which a required module outranks.
	bin := t.TempDir()
	write(t, bin, map[string]string{"hello": "#!/bin/sh\n"})
	if err := os.Chmod(filepath.Join(bin, "hello"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, how, err := New(parse(t, filepath.Join(root, "host", "go.mod")), offline(t, goPath(t)+string(os.PathListSeparator)+bin)).Command("example.com/tools/cmd/hello")
	if err != nil {
		t.Fatal(err)
	}
	if how != ViaRequire || strings.HasPrefix(got, bin) {
		t.Errorf("Command = %s via %s, want a build via %s", got, how, ViaRequire)
	}
	if _, err := os.Stat(got); err != nil {
		t.Errorf("built binary: %v", err)
	}
}

// A command the host does not name is the one on PATH.
func TestCommandPath(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"go.mod": "module example.com/host\n\ngo 1.24\n"})
	bin := t.TempDir()
	write(t, bin, map[string]string{"hello": "#!/bin/sh\n"})
	if err := os.Chmod(filepath.Join(bin, "hello"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, how, err := New(parse(t, filepath.Join(dir, "go.mod")), offline(t, goPath(t)+string(os.PathListSeparator)+bin)).Command("example.com/tools/cmd/hello")
	if err != nil {
		t.Fatal(err)
	}
	if how != ViaPath || got != filepath.Join(bin, "hello") {
		t.Errorf("Command = %s via %s, want %s via %s", got, how, filepath.Join(bin, "hello"), ViaPath)
	}
}

// Nothing else naming it, the command is fetched at @latest -- which, with
// the proxy off, fails saying so. No host go.mod reaches the same step.
func TestCommandLatest(t *testing.T) {
	_, _, err := New(nil, offline(t, goPath(t))).Command("example.com/tools/cmd/hello")
	if err == nil || !strings.Contains(err.Error(), "example.com/tools/cmd/hello@latest") {
		t.Errorf("Command error = %v, want one naming the @latest install", err)
	}
}

// A required module that no replace points elsewhere is at an immutable
// version, so the binary built for it before is used without the go command:
// here there is no module to build it from, and the proxy is off.
func TestCommandRequiredReusesBuild(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"go.mod": "module example.com/host\n\ngo 1.24\n\nrequire example.com/tools v1.2.3\n"})
	env := offline(t, goPath(t))
	bin, err := cacheBin("example.com/tools", "v1.2.3", "hello")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Dir(bin), map[string]string{"hello": "built before"})
	r := New(parse(t, filepath.Join(dir, "go.mod")), env)
	got, how, err := r.Command("example.com/tools/cmd/hello")
	if err != nil || how != ViaRequire || got != bin {
		t.Errorf("Command = %s via %s, %v; want %s via %s", got, how, err, bin, ViaRequire)
	}
	if v := r.Version("example.com/tools"); v != "v1.2.3" {
		t.Errorf("Version = %q, want v1.2.3", v)
	}
}

// A tool directive names a module the go.mod requires, at a version: its
// build is reused without the go command, ahead of one on PATH.
func TestCommandToolReusesBuild(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{"go.mod": "module example.com/host\n\ngo 1.24\n\nrequire example.com/tools v1.2.3\n\ntool example.com/tools/cmd/hello\n"})
	pathBin := t.TempDir()
	write(t, pathBin, map[string]string{"hello": "#!/bin/sh\n"})
	if err := os.Chmod(filepath.Join(pathBin, "hello"), 0o755); err != nil {
		t.Fatal(err)
	}
	// No go on PATH either: running it would fail.
	env := offline(t, pathBin)
	bin, err := cacheBin("example.com/tools", "v1.2.3", "hello")
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Dir(bin), map[string]string{"hello": "built before"})
	got, how, err := New(parse(t, filepath.Join(dir, "go.mod")), env).Command("example.com/tools/cmd/hello")
	if err != nil || how != ViaTool || got != bin {
		t.Errorf("Command = %s via %s, %v; want %s via %s", got, how, err, bin, ViaTool)
	}
}
