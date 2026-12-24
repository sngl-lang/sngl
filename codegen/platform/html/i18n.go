package html

import (
	"fmt"
	"io/fs"

	snglI18n "duckfam.us/sngl/codegen/i18n"
	"duckfam.us/sngl/ir"
)

// hasI18nCalls reports whether the IR package uses i18n. When true the html
// platform must inject the JS i18n runtime into the generated bundle. The
// answer is stamped onto the package by the StampUsage lowering pass.
func hasI18nCalls(pkg *ir.Package) bool {
	return pkg != nil && pkg.UsesI18n
}

// i18nModule is what a page's script imports the i18n runtime by.
const i18nModule = "sngl/i18n.js"

// i18nManifestJS returns the JS statement that hands the runtime the
// project's manifest, or "" if no manifest is present.
// The returned string includes a trailing newline. Reads via the
// shared codegen/i18n loader so html and the Go-desktop platforms
// resolve the same project-root manifest the same way.
func i18nManifestJS(projectDir string, projectFS fs.FS) string {
	compact, err := snglI18n.LoadManifest(projectFS, projectDir)
	if err != nil || compact == nil {
		// Malformed manifest or no manifest: skip silently; the
		// runtime defaults to empty.
		return ""
	}
	return fmt.Sprintf("i18n.setManifest(%s);\n", compact)
}
