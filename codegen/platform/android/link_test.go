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

func linkFixture(t *testing.T) (manifest, resDir string) {
	t.Helper()
	dir := t.TempDir()
	manifest = filepath.Join(dir, "AndroidManifest.xml")
	resDir = filepath.Join(dir, "res")
	if err := os.MkdirAll(filepath.Join(resDir, "values-night"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resDir, "values-night", "colors.xml"), []byte("<resources/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	return manifest, resDir
}

// A diagnostic aapt2 prefixes with the manifest's path is the manifest's, and
// removing the program's resources does not help it.
func TestLinkManifestErrorDeletesNothing(t *testing.T) {
	manifest, resDir := linkFixture(t)
	aapt2 := fakeAapt2(t, `echo "`+manifest+`:4: error: resource bool/missing (aka test.x:bool/missing) not found." >&2
echo "error: failed processing manifest." >&2
exit 1
`)
	err := linkResources(aapt2, manifest, []string{"link"})
	if err == nil {
		t.Fatal("linkResources succeeded")
	}
	if !strings.Contains(err.Error(), "aapt2 rejected ") || !strings.Contains(err.Error(), manifest) {
		t.Errorf("error = %v, want it to say aapt2 rejected %s", err, manifest)
	}
	if strings.Contains(err.Error(), "exit status") {
		t.Errorf("error = %v, want aapt2's own output after the colon, not the exit status", err)
	}
	if !strings.Contains(err.Error(), "resource bool/missing (aka test.x:bool/missing) not found.") {
		t.Errorf("error = %v, want aapt2's output", err)
	}
	if _, statErr := os.Stat(filepath.Join(resDir, "values-night", "colors.xml")); statErr != nil {
		t.Errorf("res/values-night/colors.xml was removed: %v", statErr)
	}
}

// A manifest diagnostic aapt2 prints without the path -- its closing line --
// is the manifest's too.
func TestLinkManifestErrorWithoutPath(t *testing.T) {
	manifest, resDir := linkFixture(t)
	aapt2 := fakeAapt2(t, `echo "error: failed processing manifest." >&2
exit 1
`)
	err := linkResources(aapt2, manifest, []string{"link"})
	if err == nil || !strings.Contains(err.Error(), "aapt2 rejected "+manifest) {
		t.Fatalf("error = %v, want aapt2 rejected %s", err, manifest)
	}
	if _, statErr := os.Stat(filepath.Join(resDir, "values-night", "colors.xml")); statErr != nil {
		t.Errorf("res/values-night/colors.xml was removed: %v", statErr)
	}
}

// A resource error that mentions a library's AndroidManifest.xml is not the
// program's manifest's: it is reported as aapt2 said it, once, with nothing
// removed.
func TestLinkLibraryManifestPathIsReported(t *testing.T) {
	manifest, resDir := linkFixture(t)
	const line = "/out/libres/x/AndroidManifest.xml:3: error: failed merging AndroidManifest.xml reference."
	aapt2 := fakeAapt2(t, `echo "`+line+`" >&2
exit 1
`)
	err := linkResources(aapt2, manifest, []string{"link"})
	if err == nil || !strings.Contains(err.Error(), line) {
		t.Fatalf("error = %v, want it to hold %q", err, line)
	}
	if strings.Contains(err.Error(), "aapt2 rejected") {
		t.Errorf("error = %v, want no aapt2 rejected: it is a library's manifest", err)
	}
	assertLinkedOnce(t, aapt2, resDir)
}

// Any other failure is reported as it is, after one link, with nothing
// removed: every default app links its res/values-night/themes.xml, which a
// retry without res/values-* dropped without a word.
func TestLinkFailureDeletesNothing(t *testing.T) {
	manifest, resDir := linkFixture(t)
	aapt2 := fakeAapt2(t, `echo "error: failed linking references." >&2
exit 1
`)
	err := linkResources(aapt2, manifest, []string{"link"})
	if err == nil || !strings.Contains(err.Error(), "error: failed linking references.") {
		t.Fatalf("error = %v, want aapt2's failed linking references.", err)
	}
	assertLinkedOnce(t, aapt2, resDir)
}

// assertLinkedOnce says the fake aapt2 linked once and the program's
// res/values-night/colors.xml is still there.
func assertLinkedOnce(t *testing.T, aapt2, resDir string) {
	t.Helper()
	links, err := os.ReadFile(filepath.Join(filepath.Dir(aapt2), "links"))
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(links), "x\n"); n != 1 {
		t.Errorf("aapt2 linked %d times, want once", n)
	}
	if _, statErr := os.Stat(filepath.Join(resDir, "values-night", "colors.xml")); statErr != nil {
		t.Errorf("res/values-night/colors.xml was removed: %v", statErr)
	}
}
