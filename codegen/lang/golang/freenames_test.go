package golang

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	emittedDecl      = regexp.MustCompile(`((?:[a-z]\w*, )*[a-z]\w*) :=|\b(?:var|const|type|func) ([a-z]\w*)\b`)
	emittedParams    = regexp.MustCompile(`func(?: \([^)]*\))? ?\w*\(([^)]*)\)`)
	emittedQualifier = regexp.MustCompile(`(?:^|[^\w.")])([a-z]\w*)\.[A-Z]`)
	emittedImport    = regexp.MustCompile(`^(?:[\w-]+\.[\w.-]+|encoding|image|io|math|net|os|text|unicode)/[\w./-]+$`)
	emittedParam     = regexp.MustCompile(`^([a-z]\w*)(?: |$)`)
)

// TestEmitterNamesHoldsWhatTheGeneratorsWrite reads the names the Go
// generators' own string literals declare or qualify by: a program's function
// called one of them would be shadowed by it.
func TestEmitterNamesHoldsWhatTheGeneratorsWrite(t *testing.T) {
	missing := map[string]string{}
	for _, dir := range []string{".", "../../platform/fyne", "../../platform/bubbletea", "../../platform/gtk4", "../../platform/win32"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			note := func(name string) {
				if name != "_" && !strings.Contains(name, "__") && !strings.HasPrefix(name, "sngl") && !token.IsKeyword(name) && !emitterNames[name] {
					missing[name] = path
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if _, own := n.(*ast.ImportSpec); own {
					return false
				}
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					return true
				}
				if emittedImport.MatchString(s) {
					note(goAliasFor(s))
				}
				for _, m := range emittedDecl.FindAllStringSubmatch(s, -1) {
					for name := range strings.SplitSeq(m[1]+m[2], ", ") {
						note(name)
					}
				}
				for _, m := range emittedParams.FindAllStringSubmatch(s, -1) {
					for p := range strings.SplitSeq(m[1], ", ") {
						if m := emittedParam.FindStringSubmatch(p); m != nil {
							note(m[1])
						}
					}
				}
				for _, m := range emittedQualifier.FindAllStringSubmatch(s, -1) {
					note(m[1])
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	names := []string{}
	for name := range missing {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		t.Errorf("emitterNames lacks %q, which %s writes", name, missing[name])
	}
}
