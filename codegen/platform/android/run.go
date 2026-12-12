package android

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/apksign"
	"duckfam.us/sngl/internal/jdk"
	"duckfam.us/sngl/ir"
)

// androidTool locates an Android SDK tool by name. It checks PATH first,
// then falls back to known subdirectories under ANDROID_HOME.
var androidToolDirs = map[string]string{
	"adb":      "platform-tools",
	"emulator": "emulator",
}

// sdkRoot returns the Android SDK root directory from ANDROID_HOME or
// ANDROID_SDK_ROOT, or "" if neither is set.
func sdkRoot() string {
	if home := os.Getenv("ANDROID_HOME"); home != "" {
		return home
	}
	return os.Getenv("ANDROID_SDK_ROOT")
}

func androidTool(name string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	subdir, ok := androidToolDirs[name]
	home := sdkRoot()
	if ok && home != "" {
		p := filepath.Join(home, subdir, name+exeSuffix())
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if name == "adb" {
		if p := cachedAdb(); fileExists(p) {
			return p, nil
		}
	}
	if home == "" {
		return "", fmt.Errorf("%s not found in PATH and ANDROID_HOME is not set", name)
	}
	return "", fmt.Errorf("%s not found in PATH or ANDROID_HOME (%s)", name, home)
}

// cachedAdb is where fetchAdb puts adb: Google's platform-tools, which may
// be downloaded but not redistributed, so it comes from Google rather than
// from sngl-lang/android-tools.
func cachedAdb() string {
	return filepath.Join(toolchainCacheDir(), "platform-tools", "adb"+exeSuffix())
}

// fetchAdb is adb, downloaded into the toolchain cache when neither PATH nor
// the SDK has one. Only `sngl run` and screenshots fetch it; a test runner
// that finds no adb skips instead.
func fetchAdb() (string, error) {
	if p, err := androidTool("adb"); err == nil {
		return p, nil
	}
	dest := filepath.Dir(cachedAdb())
	if err := fetchSDKPackage("platform-tools", dest, "Android platform-tools"); err != nil {
		return "", fmt.Errorf("adb not found and could not be fetched (%w); install platform-tools or set ANDROID_HOME", err)
	}
	p := cachedAdb()
	if !fileExists(p) {
		return "", fmt.Errorf("adb not found in the downloaded platform-tools")
	}
	// The archive does not always carry the execute bit.
	os.Chmod(p, 0o755)
	return p, nil
}

// androidEnv returns the current environment with ANDROID_SDK_ROOT set
// (needed by the emulator even when launched by absolute path).
func androidEnv() []string {
	env := os.Environ()
	home := sdkRoot()
	if home == "" {
		return env
	}
	// Ensure both vars are set so tools can find system images
	hasHome, hasRoot := false, false
	for _, e := range env {
		if strings.HasPrefix(e, "ANDROID_HOME=") {
			hasHome = true
		}
		if strings.HasPrefix(e, "ANDROID_SDK_ROOT=") {
			hasRoot = true
		}
	}
	if !hasHome {
		env = append(env, "ANDROID_HOME="+home)
	}
	if !hasRoot {
		env = append(env, "ANDROID_SDK_ROOT="+home)
	}
	return env
}

// setEnv sets key=value in env, replacing any existing entry for key.
func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func init() {
	codegen.RegisterCommand("android.install", func(opts *ir.StructLit, args []any) (any, error) {
		dir, _ := args[0].(string)
		return nil, (&Generator{}).Run(dir, opts)
	})
	codegen.RegisterCommand("android.buildApk", func(opts *ir.StructLit, args []any) (any, error) {
		dir, _ := args[0].(string)
		out, _ := args[1].(string)
		apk, err := (&Generator{}).Build(dir, opts)
		if err != nil {
			return nil, err
		}
		return nil, moveFile(apk, out)
	})
}

// moveFile renames src to dst, copying across file systems.
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return err
	}
	return os.Remove(src)
}

