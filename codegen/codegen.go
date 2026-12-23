package codegen

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/imports"
	"duckfam.us/sngl/ir"
)

// NativeAlias produces a deterministic JS identifier for a native module
// import path. Used at both the call site (codegen/lang/javascript) and the
// import-prelude emission (codegen/platform/html) so they agree on the name.
//
//	"./lib"     → "__sngl_n_lib"
//	"../foo/x"  → "__sngl_n_foo_x"
//	"lodash"    → "__sngl_n_lodash"
//	"@scope/x"  → "__sngl_n_scope_x"
func NativeAlias(importPath string) string {
	var b strings.Builder
	b.WriteString("__sngl_n")
	prevSep := true
	for _, r := range importPath {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			if prevSep {
				b.WriteByte('_')
			}
			b.WriteRune(r)
			prevSep = false
		default:
			prevSep = true
		}
	}
	if prevSep && b.Len() == len("__sngl_n") {
		b.WriteString("_anon")
	}
	return b.String()
}

// LangTranslator translates SNGL expressions into a target language's syntax.
type LangTranslator interface {
	ir.Language

	GenerateIdentifier(name *ir.Ident) string

	TranslateIRLiteral(pkg *ir.Package, e ir.Expr) string

	ExportName(name string) string

	// NewFileEmitter returns a per-file emitter that owns header, imports,
	// body buffer, and source-map sidecar internally.
	NewFileEmitter(sink Sink, opts FileOptions) FileEmitter
}

// CInterop is how a language calls C. The IR describes C as C spells it --
// `#[c.native]` names, ir.CType, ir.CConvert -- and each language renders that
// as it reaches C: Go through cgo, C directly. A language that calls no C
// does not implement it.
type CInterop interface {
	// CType spells a C type: `*C.cairo_t` in Go, `cairo_t *` in C.
	CType(t *ir.CType) string
	// CConvert renders a conversion to a C type.
	CConvert(x *ir.CConvert) string
	// CCall renders c, a call of a C function, with its arguments rendered,
	// and converts what it returns back to SNGL's: a number, a C struct, and
	// what each `ref` it fills hands back (lower.RefParams).
	CCall(c *ir.Call, args []string) string
}

// UnimplementedFileEmitter is returned by languages that have not migrated to
// the FileEmitter surface; every emitting method errors.
type UnimplementedFileEmitter struct {
	Lang string
}

func (u *UnimplementedFileEmitter) Write(p []byte) (int, error) {
	return 0, fmt.Errorf("%s: FileEmitter not yet implemented", u.Lang)
}
func (u *UnimplementedFileEmitter) EvalExpr(ir.Expr) string          { return "" }
func (u *UnimplementedFileEmitter) EvalStmt(ir.Stmt) []string        { return nil }
func (u *UnimplementedFileEmitter) RequireImport(path string) string { return path }
func (u *UnimplementedFileEmitter) Close() error {
	return fmt.Errorf("%s: FileEmitter not yet implemented", u.Lang)
}

// FileOptions configures a per-file emitter.
type FileOptions struct {
	// Name is the output filename under the sink, e.g. "model.go".
	Name string
	// Source is the SNGL source filename for the generated-by header.
	// Empty suppresses the header.
	Source string
	// Platform identifies the platform in the generated-by header
	// (e.g. "gtk4"). Empty suppresses the header.
	Platform string
	// PackageName, when non-empty, is rendered as the file's package
	// declaration where the language requires one (Go, Kotlin). Empty
	// means the platform writes the package decl itself or the language
	// has no notion of one.
	PackageName string
	// Maps enables source-map emission: Go inline //line directives,
	// JS data-URL sourceMappingURL.
	Maps bool
	// OutDir is where the sink's files will come to rest on disk. The sink
	// alone does not say, since generation runs into a MemSink the caller
	// drains afterwards. Empty when the output never lands on disk
	// (playground, LSP preview), and source paths are then left unrewritten.
	OutDir string
	// CgoPreamble, when non-empty, is emitted immediately after the package
	// clause and before the regular import block (Go only). It holds the cgo
	// comment block plus its `import "C"` line, which must sit on their own
	// and precede other imports.
	CgoPreamble string
}

