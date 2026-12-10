package mavenresolve

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
