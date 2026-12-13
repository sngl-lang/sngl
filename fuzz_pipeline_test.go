package sngl_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/evanw/esbuild/pkg/api"
	"golang.org/x/tools/txtar"

	snglast "duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	_ "duckfam.us/sngl/codegen/lang"
	_ "duckfam.us/sngl/codegen/platform"
	"duckfam.us/sngl/codegen/platform/android"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/goldentest"
	"duckfam.us/sngl/internal/testinputs"
	"duckfam.us/sngl/internal/trust"
	"duckfam.us/sngl/ir"
)

// FuzzPipeline drives a package as far through the compiler as it will go,
// for one target, and holds every stage it reaches to what the stage promises.
// See design/testing.md, "The pipeline fuzzer".
//
// The input is a txtar archive -- the package's files -- so a seed can carry
// a go: module or an OpenAPI document beside its SNGL, and target picks the
// compile target: 0 is the archive's own roots, anything else one
// supported language/platform pair.
func FuzzPipeline(f *testing.F) {
	// The Go check reads export data `go list -export` builds from the
	// runtimes generated code imports.
	testinputs.Packages(f, ".", "./pkg/go/...", "./lib/...")
	// A maven: import resolves its library over the network where nothing
	// is stored, and a mutated coordinate is stored nowhere: the import
	// fails its check, and the input is skipped.
	android.MavenRecords = noNetwork{}
	f.Cleanup(func() { android.MavenRecords = nil })
	targets := pipelineTargets()
	// SNGL_FUZZ_SEEDS is a regexp the seeds' file names are held to, for
	// rerunning the ones a fix is about.
	only := regexp.MustCompile("")
	if v := os.Getenv("SNGL_FUZZ_SEEDS"); v != "" {
		only = regexp.MustCompile(v)
	}
	// SNGL_FUZZ_TARGETS=all adds every seed on every target, the sweep a
	// generator change wants before the fuzzer mutates anything.
	all := os.Getenv("SNGL_FUZZ_TARGETS") == "all"
	seeds := pipelineSeeds(f)
	macros := map[string]bool{}
	bindingStrings := map[string]bool{}
	for _, s := range seeds {
		for _, m := range archiveMacros(s.archive) {
			macros[m] = true
		}
		for _, str := range archiveBindingStrings(s.archive) {
			bindingStrings[str] = true
		}
	}
	for i, s := range seeds {
		if !only.MatchString(s.name) {
			continue
		}
		f.Add(s.archive, uint8(0))
		if all {
			for t := range targets {
				f.Add(s.archive, uint8(1+t))
			}
			continue
		}
		// Every seed on one other target too, rotating, so the seed run
		// reaches each generator without multiplying the corpus by all of
		// them.
		f.Add(s.archive, uint8(1+i%len(targets)))
	}
	f.Fuzz(func(t *testing.T, archive []byte, target uint8) {
		var lang, plat string
		if target != 0 {
			tg := targets[int(target-1)%len(targets)]
			lang, plat = tg.lang, tg.plat
		}
		// A macro is a claim the build believes -- a binding's symbol, a
		// mark's meaning -- and there is no safe change to one: a mutated
		// #[go.native] names a Go symbol that is not there, which the build
		// trusts by design. Only the seeds' own are fuzzed through.
		for _, m := range archiveMacros(archive) {
			if !macros[m] {
				t.Skip("a macro no seed writes: " + m)
			}
		}
		// A fyne widget binding is the same claim written as a value: a
		// Spec's strings are Go the platform splices in, and a mutated
		// Setter call names a method the widget does not have.
		for _, str := range archiveBindingStrings(archive) {
			if !bindingStrings[str] {
				t.Skip("a fyne binding string no seed writes: " + str)
			}
		}
		if skip := runPipeline(t, archive, lang, plat); skip != "" {
			t.Skip(skip)
		}
	})
}

// noNetwork answers no tool: what asks it is refused.
type noNetwork struct{}

func (noNetwork) AnswerTool(string, string, []string, func() (string, error)) (string, error) {
	return "", errors.New("no network in the fuzzer")
}

// archiveMacros is the text of every macro, `#[...]`, the archive's SNGL files
// write outside a comment, brackets inside a string literal included in the
// one they sit in. A binding macro's text carries the declaration it
// annotates.
func archiveMacros(archive []byte) []string {
	var out []string
	for _, f := range txtar.Parse(archive).Files {
		if path.Ext(f.Name) != ".sngl" {
			continue
		}
		src := string(f.Data)
		for i := 0; i < len(src); i++ {
			switch {
			case strings.HasPrefix(src[i:], "//"):
				i = lineEnd(src, i)
			case src[i] == '"' || src[i] == '`':
				i = literalEnd(src, i)
			case strings.HasPrefix(src[i:], "#["):
				end := macroEnd(src, i)
				macro := src[i:end]
				if bindingMacro(macro) {
					macro += declarationAfter(src[end:])
				}
				out = append(out, macro)
				i = end - 1
			}
		}
	}
	return out
}

