package codegen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildDir_StableAcrossCalls(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	first, release, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	release()

	second, release2, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	defer release2()

	if first != second {
		t.Errorf("same key gave different dirs:\n  %s\n  %s", first, second)
	}
}

func TestBuildDir_DistinctKeys(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	a, relA, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	defer relA()
	b, relB, err := BuildDir("unit", "beta")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	defer relB()

	if a == b {
		t.Errorf("distinct keys shared dir %s", a)
	}
}

// A second holder of the same key must get its own directory, so two
// concurrent builds never write over each other.
func TestBuildDir_ConcurrentHoldersGetSeparateSlots(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	held, relHeld, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	defer relHeld()

	other, relOther, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	defer relOther()

	if held == other {
		t.Errorf("second holder reused the locked dir %s", held)
	}
}

// The path is reused but its contents are not: stale output from a
// previous build must never leak into the next one.
func TestBuildDir_EmptiesContents(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	dir, release, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale.go"), []byte("package x"), 0o644); err != nil {
		t.Fatal(err)
	}
	release()

	again, release2, err := BuildDir("unit", "alpha")
	if err != nil {
		t.Fatalf("BuildDir: %v", err)
	}
	defer release2()

	if _, err := os.Stat(filepath.Join(again, "stale.go")); !os.IsNotExist(err) {
		t.Errorf("stale.go survived into the reused dir (err = %v)", err)
	}
}

func TestWorkDir_GoesWithItsHolder(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	a, release, err := WorkDir("unit")
	if err != nil {
		t.Fatal(err)
	}
	b, releaseB, err := WorkDir("unit")
	if err != nil {
		t.Fatal(err)
	}
	defer releaseB()
	if a == b {
		t.Errorf("two holders share %s", a)
	}
	if want := filepath.Join(SnglCacheDir(), "build", "unit"); filepath.Dir(a) != want {
		t.Errorf("%s is not in %s", a, want)
	}
	release()
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Errorf("%s outlived its holder (err = %v)", a, err)
	}
}

// A directory in the system's temp directory is found by nothing that clears
// SNGL's files: not `sngl pkg cache clear`, nor the sweep of old builds.
func TestWorkDirectoriesAreUnderTheCache(t *testing.T) {
	allowed := map[string]string{
		"internal/headless/headless.go": "holds a socket, whose path has a length limit",
		"internal/testsql/testsql.go":   "holds a socket, whose path has a length limit",
		"internal/cmd/docsgen/main.go":  "a tool of this repository's own",
	}
	for _, root := range []string{"cmd", "codegen", "internal", "docs", "lib"} {
		err := filepath.WalkDir(filepath.Join("..", root), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || filepath.Ext(path) != ".go" || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			name := filepath.ToSlash(strings.TrimPrefix(path, ".."+string(filepath.Separator)))
			if strings.Contains(string(src), `os.MkdirTemp("",`) && allowed[name] == "" {
				t.Errorf("%s makes a directory in the system's temp directory; take one from codegen.WorkDir", name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
