package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/interp/testrunner"
	"duckfam.us/sngl/internal/testlaunch"
	"duckfam.us/sngl/ir"
	"github.com/spf13/cobra"
)

var testCmd = &cobra.Command{
	Use:   "test [file|dir...]",
	Short: "Run SNGL tests",
	Args:  cobra.ArbitraryArgs,
	RunE:  runTest,
}

// testRuns, when set, answers a test launch from a record of an earlier one
// with the same inputs. Only the script harness sets it.
var testRuns *testlaunch.Records

func init() {
	testCmd.Flags().String("run", "", "filter tests by description pattern")
	testCmd.Flags().String("format", "text", "output format: text or json")
	testCmd.Flags().String("platform", "", "target platform (e.g. html)")
	testCmd.Flags().String("language", "", "target language (e.g. js)")
	testCmd.Flags().String("target", "", "run on the language, platform and options of the root with this #id")
	testCmd.Flags().StringSlice("opt", nil, "generator options (key=value)")
	testCmd.Flags().StringSlice("skip-platform", nil, "platforms to leave out of --platform=all")
	testCmd.Flags().String("simulate", "", "run on the interpreter with this platform's overrides, its C natives stubbed")
	addReleaseFlag(testCmd)
}

// Unlike compile, test validates nothing against the per-target option
// schemas: an unknown key passes through for the platform to ignore.
func parseTestOpts(raw []string) *ir.StructLit {
	if len(raw) == 0 {
		return nil
	}
	m := make(map[string]any, len(raw))
	for _, entry := range raw {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		m[k] = v
	}
	return codegen.OptionsFromMap(m)
}

func runTest(cmd *cobra.Command, args []string) error {
	platform, _ := cmd.Flags().GetString("platform")
	language, _ := cmd.Flags().GetString("language")

	if platform == "" {
		platform = "none"
	}

	units, err := resolveUnits(args)
	if err != nil {
		return err
	}
	if len(units) == 0 {
		return fmt.Errorf("no .sngl files found")
	}

	runFilter, _ := cmd.Flags().GetString("run")
	verbose, _ := cmd.Flags().GetBool("verbose")
	format, _ := cmd.Flags().GetString("format")
	optSlice, _ := cmd.Flags().GetStringSlice("opt")
	opts := parseTestOpts(optSlice)
	isRelease, _ := cmd.Flags().GetBool("release")

	if simulate, _ := cmd.Flags().GetString("simulate"); simulate != "" {
		if platform != "none" {
			return fmt.Errorf("--simulate runs on the interpreter; it takes no --platform")
		}
		lang, plat, err := build.ResolveLangPlat(language, simulate)
		if err != nil {
			return err
		}
		totalTests, totalFail, allResults := runOnPlatform(cmd.Context(), codegen.LookupPlatform(plat), simulatedTests{plat}, codegen.LookupLang(lang), units, runFilter, opts, isRelease)
		return reportResults(allResults, totalTests, totalFail, format, verbose)
	}

	if target, _ := cmd.Flags().GetString("target"); target != "" {
		if platform != "none" || language != "" {
			return fmt.Errorf("--target names a root, which says its own language and platform; it takes no --platform or --language")
		}
		return runTestTarget(cmd.Context(), target, units, runFilter, verbose, format, optSlice, isRelease)
	}

	if platform == "all" {
		skip, _ := cmd.Flags().GetStringSlice("skip-platform")
		return runTestAll(language, units, runFilter, verbose, format, opts, skip, isRelease)
	}

	plat := codegen.LookupPlatform(platform)
	if plat == nil {
		return fmt.Errorf("unknown platform: %s", platform)
	}
	lang, err := resolveTestLang(plat, language)
	if err != nil {
		return err
	}

	runner := testRunnerFor(plat, lang)
	if runner == nil && testlaunch.Launcher(plat, lang) == nil {
		return fmt.Errorf("platform %q does not support testing", platform)
	}

	totalTests, totalFail, allResults := runOnPlatform(cmd.Context(), plat, runner, lang, units, runFilter, opts, isRelease)

	return reportResults(allResults, totalTests, totalFail, format, verbose)
}