// Run answers `android.install`, android's run command. It builds the
// Android project, ensures an ADB device is available (starting an emulator
// if needed), installs the APK, and launches the main activity.
func (g *Generator) Run(dir string, opts *ir.StructLit) error {
	var cfg Config
	if err := codegen.ApplyOptions(&cfg, opts); err != nil {
		return fmt.Errorf("android: %w", err)
	}
	cfg = cfg.withDefaults()
	cfg.GoLib = dirExists(filepath.Join(dir, "golib"))
	pkg := cfg.Package
	if cfg.UseGradle() {
		if p, err := readPackage(dir); err == nil {
			pkg = p
		}
	}

	// The launcher is resolved from what was generated before anything is
	// built or a device is asked for: an app with none is declined.
	component, err := launchComponent(dir, pkg)
	if err != nil {
		return err
	}

	if _, err := fetchAdb(); err != nil {
		return err
	}

	if err := ensureDevice(); err != nil {
		return err
	}

	apk, err := g.Build(dir, opts)
	if err != nil {
		return err
	}

	if err := adbInstall(apk, pkg); err != nil {
		return err
	}

	adb, _ := androidTool("adb")
	// Clear logcat so any FATAL EXCEPTION we surface is from this run.
	exec.Command(adb, "logcat", "-c").Run()

	if err := adbLaunch(component); err != nil {
		return err
	}

	return tailAppLogcat(adb, pkg)
}

