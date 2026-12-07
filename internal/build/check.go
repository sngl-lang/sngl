package build

import (
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	snglI18n "duckfam.us/sngl/codegen/i18n"
	"duckfam.us/sngl/internal/buildhost"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/internal/plugin"
	"duckfam.us/sngl/internal/trust"
	"duckfam.us/sngl/ir"
	goi18n "duckfam.us/sngl/pkg/go/i18n"
)

// CheckConfig is what a check of one package needs beyond the document.
type CheckConfig struct {
	// Dir is what imports and generated paths resolve against.
	Dir string
	// FS is what imports are read through. Nil reads Dir off disk.
	FS fs.FS
	// Resolver resolves directory and scheme imports. Nil builds one over FS
	// with no RootDir, so a relative import escaping the FS root is an error
	// rather than a read off disk -- pass NewResolver(dir) to allow it.
	Resolver checker.ImportResolver
	IsMain   bool
	// Targets are the compile targets a caller selected itself, from
	// `--platform`/`--lang`; passing none leaves the document's own `output`
	// blocks to name them. Either way a target's library package is loaded as
	// though the document had imported it, so its overrides are checked here
	// and its failures belong to this build.
	Targets []ir.StaticTarget
	// Opts are the command line's `--opt` values, which win over what an
	// `output` block declares.
	Opts map[string]string
	// ProgramOpts are `--opt` values read only for the build options the
	// program declares (`#[build.opt]`), where a caller configures no
	// platform from the command line: `sngl test`.
	ProgramOpts map[string]string
	// Warn receives each warning the check reports. Nil drops them.
	Warn func(ir.Diagnostic)
}

// Check type-checks doc against every registered language and platform.
//
// The package is returned even on error, so a caller that wants to report more
// than the first diagnostic has something to walk.
func Check(doc *ast.Document, cfg CheckConfig) (*ir.Package, error) {
	dir := cfg.Dir
	if dir == "" {
		dir = "."
	}
	fsys := cfg.FS
	if fsys == nil {
		fsys = ProjectFS(dir)
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = &Resolver{FS: fsys}
	}
	if err := configurePlatforms(doc, cfg.Opts); err != nil {
		return nil, err
	}
	// A selected platform that cannot be used here -- gtk4 with no
	// introspection data -- is refused before anything is checked against it:
	// it serves no package, so every component it would implement reads as
	// one it has no implementation for, and that is not the error to see.
	for _, t := range cfg.Targets {
		if t.Platform == "" {
			continue
		}
		if err := codegen.PlatformUnavailable(t.Platform); err != nil {
			return nil, fmt.Errorf("platform %s is unavailable here: %w", t.Platform, err)
		}
	}
	langs, plats := RegisteredTargets()
	pkg, diags := checker.Check(doc, &checker.Config{
		FS:        fsys,
		Dir:       dir,
		IsMain:    cfg.IsMain,
		Resolver:  resolver,
		Languages: langs,
		Platforms: plats,
		Targets:   cfg.Targets,
		// RegisteredTargets is the whole registry: this binary links every
		// plugin, so a name outside it is a name nobody serves.
		TargetsComplete: true,
	})
	if pkg != nil {
		pkg.Origin = &ir.PackageOrigin{Dir: ".", Docs: []*ast.Document{doc}}
	}
	// Warnings first, and whether or not the check failed: one may say why
	// it did -- a field an import left out, and the read of it that is then
	// an error.
	if cfg.Warn != nil {
		for _, d := range diags {
			if d.Severity == ir.Warning {
				cfg.Warn(d)
			}
		}
	}
	for _, d := range diags {
		if d.Severity == ir.Error {
			if os.Getenv("SNGL_DEBUG_CHECK") != "" {
				for _, d2 := range diags {
					fmt.Fprintf(os.Stderr, "CHECK DIAG: %s\n", d2.Error())
				}
			}
			return pkg, d
		}
	}
	if pkg != nil {
		if err := applyProgramOptions(pkg, cfg.Opts); err != nil {
			return pkg, err
		}
		if err := applyProgramOptions(pkg, cfg.ProgramOpts); err != nil {
			return pkg, err
		}
	}
	// The project's i18n manifest is part of the program: every target that
	// carries one reads it, so one that does not parse is this program's
	// error, not a fault of whichever generator reads it first.
	if _, err := goi18n.LoadManifest(fsys, snglI18n.ManifestFileName); err != nil {
		return pkg, fmt.Errorf("%s: %w", snglI18n.ManifestFileName, err)
	}
	return pkg, nil
}

