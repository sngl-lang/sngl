package golang

import (
	"regexp"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// PayloadPruneCandidates are the library structs the shake declared in pkg
// because a handler or a test names one as an event's parameter, less those a
// test file constructs or reads. Whether the emitted Go reads one is the
// emitter's answer: a handler that never reads its parameter leaves the type
// it names read by nothing. The test file is a file of its own, which the
// prune does not read, so a struct only a test names -- `http.Response{…}`
// built as a test's answer -- was dropped and the test did not compile.
func PayloadPruneCandidates(pkg *ir.Package, testArgs map[string][]*ir.Type) []string {
	keep := codegen.TestNamedStructs(pkg)
	for _, ts := range testArgs {
		for _, t := range ts {
			if sd, ok := t.Decl.In(pkg).(*ir.StructDef); ok && sd != nil {
				keep[sd.Name] = true
			}
		}
	}
	var out []string
	for _, sd := range pkg.Structs {
		if sd != nil && sd.PkgPath() != "" && !keep[sd.Name] {
			out = append(out, TypeName(pkg, sd.Name))
		}
	}
	return out
}

// PruneStructDecls removes each `type <name> struct { … }` of names that
// nothing else in src spells.
func PruneStructDecls(src string, names []string) string {
	for changed := true; changed; {
		changed = false
		for _, name := range names {
			if out, ok := dropDecl(src, "type "+name+" struct {", "\n}\n", name); ok {
				src, changed = out, true
			}
		}
	}
	return src
}

// dropDecl removes the declaration running from open to close when nothing
// outside it names name.
func dropDecl(src, open, close, name string) (string, bool) {
	start := strings.Index(src, open)
	if start < 0 || (start > 0 && src[start-1] != '\n') {
		return src, false
	}
	end := strings.Index(src[start:], close)
	if end < 0 {
		return src, false
	}
	end += start + len(close)
	for end < len(src) && src[end] == '\n' {
		end++
	}
	rest := src[:start] + src[end:]
	if regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(rest) {
		return src, false
	}
	return rest, true
}
