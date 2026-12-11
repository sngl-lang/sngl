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

// mavenImport is a maven: import a unit's document holds, and the file it is
// written in.
type mavenImport struct {
	file string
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
			found = append(found, mavenImport{file: file, path: imp.Path})
		}
	}
	return found
}

// pinMavenImports rewrites each import statement whose quoted path is a key
// of pins to the key's value; nothing else in src moves, a comment that
// mentions the path included. changed counts the statements rewritten.
func pinMavenImports(src []byte, pins map[string]string) (out []byte, changed int) {
	lines := bytes.SplitAfter(src, []byte("\n"))
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(string(line)), "import") {
			continue
		}
		for from, to := range pins {
			if from == to {
				continue
			}
			quoted := []byte(`"` + from + `"`)
			if bytes.Contains(line, quoted) {
				lines[i] = bytes.Replace(line, quoted, []byte(`"`+to+`"`), 1)
				changed++
				break
			}
		}
	}
	return bytes.Join(lines, nil), changed
}

// pinMaven pins every maven: import the units hold and writes the files it
// can: one under the working directory. It prints a line per import and says
// whether any failed.
func pinMaven(units []unit) (printed, failed bool) {
	found := mavenImports(units)
	if len(found) == 0 {
		return false, false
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
			fmt.Fprintf(os.Stderr, "%s: %s\n", path, err)
			failed = true
			delete(pins, path)
			continue
		}
		pins[path] = pinned
	}
	byFile := map[string]map[string]string{}
	var files []string
	for _, imp := range found {
		pinned, ok := pins[imp.path]
		if !ok {
			continue
		}
		if byFile[imp.file] == nil {
			byFile[imp.file] = map[string]string{}
			files = append(files, imp.file)
		}
		byFile[imp.file][imp.path] = pinned
	}
	slices.Sort(files)
	wrote := map[string]bool{}
	for _, file := range files {
		rel, err := filepath.Rel(".", file)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			fmt.Fprintf(os.Stderr, "%s: outside the working directory; write the hash by hand\n", file)
			failed = true
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", err)
			failed = true
			continue
		}
		out, changed := pinMavenImports(src, byFile[file])
		if changed == 0 {
			continue
		}
		info, err := os.Stat(file)
		if err == nil {
			err = os.WriteFile(file, out, info.Mode().Perm())
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", err)
			failed = true
			continue
		}
		for path := range byFile[file] {
			wrote[path] = true
		}
	}
	for _, path := range distinct {
		pinned, ok := pins[path]
		if !ok {
			continue
		}
		coord, _, _ := strings.Cut(strings.TrimPrefix(path, "maven:"), "#")
		_, hash, _ := strings.Cut(pinned, "#")
		if wrote[path] {
			fmt.Printf("maven:%s  pinned: %s\n", coord, hash)
		} else {
			fmt.Printf("maven:%s  unchanged\n", coord)
		}
	}
	return true, failed
}