// runTestTarget runs each unit's tests as a build of its root named target
// would be built: in that root's language, on its platform, with the options
// the root and its host wrote, under whatever --opt adds. The test still
// mounts the component it takes, not what the root holds; the root is where
// a program says which of a platform's languages it is tested in, and with
// which options.
func runTestTarget(ctx context.Context, target string, units []unit, runFilter string, verbose bool, format string, optSlice []string, release bool) error {
	var totalTests, totalFail int
	var allResults []*codegen.TestResult
	for _, u := range units {
		doc, err := u.doc()
		if err != nil {
			return fmt.Errorf("%s: %w", u.name, err)
		}
		if len(doc.TestFuncs()) == 0 {
			continue
		}
		langName, platName, written, err := build.NamedTarget(doc, target)
		if err != nil {
			return fmt.Errorf("%s: %w", u.name, err)
		}
		plat, lang := codegen.LookupPlatform(platName), codegen.LookupLang(langName)
		if plat == nil || lang == nil {
			return fmt.Errorf("%s: target %q names %s/%s, which this build of sngl does not have", u.name, target, langName, platName)
		}
		runner := testRunnerFor(plat, lang)
		if runner == nil && testlaunch.Launcher(plat, lang) == nil {
			return fmt.Errorf("%s: platform %q does not support testing", u.name, platName)
		}
		raw := make([]string, 0, len(written)+len(optSlice))
		for _, k := range slices.Sorted(maps.Keys(written)) {
			raw = append(raw, k+"="+written[k])
		}
		tests, fails, results := runOnPlatform(ctx, plat, runner, lang, []unit{u}, runFilter, parseTestOpts(append(raw, optSlice...)), release)
		totalTests += tests
		totalFail += fails
		allResults = append(allResults, results...)
	}
	return reportResults(allResults, totalTests, totalFail, format, verbose)
}

// skip names the platforms to leave out. A platform whose toolchain is simply
// absent is already skipped by its own ProbeTest; this is for one that *can*
// run and is being left out on purpose -- android builds a Gradle project per
// fixture, which is minutes rather than seconds.
func runTestAll(language string, units []unit, runFilter string, verbose bool, format string, opts *ir.StructLit, skip []string, release bool) error {
	names := codegen.Platforms()
	skipOut := make(map[string]struct{}, len(skip))
	for _, n := range skip {
		skipOut[n] = struct{}{}
	}
	var ran, skipped, failedPlats int
	var grandTests, grandFail int
	var allResults []*codegen.TestResult

	for _, name := range names {
		if _, off := skipOut[name]; off {
			fmt.Printf("--- SKIP platform=%s: left out by --skip-platform\n", name)
			skipped++
			continue
		}
		plat := codegen.LookupPlatform(name)
		// Provisional: a lang lookup failure is handled below, this only
		// skips the platform when neither test path exists.
		guess, _ := resolveTestLang(plat, language)
		runner := testRunnerFor(plat, guess)
		if runner == nil && testlaunch.Launcher(plat, guess) == nil {
			continue
		}
		if prober, ok := plat.(codegen.TestProber); ok {
			if okp, reason := prober.ProbeTest(); !okp {
				fmt.Printf("--- SKIP platform=%s: %s\n", name, reason)
				skipped++
				continue
			}
		}
		lang, err := resolveTestLang(plat, language)
		if err != nil {
			fmt.Fprintf(os.Stderr, "--- platform=%s: %s\n", name, err)
			failedPlats++
			continue
		}
		fmt.Printf("=== platform=%s\n", name)
		tests, fails, results := runOnPlatform(context.Background(), plat, runner, lang, units, runFilter, opts, release)
		ran++
		grandTests += tests
		grandFail += fails
		for _, r := range results {
			r.Component = name + "/" + r.Component
			allResults = append(allResults, r)
		}
	}

	if ran == 0 && skipped > 0 {
		fmt.Println()
		fmt.Printf("ALL SKIPPED (%d platform(s) unavailable)\n", skipped)
		return nil
	}

	if err := reportResults(allResults, grandTests, grandFail, format, verbose); err != nil {
		return err
	}
	if failedPlats > 0 {
		return fmt.Errorf("%d platform(s) failed to start", failedPlats)
	}
	return nil
}

