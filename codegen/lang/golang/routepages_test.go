package golang

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

func TestSharePages(t *testing.T) {
	big := strings.Repeat("x", sharedPageSize)
	head, script := "head "+big+"\n", "a\nb\na\n"+big+"\nb\n"
	pages := []string{
		head + "one\n" + script + "end one",
		head + "two\ntwo\n" + script + "end two",
		head + script + "end three",
	}
	shared, parts := sharePages(pages)
	if len(shared) != 2 {
		t.Fatalf("shared %d runs, want the head and the script", len(shared))
	}
	for i, page := range pages {
		var got strings.Builder
		for _, p := range parts[i] {
			if p.shared >= 0 {
				got.WriteString(shared[p.shared])
			} else {
				got.WriteString(p.text)
			}
		}
		if got.String() != page {
			t.Errorf("page %d was put back together wrong", i)
		}
	}
	if shared, parts := sharePages(pages[:1]); len(shared) != 0 || parts[0][0].text != pages[0] {
		t.Error("a page alone shares nothing")
	}
}

func TestGoText(t *testing.T) {
	for _, s := range []string{"", "a", "a\nb", "a\n`b`\n", "a\r\nb", "\ufeff\n", "a\n\xff"} {
		tv, err := types.Eval(token.NewFileSet(), nil, token.NoPos, goText(s))
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if got := constant.StringVal(tv.Value); got != s {
			t.Errorf("goText(%q) reads back as %q", s, got)
		}
	}
}
