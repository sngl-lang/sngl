package android

import (
	"strings"
	"testing"

	"duckfam.us/sngl/internal/androidtc"
)

// TestMergeLibs puts a program's library where the toolchain's of that
// module was, and the rest after: one file a module, since two versions of a
// class do not dex.
func TestMergeLibs(t *testing.T) {
	base := []androidtc.Lib{
		{Group: "g", Module: "x", Version: "1.2", SHA256: "old"},
		{Group: "g", Module: "z", Version: "1.0"},
	}
	project := []androidtc.Lib{
		{Group: "g", Module: "y", Version: "3.0"},
		{Group: "g", Module: "x", Version: "1.4", SHA256: "new"},
	}
	got := mergeLibs(base, project)
	want := []string{"x:1.4", "z:1.0", "y:3.0"}
	if len(got) != len(want) {
		t.Fatalf("got %d libraries: %+v", len(got), got)
	}
	for i, l := range got {
		if l.Module+":"+l.Version != want[i] {
			t.Errorf("library %d is %s:%s, want %s", i, l.Module, l.Version, want[i])
		}
	}
	if base[0].SHA256 != "old" {
		t.Error("the toolchain's own list was written")
	}
}

func pinned(group, module, version string) androidtc.Lib {
	file := module + "-" + version + ".aar"
	return androidtc.Lib{
		Group: group, Module: module, Version: version, File: file,
		URL:    "https://repo1.maven.org/maven2/" + group + "/" + module + "/" + version + "/" + file,
		SHA256: "2d6167b33bf6a064c37501501543702349e850ac62c732d1efa4e71063675456",
	}
}

// TestCheckProjectLibs holds what a lock pins to what a resolve writes: a
// file from a repository the resolver reads, named so it stays in the cache,
// pinned by a whole checksum. A lock is a file of the repository's, and a
// build fetches what it names without asking.
func TestCheckProjectLibs(t *testing.T) {
	if err := checkProjectLibs(nil, []androidtc.Lib{pinned("g.h", "a", "1.0")}); err != nil {
		t.Fatalf("a resolved library is refused: %v", err)
	}
	bad := map[string]func(*androidtc.Lib){
		"is not from a repository":   func(l *androidtc.Lib) { l.URL = "https://example.test/a-1.0.aar" },
		"is not a group":             func(l *androidtc.Lib) { l.Group = "../../../tmp/evil" },
		"is not a module":            func(l *androidtc.Lib) { l.Module = "a/b" },
		"is not a version":           func(l *androidtc.Lib) { l.Version = ".." },
		"is not a file":              func(l *androidtc.Lib) { l.File = "../a.aar" },
		"is not a SHA-256":           func(l *androidtc.Lib) { l.SHA256 = "aa" },
		"is not a file of a library": func(l *androidtc.Lib) { l.File = "a-1.0.txt" },
	}
	for want, change := range bad {
		l := pinned("g.h", "a", "1.0")
		change(&l)
		err := checkProjectLibs(nil, []androidtc.Lib{l})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want an error saying %q, got %v", want, err)
		}
	}
}

// TestCheckProjectLibsNotBelow refuses a lock pinning a library below the
// toolchain's own: it was written against an older table, and merging it
// would put the older file where the newer was.
func TestCheckProjectLibsNotBelow(t *testing.T) {
	base := []androidtc.Lib{pinned("g", "x", "1.10.0")}
	err := checkProjectLibs(base, []androidtc.Lib{pinned("g", "x", "1.9.0")})
	if err == nil || !strings.Contains(err.Error(), "g:x:1.9.0 is below the toolchain's 1.10.0; run sngl tool android-libs") {
		t.Fatalf("err = %v", err)
	}
	if err := checkProjectLibs(base, []androidtc.Lib{pinned("g", "x", "1.11.0")}); err != nil {
		t.Fatalf("a raised library is refused: %v", err)
	}
}