// testRunnerFor is what runs a pair's tests in process: the platform's own
// runner where it has one, and the interpreter for the none platform -- a
// package in lib/ with no generator behind it -- under the none language.
// The interpreter is the compiler's, not a target's, so it is answered here
// rather than by a method of the platform's own; a platform that generates
// code has no tests the interpreter runs for it, whatever language is named.
func testRunnerFor(plat codegen.PlatformGenerator, lang codegen.LangTranslator) codegen.TestRunner {
	if r, ok := plat.(codegen.TestRunner); ok {
		return r
	}
	if codegen.GeneratesNothing(plat) && (lang == nil || !codegen.Translates(lang.LanguageIdentifier())) {
		return interpreterTests{}
	}
	return nil
}

type interpreterTests struct{}

func (interpreterTests) RunTests(pkg *ir.Package, _ codegen.LangTranslator, _ *ir.StructLit) ([]*codegen.TestResult, error) {
	return testrunner.Run(pkg)
}

// simulatedTests runs a platform's tests on the interpreter, specialized for
// it, rather than on the platform: what its overrides do with what they own,
// with no toolchain.
type simulatedTests struct{ platform string }

func (s simulatedTests) RunTests(pkg *ir.Package, _ codegen.LangTranslator, _ *ir.StructLit) ([]*codegen.TestResult, error) {
	return testrunner.Simulate(pkg, s.platform)
}

// A platform with no supported langs (`none`) is fine, and returns nil.
func resolveTestLang(plat codegen.PlatformGenerator, language string) (codegen.LangTranslator, error) {
	if language != "" {
		lang := codegen.LookupLang(language)
		if lang == nil {
			return nil, fmt.Errorf("unknown language: %s", language)
		}
		return lang, nil
	}
	for _, name := range plat.SupportedLangs() {
		if l := codegen.LookupLang(name); l != nil {
			return l, nil
		}
	}
	return nil, nil
}

