package android

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"time"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// Snapshot implements codegen.Snapshotter. It uses the same flow as sngl run
// (generate → build → install → launch) then captures a screenshot via ADB.
func (g *Generator) Snapshot(irPkg *ir.Package, lang codegen.LangTranslator, width, height int) ([]byte, error) {
	adb, err := fetchAdb()
	if err != nil {
		return nil, err
	}

	if err := ensureDevice(); err != nil {
		return nil, err
	}

	const appPkg = "sngl.snapshot.app"

	tmpDir, err := os.MkdirTemp("", "sngl-android-snapshot-*")
	if err != nil {
		return nil, fmt.Errorf("creating temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	opts := codegen.OptionsFromMap(map[string]any{
		"main":    true,
		"package": appPkg,
		"gradle":  false,
		// A recorded picture does not follow the phone.
		"theme": "light",
	})

	if err := codegen.Generate(g, &codegen.Request{
		Pkg:     irPkg,
		Lang:    lang,
		Options: opts,
	}, codegen.NewDirSink(tmpDir)); err != nil {
		return nil, fmt.Errorf("generating android code: %w", err)
	}

	component, err := launchComponent(tmpDir, appPkg)
	if err != nil {
		return nil, err
	}

	// Build → install → launch (same as sngl run)
	apk, err := g.Build(tmpDir, opts)
	if err != nil {
		return nil, fmt.Errorf("building APK: %w", err)
	}

	if err := adbInstall(apk, appPkg); err != nil {
		return nil, err
	}
	defer func() {
		exec.Command(adb, "shell", "am", "force-stop", appPkg).Run()
		exec.Command(adb, "uninstall", appPkg).Run()
	}()

	return launchAndCapture(adb, appPkg, component)
}

// activityHintFromFQCN extracts the activity short name from "pkg/.Activity"
// or "pkg/pkg.Activity" forms so it can be matched against dumpsys focus.
func activityHintFromFQCN(fqcn string) string {
	if _, after, ok := strings.Cut(fqcn, "/"); ok {
		rest := after
		if strings.HasPrefix(rest, ".") {
			return rest[1:]
		}
		if j := strings.LastIndex(rest, "."); j >= 0 {
			return rest[j+1:]
		}
		return rest
	}
	return ""
}

// launchAndCapture starts the activity at activityFQCN, waits for the package
// to gain window focus, sanity-checks that the app process didn't crash, then
// captures a PNG via screencap. Used by both single Snapshot and BatchSnapshot.
func launchAndCapture(adb, pkg, activityFQCN string) ([]byte, error) {
	// Clear logcat so any crash we surface below is from this run.
	exec.Command(adb, "logcat", "-c").Run()

	slog.Info("exec", "cmd", "adb launch", "activity", activityFQCN)
	launch := exec.Command(adb, "shell", "am", "start", "-n", activityFQCN)
	launch.Stdout = os.Stdout
	launch.Stderr = os.Stderr
	if err := launch.Run(); err != nil {
		return nil, fmt.Errorf("am start %s: %w", activityFQCN, err)
	}

	// Wait for our activity to reach the foreground, then give Compose
	// a moment to finish its first frame. The activity hint disambiguates
	// successive same-package launches in batch mode (the previous
	// activity's window can linger in dumpsys for a tick).
	hint := activityHintFromFQCN(activityFQCN)
	focusErr := waitForFocus(pkg, hint, 15*time.Second)

	// Verify the app process is still alive — without this, a crashed app
	// would screenshot the home screen and we'd silently capture garbage.
	if !isProcessAlive(adb, pkg) {
		trace := fetchCrashLog(adb, pkg)
		if trace == "" {
			trace = "(no AndroidRuntime crash trace found in logcat)"
		}
		return nil, fmt.Errorf("app %s crashed before snapshot:\n%s", pkg, trace)
	}
	if focusErr != nil {
		return nil, focusErr
	}
	time.Sleep(2 * time.Second)

	png, err := exec.Command(adb, "exec-out", "screencap", "-p").Output()
	if err != nil {
		return nil, fmt.Errorf("capturing screenshot: %w", err)
	}
	return png, nil
}

// isProcessAlive reports whether the given package's process is currently
// running on the connected device.
func isProcessAlive(adb, pkg string) bool {
	out, err := exec.Command(adb, "shell", "pidof", pkg).Output()
	if err != nil {
		return false
	}
	return len(strings.TrimSpace(string(out))) > 0
}

// fetchCrashLog returns the most recent AndroidRuntime FATAL EXCEPTION block
// from logcat. Caller should clear logcat before launch so this returns only
// crashes from the current run.
func fetchCrashLog(adb, pkg string) string {
	out, err := exec.Command(adb, "logcat", "-d", "-v", "time").Output()
	if err != nil {
		return ""
	}
	var trace []string
	capture := false
	for line := range strings.SplitSeq(string(out), "\n") {
		isRuntime := strings.Contains(line, "AndroidRuntime")
		if isRuntime && strings.Contains(line, "FATAL EXCEPTION") {
			capture = true
			trace = trace[:0]
		}
		if !capture {
			continue
		}
		if !isRuntime {
			break
		}
		trace = append(trace, line)
	}
	return strings.Join(trace, "\n")
}
