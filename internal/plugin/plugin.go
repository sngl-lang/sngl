// Package plugin runs a gen.scheme's @generate handler: the SNGL that answers
// an import of a scheme a package declared.
//
// The handler runs in the interpreter, through the build host, so every read
// it makes is gated by the plugin's own grants and recorded. What it writes is
// the package the import resolves to, and is stored like any producer's output
// (design/plugins.md): keyed by the request and by the digest of
// the plugin's code, and replayed while every input it recorded still holds.
// A literal `cache.inputs` directive in what it writes adds inputs the
// recorder could not see.
package plugin

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/buildhost"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/gencache"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/internal/trust"
	"duckfam.us/sngl/ir"
)

// A check with no build around it -- `sngl doc`, the LSP's library path, a
// target's capabilities -- still resolves an import of a scheme the library
// ships, since library source may write one. A library plugin is trusted, so
// the runner asks no grant and reads relative to nothing.
func init() {
	checker.RegisterLibraryRunner(libraryRunner{&Runner{}})
}

type libraryRunner struct{ r *Runner }

func (l libraryRunner) GenerateScheme(s *ir.Scheme, uri string) ([]*ast.Document, []string, error) {
	return l.r.Generate(s, uri)
}

// Producer names the outputs a plugin's handler writes.
const Producer = "sngl.scheme"

// Runner runs handlers for one check.
type Runner struct {
	// Trust is what the project's plugins may do. Nil refuses everything a
	// library plugin does not ask.
	Trust *trust.Policy
	// Root is the import root a relative read resolves against, and what a
	// read is unasked inside of.
	Root string
	// Store holds outputs between builds; nil asks gencache.Default.
	Store *gencache.Store
	// FS is the project, which a handler's relative read inside it goes
	// through (buildhost.Host.ReadThrough). Where Root is "" -- an in-memory
	// FS -- what is read through it is not stored, since nothing recorded of
	// it could be checked again.
	FS fs.FS
	// Wrote, where set, is told what each Generate answered: the files and
	// notes, run or replayed.
	Wrote func(scheme, uri string, out *buildhost.Output)
}

// fileMark separates the files of one stored output, and noteMark, ahead of
// the first, carries one of the handler's notes.
const (
	fileMark = "// sngl:file "
	noteMark = "// sngl:note "
)

// Generate runs s's handler for uri, or replays what it wrote last time, and
// returns the files parsed and the notes the handler wrote beside them.
func (r *Runner) Generate(s *ir.Scheme, uri string) ([]*ast.Document, []string, error) {
	var ow *buildhost.Owner
	if s.Library && s.Pkg.Origin != nil {
		ow = buildhost.NewOwner(s.Pkg, s.Pkg.Origin.URI, "", "", true)
	}
	host := buildhost.New(r.Trust, r.Root, s.Pkg, ow)
	host.ReadThrough(r.FS)
	ow = host.OwnerFor(nil)
	req := gencache.Request{Producer: Producer, Params: append(host.Key(ow), s.Name, uri), Identity: ow.Closure()}
	store := r.Store
	if store == nil {
		store = gencache.Default()
	}
	if data, ok := store.Lookup(req); ok {
		if docs, notes, err := parseStored(gencache.Body(data)); err == nil {
			r.wrote(s, uri, gencache.Body(data))
			return docs, notes, nil
		} else {
			slog.Debug("sngl.scheme stored output", "scheme", s.Name, "uri", uri, "err", err)
		}
	}

	out, inputs, stored, err := run(host, s, uri)
	if err != nil {
		// A library's handler is not the importer's to read: the import,
		// which the caller names, is where the failure is.
		var he *buildhost.Error
		if s.Library && errors.As(err, &he) {
			err = he.Err()
		}
		return nil, nil, err
	}
	body := joinFiles(out)
	docs, notes, err := parseStored(body)
	if err != nil {
		return nil, nil, err
	}
	r.wrote(s, uri, body)
	if !stored {
		return docs, notes, nil
	}
	literal, err := r.literalInputs(host, ow, store, out)
	if err != nil {
		return nil, nil, err
	}
	store.Put(req, gencache.Output{Inputs: append(inputs, literal...), Body: body})
	return docs, notes, nil
}

func (r *Runner) wrote(s *ir.Scheme, uri string, body []byte) {
	if r.Wrote != nil {
		r.Wrote(s.Name, uri, splitFiles(body))
	}
}

// parsed holds the documents of the outputs this process has parsed, by the
// digest of what was stored. A parsed AST is never written to, so every check
// replaying one output shares one parse: gtk4's widget set is megabytes of
// SNGL, and every check that registers the platform imports it.
var parsed = struct {
	sync.Mutex
	docs map[[sha256.Size]byte]parsedOutput
}{docs: map[[sha256.Size]byte]parsedOutput{}}

type parsedOutput struct {
	docs  []*ast.Document
	notes []string
}

// maxParsed bounds what a long-lived process (the LSP) keeps of outputs that
// a plugin's edits have since replaced.
const maxParsed = 16

