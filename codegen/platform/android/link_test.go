package android

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeAapt2 writes a shell script standing in for aapt2: compile succeeds,
// and each link runs body, which sees $n, how many links have run.
func fakeAapt2(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "aapt2")
	src := `#!/bin/sh
if [ "$1" = compile ]; then exit 0; fi
count="` + filepath.Join(dir, "links") + `"
echo x >> "$count"
n=$(wc -l < "$count")
` + body
	if err := os.WriteFile(script, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func linkFixture(t *testing.T) (manifest, resDir, outDir string) {
	t.Helper()
	dir := t.TempDir()
	manifest = filepath.Join(dir, "AndroidManifest.xml")
	resDir = filepath.Join(dir, "res")
	outDir = filepath.Join(dir, "out")
	for _, d := range []string{filepath.Join(resDir, "values-night"), outDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(resDir, "values-night", "colors.xml"), []byte("<resources/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	return manifest, resDir, outDir
}

// A diagnostic aapt2 prefixes with the manifest's path is the manifest's, and
// removing the program's resources does not help it.
func TestLinkManifestErrorDeletesNothing(t *testing.T) {
	manifest, resDir, outDir := linkFixture(t)
	aapt2 := fakeAapt2(t, `echo "`+manifest+`:12: error: resource bool/missing not found." >&2
exit 1
`)
	err := linkResources(aapt2, manifest, resDir, outDir, []string{"link"})
	if err == nil {
		t.Fatal("linkResources succeeded")
	}
	if !strings.Contains(err.Error(), "aapt2 rejected ") || !strings.Contains(err.Error(), manifest) {
		t.Errorf("error = %v, want it to say aapt2 rejected %s", err, manifest)
	}
	if _, statErr := os.Stat(filepath.Join(resDir, "values-night", "colors.xml")); statErr != nil {
		t.Errorf("res/values-night/colors.xml was removed: %v", statErr)
	}
}

// Any other failure is one retry without the versioned values.
func TestLinkResourceErrorRetries(t *testing.T) {
	manifest, resDir, outDir := linkFixture(t)
	aapt2 := fakeAapt2(t, `if [ "$n" = 1 ]; then echo "error: failed linking references." >&2; exit 1; fi
exit 0
`)
	if err := linkResources(aapt2, manifest, resDir, outDir, []string{"link"}); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(resDir, "values-night")); !os.IsNotExist(statErr) {
		t.Errorf("res/values-night survived the retry: %v", statErr)
	}
}
