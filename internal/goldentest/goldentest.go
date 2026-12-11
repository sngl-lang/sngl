// Package goldentest runs the language and codegen fixtures in testdata/*.txtar.
//
// A fixture is one SNGL package and the code every target it declares
// generates from it. The archive's root-level files are the package; `out/` is
// the golden. Which targets run is the source's own roots, and the platforms
// the archive's `targets` line names for a `ui.app`; the golden is laid out
// `out/<lang>/<platform>/`.
//
// An archive whose comment carries `error <file>:<line> "<message>"` lines is
// a program that does not check, and those are the errors it reports
// (diagnostics.go). Such an archive may declare a library package, the files
// of `sngl/<path>/` serving `sngl:<path>`.
//
// The compile is internal/build's — the same code `sngl generate` runs. This
// package only arranges files around it.
//
// # The record beside the golden
//
// A golden says what the compiler emitted. Whether that emission is a
// *program* is a question only a host toolchain answers, and the two fail
// differently: a change that reorders two statements breaks the golden, and
// one that emits a name nothing declares leaves the golden looking fine. So
// `run/<lang>/<platform>` holds what the host said — `pass`, and the digest of
// the bytes it said it about.
//
// The digest is what makes the compiler *conditional*. Generating is
// milliseconds and compiling is seconds to minutes, so the default run
// generates, fingerprints, and compares against the record: unchanged output
// has already been compiled, by whoever last ran -update, and the archive
// carries the proof. Only -update compiles, and only for the targets whose
// output actually moved.
//
// That the proof is *committed* is the point. Go's build cache already avoids
// recompiling byte-identical code on a warm machine, which is why this looked
// unnecessary locally; a CI runner clones fresh every pipeline and has no such
// memory, and gradle, a browser and `go mod tidy` have no such cache anywhere.
//
// Two things follow. A record must never be written for a verification that
// did not happen — a host missing the toolchain leaves the committed record
// alone and says so, rather than recording a skip as a pass. And a record goes
// stale when the *toolchain* moves under it, which no diff announces, so
// -verify compiles everything regardless of what the records say.
//
// # Why this exists next to cmd/sngl/testdata
//
// cmd/sngl/testdata is an rsc.io/script harness driving the real CLI, and it
// stays that: flags, exit codes, `dump` stages, error text, anything whose
// subject is the command line. What it was also being used for is asserting on
// generated code, with `grep` — and a substring assertion cannot see the shape
// of what it matched, cannot see the order two statements came out in, and is
// an escaped regex over generated Go that is hard to read and harder to
// review. A whole-file golden shows all three.
//
// Two failures are worth naming because they are what this harness is for. A
// pass that set its flag as a loop body's first statement was moved to set it
// last, breaking `break` and `continue` on every compiled target; the entire
// suite stayed green, because the only assertion was `grep -count=1` for the
// assignment. And `! grep` with a single argument is a usage error, which
// under `!` is a pass — six such lines had accumulated.
//
// What a golden does not fix: a fixture whose input never reaches the branch
// it means to exercise generates identical output either way. That is a
// property of the input program, and no assertion format catches it.
//
// # What stays a script fixture
//
// The 67 fixtures that were only `sngl generate` plus greps are archives here
// now. What was left behind, and why, so the line is not redrawn by accident:
//
//   - Anything whose subject is the command line: flags, exit codes, the text
//     of an error, `dump` stages, what is printed on stdout.
//   - Anything whose subject is the `sngl` command itself compiling or running
//     a program: `sngl test`'s own reporting, `sngl build`'s artifacts, the
//     `--skip-platform` flag. The *generated code* being compiled is no longer
//     a reason to stay — that is what the record above is — but the CLI's
//     behavior around it still is.
//   - A fixture whose imports reach outside the archive. A `go:` or `c:`
//     import is resolved by shelling out to the host toolchain against the
//     working directory, and this harness has an fstest.MapFS and no
//     directory. The script harness gives it a real one.
//   - A fixture that builds one target twice to compare two option sets
//     (minify against not, cache-busting against not). Two builds of one
//     lang/platform have one golden path between them, so the comparison has
//     nowhere to live; generate() rejects it rather than letting one silently
//     overwrite the other.
package goldentest

