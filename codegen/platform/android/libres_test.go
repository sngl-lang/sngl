package android

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

// aar writes an AAR holding files at dir/name.
func aar(t *testing.T, dir, name string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	for n, body := range files {
		e, err := w.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		e.Write([]byte(body))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// A library's resources are all of them -- its layouts and drawables as its
// values -- and each library's stay its own, so two that name one resource
// are an overlay to link and not one table that defines it twice.
func TestExtractLibraryResources(t *testing.T) {
	src, into := t.TempDir(), t.TempDir()
	a := aar(t, src, "a-1.0.aar", map[string]string{
		"res/values/values.xml":   "<resources><color name=\"c\">#111</color></resources>",
		"res/layout/a_view.xml":   "<View/>",
		"res/values-v21/vals.xml": "<resources/>",
		"classes.jar":             "x",
	})
	b := aar(t, src, "b-1.0.aar", map[string]string{
		"res/values/values.xml": "<resources><color name=\"c\">#222</color></resources>",
	})
	none := aar(t, src, "c-1.0.aar", map[string]string{"classes.jar": "x"})

	dirs, err := extractLibraryResources([]string{a, b, none}, into)
	if err != nil {
		t.Fatal(err)
	}
	if len(dirs) != 2 {
		t.Fatalf("dirs = %v, want one for each library that has resources", dirs)
	}
	for _, p := range []string{
		filepath.Join(dirs[0], "values", "values.xml"),
		filepath.Join(dirs[0], "layout", "a_view.xml"),
		filepath.Join(dirs[0], "values-v21", "vals.xml"),
		filepath.Join(dirs[1], "values", "values.xml"),
	} {
		if !fileExists(p) {
			t.Errorf("%s was not extracted", p)
		}
	}
	if dirs[0] == dirs[1] {
		t.Errorf("both libraries share %s", dirs[0])
	}
}

// A path that climbs out of res/ is not written.
func TestExtractLibraryResourcesStaysInside(t *testing.T) {
	src, into := t.TempDir(), t.TempDir()
	a := aar(t, src, "a-1.0.aar", map[string]string{"res/../../evil.xml": "x"})
	if _, err := extractLibraryResources([]string{a}, into); err == nil {
		t.Fatal("a path outside res/ was accepted")
	}
}