// configurePlatforms hands each platform the options it will be built with
// before the check, since some decide what the check reads: gtk4's `gir`
// picks the introspection data a `gir:` import declares its widgets from. A
// platform configured only from the command line checked a program against
// one GIR and built it against the one its `output` block named.
func configurePlatforms(doc *ast.Document, cliOpts map[string]string) error {
	for _, name := range codegen.Platforms() {
		cfg, ok := codegen.LookupPlatform(name).(codegen.OptionConfigurable)
		if !ok {
			continue
		}
		opts := declaredPlatformOptions(doc, name)
		maps.Copy(opts, cliOpts)
		if err := cfg.Configure(opts); err != nil {
			return fmt.Errorf("configure platform %s: %w", name, err)
		}
	}
	return nil
}

// LangOption is the key under which a platform's Configure is handed the
// language it is built in, beside the options the program wrote.
const LangOption = "lang"

// declaredPlatformOptions is the literal options the first `output` block
// naming platform gives it, read from the AST because the check has not run.
func declaredPlatformOptions(doc *ast.Document, platform string) map[string]string {
	opts := map[string]string{}
	for _, stmt := range doc.Stmts {
		out, ok := stmt.(*ast.VisualNode)
		if !ok || out.TargetName() != "output" {
			continue
		}
		for _, lang := range out.Block.Stmts {
			langNode, ok := lang.(*ast.VisualNode)
			if !ok {
				continue
			}
			for _, plat := range langNode.Block.Stmts {
				call, ok := plat.(*ast.CallStmt)
				if !ok {
					continue
				}
				if id, ok := call.Call.Func.(*ast.IdentExpr); !ok || id.Name != platform {
					continue
				}
				// The language the platform is built in, which decides what
				// some platforms declare: gtk4's widgets call C directly in C.
				opts[LangOption] = langNode.TargetName()
				for _, a := range call.Call.Args.Args {
					if arg, ok := a.(ast.Arg); ok && arg.Name != "" {
						if v, ok := literalOption(arg.Value); ok {
							opts[arg.Name] = v
						}
					}
				}
				return opts
			}
		}
	}
	return hostOptions(doc, platform, opts)
}

// hostOptions is declaredPlatformOptions for a program whose targets are
// artifacts: the literal options of the first host of platform, and the
// language of the artifact holding it. A host is named through the import of
// its platform's package, and an artifact through its language's.
func hostOptions(doc *ast.Document, platform string, opts map[string]string) map[string]string {
	for _, r := range rootTargets(doc) {
		if r.platform == platform {
			if r.lang != "" {
				opts[LangOption] = r.lang
			}
			r.hostLiterals(opts)
			return opts
		}
	}
	return opts
}

// A rootTarget is an artifact written at the root of a file and the host in
// it, read from the AST: each is named through the import of the package
// that declares it, `sngl:language/…` or `sngl:platform/…`. A root that is
// its own host, `android.app`, has no language of its own to read.
type rootTarget struct {
	id             string
	lang, platform string
	artifact, host *ast.VisualNode
}

// hostLiterals writes the host's literal options into opts.
func (r rootTarget) hostLiterals(opts map[string]string) {
	nodeLiterals(r.host, opts)
}

func nodeLiterals(vn *ast.VisualNode, opts map[string]string) {
	for _, a := range vn.Args.Args {
		if arg, ok := a.(ast.Arg); ok && arg.Name != "" {
			if v, ok := literalOption(arg.Value); ok {
				opts[arg.Name] = v
			}
		}
	}
}

