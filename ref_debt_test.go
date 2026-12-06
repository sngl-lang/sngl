package sngl_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/testinputs"
)

// rawReads is how many times each tree reads a reference as stored
// (ir.Ref.Raw) rather than under a view (ir.Ref.In). Every one after the
// check is a read that has yet to be handed the build it reads for, and a
// body a build shares cannot be read that way: the count only goes down.
// Lower a number here in the change that removes the reads.
//
// The checker and the ir package make the IR and run before any build; the
// interpreter binds parameters by the pointers the IR it is handed holds.
// Theirs are not counted.
var rawReads = map[string]int{
	"internal/lower":    635,
	"internal/optimize": 67,
	"internal/build":    27,
	"codegen":           503,
}

var rawRead = regexp.MustCompile(`\.(Func|Component|Sym|Def|Ref|Via|Family|Record|RecordOf)\.Raw\b`)

func TestRawReferenceReadsOnlyFall(t *testing.T) {
	for dir, budget := range rawReads {
		testinputs.Tree(t, dir)
		n := 0
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			n += len(rawRead.FindAll(src, -1))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case n > budget:
			t.Errorf("%s reads a reference as stored %d times, %d more than recorded: read it under the build's package (ref.In(pkg))", dir, n, n-budget)
		case n < budget:
			t.Errorf("%s reads a reference as stored %d times, down from %d: record the new count in rawReads", dir, n, budget)
		}
	}
}