import (
	"bytes"
	"duckfam.us/sngl/ir"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"golang.org/x/tools/txtar"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/platform/android"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/buildhost"
	"duckfam.us/sngl/internal/gencache"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/internal/testlaunch"
	"duckfam.us/sngl/internal/testutil"
	"duckfam.us/sngl/internal/trust"

	// Register every language and platform, so a fixture's roots can
	// name any of them, and every import scheme, so a fixture may import a
	// `go:` or `c:` package the way a program built by the CLI can -- main.go
	// blank-imports the same package.
	_ "duckfam.us/sngl/codegen/scheme"
	_ "duckfam.us/sngl/internal/testtargets"
)

// goldenPrefix is the archive directory holding generated output. Everything
// outside it is the package's own source.
const goldenPrefix = "out/"

// writtenPrefix holds what an import scheme's plugin wrote for an import the
// archive's comment names with `written <import path>`: the package as its
// store holds it, `written/<scheme>/<file>`, and the notes it gave beside it
// in `written/<scheme>/notes`.
const writtenPrefix = "written/"

// Run runs every archive matching glob as a subtest. update rewrites each
// archive's golden instead of comparing against it.
func Run(t *testing.T, glob string, update, force bool) {
	t.Helper()
	// The build logs a phase timing per target at Info, which is three lines
	// per fixture of noise between a failure and its diff. Restored after,
	// because this is one test in a binary it does not own.
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	files, err := filepath.Glob(glob)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no fixtures match %s", glob)
	}
	guard, err := newLibraryGuard(*fingerprintMode)
	if err != nil {
		t.Fatal(err)
	}
	ran, walkedPkgs := 0, 0
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".txtar")
		t.Run(name, func(t *testing.T) {
			if runFixture(t, file, update, force, guard, &walkedPkgs) {
				ran++
			}
		})
	}
	if ran > 0 && walkedPkgs == 0 {
		t.Errorf("%d fixtures ran and no package had ir.Walk compared against ir.Rewrite", ran)
	}
	if err := guard.finish(); err != nil {
		t.Error(err)
	}
}

// No t.Helper: with one, every failure from any of the four checks below
// reports this function's caller, and which check fired is the useful part.
//
// It reports whether it built the fixture, which an archive whose error lines
// say it does not check is not.
func runFixture(t *testing.T, path string, update, force bool, guard *libraryGuard, walkedPkgs *int) (built bool) {
	built = true
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	arc := txtar.Parse(raw)

	src, golden, records, err := split(arc)
	if err != nil {
		t.Fatal(err)
	}
	denies, err := parseDenies(string(arc.Comment))
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	exempt, err := parseExemptions(string(arc.Comment))
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	execs, err := parseExecs(string(arc.Comment), src)
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	written := parseWritten(string(arc.Comment))
	platforms, err := ParseTargets(string(arc.Comment))
	if err != nil {
		t.Fatalf("comment: %v", err)
	}

	assertFormatted(t, src)

	errs, err := parseErrors(string(arc.Comment))
	if err != nil {
		t.Fatalf("comment: %v", err)
	}
	if len(errs) > 0 {
		if len(golden) > 0 || len(records) > 0 || len(denies) > 0 {
			t.Fatalf("an archive whose error lines say it does not check has no golden, record or deny line")
		}
		checkErrors(t, src, platforms, errs)
		return false
	}
	// A build reads the library through lib/ and the registry, not what the
	// check was handed, so a package the archive declares under sngl/ would be
	// checked and then not built.
	if hasLibSources(src) {
		t.Fatalf("a library package (sngl/) is for an archive whose error lines say it does not check")
	}

	// One build, and it is the runnable one -- what the host toolchain is
	// handed is what the archive shows. It used to be two: a plain build for
	// the golden and a runnable one for the compiler, with only a digest of
	// the second committed. That made every difference between them
	// invisible, so a digest could move with nothing in the archive to say
	// why, and the emitted test assertions -- the most interesting thing
	// codegen produces -- were shown nowhere at all.
	//
	// `main` is what makes it runnable, and it is unconditional. A library
	// build gives android one Kotlin file and no Gradle project, so there was
	// nothing to build it with. A fixture carrying `func test…` adds the test
	// options on top, so the assertions are compiled and run rather than
	// merely the program.
	// A kotlin: import's kotlinc and a maven: import's network are answered
	// from the archive's testrun/kotlinc/ and testrun/maven/ records, as a
	// script's build is: CI replays them, runs no toolchain and resolves
	// nothing.
	tools, err := importRecords(arc, update, force)
	if err != nil {
		t.Fatal(err)
	}
	android.KotlincRecords, android.MavenRecords = tools, tools
	defer func() { android.KotlincRecords, android.MavenRecords = nil, nil }()
	opts, _ := testutil.TestHarnessBuild(fixtureSource(src))
	got, boilerplate, walked, err := generate(src, opts, true, platforms, guard, written)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	*walkedPkgs += walked

	// Verification comes before the golden is written, so a -update run that
	// cannot compile what it generated leaves the archive as it found it.
	// Written first, the bad golden would be committed and the record beside
	// it would be the only thing saying so.
	kept := verify(t, targetsOf(got), records, exempt, execs, src, update, force)

	if update {
		if t.Failed() {
			// All or nothing. A verification that could not run leaves the
			// archive exactly as it was found -- written anyway, the golden
			// would advance to bytes nobody built while the record beside it
			// still described the old ones, which is the half-updated state
			// the record exists to make impossible.
			t.Logf("not writing the archive: verification did not complete")
			return
		}
		writeGolden(t, path, arc, got, boilerplate, kept, tools.Written())
		// Deny directives are checked against the rewritten golden too: a
		// -update run that quietly reintroduces what a fixture denies is the
		// regression the directive is there to catch.
		checkDenies(t, denies, got, boilerplate)
		return
	}

	compare(t, reviewable(got, boilerplate), golden)
	checkDenies(t, denies, got, boilerplate)
	return
}

