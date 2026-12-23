// Package playground provides the SNGL compiler API for browser usage.
// Functions are designed to be called from JavaScript via WASM bindings.
package playground

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing/fstest"

	"golang.org/x/tools/txtar"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/lspcore"
	"duckfam.us/sngl/internal/optimize"
	"duckfam.us/sngl/internal/parser"

	_ "duckfam.us/sngl/codegen/lang/golang"
	_ "duckfam.us/sngl/codegen/lang/javascript"
	_ "duckfam.us/sngl/codegen/lang/kotlin"
	_ "duckfam.us/sngl/codegen/platform/android"
	_ "duckfam.us/sngl/codegen/platform/bubbletea"
	_ "duckfam.us/sngl/codegen/platform/html"
	"duckfam.us/sngl/ir"
)

var (
	cacheMu   sync.Mutex
	cacheHash [32]byte
	cacheDoc  *ast.Document
	// cachePkg is the package the last diagnosed source was checked into,
	// errors and all. Completion asks it for the node the cursor is in,
	// which it finds by where that node was written, so a package one edit
	// old still answers.
	cachePkg *ir.Package
)

// optionsForTarget returns a clone of the platform options the user declared
// on a root built for the platform, or an empty StructLit if no root is. Lets the playground honor flags like
// `minify=true` from the source.
func optionsForTarget(pkg *ir.Package, platform string) *ir.StructLit {
	if pkg == nil {
		return &ir.StructLit{}
	}
	for _, o := range pkg.Outputs {
		if o.Platform != platform || o.Options == nil {
			continue
		}
		out := &ir.StructLit{Type: o.Options.Type, Def: ir.RefTo(o.Options.Def.In(pkg))}
		out.Fields = append(out.Fields, o.Options.Fields...)
		return out
	}
	return &ir.StructLit{}
}

// playgroundDir is the synthetic OS directory the playground reports
// for diagnostics and ProjectDir-keyed plumbing. Resolution itself
// only consults the in-memory FS, so the value is mostly cosmetic.
const playgroundDir = "/playground"

// parseSource interprets the editor buffer as a txtar archive. The
// archive's comment is treated as the main `playground.sngl` file; any
// `-- name --` sections become sibling files in an in-memory FS so
// `js:./lib`-style imports can resolve. Bare source (no `-- name --`
// markers) is the degenerate single-file case.
func parseSource(source string) (mainSrc []byte, fsys fs.FS) {
	arc := txtar.Parse([]byte(source))
	main := arc.Comment
	if len(main) == 0 && len(arc.Files) == 0 {
		main = []byte(source)
	}
	mfs := fstest.MapFS{
		mainFile: &fstest.MapFile{Data: main},
	}
	for _, f := range arc.Files {
		if f.Name == mainFile {
			if len(main) == 0 {
				main = f.Data
				mfs[mainFile] = &fstest.MapFile{Data: main}
			}
			continue
		}
		mfs[f.Name] = &fstest.MapFile{Data: f.Data}
	}
	return main, mfs
}

const mainFile = "playground.sngl"

// parseSiblings parses the .sngl sections at the archive's root, which are
// files of the editor's package as a directory's are of the CLI's. A section
// that does not parse is left out, and the first such error returned beside
// the rest.
func parseSiblings(fsys fs.FS) ([]*ast.Document, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var docs []*ast.Document
	var parseErr error
	for _, e := range entries {
		if e.IsDir() || e.Name() == mainFile || !strings.HasSuffix(e.Name(), ".sngl") {
			continue
		}
		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, err
		}
		doc, err := parser.Parse(e.Name(), data)
		if err != nil {
			if parseErr == nil {
				parseErr = err
			}
			continue
		}
		docs = append(docs, doc)
	}
	return docs, parseErr
}

// parsePackage parses the editor buffer as the package it holds: the archive
// comment and every .sngl section beside it.
func parsePackage(source string) ([]*ast.Document, fs.FS, error) {
	main, fsys := parseSource(source)
	doc, err := parser.Parse(mainFile, main)
	if err != nil {
		return nil, fsys, err
	}
	siblings, err := parseSiblings(fsys)
	if err != nil {
		return nil, fsys, err
	}
	return append([]*ast.Document{doc}, siblings...), fsys, nil
}

// playgroundResolver is the in-memory analog of cmd/sngl.cliResolver.
// It serves directory-style imports out of fsys and dispatches scheme
// imports through registered FSAwareScheme implementations.
type playgroundResolver struct {
	fsys fs.FS
}

func (r *playgroundResolver) Resolve(fsys fs.FS, importPath string) ([]*ast.Document, error) {
	entries, err := fs.ReadDir(fsys, importPath)
	if err != nil {
		return nil, fmt.Errorf("reading import dir %q: %w", importPath, err)
	}
	var docs []*ast.Document
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sngl") {
			continue
		}
		path := importPath + "/" + e.Name()
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
		doc, err := parser.Parse(e.Name(), data)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", path, err)
		}
		docs = append(docs, doc)
	}
	return docs, nil
}

