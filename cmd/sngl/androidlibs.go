package main

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"duckfam.us/sngl/codegen/platform/android"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenresolve"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

var androidLibsCmd = &cobra.Command{
	Use:   "android-libs [file|dir]",
	Short: "Complete the Maven libraries a program's android build declares",
	Long: `android-libs completes the android.library nodes a program's android build
reaches. A gradle-free build resolves nothing: it is built with the libraries
the program declares, each by its coordinate and the SHA-256 of its file, so
every library is written, the ones a library needs with it. This resolves the
ones declared as Gradle resolves them -- as one graph with the toolchain's,
taking the highest version asked for -- and writes into the program's source
what that needs and the program lacks: the hash a node left out, into the
node, and a library nothing declares, after the node that needs it.

A library that would move to another major version is an error naming both,
and so is a hash that is written and is not the hash of the repository's file.

It talks to Google's Maven repository and Maven Central.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runAndroidLibs,
}

func init() {
	androidLibsCmd.Flags().StringSlice("target", nil, "the android roots to complete, by #id (default: every one)")
	toolCmd.AddCommand(androidLibsCmd)
}

func runAndroidLibs(cmd *cobra.Command, args []string) error {
	targets, _ := cmd.Flags().GetStringSlice("target")
	scratch, err := os.MkdirTemp("", "sngl-android-libs-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)

	// What each combo's build declares, by project directory.
	type key struct{ dir, combo string }
	declared := map[key][]ir.AndroidLibrary{}
	combos := map[string]androidtc.Combo{}
	p := pipelineOpts{
		// A Gradle project resolves its libraries itself, so generating one
		// asks for none of the hashes this is about to write.
		cliOpts: map[string]string{"gradle": "true", "main": "true"},
		targets: targets,
		outDir:  scratch,
		quiet:   true,
		onTarget: func(t build.Target, pkg *ir.Package, dir, _ string) error {
			if t.Platform != "android" {
				return nil
			}
			libs, combo, err := android.ProjectLibraries(pkg, t.Options)
			if err != nil {
				return err
			}
			k := key{dir, combo.Name}
			combos[combo.Name] = combo
			for _, l := range libs {
				if !slices.Contains(declared[k], l) {
					declared[k] = append(declared[k], l)
				}
			}
			return nil
		},
	}
	if len(targets) == 0 {
		p.cliPlat = "android"
	}
	if err := runPipeline(cmd, args, p); err != nil {
		return err
	}

	mavenresolve.CacheDir = mavenresolve.UserCacheDir()
	out := cmd.OutOrStdout()
	wrote := false
	// Every combo's edits are planned against the source as it is, and
	// written once.
	edits := map[string][]libEdit{}
	for _, k := range slices.SortedFunc(mapKeys(declared), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.dir, b.dir), cmp.Compare(a.combo, b.combo))
	}) {
		libs := slices.Clone(declared[k])
		var coords []string
		for i := range libs {
			// A node the program's directory does not hold -- a library
			// package's -- is read and not written.
			file := libs[i].Pos.File
			if !filepath.IsAbs(file) {
				file = filepath.Join(k.dir, file)
			}
			if _, err := os.Stat(file); err != nil || libs[i].Pos.Line == 0 {
				libs[i].Pos.Line = 0
			} else {
				libs[i].Pos.File = file
			}
			if !slices.Contains(coords, libs[i].Coord) {
				coords = append(coords, libs[i].Coord)
			}
		}
		slices.Sort(coords)
		combo := combos[k.combo]
		need, all, err := mavenresolve.ResolveProject(combo, coords)
		if err != nil {
			return fmt.Errorf("%s toolchain: %w", k.combo, err)
		}
		// A coordinate the graph has no library for publishes no file of its
		// own -- a multiplatform root -- and says so where a hash would be.
		for _, c := range coords {
			p := strings.Split(c, ":")
			if !slices.ContainsFunc(all, func(l androidtc.Lib) bool { return l.Group == p[0] && l.Module == p[1] }) {
				need = append(need, androidtc.Lib{Group: p[0], Module: p[1], Version: p[2], SHA256: ir.NoLibraryFile})
			}
		}
		_, bom := combo.LibraryRoots()
		closures := map[string][]string{}
		for _, c := range coords {
			closure, err := mavenresolve.Resolve([]string{c}, bom)
			if err != nil {
				return fmt.Errorf("%s: %w", c, err)
			}
			for _, l := range closure {
				closures[c] = append(closures[c], l.Group+":"+l.Module)
			}
		}
		plan, err := planLibraryEdits(libs, need, closures)
		if err != nil {
			return err
		}
		for file, es := range plan {
			edits[file] = mergeLibraryEdits(edits[file], es)
		}
	}
	for _, file := range slices.Sorted(mapKeys(edits)) {
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		next, err := applyLibraryEdits(src, edits[file])
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if err := os.WriteFile(file, next, 0o644); err != nil {
			return err
		}
		wrote = true
		for _, e := range edits[file] {
			if e.Fill != "" {
				fmt.Fprintf(out, "%s:%d: sha256 of %s\n", file, e.Line, e.Coord)
			}
			for _, l := range e.Add {
				fmt.Fprintf(out, "%s:%d: + %s:%s:%s\n", file, e.Line, l.Group, l.Module, l.Version)
			}
		}
	}
	if !wrote {
		fmt.Fprintln(out, "the android libraries the program declares are complete")
	}
	return nil
}

func mapKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// libEdit is what is written at one android.library node: the hash it left
// out, and the libraries added after it.
type libEdit struct {
	Line, Column int
	Coord        string
	Fill         string
	Add          []androidtc.Lib
}

// planLibraryEdits is what the source lacks of need, the libraries a resolve
// of the declared ones says the build is built with beyond the toolchain's,
// by file: the hash of one declared without, written into its node, and one
// nothing declares, added after the first node whose own closure (closures,
// each coordinate's modules as group:module) holds it. A node with no line
// is one that cannot be written, and what it lacks is added beside one that
// can. A hash written that is not need's is an error: the file is not the
// one the program was written against.
func planLibraryEdits(declared []ir.AndroidLibrary, need []androidtc.Lib, closures map[string][]string) (map[string][]libEdit, error) {
	var writable []ir.AndroidLibrary
	for _, d := range declared {
		if d.Pos.Line > 0 {
			writable = append(writable, d)
		}
	}
	slices.SortFunc(writable, func(a, b ir.AndroidLibrary) int {
		return cmp.Or(cmp.Compare(a.Pos.File, b.Pos.File), cmp.Compare(a.Pos.Line, b.Pos.Line), cmp.Compare(a.Pos.Column, b.Pos.Column))
	})
	out := map[string][]libEdit{}
	at := func(d ir.AndroidLibrary) *libEdit {
		es := out[d.Pos.File]
		for i := range es {
			if es[i].Line == d.Pos.Line && es[i].Column == d.Pos.Column {
				return &es[i]
			}
		}
		out[d.Pos.File] = append(es, libEdit{Line: d.Pos.Line, Column: d.Pos.Column, Coord: d.Coord})
		return &out[d.Pos.File][len(es)]
	}
	need = slices.Clone(need)
	slices.SortFunc(need, func(a, b androidtc.Lib) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Module, b.Module))
	})
next:
	for _, n := range need {
		coord := n.Group + ":" + n.Module + ":" + n.Version
		var fill *ir.AndroidLibrary
		for i, d := range declared {
			if d.Coord != coord {
				continue
			}
			switch {
			case d.SHA256 == n.SHA256:
				continue next
			case d.SHA256 != "":
				return nil, fmt.Errorf("%s: android.library(coord=%q) is written with sha256 %s, and the repository's file is %s", d.Pos, coord, d.SHA256, n.SHA256)
			case d.Pos.Line > 0 && fill == nil:
				fill = &declared[i]
			}
		}
		if fill != nil {
			at(*fill).Fill = n.SHA256
			continue
		}
		if len(writable) == 0 {
			return nil, fmt.Errorf("the build needs %s, and the program writes no android.library to add it beside", coord)
		}
		anchor := writable[0]
		for _, d := range writable {
			if slices.Contains(closures[d.Coord], n.Group+":"+n.Module) {
				anchor = d
				break
			}
		}
		e := at(anchor)
		e.Add = append(e.Add, n)
	}
	return out, nil
}

// mergeLibraryEdits is a and b as one list of edits, one a node.
func mergeLibraryEdits(a, b []libEdit) []libEdit {
	for _, e := range b {
		i := slices.IndexFunc(a, func(h libEdit) bool { return h.Line == e.Line && h.Column == e.Column })
		if i < 0 {
			a = append(a, e)
			continue
		}
		if e.Fill != "" {
			a[i].Fill = e.Fill
		}
		for _, l := range e.Add {
			if !slices.Contains(a[i].Add, l) {
				a[i].Add = append(a[i].Add, l)
			}
		}
	}
	return a
}

// applyLibraryEdits writes edits into src, the last node first so that each
// is still where its line says.
func applyLibraryEdits(src []byte, edits []libEdit) ([]byte, error) {
	edits = slices.Clone(edits)
	slices.SortFunc(edits, func(a, b libEdit) int {
		return cmp.Or(cmp.Compare(b.Line, a.Line), cmp.Compare(b.Column, a.Column))
	})
	for _, e := range edits {
		start, open, end, err := nodeExtent(src, e.Line, e.Column)
		if err != nil {
			return nil, err
		}
		lineStart := strings.LastIndexByte(string(src[:start]), '\n') + 1
		indent := string(src[lineStart:start])
		if strings.TrimSpace(indent) != "" {
			return nil, fmt.Errorf("line %d: the node shares its line; write it on its own", e.Line)
		}
		callee := string(src[start:open])
		// After the node's last line.
		after := end + 1
		if nl := strings.IndexByte(string(src[after:]), '\n'); nl >= 0 {
			after += nl + 1
		} else {
			src = append(src, '\n')
			after = len(src)
		}
		var added strings.Builder
		for _, l := range e.Add {
			fmt.Fprintf(&added, "%s%s(coord=\"%s:%s:%s\", sha256=%q)\n", indent, callee, l.Group, l.Module, l.Version, l.SHA256)
		}
		src = slices.Insert(src, after, []byte(added.String())...)
		if e.Fill == "" {
			continue
		}
		if strings.Contains(string(src[open:end]), "sha256") {
			return nil, fmt.Errorf("line %d: the node writes a sha256 that is no constant here; write %s by hand", e.Line, e.Fill)
		}
		closeLine := strings.LastIndexByte(string(src[:end]), '\n') + 1
		if strings.TrimSpace(string(src[closeLine:end])) == "" && closeLine > open {
			// The arguments are a line each: the hash is one more, written as
			// the one before it is.
			prev := strings.LastIndexByte(string(src[:closeLine-1]), '\n') + 1
			prevLine := string(src[prev : closeLine-1])
			argIndent := prevLine[:len(prevLine)-len(strings.TrimLeft(prevLine, " \t"))]
			line := fmt.Sprintf("%ssha256=%q,\n", argIndent, e.Fill)
			if !strings.HasSuffix(strings.TrimRight(prevLine, " \t"), ",") {
				src = slices.Insert(src, closeLine-1, ',')
				closeLine++
			}
			src = slices.Insert(src, closeLine, []byte(line)...)
			continue
		}
		src = slices.Insert(src, end, []byte(fmt.Sprintf(", sha256=%q", e.Fill))...)
	}
	return src, nil
}

// nodeExtent is where the node written at line and column of src starts,
// where its arguments open, and where they close.
func nodeExtent(src []byte, line, column int) (start, open, end int, err error) {
	for l := 1; l < line; l++ {
		nl := strings.IndexByte(string(src[start:]), '\n')
		if nl < 0 {
			return 0, 0, 0, fmt.Errorf("line %d is past the end of the file", line)
		}
		start += nl + 1
	}
	// The column is somewhere in the node's name -- a qualified one is
	// placed at its last part -- so the node starts where the name does.
	at := start + column - 1
	if at >= len(src) {
		return 0, 0, 0, fmt.Errorf("line %d: no node at column %d", line, column)
	}
	for start < at && (src[start] == ' ' || src[start] == '\t') {
		start++
	}
	if strings.ContainsAny(string(src[start:at]), " \t(") {
		return 0, 0, 0, fmt.Errorf("line %d: the node shares its line; write it on its own", line)
	}
	rel := strings.IndexByte(string(src[start:]), '(')
	if rel < 0 || strings.ContainsAny(string(src[start:start+rel]), " \t\n") {
		return 0, 0, 0, fmt.Errorf("line %d: no node with arguments at column %d", line, column)
	}
	open = start + rel
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '"':
			for i++; i < len(src) && src[i] != '"'; i++ {
				if src[i] == '\\' {
					i++
				}
			}
		case '`':
			for i++; i < len(src) && src[i] != '`'; i++ {
			}
		case '(':
			depth++
		case ')':
			if depth--; depth == 0 {
				return start, open, i, nil
			}
		}
	}
	return 0, 0, 0, fmt.Errorf("line %d: the node's arguments do not close", line)
}
