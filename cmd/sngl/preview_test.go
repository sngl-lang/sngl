package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func previewTargets(t *testing.T, src string) []string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "app.sngl")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &previewServer{sourceFile: file, sourceDir: filepath.Dir(file), clients: map[chan struct{}]struct{}{}}
	if err := s.recompile(); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	s.handleTargets(rec, httptest.NewRequest("GET", "/targets", nil))
	var resp struct {
		Targets []struct{ Platform, Lang string }
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, tg := range resp.Targets {
		got = append(got, tg.Platform+"/"+tg.Lang)
	}
	return got
}

func TestPreviewTargetsAreTheProgramsOutputs(t *testing.T) {
	got := previewTargets(t, `import html "sngl:platform/html"
import ui "sngl:ui"

html.site {
    ui.window {
        ui.text(value="hi")
    }
}
`)
	if len(got) != 1 || got[0] != "html/none" {
		t.Errorf("targets = %v, want [html/none]", got)
	}
}

func TestPreviewTargetsWithoutOutputAreEveryTarget(t *testing.T) {
	got := previewTargets(t, `import ui "sngl:ui"

ui.app {
    ui.text(value="hi")
}
`)
	if len(got) < 2 {
		t.Errorf("targets = %v, want every platform's", got)
	}
	if slices.Contains(got, "fyne/none") {
		t.Errorf("targets = %v: fyne generates nothing in none", got)
	}
}