func (r *playgroundResolver) ResolveScheme(scheme, uri, dir string) (*ir.NativeImport, error) {
	imp := codegen.LookupScheme(scheme)
	if imp == nil {
		return nil, fmt.Errorf("scheme %q not supported in playground", scheme)
	}
	if fsa, ok := imp.(codegen.FSAwareScheme); ok && r.fsys != nil {
		return fsa.ResolveFS(uri, r.fsys, dir)
	}
	return nil, fmt.Errorf("scheme %q requires the OS filesystem; not supported in playground", scheme)
}

func (r *playgroundResolver) ResolveSchemeFS(scheme, _, _ string) ([]*ast.Document, fs.FS, error) {
	// FS-only schemes (git://, http://) need network/disk access we
	// don't provide in-browser. Return nil, nil, nil so the checker
	// falls through to ResolveScheme.
	if codegen.LookupFSScheme(scheme) == nil {
		return nil, nil, nil
	}
	return nil, nil, fmt.Errorf("scheme %q not supported in playground", scheme)
}

// newCheckerConfig checks for the one target the playground builds, as the
// CLI's --platform does: the roots an archive writes may be for targets this
// build does not link.
func newCheckerConfig(fsys fs.FS, platform, lang string) *checker.Config {
	return &checker.Config{
		FS:        fsys,
		Dir:       playgroundDir,
		IsMain:    true,
		Targets:   []ir.StaticTarget{{Platform: platform, Language: lang}},
		Resolver:  &playgroundResolver{fsys: fsys},
		Platforms: codegen.CollectPlatforms(),
		Languages: codegen.CollectLangs(),
	}
}

// Compile parses, checks, optimizes, and generates HTML from SNGL source.
// Returns JSON: {"html": "...", "error": "..."}
func Compile(source string) string {
	result := map[string]any{"html": "", "error": ""}

	docs, fsys, err := parsePackage(source)
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	pkg, diags := checker.CheckPackage(docs, newCheckerConfig(fsys, "html", "none"))
	if len(diags) > 0 && diags[0].Severity == ir.Error {
		err = fmt.Errorf("%s", diags[0].Msg)
	}
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	pkg = ir.BuildOf(pkg, "html", "none")
	compileOptCfg := &optimize.Config{
		Platform: "html", Language: "none",
	}
	if err := optimize.Optimize(pkg, compileOptCfg); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	gen := codegen.LookupPlatform("html")
	lang := codegen.LookupLang("none")
	if gen == nil || lang == nil {
		result["error"] = "html/none codegen not registered"
		return jsonStr(result)
	}
	compileFeats, err := codegen.CapsFor("none", "html")
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	lowerOpts := lower.Options{Platform: "html"}
	if err := lower.Lower(pkg, compileFeats, lowerOpts); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	if !compileFeats.LowersNothing() {
		if err := optimize.Optimize(pkg, compileOptCfg); err != nil {
			result["error"] = err.Error()
			return jsonStr(result)
		}
	}
	if err := optimize.Finish(pkg, compileOptCfg, compileFeats, lowerOpts); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	opts := optionsForTarget(pkg, "html")
	codegen.SetOptionField(opts, "preview", true)
	mem := codegen.NewMemSink()
	if err := codegen.Generate(gen, &codegen.Request{
		Pkg: pkg, Lang: lang,
		Options:   opts,
		ProjectFS: fsys,
	}, mem); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	for name, content := range mem.Files() {
		if strings.HasSuffix(name, ".html") {
			result["html"] = string(content)
			break
		}
	}
	return jsonStr(result)
}

// Format parses SNGL source and returns formatted source.
// Returns JSON: {"source": "...", "error": "..."}
func Format(source string) string {
	result := map[string]any{"source": "", "error": ""}
	main, _ := parseSource(source)
	doc, err := parser.Parse(mainFile, main)
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	arc := txtar.Parse([]byte(source))
	if len(arc.Files) == 0 {
		result["source"] = parser.Format(doc)
		return jsonStr(result)
	}
	if len(arc.Comment) > 0 {
		arc.Comment = []byte(parser.Format(doc))
	}
	for i, f := range arc.Files {
		if !strings.HasSuffix(f.Name, ".sngl") {
			continue
		}
		fdoc, err := parser.Parse(f.Name, f.Data)
		if err != nil {
			result["error"] = err.Error()
			return jsonStr(result)
		}
		arc.Files[i].Data = []byte(parser.Format(fdoc))
	}
	result["source"] = string(txtar.Format(arc))
	return jsonStr(result)
}

// ASTDump parses SNGL source and returns the AST as JSON.
// Returns JSON: {"ast": "...", "error": "..."}
func ASTDump(source string) string {
	result := map[string]any{"ast": "", "error": ""}

	main, _ := parseSource(source)
	doc, err := parser.Parse("playground.sngl", main)
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	result["ast"] = string(data)
	return jsonStr(result)
}

