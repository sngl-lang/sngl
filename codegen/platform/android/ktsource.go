package android

import (
	"cmp"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// reachedKtSources are the Kotlin files `#[kt.source]` names on every
// declaration the program reaches -- a function it calls, a component it
// renders, a struct it holds -- each once, by path. A declaration nothing
// reaches ships nothing, as its `#[android.permission]` asks for nothing.
// What was reached before anything folded or inlined
// (ir.ReachedMarks.KtSources) is among them: a class component's node is
// spliced or dropped by the lowering, and no node names it here.
func reachedKtSources(pkg *ir.Package) []ir.KtSource {
	var out []ir.KtSource
	add := func(srcs []ir.KtSource) {
		for _, s := range srcs {
			if !slices.ContainsFunc(out, func(o ir.KtSource) bool { return o.Key == s.Key }) {
				out = append(out, s)
			}
		}
	}
	add(pkg.Reached.KtSources)
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Call:
			if fn := x.Func.In(pkg); fn != nil {
				add(fn.KtSources)
			}
		case *ir.NodeInst:
			if c := x.Component.In(pkg); c != nil {
				add(c.KtSources)
			}
		}
		return nil
	})
	for _, sd := range pkg.Structs {
		add(sd.KtSources)
	}
	slices.SortFunc(out, func(a, b ir.KtSource) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

var ktPackageLine = regexp.MustCompile(`(?m)^\s*package\s+([\w.]+)`)

// ktPackage is the package a Kotlin file declares, "" for the default one.
func ktPackage(text string) string {
	if m := ktPackageLine.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}

// ktSourceLayout says where a build puts a Kotlin file it ships.
type ktSourceLayout int

const (
	// ktGradle is a Gradle project's source set, by the file's package.
	ktGradle ktSourceLayout = iota
	// ktFlat is the gradle-free build, which compiles the files it is handed
	// in one directory.
	ktFlat
	// ktBeside is a sources-only build, written where MainScreen.kt is: a file
	// of the program's package, or one below it, by its package's path under
	// it.
	ktBeside
)

// writeKtSources writes the Kotlin files the program reaches where layout
// says. Two landing on one name, or one a sources-only build has nowhere to
// put, decline the build naming them.
func writeKtSources(sink codegen.Sink, pkg *ir.Package, appPkg string, layout ktSourceLayout) error {
	placed := map[string]string{}
	for _, src := range reachedKtSources(pkg) {
		kp := ktPackage(src.Text)
		base := path.Base(src.Path)
		var name string
		switch layout {
		case ktGradle:
			name = path.Join("app/src/main/java", pkgToPath(kp), base)
		case ktFlat:
			name = base
		case ktBeside:
			rel, ok := strings.CutPrefix(kp, appPkg)
			if !ok || (rel != "" && !strings.HasPrefix(rel, ".")) {
				return ir.Decline("android", "#[kt.source(%q)] declares package %q, which a sources-only build writing package %q beside MainScreen.kt has no place for: put it in %s or below it, or build with main", src.Key, kp, appPkg, appPkg)
			}
			name = path.Join(pkgToPath(strings.TrimPrefix(rel, ".")), base)
		}
		if other, ok := placed[name]; ok {
			return ir.Decline("android", "#[kt.source(%q)] and #[kt.source(%q)] are both written as %s", other, src.Key, name)
		}
		placed[name] = src.Key
		text := src.Text
		if err := writeOutputFile(sink, codegen.WriterFile(name, func(w io.Writer) { io.WriteString(w, text) })); err != nil {
			return err
		}
	}
	return nil
}