// split separates the package's source from the golden and from the
// verification records.
func split(arc *txtar.Archive) (src, golden map[string][]byte, records map[string]record, err error) {
	src, golden, records = map[string][]byte{}, map[string][]byte{}, map[string]record{}
	fail := func(format string, a ...any) (_, _ map[string][]byte, _ map[string]record, err error) {
		return nil, nil, nil, fmt.Errorf(format, a...)
	}
	for _, f := range arc.Files {
		name := path.Clean(f.Name)
		if !fs.ValidPath(name) {
			return fail("file %q is not a valid FS path", f.Name)
		}
		if rest, ok := strings.CutPrefix(name, goldenPrefix); ok {
			if strings.Count(rest, "/") < 2 {
				return fail("golden file %q: expected out/<lang>/<platform>/<path>", f.Name)
			}
			golden[name] = f.Data
			continue
		}
		if strings.HasPrefix(name, writtenPrefix) {
			golden[name] = f.Data
			continue
		}
		if strings.HasPrefix(name, testlaunch.RecordPrefix) {
			continue
		}
		if rest, ok := strings.CutPrefix(name, recordPrefix); ok {
			if strings.Count(rest, "/") != 1 {
				return fail("record file %q: expected run/<lang>/<platform>", f.Name)
			}
			r, rerr := parseRecord(name, f.Data)
			if rerr != nil {
				return fail("%w", rerr)
			}
			records[name] = r
			continue
		}
		src[name] = f.Data
	}
	if len(src) == 0 {
		return fail("archive has no source files")
	}
	if !hasRootSNGL(src) {
		return fail("archive has no root-level .sngl file")
	}
	return src, golden, records, nil
}

func hasRootSNGL(src map[string][]byte) bool {
	for name := range src {
		if !strings.Contains(name, "/") && strings.HasSuffix(name, ".sngl") {
			return true
		}
	}
	return false
}

