package mavenresolve

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"duckfam.us/sngl/internal/androidtc"
)

// repo serves a Maven repository of POM-only modules: each module is
// "group:artifact:version" with the modules it depends on.
func repo(t *testing.T, modules map[string][]string) {
	t.Helper()
	files := map[string]string{}
	for gav, deps := range modules {
		g, a, v := split3(gav)
		var b strings.Builder
		fmt.Fprintf(&b, "<project><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version><dependencies>", g, a, v)
		for _, d := range deps {
			dg, da, dv := split3(d)
			fmt.Fprintf(&b, "<dependency><groupId>%s</groupId><artifactId>%s</artifactId><version>%s</version></dependency>", dg, da, dv)
		}
		b.WriteString("</dependencies></project>")
		dir := "/" + strings.ReplaceAll(g, ".", "/") + "/" + a + "/" + v + "/" + a + "-" + v
		files[dir+".pom"] = b.String()
		files[dir+".jar"] = "jar of " + gav
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	saved, savedCache := Repos, metaCache
	Repos, metaCache = []string{srv.URL + "/"}, map[string]*meta{}
	metaFailed = map[string]failure{}
	t.Cleanup(func() {
		srv.Close()
		Repos, metaCache = saved, savedCache
	})
}

func versions(libs []androidtc.Lib) string {
	var out []string
	for _, l := range libs {
		out = append(out, l.Group+":"+l.Module+":"+l.Version)
	}
	return strings.Join(out, " ")
}

// TestResolveTransitive follows a dependency and pins each file by what was
// served.
func TestResolveTransitive(t *testing.T) {
	repo(t, map[string][]string{"g:a:1.0": {"g:b:1.0"}, "g:b:1.0": nil})
	libs, err := Resolve([]string{"g:a:1.0"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := versions(libs); got != "g:a:1.0 g:b:1.0" {
		t.Fatalf("resolved %q", got)
	}
	sum := sha256.Sum256([]byte("jar of g:a:1.0"))
	if libs[0].SHA256 != hex.EncodeToString(sum[:]) || libs[0].File != "a-1.0.jar" || !strings.HasSuffix(libs[0].URL, "/g/a/1.0/a-1.0.jar") {
		t.Fatalf("a is pinned as %+v", libs[0])
	}
}

// TestResolveTakesHighest takes the highest version a module is asked for.
func TestResolveTakesHighest(t *testing.T) {
	repo(t, map[string][]string{"g:a:1.0": {"g:x:1.2"}, "g:b:1.0": {"g:x:1.4"}, "g:x:1.2": nil, "g:x:1.4": nil})
	libs, err := Resolve([]string{"g:a:1.0", "g:b:1.0"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := versions(libs); got != "g:a:1.0 g:b:1.0 g:x:1.4" {
		t.Fatalf("resolved %q", got)
	}
}

func lib(gav string) androidtc.Lib {
	g, m, v := split3(gav)
	return androidtc.Lib{Group: g, Module: m, Version: v}
}

func TestOverlay(t *testing.T) {
	tests := []struct {
		name      string
		base, all []string
		roots     []string
		want      string
		wantErr   []string
	}{
		{name: "new only", base: []string{"g:x:1.2"}, all: []string{"g:x:1.2", "g:y:3.0"}, want: "g:y:3.0"},
		{name: "bumps within a major", base: []string{"g:x:1.2"}, all: []string{"g:x:1.4"}, want: "g:x:1.4"},
		{name: "a toolchain library across majors", base: []string{"g:x:1.2"}, all: []string{"g:x:2.0"}, wantErr: []string{"g:x", "1.2", "2.0", "different major"}},
		{name: "a root across majors", all: []string{"g:r:2.1"}, roots: []string{"g:r:1.0"}, wantErr: []string{"g:r", "1.0", "2.1", "different major"}},
		{name: "guava's empty stand-in for a library it holds", base: []string{"com.google.guava:listenablefuture:1.0"}, all: []string{"com.google.guava:listenablefuture:9999.0-empty-to-avoid-conflict-with-guava"}, want: "com.google.guava:listenablefuture:9999.0-empty-to-avoid-conflict-with-guava"},
		{name: "a root raised within its major", all: []string{"g:r:1.3"}, roots: []string{"g:r:1.0"}, want: "g:r:1.3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var base, all []androidtc.Lib
			for _, b := range tt.base {
				base = append(base, lib(b))
			}
			for _, a := range tt.all {
				all = append(all, lib(a))
			}
			got, err := Overlay(base, all, tt.roots)
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("no error, got %q", versions(got))
				}
				for _, w := range tt.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not say %q", err, w)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if versions(got) != tt.want {
				t.Fatalf("got %q, want %q", versions(got), tt.want)
			}
		})
	}
}

// TestGetRetriesWhenTold waits out a repository that says it is asked too
// often, which Maven Central does partway through a closure.
func TestGetRetriesWhenTold(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.Write([]byte("there"))
	}))
	defer srv.Close()
	saved, savedWait := Repos, retryWait
	Repos, retryWait = []string{srv.URL + "/"}, 0
	defer func() { Repos, retryWait = saved, savedWait }()
	data, _, err := get("g/a/1.0/a-1.0.pom")
	if err != nil || string(data) != "there" || calls != 3 {
		t.Fatalf("got %q, %v after %d requests", data, err, calls)
	}
}