// FileEmitter is the per-file rendering surface. Languages own the concrete
// implementation so the platform's code stays lang-agnostic: it writes raw
// bytes and/or IR through the emitter, then Close flushes header, package
// decl, import block and body to the sink as one file.
//
// Imports are tracked internally; the platform never sees raw paths, and gets
// an alias back from RequireImport for one it registers explicitly.
type FileEmitter interface {
	io.Writer

	// EvalExpr translates an IR expression to its language form,
	// auto-registering any imports the expression references.
	EvalExpr(e ir.Expr) string

	// EvalStmt translates an IR statement to one or more lines. The
	// caller decides indentation/joining.
	EvalStmt(s ir.Stmt) []string

	// RequireImport registers a native package the emitted file needs,
	// returning the local alias the caller should use at the call site.
	// Repeated calls for the same path return the same alias.
	RequireImport(path string) string

	// Close flushes assembled file content to the sink and closes the
	// underlying writer. Idempotent; second call returns nil.
	Close() error
}

// PlatformGenerator produces output files from a checked SNGL document.
type PlatformGenerator interface {
	ir.Platform
	SupportedLangs() []string

	Generate(req *Request, sink Sink) error
}

// OptionConfigurable is optionally implemented by PlatformGenerators that
// accept CLI options affecting the type-check phase (not just code generation).
// The CLI calls Configure with the parsed --opt key=value map before checkDoc,
// so a platform's declarations can honor the supplied options.
type OptionConfigurable interface {
	Configure(opts map[string]string) error
}

// LanguageChooser is optionally implemented by a PlatformGenerator whose
// language follows from the program rather than from the root that builds it:
// android is Kotlin's, and a program that imports a Go package has its
// functions written into a Go library the Kotlin calls. It returns "" where
// the root's own language stands.
type LanguageChooser interface {
	LanguageFor(pkg *ir.Package) string
}

// ForeignIntrinsics is optionally implemented by a PlatformGenerator that
// renders an #[intrinsic] component from another platform's namespace.
// Naming a foreign primitive is otherwise an error (lower's ForeignPrimitive
// pass); a platform that does implement one says so here rather than having it
// assumed. No platform implements this today.
type ForeignIntrinsics interface {
	// ClaimsIntrinsic reports whether this platform emits the component
	// carrying this #[intrinsic] id, e.g. "android:Column".
	ClaimsIntrinsic(id string) bool
}

// ClaimsIntrinsicFunc returns p's foreign-intrinsic predicate, or nil when it
// claims none. Shaped for lower.Options.ClaimsIntrinsic, which cannot name this
// interface: lower is below codegen.
func ClaimsIntrinsicFunc(p PlatformGenerator) func(string) bool {
	if fi, ok := p.(ForeignIntrinsics); ok {
		return fi.ClaimsIntrinsic
	}
	return nil
}

// NativeWidgets is optionally implemented by a PlatformGenerator that renders a
// component a native mark names -- `#[kt.native]` on android, whose widgets are
// composables. Naming one on any other platform is an error (lower's
// ForeignPrimitive pass).
type NativeWidgets interface {
	// RendersNative reports whether this platform calls a component a native
	// mark of scheme names, e.g. "kotlin".
	RendersNative(scheme string) bool
}

// RendersNativeFunc returns p's native-widget predicate, or nil when it renders
// none. Shaped for lower.Options.RendersNative.
func RendersNativeFunc(p PlatformGenerator) func(string) bool {
	if nw, ok := p.(NativeWidgets); ok {
		return nw.RendersNative
	}
	return nil
}

// EntryCaller is optionally implemented by a PlatformGenerator whose package
// declares #[gen.entry] functions: which of them the entry it writes for a
// build calls, by name, so that a program carries no other.
type EntryCaller interface {
	CalledEntries(pkg *ir.Package, lang string, options *ir.StructLit) []string
}

// CalledEntriesFunc returns p's answer for a build in lang with options, or nil
// when it gives none. Shaped for lower.Options.CalledEntries.
func CalledEntriesFunc(p PlatformGenerator, lang string, options *ir.StructLit) func(*ir.Package) []string {
	ec, ok := p.(EntryCaller)
	if !ok {
		return nil
	}
	return func(pkg *ir.Package) []string { return ec.CalledEntries(pkg, lang, options) }
}