// assertFormatted holds a fixture's SNGL to the same rule testdata/*.sngl is
// held to: every one is written the way `sngl fmt` writes it. `sngl fmt` takes
// no archive, so this is where the rule is enforced for source inside one.
// A fixture whose exact layout is the thing under test opts out with
// `// NOFMT "reason"`, as the .sngl fixtures do.
func assertFormatted(t *testing.T, src map[string][]byte) {
	t.Helper()
	for _, name := range sortedKeys(src) {
		if !strings.HasSuffix(name, ".sngl") {
			continue
		}
		source := string(src[name])
		doc, err := parser.Parse(name, src[name])
		if err != nil {
			// Reported here rather than left to the compile: only root-level
			// files reach ParsePackageFS, and a subdirectory package is
			// parsed lazily by the resolver -- so one nothing imports is
			// never read, and its parse error would go nowhere.
			t.Errorf("%s: %v", name, err)
			continue
		}
		nofmt, _, nerr := testutil.ParseNoFmtSource(source)
		if nerr != nil {
			t.Errorf("%s: %v", name, nerr)
			continue
		}
		formatted := parser.Format(doc)
		switch {
		case nofmt && formatted == source:
			t.Errorf("%s: NOFMT is stale — the file is formatted, so drop the directive", name)
		case !nofmt && formatted != source:
			t.Errorf("%s: not formatted. Write it with `sngl fmt` and paste it back:\n%s", name, firstDiff(source, formatted))
		}
	}
}

// generate compiles the package for every target its roots name, and
// returns the generated files keyed by their golden path.
//
// opts and main are the overlay a verification build adds; the golden itself
// is generated with neither, so what the archive shows is what `sngl generate`
// writes.
//
// platforms are what the archive's `targets` line names: the platforms a
// `ui.app` in the fixture is built for, as --platform names one. Every
// explicit root the fixture writes is built as well.
func generate(src map[string][]byte, opts map[string]string, main bool, platforms []string, guard *libraryGuard, written []string) (files map[string][]byte, boilerplate map[string]bool, walked int, err error) {
	fsys := fstest.MapFS{}
	for name, data := range src {
		fsys[name] = &fstest.MapFile{Data: data}
	}

	doc, err := build.ParsePackageFS(fsys)
	if err != nil {
		return nil, nil, 0, err
	}
	resolver := build.NewFSResolver(fsys)
	// An archive is the whole of its record: a package a plugin wrote for
	// an earlier run on this machine would stand in for the import's
	// records, which -update would then drop as unasked.
	resolver.Store = gencache.Open("")
	wrote := map[string]*buildhost.Output{}
	resolver.Wrote = func(scheme, uri string, out *buildhost.Output) {
		wrote[scheme+":"+uri] = out
	}
	var targets []ir.StaticTarget
	for _, plat := range platforms {
		lang, plat, err := build.ResolveLangPlat("", plat)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("targets: %w", err)
		}
		targets = append(targets, ir.StaticTarget{Platform: plat, Language: lang})
	}
	pkg, err := build.Check(doc, build.CheckConfig{
		Dir:      ".",
		FS:       fsys,
		Resolver: resolver,
		IsMain:   true,
		Targets:  targets,
	})
	if err != nil {
		return nil, nil, 0, fmt.Errorf("check: %w", err)
	}
	out := map[string][]byte{}
	for _, imp := range written {
		w := wrote[imp]
		if w == nil {
			return nil, nil, 0, fmt.Errorf("written %s: no plugin wrote a package for that import", imp)
		}
		scheme, _, _ := strings.Cut(imp, ":")
		dir := writtenPrefix + scheme + "/"
		for _, name := range w.Names {
			if _, dup := out[dir+name]; dup {
				return nil, nil, 0, fmt.Errorf("written %s: %s%s is written by two imports", imp, dir, name)
			}
			out[dir+name] = []byte(w.Files[name])
		}
		if len(w.Notes) > 0 {
			out[dir+"notes"] = []byte(strings.Join(w.Notes, "\n") + "\n")
		}
	}
	// Marked as what every build shares first, which is how Rewrite knows to
	// visit it without writing.
	ir.FreezeShared(pkg)
	if err := walkDivergence(ownContexts(pkg)); err != nil {
		return nil, nil, 0, fmt.Errorf("checked IR: %w", err)
	}
	walked++

	// Name and Dir match what `sngl generate <file>` passes for a package in
	// the working directory, and OutDir is its default. A golden is meant to
	// be what the CLI would have written, so nothing here may be a setting the
	// CLI does not use.
	//
	// Every target builds from a copy of its own, so the checked package --
	// and the library it reaches -- is what the next build reads, untouched.
	var results []build.Result
	if err := guard.around(pkg, func() (err error) {
		results, err = build.Emit(pkg, build.Options{
			Name:      firstRootSNGL(src),
			Dir:       ".",
			OutDir:    ".",
			ProjectFS: fsys,
			Opts:      opts,
			Main:      main,
			// The fixtures are this repository's own, and evaluating their go:
			// imports is what a golden of one records.
			Trust: trust.AllowAll(),
		})
		return err
	}); err != nil {
		return nil, nil, 0, err
	}

	boiler := map[string]bool{}
	seen := map[string]bool{}
	// txtar has no spelling for a file that does not end in a newline --
	// Format appends one -- so a generated file missing it is compared, and
	// stored, with one. Only the android i18n manifest is written that way
	// today; without this the fixture cannot round-trip through its own
	// golden.
	for _, res := range results {
		dir := goldenPrefix + res.Target.Lang + "/" + res.Target.Platform
		if seen[dir] {
			return nil, nil, 0, fmt.Errorf("output declares %s/%s twice; its two builds would overwrite each other's golden", res.Target.Lang, res.Target.Platform)
		}
		seen[dir] = true
		if err := walkDivergence(res.Pkg); err != nil {
			return nil, nil, 0, fmt.Errorf("%s/%s lowered IR: %w", res.Target.Lang, res.Target.Platform, err)
		}
		walked++
		if len(res.Files) == 0 {
			return nil, nil, 0, fmt.Errorf("target %s/%s generated no files", res.Target.Lang, res.Target.Platform)
		}
		for name, data := range res.Files {
			if len(data) > 0 && data[len(data)-1] != '\n' {
				data = append(append([]byte{}, data...), '\n')
			}
			full := dir + "/" + path.Clean(name)
			out[full] = data
			if res.Boilerplate[name] {
				boiler[full] = true
			}
		}
	}
	return out, boiler, walked, nil
}

