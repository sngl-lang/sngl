package android

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenpkg"
	"duckfam.us/sngl/internal/androidtc/mavenresolve"
)

const hex64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestParseMavenURI(t *testing.T) {
	for _, tc := range []struct {
		uri  string
		want mavenURI
	}{
		{"g:a:1.0", mavenURI{Coord: "g:a:1.0"}},
		{"g:a:1.0?jvm=true#" + hex64, mavenURI{Coord: "g:a:1.0", JVM: true, Hash: hex64}},
		{"g:a:1.0?jvm=false", mavenURI{Coord: "g:a:1.0"}},
		{"g:a:1.0#" + hex64, mavenURI{Coord: "g:a:1.0", Hash: hex64}},
	} {
		got, err := parseMavenURI(tc.uri)
		if err != nil || got != tc.want {
			t.Errorf("parseMavenURI(%q) = %+v, %v; want %+v", tc.uri, got, err, tc.want)
		}
	}
	for _, tc := range []struct{ uri, want string }{
		{"g:a", "maven:g:a: a coordinate is group:artifact:version"},
		{"g:a:1.0?x=1", `maven:g:a:1.0?x=1: unknown parameter "x"; jvm is the only one`},
		{"g:a:1.0?jvm=yes", "maven:g:a:1.0?jvm=yes: jvm is true or false"},
		{"g:a:1.0#abc", `maven:g:a:1.0#abc: "abc" is not a SHA-256`},
		// Each part is where files are fetched from and kept: none is a path.
		{"g:../../../../tmp/p/m:1", `maven:g:../../../../tmp/p/m:1: "../../../../tmp/p/m" is not an artifact`},
		{"g:a:1/../2", `maven:g:a:1/../2: "1/../2" is not a version`},
		{"../g:a:1", `maven:../g:a:1: "../g" is not a group`},
		{"g:a:1.0#" + strings.ToUpper(hex64), `maven:g:a:1.0#` + strings.ToUpper(hex64) + `: "` + strings.ToUpper(hex64) + `" is not a SHA-256`},
	} {
		got, err := parseMavenURI(tc.uri)
		if err == nil || err.Error() != tc.want || got != (mavenURI{}) {
			t.Errorf("parseMavenURI(%q) = %+v, %v; want the error %q", tc.uri, got, err, tc.want)
		}
	}
	for uri, want := range map[string]string{
		"g:a:1.0":                    "g:a:1.0",
		"g:a:1.0?jvm=true#" + hex64:  "g:a:1.0?jvm=true",
		"g:a:1.0?jvm=false#" + hex64: "g:a:1.0",
		"g:a:1.0#" + hex64:           "g:a:1.0",
	} {
		u, err := parseMavenURI(uri)
		if err != nil || u.unpinned() != want {
			t.Errorf("%q unpinned is %q, %v; want %q", uri, u.unpinned(), err, want)
		}
	}
}

// fakeRepo serves a Maven repository holding fake.lib:withmanifest:1.0, an
// AAR whose manifest declares a receiver and which depends on the jars
// fake.lib:plain:1.0 and fake.lib:based:1.0, and fake.lib:root:1.0, which
// publishes no file and depends on that AAR and on two whose manifests each
// hold an activity, which an import leaves out and says so. It answers what the two halves
// of a maven: import ask the network: resolve, against a toolchain holding
// fake.lib:based:1.0, and fetch.
type fakeRepo struct {
	srv   *httptest.Server
	files map[string][]byte
	dir   string
}

func newFakeRepo(t *testing.T) *fakeRepo {
	t.Helper()
	r := &fakeRepo{files: map[string][]byte{}, dir: t.TempDir()}
	aar := func(application string) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("AndroidManifest.xml")
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(w, `<manifest xmlns:android="http://schemas.android.com/apk/res/android" package="fake.lib"><application>%s</application></manifest>`, application)
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	r.module("fake.lib:withmanifest:1.0", "aar", aar(`<receiver android:name=".R"/>`), "fake.lib:plain:1.0", "fake.lib:based:1.0")
	r.module("fake.lib:plain:1.0", "jar", []byte("jar of plain"))
	r.module("fake.lib:based:1.0", "jar", []byte("jar of based"))
	// Each holds what the manifest nodes cannot say, so each gives a note.
	r.module("fake.lib:noted:1.0", "aar", aar(`<activity android:name=".A"/>`))
	r.module("fake.lib:notedtoo:1.0", "aar", aar(`<activity android:name=".B"/>`))
	r.module("fake.lib:root:1.0", "pom", nil, "fake.lib:withmanifest:1.0", "fake.lib:noted:1.0", "fake.lib:notedtoo:1.0")
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, ok := r.files[q.URL.Path]
		if !ok {
			http.NotFound(w, q)
			return
		}
		w.Write(body)
	}))
	repos, cache := mavenresolve.Repos, mavenresolve.CacheDir
	mavenresolve.Repos, mavenresolve.CacheDir = []string{r.srv.URL + "/"}, ""
	mavenresolve.Forget()
	t.Cleanup(func() {
		r.srv.Close()
		mavenresolve.Repos, mavenresolve.CacheDir = repos, cache
		mavenresolve.Forget()
	})
	return r
}

