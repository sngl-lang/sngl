package html

import (
	"encoding/base64"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/evanw/esbuild/pkg/api"

	"duckfam.us/sngl/codegen/jsbundle"
	"duckfam.us/sngl/codegen/lang/javascript"
	"duckfam.us/sngl/codegen/scheme/js"
	"duckfam.us/sngl/codegen/testharness"
	i18nruntime "duckfam.us/sngl/pkg/js/i18n"
)

// bundleNativeScript runs the rendered <script> body — which contains real
// `import * as ... from "..."` statements at the top — through esbuild and
// returns a single IIFE suitable for inlining inside <script>. Every import
// flows through the plugin against js.VirtualRoot mounted on fsys, so the
// same path serves CLI (os.DirFS) and any in-memory FS. When minify is true,
// esbuild's whitespace/identifier/syntax minification is enabled.
//
// When maps is true and the entry script contains inline SNGL position
// markers (emitted by JsIRContext.EmitPositionMarkers), the markers are
// extracted into a SNGL→JS source map, stripped from the entry, and the
// stripped entry is given an inline `//# sourceMappingURL=data:...` so
// esbuild chains the SNGL→JS map through its own JS→bundled output map.
// Esbuild's final output carries an inline SNGL→bundled source map.
func bundleNativeScript(entry string, fsys fs.FS, minify, maps bool, outDir string) (string, error) {
	if maps {
		strippedEntry, mapURL, err := preBundleSourceMap(entry, outDir)
		if err == nil && mapURL != "" {
			entry = strippedEntry + "\n//# sourceMappingURL=" + mapURL + "\n"
		}
	}
	sourcemapOpt := api.SourceMapNone
	if maps {
		sourcemapOpt = api.SourceMapInline
	}
	res := api.Build(api.BuildOptions{
		Stdin: &api.StdinOptions{
			Contents:   entry,
			ResolveDir: js.VirtualRoot,
			Sourcefile: "sngl-entry.js",
			Loader:     api.LoaderJS,
		},
		// Compute module-path comments relative to the virtual root, not the
		// process cwd — otherwise esbuild emits `// ../../..×N/sngl/sngl-entry.js`
		// where N is the build directory's absolute depth, making output
		// non-reproducible across machines (and breaking golden tests in CI).
		AbsWorkingDir:     js.VirtualRoot,
		Bundle:            true,
		Write:             false,
		Format:            api.FormatIIFE,
		Platform:          api.PlatformBrowser,
		Target:            api.ES2022,
		Sourcemap:         sourcemapOpt,
		Loader:            jsbundle.Loaders(),
		MinifyWhitespace:  minify,
		MinifyIdentifiers: minify,
		MinifySyntax:      minify,
		TreeShaking:       api.TreeShakingTrue,
		Plugins:           []api.Plugin{virtFSPlugin(fsys, js.VirtualRoot)},
		LogLevel:          api.LogLevelWarning,
	})
	if err := jsbundle.Err(res.Errors); err != nil {
		return "", err
	}
	if len(res.OutputFiles) == 0 {
		return "", fmt.Errorf("esbuild: no output")
	}
	return string(res.OutputFiles[0].Contents), nil
}

// preBundleSourceMap extracts SNGL position markers from entry, builds a
// SNGL→JS source-map v3 document, base64-encodes it as a data URL, and
// returns the marker-stripped entry plus the data URL. Returns ("", "", nil)
// when entry has no markers.
func preBundleSourceMap(entry, outDir string) (stripped, dataURL string, err error) {
	res := javascript.RenderInlineSourceMap("sngl-entry.js", outDir, []byte(entry))
	if res.Sidecar == nil {
		return "", "", nil
	}
	encoded := base64.StdEncoding.EncodeToString(res.Sidecar)
	// res.InlineBody already ends in `//# sourceMappingURL=sngl-entry.js.map\n`
	// from renderJSSourceMap; strip that since we're inlining via data URL.
	body := stripTrailingSourceMapURL(res.InlineBody)
	return string(body), "data:application/json;base64," + encoded, nil
}

// inlineSourceMapFromMarkers extracts SNGL position markers from a JS
// body, builds a SNGL→JS source map, and appends an inline
// `//# sourceMappingURL=data:...` referencing it. Returns the input
// unchanged when no markers are present.
func inlineSourceMapFromMarkers(script, outDir string) string {
	stripped, dataURL, _ := preBundleSourceMap(script, outDir)
	if dataURL == "" {
		return script
	}
	if !strings.HasSuffix(stripped, "\n") {
		stripped += "\n"
	}
	return stripped + "//# sourceMappingURL=" + dataURL + "\n"
}