// A parse or check failure counts as a test failure: `./...` already skips
// `testdata/` and `.`/`_`-prefixed directories, so a walked file is expected
// to be valid SNGL.
//
// A unit is a package, so a test function reads the whole package it was
// written in: `sngl test` used to read every file alone, and a test could not
// name a component declared in the file next to it.
func runOnPlatform(ctx context.Context, plat codegen.PlatformGenerator, runner codegen.TestRunner, lang codegen.LangTranslator, units []unit, runFilter string, opts *ir.StructLit, release bool) (int, int, []*codegen.TestResult) {
	if ctx == nil {
		ctx = context.Background()
	}
	var totalTests, totalFail int
	var allResults []*codegen.TestResult
	// What `--opt` wrote, for the build options the program declares.
	programOpts := map[string]string{}
	if opts != nil {
		for _, f := range opts.Fields {
			if lit, ok := f.Value.(*ir.Literal); ok {
				programOpts[f.Name] = lit.Value
			}
		}
	}

	for _, u := range units {
		filename := u.headline()
		absFilename, _ := filepath.Abs(filename)
		start := time.Now()
		doc, err := u.doc()
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", u.name, err)
			totalFail++
			continue
		}
		slog.Info("parse", "unit", u.name, "duration", time.Since(start))

		if len(doc.TestFuncs()) == 0 {
			continue
		}

		// Filter tests by --run pattern before checking so filtered-out
		// tests don't cause spurious type errors.
		if runFilter != "" {
			var filtered []ast.Stmt
			for _, stmt := range doc.Stmts {
				fn, ok := stmt.(*ast.FuncDef)
				if !ok {
					filtered = append(filtered, stmt)
					continue
				}
				if fn.IsTest() && strings.Contains(fn.Name, runFilter) {
					filtered = append(filtered, fn)
				} else if !fn.IsTest() {
					filtered = append(filtered, fn)
				}
			}
			doc.Stmts = filtered
		}

		if len(doc.TestFuncs()) == 0 {
			continue
		}

		start = time.Now()
		// A test run is a build for the platform under test, so the check has
		// to be configured for that target and not for whatever the source's
		// `output` block happens to name: a platform absent from the block
		// would otherwise never have its platform package merged, and every
		// stdlib component it renders through an override would report itself
		// unimplemented. The language is configured too, as a build's is:
		// gtk4 declares the widgets a C program calls only when told it is
		// one, which a block naming no C target never says.
		langIdent := testlaunch.LangIdent(lang)
		pkg, err := checkDocFor(doc, u.dir, true, map[string]string{build.LangOption: langIdent}, programOpts, build.SelectedTargets(langIdent, plat.PlatformIdentifier())...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %s\n", u.name, err)
			totalFail++
			continue
		}
		slog.Info("check", "unit", u.name, "duration", time.Since(start))

		// Record the source path so headless runners (e.g. `none`) can
		// resolve sibling `<fixture>.snapshots/<name>.sngl` goldens.
		pkg.SourcePath = absFilename

		// runner.RunTests is the fallback for a pair with no launcher (`none`).
		var results []*codegen.TestResult
		if _, simulated := runner.(simulatedTests); !simulated && testlaunch.Launcher(plat, lang) != nil {
			results, err = testlaunch.Run(ctx, pkg, testlaunch.Config{
				Platform: plat,
				Lang:     lang,
				Options:  opts,
				Trust:    cliTrust,
				Dir:      filepath.Dir(filename),
				File:     filepath.Base(filename),
				Records:  testRuns,
				Release:  release,
			})
		} else {
			results, err = safeRunTests(runner, pkg, lang, opts)
		}
		if err != nil {
			// The matrix runs every platform over every file, so a target
			// supporting fewer components would otherwise turn every program
			// using one of them red. Skip, naming the component.
			if missing, ok := errors.AsType[*codegen.UnimplementedComponent](err); ok {
				allResults = append(allResults, &codegen.TestResult{
					Component: filepath.Base(filename),
					Skipped:   true,
					SkipReason: fmt.Sprintf("%s does not implement %s",
						missing.Platform, missing.Component),
				})
				continue
			}
			if refused, ok := errors.AsType[*build.Refused](err); ok {
				allResults = append(allResults, &codegen.TestResult{
					Component:  filepath.Base(filename),
					Skipped:    true,
					SkipReason: refused.Reason,
				})
				continue
			}
			fmt.Fprintf(os.Stderr, "%s: %s\n", filename, err)
			totalFail++
			continue
		}

		for _, r := range results {
			allResults = append(allResults, r)
			totalTests += countTests(r)
			if !r.Passed && !r.Skipped {
				totalFail++
			}
		}
	}

	return totalTests, totalFail, allResults
}

// A panic becomes an error so one buggy fixture on one platform does not take
// down a --platform=all matrix.
func safeRunTests(runner codegen.TestRunner, pkg *ir.Package, lang codegen.LangTranslator, opts *ir.StructLit) (results []*codegen.TestResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic in test runner: %v", r)
		}
	}()
	return runner.RunTests(pkg, lang, opts)
}