// tailAppLogcat streams logcat output for the package's process to stdout
// until the process exits. If the process never starts (or dies before we
// observe it), the most recent AndroidRuntime crash trace is printed.
// Returns an error when the app crashes; nil when the user kills the
// streaming session (Ctrl-C) or the app exits cleanly.
func tailAppLogcat(adb, pkg string) error {
	// Wait briefly for the app's PID to show up. A crash during onCreate
	// is fast enough that pidof never sees it — in that case we fall
	// through to fetchCrashLog.
	var pid string
	for range 30 {
		if out, err := exec.Command(adb, "shell", "pidof", pkg).Output(); err == nil {
			if p := strings.TrimSpace(string(out)); p != "" {
				pid = p
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if pid == "" {
		if trace := fetchCrashLog(adb, pkg); trace != "" {
			fmt.Fprintln(os.Stderr, trace)
		}
		return fmt.Errorf("app %s did not start (no pid)", pkg)
	}
	fmt.Fprintf(os.Stderr, "[sngl] tailing logcat for %s (pid %s) — Ctrl-C to stop\n", pkg, pid)
	// Stream logcat filtered to the app's pid until the process exits.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tail := exec.CommandContext(ctx, adb, "logcat", "--pid="+pid, "-v", "time")
	tail.Stdout = os.Stdout
	tail.Stderr = os.Stderr
	tailDone := make(chan error, 1)
	go func() { tailDone <- tail.Run() }()
	// Poll process liveness; cancel the logcat stream once the app dies
	// so the function returns instead of blocking forever.
	for {
		select {
		case err := <-tailDone:
			return err
		case <-time.After(1 * time.Second):
			if !isProcessAlive(adb, pkg) {
				cancel()
				<-tailDone
				if trace := fetchCrashLog(adb, pkg); trace != "" {
					fmt.Fprintln(os.Stderr, trace)
					return fmt.Errorf("app %s crashed", pkg)
				}
				return nil
			}
		}
	}
}

func readPackage(dir string) (string, error) {
	path := filepath.Join(dir, "app", "build.gradle.kts")
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("reading build.gradle.kts: %w", err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "namespace") || strings.HasPrefix(line, "applicationId") {
			if i := strings.Index(line, `"`); i >= 0 {
				if j := strings.LastIndex(line, `"`); j > i {
					return line[i+1 : j], nil
				}
			}
		}
	}
	return "app", nil
}

func gradleBuild(dir string, combo androidtc.Combo) error {
	jdkHome, jdkReason := jdk.CompatibleHome(combo.JDKMin, combo.JDKMax)
	if jdkReason != "" {
		return fmt.Errorf("android build: %s", jdkReason)
	}
	gradle := filepath.Join(dir, "gradlew")
	if info, err := os.Stat(gradle); err != nil {
		var lookErr error
		gradle, lookErr = exec.LookPath("gradle")
		if lookErr != nil {
			return fmt.Errorf("neither gradlew nor gradle found (install Gradle or use Android Studio)")
		}
	} else if info.Mode()&0o111 == 0 {
		os.Chmod(gradle, 0o755)
	}

	slog.Info("exec", "cmd", "gradle assembleDebug", "dir", dir, "java", jdkHome)
	build := exec.Command(gradle, "assembleDebug")
	build.Dir = dir
	build.Env = jdk.Env(jdkHome)
	build.Stdout = os.Stdout
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("gradle build failed: %w", err)
	}
	return nil
}

// adbInstall installs apk over pkg. A device keeps an installed app only
// for an update signed with the same key, so an app last installed from
// another build -- Gradle's debug keystore, or a debug key since replaced --
// is refused with INSTALL_FAILED_UPDATE_INCOMPATIBLE; that one is
// uninstalled, losing its data, and the install retried.
func adbInstall(apk, pkg string) error {
	adb, _ := androidTool("adb")
	slog.Info("exec", "cmd", "adb install", "apk", apk)
	var out bytes.Buffer
	install := exec.Command(adb, "install", "-r", "-d", apk)
	install.Stdout = io.MultiWriter(os.Stdout, &out)
	install.Stderr = io.MultiWriter(os.Stderr, &out)
	err := install.Run()
	if err == nil {
		return nil
	}
	if pkg == "" || !strings.Contains(out.String(), "INSTALL_FAILED_UPDATE_INCOMPATIBLE") {
		return fmt.Errorf("adb install failed: %w", err)
	}
	// Replacing it means uninstalling it, which loses its data, so that is
	// done only for a debug build -- Gradle's, or an earlier sngl key's. One
	// signed with any other key may be the user's own release of the app.
	debug, why := installedIsDebug(adb, pkg)
	if !debug {
		return fmt.Errorf("%s is already installed, signed with a key that is not a debug key (%s); it may be a release build, so sngl will not uninstall it: run `adb uninstall %s` yourself to replace it, which loses its data", pkg, why, pkg)
	}
	fmt.Fprintf(os.Stderr, "sngl: %s is installed as a debug build signed with another key; uninstalling it (its data is lost) and installing again\n", pkg)
	if err := exec.Command(adb, "uninstall", pkg).Run(); err != nil {
		return fmt.Errorf("adb uninstall %s: %w", pkg, err)
	}
	retry := exec.Command(adb, "install", "-d", apk)
	retry.Stdout = os.Stdout
	retry.Stderr = os.Stderr
	if err := retry.Run(); err != nil {
		return fmt.Errorf("adb install failed: %w", err)
	}
	return nil
}

// installedIsDebug reports whether the installed pkg is signed with a debug
// certificate, reading the APK the device has; why says what was found.
func installedIsDebug(adb, pkg string) (bool, string) {
	out, err := exec.Command(adb, "shell", "pm", "path", pkg).Output()
	if err != nil {
		return false, "its APK could not be found"
	}
	var remote string
	for line := range strings.SplitSeq(string(out), "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "package:"); ok && strings.HasSuffix(p, "/base.apk") {
			remote = p
		}
	}
	if remote == "" {
		return false, "its APK could not be found"
	}
	dir, err := os.MkdirTemp("", "sngl-installed-")
	if err != nil {
		return false, err.Error()
	}
	defer os.RemoveAll(dir)
	local := filepath.Join(dir, "base.apk")
	if err := exec.Command(adb, "pull", remote, local).Run(); err != nil {
		return false, "its APK could not be read"
	}
	data, err := os.ReadFile(local)
	if err != nil {
		return false, err.Error()
	}
	certs, err := apksign.SignerCerts(data)
	if err != nil {
		return false, "its signature could not be read: " + err.Error()
	}
	if len(certs) == 0 {
		return false, "it carries no certificate"
	}
	if !apksign.IsDebug(certs) {
		return false, "signed by " + certs[0].Subject.String()
	}
	return true, ""
}