// lineEnd is the index of the newline ending the line src[i] is on, or
// len(src).
func lineEnd(src string, i int) int {
	if k := strings.IndexByte(src[i:], '\n'); k >= 0 {
		return i + k
	}
	return len(src)
}

// literalEnd is the index of the quote closing the string literal opening at
// src[i], or len(src).
func literalEnd(src string, i int) int {
	q := src[i]
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '\\':
			if q == '"' {
				j++
			}
		case q:
			return j
		}
	}
	return len(src)
}

// macroEnd is the index just past the bracket closing the macro opening at
// src[i], or len(src).
func macroEnd(src string, i int) int {
	depth := 0
	for j := i + 1; j < len(src); j++ {
		switch src[j] {
		case '"', '`':
			j = literalEnd(src, j)
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				return j + 1
			}
		}
	}
	return len(src)
}

// bindingMacro reports whether a macro binds its declaration to a symbol
// outside SNGL -- go.native, c.native, kt.native, gen.native, c.type, foreign
// -- so that the declaration's names and types are the claim too: a mutated
// field of a #[go.native] struct names a Go field that is not there.
func bindingMacro(macro string) bool {
	name := strings.TrimPrefix(macro, "#[")
	if k := strings.IndexAny(name, "(]"); k >= 0 {
		name = name[:k]
	}
	name = strings.TrimSpace(name)
	return strings.HasSuffix(name, ".native") || strings.HasSuffix(name, "c.type") ||
		name == "foreign" || strings.HasSuffix(name, ".foreign")
}

// declarationAfter is the declaration a macro ending at src's start
// annotates, the macros and comments before it included: up to the brace
// closing its body, or the end of its line when it has none. A macro on a
// field or parameter annotates up to the end of that line or list.
func declarationAfter(src string) string {
	j := 0
	for j < len(src) {
		switch {
		case strings.ContainsRune(" \t\r\n", rune(src[j])):
			j++
		case strings.HasPrefix(src[j:], "//"):
			j = lineEnd(src, j)
		case strings.HasPrefix(src[j:], "#["):
			j = macroEnd(src, j)
		default:
			goto decl
		}
	}
decl:
	depth := 0
	for ; j < len(src); j++ {
		switch c := src[j]; c {
		case '/':
			if strings.HasPrefix(src[j:], "//") {
				j = lineEnd(src, j) - 1
			}
		case '"', '`':
			j = literalEnd(src, j)
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			if depth--; depth < 0 {
				return src[:j]
			}
			if depth == 0 && c == '}' {
				return src[:j+1]
			}
		case '\n':
			if depth == 0 && !strings.HasPrefix(strings.TrimSpace(src[j:]), "{") {
				return src[:j]
			}
		}
	}
	return src
}

// fyneBinding finds a literal of one of the sngl:platform/fyne types that
// carry Go a widget binding splices in, however the import is named.
var fyneBinding = regexp.MustCompile(`\b(Spec|Native|Setter|Handler|Arg)\s*\{`)

// archiveBindingStrings returns every string literal in an archive's SNGL
// files when one of them imports sngl:platform/fyne and writes a binding
// literal, and nothing otherwise.
func archiveBindingStrings(archive []byte) []string {
	files := txtar.Parse(archive).Files
	binds := false
	for _, f := range files {
		src := string(f.Data)
		if path.Ext(f.Name) == ".sngl" && strings.Contains(src, `"sngl:platform/fyne"`) && fyneBinding.MatchString(src) {
			binds = true
		}
	}
	if !binds {
		return nil
	}
	var out []string
	for _, f := range files {
		if path.Ext(f.Name) != ".sngl" {
			continue
		}
		src := string(f.Data)
		for i := 0; i < len(src); i++ {
			switch {
			case strings.HasPrefix(src[i:], "//"):
				i = lineEnd(src, i)
			case src[i] == '"' || src[i] == '`':
				j := literalEnd(src, i)
				out = append(out, src[i:min(j+1, len(src))])
				i = j
			}
		}
	}
	return out
}