// TestGetKeepsWhatItFetched asks a repository for a file once where CacheDir
// is set: a release never changes, and a closure cut short by a repository's
// rate limit picks up where it stopped.
func TestGetKeepsWhatItFetched(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Write([]byte("there"))
	}))
	defer srv.Close()
	saved, savedDir := Repos, CacheDir
	Repos, CacheDir = []string{srv.URL + "/"}, t.TempDir()
	defer func() { Repos, CacheDir = saved, savedDir }()
	for range 2 {
		data, repo, err := get("g/a/1.0/a-1.0.pom")
		if err != nil || string(data) != "there" || repo != srv.URL+"/" {
			t.Fatalf("got %q from %q, %v", data, repo, err)
		}
	}
	if calls != 1 {
		t.Fatalf("%d requests for one file", calls)
	}
}

// TestGetNamesItself sends a User-Agent of its own: Maven Central answers
// Go's default one 429 however rarely it asks.
func TestGetNamesItself(t *testing.T) {
	agent := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.UserAgent()
	}))
	defer srv.Close()
	saved, savedDir := Repos, CacheDir
	Repos, CacheDir = []string{srv.URL + "/"}, ""
	defer func() { Repos, CacheDir = saved, savedDir }()
	if _, _, err := get("g/a/1.0/a-1.0.pom"); err != nil {
		t.Fatal(err)
	}
	if agent != "sngl" {
		t.Fatalf("User-Agent %q", agent)
	}
}

// TestResolvePinsWhatModuleDoesNot hashes the file itself when a module's
// metadata names it without a checksum, as guava's does.
func TestResolvePinsWhatModuleDoesNot(t *testing.T) {
	files := map[string]string{
		"/g/a/1.0/a-1.0.module": `{"variants":[{"name":"runtime","attributes":{"org.gradle.usage":"java-runtime","org.gradle.category":"library"},"files":[{"name":"a-1.0.jar","url":"a-1.0.jar"}]}]}`,
		"/g/a/1.0/a-1.0.jar":    "jar of a",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	saved, savedCache := Repos, metaCache
	Repos, metaCache = []string{srv.URL + "/"}, map[string]*meta{}
	metaFailed = map[string]failure{}
	t.Cleanup(func() {
		srv.Close()
		Repos, metaCache = saved, savedCache
	})
	libs, err := Resolve([]string{"g:a:1.0"}, "")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("jar of a"))
	if len(libs) != 1 || libs[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("a is pinned as %+v", libs)
	}
}

// TestResolveWithinMajor refuses two libraries of a project that ask for
// one module across a major version, naming both: neither is a root or the
// toolchain's, so nothing else would say.
func TestResolveWithinMajor(t *testing.T) {
	repo(t, map[string][]string{"g:a:1.0": {"g:x:1.2"}, "g:b:1.0": {"g:x:2.0"}, "g:x:1.2": nil, "g:x:2.0": nil})
	_, err := resolve([]string{"g:a:1.0", "g:b:1.0"}, "", true)
	if err == nil || !strings.Contains(err.Error(), "g:x is asked for at 1.2 and at 2.0: a different major version") {
		t.Fatalf("err = %v", err)
	}
	// The toolchain's own table is resolved as Gradle does.
	if _, err := Resolve([]string{"g:a:1.0", "g:b:1.0"}, ""); err != nil {
		t.Fatal(err)
	}
}

// stalled serves a repository through handler with nothing remembered, and
// the wait for a silent server cut to bound.
func stalled(t *testing.T, bound time.Duration, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	saved, savedCache, savedStall, savedFor := Repos, CacheDir, stall, failedFor
	Repos, CacheDir, stall = []string{srv.URL + "/"}, "", bound
	Forget()
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
		Repos, CacheDir, stall, failedFor = saved, savedCache, savedStall, savedFor
		Forget()
	})
}

// TestGetGivesUpOnASilentServer bounds a request by how long nothing
// arrives: a server that accepts and never answers, and one that answers
// and stops partway through the body, are each an error and not a wait. A
// check of a maven: import runs this, and one that never returned gave no
// diagnostic and held every later import of the process behind it.
func TestGetGivesUpOnASilentServer(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"no answer": func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		},
		"half a body": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000")
			w.Write([]byte("<project>"))
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
	} {
		t.Run(name, func(t *testing.T) {
			stalled(t, 50*time.Millisecond, handler)
			done := make(chan error, 1)
			go func() {
				_, err := Resolve([]string{"g:a:1.0"}, "")
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), "nothing received for 50ms") {
					t.Fatalf("err = %v, want one saying nothing was received", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the resolve is still waiting on a server that says nothing")
			}
		})
	}
}

