// Command verify runs project checks and tests, and with -cover reports
// per-package coverage.
//
// Steps:
//  1. go generate <packages>
//  2. go mod tidy
//  3. go fmt <packages>
//  4. go tool mdox fmt --soft-wraps <markdown files>
//  5. go fix <packages>
//  6. go vet <packages>
//  7. go tool deadcode -test <packages>, which fails on a function nothing
//     reaches (deadcode.go)
//  8. go test <packages>, with -coverpkg=<packages> -coverprofile=... under -cover
//
// <packages> is ./... less what git ignores (goPackages): the go command
// reads no .gitignore, so ./... built, vetted and counted the scratch packages
// under the ignored tmp/.
//
// Step 8 runs without coverage unless -cover is given, so a package whose
// inputs stand still is answered from the build cache. -cover collects
// cross-package coverage, so packages exercised by integration tests (e.g.
// codegen/lang/* through codegen/platform/*) are credited for the statements
// they execute, not just statements covered by their own package's tests; but
// -coverpkg instruments every package into every test binary, so an edit to
// any package changes every binary and go test can replay no result. CI's
// branch pipelines run without it and main's measure coverage.
//
// The -dry flag skips file-mutating steps: generate is skipped entirely,
// mod tidy, fmt, mdox fmt, and fix run in check-only mode (reporting
// differences without writing), and SNGL_FMT_DOCS is not set for tests.
//
// By default the test step runs with -short, skipping the slow/heavy tests
// (android fixtures, Robolectric round-trips) so routine and background runs
// stay light. The -full flag drops -short to run the complete suite (and keeps
// the raised 45m timeout for it). The gating itself lives in the tests
// (testing.Short() / the `[short]` scripttest cond).
//
// There is no `sngl test --platform=all ./...` step: the examples are the
// only tests ./... reaches, and cmd/sngl's examples_runs.txt runs them on every
// target, answered from its records -- a launch is rerun only when what it
// launches moved. Run unrecorded here, every launch needed every toolchain and
// a display, which CI does not have.
//
// -only lint runs steps 1-7 and -only test step 8.
//
// -deadcode=false skips step 7. The tool builds SSA for every package and
// test variant at once and holds about 5GB however its roots are split -- one
// root, cmd/sngl, alone takes 5.4GB -- so CI, whose job containers are given
// less, runs without it and the step is held locally.
//
// -update runs none of them. It reruns, under the same headless compositor,
// the tests of every package that holds recorded runs or goldens -- each
// declares an `update` flag (recordPackages) -- with -update, which rewrites
// whichever records moved: the root goldens, cmd/sngl's scripts, and the
// records html, internal/build and internal/lower keep, which a codegen
// change makes stale as surely as the first two. It also runs the tests of
// each package keeping a testdata/test_run whose digest moved -- one whose
// tests link what CI lacks, as the host's GTK -- and writes it again; step 8
// leaves such a package out while its digest stands (testrun.go).
//
// Usage: go tool verify [-v] [-dry] [-full] [-cover] [-deadcode=false] [-only lint|test] [-update]
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"duckfam.us/sngl/internal/buildtoken"
	"duckfam.us/sngl/internal/headless"
)

var failRE = regexp.MustCompile(`^FAIL\s+(\S+)`)

// wrapHeadless rewrites (command, args) to run under a headless compositor.
// The knowledge of how to do that lives in internal/headless, shared with the
// test binaries that self-wrap in TestMain.
func wrapHeadless(command string, args []string) (string, []string, []string) {
	cmd, wrapped, env, cleanup := headless.Wrap(command, args)
	cleanups = append(cleanups, cleanup)
	return cmd, wrapped, env
}

// cleanups remove what this run created: each compositor's private runtime
// dir (wrapHeadless is called once per wrapped step, so these accumulate) and
// the coverage profile. os.Exit skips defers, so every exit path goes through
// exit() -- a deferred remove of the profile left 300MB in the temp dir after
// every failing run.
var cleanups []func()

// cleanup removes everything this run created so far.
func cleanup() {
	for _, c := range cleanups {
		c()
	}
	cleanups = nil
}

// exit terminates verify, removing anything it created on the way out.
func exit(code int) {
	cleanup()
	os.Exit(code)
}

type pkgResult struct {
	name     string
	stmts    int
	covered  int
	failed   bool
	hadTests bool
}