// PlatformAvailability is optionally implemented by PlatformGenerators whose
// component vocabulary depends on files outside this repository — today only
// gtk4 and its GIR file.
//
// An unavailable platform also stops contributing its sngl:platform/<id>
// declarations: the checker merges every registered platform's overrides
// regardless of build target, so overrides naming types it cannot resolve
// would fail every compile in the process.
type PlatformAvailability interface {
	// Unavailable returns nil when the platform can be used here, or an error
	// naming what is missing and how to supply it.
	Unavailable() error
}

// PlatformUnavailable reports why the named platform cannot be used in this
// environment, or nil when it can (including for platforms that do not
// implement PlatformAvailability, which are always usable). An unregistered
// name is reported as unavailable.
func PlatformUnavailable(name string) error {
	p := LookupPlatform(name)
	if p == nil {
		return fmt.Errorf("unknown platform %q", name)
	}
	if a, ok := p.(PlatformAvailability); ok {
		return a.Unavailable()
	}
	return nil
}

// PlatformRendersViewStatically reports whether the named platform writes a
// view body into the output as markup rather than as statements a host runs.
//
// It reads the capability rather than type-asserting an optional interface on
// the platform, because a type assertion is capability *detection* and cannot
// cross a process boundary: an out-of-process generator plugin can answer a
// method, but nothing here can assert its type. The capability is now written
// in the platform's own package, which is that argument carried the rest of the
// way -- there is no method to answer at all.
//
// A pair whose packages do not resolve answers false -- a caller with neither
// has none of this problem.
func PlatformRendersViewStatically(platform, language string) bool {
	f, err := CapsFor(language, platform)
	if err != nil {
		return false
	}
	return !f.ViewStatements
}

// PlatformDocs returns the SNGL declarations p contributes -- the source of
// its `sngl:platform/<id>` package -- or nil when it declares none or cannot
// be used here. gtk4 with a GIR it cannot read has no widget set for its
// overrides to be written against, so it contributes nothing rather than
// declarations no one can check.
func PlatformDocs(p PlatformGenerator) []*ast.Document {
	if p == nil {
		return nil
	}
	if a, ok := p.(PlatformAvailability); ok && a.Unavailable() != nil {
		return nil
	}
	return checker.PackageDocsFor("platform/" + p.PlatformIdentifier())
}

// LangDocs returns the SNGL declarations l contributes -- the source of its
// `sngl:language/<id>` package -- or nil when it declares none. The path is keyed by the language's
// own identifier, so Go's package is language/go.
func LangDocs(l LangTranslator) []*ast.Document {
	if l == nil {
		return nil
	}
	return checker.PackageDocsFor("language/" + l.LanguageIdentifier())
}

// TestRunner is optionally implemented by PlatformGenerators that provide
// their own test execution (e.g., browser-based testing for HTML).
//
// opts carries the same merged stdlib+lang+platform options struct that
// Generate receives via Request.Options. Platform implementations
// typically forward it to codegen.ApplyOptions to populate their Config.
type TestRunner interface {
	RunTests(pkg *ir.Package, lang LangTranslator, opts *ir.StructLit) ([]*TestResult, error)
}

// TestProber is optionally implemented by TestRunners that can detect
// whether their headless harness can run on the current host. When absent,
// callers assume the runner is always available. The Probe call must be
// cheap (no spawning processes, no network); reuse cached results across a
// single CLI invocation.
type TestProber interface {
	ProbeTest() (ok bool, reason string)
}

// TestResult holds the outcome of a single test.
type TestResult struct {
	Component string `json:",omitempty"`
	Desc      string `json:",omitempty"`
	Passed    bool   `json:",omitempty"`
	// Error is the human-readable failure text. When multiple soft
	// (`t.assert`) failures occurred their messages are joined with
	// newlines; a fatal failure (`t.must` or runtime error) appears as
	// the last entry.
	Error string `json:",omitempty"`
	// ErrorLine is the 1-based source line of the first failure. Zero
	// when not available.
	ErrorLine int `json:",omitempty"`
	// Failures is the structured list of every recorded failure, in the
	// order they happened. Empty on success.
	Failures []TestFailure `json:",omitempty"`
	Log      []string      `json:",omitempty"`
	Children []*TestResult `json:",omitempty"`
	Duration time.Duration `json:",omitempty"`
	// Skipped marks a result that never ran — a launcher whose
	// prerequisites are missing, or a test calling t.skip. It is neither
	// a pass nor a failure, so reporters must not fold it into either.
	Skipped    bool   `json:",omitempty"`
	SkipReason string `json:",omitempty"`
}

