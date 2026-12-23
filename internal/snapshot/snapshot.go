package snapshot

import (
	"duckfam.us/sngl/internal/trust"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/optimize"
	"duckfam.us/sngl/ir"
)

// Config controls snapshot generation.
type Config struct {
	SourceFile string   // path to .sngl file
	Platforms  []string // e.g. ["html", "bubbletea"]; empty = all the source's roots name
	Width      int      // viewport width (default 1280)
	Height     int      // viewport height (default 720)
	OutDir     string   // directory to write PNGs
	Prefix     string   // filename prefix (default: source file base name without extension)
	// Trust is what a build may run of the project's own code; nil refuses.
	Trust *trust.Policy
}

// Result describes a generated screenshot.
type Result struct {
	Platform string
	Lang     string
	Path     string // output PNG path
}

// htmlSnapshotter is satisfied by HTML Generator's SnapshotHTML method.
type htmlSnapshotter interface {
	SnapshotHTML(html []byte, width, height int) ([]byte, error)
}

// Generate produces screenshots for each platform target.
func Generate(cfg Config) ([]Result, error) {
	if cfg.Width == 0 {
		cfg.Width = 1280
	}
	if cfg.Height == 0 {
		cfg.Height = 720
	}

	sourceFile, err := filepath.Abs(cfg.SourceFile)
	if err != nil {
		return nil, err
	}

	type target struct {
		platform string
		lang     string
	}

	var targets []target
	if len(cfg.Platforms) > 0 {
		for _, p := range cfg.Platforms {
			targets = append(targets, target{platform: p, lang: LangForPlatform(p)})
		}
	} else {
		outputs, err := CheckOutputs(sourceFile)
		if err != nil {
			return nil, fmt.Errorf("parsing outputs: %w", err)
		}
		if len(outputs) == 0 {
			return nil, fmt.Errorf("no output targets defined in %s", cfg.SourceFile)
		}
		for _, o := range outputs {
			targets = append(targets, target{platform: o.Platform, lang: o.Lang})
		}
	}

	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return nil, err
	}

	var results []Result
	for _, t := range targets {
		pngBytes, err := snapshotTarget(sourceFile, t.platform, t.lang, cfg.Width, cfg.Height, cfg.Trust)
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", t.platform, err)
		}

		prefix := cfg.Prefix
		if prefix == "" {
			prefix = strings.TrimSuffix(filepath.Base(cfg.SourceFile), filepath.Ext(cfg.SourceFile))
		}
		outPath := filepath.Join(cfg.OutDir, prefix+"_"+t.platform+".png")
		if err := os.WriteFile(outPath, pngBytes, 0o644); err != nil {
			return nil, fmt.Errorf("writing %s: %w", outPath, err)
		}

		results = append(results, Result{
			Platform: t.platform,
			Lang:     t.lang,
			Path:     outPath,
		})

		// If the platform supports text snapshots, write a .txt alongside the PNG.
		textBytes, textErr := textSnapshotTarget(sourceFile, t.platform, t.lang, cfg.Width, cfg.Height, cfg.Trust)
		if textErr == nil && len(textBytes) > 0 {
			txtPath := filepath.Join(cfg.OutDir, prefix+"_"+t.platform+".txt")
			os.WriteFile(txtPath, textBytes, 0o644)
			results = append(results, Result{
				Platform: t.platform,
				Lang:     t.lang,
				Path:     txtPath,
			})
		}
	}

	return results, nil
}

// snapshotTarget captures a screenshot for a single platform target.
func snapshotTarget(sourceFile, platform, lang string, width, height int, policy *trust.Policy) ([]byte, error) {
	plat := codegen.LookupPlatform(platform)

	// If the platform implements Snapshotter, use native capture.
	if snapshotter, ok := plat.(codegen.Snapshotter); ok {
		doc, err := ParseSNGL(sourceFile)
		if err != nil {
			return nil, err
		}
		dir := filepath.Dir(sourceFile)
		pkg, err := checkAndReturn(doc, dir, nil)
		if err != nil {
			return nil, err
		}
		pkg = prepare(pkg, platform, lang)
		optCfg := &optimize.Config{
			Platform: platform,
			Language: lang,
			Dir:      dir,
			Trust:    policy,
		}
		if err := optimize.Optimize(pkg, optCfg); err != nil {
			return nil, fmt.Errorf("optimize: %w", err)
		}
		langT := codegen.LookupLang(lang)
		if langT == nil {
			return nil, fmt.Errorf("lang %q not registered", lang)
		}
		feats, err := codegen.CapsFor(lang, platform)
		if err != nil {
			return nil, err
		}
		if err := lower.Lower(pkg, feats, lowerOptions(platform, lang)); err != nil {
			return nil, fmt.Errorf("lower: %w", err)
		}
		// Unconditional. It used to run only when the target had capabilities to lower
		// for, on the reading that a build lowering nothing had nothing new to fold --
		// which is not so: an always-on lowering pass may synthesize code after the
		// optimizer has walked every declaration, and the calls inside it are calls
		// nothing has looked at.
		if err := optimize.Optimize(pkg, optCfg); err != nil {
			return nil, fmt.Errorf("optimize2: %w", err)
		}
		if err := optimize.Finish(pkg, optCfg, feats, lowerOptions(platform, lang)); err != nil {
			return nil, fmt.Errorf("finish: %w", err)
		}
		return snapshotter.Snapshot(pkg, langT, width, height)
	}

	// Platforms without a Snapshotter: compile to HTML preview and screenshot.
	return snapshotViaHTML(sourceFile, platform, lang, width, height, policy)
}

