package android

import (
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/pkg/kotlin/snglcolor"
)

// colorPackage is the Kotlin package the build's color runtime is in. A
// sources-only build puts it below the program's own: a host project holding
// two of them would declare one package's class twice.
func colorPackage(cfg Config) string {
	if cfg.Main {
		return snglcolor.Package
	}
	return cfg.Package + ".snglcolor"
}

// emitColorRuntimeFile writes the Kotlin color runtime into sink.
func emitColorRuntimeFile(sink codegen.Sink, cfg Config) error {
	src, path := snglcolor.Source, "SnglColor.kt"
	switch {
	case !cfg.Main:
		src = strings.Replace(src, "package "+snglcolor.Package, "package "+colorPackage(cfg), 1)
		path = "snglcolor/" + path
	case cfg.UseGradle():
		path = "app/src/main/kotlin/" + pkgToPath(snglcolor.Package) + "/" + path
	}
	return writeAndroidFile(sink, path, []byte(src))
}