func rootTargets(doc *ast.Document) []rootTarget {
	tier := func(vn *ast.VisualNode, tier string) (string, bool) {
		sel, ok := vn.Target.(*ast.SelectExpr)
		if !ok {
			return "", false
		}
		id, ok := sel.Operand.(*ast.IdentExpr)
		if !ok {
			return "", false
		}
		for _, stmt := range doc.Stmts {
			if imp, ok := stmt.(*ast.Import); ok && imp.Alias == id.Name {
				return strings.CutPrefix(imp.Path, "sngl:"+tier+"/")
			}
		}
		return "", false
	}
	var out []rootTarget
	for _, stmt := range doc.Stmts {
		artifact, ok := stmt.(*ast.VisualNode)
		if !ok {
			continue
		}
		if name, ok := tier(artifact, "platform"); ok {
			out = append(out, rootTarget{id: artifact.ID, platform: name, artifact: artifact, host: artifact})
			continue
		}
		lang, ok := tier(artifact, "language")
		if !ok {
			continue
		}
		for _, inner := range artifact.Block.Stmts {
			host, ok := inner.(*ast.VisualNode)
			if !ok {
				continue
			}
			if name, ok := tier(host, "platform"); ok {
				out = append(out, rootTarget{id: artifact.ID, lang: lang, platform: name, artifact: artifact, host: host})
				break
			}
		}
	}
	return out
}

// NamedTarget is the language, the platform and the literal options of the
// root of doc whose `#id` is name, for a command that has to know its target
// before it checks the program: `sngl test --target`. A root that is its own
// host names no language, and the platform's own is the answer.
func NamedTarget(doc *ast.Document, name string) (lang, platform string, opts map[string]string, err error) {
	var have []string
	for _, r := range rootTargets(doc) {
		if r.id == "" {
			continue
		}
		have = append(have, r.id)
		if r.id != name {
			continue
		}
		opts = map[string]string{}
		nodeLiterals(r.artifact, opts)
		nodeLiterals(r.host, opts)
		lang = r.lang
		if lang == "" {
			if lang, _, err = ResolveLangPlat("", r.platform); err != nil {
				return "", "", nil, err
			}
		}
		return lang, r.platform, opts, nil
	}
	if len(have) == 0 {
		return "", "", nil, fmt.Errorf("unknown target %q: no root of the package carries an #id", name)
	}
	return "", "", nil, fmt.Errorf("unknown target %q (available: %s)", name, strings.Join(have, ", "))
}

// RegisteredTargets is every language and platform the binary registered.
func RegisteredTargets() ([]ir.Language, []ir.Platform) {
	var langs []ir.Language
	for _, name := range codegen.Langs() {
		if l := codegen.LookupLang(name); l != nil {
			langs = append(langs, l)
		}
	}
	var plats []ir.Platform
	for _, name := range codegen.Platforms() {
		if p := codegen.LookupPlatform(name); p != nil {
			plats = append(plats, p)
		}
	}
	return langs, plats
}

// ParsePackageFS merges every .sngl file at the root of fsys into the single
// document the checker takes, in name order.
//
// Name order rather than readdir order because a merged document's declaration
// positions end up in generated output, and a golden that depends on the
// filesystem's ordering is a golden that fails on someone else's machine.
func ParsePackageFS(fsys fs.FS) (*ast.Document, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, err
	}
	var doc *ast.Document
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".sngl") {
			continue
		}
		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		sibling, err := parser.Parse(e.Name(), data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		if doc == nil {
			doc = sibling
			continue
		}
		MergeInto(doc, sibling)
	}
	if doc == nil {
		return nil, fmt.Errorf("no .sngl files found")
	}
	return doc, nil
}

// MergeInto appends src's statements to dst.
//
// Imports come along. They stay file-scoped -- the checker groups a merged
// document's statements back by the file they were parsed from and gives each
// group its own import scope -- so an alias one file binds is still invisible
// to its siblings. Dropping them here instead meant a sibling could only use
// what the file named on the command line had imported.
func MergeInto(dst, src *ast.Document) {
	dst.Stmts = append(dst.Stmts, src.Stmts...)
	dst.Digest = ""
}

