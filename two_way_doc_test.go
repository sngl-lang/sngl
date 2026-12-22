package sngl_test

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/lib"
)

var (
	twoWayClaim = regexp.MustCompile("(both )?two-way( bound `(\\w+)`)?")
	docName     = regexp.MustCompile("`:?(\\w+)`")
)

// twoWayClaims is the props doc says are two-way: the one it names right after
// saying so, or else the last it named before, two of them for "both two-way".
// ok is false where a claim names none.
func twoWayClaims(doc string, props map[string]bool) (names []string, ok bool) {
	for _, at := range twoWayClaim.FindAllStringSubmatchIndex(doc, -1) {
		if at[6] >= 0 {
			names = append(names, doc[at[6]:at[7]])
			continue
		}
		want := 1
		if at[2] >= 0 {
			want = 2
		}
		var found []string
		before := docName.FindAllStringSubmatch(doc[:at[0]], -1)
		for _, m := range slices.Backward(before) {
			if _, isProp := props[m[1]]; isProp && len(found) < want && !slices.Contains(found, m[1]) {
				found = append(found, m[1])
			}
		}
		if len(found) < want {
			return nil, false
		}
		names = append(names, found...)
	}
	return names, true
}

func TestTwoWayDocsNameTwoWayProps(t *testing.T) {
	files, err := fs.Glob(lib.FS, "ui/*.sngl")
	if err != nil {
		t.Fatal(err)
	}
	claims := 0
	for _, path := range files {
		src, err := fs.ReadFile(lib.FS, path)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := parser.Parse(path, src)
		if err != nil {
			t.Fatal(err)
		}
		var comment []string
		end := 0
		for _, stmt := range doc.Stmts {
			if c, ok := stmt.(*ast.Comment); ok {
				if c.Pos.Line != end+1 {
					comment = nil
				}
				comment = append(comment, strings.TrimSpace(strings.TrimPrefix(c.Text, "//")))
				end = c.Pos.Line
				continue
			}
			comp, ok := stmt.(*ast.ComponentDecl)
			if !ok {
				comment = nil
				continue
			}
			props := map[string]bool{}
			for _, p := range comp.Props.Props {
				if p, ok := p.(ast.Param); ok {
					props[p.Name] = p.Bidirectional
				}
			}
			names, ok := twoWayClaims(strings.Join(comment, " "), props)
			if !ok {
				t.Errorf("%s: %s's doc says a prop is two-way and names none", path, comp.Name)
			}
			for _, name := range names {
				claims++
				if !props[name] {
					t.Errorf("%s: %s's doc says `%s` is two-way, and it is not declared `:%s`", path, comp.Name, name, name)
				}
			}
			comment = nil
		}
	}
	if claims == 0 {
		t.Error("no doc in lib/ui claims a two-way prop; the scan is reading the wrong thing")
	}
	t.Logf("%d claims", claims)
}