func (r pkgResult) coverage() float64 {
	if r.stmts == 0 {
		return 0
	}
	return 100 * float64(r.covered) / float64(r.stmts)
}

func main() {
	// cage runs this binary as the shim around each wrapped step.
	headless.RunShim()

	verbose := flag.Bool("v", false, "pass -v to go test")
	dry := flag.Bool("dry", false, "skip file-mutating steps")
	full := flag.Bool("full", false, "run the slow/heavy tests too (android fixtures, Robolectric); default skips them")
	only := flag.String("only", "", "run only the `lint` steps (1-7) or the `test` step (8); both when empty")
	update := flag.Bool("update", false, "rerecord every package's recorded runs and goldens instead of verifying")
	cover := flag.Bool("cover", false, "measure cross-package coverage in the test step, which reruns every package")
	dead := flag.Bool("deadcode", true, "run the deadcode step (7), which holds about 5GB")
	flag.Parse()

	log.SetFlags(0)

	// gtk4 presents real GtkWindows via cgo; the test steps run inside cage's
	// wlroots headless backend so they render without a desktop and never
	// reach the user's. Fyne uses its offscreen driver and needs no display.
	if headless.Compositor() == "" && *only != "lint" {
		log.Printf("note: cage not found; gtk4 GUI tests will skip. Install it (pacman -S cage) to run them headlessly.")
	}

	switch *only {
	case "", "lint", "test":
	default:
		log.Fatalf("-only %q: want lint or test", *only)
	}
	pkgs, err := goPackages(".")
	if err != nil {
		log.Fatalf("listing packages: %v", err)
	}
	if *update {
		if !rerecord(recordPackages(pkgs), *verbose) || !rerecordTestRuns(recordedTestRuns(pkgs), *verbose) {
			exit(1)
		}
		exit(0)
	}
	if *only != "test" {
		lint(*dry, *dead, pkgs)
	}
	if *only == "lint" {
		exit(0)
	}

	// Step 8: go test
	// The tests build from the checkout -- `sngl` proxies to ./cmd/sngl, and
	// a generated module replaces duckfam.us/sngl with it -- so an edit made
	// while they run is what some of them build. What failed then is the
	// tree's change and not the code's, and verify says so.
	before, err := treeState(".")
	if err != nil {
		log.Fatalf("reading the tree: %v", err)
	}
	tested, err := withoutRecordedTestRuns(pkgs)
	if err != nil {
		log.Print(err)
		exit(1)
	}
	if !runTests(*verbose, !*dry, *full, *cover, tested) {
		reportTreeChange(".", before)
		exit(1)
	}

	cleanup()
}

func runStep(name string, command string, args ...string) bool {
	return runStepEnv(name, nil, command, args...)
}

// runStepEnv is runStep with extra environment variables appended (used to
// point wrapped commands at the headless compositor backend).
func runStepEnv(name string, extraEnv []string, command string, args ...string) bool {
	fmt.Printf(">>> %s %s\n", command, strings.Join(args, " "))
	cmd := exec.Command(command, args...)
	if extraEnv != nil {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		log.Printf("%s failed: %v", name, err)
		return false
	}
	return true
}

// runCheckStep runs a command and fails if it produces any stdout output,
// indicating that files need changes.
func runCheckStep(name string, command string, args ...string) bool {
	fmt.Printf(">>> %s %s\n", command, strings.Join(args, " "))
	cmd := exec.Command(command, args...)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if buf.Len() > 0 {
		fmt.Print(buf.String())
		log.Printf("%s: files need changes", name)
		return false
	}
	if err != nil {
		log.Printf("%s failed: %v", name, err)
		return false
	}
	return true
}

