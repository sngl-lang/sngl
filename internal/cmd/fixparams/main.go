// Command fixparams rewrites SNGL to the parameter syntax of issue #291. It
// reads .sngl files, the .sngl sections of a script or golden archive, the
// sngl fences of a markdown file, and the raw strings of a Go file.
//
//	go run ./internal/cmd/fixparams [-w] path...
//
// It exists for the branch that changes the syntax and is deleted with it.
package main

import (
	"flag"
	"fmt"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"duckfam.us/sngl"
	"duckfam.us/sngl/internal/parser"
)

func main() {
	write := flag.Bool("w", false, "write the files rather than list them")
	flag.BoolVar(&onlyEvents, "events", false, "rewrite only `@name(...)` declarations and forwarded events")
	flag.Parse()
	loadLibrary("lib")
	for _, root := range flag.Args() {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				switch d.Name() {
				case ".git", "node_modules", "tmp", "_site":
					return filepath.SkipDir
				}
				return nil
			}
			return fixFile(path, *write)
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
}

func fixFile(path string, write bool) error {
	var fix func(path, src string) string
	switch filepath.Ext(path) {
	case ".sngl":
		fix = fixSNGL
	case ".txtar", ".txt":
		fix = fixArchive
	case ".md":
		fix = fixMarkdown
	case ".go":
		fix = fixGo
	default:
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	src := string(data)
	if filepath.Ext(path) == ".sngl" {
		around = siblings(path)
	} else {
		around = newDecls()
	}
	out := fix(path, src)
	if out == src {
		return nil
	}
	fmt.Println(path)
	if !write {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	return os.WriteFile(path, []byte(out), info.Mode())
}

var sectionLine = regexp.MustCompile(`(?m)^-- (.+) --\n`)

func fixArchive(path, src string) string {
	heads := sectionLine.FindAllStringSubmatchIndex(src, -1)
	around = newDecls()
	defer func() { around = newDecls() }()
	for i, h := range heads {
		end := len(src)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		if strings.HasSuffix(src[h[2]:h[3]], ".sngl") {
			around.add(src[h[1]:end])
		}
	}
	var out strings.Builder
	last := 0
	for i, h := range heads {
		end := len(src)
		if i+1 < len(heads) {
			end = heads[i+1][0]
		}
		name := src[h[2]:h[3]]
		out.WriteString(src[last:h[1]])
		body := src[h[1]:end]
		if strings.HasSuffix(name, ".sngl") {
			body = fixSNGL(path+":"+name, body)
		}
		out.WriteString(body)
		last = end
	}
	out.WriteString(src[last:])
	return out.String()
}

var fence = regexp.MustCompile("(?ms)^```sngl[^\n]*\n(.*?)^```")

func fixMarkdown(path, src string) string {
	var out strings.Builder
	last := 0
	for _, m := range fence.FindAllStringSubmatchIndex(src, -1) {
		out.WriteString(src[last:m[2]])
		out.WriteString(fixSNGL(path, src[m[2]:m[3]]))
		last = m[3]
	}
	out.WriteString(src[last:])
	return out.String()
}

func fixGo(path, src string) string {
	fset := token.NewFileSet()
	file := fset.AddFile(path, fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, []byte(src), nil, 0)
	var out strings.Builder
	last := 0
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok != token.STRING || !strings.HasPrefix(lit, "`") {
			continue
		}
		at := file.Offset(pos)
		out.WriteString(src[last:at])
		out.WriteString("`" + fixSNGL(path, lit[1:len(lit)-1]) + "`")
		last = at + len(lit)
	}
	out.WriteString(src[last:])
	return out.String()
}

// around is what the sources beside the one being rewritten declare: the
// other files of its directory, or of its archive.
var around = newDecls()

// siblings is what the sources of path's directory declare. The fixtures of
// one directory are programs of their own, so a name path declares itself is
// path's.
func siblings(path string) *decls {
	d := newDecls()
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.sngl"))
	for _, f := range files {
		if f == path || filepath.Base(filepath.Dir(path)) == "testdata" {
			continue
		}
		if data, err := os.ReadFile(f); err == nil {
			d.add(string(data))
		}
	}
	if data, err := os.ReadFile(path); err == nil {
		d.add(string(data))
	}
	return d
}

// edit replaces src[at:end] with text.
type edit struct {
	at, end int
	text    string
}

func fixSNGL(path, src string) string {
	// A fixture that shows what the parser refuses keeps what it shows.
	if strings.Contains(src, "ERROR(parse") {
		return src
	}
	was := src
	src = declareEvents(path, forwardEvents(path, src))
	if onlyEvents {
		if src == was {
			return src
		}
		return realign(path, src)
	}
	toks, _ := parser.Tokenize(src)
	edits := constEdits(path, src, toks)
	here := around
	if len(here.twoWay)+len(here.ids) == 0 {
		here = newDecls()
		here.add(src)
	}
	edits = append(edits, twoWayEdits(path, src, toks, here)...)
	if len(edits) == 0 {
		if src == was {
			return src
		}
		return realign(path, src)
	}
	return realign(path, apply(src, edits))
}

// apply makes edits, none of which overlap, to src.
func apply(src string, edits []edit) string {
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].at < edits[j].at })
	var out strings.Builder
	last := 0
	for _, e := range edits {
		out.WriteString(src[last:e.at])
		out.WriteString(e.text)
		last = e.end
	}
	out.WriteString(src[last:])
	return out.String()
}