// NewResolver builds the resolver a check of dir uses. One is built per check,
// which is the lifetime any scheme session it opens inherits.
func NewResolver(dir string) *Resolver {
	return &Resolver{RootDir: dir, FS: ProjectFS(dir)}
}

// ProjectFS reads the project at dir through an os.Root, so a symlink inside
// it that points out of it is refused as surely as a `..` path: every scheme
// that reads the project through the FS it is handed -- a directory import,
// md:, js:'s node_modules -- is then held to the import root by the
// filesystem rather than by each one's check of a path. A directory os.Root
// cannot open is read plainly, and fails where it is read.
func ProjectFS(dir string) fs.FS {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return os.DirFS(dir)
	}
	return root.FS()
}

// NewFSResolver serves a package's imports out of fsys. rootDir stays empty,
// so a relative import escaping the FS root is an error rather than a read off
// the real filesystem.
func NewFSResolver(fsys fs.FS) *Resolver {
	return &Resolver{FS: fsys}
}

// Resolver resolves a package's imports. One is built per check (see Check),
// which is the lifetime any scheme session it opens inherits.
//
// A zero RootDir means a relative import escaping the FS root is an error
// rather than a read off the real filesystem, which is what an in-memory
// package wants.
type Resolver struct {
	RootDir string
	FS      fs.FS
	// Trust is what the project may fetch over the network: a git: or http:
	// import of a package its cache does not hold asks it for the host. Nil
	// refuses, so a resolver nobody thought about fetches nothing.
	Trust *trust.Policy
	// Wrote, where set, is told what each plugin's handler answered for an
	// import -- what the golden harness shows of a scheme's package.
	Wrote func(scheme, uri string, out *buildhost.Output)

	mu       sync.Mutex
	sessions map[string]codegen.SchemeImporter
}

func (r *Resolver) Resolve(fsys fs.FS, importPath string) ([]*ast.Document, error) {
	// Relative imports that escape the FS root (e.g. `../docui`) can't be
	// served by io/fs, so fall back to direct filesystem reads.
	if strings.Contains(importPath, "..") && r.RootDir != "" {
		abs := filepath.Clean(filepath.Join(r.RootDir, importPath))
		return resolveImportFromDir(abs)
	}
	// A sibling package is ordinarily written "./geom", which io/fs rejects:
	// fs.ValidPath has no "./" prefix. Clean gives the form ReadDir accepts.
	dir := path.Clean(importPath)
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil && r.RootDir != "" && strings.Contains(err.Error(), "path escapes") {
		// A directory import may leave the root -- `../docui` does, by
		// design, and only the reads a plugin makes are held to it -- so a
		// symlink that leaves it is read the way `..` is.
		return resolveImportFromDir(filepath.Join(r.RootDir, filepath.FromSlash(dir)))
	}
	if err != nil {
		return nil, fmt.Errorf("reading import dir %q: %w", importPath, err)
	}
	var docs []*ast.Document
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sngl") {
			continue
		}
		p := path.Join(dir, e.Name())
		data, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
		doc, err := parser.ParseShared(e.Name(), data)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", p, err)
		}
		docs = append(docs, doc)
	}
	return docs, nil
}

func resolveImportFromDir(dir string) ([]*ast.Document, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading import dir %q: %w", dir, err)
	}
	var docs []*ast.Document
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sngl") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", p, err)
		}
		doc, err := parser.ParseShared(e.Name(), data)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", p, err)
		}
		docs = append(docs, doc)
	}
	return docs, nil
}

// scheme returns the importer to resolve through: a session when the scheme
// offers one, so that whatever it caches lives exactly as long as this check.
func (r *Resolver) scheme(name string) codegen.SchemeImporter {
	imp := codegen.LookupScheme(name)
	sess, ok := imp.(codegen.SchemeSession)
	if !ok {
		return imp
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = map[string]codegen.SchemeImporter{}
	}
	if got, ok := r.sessions[name]; ok {
		return got
	}
	open := sess.NewSession()
	r.sessions[name] = open
	return open
}