// textSnapshotTarget returns ANSI text for platforms that support TextSnapshotter.
func textSnapshotTarget(sourceFile, platform, lang string, width, height int, policy *trust.Policy) ([]byte, error) {
	plat := codegen.LookupPlatform(platform)
	ts, ok := plat.(codegen.TextSnapshotter)
	if !ok {
		return nil, fmt.Errorf("platform %q does not support text snapshots", platform)
	}
	doc, err := ParseSNGL(sourceFile)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(sourceFile)
	pkg, err := checkAndReturn(doc, dir, nil)
	if err != nil {
		return nil, err
	}
	pkg = prepare(pkg, platform, lang)
	optCfg := &optimize.Config{
		Platform: platform,
		Language: lang,
		Dir:      dir,
		Trust:    policy,
	}
	if err := optimize.Optimize(pkg, optCfg); err != nil {
		return nil, fmt.Errorf("optimize: %w", err)
	}
	langT := codegen.LookupLang(lang)
	if langT == nil {
		return nil, fmt.Errorf("lang %q not registered", lang)
	}
	feats, err := codegen.CapsFor(lang, platform)
	if err != nil {
		return nil, err
	}
	if err := lower.Lower(pkg, feats, lowerOptions(platform, lang)); err != nil {
		return nil, fmt.Errorf("lower: %w", err)
	}
	// Unconditional. It used to run only when the target had capabilities to lower
	// for, on the reading that a build lowering nothing had nothing new to fold --
	// which is not so: an always-on lowering pass may synthesize code after the
	// optimizer has walked every declaration, and the calls inside it are calls
	// nothing has looked at.
	if err := optimize.Optimize(pkg, optCfg); err != nil {
		return nil, fmt.Errorf("optimize2: %w", err)
	}
	if err := optimize.Finish(pkg, optCfg, feats, lowerOptions(platform, lang)); err != nil {
		return nil, fmt.Errorf("finish: %w", err)
	}
	return ts.SnapshotText(pkg, langT, width, height)
}

// snapshotViaHTML compiles a preview HTML and uses the HTML platform to screenshot it.
func snapshotViaHTML(sourceFile, platform, lang string, width, height int, policy *trust.Policy) ([]byte, error) {
	html, err := CompilePreviewHTML(sourceFile, platform, lang)
	if err != nil {
		return nil, fmt.Errorf("compiling %s: %w", platform, err)
	}

	htmlPlat := codegen.LookupPlatform("html")
	hs, ok := htmlPlat.(htmlSnapshotter)
	if !ok {
		return nil, fmt.Errorf("html platform does not implement SnapshotHTML")
	}

	return hs.SnapshotHTML(html, width, height)
}

// BatchConfig controls batch snapshot generation for multiple documents.
type BatchConfig struct {
	Docs      []DocEntry // documents to snapshot
	Platforms []string   // platforms to snapshot for
	// Langs is the language each platform is built in, its root's;
	// a platform it does not name is built in the first its generator
	// supports (LangForPlatform).
	Langs  map[string]string
	Width  int
	Height int
	OutDir string
	// Trust is what a build may run of the project's own code; nil refuses.
	Trust *trust.Policy
}

// DocEntry identifies a document for batch snapshotting.
type DocEntry struct {
	ID         string // unique identifier for output naming
	SourceFile string // path to .sngl file
	// Doc is the already-parsed document, and Dir what its imports resolve
	// against. A caller that read a whole package supplies both -- SourceFile
	// then names one file of several and is only a label.
	Doc *ast.Document
	Dir string
	// Resolver is what a directory or scheme import resolves through. Nil
	// resolves nothing, which is all a self-contained doc-comment example
	// needs.
	Resolver checker.ImportResolver
}

