package sngl_test

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/internal/testutil"
)

// TestParseErrorDirectives evaluates every // ERROR(parse) directive in
// testdata/.
//
// Nothing did before: TestParseTestdata skips a file carrying one, the checker
// harness skips it too, and no third reader existed -- so a fixture asserting a
// parse error asserted that the file was skipped. Each directive names a
// message and sits on the line that should produce it, and both halves are
// checked here.
//
// And whatever a fixture expects, the parser reports it without panicking: a
// builder reading past the end of a tree recovery cut short surfaced as
// "parser panic: index out of range" beside the real errors, which a
// directive's substring still matched.
func TestParseErrorDirectives(t *testing.T) {
	matches, err := filepath.Glob(filepath.Join("testdata", "*.sngl"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	found := 0
	for _, path := range matches {
		dirs, err := testutil.ParseDirectives(path)
		if err != nil {
			t.Fatalf("%s: directives: %v", path, err)
		}
		want := testutil.Filter(dirs, "parse")
		if len(want) == 0 {
			continue
		}
		found++
		name := strings.TrimSuffix(filepath.Base(path), ".sngl")
		t.Run(name, func(t *testing.T) {
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			_, perr := parser.Parse(filepath.Base(path), src)
			if perr == nil {
				t.Fatalf("parsed without error; %d ERROR(parse) directive(s) expected one", len(want))
			}
			got := perr.Error()
			if strings.Contains(got, "parser panic") {
				t.Errorf("the parser panicked: %s", got)
			}
			for _, d := range want {
				if !strings.Contains(got, d.Substring) {
					t.Errorf("line %d: error does not contain %q\n  got: %s", d.Pos(), d.Substring, got)
				}
				// Where the diagnostic lands is part of what the fixture
				// asserts: an error reported somewhere else is a different
				// error than the one the fixture is about.
				at := ":" + strconv.Itoa(d.Pos()) + ":"
				if d.AtCol != 0 {
					at += strconv.Itoa(d.AtCol)
				}
				if !strings.Contains(got, at) {
					t.Errorf("error is not reported at %s\n  got: %s", strings.Trim(at, ":"), got)
				}
			}
		})
	}
	if found == 0 {
		t.Fatal("no ERROR(parse) directives found; this test asserts nothing")
	}
	t.Logf("evaluated %d fixture(s)", found)
}
