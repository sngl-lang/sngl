// Package gotool finds a Go command a build shells out to -- gomobile, gobind
// -- without asking anyone to `go install` it. The host module's choice wins:
// a tool it declares, then a module it requires, at the version it pins; then
// whatever is on PATH; then the command's latest release. Nothing is written
// where the user keeps binaries: a build lands in sngl's cache
// (os.UserCacheDir()/sngl/gotool), once per version, and the go command runs
// only to make one.
package gotool

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// How is which rule found a command.
type How string

const (
	ViaTool    How = "go tool" // a tool directive in the host go.mod
	ViaRequire How = "go.mod"  // a module the host go.mod requires
	ViaPath    How = "PATH"    // an installed binary
	ViaLatest  How = "@latest" // the command's latest release
)

// latestFor is how long a command fetched @latest is used before asking
// again: the fallback should not reach the network on every build.
const latestFor = 24 * time.Hour

// Resolver answers Go commands for one host module. It reads what it needs of
// the go.mod once, when made, searches PATH only when the go.mod names
// nothing, and answers each command once.
type Resolver struct {
	dir      string            // the host module's root; "" without one
	self     string            // the host module's path
	tools    map[string]bool   // its tool directives
	requires map[string]string // module path to version
	replaced map[string]bool   // modules a replace points elsewhere
	env      []string

	mu   sync.Mutex
	done map[string]result
}

type result struct {
	bin string
	how How
	err error
}

// New is a Resolver for host, the host module's parsed go.mod (nil without
// one). env is the environment the go command runs in, and its PATH is the
// one searched.
func New(host *modfile.File, env []string) *Resolver {
	r := &Resolver{
		tools:    map[string]bool{},
		requires: map[string]string{},
		replaced: map[string]bool{},
		env:      env,
		done:     map[string]result{},
	}
	if host == nil || host.Syntax == nil {
		return r
	}
	r.dir = filepath.Dir(host.Syntax.Name)
	if host.Module != nil {
		r.self = host.Module.Mod.Path
	}
	for _, t := range host.Tool {
		r.tools[t.Path] = true
	}
	for _, q := range host.Require {
		r.requires[q.Mod.Path] = q.Mod.Version
	}
	for _, p := range host.Replace {
		r.replaced[p.Old.Path] = true
	}
	return r
}

// Version is the version of modPath the host requires, "" where it requires
// none.
func (r *Resolver) Version(modPath string) string { return r.requires[modPath] }

// Command is the executable for the Go command pkg (an import path such as
// golang.org/x/mobile/cmd/gomobile), and how it was found. A tool or a
// required module is built once per version, with the go command only then.
func (r *Resolver) Command(pkg string) (string, How, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if res, ok := r.done[pkg]; ok {
		return res.bin, res.how, res.err
	}
	bin, how, err := r.resolve(pkg)
	r.done[pkg] = result{bin, how, err}
	return bin, how, err
}

func (r *Resolver) resolve(pkg string) (string, How, error) {
	name := path.Base(pkg)
	how := ViaRequire
	if r.tools[pkg] {
		how = ViaTool
	}
	modPath, version := r.module(pkg)
	if how == ViaTool && modPath == "" {
		// A tool of the host module itself is its source as it stands.
		modPath, version = r.self, "local"
	}
	if modPath != "" {
		bin, err := cacheBin(modPath, version, name)
		if err != nil {
			return "", how, err
		}
		// A version is immutable, so its build is reused without the go
		// command; a replaced module or the host's own is whatever its
		// directory holds now, which Go's build cache makes cheap to ask.
		if version != "local" && !r.replaced[modPath] && isFile(bin) {
			return bin, how, nil
		}
		if _, err := goCmd(r.dir, r.env, "build", "-o", bin, pkg); err != nil {
			return "", how, err
		}
		return bin, how, nil
	}
	if bin := lookPath(name, r.env); bin != "" {
		return bin, ViaPath, nil
	}
	bin, err := cacheBin(pkg, "latest", name)
	if err != nil {
		return "", ViaLatest, err
	}
	if info, err := os.Stat(bin); err == nil && time.Since(info.ModTime()) < latestFor {
		return bin, ViaLatest, nil
	}
	if _, err := goCmd("", append(r.env, "GOBIN="+filepath.Dir(bin)), "install", pkg+"@latest"); err != nil {
		return "", ViaLatest, err
	}
	// install leaves an unchanged binary's time alone.
	now := time.Now()
	_ = os.Chtimes(bin, now, now)
	return bin, ViaLatest, nil
}

// module is the required module pkg is in, the longest that holds it.
func (r *Resolver) module(pkg string) (string, string) {
	for p := pkg; p != "." && p != "/"; p = path.Dir(p) {
		if v, ok := r.requires[p]; ok {
			return p, v
		}
	}
	return "", ""
}

// goCmd runs go with args in dir and answers its standard output.
func goCmd(dir string, env []string, args ...string) (string, error) {
	slog.Info("exec", "cmd", "go "+strings.Join(args, " "), "dir", dir)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = env
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out), nil
}

// cacheBin is where sngl keeps the command name built from modPath at
// version, "latest" for the release @latest found.
func cacheBin(modPath, version, name string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("gotool: %w", err)
	}
	esc, err := module.EscapePath(modPath)
	if err != nil {
		return "", fmt.Errorf("gotool: %w", err)
	}
	dir := filepath.Join(base, "sngl", "gotool", filepath.FromSlash(esc)+"@"+version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("gotool: %w", err)
	}
	return filepath.Join(dir, name+exeSuffix()), nil
}

// lookPath is exec.LookPath over env's PATH rather than the process's.
func lookPath(name string, env []string) string {
	p := os.Getenv("PATH")
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			p = v
		}
	}
	for _, dir := range filepath.SplitList(p) {
		if dir == "" {
			continue
		}
		f := filepath.Join(dir, name+exeSuffix())
		if info, err := os.Stat(f); err == nil && !info.IsDir() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
			return f
		}
	}
	return ""
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