// runTests is step 8, and reports whether it passed.
func runTests(verbose, fmtDocs, full, cover bool, pkgs []string) bool {
	args := []string{"test"}
	var profile string
	if cover {
		f, err := os.CreateTemp("", "sngl-verify-cover-*.out")
		if err != nil {
			log.Fatalf("create coverprofile: %v", err)
		}
		f.Close()
		profile = f.Name()
		cleanups = append(cleanups, func() { os.Remove(profile) })
		args = append(args, "-coverpkg="+strings.Join(pkgs, ","), "-coverprofile="+profile)
	}
	// Default to -short so the routine run (and background sessions) skips the
	// slow/heavy tests (android fixtures, Robolectric). `-full` opts into the
	// complete suite. testing.Short() / the `[short]` scripttest cond do the
	// actual gating; this just drives them.
	if !full {
		args = append(args, "-short")
	}
	// Raise the per-package timeout above Go's 10m default: under -full the cgo
	// GUI packages run close to the wall (the fyne suite alone ~560s) plus the
	// android fixtures + Robolectric, so on a loaded runner the default 10m
	// would flake into a timeout. The root package alone, its goldens and
	// recorded runs, now takes ~28m even under -short.
	args = append(args, "-timeout=45m")
	// Bound how many test binaries compile and run at once by memory rather
	// than by core count. Go's default is GOMAXPROCS, and building this
	// repo's own test binaries -- 87 packages, each instrumented by
	// -coverpkg=./... -- is the heaviest thing the suite does, well ahead of
	// anything it compiles from generated code. Measured on an 8-core, 15GB
	// box, peak resident across go/compile/link:
	//
	//     -p 2   1.62GB   2m57s, 4m42s
	//     -p 4   2.91GB   3m20s
	//     -p 8   4.15GB   2m42s, 3m28s
	//
	// This is a trade, not a free win: the wider setting is faster, and the
	// narrow one uses about a third of the memory. Sizing from what is
	// actually available makes it the right trade either way -- a machine
	// with headroom still gets the wide setting (this box picks 8), and a
	// constrained container gives up some wall time rather than being
	// OOM-killed, which is how CI failed before SNGL_BUILD_SLOTS existed.
	args = append(args, "-p="+strconv.Itoa(buildtoken.Slots()))
	if verbose {
		args = append(args, "-v")
	}
	args = append(args, pkgs...)

	// Run under a headless compositor when available so gtk4's window-present
	// snapshot tests don't pop up on the user's desktop.
	command, args, extraEnv := wrapHeadless("go", args)

	fmt.Printf(">>> %s %s\n", command, strings.Join(args, " "))

	cmd := exec.Command(command, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	if fmtDocs {
		cmd.Env = append(cmd.Env, "SNGL_FMT_DOCS=1")
	}
	cmd.Stderr = os.Stderr

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		log.Print(err)
		return false
	}
	if err := cmd.Start(); err != nil {
		log.Print(err)
		return false
	}

	failed := map[string]bool{}
	scanner := bufio.NewScanner(stdout)
	for scanner.Scan() {
		line := scanner.Text()
		fmt.Println(line)
		if m := failRE.FindStringSubmatch(line); m != nil {
			failed[m[1]] = true
		}
	}

	cmdErr := cmd.Wait()
	if !cover {
		// go test has already named every package that failed.
		return cmdErr == nil
	}

	results, err := readProfile(profile)
	if err != nil {
		log.Printf("coverage profile: %v", err)
	}
	for name := range failed {
		found := false
		for i := range results {
			if results[i].name == name {
				results[i].failed = true
				found = true
			}
		}
		if !found {
			results = append(results, pkgResult{name: name, failed: true})
		}
	}

	sort.Slice(results, func(i, j int) bool { return results[i].name < results[j].name })

	fmt.Println()
	fmt.Println("=== Coverage Summary ===")

	var totalStmts, totalCovered int
	var count int
	for _, r := range results {
		switch {
		case r.failed:
			fmt.Printf("  %-60s FAIL\n", shortPkg(r.name))
		case r.stmts == 0:
			// No statements counted (e.g. interface-only or empty package).
			continue
		default:
			fmt.Printf("  %-60s %5.1f%%  (%d/%d)\n", shortPkg(r.name), r.coverage(), r.covered, r.stmts)
			totalStmts += r.stmts
			totalCovered += r.covered
			count++
		}
	}

	if totalStmts > 0 {
		fmt.Println()
		fmt.Printf("overall coverage: %.1f%% (%d/%d statements across %d packages)\n",
			100*float64(totalCovered)/float64(totalStmts), totalCovered, totalStmts, count)
	}

	return cmdErr == nil
}

// treeState is each file under root git keeps -- tracked, or untracked and
// not ignored -- with its size and modification time.
func treeState(root string) (map[string]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--cached", "--others", "--exclude-standard").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	state := map[string]string{}
	for f := range strings.SplitSeq(string(out), "\x00") {
		if f == "" {
			continue
		}
		if info, err := os.Lstat(filepath.Join(root, f)); err == nil {
			state[f] = fmt.Sprintf("%d %d", info.Size(), info.ModTime().UnixNano())
		}
	}
	return state, nil
}