func (r *Resolver) ResolveScheme(scheme, uri, dir string) (*ir.NativeImport, error) {
	imp := r.scheme(scheme)
	if imp == nil {
		return nil, fmt.Errorf("unknown import scheme %q", scheme)
	}
	// A native import can be the slowest single thing in a check (go: runs
	// the Go loader), and its cost is invisible in the "check" phase timing.
	start := time.Now()
	defer func() { slog.Info("resolve scheme", "uri", uri, "duration", time.Since(start)) }()
	if fsa, ok := imp.(codegen.FSAwareScheme); ok && r.FS != nil {
		return fsa.ResolveFS(uri, r.FS, dir)
	}
	return imp.Resolve(uri, dir)
}

// HasScheme reports whether an importer compiled into the compiler serves
// name: what a plugin may not take the name of, and what resolves before any
// plugin's scheme does.
func (r *Resolver) HasScheme(name string) bool {
	return codegen.LookupScheme(name) != nil || codegen.LookupFSScheme(name) != nil
}

// GenerateScheme runs a plugin's handler for uri, gated by r.Trust and stored
// in the default store, and returns the files it wrote.
func (r *Resolver) GenerateScheme(s *ir.Scheme, uri string) ([]*ast.Document, []string, error) {
	run := &plugin.Runner{Trust: r.Trust, Root: r.RootDir, FS: r.FS, Wrote: r.Wrote}
	return run.Generate(s, uri)
}

// The FS is returned alongside the documents so nested imports within the
// package resolve against it. (nil, nil, nil) means the scheme has no FS
// importer registered.
// netGate asks r.Trust whether the project -- the import root, which is what
// wrote the import -- may contact host.
func (r *Resolver) netGate(host string) error {
	subject := trust.Subject{Name: "."}
	if r.RootDir != "" {
		subject.Origin = trust.DirOrigin(r.RootDir)
	}
	return r.Trust.Check(trust.Request{Kind: trust.Net, Subject: subject, Value: host})
}

func (r *Resolver) ResolveSchemeFS(scheme, uri, dir string) ([]*ast.Document, fs.FS, error) {
	imp := codegen.LookupFSScheme(scheme)
	if imp == nil {
		return nil, nil, nil
	}
	var fsys fs.FS
	var err error
	if proj, ok := imp.(codegen.ProjectFSScheme); ok && r.FS != nil {
		fsys, err = proj.ResolveProjectFS(uri, r.FS, dir)
	} else if net, ok := imp.(codegen.NetworkScheme); ok {
		fsys, err = net.ResolveFSNet(uri, dir, r.netGate)
	} else {
		fsys, err = imp.ResolveFS(uri, dir)
	}
	if err != nil {
		return nil, nil, err
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, nil, fmt.Errorf("reading scheme FS root: %w", err)
	}
	var docs []*ast.Document
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sngl") {
			continue
		}
		data, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s: %w", e.Name(), err)
		}
		doc, err := parser.ParseShared(e.Name(), data)
		if err != nil {
			return nil, nil, fmt.Errorf("parsing %s: %w", e.Name(), err)
		}
		docs = append(docs, doc)
	}
	return docs, fsys, nil
}

// literalOption is an option value as the command line would spell it, and
// false for anything but a literal. `true` and `false` are declared names
// rather than literals, so `bubbletea(tests=true)` is read by name.
func literalOption(e ast.Expr) (string, bool) {
	if id, ok := e.(*ast.IdentExpr); ok && (id.Name == "true" || id.Name == "false") {
		return id.Name, true
	}
	lit, ok := e.(*ast.LiteralExpr)
	if !ok {
		return "", false
	}
	if s, ok := lit.StringValue(); ok {
		return s, true
	}
	return lit.Raw, true
}