func firstRootSNGL(src map[string][]byte) string {
	for _, name := range sortedKeys(src) {
		if !strings.Contains(name, "/") && strings.HasSuffix(name, ".sngl") {
			return name
		}
	}
	return "app.sngl"
}

func compare(t *testing.T, got, golden map[string][]byte) {
	t.Helper()
	if len(golden) == 0 {
		t.Fatalf("no golden files in archive; run with -update to seed them")
	}
	for _, name := range sortedKeys(got) {
		want, ok := golden[name]
		if !ok {
			t.Errorf("%s: generated but not in the golden (run -update):\n%s", name, got[name])
			continue
		}
		if !bytes.Equal(got[name], want) {
			t.Errorf("%s: differs from the golden:\n%s", name, firstDiff(string(want), string(got[name])))
		}
	}
	for _, name := range sortedKeys(golden) {
		if _, ok := got[name]; !ok {
			t.Errorf("%s: in the golden but no longer generated (run -update)", name)
		}
	}
}

// importPrefixes name the records of what an import asks while the program
// checks -- the kotlinc a kotlin: import runs, the network a maven: import
// resolves through -- which this harness writes; the component harness
// writes the rest of testrun/.
var importPrefixes = []string{testlaunch.RecordPrefix + "kotlinc/", testlaunch.RecordPrefix + "maven/"}