// TestFailure describes a single recorded failure on a test result.
type TestFailure struct {
	Line    int    `json:",omitempty"` // 1-based source line of the failing expression
	Message string `json:",omitempty"` // structured message, same shape as TestResult.Error
	Fatal   bool   `json:",omitempty"` // true for must() / runtime errors that halted the test
}

// PreviewStyler is optionally implemented by PlatformGenerators that want
// to provide CSS to style the HTML preview to resemble their target.
type PreviewStyler interface {
	PreviewCSS() string
}

// Snapshotter is optionally implemented by PlatformGenerators that capture
// their own screenshots (e.g., browser screenshots for HTML, terminal
// screenshots for bubbletea).
type Snapshotter interface {
	Snapshot(pkg *ir.Package, lang LangTranslator, width, height int) ([]byte, error)
}

// TextSnapshotter is optionally implemented by TUI platforms that can render
// their output as ANSI text. This provides a .txt alternative to PNG
// screenshots, useful for terminal-native documentation and diffing.
type TextSnapshotter interface {
	SnapshotText(pkg *ir.Package, lang LangTranslator, width, height int) ([]byte, error)
}

// BatchDoc pairs an identifier with a type-checked package and its
// language translator for batch snapshotting.
type BatchDoc struct {
	ID   string // unique identifier, used as result map key
	Pkg  *ir.Package
	Lang LangTranslator
}

// BatchSnapshotter is optionally implemented by platforms that can amortize
// build costs across multiple snapshots. The orchestrator groups documents
// by platform and calls BatchSnapshot instead of individual Snapshot calls.
type BatchSnapshotter interface {
	BatchSnapshot(docs []BatchDoc, width, height int) (map[string][]byte, error)
}

// BatchTextSnapshotter is optionally implemented by TUI platforms that can
// render multiple documents as ANSI text in a single build cycle.
type BatchTextSnapshotter interface {
	BatchSnapshotText(docs []BatchDoc, width, height int) (map[string][]byte, error)
}

// `sngl run` and `sngl build` are not interfaces: a target says what each does
// with a gen.run or gen.build in its build-tree node's body (sngl:x/gen), and
// what only Go can do for one is a CommandFunc it registers.

// TestLauncher launches a compiled SNGL program in agent mode and
// returns an RPC channel for the sngl test driver to use. Implementable
// by either a PlatformGenerator (custom build/launch lifecycle — e.g.
// android APK + adb forward) or a LangTranslator (default lifecycle —
// compile a binary and spawn it with stdin/stdout RPC). The driver
// tries the platform first and falls back to the language; the platform-then-language order
// a command is found in.
type TestLauncher interface {
	// LaunchTest compiles the package, spawns the agent-mode binary, and
	// returns a connected RPCChannel plus a Cleanup func the caller must
	// invoke when done. dir is the codegen output directory (already
	// populated with sources + the linked testagent runtime).
	LaunchTest(ctx context.Context, dir string, lang LangTranslator, opts *ir.StructLit) (RPCChannel, Cleanup, error)
}

// A ProgramRunner is a platform that builds the program it wrote to dir
// and runs it itself, once per run, rather than as a Go program is: win32's
// C, cross-compiled and run under Wine. A golden's `exec` runs one through
// it (internal/toolchain.Exec). A run that could not start, did not end in
// time or exited non-zero has its Err set.
type ProgramRunner interface {
	RunProgram(ctx context.Context, dir string, runs []ProgramRun) (output string, ran []ProgramRan, err error)
}

// A ProgramRun is one execution of a program: its arguments and its stdin.
type ProgramRun struct {
	Args  []string
	Stdin []byte
}

// A ProgramRan is what one ProgramRun printed, and how it ended.
type ProgramRan struct {
	Stdout, Stderr string
	Err            error
}

// SkipError signals that a target's prerequisites are missing on the
// host (e.g. pkg-config can't find gtk4). sngl test surfaces this as
// a SKIP line rather than a FAIL. Match via errors.As.
type SkipError struct {
	Reason string
}

func (e *SkipError) Error() string { return "skip: " + e.Reason }