// GenerateBatch produces screenshots for multiple documents, using batch
// snapshotting when the platform supports it. This amortizes expensive
// build steps (go mod tidy, compilation) across all documents.
func GenerateBatch(cfg BatchConfig) ([]Result, error) {
	if cfg.Width == 0 {
		cfg.Width = 1280
	}
	if cfg.Height == 0 {
		cfg.Height = 720
	}
	if err := os.MkdirAll(cfg.OutDir, 0o755); err != nil {
		return nil, err
	}

	// Parse and check all documents upfront.
	type parsedDoc struct {
		entry DocEntry
		dir   string
		pkg   *ir.Package
	}
	var parsed []parsedDoc
	for _, entry := range cfg.Docs {
		sourceFile, err := filepath.Abs(entry.SourceFile)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.ID, err)
		}
		doc, dir := entry.Doc, entry.Dir
		if doc == nil {
			doc, err = ParseSNGL(sourceFile)
			if err != nil {
				return nil, fmt.Errorf("%s: parse: %w", entry.ID, err)
			}
		}
		if dir == "" {
			dir = filepath.Dir(sourceFile)
		}
		pkg, err := checkAndReturn(doc, dir, entry.Resolver)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.ID, err)
		}
		parsed = append(parsed, parsedDoc{entry: entry, dir: dir, pkg: pkg})
	}

	var results []Result

	for _, platform := range cfg.Platforms {
		lang := cfg.Langs[platform]
		if lang == "" {
			lang = LangForPlatform(platform)
		}
		langT := codegen.LookupLang(lang)
		if langT == nil {
			return nil, fmt.Errorf("lang %q not registered", lang)
		}
		plat := codegen.LookupPlatform(platform)

		// Try batch path first.
		if bs, ok := plat.(codegen.BatchSnapshotter); ok && len(parsed) > 1 {
			var batchDocs []codegen.BatchDoc
			for _, p := range parsed {
				pkg, err := lowered(p.pkg, p.dir, platform, lang, cfg.Trust)
				if err != nil {
					return nil, fmt.Errorf("batch snapshot %s/%s: %w", p.entry.ID, platform, err)
				}
				batchDocs = append(batchDocs, codegen.BatchDoc{
					ID:   p.entry.ID,
					Pkg:  pkg,
					Lang: langT,
				})
			}

			pngs, err := bs.BatchSnapshot(batchDocs, cfg.Width, cfg.Height)
			if err != nil {
				return nil, fmt.Errorf("batch snapshot %s: %w", platform, err)
			}
			for _, p := range parsed {
				png, ok := pngs[p.entry.ID]
				if !ok {
					continue
				}
				outPath := filepath.Join(cfg.OutDir, p.entry.ID+"_"+platform+".png")
				if err := os.WriteFile(outPath, png, 0o644); err != nil {
					return nil, fmt.Errorf("writing %s: %w", outPath, err)
				}
				results = append(results, Result{Platform: platform, Lang: lang, Path: outPath})
			}

			// Batch text snapshots.
			if bts, ok := plat.(codegen.BatchTextSnapshotter); ok {
				texts, err := bts.BatchSnapshotText(batchDocs, cfg.Width, cfg.Height)
				if err != nil {
					return nil, fmt.Errorf("batch snapshot %s: text: %w", platform, err)
				}
				for _, p := range parsed {
					text, ok := texts[p.entry.ID]
					if !ok || len(text) == 0 {
						continue
					}
					txtPath := filepath.Join(cfg.OutDir, p.entry.ID+"_"+platform+".txt")
					os.WriteFile(txtPath, text, 0o644)
					results = append(results, Result{Platform: platform, Lang: lang, Path: txtPath})
				}
			}
			continue
		}

		// Fall back to individual snapshots.
		for _, p := range parsed {
			snapshotter, ok := plat.(codegen.Snapshotter)
			if !ok {
				// No native snapshotter — try HTML fallback.
				html, err := compilePreviewHTMLDoc(p.pkg, platform, lang)
				if err != nil {
					return nil, fmt.Errorf("snapshot %s/%s: %w", p.entry.ID, platform, err)
				}
				htmlPlat := codegen.LookupPlatform("html")
				hs, ok := htmlPlat.(htmlSnapshotter)
				if !ok {
					return nil, fmt.Errorf("html platform does not implement SnapshotHTML")
				}
				png, err := hs.SnapshotHTML(html, cfg.Width, cfg.Height)
				if err != nil {
					return nil, fmt.Errorf("snapshot %s/%s: %w", p.entry.ID, platform, err)
				}
				outPath := filepath.Join(cfg.OutDir, p.entry.ID+"_"+platform+".png")
				if err := os.WriteFile(outPath, png, 0o644); err != nil {
					return nil, fmt.Errorf("writing %s: %w", outPath, err)
				}
				results = append(results, Result{Platform: platform, Lang: lang, Path: outPath})
				continue
			}

			pkg, err := lowered(p.pkg, p.dir, platform, lang, cfg.Trust)
			if err != nil {
				return nil, fmt.Errorf("snapshot %s/%s: %w", p.entry.ID, platform, err)
			}
			png, err := snapshotter.Snapshot(pkg, langT, cfg.Width, cfg.Height)
			if err != nil {
				return nil, fmt.Errorf("snapshot %s/%s: %w", p.entry.ID, platform, err)
			}
			outPath := filepath.Join(cfg.OutDir, p.entry.ID+"_"+platform+".png")
			if err := os.WriteFile(outPath, png, 0o644); err != nil {
				return nil, fmt.Errorf("writing %s: %w", outPath, err)
			}
			results = append(results, Result{Platform: platform, Lang: lang, Path: outPath})

			// Text snapshots, from the same optimized+lowered package the
			// image came from. p.pkg is the checked package and nothing more:
			// asking a platform to emit from it produces a model with no user
			// types and an empty view.
			if ts, ok := plat.(codegen.TextSnapshotter); ok {
				text, err := ts.SnapshotText(pkg, langT, cfg.Width, cfg.Height)
				if err != nil {
					return nil, fmt.Errorf("snapshot %s/%s: text: %w", p.entry.ID, platform, err)
				}
				if len(text) > 0 {
					txtPath := filepath.Join(cfg.OutDir, p.entry.ID+"_"+platform+".txt")
					os.WriteFile(txtPath, text, 0o644)
					results = append(results, Result{Platform: platform, Lang: lang, Path: txtPath})
				}
			}
		}
	}

	return results, nil
}

