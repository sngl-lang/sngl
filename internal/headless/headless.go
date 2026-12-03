// Package headless runs GUI code inside a cage compositor so it renders
// without a desktop and never flashes on one.
//
// It exists as its own package because two callers need the same knowledge and
// neither should own it: test binaries self-wrap in TestMain
// (testutil.MaybeReexecUnderCage), and `go tool verify` wraps the commands it
// runs. A third caller is coming — every GUI platform needs this, not just
// gtk4 — so the cage discovery, the backend environment and the private
// runtime directory live here rather than being copied a third time.
package headless

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

// ActiveEnv marks a process, and its descendants, as already running inside a
// cage compositor so nested wrappers don't double-wrap.
const ActiveEnv = "SNGL_CAGE_ACTIVE"

// Active reports whether this process is already inside a cage compositor.
func Active() bool { return os.Getenv(ActiveEnv) != "" }

// HasDisplay reports whether a Wayland/X11 session is present. This says
// whether rendering would reach a real desktop, not whether rendering is
// possible: cage's headless backend supplies its own display.
func HasDisplay() bool {
	return os.Getenv("WAYLAND_DISPLAY") != "" || os.Getenv("DISPLAY") != ""
}

// Compositor returns the resolved cage path, or "" when cage is not installed.
func Compositor() string {
	path, err := exec.LookPath("cage")
	if err != nil {
		return ""
	}
	return path
}

// RuntimeDir creates a private XDG_RUNTIME_DIR for one compositor.
//
// Never the ambient one: cage names its socket wayland-0 and locks it, so two
// compositors sharing a runtime directory fight over the lock — and `go test
// ./...` starts one per package that self-wraps. A crashed run also leaves the
// lock behind, which would poison every later run in that directory. A bare
// container has no XDG_RUNTIME_DIR at all, and cage refuses to start without
// one, so this covers that too.
func RuntimeDir() (dir string, cleanup func(), err error) {
	dir, err = os.MkdirTemp("", "sngl-cage")
	if err != nil {
		return "", func() {}, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		os.RemoveAll(dir)
		return "", func() {}, err
	}
	return dir, func() { os.RemoveAll(dir) }, nil
}

// Env returns the environment a cage child needs: the wlroots headless backend
// and software renderer, so it runs with no real output and no GPU, plus the
// private runtime directory and the marker that stops descendants re-wrapping.
//
// Accessibility is off. Each GTK application otherwise starts an at-spi bus
// launcher, which starts a dbus-daemon of its own; nothing here reads the
// accessibility tree, and those daemons outlived the run.
//
// GTK draws its default light Adwaita whatever the host prefers. GTK 4.24.2
// took a dark host's choice from GSettings and from its own settings.ini,
// and recorded colors moved with the desktop's theme: GSettings is an empty
// store in memory, and GTK_THEME outranks settings.ini.
//
// GTK renders with cairo. On a host with Mesa its default GL renderer ran on
// llvmpipe and started slowly enough that a popover opened 100ms in asked for
// its popup before cage had configured the window, and waited forever.
func Env(runtimeDir string) []string {
	return []string{
		"WLR_BACKENDS=headless",
		"WLR_RENDERER=pixman",
		ActiveEnv + "=1",
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"GTK_A11Y=none",
		"NO_AT_BRIDGE=1",
		"GSETTINGS_BACKEND=memory",
		"GTK_THEME=Adwaita",
		"GSK_RENDERER=cairo",
	}
}

// sessionBus returns dbus-run-session, or "" when it is not installed.
//
// A cage child has no session bus, so the first GTK application in it
// autolaunched one through dbus-launch -- a daemon that detaches to init and
// survives the compositor, along with every service it activated (the desktop
// portal, the permission store, dconf). One test run left ten of each, and a
// container accumulates them until it runs out of pids, at which point
// Chromium cannot fork and the html browser tests hang or fail at random.
// dbus-run-session gives the run a bus of its own and stops it when the
// command exits.
//
// It does not stop what the bus activated, and the standard session config
// activates whatever the host has installed: on a KDE desktop Chromium's
// password store started ksecretd, which held the test's stdout open after the
// run and stalled `go test` two minutes on every run. sessionBusConfig is that
// config with no service directories, so the bus reaches only what the run
// itself starts -- as in a bare container, which has nothing to activate.
func sessionBus() string {
	path, err := exec.LookPath("dbus-run-session")
	if err != nil {
		return ""
	}
	return path
}

