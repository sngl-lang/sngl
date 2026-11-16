package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/testinputs"
)

// recordWebsiteInputs tells go test what building website.sngl reads, all of
// it through `go tool sngl`: the compiler, the two Go packages the site
// evaluates, and the files it imports.
func recordWebsiteInputs(t *testing.T, repoRoot string) {
	t.Helper()
	testinputs.Packages(t, repoRoot, "./cmd/sngl", "./docs", "./docs/lookup")
	testinputs.Tree(t, "website.sngl", "public", "internal/playground/assets", "lib/snapshots", "internal/docui", "docs")
}

// TestWebsiteProducesContent is a sanity check that compiling website.sngl
// emits real page content — not just the nav sidebar. The site's body is
// driven by go: imports (docs.ComponentsByTier etc.) that are evaluated by
// compiling those packages to wasm; if that evaluation breaks, the sidebar
// (also data-driven) can still render while every page body comes up empty.
// This test guards against that whole-site-goes-blank regression.
func TestWebsiteProducesContent(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "website.sngl")); err != nil {
		t.Fatalf("website.sngl not found at repo root %s: %v", repoRoot, err)
	}

	out := t.TempDir()
	cmd := exec.Command("go", generateArgs("website.sngl", out)...)
	cmd.Dir = repoRoot
	recordWebsiteInputs(t, repoRoot)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building website.sngl failed: %v\n%s", err, combined)
	}

	page := filepath.Join(out, "components", "index.html")
	data, err := os.ReadFile(page)
	if err != nil {
		t.Fatalf("reading generated %s: %v", page, err)
	}
	html := string(data)

	// Static body text from PageLayout's slot — present even with empty data.
	if !strings.Contains(html, "a first application reaches for") {
		t.Error("components/index.html missing static page body text")
	}
	// The link on to the full listing, which is where the curated set stops.
	if !strings.Contains(html, "/docs/sngl/ui/index.html") {
		t.Error("components/index.html does not link on to sngl:ui")
	}
	// Data-driven body content from the go: `curated` const. Its absence is
	// the "sidebar renders but content missing" symptom: the sidebar uses
	// NavItem/NavGroup, only the page body emits component-card.
	if !strings.Contains(html, "component-card") {
		t.Error("components/index.html has no data-driven content (component cards) — page body is empty")
	}
	// The site's stylesheet (declared via output { none { html(stylesheet=...) } })
	// must be linked. It was lost when CLI --platform/--language flags discarded the
	// declared output options.
	if !strings.Contains(html, `rel="stylesheet"`) {
		t.Error("components/index.html has no <link rel=\"stylesheet\"> — site CSS dropped")
	}

	// The md: importer drops an html block, so the marker injectDownloads
	// replaces has to reach the page some other way.
	install, err := os.ReadFile(filepath.Join(out, "learn", "installation.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(install), downloadsMarker) {
		t.Errorf("learn/installation.html has no %s for the download table", downloadsMarker)
	}
}

// TestWebsiteTypeChecks is the cheap half of TestWebsiteProducesContent: it
// stops at the checker, so a type error is reported at once rather than after
// the full build.
func TestWebsiteTypeChecks(t *testing.T) {
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// The platform must be named: a `platform html { ... }` body is checked
	// against the html package only when html is a target of the build.
	cmd := exec.Command("go", "tool", "sngl", "dump", "--stage", "checked",
		"--platform", "html", "--language", "none", "website.sngl")
	cmd.Dir = repoRoot
	recordWebsiteInputs(t, repoRoot)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("website.sngl does not type-check against the html platform: %v\n%s", err, combined)
	}
}