// TestGetLetsASlowBodyFinish is the other side of the bound: it is on
// silence, not on the whole request, so a file that arrives slower than the
// bound is long still arrives.
func TestGetLetsASlowBodyFinish(t *testing.T) {
	stalled(t, 200*time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
		for range 8 {
			w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	})
	data, _, err := get("g/a/1.0/a-1.0.jar")
	if err != nil || string(data) != "xxxxxxxx" {
		t.Fatalf("get = %q, %v", data, err)
	}
}

// TestResolveRemembersAFailure asks the repositories once for a module that
// does not resolve: an editor checks the file again on every keystroke of a
// version being typed. The failure is forgotten after failedFor, since a
// network comes back, and by Forget.
func TestResolveRemembersAFailure(t *testing.T) {
	var asked atomic.Int32
	stalled(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	})
	failedFor = time.Hour
	_, first := Resolve([]string{"g:a:9.9"}, "")
	if first == nil || asked.Load() == 0 {
		t.Fatalf("err = %v after %d requests, want a failure the server was asked for", first, asked.Load())
	}
	n := asked.Load()
	_, second := Resolve([]string{"g:a:9.9"}, "")
	if second == nil || second.Error() != first.Error() {
		t.Errorf("the second resolve says %v, want what the first said: %v", second, first)
	}
	if asked.Load() != n {
		t.Errorf("the second resolve asked the server %d more times", asked.Load()-n)
	}
	// Another module is not the one that failed.
	if _, err := Resolve([]string{"g:b:1.0"}, ""); err == nil || asked.Load() == n {
		t.Errorf("another module was answered from the failure: %v", err)
	}
	n = asked.Load()
	Forget()
	if _, err := Resolve([]string{"g:a:9.9"}, ""); err == nil || asked.Load() == n {
		t.Errorf("after Forget the server was not asked again: %v", err)
	}
	n = asked.Load()
	failedFor = 0
	if _, err := Resolve([]string{"g:a:9.9"}, ""); err == nil || asked.Load() == n {
		t.Errorf("a failure older than failedFor was not asked again: %v", err)
	}
}

// TestResolveRefusesAPath refuses a coordinate part, or a file a module's
// metadata names, that is a path, before any request is made or any file
// read: a root, a dependency fetched metadata names, and a file's name and
// url alike. A part with a slash in it would reach outside CacheDir.
func TestResolveRefusesAPath(t *testing.T) {
	module := func(deps, file string) string {
		return `{"variants":[{"name":"runtime","attributes":{"org.gradle.usage":"java-runtime","org.gradle.category":"library"},"dependencies":[` + deps + `],"files":[` + file + `]}]}`
	}
	for name, tc := range map[string]struct {
		root  string
		files map[string]string
		want  string
	}{
		"a root":       {root: "g:../../../tmp/p/m:1", want: `"../../../tmp/p/m" is not a module`},
		"a dependency": {root: "g:a:1.0", files: map[string]string{"/g/a/1.0/a-1.0.module": module(`{"group":"g","module":"b","version":{"requires":"../1"}}`, "")}, want: `"../1" is not a version`},
		"a file name":  {root: "g:a:1.0", files: map[string]string{"/g/a/1.0/a-1.0.module": module("", `{"name":"../a.jar","url":"a-1.0.jar","sha256":"00"}`)}, want: "not a name beside the module"},
		"a file url":   {root: "g:a:1.0", files: map[string]string{"/g/a/1.0/a-1.0.module": module("", `{"name":"a-1.0.jar","url":"../../x/a.jar","sha256":"00"}`)}, want: "not a name beside the module"},
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked = append(asked, r.URL.Path)
				body, ok := tc.files[r.URL.Path]
				if !ok {
					http.NotFound(w, r)
					return
				}
				w.Write([]byte(body))
			}))
			saved, savedCache, savedDir := Repos, metaCache, CacheDir
			Repos, metaCache, CacheDir = []string{srv.URL + "/"}, map[string]*meta{}, t.TempDir()
			metaFailed = map[string]failure{}
			t.Cleanup(func() {
				srv.Close()
				Repos, metaCache, CacheDir = saved, savedCache, savedDir
			})
			_, err := Resolve([]string{tc.root}, "")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error saying %q", err, tc.want)
			}
			for _, p := range asked {
				if strings.Contains(p, "..") {
					t.Errorf("asked for %s", p)
				}
			}
		})
	}
}

// TestGetKeepsAWholeFile leaves no file of its own beside what it kept: a
// file is written aside and renamed, so one cut short is never read back.
func TestGetKeepsAWholeFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("there"))
	}))
	defer srv.Close()
	saved, savedDir := Repos, CacheDir
	Repos, CacheDir = []string{srv.URL + "/"}, t.TempDir()
	defer func() { Repos, CacheDir = saved, savedDir }()
	if _, _, err := get("g/a/1.0/a-1.0.pom"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(CacheDir, "0", "g", "a", "1.0"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "a-1.0.pom" {
		t.Fatalf("kept %v, want a-1.0.pom alone", entries)
	}
}