func (r *fakeRepo) module(gav, packaging string, file []byte, deps ...string) {
	p := strings.Split(gav, ":")
	var b strings.Builder
	fmt.Fprintf(&b, "<project><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version><packaging>%s</packaging><dependencies>", p[0], p[1], p[2], packaging)
	for _, d := range deps {
		dp := strings.Split(d, ":")
		fmt.Fprintf(&b, "<dependency><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></dependency>", dp[0], dp[1], dp[2])
	}
	b.WriteString("</dependencies></project>")
	stem := "/" + strings.ReplaceAll(p[0], ".", "/") + "/" + p[1] + "/" + p[2] + "/" + p[1] + "-" + p[2]
	r.files[stem+".pom"] = []byte(b.String())
	if file != nil {
		r.files[stem+"."+packaging] = file
	}
}

func (r *fakeRepo) sum(path string) string {
	s := sha256.Sum256(r.files[path])
	return hex.EncodeToString(s[:])
}

func (r *fakeRepo) resolve(coord string) (add, all []androidtc.Lib, err error) {
	all, err = mavenresolve.Resolve([]string{coord}, "")
	if err != nil {
		return nil, nil, err
	}
	base := []androidtc.Lib{{Group: "fake.lib", Module: "based", Version: "1.0"}}
	add, err = mavenresolve.Overlay(base, all, []string{coord})
	return add, all, err
}

func (r *fakeRepo) fetch(lib androidtc.Lib) (string, error) {
	data, err := mavenresolve.Fetch(lib)
	if err != nil {
		return "", err
	}
	path := filepath.Join(r.dir, lib.Group+"."+lib.File)
	return path, os.WriteFile(path, data, 0o644)
}

const (
	fakeAAR = "/fake/lib/withmanifest/1.0/withmanifest-1.0.aar"
	fakeJar = "/fake/lib/plain/1.0/plain-1.0.jar"
)

// inOrder fails unless each of parts is in s, after the one before it.
func inOrder(t *testing.T, s string, parts ...string) {
	t.Helper()
	at := 0
	for _, p := range parts {
		i := strings.Index(s[at:], p)
		if i < 0 {
			t.Fatalf("the source lacks, or has out of order, %s:\n%s", p, s)
		}
		at += i + len(p)
	}
}

