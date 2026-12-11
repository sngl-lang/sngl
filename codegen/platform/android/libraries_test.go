package android

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenresolve"
	"duckfam.us/sngl/ir"
)

const (
	sumA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sumB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func declared(coord, sum string) ir.AndroidLibrary {
	return ir.AndroidLibrary{Coord: coord, SHA256: sum}
}

func names(libs []androidtc.Lib) string {
	var out []string
	for _, l := range libs {
		out = append(out, l.Group+":"+l.Module+":"+l.Version+"="+l.SHA256[:1])
	}
	return strings.Join(out, " ")
}

// TestSelectLibraries takes, of the libraries a program declares, the
// highest version of each module and the hash written beside that version,
// and leaves the toolchain's own where it is as high: resolving is choosing
// among what is written, and nothing is asked of a repository.
func TestSelectLibraries(t *testing.T) {
	base := []androidtc.Lib{{Group: "g", Module: "kept", Version: "1.4.0", SHA256: sumB}, {Group: "g", Module: "raised", Version: "1.2.0", SHA256: sumB}}
	got, err := selectLibraries(base, []ir.AndroidLibrary{
		declared("g:x:1.2.0", sumB),
		declared("g:x:1.10.0", sumA),
		declared("g:x:1.10.0", ""), // a library's own entry, hashed by the program's
		declared("g:kept:1.3.0", ""),
		declared("g:raised:1.5.0", sumA),
		declared("g:lower:1.0.0", ""), // not the one built with, so its hash is not asked for
		declared("g:lower:1.1.0", sumA),
		declared("g:root:3.0.0", ir.NoLibraryFile), // names the libraries beside it, and has no file
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "g:lower:1.1.0=a g:raised:1.5.0=a g:x:1.10.0=a"; names(got) != want {
		t.Fatalf("selected %q, want %q", names(got), want)
	}
}

func TestSelectLibrariesDeclines(t *testing.T) {
	base := []androidtc.Lib{{Group: "g", Module: "tc", Version: "1.4.0", SHA256: sumB}}
	for want, libs := range map[string][]ir.AndroidLibrary{
		`android.library(coord="g:x:1.0") has no sha256: import the library with maven:, which writes it, or write beside the coordinate the SHA-256 of the .aar or .jar the repository serves for it`: {declared("g:x:1.0", "")},
		`android.library(coord="g:x"): a coordinate is group:artifact:version`:            {declared("g:x", sumA)},
		`android.library(coord="g:x:1.0"): "abc" is not a SHA-256`:                        {declared("g:x:1.0", "abc")},
		`android.library(coord="g:x:1.0") is written with two different sha256`:           {declared("g:x:1.0", sumA), declared("g:x:1.0", sumB)},
		`g:x is declared at 1.0 and at 2.1: a different major version`:                    {declared("g:x:1.0", sumA), declared("g:x:2.1", sumA)},
		`g:tc is 1.4.0 in the toolchain and declared at 2.0.0: a different major version`: {declared("g:tc:2.0.0", sumA)},
		`android.library(coord="../e:x:1.0"): "../e" is not a group`:                      {declared("../e:x:1.0", sumA)},
	} {
		_, err := selectLibraries(base, libs)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	// guava's stand-in is the move its publisher means.
	if _, err := selectLibraries(nil, []ir.AndroidLibrary{declared("com.google.guava:listenablefuture:1.0", sumA), declared("com.google.guava:listenablefuture:9999.0-empty-to-avoid-conflict-with-guava", sumA)}); err != nil {
		t.Errorf("the stand-in is refused: %v", err)
	}
}

// TestFetchDeclaredLib finds a library written as a coordinate and a hash:
// the file is the aar or the jar, in whichever repository has it, that the
// hash is of.
func TestFetchDeclaredLib(t *testing.T) {
	body := "jar of x"
	sum := sha256.Sum256([]byte(body))
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/second/g/h/x/1.0/x-1.0.jar" {
			w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	saved := mavenresolve.Repos
	mavenresolve.Repos = []string{srv.URL + "/first/", srv.URL + "/second/"}
	defer func() { mavenresolve.Repos = saved }()

	dir := t.TempDir()
	lib := androidtc.Lib{Group: "g.h", Module: "x", Version: "1.0", SHA256: hex.EncodeToString(sum[:])}
	dest, err := locateLib(lib, dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Ext(dest) != ".jar" {
		t.Fatalf("found %s, want the jar", dest)
	}
	if data, _ := os.ReadFile(dest); string(data) != body {
		t.Fatalf("it holds %q", data)
	}
	before := hits
	if again, err := locateLib(lib, dir); err != nil || again != dest || hits != before {
		t.Fatalf("a second look asked again: %s, %v, %d requests", again, err, hits-before)
	}

	lib.SHA256 = sumA
	if _, err := locateLib(lib, t.TempDir()); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("a file of another hash: %v", err)
	}
}

// TestFetchMavenChecksAFileFound holds a library's file already on disk to
// its hash before a maven: import reads it, and fetches the right one in its
// place: one kept there by anyone is otherwise read as the library.
func TestFetchMavenChecksAFileFound(t *testing.T) {
	body := "jar of x"
	sum := sha256.Sum256([]byte(body))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/g/h/x/1.0/x-1.0.jar" {
			w.Write([]byte(body))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	saved := mavenresolve.Repos
	mavenresolve.Repos = []string{srv.URL + "/"}
	defer func() { mavenresolve.Repos = saved }()
	t.Setenv("HOME", t.TempDir())

	dir := filepath.Join(toolchainCacheDir(), "maven-libs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(dir, "g.h.x-1.0.jar")
	if err := os.WriteFile(planted, []byte("not the library"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := androidtc.Lib{Group: "g.h", Module: "x", Version: "1.0", SHA256: hex.EncodeToString(sum[:])}
	got, err := fetchMaven(lib)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(got); string(data) != body {
		t.Fatalf("read %s holding %q, want the library's file", got, data)
	}
}