// importRecord reports whether name is a record this harness writes.
func importRecord(name string) bool {
	return slices.ContainsFunc(importPrefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}

// importRecords are arc's records of what its imports asked.
func importRecords(arc *txtar.Archive, update, verify bool) (*testlaunch.Records, error) {
	all, _, err := testlaunch.SplitArchive(arc)
	if err != nil {
		return nil, err
	}
	maps.DeleteFunc(all, func(name string, _ testlaunch.Record) bool { return !importRecord(name) })
	return testlaunch.NewRecords(all, update, verify), nil
}

func writeGolden(t *testing.T, path string, arc *txtar.Archive, got map[string][]byte, boilerplate map[string]bool, records map[string]record, tools map[string]testlaunch.Record) {
	t.Helper()
	var files, runs []txtar.File
	for _, f := range arc.Files {
		trimmed := strings.TrimPrefix(f.Name, "./")
		if !strings.HasPrefix(trimmed, goldenPrefix) && !strings.HasPrefix(trimmed, writtenPrefix) && !strings.HasPrefix(trimmed, recordPrefix) && !strings.HasPrefix(trimmed, testlaunch.RecordPrefix) {
			files = append(files, f)
		}
	}
	// The component harness rewrites the testrun/ records, perhaps since this
	// archive was read, so they are taken from the file as it is now.
	if now, err := txtar.ParseFile(path); err == nil {
		for _, f := range now.Files {
			name := strings.TrimPrefix(f.Name, "./")
			if strings.HasPrefix(name, testlaunch.RecordPrefix) && !importRecord(name) {
				runs = append(runs, f)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(tools)) {
		runs = append(runs, txtar.File{Name: name, Data: tools[name].Format()})
	}
	for _, name := range sortedKeys(reviewable(got, boilerplate)) {
		files = append(files, txtar.File{Name: name, Data: got[name]})
	}
	for _, name := range sortedStrings(records) {
		files = append(files, txtar.File{Name: name, Data: []byte(records[name].String())})
	}
	files = append(files, runs...)
	arc.Files = files
	if err := testlaunch.ReplaceFile(path, txtar.Format(arc)); err != nil {
		t.Fatalf("write golden: %v", err)
	}
}

func sortedKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// firstDiff reports the first differing line with a little context, because a
// generated file is long and a whole-file dump buries the one line that moved.
func firstDiff(want, got string) string {
	wl, gl := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := 0; i < len(wl) || i < len(gl); i++ {
		w, g := "", ""
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w == g {
			continue
		}
		var b strings.Builder
		for j := max(0, i-3); j < i && j < len(wl); j++ {
			fmt.Fprintf(&b, "  %d: %s\n", j+1, wl[j])
		}
		fmt.Fprintf(&b, "- %d: %s\n", i+1, w)
		fmt.Fprintf(&b, "+ %d: %s\n", i+1, g)
		return b.String()
	}
	return "(identical line by line; trailing newline differs)"
}

// fixtureSource concatenates the package's own .sngl files, which is what the
// test-build derivation reads.
func fixtureSource(src map[string][]byte) string {
	var b strings.Builder
	for _, name := range sortedKeys(src) {
		if strings.HasSuffix(name, ".sngl") {
			b.Write(src[name])
			b.WriteString("\n")
		}
	}
	return b.String()
}

// reviewable drops the files a platform writes around the program.
//
// The digest in the record covers every generated file, boilerplate included,
// so nothing goes unkeyed by being left out here -- what changes is only
// whether a reader sees the bytes or the hash that stands for them. Android
// is why: its runnable build is twelve files, ten of them a Gradle project
// identical in all hundred android fixtures, and committing those is ~770KB
// of the same manifest over and over in a diff nobody reads.
func reviewable(files map[string][]byte, boilerplate map[string]bool) map[string][]byte {
	if len(boilerplate) == 0 {
		return files
	}
	out := make(map[string][]byte, len(files))
	for name, data := range files {
		if !boilerplate[name] {
			out[name] = data
		}
	}
	return out
}

// notIR stops a fingerprint at the AST, which TestGolden (providedDocsSurviveBuilds)
// holds immutable.
func notIR(v reflect.Value) bool {
	return v.Type().Elem().PkgPath() == "duckfam.us/sngl/ast"
}

// ParseTargets reads the `targets <platform>...` line of an archive's
// comment: the platforms the fixture's `ui.app` is built for. A fixture whose
// roots are all artifacts needs none, each saying its own.
func ParseTargets(comment string) ([]string, error) {
	var out []string
	for raw := range strings.SplitSeq(comment, "\n") {
		f := strings.Fields(raw)
		if len(f) < 2 || f[0] != "targets" {
			continue
		}
		// A line of prose starting with the word is prose: the directive is
		// one whose every other word is a platform.
		names := f[1:]
		if slices.ContainsFunc(names, func(n string) bool { return codegen.LookupPlatform(n) == nil }) {
			continue
		}
		if out != nil {
			return nil, fmt.Errorf("a second targets line: %q", raw)
		}
		out = names
	}
	return out, nil
}

// parseWritten reads the `written <import path>` lines of an archive's
// comment: the imports whose plugin output the golden shows.
func parseWritten(comment string) []string {
	var out []string
	for raw := range strings.SplitSeq(comment, "\n") {
		// Exactly `written <import path>`, so a line of prose starting with
		// the word is prose.
		if f := strings.Fields(raw); len(f) == 2 && f[0] == "written" && strings.Contains(f[1], ":") {
			out = append(out, f[1])
		}
	}
	return out
}