// launchComponent is the component `am start -n` starts for the app the
// project in dir builds: pkg and the launcher activity its manifest names,
// which is a program's own activity component where it declares one
// (Config.activities), named as the program named it. An app whose manifest
// has no launcher activity, or none that can be read, is declined: there is
// nothing to start.
func launchComponent(dir, pkg string) (string, error) {
	for _, path := range []string{filepath.Join(dir, "AndroidManifest.xml"), filepath.Join(dir, "app", "src", "main", "AndroidManifest.xml")} {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if name := launcherActivity(data); name != "" {
			return pkg + "/" + name, nil
		}
		break
	}
	return "", ir.Decline("android", "the app has no launcher: no activity in %s carries the MAIN/LAUNCHER intent filter; add #[android.launcher] to the activity component to start", pkg)
}

// launcherActivity is the android:name of the manifest's activity with an
// intent filter holding action MAIN and category LAUNCHER, as isLauncher
// asks, "" for none.
func launcherActivity(manifest []byte) string {
	type named struct {
		Name string `xml:"name,attr"`
	}
	var m struct {
		Activities []struct {
			Name    string `xml:"name,attr"`
			Filters []struct {
				Actions    []named `xml:"action"`
				Categories []named `xml:"category"`
			} `xml:"intent-filter"`
		} `xml:"application>activity"`
	}
	if xml.Unmarshal(manifest, &m) != nil {
		return ""
	}
	has := func(l []named, name string) bool {
		return slices.ContainsFunc(l, func(n named) bool { return n.Name == name })
	}
	for _, a := range m.Activities {
		for _, f := range a.Filters {
			if has(f.Actions, launcherAction) && has(f.Categories, launcherCategory) {
				return a.Name
			}
		}
	}
	return ""
}

func adbLaunch(component string) error {
	adb, _ := androidTool("adb")
	slog.Info("exec", "cmd", "adb launch", "activity", component)
	launch := exec.Command(adb, "shell", "am", "start", "-n", component)
	launch.Stdout = os.Stdout
	launch.Stderr = os.Stderr
	return launch.Run()
}

// ensureDevice selects an ADB device, starting an Android emulator only when
// none is connected. The choice is exported as ANDROID_SERIAL, which every
// later adb command inherits: with two transports attached -- one phone over
// both an IP and its mDNS pairing -- a bare `adb install` refuses to pick.
func ensureDevice() error {
	serial, err := connectedDevice()
	if err != nil {
		return err
	}
	if serial != "" {
		return useDevice(serial)
	}

	fmt.Fprintln(os.Stderr, "sngl: no ADB device found, starting emulator...")

	avd, err := pickAVD()
	if err != nil {
		return err
	}

	emulatorPath, err := androidTool("emulator")
	if err != nil {
		return err
	}

	emu := exec.Command(emulatorPath, "-avd", avd, "-no-snapshot-load")
	emuEnv := androidEnv()
	// The emulator bundles Qt with only xcb/offscreen plugins — force xcb
	// so it works on Wayland compositors (Sway, GNOME Wayland, etc.)
	emuEnv = setEnv(emuEnv, "QT_QPA_PLATFORM", "xcb")
	emu.Env = emuEnv
	emu.Stdout = os.Stderr
	emu.Stderr = os.Stderr
	if err := emu.Start(); err != nil {
		return fmt.Errorf("starting emulator: %w", err)
	}
	go emu.Wait()

	fmt.Fprintf(os.Stderr, "sngl: waiting for emulator %q...\n", avd)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	adb, _ := androidTool("adb")
	wait := exec.CommandContext(ctx, adb, "wait-for-device")
	if err := wait.Run(); err != nil {
		return fmt.Errorf("timed out waiting for emulator (120s)")
	}

	for {
		if ctx.Err() != nil {
			return fmt.Errorf("timed out waiting for emulator boot")
		}
		out, _ := exec.Command(adb, "shell", "getprop", "sys.boot_completed").Output()
		if strings.TrimSpace(string(out)) == "1" {
			break
		}
		time.Sleep(2 * time.Second)
	}

	fmt.Fprintln(os.Stderr, "sngl: emulator ready")
	serial, err = connectedDevice()
	if err != nil {
		return err
	}
	if serial == "" {
		return fmt.Errorf("emulator booted but adb lists no device")
	}
	return useDevice(serial)
}

func useDevice(serial string) error {
	if os.Getenv("ANDROID_SERIAL") == serial {
		return nil
	}
	fmt.Fprintf(os.Stderr, "sngl: using device %s\n", serial)
	return os.Setenv("ANDROID_SERIAL", serial)
}