// TestPipelinePinned runs each archive testdata/pipeline holds -- a program
// the fuzzer found, written with the roots and `targets` line naming the
// targets it was found on -- and holds it to building, or to a target
// declining it: one that
// stops at the parse or the check pins nothing. A `declines: <text>` line in
// the archive's prose names the decline: it must decline, with that text.
func TestPipelinePinned(t *testing.T) {
	testinputs.Packages(t, ".", "./pkg/go/...", "./lib/...")
	names, err := filepath.Glob("testdata/pipeline/*.txtar")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		t.Run(strings.TrimSuffix(filepath.Base(n), ".txtar"), func(t *testing.T) {
			archive, err := os.ReadFile(n)
			if err != nil {
				t.Fatal(err)
			}
			skip := runPipeline(t, archive, "", "")
			if skip != "" && !strings.HasPrefix(skip, "declined: ") && !strings.HasPrefix(skip, "refused: ") {
				t.Fatalf("stopped short of the build, so pins nothing: %s", skip)
			}
			for line := range strings.Lines(string(txtar.Parse(archive).Comment)) {
				want, ok := strings.CutPrefix(strings.TrimSpace(line), "declines: ")
				if !ok {
					continue
				}
				if !strings.HasPrefix(skip, "declined: ") || !strings.Contains(skip, want) {
					t.Errorf("want a decline containing %q, got %q", want, skip)
				}
			}
		})
	}
}

// runPipeline compiles archive for lang/plat, its own roots where
// lang is empty, and holds what it generates to the in-process checks. It
// fails t on a fault and answers why the input stopped short of codegen, ""
// where it built.
func runPipeline(t *testing.T, archive []byte, lang, plat string) string {
	t.Helper()
	files, err := compilePipeline(archive, lang, plat)
	if err != nil {
		if skip, ok := errors.AsType[pipelineSkip](err); ok {
			return skip.reason
		}
		t.Fatalf("%s/%s: %v\n--- archive ---\n%s", lang, plat, err, archive)
	}
	goos := "linux"
	if plat == "win32" {
		goos = "windows"
	}
	if err := checkGoFiles(files, goos); err != nil {
		t.Fatalf("%s/%s: generated Go: %v\n--- archive ---\n%s", lang, plat, err, archive)
	}
	for name, data := range files {
		if err := checkGenerated(name, data); err != nil {
			t.Fatalf("%s/%s: generated %s: %v\n--- archive ---\n%s\n--- %s ---\n%s",
				lang, plat, name, err, archive, name, data)
		}
	}
	return ""
}

// A pipelineSkip is an input the pipeline stopped short of codegen on for a
// reason that is not a fault: it did not parse or check, the target declined
// it, or it asked for what a hermetic build refuses.
type pipelineSkip struct{ reason string }

func (s pipelineSkip) Error() string { return s.reason }

type pipelineTarget struct{ lang, plat string }

// pipelineTargets is every supported language/platform pair, in a stable
// order so a corpus entry's target byte means the same thing next run.
func pipelineTargets() []pipelineTarget {
	var out []pipelineTarget
	for _, p := range codegen.Platforms() {
		for _, l := range codegen.LookupPlatform(p).SupportedLangs() {
			out = append(out, pipelineTarget{l, p})
		}
	}
	return out
}

// compilePipeline parses, checks and emits archive for one target and returns
// the generated files. An error is a fault unless it is a pipelineSkip.
func compilePipeline(archive []byte, lang, plat string) (files map[string][]byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	fsys := fstest.MapFS{}
	for _, f := range txtar.Parse(archive).Files {
		name := path.Clean(f.Name)
		if !fs.ValidPath(name) {
			return nil, pipelineSkip{"archive names " + f.Name}
		}
		fsys[name] = &fstest.MapFile{Data: f.Data}
	}
	doc, err := safeParsePackage(fsys)
	if err != nil {
		return nil, pipelineSkip{"parse: " + err.Error()}
	}
	// A check with no target first: a program wrong everywhere is not one
	// any target declined.
	pkg, err := build.Check(doc, build.CheckConfig{Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true})
	if err != nil {
		return nil, pipelineSkip{"check: " + err.Error()}
	}
	if !pkg.IsProgram() {
		return nil, pipelineSkip{"not a program: its package body renders nothing"}
	}
	if err := build.ValidateOutputs(pkg); err != nil {
		return nil, pipelineSkip{"roots: " + err.Error()}
	}
	if lang == "" {
		// The archive's own targets: the platforms its `targets` line
		// names, which a `ui.app` is built for, beside its explicit roots.
		platforms, err := goldentest.ParseTargets(string(txtar.Parse(archive).Comment))
		if err != nil {
			return nil, pipelineSkip{"targets: " + err.Error()}
		}
		var targets []ir.StaticTarget
		for _, p := range platforms {
			l, p, err := build.ResolveLangPlat("", p)
			if err != nil {
				return nil, pipelineSkip{"targets: " + err.Error()}
			}
			targets = append(targets, ir.StaticTarget{Platform: p, Language: l})
		}
		if len(targets) > 0 {
			doc, _ = safeParsePackage(fsys)
			pkg, err = build.Check(doc, build.CheckConfig{
				Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true,
				Targets: targets,
			})
			if err != nil {
				return nil, pipelineSkip{"check for its targets: " + err.Error()}
			}
		}
		if len(pkg.Outputs) == 0 {
			return nil, pipelineSkip{"no root of its own to build, and no target chosen"}
		}
	}
	if lang != "" {
		// What the target's own library rejects is that target declining the
		// program at check time: a diagnostic, with the position it names.
		doc, _ = safeParsePackage(fsys)
		pkg, err = build.Check(doc, build.CheckConfig{
			Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true,
			Targets: build.SelectedTargets(lang, plat),
		})
		if err != nil {
			return nil, pipelineSkip{"check for " + lang + "/" + plat + ": " + err.Error()}
		}
	}
	results, err := build.Emit(pkg, build.Options{
		Name: "main.sngl", Dir: ".", OutDir: ".", ProjectFS: fsys,
		Lang: lang, Platform: plat, Main: true,
		// Nil refuses everything: a fuzzed program runs no process, reads
		// nothing off the host and fetches nothing.
		Trust: nil,
	})
	if err != nil {
		if ir.IsDeclined(err) {
			return nil, pipelineSkip{"declined: " + err.Error()}
		}
		if _, ok := errors.AsType[*trust.Refusal](err); ok {
			return nil, pipelineSkip{"refused: " + err.Error()}
		}
		return nil, fmt.Errorf("emit: %w", err)
	}
	files = map[string][]byte{}
	for _, r := range results {
		// Boilerplate included: a scaffold's runtime file declares what the
		// program's files call.
		for name, data := range r.Files {
			files[r.Target.Lang+"/"+r.Target.Platform+"/"+name] = data
		}
	}
	return files, nil
}