// changedFiles is what was written, added or removed between two treeStates,
// sorted.
func changedFiles(before, after map[string]string) []string {
	var changed []string
	for f, st := range after {
		if before[f] != st {
			changed = append(changed, f)
		}
	}
	for f := range before {
		if _, ok := after[f]; !ok {
			changed = append(changed, f)
		}
	}
	sort.Strings(changed)
	return changed
}

// reportTreeChange says, after a failure, which files changed since before
// was read: a test that built from the checkout may have built a half-made
// edit, and fails for the edit rather than the code.
func reportTreeChange(root string, before map[string]string) {
	after, err := treeState(root)
	if err != nil {
		log.Printf("reading the tree again: %v", err)
		return
	}
	changed := changedFiles(before, after)
	if len(changed) == 0 {
		return
	}
	const most = 20
	shown := changed
	if len(shown) > most {
		shown = shown[:most]
	}
	log.Printf("the tree changed under the run, so a failure above may be the edit's and not the code's -- rerun with nothing editing it. Changed:\n  %s", strings.Join(shown, "\n  "))
	if len(changed) > most {
		log.Printf("  ... and %d more", len(changed)-most)
	}
}

// readProfile parses a Go coverage profile and returns per-package totals.
// Each profile line has the form
//
//	<pkg>/<file>:<startLine>.<startCol>,<endLine>.<endCol> <numStatements> <count>
//
// With `-coverpkg=./... -coverprofile=p ./...`, every test binary appends a
// view of every covered block, so the same block appears multiple times.
// Dedup keyed by `<pkg>/<file>:<range>` and OR the counts: a block counts as
// covered if any test binary executed it.
func readProfile(path string) ([]pkgResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	type block struct {
		stmts   int
		covered bool
	}
	blocks := map[string]*block{}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			// Mode line, e.g. "mode: set".
			first = false
			continue
		}
		if line == "" {
			continue
		}
		// Split off the trailing " <stmts> <count>".
		sp := strings.LastIndex(line, " ")
		if sp < 0 {
			continue
		}
		count, err := strconv.Atoi(line[sp+1:])
		if err != nil {
			continue
		}
		head := line[:sp]
		sp2 := strings.LastIndex(head, " ")
		if sp2 < 0 {
			continue
		}
		stmts, err := strconv.Atoi(head[sp2+1:])
		if err != nil {
			continue
		}
		key := head[:sp2] // "<pkg>/<file>:<range>"
		b := blocks[key]
		if b == nil {
			b = &block{stmts: stmts}
			blocks[key] = b
		}
		if count > 0 {
			b.covered = true
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	type agg struct{ stmts, covered int }
	pkgs := map[string]*agg{}
	for key, b := range blocks {
		before, _, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		pkgDir := pkgPathDir(before)
		a := pkgs[pkgDir]
		if a == nil {
			a = &agg{}
			pkgs[pkgDir] = a
		}
		a.stmts += b.stmts
		if b.covered {
			a.covered += b.stmts
		}
	}

	out := make([]pkgResult, 0, len(pkgs))
	for name, a := range pkgs {
		out = append(out, pkgResult{name: name, stmts: a.stmts, covered: a.covered, hadTests: true})
	}
	return out, nil
}

// pkgPathDir returns the package import path for a profile entry. Profile
// lines start with the full file path like "duckfam.us/sngl/foo/bar.go".
func pkgPathDir(p string) string {
	return path.Dir(p)
}

// goPackages is ./... under root less what git ignores, as relative package
// paths ("./a/b"): the go command's own rules for what ./... holds, and git's
// for what is the repository's. A package written but not yet added is the
// repository's; one under tmp/ is not.
func goPackages(root string) ([]string, error) {
	list := exec.Command("go", "list", "-e", "-f", "{{.Dir}}", "./...")
	list.Dir = root
	out, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for d := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		rel, err := filepath.Rel(abs, d)
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, filepath.ToSlash(rel))
	}
	check := exec.Command("git", "-C", root, "check-ignore", "-z", "--stdin")
	check.Stdin = strings.NewReader(strings.Join(dirs, "\x00") + "\x00")
	ignoredOut, err := check.Output()
	// check-ignore exits 1 when it ignores nothing.
	if exit, ok := errors.AsType[*exec.ExitError](err); err != nil && !(ok && exit.ExitCode() == 1) {
		return nil, fmt.Errorf("git check-ignore: %w", err)
	}
	ignored := map[string]bool{}
	for d := range strings.SplitSeq(string(ignoredOut), "\x00") {
		ignored[d] = true
	}
	var pkgs []string
	for _, d := range dirs {
		if ignored[d] {
			continue
		}
		if d == "." {
			pkgs = append(pkgs, ".")
		} else {
			pkgs = append(pkgs, "./"+d)
		}
	}
	sort.Strings(pkgs)
	return pkgs, nil
}