// connectedDevice returns the serial of a ready ADB device, or "" when none is
// attached. A wireless device is found by the adb server's mDNS discovery,
// which has not run yet on the listing that started the server, so an empty
// listing is asked again for a few seconds before it is believed.
func connectedDevice() (string, error) {
	adb, err := androidTool("adb")
	if err != nil {
		return "", err
	}
	if err := exec.Command(adb, "start-server").Run(); err != nil {
		return "", fmt.Errorf("adb start-server: %w", err)
	}
	want := os.Getenv("ANDROID_SERIAL")
	var unready []string
	deadline := time.Now().Add(5 * time.Second)
	for {
		devs, err := listDevices(adb)
		if err != nil {
			return "", err
		}
		unready = unready[:0]
		for _, d := range devs {
			switch {
			case want != "" && d.serial != want:
			case d.state == "device":
				return d.serial, nil
			default:
				unready = append(unready, d.serial+" ("+d.state+")")
			}
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if want != "" {
		return "", fmt.Errorf("ANDROID_SERIAL=%s is not a connected, ready device", want)
	}
	// A phone that is plugged in but not authorized is the device the user
	// meant; booting an emulator beside it would install somewhere else.
	if len(unready) > 0 {
		return "", fmt.Errorf("adb device not ready: %s; authorize it on the device or disconnect it", strings.Join(unready, ", "))
	}
	return "", nil
}

type adbDevice struct {
	serial, state string
}

func listDevices(adb string) ([]adbDevice, error) {
	out, err := exec.Command(adb, "devices").Output()
	if err != nil {
		return nil, fmt.Errorf("adb devices: %w", err)
	}
	var devs []adbDevice
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of") || strings.HasPrefix(line, "*") {
			continue
		}
		if fields := strings.Fields(line); len(fields) >= 2 {
			devs = append(devs, adbDevice{serial: fields[0], state: fields[1]})
		}
	}
	return devs, nil
}

// waitForFocus polls until the given package's activity holds window focus,
// or the timeout elapses. This guards against screenshots taken before the
// app has fully launched (e.g. on a cold-booted emulator). When activityHint
// is non-empty, it also requires the focused window's name to contain the
// hint — used by batch snapshot to distinguish successive activities in the
// same package, since the previous activity's window can linger in dumpsys
// for a tick after force-stop.
func waitForFocus(pkg, activityHint string, timeout time.Duration) error {
	adb, _ := androidTool("adb")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		out, err := exec.Command(adb, "shell", "dumpsys", "window").Output()
		if err == nil {
			s := string(out)
			if focused := extractFocusWindow(s); strings.Contains(focused, pkg) {
				if activityHint == "" || strings.Contains(focused, activityHint) {
					return nil
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if activityHint != "" {
		return fmt.Errorf("timed out waiting for %s/%s to gain focus", pkg, activityHint)
	}
	return fmt.Errorf("timed out waiting for %s to gain focus", pkg)
}

// extractFocusWindow returns the contents of the first
// `mCurrentFocus=Window{...}` line in dumpsys window output. Returns "" if
// no such line is found.
func extractFocusWindow(s string) string {
	const marker = "mCurrentFocus=Window{"
	_, after, ok := strings.Cut(s, marker)
	if !ok {
		return ""
	}
	rest := after
	if before, _, ok := strings.Cut(rest, "}"); ok {
		return before
	}
	return rest
}

func pickAVD() (string, error) {
	// Allow explicit override via environment variable
	if avd := os.Getenv("SNGL_AVD"); avd != "" {
		return avd, nil
	}

	emulatorPath, err := androidTool("emulator")
	if err != nil {
		return "", err
	}
	cmd := exec.Command(emulatorPath, "-list-avds")
	cmd.Env = androidEnv()
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("listing AVDs: %w", err)
	}
	// Pick the last AVD (typically the newest API level)
	var last string
	for line := range strings.SplitSeq(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name != "" {
			last = name
		}
	}
	if last == "" {
		return "", fmt.Errorf("no Android Virtual Devices configured; create one with Android Studio or avdmanager")
	}
	return last, nil
}