// RPCChannel is a full-duplex byte stream over which the driver and a
// running testagent exchange JSON-RPC messages.
type RPCChannel interface {
	io.ReadWriteCloser
}

// Cleanup runs after the driver finishes with the channel. Idempotent.
type Cleanup func()

// HTTPCompiler is optionally implemented by LangTranslators that can generate
// HTTP server code. The html platform's route mode delegates all
// language-specific code generation to this interface: handler scaffolding,
// framework-specific mux syntax for dynamic route paths, server start
// (main/ListenAndServe equivalents), and the chosen filenames for the emitted
// output package. The platform itself stays language- and framework-agnostic.
type HTTPCompiler interface {
	CompileHTTP(req *HTTPRequest) ([]*OutputFile, error)
}

// ServesRoutes reports whether the language named serves a document per
// route at run time rather than having each written out at build time: it
// implements HTTPCompiler. The one answer to "static site or server", which
// the html platform's documents and its route mode both ask.
func ServesRoutes(lang string) bool {
	_, ok := LookupLang(lang).(HTTPCompiler)
	return ok
}

// Untranslated is optionally implemented by a PlatformGenerator that
// generates a program in the `none` language itself -- html, whose static
// site is the browser's to run. Every other platform built in `none` has
// nothing to generate: the interpreter runs the program.
type Untranslated interface {
	GeneratesUntranslated() bool
}

// GeneratesUntranslated reports whether the platform named answers
// the `none` language with output of its own (Untranslated).
func GeneratesUntranslated(platform string) bool {
	u, ok := LookupPlatform(platform).(Untranslated)
	return ok && u.GeneratesUntranslated()
}

// HTTPRequest describes what the platform needs the language to generate.
// Route paths are abstract templates (e.g. "/users/{name}"); the language
// translates {param} placeholders into its framework's routing syntax.
type HTTPRequest struct {
	Pkg     *ir.Package // v2 checked IR
	Package string      // target package name (e.g., "main", "ui")
	Main    bool        // generate standalone server with main()
	// Executable says the build becomes a binary, so the package is main.
	Executable bool
	Framework  string // HTTP framework: "net/http", "gin", "echo"
	// Listen is the host:port main() serves on, the language's default when
	// empty.
	Listen string
	Routes []HTTPRoute // window → route mapping
	// RenderHTML returns a baked static HTML body for a route. It serves
	// routes with no server actions, where the page is a constant; a route
	// that has them renders through HTTPRoute.Render instead, whose IR-expr
	// holes the language fills against per-session state.
	RenderHTML func(routeIdx int) string
}

// HTTPRoute maps a document to an HTTP route.
type HTTPRoute struct {
	Name   string   // handler function name (e.g., "handleHome")
	Path   string   // URL path template: "/", "/about", "/users/{name}"
	Title  string   // page title
	Params []string // route parameter names extracted from Path (e.g., ["name"])
	DocIdx int      // index of the route's document, which RenderHTML is handed
	// Surface is the node the route's document is written from, html's
	// Window: a language reads the params cell the route binds off it.
	Surface *ir.NodeInst
	Actions []HTTPAction // server-state form actions (POST handlers)

	// Render is a static HTML skeleton interleaved with IR-expr holes, which
	// the target language fills against the route's State. nil when the route
	// has no server-rendered content.
	Render *RouteRender
	// StateVars are the component state fields surfaced to the server State
	// struct.
	StateVars []StateVar
}

// HTTPAction describes a form-based server action triggered by an event handler
// whose mutation crosses the target-language boundary (e.g. invokes a go:
// function where a Go server serves the page).
type HTTPAction struct {
	Name string // action identifier (e.g., "action0")
	// Mutations is the full type-checked handler body, visual/DOM-patch
	// statements included.
	//
	// Deprecated: use LogicalMutations, which excludes those.
	Mutations []ir.Stmt
	// LogicalMutations is the handler's state-mutation IR with visual/DOM-patch
	// statements removed.
	LogicalMutations []ir.Stmt
}

// StateVar is a component state field surfaced to the server State struct.
type StateVar struct {
	Name string
	Type *ir.Type
	Init ir.Expr // what a new session holds; nil for the type's zero
}

// RouteHoleKind classifies a dynamic slot in a server-rendered page.
type RouteHoleKind int

