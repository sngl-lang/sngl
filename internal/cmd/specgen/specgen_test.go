package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/testinputs"
)

// Pins the committed generated regions to the grammar: nothing else notices
// when sngl.ebnf changes and specgen is not re-run. mdox runs too, because it
// reflows what the generator writes.
func TestSpecificationIsGenerated(t *testing.T) {
	root := repoRoot()
	spec := filepath.Join(root, "docs", "reference", "specification.md")
	want, err := os.ReadFile(spec)
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir(): mdox refuses a file outside its anchor (the repo root),
	// and not under docs/ either — TestDocSNGLBlocks enumerates that tree and
	// raced with the transient file.
	dir := testinputs.Beside(t, "scratch", "specgen-check-")
	tmp := filepath.Join(dir, "specification.md")
	if err := os.WriteFile(tmp, want, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := generate(root, tmp); err != nil {
		t.Fatalf("generate: %v", err)
	}
	got, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("docs/reference/specification.md is stale; run `go run ./internal/cmd/specgen`")
	}
}

// A production no section lists is missing from the published grammar, and a
// listed one the grammar dropped leaves a reference to nothing; neither
// changes a region, so TestSpecificationIsGenerated sees neither.
func TestEveryProductionHasASection(t *testing.T) {
	root := repoRoot()
	listed := map[string]int{}
	for _, sec := range sections {
		for _, name := range sec.rules {
			listed[name]++
		}
	}
	for name, n := range listed {
		if n > 1 {
			t.Errorf("%s is listed %d times", name, n)
		}
	}
	for _, p := range parseEBNF(filepath.Join(root, "internal", "parser", "sngl.ebnf")) {
		if tokenRE.FindString(p.name) == p.name {
			continue
		}
		if listed[p.name] == 0 {
			t.Errorf("%s is in sngl.ebnf and in no section of the spec's grammar; add it to one in sections", p.name)
		}
		delete(listed, p.name)
		for _, tok := range tokenRE.FindAllString(p.body, -1) {
			if _, ok := tokenReplacements[tok]; !ok {
				t.Errorf("%s names the token %s, which tokenReplacements does not spell", p.name, tok)
			}
		}
	}
	for name := range listed {
		t.Errorf("sections lists %s, which sngl.ebnf does not declare", name)
	}

	spec, err := os.ReadFile(filepath.Join(root, "docs", "reference", "specification.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range sections {
		if !strings.Contains(string(spec), "<!-- BEGIN GENERATED: grammar-"+sec.slug+" -->") {
			t.Errorf("the spec shows section %s only in its appendix", sec.slug)
		}
	}
}