func TestMavenPackage(t *testing.T) {
	r := newFakeRepo(t)
	res, err := mavenPackage(mavenURI{Coord: "fake.lib:withmanifest:1.0"}, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	inOrder(t, res.Source,
		"// Code generated by the maven: scheme from fake.lib:withmanifest:1.0; DO NOT EDIT.\n",
		"// fake.lib:withmanifest:1.0 and what it depends on.\nconst component library[F any] F {\n",
		`android.library(coord="fake.lib:withmanifest:1.0", sha256="`+r.sum(fakeAAR)+`")`+"\n",
		`android.library(coord="fake.lib:plain:1.0", sha256="`+r.sum(fakeJar)+`")`+"\n",
		`manifest.receiver(name="fake.lib.R", from="fake.lib:withmanifest:1.0")`+"\n",
	)
	if strings.Contains(res.Source, "fake.lib:based") {
		t.Errorf("the toolchain has fake.lib:based, and the package names it:\n%s", res.Source)
	}
	if strings.Contains(res.Source, "jvm=") {
		t.Errorf("nothing asked for the JVM tools:\n%s", res.Source)
	}
	if pin, err := mavenpkg.Pin(res.Source); err != nil || res.Hash != pin {
		t.Errorf("Hash is %s, and the source's pin is %s (%v)", res.Hash, pin, err)
	}
	if len(res.Notes) != 0 {
		t.Errorf("notes: %q", res.Notes)
	}
}

func TestMavenPackageJVM(t *testing.T) {
	r := newFakeRepo(t)
	res, err := mavenPackage(mavenURI{Coord: "fake.lib:withmanifest:1.0", JVM: true, Hash: hex64}, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	inOrder(t, res.Source,
		"// Code generated by the maven: scheme from fake.lib:withmanifest:1.0?jvm=true; DO NOT EDIT.\n",
		`android.library(coord="fake.lib:withmanifest:1.0", sha256="`+r.sum(fakeAAR)+`", jvm=true)`+"\n",
		`android.library(coord="fake.lib:plain:1.0", sha256="`+r.sum(fakeJar)+`")`+"\n",
	)
	if n := strings.Count(res.Source, "jvm=true)"); n != 1 {
		t.Errorf("%d nodes ask for the JVM tools, want the root's alone:\n%s", n, res.Source)
	}
}

func TestMavenPackageNoFile(t *testing.T) {
	r := newFakeRepo(t)
	res, err := mavenPackage(mavenURI{Coord: "fake.lib:root:1.0", JVM: true}, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	inOrder(t, res.Source,
		`android.library(coord="fake.lib:root:1.0", sha256="none", jvm=true)`+"\n",
		`android.library(coord="fake.lib:plain:1.0", sha256="`+r.sum(fakeJar)+`")`+"\n",
		`android.library(coord="fake.lib:withmanifest:1.0", sha256="`+r.sum(fakeAAR)+`")`+"\n",
		`manifest.receiver(name="fake.lib.R", from="fake.lib:withmanifest:1.0")`+"\n",
	)
}

// TestMavenPackageOfTheToolchains is an import of a library the toolchain
// has: nothing is added, and a jvm=true with no node to stand on is said.
func TestMavenPackageOfTheToolchains(t *testing.T) {
	r := newFakeRepo(t)
	res, err := mavenPackage(mavenURI{Coord: "fake.lib:based:1.0", JVM: true}, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Source, "android.library(") {
		t.Errorf("the toolchain has the library, and the package names one:\n%s", res.Source)
	}
	want := []string{"fake.lib:based:1.0: left out jvm=true: the toolchain has the library, so the import has no node of it to say so"}
	if !slices.Equal(res.Notes, want) {
		t.Errorf("notes are %q, want %q", res.Notes, want)
	}
}

// TestMavenPackageIsStable holds the text, and so its hash, to what was
// resolved and not to the order it was found in.
func TestMavenPackageIsStable(t *testing.T) {
	r := newFakeRepo(t)
	u := mavenURI{Coord: "fake.lib:root:1.0"}
	first, err := mavenPackage(u, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	// Another process: nothing remembered, and the graph handed over in
	// another order.
	mavenresolve.Forget()
	second, err := mavenPackage(u, func(coord string) (add, all []androidtc.Lib, err error) {
		add, all, err = r.resolve(coord)
		slices.Reverse(add)
		slices.Reverse(all)
		return add, all, err
	}, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	if first.Source != second.Source || first.Hash != second.Hash {
		t.Errorf("two runs differ:\n%s\n%s", first.Source, second.Source)
	}
	if len(first.Notes) != 2 || !slices.Equal(first.Notes, second.Notes) {
		t.Errorf("the notes are %q and %q, want the same two", first.Notes, second.Notes)
	}
}

// TestMavenPackageFailsWhole is the first of the plan's review points: a
// closure is resolved and read whole, or the import has nothing.
func TestMavenPackageFailsWhole(t *testing.T) {
	const want = "maven:fake.lib:withmanifest:1.0: nothing is stored for it and it cannot be resolved: "
	u := mavenURI{Coord: "fake.lib:withmanifest:1.0"}
	check := func(t *testing.T, res mavenResult, err error) {
		t.Helper()
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("the error is %v, want one starting %q", err, want)
		}
		if res.Source != "" || res.Hash != "" || res.Notes != nil {
			t.Errorf("a failed import has %+v", res)
		}
	}
	t.Run("no network", func(t *testing.T) {
		r := newFakeRepo(t)
		r.srv.Close()
		res, err := mavenPackage(u, r.resolve, r.fetch)
		check(t, res, err)
	})
	t.Run("a file that does not arrive", func(t *testing.T) {
		r := newFakeRepo(t)
		asked := 0
		res, err := mavenPackage(mavenURI{Coord: "fake.lib:root:1.0"}, r.resolve, func(lib androidtc.Lib) (string, error) {
			asked++
			return "", errors.New("connection reset")
		})
		if asked != 1 {
			t.Errorf("fetch was asked %d times, want once: nothing is read past a file that did not arrive", asked)
		}
		if err == nil || !strings.HasPrefix(err.Error(), strings.Replace(want, "withmanifest", "root", 1)) || !strings.Contains(err.Error(), "connection reset") {
			t.Errorf("the error is %v", err)
		}
		if res.Source != "" || res.Hash != "" || res.Notes != nil {
			t.Errorf("a failed import has %+v", res)
		}
	})
	t.Run("a file that is not the one resolved", func(t *testing.T) {
		r := newFakeRepo(t)
		res, err := mavenPackage(u, func(coord string) (add, all []androidtc.Lib, err error) {
			add, all, err = r.resolve(coord)
			r.files[fakeAAR] = []byte("another file")
			return add, all, err
		}, r.fetch)
		check(t, res, err)
	})
}

// toolRecords answers a tool as a harness's records do: by running it, or
// with an error of its own.
type toolRecords struct{ err error }

func (r toolRecords) AnswerTool(_, _ string, _ []string, run func() (string, error)) (string, error) {
	if r.err != nil {
		return "", r.err
	}
	return run()
}

// TestAnswerMavenNamesTheImportOnce holds an import's error to one naming
// of the import, whether the import's own run failed, which names it, or
// the records did, which do not.
func TestAnswerMavenNamesTheImportOnce(t *testing.T) {
	u := mavenURI{Coord: "fake.lib:withmanifest:1.0"}
	const prefix = "maven:fake.lib:withmanifest:1.0: "
	t.Cleanup(func() { MavenRecords = nil })
	for name, tc := range map[string]struct {
		records toolRecords
		want    string
	}{
		"the run fails":      {toolRecords{}, prefix + "nothing is stored for it and it cannot be resolved: "},
		"the records do not": {toolRecords{err: errors.New("no record of this build")}, prefix + "no record of this build"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFakeRepo(t)
			r.srv.Close()
			MavenRecords = tc.records
			_, err := answerMaven(u)
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) || strings.Count(err.Error(), "maven:fake.lib") != 1 {
				t.Errorf("the error is %v, want one starting %q and naming the import once", err, tc.want)
			}
		})
	}
}

// useFakeRepo points the intrinsic's resolve and fetch at r.
func useFakeRepo(t *testing.T, r *fakeRepo) {
	t.Helper()
	resolve, fetch := mavenResolver, mavenFetcher
	mavenResolver, mavenFetcher = r.resolve, r.fetch
	t.Cleanup(func() { mavenResolver, mavenFetcher = resolve, fetch })
}

func TestMavenPin(t *testing.T) {
	r := newFakeRepo(t)
	useFakeRepo(t, r)
	const path = "maven:fake.lib:withmanifest:1.0"
	res, err := mavenPackage(mavenURI{Coord: "fake.lib:withmanifest:1.0"}, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	want := path + "#" + res.Hash
	for _, in := range []string{path, want, path + "#" + strings.Repeat("0", 64)} {
		got, err := MavenPin(in)
		if err != nil || got != want {
			t.Errorf("MavenPin(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := MavenPin("maven:g:a"); err == nil {
		t.Error("a malformed path was pinned")
	}
}

func TestMavenHashIsEnforced(t *testing.T) {
	r := newFakeRepo(t)
	useFakeRepo(t, r)
	res, err := mavenPackage(mavenURI{Coord: "fake.lib:withmanifest:1.0"}, r.resolve, r.fetch)
	if err != nil {
		t.Fatal(err)
	}
	const coord = "fake.lib:withmanifest:1.0"
	got, err := pinnedMaven(mavenURI{Coord: coord})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"is not pinned: write #" + res.Hash + " after it, or run sngl pkg update"}; !slices.Equal(got.Notes, want) {
		t.Errorf("unpinned notes are %q, want %q", got.Notes, want)
	}
	got, err = pinnedMaven(mavenURI{Coord: coord, Hash: res.Hash})
	if err != nil || len(got.Notes) != 0 {
		t.Errorf("pinned: %q, %v; want no note", got.Notes, err)
	}
	zeros := strings.Repeat("0", 64)
	_, err = pinnedMaven(mavenURI{Coord: coord, Hash: zeros})
	want := "resolves to " + res.Hash + ", and the import pins " + zeros +
		": a library under it moved, a repository served other bytes, or this sngl resolves it under another toolchain than the pin was written under (android.maven is " +
		mavenSettingValue() + "); sngl pkg update writes the new hash"
	if err == nil || err.Error() != want {
		t.Errorf("wrong hash: %v, want %q", err, want)
	}
}