// Targets returns available platform/language combinations as JSON.
func Targets() string {
	var list []any
	for _, platName := range codegen.Platforms() {
		plat := codegen.LookupPlatform(platName)
		if plat == nil {
			continue
		}
		for _, langName := range plat.SupportedLangs() {
			list = append(list, map[string]any{
				"platform": platName,
				"lang":     langName,
			})
		}
	}
	data, _ := json.Marshal(list)
	return string(data)
}

// Generate compiles SNGL source for a specific platform/language.
// Returns JSON: {"files": [...], "error": "..."}
func Generate(source, platform, lang string) string {
	result := map[string]any{"files": nil, "error": ""}

	docs, fsys, err := parsePackage(source)
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	pkg, diags := checker.CheckPackage(docs, newCheckerConfig(fsys, platform, lang))
	if len(diags) > 0 && diags[0].Severity == ir.Error {
		err = fmt.Errorf("%s", diags[0].Msg)
	}
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	pkg = ir.BuildOf(pkg, platform, lang)
	genOptCfg := &optimize.Config{
		Platform: platform, Language: lang,
	}
	if err := optimize.Optimize(pkg, genOptCfg); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	gen := codegen.LookupPlatform(platform)
	if gen == nil {
		result["error"] = "unknown platform: " + platform
		return jsonStr(result)
	}
	lt := codegen.LookupLang(lang)
	if lt == nil {
		result["error"] = "unknown lang: " + lang
		return jsonStr(result)
	}
	genFeats, err := codegen.CapsFor(lang, platform)
	if err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	lowerOpts := lower.Options{Platform: platform}
	if err := lower.Lower(pkg, genFeats, lowerOpts); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	if !genFeats.LowersNothing() {
		if err := optimize.Optimize(pkg, genOptCfg); err != nil {
			result["error"] = err.Error()
			return jsonStr(result)
		}
	}
	if err := optimize.Finish(pkg, genOptCfg, genFeats, lowerOpts); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}

	mem := codegen.NewMemSink()
	if err := codegen.Generate(gen, &codegen.Request{
		Pkg: pkg, Lang: lt,
		Options:   optionsForTarget(pkg, platform),
		ProjectFS: fsys,
	}, mem); err != nil {
		result["error"] = err.Error()
		return jsonStr(result)
	}
	var files []any
	for name, content := range mem.Files() {
		files = append(files, map[string]any{
			"name":    name,
			"content": string(content),
		})
	}
	result["files"] = files
	return jsonStr(result)
}

// Diagnostics returns LSP diagnostics for SNGL source as JSON.
func Diagnostics(source string) string {
	main, fsys := parseSource(source)
	siblings, sibErr := parseSiblings(fsys)
	a := lspcore.AnalyzePackageChecked(string(main), mainFile, siblings, newCheckerConfig(fsys, "html", "none"))
	doc, diags := a.Doc, a.Diags
	if sibErr != nil {
		diags = append(diags, lspcore.Diagnostic{Severity: lspcore.SeverityError, Source: "sngl", Message: sibErr.Error()})
	}
	if doc != nil {
		h := sha256.Sum256(main)
		cacheMu.Lock()
		cacheHash = h
		cacheDoc = doc
		cachePkg = a.Pkg
		cacheMu.Unlock()
	}

	var out []any
	for _, d := range diags {
		out = append(out, map[string]any{
			"line":     d.Range.Start.Line,
			"col":      d.Range.Start.Character,
			"endLine":  d.Range.End.Line,
			"endCol":   d.Range.End.Character,
			"severity": int(d.Severity),
			"message":  d.Message,
		})
	}
	data, _ := json.Marshal(out)
	return string(data)
}

// Complete returns LSP completions at the given position as JSON.
func Complete(source string, line, col int) string {
	main, _ := parseSource(source)
	doc, _ := cachedParse(string(main))
	cacheMu.Lock()
	pkg := cachePkg
	cacheMu.Unlock()
	items := lspcore.CompleteChecked(string(main), doc, pkg, line, col)

	var out []any
	for _, item := range items {
		out = append(out, map[string]any{
			"label":      item.Label,
			"kind":       item.Kind,
			"detail":     item.Detail,
			"insertText": item.InsertText,
		})
	}
	data, _ := json.Marshal(out)
	return string(data)
}

// Hover returns LSP hover content at the given position as JSON.
func Hover(source string, line, col int) string {
	main, _ := parseSource(source)
	doc, _ := cachedParse(string(main))
	content := lspcore.Hover(string(main), doc, line, col)
	result := map[string]any{"content": content}
	return jsonStr(result)
}

func cachedParse(source string) (*ast.Document, error) {
	h := sha256.Sum256([]byte(source))
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if h == cacheHash && cacheDoc != nil {
		return cacheDoc, nil
	}
	doc, err := parser.Parse("playground.sngl", []byte(source))
	if doc != nil {
		cacheHash = h
		cacheDoc = doc
	}
	return doc, err
}

func jsonStr(m map[string]any) string {
	data, _ := json.Marshal(m)
	return string(data)
}