// stripTrailingSourceMapURL removes a `//# sourceMappingURL=...` line from
// the end of b (with optional trailing newline). renderJSSourceMap appends
// such a line referencing a sidecar file; for inline-bundling we replace
// that reference with a base64 data URL appended by bundleNativeScript.
func stripTrailingSourceMapURL(b []byte) []byte {
	s := string(b)
	idx := strings.LastIndex(s, "\n//# sourceMappingURL=")
	if idx < 0 {
		return b
	}
	return []byte(s[:idx])
}

const pureMark = "/* @__PURE__ */ "

// maybeMinifyCSS returns src verbatim when minify is false, or the esbuild-
// minified form otherwise. Used at <style> block call sites so the branching
// stays out of the renderer.
func maybeMinifyCSS(src string, minify bool) (string, error) {
	if !minify {
		return src, nil
	}
	return minifyCSS(src)
}

// minifyCSS runs a CSS string through esbuild's Transform with minify flags
// enabled. Used for inline <style> block bodies under minify=true.
func minifyCSS(src string) (string, error) {
	res := api.Transform(src, api.TransformOptions{
		Loader:            api.LoaderCSS,
		MinifyWhitespace:  true,
		MinifyIdentifiers: true,
		MinifySyntax:      true,
		LogLevel:          api.LogLevelWarning,
	})
	if err := jsbundle.Err(res.Errors); err != nil {
		return "", err
	}
	return string(res.Code), nil
}

// virtFSPlugin builds an esbuild plugin that resolves every import against
// fsys instead of the OS. virtRoot is the synthetic absolute path under
// which fsys is mounted; resolved paths returned to esbuild are all under
// it so the runtime cache and Importer chains stay self-consistent.
func virtFSPlugin(fsys fs.FS, virtRoot string) api.Plugin {
	const namespace = "sngl-virt"
	return api.Plugin{
		Name: "sngl-virtfs",
		Setup: func(pb api.PluginBuild) {
			// Resolve testagent module imports against the live
			// pkg/js/testagent/ source tree. Agent-mode codegen emits
			// raw `<script type="module">` tags that the browser
			// resolves itself; this resolver is here so that any
			// future bundle pass that pulls testagent_main.js through
			// esbuild can locate the runtime.
			pb.OnResolve(api.OnResolveOptions{Filter: `^\./testagent/`},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					dir, err := testharness.LangTestagentPath("js")
					if err != nil {
						return api.OnResolveResult{}, err
					}
					rel := strings.TrimPrefix(args.Path, "./testagent/")
					return api.OnResolveResult{
						Path:      filepath.Join(dir, rel),
						Namespace: "file",
					}, nil
				})
			const runtime = "sngl-runtime"
			pb.OnResolve(api.OnResolveOptions{Filter: "^sngl/"},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					return api.OnResolveResult{Path: strings.TrimPrefix(args.Path, "sngl/"), Namespace: runtime}, nil
				})
			pb.OnResolve(api.OnResolveOptions{Filter: `^\./`, Namespace: runtime},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					return api.OnResolveResult{Path: path.Clean(args.Path), Namespace: runtime}, nil
				})
			pb.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: runtime},
				func(args api.OnLoadArgs) (api.OnLoadResult, error) {
					data, err := i18nruntime.Files.ReadFile(args.Path)
					if err != nil {
						return api.OnLoadResult{}, err
					}
					contents := string(data)
					return api.OnLoadResult{Contents: &contents, Loader: api.LoaderJS}, nil
				})
			pb.OnResolve(api.OnResolveOptions{Filter: ".*"},
				func(args api.OnResolveArgs) (api.OnResolveResult, error) {
					// Importer carries the resolved virtual path of the
					// file doing the import. Stdin entry has no importer;
					// anchor against virtRoot's synthesized entry.
					containing := args.Importer
					if containing == "" || args.Namespace == "" {
						containing = path.Join(virtRoot, "sngl-entry.js")
					}
					resolved, err := js.ResolveSpec(fsys, virtRoot, args.Path, containing)
					if err != nil {
						return api.OnResolveResult{}, err
					}
					return api.OnResolveResult{Path: resolved, Namespace: namespace}, nil
				})
			pb.OnLoad(api.OnLoadOptions{Filter: ".*", Namespace: namespace},
				func(args api.OnLoadArgs) (api.OnLoadResult, error) {
					rel, ok := js.StripVirtRoot(args.Path, virtRoot)
					if !ok {
						return api.OnLoadResult{}, fmt.Errorf("virtFS: path outside root: %s", args.Path)
					}
					data, err := fs.ReadFile(fsys, rel)
					if err != nil {
						return api.OnLoadResult{}, err
					}
					contents := string(data)
					loader := jsbundle.LoaderFor(args.Path)
					return api.OnLoadResult{Contents: &contents, Loader: loader}, nil
				})
		},
	}
}