// recordPackages is those of pkgs whose tests declare an `update` flag: the
// ones holding records a rerun rewrites.
func recordPackages(pkgs []string) []string {
	var out []string
	for _, p := range pkgs {
		tests, _ := filepath.Glob(filepath.Join(p, "*_test.go"))
		for _, f := range tests {
			b, err := os.ReadFile(f)
			if err == nil && bytes.Contains(b, []byte(`flag.Bool("update"`)) {
				out = append(out, p)
				break
			}
		}
	}
	return out
}

// rerecord runs pkgs' tests with -update under the headless compositor, so
// gtk4's runs are recorded where verify reads them. A change that moves every
// android run -- a merge of a codegen change -- relaunches Robolectric for
// each script, one at a time in the shared Gradle daemon, which took
// cmd/sngl past an hour.
func rerecord(pkgs []string, verbose bool) bool {
	args := []string{"test", "-timeout=4h"}
	if verbose {
		args = append(args, "-v")
	}
	args = append(args, pkgs...)
	args = append(args, "-args", "-update")
	command, wrapped, env := wrapHeadless("go", args)
	return runStepEnv("update", env, command, wrapped...)
}

// goFiles is the Go files directly in each of pkgs, for gofmt, which recurses
// into a directory it is handed.
func goFiles(pkgs []string) []string {
	var files []string
	for _, p := range pkgs {
		m, _ := filepath.Glob(filepath.Join(p, "*.go"))
		files = append(files, m...)
	}
	return files
}

// findMarkdownFiles walks root and returns all *.md files, skipping
// build/output dirs and anything hidden.
func findMarkdownFiles(root string) ([]string, error) {
	skipDirs := map[string]bool{
		"_site": true, "tmp": true, "node_modules": true, ".git": true,
	}
	var out []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (skipDirs[name] || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".md") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func shortPkg(full string) string {
	const prefix = "duckfam.us/sngl/"
	if strings.HasPrefix(full, prefix) {
		s := full[len(prefix):]
		if s == "" {
			return "."
		}
		return s
	}
	return full
}

// lint is steps 1-7: what checks the source rather than running it.
func lint(dry, dead bool, pkgs []string) {
	// Step 1: go generate (skip in dry mode)
	if !dry {
		if !runStep("generate", "go", append([]string{"generate"}, pkgs...)...) {
			exit(1)
		}
	}

	// Step 2: go mod tidy
	if dry {
		if !runCheckStep("mod-tidy", "go", "mod", "tidy", "-diff") {
			exit(1)
		}
	} else {
		if !runStep("mod-tidy", "go", "mod", "tidy") {
			exit(1)
		}
	}

	// Step 3: go fmt
	if dry {
		if !runCheckStep("fmt", "gofmt", append([]string{"-l"}, goFiles(pkgs)...)...) {
			exit(1)
		}
	} else {
		if !runStep("fmt", "go", append([]string{"fmt"}, pkgs...)...) {
			exit(1)
		}
	}

	// Step 4: mdox fmt for markdown files
	mdFiles, err := findMarkdownFiles(".")
	if err != nil {
		log.Fatalf("scan markdown: %v", err)
	}
	if len(mdFiles) > 0 {
		mdArgs := []string{"tool", "mdox", "fmt", "--soft-wraps"}
		if dry {
			mdArgs = append(mdArgs, "--check")
		}
		mdArgs = append(mdArgs, mdFiles...)
		if !runStep("mdox-fmt", "go", mdArgs...) {
			exit(1)
		}
	}

	// Step 5: go fix
	if dry {
		if !runCheckStep("fix", "go", append([]string{"fix", "-diff"}, pkgs...)...) {
			exit(1)
		}
	} else {
		if !runStep("fix", "go", append([]string{"fix"}, pkgs...)...) {
			exit(1)
		}
	}

	// Step 6: go vet
	if !runStep("vet", "go", append([]string{"vet"}, pkgs...)...) {
		exit(1)
	}

	// Step 7: deadcode
	if dead && !deadcode(pkgs) {
		exit(1)
	}
}