const (
	HoleText RouteHoleKind = iota // interpolate Expr (string-coerced)
	HoleAttr                      // attribute value = Expr
	HoleIf                        // reactive if: Cond + Then/Else skeletons
	HoleFor                       // reactive for: Iter + element skeleton
)

// RouteHole is a dynamic insertion point in a route's HTML skeleton.
type RouteHole struct {
	Kind RouteHoleKind
	Expr ir.Expr      // text/attr/if-cond/for-iter expression (language-agnostic)
	Attr string       // attribute name (HoleAttr)
	Key  string       // loop var (HoleFor)
	Then *RouteRender // HoleIf/HoleFor nested skeleton
	Else *RouteRender // HoleIf else skeleton
}

// RouteRender is a static HTML skeleton interleaved with holes. Chunks[i] is
// emitted, then Holes[i] (if present), alternating. Invariant:
// len(Chunks) == len(Holes)+1.
type RouteRender struct {
	Chunks []string
	Holes  []RouteHole
}

// WASMCompiler is optionally implemented by LangTranslators that can compile
// imported packages to WebAssembly with JS bindings. Platforms like HTML check
// for this interface to enable go: (or other scheme) imports at runtime.
type WASMCompiler interface {
	// BuildWASM compiles a package to WASM and returns the binary.
	// projectDir is the project root (for module resolution).
	// importPath is the Go/native package path.
	// funcs lists which functions need JS bindings.
	BuildWASM(projectDir, importPath string, funcs []WASMFunc) ([]byte, error)

	// WASMExecJS returns the runtime support JS needed to bootstrap WASM
	// (e.g., Go's wasm_exec.js).
	WASMExecJS() ([]byte, error)
}

// WASMFunc describes a function to expose from WASM to JavaScript.
type WASMFunc struct {
	Name       string
	ParamTypes []string
	ReturnType string
	// HasErrorReturn reports whether the underlying Go function has a
	// trailing error result (already stripped from ReturnType). The bridge
	// must consume it from the call and surface failures to JS.
	HasErrorReturn bool
}

// CCompiler is optionally implemented by LangTranslators that can emit C FFI
// call sites via cgo. Checked via type assertion at codegen time.
type CCompiler interface {
	// EmitCHeader returns the cgo preamble comment block and `import "C"` line
	// for the headers the program's c.link directives name. Called once per
	// output file. Returns empty string when links is empty.
	EmitCHeader(links []*ir.CLink) string
	// CSources is the files the language compiles into pkg's program beside
	// the ones its platform generated: the sources its c.links ship, and
	// what its C functions' callbacks need, keyed by the path relative to
	// the output directory.
	CSources(pkg *ir.Package, generated map[string][]byte) (map[string][]byte, error)
}

// MutationModelEmitter is optionally implemented by platforms that emit a
// static tree once, then generate targeted updater functions to patch it.
type MutationModelEmitter interface {
	BuildMutationModel(req *Request, analysis *CommonAnalysis) (*MutationModel, error)
	EmitFromMutation(m *MutationModel, req *Request, sink Sink) error
}

// RenderModelEmitter is optionally implemented by platforms that re-render the
// full view from state on every change, letting the framework diff.
type RenderModelEmitter interface {
	BuildRenderModel(req *Request, analysis *CommonAnalysis) (*RenderModel, error)
	EmitFromRender(m *RenderModel, req *Request, sink Sink) error
}

// MutationCompilerFactory keeps the singleton Generator stateless: each call
// returns a fresh compilation owning the per-request build state across
// BuildMutationModel and EmitFromMutation.
type MutationCompilerFactory interface {
	NewMutationCompiler() MutationModelEmitter
}

// RenderCompilerFactory is the render-loop counterpart to
// MutationCompilerFactory.
type RenderCompilerFactory interface {
	NewRenderCompiler() RenderModelEmitter
}

// OutputFile represents a single generated file. WriteTo is lazy, so template
// execution is deferred to write time.
type OutputFile struct {
	Name    string // relative path, e.g. "model.go"
	WriteTo func(w io.Writer) (int64, error)
}

func BytesFile(name string, content []byte) *OutputFile {
	return &OutputFile{
		Name: name,
		WriteTo: func(w io.Writer) (int64, error) {
			n, err := w.Write(content)
			return int64(n), err
		},
	}
}

