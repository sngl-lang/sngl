package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"duckfam.us/sngl/codegen/platform/android"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/gencache"
	"duckfam.us/sngl/internal/headless"
	"duckfam.us/sngl/internal/jdk"
	"duckfam.us/sngl/internal/testinputs"
	"duckfam.us/sngl/internal/testlaunch"
	"duckfam.us/sngl/internal/testsql"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/tools/txtar"
	"rsc.io/script"
	"rsc.io/script/scripttest"
)

func TestScript(t *testing.T) {
	scrubEnv(t)
	// Pre-detect the host go.mod from the test process's starting cwd (inside
	// the sngl repo) so that codegen.DetectHostGoMod can still resolve a
	// replace directive after the script test chdir's into its sandbox.
	if cwd, err := os.Getwd(); err == nil {
		if mod := findGoModAncestor(cwd); mod != "" {
			t.Setenv("SNGL_HOST_GO_MOD", mod)
		}
	}
	goEnvFile = hostGoEnvFile()
	// A script copies what the repository ships -- the examples -- from here
	// rather than holding a second copy of it.
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	startTestHTTP(t, root)
	defer removeSnglBin()
	defer testsql.Stop()
	// A script reaches the checkout through subprocesses go test cannot see:
	// `serve` builds sngl, a go: const evaluates by building a module that
	// replaces duckfam.us/sngl with it, and a script copies what it needs with
	// `exec cp`. Its binary links most of the module already, so the rest is
	// recorded whole.
	testinputs.Packages(t, root, "./...")
	testinputs.Tree(t, "example", "testdata/test_sized_compound_assign.sngl", "testdata/test_sized_conversions.sngl",
		"testdata/test_sized_float.sngl", "testdata/test_sized_int_basics.sngl", "testdata/test_sized_int_wraparound.sngl",
		"testdata/test_sized_uint.sngl")
	conds := scripttest.DefaultConds()
	// `gtk4` is true when the gtk4 development libraries are installed, so a
	// program can be compiled against them.
	conds["gtk4"] = script.BoolCondition(
		"gtk4 development libraries are available",
		exec.Command("pkg-config", "--exists", "gtk4").Run() == nil,
	)
	// `headless` is true inside the cage compositor `go tool verify` runs the
	// suite under, so a GUI program a script builds can run to completion
	// without a desktop and without reaching one.
	conds["headless"] = script.BoolCondition(
		"running inside the headless compositor",
		headless.Active(),
	)
	// `node` is true when a node binary is on PATH. Compile-time evaluation of
	// a pure js: function shells out to it; the CI image ships chromium and
	// GTK but no node, so those scripts guard with `[!node] skip`.
	conds["node"] = script.BoolCondition(
		"a node binary is available",
		func() bool { _, err := exec.LookPath("node"); return err == nil }(),
	)
	// `toolchain` is true where a script's `sngl build` and `sngl run`
	// compile -- under -update and -verify -- rather than answering from
	// their records, so a step running what they built has it to run.
	conds["toolchain"] = script.BoolCondition(
		"sngl build and sngl run use the toolchain rather than their records",
		*updateTestRuns || *verifyTestRuns,
	)
	// `ci` is true under GitLab CI. Used to quarantine a script that fails only
	// in the CI environment while it's being investigated, without losing the
	// coverage everywhere else.
	conds["ci"] = script.BoolCondition(
		"running under GitLab CI",
		os.Getenv("GITLAB_CI") == "true" || os.Getenv("CI") == "true",
	)
	// `android-jdk` / `android-sdk` mirror the two prerequisites the android
	// launcher checks before skipping. `[!exec:java]` is not enough: a JDK
	// outside the toolchain's supported window is on PATH but unusable, and
	// the SDK root is an env var rather than a binary.
	conds["android-jdk"] = script.BoolCondition(
		"a JDK the Android toolchain supports is available",
		func() bool {
			combo := androidtc.Default()
			_, reason := jdk.CompatibleHome(combo.JDKMin, combo.JDKMax)
			return reason == ""
		}(),
	)
	// `postgresql` and `mysql` are true where the engine's server binaries are
	// on PATH, so `sqlserver` can start one. The interpreter queries one on
	// every run; a launch answered from its record queries none, so CI runs
	// those without either.
	conds["postgresql"] = script.BoolCondition("a PostgreSQL server can be started", testsql.Available("postgresql"))
	conds["mysql"] = script.BoolCondition("a MySQL or MariaDB server can be started", testsql.Available("mysql"))
	conds["android-sdk"] = script.BoolCondition(
		"ANDROID_HOME or ANDROID_SDK_ROOT points at an Android SDK",
		os.Getenv("ANDROID_HOME") != "" || os.Getenv("ANDROID_SDK_ROOT") != "",
	)
	engine := &script.Engine{
		Cmds:  scriptCmds(),
		Conds: conds,
	}
	files, err := filepath.Glob("testdata/*.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".txt")
		t.Run(name, func(t *testing.T) {
			a, err := txtar.ParseFile(file)
			if err != nil {
				t.Fatal(err)
			}
			// The user's trust config is never a script's: each reads and
			// records its own. GOENV is pinned first, since the go command
			// finds its own config under the same directory.
			// A name that is the same on every run: the in-process sngl
			// runs in it, and go test hashes the directories a test changed
			// into by their paths.
			work := testinputs.TempDir(t)
			// The go command counts its own runs under the config
			// directory, and a script's `gobuild` record names the
			// script's tree, so its telemetry is off.
			telemetry := filepath.Join(work, "config", "go", "telemetry")
			if err := os.MkdirAll(telemetry, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(telemetry, "mode"), []byte("off"), 0o644); err != nil {
				t.Fatal(err)
			}
			env := append(os.Environ(), "WORK="+work, "GOENV="+goEnvFile, "XDG_CONFIG_HOME="+filepath.Join(work, "config"), "SNGL_ROOT="+root)
			s, err := script.NewState(context.Background(), work, env)
			if err != nil {
				t.Fatal(err)
			}
			records, rest, err := testlaunch.SplitArchive(a)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ExtractFiles(&txtar.Archive{Files: rest}); err != nil {
				t.Fatal(err)
			}
			testRuns = testlaunch.NewRecords(records, *updateTestRuns, *verifyTestRuns)
			android.KotlincRecords, android.MavenRecords = testRuns, testRuns
			defer func() { testRuns, android.KotlincRecords, android.MavenRecords = nil, nil, nil }()
			defer stopServers()
			scripttest.Run(t, engine, s, file, bytes.NewReader(a.Comment))
			if *updateTestRuns && !t.Failed() {
				if err := testlaunch.WriteArchive(file, a, rest, testRuns.Written()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// scrubEnv unsets, for the length of t, every variable scriptKeeps does not
// name. scripttest logs a script's whole environment under -v, and a
// developer's shell exports credentials a test has no business reading, let
// alone printing. The process's own environment is what is scrubbed, not
// only the scripts': `sngl` runs in-process, reading it and handing it to
// the toolchains and programs it launches.
func scrubEnv(t *testing.T) {
	for _, kv := range os.Environ() {
		name, value, _ := strings.Cut(kv, "=")
		if scriptKeeps(name) {
			continue
		}
		os.Unsetenv(name)
		t.Cleanup(func() { os.Setenv(name, value) })
	}
}

// scriptKeeps reports whether a script, the toolchains it runs or the
// programs they build read the variable name.
func scriptKeeps(name string) bool {
	names := map[string]bool{
		"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
		"TMPDIR": true, "TZ": true, "LANG": true, "TERM": true, "COLORTERM": true,
		"CI": true, "GITLAB_CI": true,
		"DISPLAY": true, "WAYLAND_DISPLAY": true, "DBUS_SESSION_BUS_ADDRESS": true,
		"JAVA_HOME": true, "HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true,
		"http_proxy": true, "https_proxy": true, "no_proxy": true,
		"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
		"CC": true, "CXX": true, "PKG_CONFIG_PATH": true, "LD_LIBRARY_PATH": true,
		// The git status behind go build's revision stamp would otherwise
		// take the index lock and change .git's time, which CI sets this to
		// keep still (.gitlab-ci.yml). Not GIT_ as a prefix: a GIT_DIR would
		// point a script's own git at the checkout.
		"GIT_OPTIONAL_LOCKS": true,
	}
	prefixes := []string{"LC_", "GO", "CGO_", "SNGL_", "ANDROID_", "GRADLE_", "XDG_", "GTK_", "GDK_", "GSK_", "WLR_"}
	return names[name] || slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// Without -update or -verify a launch is answered from its testrun/ record, so
// CI needs no toolchain, display or browser to run one.
var (
	updateTestRuns = flag.Bool("update", false, "rerun the test programs scripts launch whose inputs moved, and rewrite their testrun/ records")
	verifyTestRuns = flag.Bool("verify", false, "rerun every test program scripts launch, whatever its testrun/ record says")
)

func scriptCmds() map[string]script.Cmd {
	cmds := scripttest.DefaultCmds()
	cmds["sngl"] = snglCmd()
	cmds["cmpgen"] = cmpGenCmd()
	cmds["serve"] = serveCmd()
	cmds["fetch"] = fetchCmd()
	cmds["gobuild"] = gobuildCmd()
	cmds["gorun"] = gorunCmd()
	cmds["gotest"] = gotestCmd()
	cmds["sqlserver"] = sqlserverCmd()
	return cmds
}

// cmpGenCmd is `cmp` for two generated files, ignoring the header line naming
// the source they came from. Two spellings of one program -- a top-level body
// and the window it is shorthand for -- differ in nothing else, and asserting
// that directly says more than a handful of greps chosen after the fact.
func cmpGenCmd() script.Cmd {
	return script.Command(
		script.CmdUsage{
			Summary: "compare two generated files, ignoring the generated-from header",
			Args:    "file1 file2",
		},
		func(st *script.State, args ...string) (script.WaitFunc, error) {
			if len(args) != 2 {
				return nil, script.ErrUsage
			}
			read := func(name string) (string, error) {
				b, err := os.ReadFile(st.Path(name))
				if err != nil {
					return "", err
				}
				var keep []string
				for line := range strings.SplitSeq(string(b), "\n") {
					if strings.Contains(line, "Code generated by sngl") {
						continue
					}
					keep = append(keep, line)
				}
				return strings.Join(keep, "\n"), nil
			}
			a, err := read(args[0])
			if err != nil {
				return nil, err
			}
			b, err := read(args[1])
			if err != nil {
				return nil, err
			}
			if a != b {
				return nil, fmt.Errorf("%s and %s differ:\n%s", args[0], args[1], lineDiff(a, b))
			}
			return nil, nil
		},
	)
}

// lineDiff reports the first differing line, which is enough to identify what
// diverged between two spellings of one program.
func lineDiff(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(la) || i < len(lb); i++ {
		var x, y string
		if i < len(la) {
			x = la[i]
		}
		if i < len(lb) {
			y = lb[i]
		}
		if x != y {
			return fmt.Sprintf("line %d:\n  -%s\n  +%s", i+1, x, y)
		}
	}
	return ""
}

func snglCmd() script.Cmd {
	return script.Command(
		script.CmdUsage{
			Summary: "run sngl subcommand in-process",
			Args:    "args...",
		},
		func(s *script.State, args ...string) (script.WaitFunc, error) {
			oldOut := os.Stdout
			rOut, wOut, err := os.Pipe()
			if err != nil {
				return nil, err
			}
			os.Stdout = wOut

			oldErr := os.Stderr
			rErr, wErr, err := os.Pipe()
			if err != nil {
				wOut.Close()
				rOut.Close()
				os.Stdout = oldOut
				return nil, err
			}
			os.Stderr = wErr

			// Read pipes in background to avoid deadlock.
			var stdoutBuf, stderrBuf strings.Builder
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); io.Copy(&stdoutBuf, rOut) }()
			go func() { defer wg.Done(); io.Copy(&stderrBuf, rErr) }()

			oldDir, _ := os.Getwd()
			os.Chdir(s.Getwd())

			// In-process sngl reads the process environment, so a var set
			// with `env VAR=value` has to be applied to it — only the keys
			// that differ, with the originals kept for the restore below.
			//
			// What the process has is read from os.Environ, which go test
			// does not count as reading any one variable: os.LookupEnv
			// would make every variable the script carries an input of the
			// result, among them the D-Bus address and runtime dir a
			// headless session (go tool verify's) picks afresh each run.
			origEnv := map[string]string{}
			origUnset := map[string]bool{}
			scriptEnv := map[string]string{}
			for _, kv := range s.Environ() {
				if before, after, ok := strings.Cut(kv, "="); ok {
					scriptEnv[before] = after
				}
			}
			procEnv := map[string]string{}
			for _, kv := range os.Environ() {
				if before, after, ok := strings.Cut(kv, "="); ok {
					procEnv[before] = after
				}
			}
			for k, v := range scriptEnv {
				if cur, ok := procEnv[k]; ok {
					if cur == v {
						continue
					}
					origEnv[k] = cur
				} else {
					origUnset[k] = true
				}
				os.Setenv(k, v)
			}

			// Reset flags to defaults so prior invocations don't leak state,
			// and forget the store's verdicts, which hold for one build.
			resetFlags(rootCmd)
			gencache.ResetDefault()
			rootCmd.SetArgs(args)
			rootCmd.SilenceUsage = true
			rootCmd.SilenceErrors = true
			cmdErr := rootCmd.Execute()

			os.Chdir(oldDir)
			for k, v := range origEnv {
				os.Setenv(k, v)
			}
			for k := range origUnset {
				os.Unsetenv(k)
			}
			// Mirror main(): print the command error to stderr so script
			// assertions like `stderr some-text` can match it.
			if cmdErr != nil {
				fmt.Fprintln(wErr, cmdErr)
			}
			wOut.Close()
			wErr.Close()
			os.Stdout = oldOut
			os.Stderr = oldErr
			wg.Wait()
			rOut.Close()
			rErr.Close()

			return func(*script.State) (string, string, error) {
				return stdoutBuf.String(), stderrBuf.String(), cmdErr
			}, nil
		},
	)
}

// goEnvFile is the go command's own config file as the test process found
// it, before a script moves XDG_CONFIG_HOME.
var goEnvFile string

func hostGoEnvFile() string {
	out, err := exec.Command("go", "env", "GOENV").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func findGoModAncestor(start string) string {
	dir, err := filepath.Abs(start)
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(dir, "go.mod")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// pflag's slice values append on Set, so a reset goes through
// SliceValue.Replace where available and a plain Set against DefValue otherwise.
func resetFlags(cmd *cobra.Command) {
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			sv.Replace(nil)
		} else {
			f.Value.Set(f.DefValue)
		}
		f.Changed = false
	})
	for _, sub := range cmd.Commands() {
		resetFlags(sub)
	}
}
