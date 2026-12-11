package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen/platform/android"
	"duckfam.us/sngl/internal/imports"
)

// mavenImport is a maven: import a unit's document holds, and where it is
// written.
type mavenImport struct {
	file string
	line int
	path string
}

// mavenImports are the maven: imports of the units' parsed documents, in
// discovery order. The capturing resolver never sees one: a plugin scheme is
// answered by the check, not the resolver's file systems.
func mavenImports(units []unit) []mavenImport {
	var found []mavenImport
	for _, u := range units {
		doc, err := u.doc()
		if err != nil {
			continue
		}
		for _, stmt := range doc.Stmts {
			imp, ok := stmt.(*ast.Import)
			if !ok {
				continue
			}
			if scheme, _ := imports.ParseScheme(imp.Path); scheme != "maven" {
				continue
			}
			file := imp.Pos.File
			if file == "" {
				file = u.name
			}
			found = append(found, mavenImport{file: file, line: imp.Pos.Line, path: imp.Path})
		}
	}
	return found
}

// pinMavenImports rewrites the import statements written on lines (1-based)
// whose quoted path is a key of pins to the key's value; nothing else in src
// moves, a comment or a string that looks like an import included. changed
// counts the statements rewritten.
func pinMavenImports(src []byte, lines []int, pins map[string]string) (out []byte, changed int) {
	parts := bytes.SplitAfter(src, []byte("\n"))
	for _, n := range lines {
		if n < 1 || n > len(parts) {
			continue
		}
		for from, to := range pins {
			if from == to {
				continue
			}
			quoted := []byte(`"` + from + `"`)
			if bytes.Contains(parts[n-1], quoted) {
				parts[n-1] = bytes.Replace(parts[n-1], quoted, []byte(`"`+to+`"`), 1)
				changed++
				break
			}
		}
	}
	return bytes.Join(parts, nil), changed
}

// pinMaven pins every maven: import the units hold and writes the files it
// can: one under the working directory. It prints a line per import it
// pinned or found pinned, and says whether any failed.
func pinMaven(units []unit) (printed, failed bool) {
	found := mavenImports(units)
	if len(found) == 0 {
		return false, false
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return false, true
	}
	pins := map[string]string{}
	var distinct []string
	for _, imp := range found {
		if _, ok := pins[imp.path]; ok {
			continue
		}
		pins[imp.path] = ""
		distinct = append(distinct, imp.path)
	}
	for _, path := range distinct {
		pinned, err := android.MavenPin(path)
		if err != nil {
			// It names the import already.
			fmt.Fprintln(os.Stderr, err)
			failed = true
			delete(pins, path)
			continue
		}
		pins[path] = pinned
	}
	type edit struct {
		lines []int
		pins  map[string]string
	}
	byFile := map[string]*edit{}
	var files []string
	for _, imp := range found {
		pinned, ok := pins[imp.path]
		if !ok {
			continue
		}
		file, err := filepath.Abs(imp.file)
		if err != nil {
			file = imp.file
		}
		if byFile[file] == nil {
			byFile[file] = &edit{pins: map[string]string{}}
			files = append(files, file)
		}
		byFile[file].lines = append(byFile[file].lines, imp.line)
		byFile[file].pins[imp.path] = pinned
	}
	slices.Sort(files)
	wrote := map[string]bool{}
	for _, file := range files {
		rel, err := filepath.Rel(cwd, file)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			fmt.Fprintf(os.Stderr, "%s: outside the working directory; write the hash by hand\n", file)
			failed = true
			continue
		}
		e := byFile[file]
		src, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = true
			continue
		}
		out, changed := pinMavenImports(src, e.lines, e.pins)
		if changed == 0 {
			continue
		}
		info, err := os.Stat(file)
		if err == nil {
			err = os.WriteFile(file, out, info.Mode().Perm())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = true
			continue
		}
		for path := range e.pins {
			wrote[path] = true
		}
	}
	// Only what happened is said: an import in a file that was not written
	// has its error already.
	for _, path := range distinct {
		pinned, ok := pins[path]
		if !ok {
			continue
		}
		coord, _, _ := strings.Cut(path, "#")
		switch _, hash, _ := strings.Cut(pinned, "#"); {
		case pinned == path:
			fmt.Printf("%s  unchanged\n", coord)
		case wrote[path]:
			fmt.Printf("%s  pinned: %s\n", coord, hash)
		}
	}
	return true, failed
}
