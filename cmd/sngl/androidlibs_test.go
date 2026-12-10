package main

import (
	"strings"
	"testing"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/ir"
)

const libSrc = `import android "sngl:platform/android"

component player ui.node {
    android.library(coord="g:a:1.0")
    android.library(
        coord="g:b:" + ver,
    )
    ui.text(value="a) \" (")
}
`

func at(coord, sum string, line int) ir.AndroidLibrary {
	return ir.AndroidLibrary{Coord: coord, SHA256: sum, Pos: ast.Pos{File: "app.sngl", Line: line, Column: 5}}
}

func resolved(coord, sum string) androidtc.Lib {
	p := strings.Split(coord, ":")
	return androidtc.Lib{Group: p[0], Module: p[1], Version: p[2], SHA256: sum}
}

// TestEditLibraries writes the hash a node left out into the node, and the
// libraries nothing declares after the node that needs them, as that node is
// written.
func TestEditLibraries(t *testing.T) {
	edits, err := planLibraryEdits(
		[]ir.AndroidLibrary{at("g:a:1.0", "", 4), at("g:b:2.0", "", 5)},
		[]androidtc.Lib{resolved("g:a:1.0", "aa"), resolved("g:b:2.0", "bb"), resolved("g:t:3.0", "tt"), resolved("g:u:1.0", "uu")},
		map[string][]string{"g:a:1.0": {"g:u"}, "g:b:2.0": {"g:t", "g:u"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	got, err := applyLibraryEdits([]byte(libSrc), edits["app.sngl"])
	if err != nil {
		t.Fatal(err)
	}
	want := `import android "sngl:platform/android"

component player ui.node {
    android.library(coord="g:a:1.0", sha256="aa")
    android.library(coord="g:u:1.0", sha256="uu")
    android.library(
        coord="g:b:" + ver,
        sha256="bb",
    )
    android.library(coord="g:t:3.0", sha256="tt")
    ui.text(value="a) \" (")
}
`
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestEditLibrariesComplete has nothing to write where each library needed is
// declared with the hash of its file, and refuses a hash that is another's.
func TestEditLibrariesComplete(t *testing.T) {
	edits, err := planLibraryEdits(
		[]ir.AndroidLibrary{at("g:a:1.0", "aa", 4), at("g:old:1.0", "", 5)},
		[]androidtc.Lib{resolved("g:a:1.0", "aa")}, nil)
	if err != nil || len(edits) != 0 {
		t.Fatalf("edits = %v, err = %v", edits, err)
	}
	_, err = planLibraryEdits([]ir.AndroidLibrary{at("g:a:1.0", "zz", 4)}, []androidtc.Lib{resolved("g:a:1.0", "aa")}, nil)
	if err == nil || !strings.Contains(err.Error(), `app.sngl:4:5: android.library(coord="g:a:1.0") is written with sha256 zz, and the repository's file is aa`) {
		t.Fatalf("err = %v", err)
	}
}