// WriterFile creates an OutputFile whose content write puts to the writer
// when the file is written. The writes are buffered, since a sink's writer
// may be a bare file, and the first error is kept and the writes after it
// dropped, so write need not check each one.
func WriterFile(name string, write func(w io.Writer)) *OutputFile {
	return &OutputFile{
		Name: name,
		WriteTo: func(w io.Writer) (int64, error) {
			bw := bufio.NewWriter(w)
			cw := &countWriter{w: bw}
			write(cw)
			if err := bw.Flush(); cw.err == nil {
				cw.err = err
			}
			return cw.n, cw.err
		},
	}
}

type countWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (cw *countWriter) Write(p []byte) (int, error) {
	if cw.err != nil {
		return 0, cw.err
	}
	n, err := cw.w.Write(p)
	cw.n += int64(n)
	cw.err = err
	return n, err
}

// FileAsset records a file that must be copied to the output directory.
type FileAsset struct {
	SrcPath string // absolute path on disk
	OutPath string // relative path in output (e.g. "assets/sngl.svg")
	Data    []byte // optional: contents already read by the optimizer
}

// Request is the input to a platform generator.
type Request struct {
	Doc        *ast.Document // Deprecated: use Pkg. Will be removed when all platforms are ported.
	Pkg        *ir.Package   // v2 checked IR
	Lang       LangTranslator
	Options    *ir.StructLit // merged stdlib+lang+platform options for this output target
	Source     string        // source .sngl filename (base name only)
	FileAssets []FileAsset   // file: assets to copy to output
	// ProjectFS is the filesystem the project sources were read from. Used
	// by platforms that resolve native imports (`js:`, `go:`) at codegen
	// time so the same code path serves CLI (os.DirFS) and the in-memory
	// playground. May be nil; callers that need it must fall back to
	// os.DirFS(projectDir) from the options struct.
	ProjectFS fs.FS
	// Maps enables source-map generation: position tracking on, sourcemap
	// sidecars emitted via CodeWriter. Sourced from the artifact's "maps"
	// prop, where it declares one.
	Maps bool
	// OutDir is where the generated files will be written. Only source-map
	// emission reads it; see FileOptions.OutDir.
	OutDir string
	// Fold starts the build-time evaluation a target writing markup writes its
	// documents with (optimize.NewFold), configured as the build that lowered
	// Pkg was: its trust, its evaluation cache, its project directory. Nil for
	// a caller that did not run the build pipeline; a platform that needs one
	// builds its own.
	Fold func() Fold
}

// Fold is a build-time evaluation over a lowered package, for a target that
// writes its view out rather than running it: which document a page is, what
// a loop's iterations are, and each document's tree folded with them bound.
// Which documents a program has is the target's to decide; this is what it
// decides with. A child shares what its parent has evaluated and binds what it
// adds without touching the parent.
type Fold interface {
	Child() Fold
	// Eval is e's value, where the build can know it.
	Eval(e ir.Expr) (any, bool)
	// Expr and Stmts fold what they are handed, unrolling a constant loop.
	Expr(e ir.Expr) ir.Expr
	Stmts(stmts []ir.Stmt) []ir.Stmt
	// Clone copies statements so a fold may rewrite them, sharing every
	// declaration they name and every loop body, which the fold copies when it
	// reaches one. A caller that writes into a loop body copies it first.
	Clone(stmts []ir.Stmt) []ir.Stmt
	// Decide is a condition's value, where the build can know it.
	Decide(cond ir.Expr) (value, ok bool)
	// LoopItems is what a loop iterates, where the build can know it; past the
	// static unroll limit it is an error on the fold.
	LoopItems(fs *ir.For) ([]any, bool)
	// BindLoop binds one iteration's variables in this fold.
	BindLoop(fs *ir.For, i int, item any)
	// Bind binds a symbol's value in this fold.
	Bind(sym ir.Symbol, v any)
	// Answer makes every call of the intrinsic id fold to v in this fold and
	// its children -- `pages.current`, in the document written for a page.
	Answer(id string, v any)
	// Fail records err as the fold's error, unless it has one.
	Fail(err error)
	Err() error
	// TakeFileAssets is the file: assets this fold resolved since the last
	// call, and forgets them.
	TakeFileAssets() []FileAsset
	// SettleNatives answers, before the first document is written, the pure
	// native calls that only a loop's binding makes constant: probe walks the
	// documents with the fold it is handed, and each round runs what it could
	// not answer as one program.
	SettleNatives(probe func(Fold) error) error
	// NativesAsked counts the native calls a probe round has asked to run so
	// far, across this fold and every fold it shares the round with; zero
	// outside a probe.
	NativesAsked() int
	// HoldsNativeCall reports whether s holds a pure native call the fold
	// could evaluate.
	HoldsNativeCall(s ir.Stmt) bool
}