// realign returns src as the formatter writes it where that only moves the
// columns a rewrite shifted, and src itself where the formatter would do more:
// such a source was not formatted before.
func realign(path, src string) string {
	doc, err := sngl.Parse(path, strings.NewReader(src))
	if err != nil {
		return src
	}
	out := sngl.Format(doc)
	was, now := strings.Split(strings.TrimRight(src, "\n"), "\n"), strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(was) != len(now) {
		return src
	}
	for i := range was {
		if strings.Join(strings.Fields(was[i]), " ") != strings.Join(strings.Fields(now[i]), " ") {
			return src
		}
	}
	return strings.Join(now, "\n") + src[len(strings.TrimRight(src, "\n")):]
}

// constEdits moves a parameter's `const` from before its name to before its
// type.
func constEdits(path, src string, toks []parser.Token) []edit {
	lines := lineStarts(src)
	var edits []edit
	var open []parser.TokenType
	prev := parser.TokenType(0)
	for i, t := range toks {
		switch t.Type {
		case parser.LINE_COMMENT, parser.BLOCK_COMMENT, parser.SEMICOLON:
			continue
		case parser.LPAREN, parser.LBRACE, parser.LBRACKET, parser.ATTR_OPEN:
			open = append(open, t.Type)
		case parser.RPAREN, parser.RBRACE, parser.RBRACKET:
			if len(open) > 0 {
				open = open[:len(open)-1]
			}
		}
		before := prev
		prev = t.Type
		if t.Type != parser.KW_CONST || len(open) == 0 || open[len(open)-1] != parser.LPAREN || i+2 >= len(toks) {
			continue
		}
		if before != parser.LPAREN && before != parser.COMMA && before != parser.RBRACKET {
			continue
		}
		name, next := toks[i+1], toks[i+2]
		if name.Type != parser.IDENT || next.Literal == "of" { // JavaScript in a Go string
			continue
		}
		switch next.Type {
		case parser.IDENT, parser.ELLIPSIS, parser.KW_COMPONENT, parser.KW_FUNC, parser.KW_STRUCT, parser.KW_ENUM, parser.ASSIGN:
		default:
			fmt.Fprintf(os.Stderr, "%s:%d: const %s: a parameter or an expression?\n", path, t.Line, name.Literal)
			continue
		}
		at, nameAt := offset(src, lines, t), offset(src, lines, name)
		nameEnd := nameAt + len(name.Literal)
		if !strings.HasPrefix(src[at:], "const") || src[nameAt:nameEnd] != name.Literal {
			fmt.Fprintf(os.Stderr, "%s:%d: lost the position of const %s\n", path, t.Line, name.Literal)
			continue
		}
		edits = append(edits, edit{at, nameAt, ""}, edit{nameEnd, nameEnd, " const"})
	}
	return edits
}

func lineStarts(src string) []int {
	starts := []int{0}
	for i := range len(src) {
		if src[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// offset is where a token starts in src. A token's column counts runes.
func offset(src string, lines []int, t parser.Token) int {
	at := lines[t.Line-1]
	col := 1
	for i := range src[at:] {
		if col == t.Column {
			return at + i
		}
		col++
	}
	return len(src)
}