func sessionBusConfig(runtimeDir string) (string, error) {
	path := filepath.Join(runtimeDir, "session.conf")
	conf := `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:dir=` + runtimeDir + `</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`
	return path, os.WriteFile(path, []byte(conf), 0o600)
}

// CanStart reports whether cage runs a trivial command to completion here.
//
// Worth the probe because cage exits with its child's status, which makes a
// cage that cannot start indistinguishable from a failing suite — it would
// surface as a bare failure with no explanation.
func CanStart(compositor string, env []string) bool {
	probe, err := exec.LookPath("true")
	if err != nil {
		return true // can't probe; assume usable rather than skip everything
	}
	cmd := exec.Command(compositor, "--", probe)
	cmd.Env = append(os.Environ(), env...)
	return cmd.Run() == nil
}

// Wrap rewrites (command, args) to run under a headless compositor, returning
// the extra environment and a cleanup to call once the command has finished.
// When cage is unavailable it returns the command unchanged, and GUI code is
// expected to skip itself via SkipReason.
//
// cage runs this executable rather than the command, as a shim that execs it
// (see RunShim), so a binary calling Wrap must call RunShim first thing.
func Wrap(command string, args []string) (cmd string, wrapped []string, env []string, cleanup func()) {
	compositor := Compositor()
	if compositor == "" || Active() {
		return command, args, nil, func() {}
	}
	dir, cleanup, err := RuntimeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "note: no runtime dir for cage; GUI tests will skip:", err)
		return command, args, nil, func() {}
	}
	env = Env(dir)
	if !CanStart(compositor, env) {
		cleanup()
		fmt.Fprintln(os.Stderr, "note: cage is installed but will not start here; GUI tests will skip.")
		return command, args, nil, func() {}
	}
	self, err := os.Executable()
	if err != nil {
		cleanup()
		fmt.Fprintln(os.Stderr, "note: cannot find this executable to shim cage's child; GUI tests will skip:", err)
		return command, args, nil, func() {}
	}
	env = append(env, shimEnv+"=1")
	wrapped = append([]string{"--", self, command}, args...)
	if bus := sessionBus(); bus != "" {
		conf, err := sessionBusConfig(dir)
		if err != nil {
			cleanup()
			fmt.Fprintln(os.Stderr, "note: no session bus config for cage; GUI tests will skip:", err)
			return command, args, nil, func() {}
		}
		return bus, append([]string{"--config-file=" + conf, "--", compositor}, wrapped...), env, cleanup
	}
	return compositor, wrapped, env, cleanup
}

// SkipReason returns a non-empty reason when code that presents real windows
// must not run here.
//
// The invariant after a wrapper has run is: not inside cage ⟹ cage was absent
// or would not start, because cage is attempted regardless of whether a
// display is present. So the only reason to be here un-wrapped is that there
// is no compositor to contain the window.
func SkipReason() string {
	if Active() {
		return ""
	}
	if !HasDisplay() {
		return "GUI test needs cage (no display, and cage is unavailable here)"
	}
	return "GUI test needs a headless compositor (cage) to avoid flashing; run via `go tool verify` or install cage"
}

// shimEnv marks a process started by cage as Wrap's shim.
const shimEnv = "SNGL_CAGE_SHIM"

// RunShim runs the wrapped command and exits with its status when this
// process is Wrap's shim, and returns otherwise. Every binary that calls Wrap
// calls it first thing.
//
// The shim exists because of how cage notices that its child has exited: it
// reads EOF from a pipe whose write end the child inherits, and nothing marks
// that end close-on-exec, so every descendant inherits it as well and cage
// waits for the last of them. One left running outlives the command -- a test
// binary killed by its timeout leaves behind the `sngl test` it started, and
// that the Chromium it launched -- and so cage, the session bus around it and
// `go tool verify` waiting on both never exit. The shim keeps cage's pipe
// itself and starts the command with every descriptor past stderr marked
// close-on-exec, so cage exits when the shim does, which is when the command
// does.
func RunShim() {
	if os.Getenv(shimEnv) == "" {
		return
	}
	os.Unsetenv(shimEnv)
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "headless shim: no command")
		os.Exit(127)
	}
	closeInheritedOnExec()
	cmd := exec.Command(os.Args[1], os.Args[2:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "headless shim:", err)
		os.Exit(127)
	}
	// cage passes on the termination it is asked for; the command should
	// receive it rather than be orphaned by the shim's exit.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		for s := range sigs {
			cmd.Process.Signal(s)
		}
	}()
	err := cmd.Wait()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code := ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
		os.Exit(code)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "headless shim:", err)
		os.Exit(127)
	}
	os.Exit(0)
}