// Document is one document as a static target writes it.
type Document struct {
	// Surface is the node the document is written from -- the first primitive
	// marked #[gen.renders(surface)] no `if` over state and no `for` can take
	// away, html's Window -- and nil for a harness that renders its root
	// component in its place, whose body Body then is.
	Surface *ir.NodeInst
	Body    []ir.Stmt
	// Page is the page of a nav.stack this document is written for, the
	// node standing for it carrying the page's record (ir.NodeInst.Record);
	// nil for a document that holds no stack. The stack stands for it alone in
	// Body.
	Page *ir.NodeInst
	// Absent is the handles of the nodes on the stack's other pages, which
	// the package's funcs, shared by every document, may still write.
	Absent map[string]bool
	// Fold is the fold Body was folded with, holding what this document binds.
	Fold Fold
	// FileAssets are the file: assets only this document's fold resolved.
	FileAssets []FileAsset
}

// SplitScheme separates a scheme prefix (e.g. "go") from the rest of an import
// path. Returns ("", path) when no scheme is present.
func SplitScheme(path string) (scheme, uri string) {
	return imports.ParseScheme(path)
}

// GoImports is the `go:` imports pkg makes, in the order it makes them. A
// target that is not Go reaches their declarations through a bridge of its
// own (android's golib), keyed by each import's NativeImport.ImportPath, which
// is what an imported declaration's Foreign.Path holds.
func GoImports(pkg *ir.Package) []*ir.Import {
	if pkg == nil {
		return nil
	}
	var out []*ir.Import
	for _, imp := range pkg.Imports {
		if imp == nil || imp.Native == nil {
			continue
		}
		if scheme, _ := SplitScheme(imp.Path); scheme == "go" {
			out = append(out, imp)
		}
	}
	return out
}

// IsGoImported reports whether fn is a function one of pkg's `go:` imports
// declares, rather than one a #[foreign] mark or another scheme gave a
// foreign name.
func IsGoImported(pkg *ir.Package, fn *ir.Func) bool {
	if fn == nil || fn.Foreign.Name == "" || fn.Foreign.Scheme != "" || fn.Foreign.Marked {
		return false
	}
	for _, imp := range GoImports(pkg) {
		if imp.Native.ImportPath == fn.Foreign.Path {
			return true
		}
	}
	return false
}

// IsGoImportedStruct reports whether sd is a struct one of pkg's `go:` imports
// declares (one of its NativeImport.Structs, which android bridges as a
// record), rather than the program's own or one a #[foreign] mark or another
// scheme gave a foreign name.
func IsGoImportedStruct(pkg *ir.Package, sd *ir.StructDef) bool {
	if pkg == nil || sd == nil || sd.Foreign.Name == "" || sd.Foreign.Scheme != "" || sd.Foreign.Marked {
		return false
	}
	for _, imp := range pkg.Imports {
		if imp == nil || imp.Native == nil || imp.Native.ImportPath != sd.Foreign.Path {
			continue
		}
		if scheme, _ := SplitScheme(imp.Path); scheme != "go" {
			continue
		}
		// One of the structs the import declares, which the bridge declares
		// too; Origin is what makes a build's copy, or another file's import
		// of the package, the same struct.
		for _, s := range imp.Native.Structs {
			if s == sd || s.Foreign.Origin != nil && s.Foreign.Origin == sd.Foreign.Origin {
				return true
			}
		}
	}
	return false
}

// Header returns a generated-file comment for the given platform and comment
// style.  When source is empty (playground, tests, etc.) it returns "".
func Header(platform, source, commentStart, commentEnd string) string {
	if source == "" {
		return ""
	}
	return commentStart + "Code generated by sngl (" + platform + ") from " + source + "; DO NOT EDIT." + commentEnd + "\n\n"
}