// LangForPlatform returns the language a platform is snapshotted in: the
// first it supports, which is what `--platform` builds a `ui.app` in. html's
// is the page with its script, which the gallery's interactive preview is.
func LangForPlatform(platform string) string {
	if platform != "html" {
		if plat := codegen.LookupPlatform(platform); plat != nil {
			if langs := plat.SupportedLangs(); len(langs) > 0 {
				return langs[0]
			}
		}
	}
	return "js"
}

// prepare is pkg's copy for platform and lang, prepared as every build's
// is: a snapshot runs no test, so the program it draws holds none
// (build.PrepareTarget).
func prepare(pkg *ir.Package, platform, lang string) *ir.Package {
	pkg = ir.BuildOf(pkg, platform, lang)
	// No options, so no option it could refuse.
	build.PrepareTarget(pkg, build.Target{Platform: platform, Lang: lang})
	return pkg
}

// lowered is the checked package a document was read into, made ready for a
// platform to generate from: optimized, lowered and optimized again, which
// is what a build does and what the batch and the one-document paths both
// hand their snapshotter. Generate emits straight from the IR and lowers
// nothing itself, and the passes rewrite in place and are the target's own,
// so each platform gets a copy (prepare). The batch once skipped the second
// optimize, which is what drops the style structs a lowered widget no longer
// reads: its Kotlin named types nothing declared, and no batch built.
func lowered(checked *ir.Package, dir, platform, lang string, policy *trust.Policy) (*ir.Package, error) {
	pkg := prepare(checked, platform, lang)
	optCfg := &optimize.Config{Platform: platform, Language: lang, Dir: dir, Trust: policy}
	if err := optimize.Optimize(pkg, optCfg); err != nil {
		return nil, fmt.Errorf("optimize: %w", err)
	}
	feats, err := codegen.CapsFor(lang, platform)
	if err != nil {
		return nil, err
	}
	if err := lower.Lower(pkg, feats, lowerOptions(platform, lang)); err != nil {
		return nil, fmt.Errorf("lower: %w", err)
	}
	if !feats.LowersNothing() {
		if err := optimize.Optimize(pkg, optCfg); err != nil {
			return nil, fmt.Errorf("optimize2: %w", err)
		}
	}
	if err := optimize.Finish(pkg, optCfg, feats, lowerOptions(platform, lang)); err != nil {
		return nil, fmt.Errorf("finish: %w", err)
	}
	return pkg, nil
}

// lowerOptions is what a snapshot hands lower.Lower for platform in lang, as
// a build does (build.LowerOptions): a pass asking which intrinsics the
// platform writes itself, or which language it writes, was answered nothing.
func lowerOptions(platform, lang string) lower.Options {
	opts := lower.Options{Platform: platform, Language: lang}
	if plat := codegen.LookupPlatform(platform); plat != nil {
		opts.ClaimsIntrinsic = codegen.ClaimsIntrinsicFunc(plat)
		opts.RendersNative = codegen.RendersNativeFunc(plat)
	}
	return opts
}