func reportResults(allResults []*codegen.TestResult, totalTests, totalFail int, format string, verbose bool) error {
	if format == "json" {
		return printJSON(allResults, totalTests, totalFail)
	}

	for _, r := range allResults {
		printResult(r, r.Component, verbose)
	}

	var totalSkip int
	for _, r := range allResults {
		totalSkip += countSkipped(r)
	}
	skipSuffix := ""
	if totalSkip > 0 {
		skipSuffix = fmt.Sprintf(", %d skipped", totalSkip)
	}

	fmt.Println()
	if totalFail > 0 {
		fmt.Printf("FAIL\n")
		fmt.Printf("not ok   %d tests, %d failures%s\n", totalTests, totalFail, skipSuffix)
		return fmt.Errorf("test failed")
	}
	// A run where nothing executed must not print PASS: the txtar fixtures
	// and internal/testutil match on that marker, so a skip that says PASS
	// makes every assertion after it vacuous.
	if totalTests == 0 && totalSkip > 0 {
		fmt.Printf("SKIP\n")
		fmt.Printf("no tests ran, %d skipped\n", totalSkip)
		return nil
	}
	fmt.Printf("PASS\n")
	fmt.Printf("ok   %d tests, 0 failures%s\n", totalTests, skipSuffix)
	return nil
}

func printResult(r *codegen.TestResult, prefix string, verbose bool) {
	name := prefix + "/" + r.Desc

	if verbose {
		fmt.Printf("=== RUN   %s\n", name)
	}

	if r.Skipped {
		fmt.Printf("--- SKIP: %s: %s\n", name, r.SkipReason)
	} else if r.Passed {
		fmt.Printf("--- PASS: %s (%.2fs)\n", name, r.Duration.Seconds())
	} else {
		fmt.Printf("--- FAIL: %s (%.2fs)\n", name, r.Duration.Seconds())
		if r.Error != "" {
			for line := range strings.SplitSeq(r.Error, "\n") {
				fmt.Printf("    %s\n", line)
			}
		}
	}
	if verbose {
		for _, line := range r.Log {
			fmt.Printf("    %s\n", line)
		}
	}

	for _, child := range r.Children {
		printResult(child, name, verbose)
	}
}

func countTests(r *codegen.TestResult) int {
	if r.Skipped {
		return 0
	}
	n := 1
	for _, child := range r.Children {
		n += countTests(child)
	}
	return n
}

func countSkipped(r *codegen.TestResult) int {
	if r.Skipped {
		return 1
	}
	n := 0
	for _, child := range r.Children {
		n += countSkipped(child)
	}
	return n
}

type jsonOutput struct {
	Passed   bool         `json:"passed"`
	Tests    int          `json:"tests"`
	Failures int          `json:"failures"`
	Skipped  int          `json:"skipped,omitempty"`
	Results  []jsonResult `json:"results"`
}

type jsonResult struct {
	Name       string       `json:"name"`
	Passed     bool         `json:"passed"`
	Skipped    bool         `json:"skipped,omitempty"`
	SkipReason string       `json:"skip_reason,omitempty"`
	Error      string       `json:"error,omitempty"`
	Log        []string     `json:"log,omitempty"`
	Duration   float64      `json:"duration_s"`
	Children   []jsonResult `json:"children,omitempty"`
}

func printJSON(results []*codegen.TestResult, totalTests, totalFail int) error {
	out := jsonOutput{
		Passed:   totalFail == 0,
		Tests:    totalTests,
		Failures: totalFail,
	}
	for _, r := range results {
		out.Skipped += countSkipped(r)
		out.Results = append(out.Results, toJSON(r, r.Component))
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return err
	}
	if totalFail > 0 {
		return fmt.Errorf("test failed")
	}
	return nil
}

func toJSON(r *codegen.TestResult, prefix string) jsonResult {
	name := prefix + "/" + r.Desc
	jr := jsonResult{
		Name:       name,
		Passed:     r.Passed,
		Skipped:    r.Skipped,
		SkipReason: r.SkipReason,
		Error:      r.Error,
		Log:        r.Log,
		Duration:   r.Duration.Seconds(),
	}
	for _, child := range r.Children {
		jr.Children = append(jr.Children, toJSON(child, name))
	}
	return jr
}
