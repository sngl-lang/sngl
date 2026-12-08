package goldentest

import (
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// expectedError is one `error <file>:<line> "<message>"` line of an archive's
// comment: the check reports an error at that line of that file whose message
// contains the quoted text, as a `.sngl` fixture's `// ERROR(check)` says.
//
// An archive with any is a program that does not check. It has no golden,
// and the errors its check reports are exactly the ones listed: one not
// listed fails, and one listed twice must be reported twice, so a diagnostic
// reported once per path to a declaration is caught.
type expectedError struct {
	file string
	line int
	msg  string
}

func (e expectedError) String() string { return fmt.Sprintf("%s:%d %q", e.file, e.line, e.msg) }

var errorLineRE = regexp.MustCompile(`^error (\S+):(\d+) (".*")$`)

// parseErrors reads the `error` lines of an archive's comment. A line of
// prose starting with the word is prose: the directive is the whole line.
func parseErrors(comment string) ([]expectedError, error) {
	var out []expectedError
	for raw := range strings.SplitSeq(comment, "\n") {
		m := errorLineRE.FindStringSubmatch(strings.TrimSpace(raw))
		if m == nil {
			continue
		}
		line, _ := strconv.Atoi(m[2])
		msg, err := strconv.Unquote(m[3])
		if err != nil {
			return nil, fmt.Errorf("%q: the message is not a quoted string: %v", raw, err)
		}
		out = append(out, expectedError{file: m[1], line: line, msg: msg})
	}
	return out, nil
}

// checkErrors checks the archive's package and holds the errors it reports
// to want.
func checkErrors(t *testing.T, src map[string][]byte, platforms []string, want []expectedError) {
	t.Helper()
	fsys := fstest.MapFS{}
	for name, data := range src {
		fsys[name] = &fstest.MapFile{Data: data}
	}
	doc, err := build.ParsePackageFS(fsys)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var targets []ir.StaticTarget
	for _, plat := range platforms {
		lang, plat, err := build.ResolveLangPlat("", plat)
		if err != nil {
			t.Fatalf("targets: %v", err)
		}
		targets = append(targets, ir.StaticTarget{Platform: plat, Language: lang})
	}
	var got []ir.Diagnostic
	_, err = build.Check(doc, build.CheckConfig{
		Dir:        ".",
		FS:         fsys,
		Resolver:   build.NewFSResolver(fsys),
		IsMain:     true,
		Targets:    targets,
		Errors:     func(d ir.Diagnostic) { got = append(got, d) },
		LibSources: libSources(t, src),
	})
	if err == nil {
		t.Fatalf("the check passed; the archive's error lines say it fails with %v", want)
	}
	if len(got) == 0 {
		// Refused before the checker ran -- an unavailable platform, a
		// manifest -- which no error line can name.
		t.Fatalf("check: %v", err)
	}
	matched := make([]bool, len(got))
	for _, w := range want {
		found := false
		for i, d := range got {
			if !matched[i] && sameFile(d.Pos.File, w.file) && d.Pos.Line == w.line && strings.Contains(d.Msg, w.msg) {
				matched[i], found = true, true
				break
			}
		}
		if !found {
			t.Errorf("no error %s; the check reported:%s", w, listDiagnostics(got))
		}
	}
	for i, d := range got {
		if !matched[i] {
			t.Errorf("an error no line names: %s", d.Error())
		}
	}
}

func listDiagnostics(ds []ir.Diagnostic) string {
	var b strings.Builder
	for _, d := range ds {
		fmt.Fprintf(&b, "\n  %s", d.Error())
	}
	return b.String()
}

// sameFile reports whether a diagnostic's file is the archive's file named.
// A package an import reaches names its files by their base name alone, so
// `a/a.sngl` is reported as `a.sngl`.
func sameFile(reported, named string) bool {
	if strings.Contains(reported, "/") {
		return reported == named
	}
	return reported == path.Base(named)
}

// libPrefix holds the library packages an archive declares: the files of
// `sngl/<path>/` are `sngl:<path>`, which a program imports as it would one
// of the repository's own, and they are checked in the library's tier.
const libPrefix = "sngl/"

// libSources parses each library package the archive declares.
func libSources(t *testing.T, src map[string][]byte) map[string][]*ast.Document {
	t.Helper()
	var out map[string][]*ast.Document
	for _, name := range sortedKeys(src) {
		rest, ok := strings.CutPrefix(name, libPrefix)
		if !ok || !strings.HasSuffix(name, ".sngl") {
			continue
		}
		dir := path.Dir(rest)
		if dir == "." {
			t.Fatalf("%s: a library package is a directory under sngl/", name)
		}
		doc, err := parser.Parse(path.Base(name), src[name])
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if out == nil {
			out = map[string][]*ast.Document{}
		}
		out[dir] = append(out[dir], doc)
	}
	return out
}

// hasLibSources reports whether the archive declares a library package.
func hasLibSources(src map[string][]byte) bool {
	for name := range src {
		if strings.HasPrefix(name, libPrefix) {
			return true
		}
	}
	return false
}