func parseStored(body []byte) ([]*ast.Document, []string, error) {
	key := sha256.Sum256(body)
	parsed.Lock()
	got, ok := parsed.docs[key]
	parsed.Unlock()
	if ok {
		return got.docs, got.notes, nil
	}
	out := splitFiles(body)
	docs, err := parseFiles(out)
	if err != nil {
		return nil, nil, err
	}
	parsed.Lock()
	defer parsed.Unlock()
	if len(parsed.docs) >= maxParsed {
		clear(parsed.docs)
	}
	parsed.docs[key] = parsedOutput{docs, out.Notes}
	return docs, out.Notes, nil
}

// run calls the handler with the output it writes to and the import's path.
// stored is false where the handler read something no input could record.
func run(host *buildhost.Host, s *ir.Scheme, uri string) (out *buildhost.Output, inputs []gencache.Input, stored bool, err error) {
	env, err := interp.BuildEnv(s.Pkg, "", nil)
	if err != nil {
		return nil, nil, false, fmt.Errorf("scheme %q: %w", s.Name, err)
	}
	env.SetBuildHost(host)
	out = &buildhost.Output{}
	host.Writing(out)
	rec := buildhost.NewRecorder()
	restore := host.Recording(rec)

	fn := s.Handler.Func
	var args []any
	if len(fn.Params) > 0 {
		t := fn.Params[0].Type
		var def *ir.StructDef
		if t != nil {
			def, _ = t.Decl.In(env.Pkg).(*ir.StructDef)
		}
		args = append(args, interp.NewStruct(def, t))
	}
	if len(fn.Params) > 1 {
		args = append(args, uri)
	}
	_, err = env.CallUserFuncValues(fn, args)
	out.Close()
	inputs, ferr := rec.Finish()
	restore()
	if raised, ok := errors.AsType[*interp.RaisedError](err); ok {
		msg, _ := raised.Event["message"].(string)
		return nil, nil, false, fmt.Errorf("scheme %q: %s", s.Name, msg)
	}
	if err != nil && !interp.IsReturn(err) {
		return nil, nil, false, err
	}
	if ferr != nil {
		return nil, nil, false, ferr
	}
	return out, inputs, !rec.Unrecordable(), nil
}

// literalInputs reads the directive each written file carries, if any, with
// what each input leaves out filled in now. A relative path is the import
// root's, as a read's is, and each is held to what the plugin may read: the
// store reads what an input names to complete it and to check it again.
func (r *Runner) literalInputs(host *buildhost.Host, ow *buildhost.Owner, store *gencache.Store, out *buildhost.Output) ([]gencache.Input, error) {
	var all []gencache.Input
	for _, name := range out.Names {
		ins, err := gencache.LiteralInputs([]byte(out.Files[name]))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		for _, in := range ins {
			for i, p := range in.Props {
				if (p.Name == "path" || p.Name == "dir") && p.Value != "" && !filepath.IsAbs(p.Value) && r.Root != "" {
					in.Props[i].Value = filepath.Join(r.Root, filepath.FromSlash(p.Value))
				}
			}
			if err := host.Declared(ow, in); err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			got, err := store.Complete(in)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			all = append(all, got)
		}
	}
	return all, nil
}

func parseFiles(out *buildhost.Output) ([]*ast.Document, error) {
	names := append([]string(nil), out.Names...)
	sort.Strings(names)
	var docs []*ast.Document
	for _, name := range names {
		doc, err := parser.Parse(name, []byte(out.Files[name]))
		if err != nil {
			return nil, fmt.Errorf("the plugin wrote %s, which does not parse: %w", name, err)
		}
		docs = append(docs, doc)
	}
	return docs, nil
}

// joinFiles is what is stored: each file after a line naming it.
func joinFiles(out *buildhost.Output) []byte {
	names := append([]string(nil), out.Names...)
	sort.Strings(names)
	var b bytes.Buffer
	for _, note := range out.Notes {
		b.WriteString(noteMark + strings.ReplaceAll(note, "\n", " ") + "\n")
	}
	for _, name := range names {
		b.WriteString(fileMark + name + "\n")
		src := out.Files[name]
		b.WriteString(src)
		if !strings.HasSuffix(src, "\n") {
			b.WriteByte('\n')
		}
	}
	return b.Bytes()
}

func splitFiles(body []byte) *buildhost.Output {
	out := &buildhost.Output{Files: map[string]string{}}
	var cur string
	var b strings.Builder
	flush := func() {
		if cur != "" {
			out.Names = append(out.Names, cur)
			out.Files[cur] = b.String()
		}
		b.Reset()
	}
	for line := range strings.Lines(string(body)) {
		if note, ok := strings.CutPrefix(line, noteMark); ok && cur == "" {
			out.Notes = append(out.Notes, strings.TrimSuffix(note, "\n"))
			continue
		}
		if name, ok := strings.CutPrefix(line, fileMark); ok {
			flush()
			cur = strings.TrimSpace(name)
			continue
		}
		b.WriteString(line)
	}
	flush()
	return out
}
