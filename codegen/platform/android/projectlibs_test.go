package android

import (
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