func safeParsePackage(fsys fstest.MapFS) (doc *snglast.Document, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("parser panic: %v", r)
		}
	}()
	return build.ParsePackageFS(fsys)
}

// checkGenerated holds one generated file to what its language accepts, as
// far as a check that runs in process can say and file by file: JavaScript
// is parsed by esbuild. Go is checked a package at a time, by checkGoFiles.
func checkGenerated(name string, data []byte) error {
	switch filepath.Ext(name) {
	case ".js", ".mjs":
		return checkJS(name, data, api.LoaderJS)
	case ".ts":
		return checkJS(name, data, api.LoaderTS)
	}
	return nil
}

func checkJS(name string, data []byte, loader api.Loader) error {
	r := api.Transform(string(data), api.TransformOptions{Loader: loader, Sourcefile: name, LogLevel: api.LogLevelSilent})
	if len(r.Errors) == 0 {
		return nil
	}
	var b strings.Builder
	for _, m := range r.Errors {
		if m.Location != nil {
			fmt.Fprintf(&b, "%d:%d: ", m.Location.Line, m.Location.Column)
		}
		b.WriteString(m.Text)
		b.WriteString("\n")
	}
	return errors.New(b.String())
}

type pipelineSeed struct {
	name    string
	archive []byte
}

// pipelineSeeds is every fixture and every golden, as archives: a fixture is
// its one file, and a golden is its package with the generated code and the
// records taken out. Beside them, every archive testdata/pipeline holds.
func pipelineSeeds(tb testing.TB) []pipelineSeed {
	var out []pipelineSeed
	names, err := filepath.Glob("testdata/*.sngl")
	if err != nil {
		tb.Fatal(err)
	}
	for _, n := range names {
		data, err := os.ReadFile(n)
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, pipelineSeed{name: n, archive: txtar.Format(&txtar.Archive{Files: []txtar.File{{Name: "main.sngl", Data: data}}})})
	}
	goldens, err := filepath.Glob("testdata/*.txtar")
	if err != nil {
		tb.Fatal(err)
	}
	for _, n := range goldens {
		a, err := txtar.ParseFile(n)
		if err != nil {
			tb.Fatal(err)
		}
		// The targets line stays: it is what the golden is built for.
		var comment []byte
		for line := range strings.Lines(string(a.Comment)) {
			if strings.HasPrefix(line, "targets ") {
				comment = append(comment, line...)
			}
		}
		a.Comment = comment
		a.Files = slices.DeleteFunc(a.Files, func(f txtar.File) bool {
			top, _, _ := strings.Cut(f.Name, "/")
			return top == "out" || top == "run" || top == "testrun" || top == "written"
		})
		out = append(out, pipelineSeed{name: n, archive: txtar.Format(a)})
	}
	pinned, err := filepath.Glob("testdata/pipeline/*.txtar")
	if err != nil {
		tb.Fatal(err)
	}
	for _, n := range pinned {
		data, err := os.ReadFile(n)
		if err != nil {
			tb.Fatal(err)
		}
		out = append(out, pipelineSeed{name: n, archive: data})
	}
	return out
}
