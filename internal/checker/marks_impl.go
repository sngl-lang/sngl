package checker

import (
	"fmt"
	"go/token"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/mod/module"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/imports"
	"duckfam.us/sngl/ir"
)

// markImpls binds each macro the compiler implements to the code that runs
// for it, and says nothing else about one. A declaration with no entry here is
// a mark that would resolve and then do nothing.
var markImpls = map[markKey]markImpl{
	{"internal/marks", "builtin"}:   markBuiltin,
	{"internal/marks", "intrinsic"}: markIntrinsic,
	// sngl:builtin's private copies, which keep the package free of imports.
	{"builtin", "_builtin"}:                  markBuiltin,
	{"builtin", "_intrinsic"}:                markIntrinsic,
	{"build", "opt"}:                         markBuildOpt,
	{"family", "crosses"}:                    markFamilyCrosses,
	{"family", "eventless"}:                  markFamilyEventless,
	{"macro", "wildcard"}:                    markWildcard,
	{"macro", "construct"}:                   markConstruct,
	{"macro", "foreign"}:                     markForeign,
	{"macro", "owned"}:                       markOwned,
	{"macro", "retains"}:                     markRetains,
	{"macro", "moves"}:                       markMoves,
	{"language/c", "native"}:                 markCNative,
	{"language/c", "context"}:                markCContext,
	{"language/c", "type"}:                   markCType,
	{"language/c", "release"}:                markCRelease,
	{"language/c", "static"}:                 markCStatic,
	{"language/c", "outs"}:                   markCOuts,
	{"language/c", "frees"}:                  markCFrees,
	{"macro", "unusable"}:                    markUnusable,
	{"macro", "untracked"}:                   markUntracked,
	{"language/kotlin", "native"}:            markKotlinNative,
	{"language/kotlin", "source"}:            markKotlinSource,
	{"language/kotlin", "override"}:          markKotlinOverride,
	{"language/kotlin", "self"}:              markKotlinSelf,
	{"language/go", "native"}:                markGoNative,
	{"language/go", "async"}:                 markGoAsync,
	{"language/go", "export"}:                markGoExport,
	{"language/js", "native"}:                markJSNative,
	{"x/gen", "can"}:                         markGenCan,
	{"x/gen", "cannot"}:                      markGenCannot,
	{"x/gen", "wants"}:                       markGenWants,
	{"x/gen", "renders"}:                     markGenRenders,
	{"x/gen", "name"}:                        markGenName,
	{"x/gen", "native"}:                      markGenNative,
	{"x/gen", "protocol"}:                    markGenProtocol,
	{"x/gen", "connects"}:                    markGenConnects,
	{"x/gen", "fires"}:                       markGenFires,
	{"x/gen", "entry"}:                       markGenEntry,
	{"ui/markup/md", "order"}:                markMdOrder,
	{"json", "identifier"}:                   markJSONIdentifier,
	{"http", "identifier"}:                   markHTTPIdentifier,
	{"grpc", "message"}:                      markGRPCMessage,
	{"grpc", "field"}:                        markGRPCField,
	{"grpc", "value"}:                        markGRPCValue,
	{"platform/android", "permission"}:       markAndroidPermission,
	{"platform/android", "libraryFrom"}:      markAndroidLibraryFrom,
	{"platform/android", "service"}:          markAndroidService,
	{"platform/android", "feature"}:          markAndroidFeature,
	{"platform/android", "queries"}:          markAndroidQueries,
	{"platform/android", "resource"}:         markAndroidResource,
	{"platform/android", "asset"}:            markAndroidAsset,
	{"platform/android", "nativeLib"}:        markAndroidNativeLib,
	{"platform/android", "component"}:        markAndroidComponent,
	{"platform/android", "launches"}:         markAndroidLaunches,
	{"platform/android/manifest", "element"}: markManifestElement,
}

// markAndroidPermission implements #[android.permission("…")]: a permission
// an android app asks for wherever the declaration is reached, written on the
// native or primitive that needs it -- the one an override calls -- so the
// build collects what the program uses rather than guessing from what it
// imports.
func markAndroidPermission(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[android.permission] requires a non-empty name")
	}
	var info *ir.DeclInfo
	switch d := m.sym.(type) {
	case *ir.Func:
		info = &d.DeclInfo
	case *ir.Component:
		info = &d.DeclInfo
	default:
		return fmt.Errorf("#[android.permission] cannot mark %s; only a function or a component is reached", ast.DeclFormName(m.decl))
	}
	if !slices.Contains(info.Permissions, name) {
		info.Permissions = append(info.Permissions, name)
	}
	return nil
}

// markAndroidService implements #[android.service(…)]: a service an android
// app's manifest declares wherever the declaration is reached, collected as
// its permissions are.
func markAndroidService(m *mark) error {
	svc := ir.AndroidService{
		Class:                 m.args.String("class"),
		ForegroundServiceType: m.args.String("foregroundServiceType"),
		Action:                m.args.String("action"),
		Exported:              m.args.Bool("exported"),
	}
	var info *ir.DeclInfo
	switch d := m.sym.(type) {
	case *ir.Func:
		info = &d.DeclInfo
	case *ir.Component:
		info = &d.DeclInfo
	default:
		return fmt.Errorf("#[android.service] cannot mark %s; only a function or a component is reached", ast.DeclFormName(m.decl))
	}
	if svc.Class == "" {
		return fmt.Errorf("#[android.service] requires a non-empty class")
	}
	for _, have := range info.Services {
		if have == svc {
			return nil
		}
		if have.Class == svc.Class {
			return fmt.Errorf("#[android.service(%q)] is declared twice, and differently", svc.Class)
		}
	}
	info.Services = append(info.Services, svc)
	return nil
}

// markAndroidFeature implements #[android.feature("…", required=…)]: a
// <uses-feature> of an android app's manifest wherever the declaration is
// reached, as a manifest.feature is where it is rendered.
func markAndroidFeature(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[android.feature] requires a non-empty name")
	}
	attrs := []ir.ManifestAttr{{Name: "name", Value: name}}
	if m.args.Has("required") {
		attrs = append(attrs, ir.ManifestAttr{Name: "required", Value: strconv.FormatBool(m.args.Bool("required"))})
	}
	return m.addManifest("feature", ir.ManifestElement{Tag: "uses-feature", Attrs: attrs})
}

// markAndroidQueries implements #[android.queries(…)]: what the app looks for
// among the others installed wherever the declaration is reached, a package by
// its name or the apps answering an intent.
func markAndroidQueries(m *mark) error {
	pkg, action := m.args.String("package"), m.args.String("action")
	if (pkg == "") == (action == "") {
		return fmt.Errorf("#[android.queries] names a package or an action, and one of them")
	}
	named := func(tag, value string) ir.ManifestElement {
		return ir.ManifestElement{Tag: tag, Attrs: []ir.ManifestAttr{{Name: "name", Value: value}}, Pos: m.attr.Pos}
	}
	var data []ir.ManifestAttr
	for _, of := range []string{"scheme", "host", "mimeType"} {
		if v := m.args.String(of); v != "" {
			data = append(data, ir.ManifestAttr{Name: of, Value: v})
		}
	}
	if pkg != "" {
		if len(data) > 0 {
			return fmt.Errorf("#[android.queries]: %s is an intent's, and it names a package", data[0].Name)
		}
		return m.addManifest("queries", ir.ManifestElement{Tag: "queries", Children: []ir.ManifestElement{named("package", pkg)}})
	}
	intent := ir.ManifestElement{Tag: "intent", Children: []ir.ManifestElement{named("action", action)}, Pos: m.attr.Pos}
	if len(data) > 0 {
		intent.Children = append(intent.Children, ir.ManifestElement{Tag: "data", Attrs: data, Pos: m.attr.Pos})
	}
	return m.addManifest("queries", ir.ManifestElement{Tag: "queries", Children: []ir.ManifestElement{intent}})
}

// markAndroidResource, markAndroidAsset and markAndroidNativeLib implement
// #[android.resource("raw", "chime.ogg")], #[android.asset("tiles.bin")] and
// #[android.nativeLib("libtiles.so", "arm64-v8a")]: a file the app holds
// wherever the declaration is reached, as a res.file, an apk.asset and an
// apk.nativeLib are where they are rendered.
func markAndroidResource(m *mark) error {
	return m.addFile("resource", "res:file", "type", "src", "name", "qualifiers")
}

func markAndroidAsset(m *mark) error { return m.addFile("asset", "apk:asset", "src", "path") }

func markAndroidNativeLib(m *mark) error {
	return m.addFile("nativeLib", "apk:nativeLib", "src", "abi")
}

// addFile has the marked declaration bring the file its src names, read now as
// a #[kt.source]'s is, as the element of tag holding each argument of args.
func (m *mark) addFile(name, tag string, args ...string) error {
	e := ir.ManifestElement{Tag: tag}
	for _, a := range args {
		e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: a, Value: m.args.String(a)})
	}
	src := m.args.String("src")
	_, data, err := m.c.readBesideFile(m.attr.Pos, src, "file")
	if err != nil {
		return fmt.Errorf("#[android.%s(%q)]: %w", name, src, err)
	}
	e.Data = data
	return m.addManifest(name, e)
}

// addManifest has the marked declaration bring e, an entry of the <manifest> or
// a file, where it is reached. name is the mark's.
func (m *mark) addManifest(name string, e ir.ManifestElement) error {
	var info *ir.DeclInfo
	switch d := m.sym.(type) {
	case *ir.Func:
		info = &d.DeclInfo
	case *ir.Component:
		info = &d.DeclInfo
	default:
		return fmt.Errorf("#[android.%s] cannot mark %s; only a function or a component is reached", name, ast.DeclFormName(m.decl))
	}
	e.In, e.Pos = ir.ManifestRoot, m.attr.Pos
	info.Manifest = append(info.Manifest, e)
	return nil
}

// markAndroidLibraryFrom implements #[android.libraryFrom("coord", "sha256")]:
// each instance of the component names a Maven library in those props, which
// are const strings so they are there to read where the node is written. A
// third, `jvm`, names the const bool that says the library needs the JVM
// tools.
func markAndroidLibraryFrom(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[android.libraryFrom] cannot mark %s; only a component has instances", ast.DeclFormName(m.decl))
	}
	names := [2]string{m.args.String("coord"), m.args.String("sha256")}
	for _, name := range names {
		p := comp.PropNamed(name)
		if p == nil {
			return fmt.Errorf("#[android.libraryFrom]: %s declares no prop %q", comp.Name, name)
		}
		if !p.Const || p.Holds() == nil || p.Holds().Kind != ir.TypeString {
			return fmt.Errorf("#[android.libraryFrom]: the prop %q is a const string, which a build reads where the node is written", name)
		}
	}
	jvm := m.args.String("jvm")
	if jvm != "" {
		p := comp.PropNamed(jvm)
		if p == nil {
			return fmt.Errorf("#[android.libraryFrom]: %s declares no prop %q", comp.Name, jvm)
		}
		if !p.Const || p.Holds() == nil || p.Holds().Kind != ir.TypeBool {
			return fmt.Errorf("#[android.libraryFrom]: the prop %q is a const bool, which a build reads where the node is written", jvm)
		}
	}
	comp.LibraryProps = &ir.LibraryProps{Coord: names[0], SHA256: names[1], JVM: jvm}
	return nil
}

// markManifestElement implements #[manifest.element("tag")]: each instance
// of the component is one element of an android app's manifest, written from
// its props, which are const strings, bools, ints and maps of strings so they are there to
// read where the node is written.
func markManifestElement(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[manifest.element] cannot mark %s; only a component has instances", ast.DeclFormName(m.decl))
	}
	tag := m.args.String("tag")
	if tag == "" {
		return fmt.Errorf("#[manifest.element] requires a non-empty tag")
	}
	for p := range comp.ValueProps() {
		if !p.Const || !manifestProp(p.Holds()) {
			return fmt.Errorf("#[manifest.element]: the prop %q is a const string, bool, int or map of strings, which a build reads where the node is written", p.Name)
		}
	}
	comp.ManifestTag = tag
	return nil
}

// manifestProp reports whether a manifest declaration's prop may hold t.
func manifestProp(t *ir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeString, ir.TypeBool, ir.TypeInt:
		return true
	case ir.TypeMap:
		return len(t.Elems) == 2 && t.Elems[0].Kind == ir.TypeString && t.Elems[1].Kind == ir.TypeString
	}
	return false
}

// markJSONIdentifier implements #[json.identifier("name")]: the name a struct
// field or an enum member is written under in JSON. A fact about the format
// rather than the field, so the field keeps its own name everywhere else and
// only an encoder reads this one.
func markJSONIdentifier(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[json.identifier] requires a non-empty name")
	}
	switch d := m.sym.(type) {
	case *ir.StructField:
		if n := markedNames(m.decl); n > 1 {
			return fmt.Errorf("#[json.identifier(%q)] marks %d fields at once; one key cannot name several fields", name, n)
		}
		d.JSON = name
	case *ir.EnumMember:
		d.JSON = name
	default:
		return fmt.Errorf("#[json.identifier] cannot mark %s; only a struct field or an enum member has a name in JSON", ast.DeclFormName(m.decl))
	}
	return nil
}

// markHTTPIdentifier implements #[http.identifier("name")]: the key a field of
// a request's query struct is sent under, where it is no SNGL identifier.
func markHTTPIdentifier(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[http.identifier] requires a non-empty name")
	}
	d, ok := m.sym.(*ir.StructField)
	if !ok {
		return fmt.Errorf("#[http.identifier] cannot mark %s; only a struct field is a query parameter", ast.DeclFormName(m.decl))
	}
	if n := markedNames(m.decl); n > 1 {
		return fmt.Errorf("#[http.identifier(%q)] marks %d fields at once; one key cannot name several fields", name, n)
	}
	d.HTTP = name
	return nil
}

// markGRPCMessage implements #[grpc.message("pkg.Name")]: the protobuf
// message a struct is.
func markGRPCMessage(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[grpc.message] requires a non-empty name")
	}
	d, ok := m.sym.(*ir.StructDef)
	if !ok {
		return fmt.Errorf("#[grpc.message] cannot mark %s; only a struct is a message", ast.DeclFormName(m.decl))
	}
	d.Proto = name
	return nil
}

// markGRPCField implements #[grpc.field(number, kind)]: a struct field's
// protobuf number, and its kind where its type says less than the wire does.
// Whether the kind fits the type is the call's to say (ir.CodecProblem),
// since a generic struct's field has no type yet.
func markGRPCField(m *mark) error {
	var into *ir.ProtoField
	switch d := m.sym.(type) {
	case *ir.StructField:
		if n := markedNames(m.decl); n > 1 {
			return fmt.Errorf("#[grpc.field] marks %d fields at once; one number cannot name several fields", n)
		}
		into = &d.Proto
	case *ir.EnumMember:
		into = &d.Oneof
	default:
		return fmt.Errorf("#[grpc.field] cannot mark %s; only a struct field or a oneof's member has a protobuf number", ast.DeclFormName(m.decl))
	}
	n := m.args.Int("number")
	if n < 1 || n > 536870911 || n >= 19000 && n <= 19999 {
		return fmt.Errorf("#[grpc.field(%d)]: a field number is from 1 to 536870911, outside 19000-19999", n)
	}
	into.Number = int(n)
	if k := m.args.Ident("kind"); k != "" && k != "inferred" {
		into.Kind = ir.ProtoKind(k)
	}
	return nil
}

// markGRPCValue implements #[grpc.value(number)]: an enum member's protobuf
// number.
func markGRPCValue(m *mark) error {
	d, ok := m.sym.(*ir.EnumMember)
	if !ok {
		return fmt.Errorf("#[grpc.value] cannot mark %s; only an enum member has a protobuf number", ast.DeclFormName(m.decl))
	}
	n := int(m.args.Int("number"))
	d.Proto = &n
	return nil
}

// markMdOrder implements #[md.order]. The md: importer reads it from source
// and sorts by it; what is checked here is only what that reading assumes.
func markMdOrder(m *mark) error {
	f, ok := m.sym.(*ir.StructField)
	if !ok {
		return fmt.Errorf("#[md.order] cannot mark %s; only a Frontmatter field is a key pages are sorted by", ast.DeclFormName(m.decl))
	}
	if n := markedNames(m.decl); n > 1 {
		return fmt.Errorf("#[md.order] marks %d fields at once; pages are sorted by one key", n)
	}
	switch f.Type.Kind {
	case ir.TypeInt, ir.TypeFloat, ir.TypeString:
		return nil
	}
	return fmt.Errorf("#[md.order] on %q: a sort key is an int, a float or a string, not %s", f.Name, f.Type)
}

// markGoAsync implements #[go.async]: a call to this function blocks.
//
// It lands on the same field #[foreign(..., async)] sets, because the two say
// the same thing about a *caller* — a function that calls one does not complete
// now either — and the fixpoint that propagates it is already written against
// that field. What they say about the declaration differs, which is why this is
// its own mark: the foreign flag reports a promise the call site awaits, and a
// blocking Go function returns its value directly.
func markGoAsync(m *mark) error {
	d, ok := m.sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[go.async] cannot mark %s; only a function has a call that blocks", ast.DeclFormName(m.decl))
	}
	d.IsAsync = true
	return nil
}

// markGoExport implements #[go.export("Name")] on the program's own types, and
// on its state and functions, which there is one of: a component's are as many
// as its renders.
func markGoExport(m *mark) error {
	const where = "it marks a var or a func at the top of a file, or one in the program's body outside any `if`, `for` and named slot"
	const whereType = "it marks a struct or an enum at the top of a file, not a generic one or an enum whose members carry nothing, which is a string in Go"
	name := m.args.String("name")
	if !token.IsIdentifier(name) || !token.IsExported(name) {
		return fmt.Errorf("#[go.export(%q)]: the name is one Go exports, an identifier beginning with an upper-case letter", name)
	}
	names := []string{name}
	switch d := m.sym.(type) {
	case *ir.Var:
		if d.IsConst {
			return fmt.Errorf("#[go.export] cannot mark a const; %s", where)
		}
		if m.c.programDecl != d && d.Pkg == nil {
			return fmt.Errorf("#[go.export] cannot mark var %q, which is not there exactly once while the program runs; %s", d.Name, where)
		}
		if decl, ok := m.decl.(*ast.VarDecl); ok && (len(decl.Specs) != 1 || len(decl.Specs[0].Names) != 1) {
			if d.Name != decl.Specs[0].Names[0] {
				return nil
			}
			return fmt.Errorf("#[go.export(%q)] names one var, and this declares several", name)
		}
		if d.Name == name || d.Name == "Set"+name {
			return fmt.Errorf("#[go.export(%q)]: var %q would share a Go name with its getter or setter; rename one of them", name, d.Name)
		}
		names = append(names, "Set"+name)
		d.GoExport = name
	case *ir.Func:
		if m.c.programDecl != d && (d.Receiver != nil || d.Pkg == nil) {
			return fmt.Errorf("#[go.export] cannot mark func %q; %s", d.Name, where)
		}
		if len(d.TypeParams) > 0 || d.IsTest {
			return fmt.Errorf("#[go.export] cannot mark func %q, which is generic or a test", d.Name)
		}
		d.GoExport = name
	case *ir.StructDef:
		if d.BodyOwner != "" || len(d.TypeParams) > 0 {
			return fmt.Errorf("#[go.export] cannot mark struct %q; %s", d.Name, whereType)
		}
		d.GoExport = name
	case *ir.EnumDef:
		decl, _ := m.decl.(*ast.EnumDef)
		if d.BodyOwner != "" || len(d.TypeParams) > 0 || decl == nil || !slices.ContainsFunc(decl.Members(), func(e *ast.EnumMember) bool { return e.Payload != nil }) {
			return fmt.Errorf("#[go.export] cannot mark enum %q; %s", d.Name, whereType)
		}
		d.GoExport = name
	default:
		return fmt.Errorf("#[go.export] cannot mark %s; %s", ast.DeclFormName(m.decl), where)
	}
	if m.c.goExports == nil {
		m.c.goExports = map[string]markTarget{}
	}
	for _, n := range names {
		if by := m.c.goExports[n]; by != nil && by != m.decl {
			return fmt.Errorf("#[go.export(%q)]: another #[go.export] already makes %s", name, n)
		}
		m.c.goExports[n] = m.decl
	}
	return nil
}

// markGoNative implements #[go.native("path", "Name")]: the declaration *is*
// that Go package-level identifier rather than corresponding to one.
//
// Which is the whole difference from #[foreign], and why Foreign.Marked is
// where it lands. Marked says "the backend emits this declaration and the name
// is one to spell beside it"; unset says "the identifier already exists and a
// call becomes a call to it" — the shape the Go renderer has always read for an
// imported declaration, requiring the import at the call site.
//
// That last part is the point. An import written at the top of a target's
// library package is resolved by every program built for that language, so a
// transport nothing fetches with still had to be on the machine. A native
// declaration costs nothing until something calls it.
//
// It lives in sngl:language/go because a Go path and a Go identifier are Go's
// to describe, and a package may use a macro it declares.
func markGoNative(m *mark) error {
	path, name := m.args.String("path"), m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[go.native]: an identifier is required%s", nameAloneHint(path))
	}
	if _, isField := m.sym.(*ir.StructField); !isField && path == "" {
		return fmt.Errorf("#[go.native(%q)]: a package path is required; only a struct field may name an identifier alone", name)
	}
	// The path is what the generated file imports, so it is one Go accepts:
	// a byte go/parser refuses would fail the build rather than the check.
	if path != "" {
		if err := module.CheckImportPath(path); err != nil {
			return fmt.Errorf("#[go.native(%q)]: %v", name, err)
		}
	}
	flags, err := uniqueFlags(m.args.Idents("flags"), fmt.Sprintf("#[native(%q)]", name))
	if err != nil {
		return err
	}
	fm := ir.Foreign{Scheme: "go", Path: path, Name: name}
	switch d := m.sym.(type) {
	case *ir.Func:
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
		// The same fact the Go importer reads off a signature it sees. A
		// declaration here has no signature to read, so the mark is where it
		// is said.
		d.HasErrorReturn = slices.Contains(flags, flagFails)
		d.NativeMethod = slices.Contains(flags, flagMethod)
		d.NativeSchedules = slices.Contains(flags, flagSchedules)
		d.HasContextArg = slices.Contains(flags, flagContext)
	case *ir.StructDef:
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a struct has none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.StructField:
		// The Go spelling of a field SNGL writes differently -- `ID` against
		// `id`. There is no call and no package, so no flag applies and the
		// path is the one this form leaves empty.
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a struct field has none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.Var:
		// A const or var names a host value: `math.Pi` is a constant, Kotlin's
		// `StrokeCap.Round` a property, `os.Args` a package var. None has a
		// call form, and a declaration that had to be a func to be readable
		// said so only through a flag nothing else could check.
		//
		// Which of the two is the host's distinction rather than ours: a const
		// is what the program only reads, a var a global it may assign to.
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a const or var names a value and makes none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	default:
		return fmt.Errorf("#[go.native] cannot mark %s; only a func, a struct, a const or a var names a Go identifier", ast.DeclFormName(m.decl))
	}
	return nil
}

// markKotlinSource implements #[kt.source("path")]: the Kotlin file the
// declaration is implemented by, read now -- a missing one, or one outside
// the package, is an error where it is named -- and compiled into a build
// that reaches the declaration, as #[android.permission] is asked for.
func markKotlinSource(m *mark) error {
	name := m.args.String("path")
	if name == "" {
		return fmt.Errorf("#[kt.source] requires a path")
	}
	if path.Ext(name) != ".kt" {
		return fmt.Errorf("#[kt.source(%q)]: a Kotlin source is a .kt file", name)
	}
	var info *ir.DeclInfo
	switch d := m.sym.(type) {
	case *ir.Func:
		info = &d.DeclInfo
	case *ir.Component:
		info = &d.DeclInfo
	case *ir.StructDef:
		info = &d.DeclInfo
	default:
		return fmt.Errorf("#[kt.source] cannot mark %s; only a function, a component or a struct is reached", ast.DeclFormName(m.decl))
	}
	clean, data, err := m.c.readBesideFile(m.attr.Pos, name, "Kotlin source")
	if err != nil {
		return fmt.Errorf("#[kt.source(%q)]: %w", name, err)
	}
	key := path.Join(m.c.cfg.PkgPath, clean)
	if m.c.inLibSource() {
		key = "sngl:" + path.Join(path.Dir(m.attr.Pos.File), clean)
	}
	if !slices.ContainsFunc(info.KtSources, func(s ir.KtSource) bool { return s.Key == key }) {
		info.KtSources = append(info.KtSources, ir.KtSource{Path: clean, Key: key, Text: string(data)})
	}
	return nil
}

// markKotlinOverride implements #[kt.override("method", super=…)]: the host
// method a func written in a component's body is run by. The func stays the
// component's, reading and writing its state as any other does; the host
// class a build generates overrides the method and calls it. What the func
// returns is known once its body is (checkKtOverrides).
func markKotlinOverride(m *mark) error {
	method := m.args.String("method")
	const where = "only a func declared in a component body overrides a host method"
	fn, ok := m.sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[kt.override] cannot mark %s; %s", ast.DeclFormName(m.decl), where)
	}
	if method == "" {
		return fmt.Errorf("#[kt.override] requires a method name")
	}
	if fn.Receiver == nil {
		return fmt.Errorf("#[kt.override] cannot mark a top-level func; %s", where)
	}
	if fn.Receiver.Kind != ir.TypeComponent {
		return fmt.Errorf("#[kt.override] cannot mark a method; %s", where)
	}
	fn.KtOverride = method
	if super := m.args.Ident("super"); super != "before" {
		fn.KtOverrideSuper = super
	}
	if m.c.ktOverrides == nil {
		m.c.ktOverrides = map[*ir.Func]ast.Pos{}
	}
	m.c.ktOverrides[fn] = m.attr.Pos
	return nil
}

// checkKtOverrides holds comp's funcs naming one host method to each other,
// once their bodies say what they return. They all run, so they say the same
// super; a method returning a value is the one func's, whose value it
// returns, and super cannot run after that. A class component's onCreate and
// onDestroy return nothing (ir.KtOverrideClassMethod). Which class a func of a component
// that is no class joins is known only once a build places it, so funcs of
// two components are held to this by the platform (hostOverrides).
func (c *checker) checkKtOverrides(comp *ir.Component) {
	first := map[string]*ir.Func{}
	for _, fn := range comp.Funcs {
		pos, ok := c.ktOverrides[fn]
		if !ok {
			continue
		}
		if comp.HostClass != nil {
			if err := ir.KtOverrideClassMethod(fn); err != nil {
				c.error(pos, "%s", err)
				continue
			}
		}
		if err := ir.KtOverrideConflict(fn, first[fn.KtOverride]); err != nil {
			c.error(pos, "%s", err)
			continue
		}
		if first[fn.KtOverride] == nil {
			first[fn.KtOverride] = fn
		}
	}
}

// selfMark is what #[kt.self] said of a component's var, and
// componentMark what #[android.component] said of a component: two marks on
// two declarations, which checkHostClass pairs once the component's body is
// read.
type selfMark struct {
	name string
	pos  ast.Pos
}

type componentMark struct {
	kind string
	// name is the prop a render names its class in, "" for none.
	name string
	pos  ast.Pos
}

// markKotlinSelf implements #[kt.self("Name")]: the component whose var it
// marks is a subclass of the var's type, and the var is its `this`. The host
// makes the instance, so the var has no initializer. What else the var must
// be -- of a host type, the one so marked, on a component the platform says
// the kind of -- waits for the body (checkHostClass).
//
// Recorded once its target is a component's var whatever else is wrong, so
// one mistake is reported once rather than again as an unpaired mark.
func markKotlinSelf(m *mark) error {
	const where = "only a component's var is its class"
	v, ok := m.sym.(*ir.Var)
	if !ok || v.IsConst {
		return fmt.Errorf("#[kt.self] cannot mark %s; %s", ast.DeclFormName(m.decl), where)
	}
	if v.Pkg != nil {
		return fmt.Errorf("#[kt.self] cannot mark a package var; %s", where)
	}
	if m.c.selfMarks == nil {
		m.c.selfMarks = map[*ir.Var]selfMark{}
	}
	m.c.selfMarks[v] = selfMark{name: m.args.String("name"), pos: m.attr.Pos}
	if decl, ok := m.decl.(*ast.VarDecl); ok {
		for _, spec := range decl.Specs {
			if spec.Default != nil && slices.Contains(spec.Names, v.Name) {
				return fmt.Errorf("#[kt.self] var %s takes no initializer; the host makes the instance", v.Name)
			}
		}
	}
	return nil
}

// markAndroidComponent implements #[android.component(kind)]: which Android app
// component the class a component is (#[kt.self]) is.
func markAndroidComponent(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[android.component] cannot mark %s; only a component is a class", ast.DeclFormName(m.decl))
	}
	if m.c.componentMarks == nil {
		m.c.componentMarks = map[*ir.Component]componentMark{}
	}
	m.c.componentMarks[comp] = componentMark{kind: m.args.Ident("kind"), name: m.args.String("name"), pos: m.attr.Pos}
	return nil
}

// markAndroidLaunches implements #[android.launches]: the component makes the
// activity around it the launcher's (holdInActivity).
func markAndroidLaunches(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[android.launches] cannot mark %s; only a component stands in an activity", ast.DeclFormName(m.decl))
	}
	comp.Launches = true
	return nil
}

// checkHostClass pairs comp's #[android.component] with its #[kt.self] var,
// once its body is read, and records the class they make (ir.HostClass). The
// two marks sit on two declarations, so neither one's handler sees both.
func (c *checker) checkHostClass(comp *ir.Component) {
	var self *ir.Var
	for _, v := range comp.Vars {
		sm, ok := c.selfMarks[v]
		if !ok {
			continue
		}
		if self != nil {
			c.error(sm.pos, "#[kt.self] var %s: component %s is already bound, to var %s; a class has one this", v.Name, comp.Name, self.Name)
			continue
		}
		self = v
	}
	// A target's override is checked on a copy of the declaration holding
	// its vars, and the mark was written on the declaration.
	declared := comp
	if comp == c.installedOverride {
		declared = c.overriddenBase
	}
	cm, marked := c.componentMarks[declared]
	switch {
	case self == nil && !marked:
		return
	case self == nil:
		c.error(cm.pos, "#[android.component] needs a #[kt.self] var: component %s declares no class's this", comp.Name)
		return
	case !marked:
		c.error(c.selfMarks[self].pos, "#[kt.self] needs #[android.component] on component %s, to say what kind of class it is", comp.Name)
		return
	}
	sm := c.selfMarks[self]
	if !isKotlinHostType(self.Type) {
		c.error(sm.pos, "#[kt.self]: %s is not a host type; a class extends a #[kt.native] struct", self.Type)
	}
	if cm.kind == "application" {
		for _, v := range comp.Vars {
			if v != self {
				c.error(varDeclPos(v.AST), "component %s declares var %s, and an application holds no state but its self", comp.Name, v.Name)
			}
		}
	}
	hc := &ir.HostClass{Name: sm.name, Base: self.Type, SelfVar: self, Component: comp.Name, Kind: cm.kind, NameProp: cm.name, Library: c.inLibSource()}
	if cm.name != "" {
		if p := comp.PropNamed(cm.name); p == nil || !p.Const || p.Holds() == nil || p.Holds().Kind != ir.TypeString {
			c.error(cm.pos, "#[android.component(name=%q)]: component %s has no const string prop %s for a render to name its class in", cm.name, comp.Name, cm.name)
		} else if cm.kind == "application" {
			c.error(cm.pos, "#[android.component(name=%q)]: an app has one application, so its renders name no class", cm.name)
		}
	}
	if hc.Name == "" {
		r, size := utf8.DecodeRuneInString(comp.Name)
		hc.Name = string(unicode.ToUpper(r)) + comp.Name[size:]
	}
	_ = ir.WalkStmts(comp.Stmts, func(s ir.Stmt) error {
		if p, ok := s.(*ir.ContextProvider); ok {
			if id, ok := p.Value.(*ir.Ident); ok && id.Sym.Raw == ir.Symbol(self) {
				hc.Provides = append(hc.Provides, p.Ref.Raw)
			}
		}
		return nil
	})
	for _, fn := range comp.Funcs {
		if fn.KtOverride != "" && fn.AST != nil {
			hc.Own = append(hc.Own, fn.AST)
		}
	}
	comp.HostClass = hc
	self.SelfOf = hc
}

// checkDrawsNothing refuses a node that draws in the body of a class component
// whose kind draws nothing, with no composition to run its effects over the
// class's lifecycle: a service or an application. A node that only says what
// the app is built with or declares (ir.DeclaresOnly) draws nothing, and its
// vars and funcs are process state. It runs once every body is checked, since
// what a component holds is known only then.
func (c *checker) checkDrawsNothing(pkg *ir.Package) {
	for _, comp := range pkg.Components {
		hc := comp.HostClass
		if hc == nil || hc.Kind == "activity" {
			continue
		}
		kind := map[string]string{"service": "a service", "receiver": "a receiver", "application": "an application"}[hc.Kind]
		for _, s := range comp.Stmts {
			if !ir.DeclaresOnly(pkg, []ir.Stmt{s}) {
				c.error(ir.StmtPos(s), "#[android.component(%s)]: %s draws nothing, so its component holds only what the app declares: a manifest node, an android.library, or a component of those", hc.Kind, kind)
				break
			}
		}
	}
}

// checkApplicationFuncs refuses an application's func that touches state: the
// class's funcs run before the process's state is made. It runs after the
// purity fixed point, since whether a callee reads state is known only then.
func (c *checker) checkApplicationFuncs(pkg *ir.Package) {
	const why = "and an application's funcs run before the process's state is made"
	for _, comp := range pkg.Components {
		hc := comp.HostClass
		if hc == nil || hc.Kind != "application" {
			continue
		}
		for _, fn := range comp.Funcs {
			// Reported at the func's line, not at the marks above it.
			pos := funcDeclPos(fn)
			if fn.AST != nil {
				if fn.AST.Body != nil {
					pos = *fn.AST.Body.ExprPos()
				} else if fn.AST.Block.Pos.Line > 0 {
					pos = fn.AST.Block.Pos
				}
			}
			if len(fn.Writes) > 0 {
				c.error(pos, "%s writes %s, %s", fn.Name, fn.Writes[0].Name, why)
				continue
			}
			if i := slices.IndexFunc(fn.Reads, func(v *ir.Var) bool { return v != hc.SelfVar }); i >= 0 {
				c.error(pos, "%s reads %s, %s", fn.Name, fn.Reads[i].Name, why)
				continue
			}
			var callee *ir.Func
			var ctx *ir.Context
			_ = ir.Walk(fn.Block, func(n ir.Node) error {
				switch x := n.(type) {
				case *ir.ContextRead:
					// Provider and composition state, which an application,
					// with no provider above it, has none of.
					if ctx == nil {
						ctx = x.Ref.Raw
					}
				case *ir.Call:
					// A call writing through its receiver is judged by the
					// receiver, as the direct rule does: fn.Writes has it.
					if f := x.Func.Raw; f != nil && callee == nil && !f.MutatesReceiver &&
						f.Foreign.Name == "" && (f.Purity != ir.PurityPure || readsContext(f, nil)) {
						callee = f
					}
				}
				return nil
			})
			if ctx != nil {
				c.error(pos, "%s reads the context %s, %s", fn.Name, ctx.Name, why)
				continue
			}
			if callee != nil {
				c.error(pos, "%s calls %s, which reads or writes state, %s", fn.Name, callee.Name, why)
			}
		}
	}
}

// readsContext reports whether fn, or a func it calls, reads a context, which
// the purity analysis does not count as a read.
func readsContext(fn *ir.Func, seen map[*ir.Func]bool) bool {
	if seen[fn] {
		return false
	}
	if seen == nil {
		seen = map[*ir.Func]bool{}
	}
	seen[fn] = true
	found := false
	_ = ir.Walk(fn.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.ContextRead:
			found = true
		case *ir.Call:
			if f := x.Func.Raw; f != nil && !found && readsContext(f, seen) {
				found = true
			}
		}
		return nil
	})
	return found
}

// isKotlinHostType reports whether t is a #[kt.native] struct.
func isKotlinHostType(t *ir.Type) bool {
	if t == nil || t.Kind != ir.TypeStruct {
		return false
	}
	sd, ok := t.Decl.Raw.(*ir.StructDef)
	return ok && sd.Foreign.Scheme == "kotlin"
}

// markKotlinNative implements #[kotlin.native("name")] and the module form.
//
// The same shape as the other two. A receiverless declaration is what a
// Compose `DrawScope` function needs: the scope is the receiver and the call
// carries none.
func markKotlinNative(m *mark) error {
	name, module := m.args.String("name"), m.args.String("module")
	if name == "" {
		return fmt.Errorf("#[kotlin.native]: an identifier is required")
	}
	flags, err := uniqueFlags(m.args.Idents("flags"), fmt.Sprintf("#[native(%q)]", name))
	if err != nil {
		return err
	}
	fm := ir.Foreign{Scheme: "kotlin", Path: module, Name: name}
	switch d := m.sym.(type) {
	case *ir.Func:
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
		d.NativeMethod = slices.Contains(flags, flagMethod)
		d.NativeNamedArgs = slices.Contains(flags, flagNamed)
	case *ir.StructDef:
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a struct has none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.Component:
		// A host's own widget -- a Compose composable, whose props are its
		// arguments by name. A platform rendering Kotlin emits it from the
		// declaration as it does one of its own #[intrinsic] primitives, which
		// is what lets a program describe a composable the compiler never
		// heard of. Arguments go by name already, so `named` says nothing.
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a component is passed its props by name", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.Var:
		// A const or var names a host value: `math.Pi` is a constant, Kotlin's
		// `StrokeCap.Round` a property, `os.Args` a package var. None has a
		// call form, and a declaration that had to be a func to be readable
		// said so only through a flag nothing else could check.
		//
		// Which of the two is the host's distinction rather than ours: a const
		// is what the program only reads, a var a global it may assign to.
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a const or var names a value and makes none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	default:
		return fmt.Errorf("#[kotlin.native] cannot mark %s; only a func, a struct, a component, a const or a var names a Kotlin identifier", ast.DeclFormName(m.decl))
	}
	return nil
}

// markCNative implements #[c.native("name")] and #[c.native("name", cast)]: the
// declaration is that C identifier, that C type, or a conversion to that C
// type.
//
// The scheme is "c" rather than a language's, because C is an ABI and not a
// SNGL target: a platform wrapping a C library describes it once and any
// backend that can call C reads the same declarations. The name is C's own
// spelling, parsed here into the ir.CType a translator spells in its
// language, so no `C.` or `unsafe.` reaches a declaration.
func markCNative(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[c.native]: a C identifier is required")
	}
	flags, err := uniqueFlags(m.args.Idents("flags"), fmt.Sprintf("#[c.native(%q)]", name))
	if err != nil {
		return err
	}
	cast := slices.Contains(flags, flagCast)
	variadic := slices.Contains(flags, flagVariadic)
	pointer := slices.Contains(flags, flagPointer)
	field := slices.Contains(flags, flagField)
	fm := ir.Foreign{Scheme: "c", Path: ir.CPath, Name: name, Variadic: variadic, CPointer: pointer, Field: field}
	if fn, isFunc := m.sym.(*ir.Func); slices.Contains(flags, flagReadonly) || cast && isFunc && fn.Purity == ir.PurityUnknown {
		if !isFunc {
			return fmt.Errorf("#[c.native(%q)] carries readonly, which describes a function", name)
		}
		fn.Purity = max(fn.Purity, ir.PurityReadonly)
	}
	if _, isFunc := m.sym.(*ir.Func); field && !isFunc {
		return fmt.Errorf("#[c.native(%q)] carries field, which describes a function reading a member of a C struct", name)
	}
	for _, other := range []string{flagVariadic, flagCast} {
		if field && slices.Contains(flags, other) {
			return fmt.Errorf("#[c.native(%q)] carries field beside %s: a member of a C struct is read, not called as a C function is", name, other)
		}
	}
	if sd, isStruct := m.sym.(*ir.StructDef); pointer && (!isStruct || len(sd.Fields) > 0) {
		return fmt.Errorf("#[c.native(%q)] carries pointer, which describes a struct declaring no fields whose C type is a typedef of a pointer", name)
	}
	if _, isFunc := m.sym.(*ir.Func); variadic && (cast || !isFunc) {
		return fmt.Errorf("#[c.native(%q)] carries variadic, which describes a C function taking a variable argument list", name)
	}
	switch d := m.sym.(type) {
	case *ir.Func:
		if cast {
			if d.IsMethod() || len(d.Params) != 1 || d.Return == nil || d.Return.Kind == ir.TypeVoid {
				return fmt.Errorf("#[c.native(%q, cast)] converts one value to a C type, so it takes one parameter and returns that type", name)
			}
			if fm.C, err = ir.ParseCType(name); err != nil {
				return fmt.Errorf("#[c.native(%q, cast)]: %w", name, err)
			}
		} else if field {
			if st, member, ok := strings.Cut(name, "."); !ok || !ir.IsCIdent(st) || !ir.IsCIdent(member) {
				return fmt.Errorf("#[c.native(%q, field)] names no member: a field is the struct and the member, joined by one dot, as `GError.message`", name)
			}
		} else if st, member, ok := strings.Cut(name, "."); ok && ir.IsCIdent(st) && ir.IsCIdent(member) {
			return fmt.Errorf("#[c.native(%q)] names no C function: a function is its C identifier, and a member of a C struct is #[c.native(%q, field)]", name, name)
		} else if !ir.IsCIdent(name) {
			return fmt.Errorf("#[c.native(%q)] names no C function: a function is its C identifier, and a conversion to a C type is #[c.native(%q, cast)]", name, name)
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.StructDef:
		if cast {
			return fmt.Errorf("#[c.native(%q)] carries cast, which describes a conversion; a struct is a C type", name)
		}
		if fm.C, err = ir.ParseCType(name); err != nil {
			return fmt.Errorf("#[c.native(%q)]: %w", name, err)
		}
		if pointer && fm.C.Ptr > 0 {
			return fmt.Errorf("#[c.native(%q)] carries pointer, which a C type written with a `*` already is", name)
		}
		// One with fields is the program's own struct with a C layout,
		// which a backend declares as it does any other (Foreign.Marked).
		if len(d.Fields) > 0 {
			if fm.C.Ptr > 0 {
				return fmt.Errorf("#[c.native(%q)] declares fields, so it names a C struct, held by value: a pointer to one is a ref[%s] parameter", name, d.Name)
			}
			fm.Marked = true
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.Alias:
		return markCAlias(d, name, cast)
	default:
		return fmt.Errorf("#[c.native] cannot mark %s; only a function or a struct names a C identifier", ast.DeclFormName(m.decl))
	}
	return nil
}

// markCAlias implements #[c.native] on an alias: a C typedef of a scalar SNGL
// spells as the type the alias names. `#[c.native("UINT")] struct UINT = int`
// is an `int` wherever it is written, and a C function's argument for a
// parameter written with it crosses as a `UINT` rather than a C `int`. What
// the alias may name is checkCAlias's, once it is resolved.
func markCAlias(a *ir.Alias, name string, cast bool) error {
	if cast {
		return fmt.Errorf("#[c.native(%q)] carries cast, which describes a conversion; an alias is a C type", name)
	}
	if len(a.WrittenParams) > 0 {
		return fmt.Errorf("#[c.native(%q)] names one C type, so the alias takes no type parameters", name)
	}
	t, err := ir.ParseCType(name)
	if err != nil {
		return fmt.Errorf("#[c.native(%q)]: %w", name, err)
	}
	if a.C != nil {
		return fmt.Errorf("#[c.native(%q)]: the alias already spells %s", name, a.C)
	}
	a.C = t
	return nil
}

// flagCast says a #[c.native] function is a conversion to the C type its name
// spells, declared as sngl:language/c's NativeFlag.
const flagCast = "cast"

// flagVariadic says a #[c.native] function takes a variable argument list,
// of which the declaration lists what one call passes.
const flagVariadic = "variadic"

// flagPointer says a #[c.native] struct's C type is a typedef of a pointer,
// whose option is the pointer itself.
const flagPointer = "pointer"

// flagField says a #[c.native] function reads a member of the C struct its
// first parameter points to, `Struct.member`.
const flagField = "field"

// markJSNative implements #[js.native("name")] and #[js.native("name",
// "module")]: the declaration *is* that JavaScript identifier.
//
// The same shape as #[go.native], with the one difference JavaScript forces.
// A Go identifier is always package-qualified, so that mark can require a
// path; `setInterval` is a property of globalThis and has no path to name, so
// the module is optional here and the name comes first. An empty module is a
// global, and the emitter renders it as a bare call.
//
// Foreign.Marked stays unset for the reason it does there: the identifier
// already exists, and a call becomes a call to it rather than to a declaration
// this build emits.
func markJSNative(m *mark) error {
	name, module := m.args.String("name"), m.args.String("module")
	if name == "" {
		return fmt.Errorf("#[js.native]: an identifier is required")
	}
	flags, err := uniqueFlags(m.args.Idents("flags"), fmt.Sprintf("#[native(%q)]", name))
	if err != nil {
		return err
	}
	fm := ir.Foreign{Scheme: "js", Path: module, Name: name}
	switch d := m.sym.(type) {
	case *ir.Func:
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
		// The same fact the TypeScript importer reads off a `Promise<T>`
		// return. A declaration here has no signature to read, so the mark is
		// where it is said, and the emitter awaits the call.
		d.IsAsync = slices.Contains(flags, flagAsync)
		d.NativeMethod = slices.Contains(flags, flagMethod)
	case *ir.StructDef:
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a struct has none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.Var:
		// A const or var names a host value: `math.Pi` is a constant, Kotlin's
		// `StrokeCap.Round` a property, `os.Args` a package var. None has a
		// call form, and a declaration that had to be a func to be readable
		// said so only through a flag nothing else could check.
		//
		// Which of the two is the host's distinction rather than ours: a const
		// is what the program only reads, a var a global it may assign to.
		if len(flags) > 0 {
			return fmt.Errorf("#[native(%q)] carries %s, which describes a call; a const or var names a value and makes none", name, flags[0])
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	default:
		return fmt.Errorf("#[js.native] cannot mark %s; only a func, a struct, a const or a var names a JavaScript identifier", ast.DeclFormName(m.decl))
	}
	return nil
}

// markBuiltin implements #[builtin("kind")], the mark that names the IR
// construct a declaration dispatches to.
//
// It does not decide which kinds go on which declaration forms; it stamps the
// kind on whichever IR the declaration became. What a given kind then requires
// — that a node kind names a component, that a const kind names a const — is
// checked by bindBuiltinRole, where the compiler stores the reference, because
// that is where the requirement comes from.
func markBuiltin(m *mark) error {
	// A string for sngl:internal/marks' `builtin("int")`, an enum member for
	// sngl:builtin's own `_builtin(int)`.
	raw := m.args.String("kind")
	if raw == "" {
		raw = m.args.Ident("kind")
	}
	kind := ir.BuiltinKind(raw)
	if !kind.Valid() {
		return fmt.Errorf("unknown builtin kind %q (valid: %s)", raw, strings.Join(builtinKindNames(), ", "))
	}
	switch d := m.sym.(type) {
	case *ir.Component:
		if err := checkStampedKind(d.Builtin, kind); err != nil {
			return err
		}
	case *ir.StructDef:
		if err := checkStampedKind(d.Builtin, kind); err != nil {
			return err
		}
	case *ir.Var:
		d.Builtin = kind
	case *ir.UnitDef:
		d.Builtin = kind
	case *ir.Func:
		if !kind.IsCMarshal() && kind != ir.BuiltinText && kind != ir.BuiltinFormatWith && kind != ir.BuiltinAppendFormatWith && kind != ir.BuiltinIdentity && kind != ir.BuiltinHeard && kind != ir.BuiltinHTTPClosed && kind != ir.BuiltinDialogCancel {
			return fmt.Errorf("#[builtin(%q)] cannot mark %s", raw, ast.DeclFormName(m.decl))
		}
		d.Builtin = kind
		return nil
	case *ir.Alias:
		if kind != ir.BuiltinCHeld {
			return fmt.Errorf("#[builtin(%q)] cannot mark %s", raw, ast.DeclFormName(m.decl))
		}
		d.Builtin = kind
		return nil
	case *ir.Context:
		if kind != ir.BuiltinHTTPAnswer && kind != ir.BuiltinDialogAnswer {
			return fmt.Errorf("#[builtin(%q)] cannot mark %s", raw, ast.DeclFormName(m.decl))
		}
		d.Builtin = kind
		return nil
	default:
		return fmt.Errorf("#[builtin(%q)] cannot mark %s", raw, ast.DeclFormName(m.decl))
	}
	m.c.bindBuiltinRole(kind, m.sym.(ir.Symbol))
	return nil
}

// checkStampedKind holds a struct's or component's mark to the kind its
// registration read off the source (writtenBuiltinKind). The kind is needed
// before the mark runs, so a mark that registration could not read would
// leave every type resolved against the declaration until now resolved as a
// plain struct, silently.
func checkStampedKind(stamped, kind ir.BuiltinKind) error {
	if stamped != kind {
		return fmt.Errorf("#[builtin(%q)] was not read as the declaration registered (read %q): write it #[_builtin(kind)] in sngl:builtin or #[marks.builtin(\"kind\")] under an import of sngl:%s", kind, stamped, marksPkg)
	}
	return nil
}

func builtinKindNames() []string {
	all := ir.AllBuiltinKinds()
	names := make([]string, len(all))
	for i, k := range all {
		names[i] = string(k)
	}
	return names
}

// The flags #[intrinsic] accepts after the id, declared as ir.IntrinsicFlag in
// lib/internal/ir. The checker validates them against that enum; these are the
// members it acts on.
const (
	flagMutates         = "mutates"
	flagReadonly        = "readonly"
	flagMutatesReceiver = "mutatesReceiver"
	flagBuild           = "build"
)

// markIntrinsic implements #[intrinsic("Id", flags...)], stamping the id and
// what the compiler needs to know about a call onto the function — or, on a
// component, the id alone: a component is emitted by the platform codegen
// that answers to the id, and no call cost follows from that.
func markIntrinsic(m *mark) error {
	id := m.args.String("id")
	if id == "" {
		return fmt.Errorf("#[intrinsic] requires a non-empty id")
	}
	flags, err := uniqueFlags(m.args.Idents("flags"), fmt.Sprintf("#[intrinsic(%q)]", id))
	if err != nil {
		return err
	}
	if slices.Contains(flags, flagMutates) && slices.Contains(flags, flagReadonly) {
		return fmt.Errorf("#[intrinsic(%q)] is both %s and %s; a call either has an effect or only reads host state",
			id, flagMutates, flagReadonly)
	}
	if comp, ok := m.sym.(*ir.Component); ok {
		// A component has no signature, so the flags — which all describe
		// what a call costs — have nothing to describe.
		if len(flags) > 0 {
			return fmt.Errorf("#[intrinsic(%q)] carries %s, which describes a call; a component has none", id, flags[0])
		}
		if comp.Intrinsic != "" {
			return fmt.Errorf("#[intrinsic(%q)]: already an intrinsic (%q)", id, comp.Intrinsic)
		}
		comp.Intrinsic = id
		return nil
	}
	if sd, ok := m.sym.(*ir.StructDef); ok {
		// A host type: no call for a flag to describe, as for a component.
		if len(flags) > 0 {
			return fmt.Errorf("#[intrinsic(%q)] carries %s, which describes a call; a struct has none", id, flags[0])
		}
		if sd.Intrinsic != "" {
			return fmt.Errorf("#[intrinsic(%q)]: already an intrinsic (%q)", id, sd.Intrinsic)
		}
		sd.Intrinsic = id
		return nil
	}
	fn, ok := m.sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[intrinsic(%q)] cannot mark %s", id, ast.DeclFormName(m.decl))
	}
	if fn.Intrinsic != "" {
		return fmt.Errorf("#[intrinsic(%q)]: already an intrinsic (%q)", id, fn.Intrinsic)
	}
	fn.Intrinsic = id
	fn.MutatesReceiver = slices.Contains(flags, flagMutatesReceiver)
	fn.BuildOnly = slices.Contains(flags, flagBuild)
	fn.IsAsync = slices.Contains(flags, flagAsync)
	switch {
	case slices.Contains(flags, flagMutates):
		fn.Purity = ir.PurityMutates
	case slices.Contains(flags, flagReadonly):
		fn.Purity = ir.PurityReadonly
	}
	if fn.MutatesReceiver && returnsValue(fn.Return) {
		return fmt.Errorf("#[intrinsic(%q)] on %s says it mutates its receiver, which a func that returns a value may not", id, fn.Name)
	}
	if fn.Const && fn.Purity > ir.PurityPure {
		return fmt.Errorf("#[intrinsic(%q)] on const func %s says it reads or writes state, which a const func does not", id, fn.Name)
	}
	return nil
}

// The flags #[foreign] accepts after the name, declared as ir.ForeignFlag.
const (
	flagAsync  = "async"
	flagNative = "native"
)

// The flag #[native] accepts after the name, declared as go.NativeFlag.
const flagFails = "fails"

// flagMethod says the native identifier is called on its first argument, not
// handed it. Both languages accept it: the choice is the host API's, not the
// language's.
const flagMethod = "method"

// flagNamed says a native call passes its arguments by name, using the
// declaration's own parameter names.
const flagNamed = "named"

// flagSchedules says the host identifier runs a callback it is handed from the
// loop it owns rather than inline. It describes *when* a call's argument runs,
// which is the one thing about a native nothing else can find out.
const flagSchedules = "schedules"

// flagContext says the host function takes a leading context.Context the SNGL
// signature does not, so the call site supplies one. An importer reads it off
// the Go signature; a hand-written declaration has no signature to read.
const flagContext = "context"

// nameAloneHint is what a path-and-name mark written with one positional
// argument wanted, for the error saying it named no identifier: that argument
// is the path, and a name alone is written by name.
func nameAloneHint(path string) string {
	if path == "" {
		return ""
	}
	return fmt.Sprintf("; one argument is the path, so write name=%q for a name alone", path)
}

// markForeign implements #[foreign("scheme://path", "Name", flags...)].
//
// The arguments are the import path the declaration comes from and its name
// there, written the way a program's own import line writes them. A struct
// field writes the name alone, `#[foreign(name="Title")]`, since a field has
// no package of its own. Nothing here inspects either string — the path is not
// resolved and the name is not checked to exist, because a plugin's output is
// trusted.
//
// The mark never confers type identity. ir.Foreign.Origin is left nil: Origin
// is a scheme importer's own key for a declaration it read, and it is what
// makes two declarations the same type. A marked declaration unifies with
// nothing.
func markForeign(m *mark) error {
	path, name := m.args.String("path"), m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[foreign] requires a non-empty name%s", nameAloneHint(path))
	}
	flags, err := uniqueFlags(m.args.Idents("flags"), fmt.Sprintf("#[foreign(%q)]", name))
	if err != nil {
		return err
	}
	// `async` describes a call, so only a function carries it.
	// `native` describes the declaration itself -- it says the host already
	// has this, and a struct can say that as readily as a function.
	if _, isFunc := m.sym.(*ir.Func); !isFunc {
		for _, f := range flags {
			if f != flagNative {
				return fmt.Errorf("#[foreign(%q)] carries %s, which describes a call; %s has none", name, f, ast.DeclFormName(m.decl))
			}
		}
	}
	if n := markedNames(m.decl); n > 1 {
		return fmt.Errorf("#[foreign(%q)] marks %d names at once; one foreign name cannot stand for several declarations", name, n)
	}
	scheme, pkgPath := imports.ParseScheme(path)
	fm := ir.Foreign{Scheme: scheme, Path: pkgPath, Name: name, Marked: !slices.Contains(flags, flagNative)}
	switch d := m.sym.(type) {
	case *ir.StructDef:
		if d.Foreign.Marked {
			return fmt.Errorf("#[foreign(%q)]: already marked as %q", name, d.Foreign.Name)
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.StructField:
		if d.Foreign.Marked {
			return fmt.Errorf("#[foreign(%q)]: already marked as %q", name, d.Foreign.Name)
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
	case *ir.Func:
		if d.Foreign.Marked {
			return fmt.Errorf("#[foreign(%q)]: already marked as %q", name, d.Foreign.Name)
		}
		if err := claimForeign(&d.Foreign, fm, name); err != nil {
			return err
		}
		// A foreign function's body describes the declaration rather than
		// implementing it, so what a call costs is what the declaration says:
		// `const func` for a pure one. Purity is otherwise left unknown:
		// inferring it from the body would fold a stub's result into the
		// program in place of the call.
		d.IsAsync = slices.Contains(flags, flagAsync)
		if d.Const {
			d.Purity = ir.PurityPure
		}
	default:
		return fmt.Errorf("#[foreign(%q)] cannot mark %s", name, ast.DeclFormName(m.decl))
	}
	return nil
}

// markUnusable implements #[unusable(reason = "...")].
//
// The declaration is registered like any other and then refused at every use.
// That is the point of it: an importer that dropped what it could not model
// would leave a program naming it with `undefined`, which says nothing about
// the foreign thing or about why SNGL cannot reach it. Resolving to a
// declaration that carries the reason turns that into a sentence.
//
// Language-neutral, because the wall is. Go returning two non-error values, a
// C type nothing models and a JavaScript signature nothing describes are one
// condition met by three importers.
func markUnusable(m *mark) error {
	reason := m.args.String("reason")
	if reason == "" {
		return fmt.Errorf("#[unusable] requires a reason: it is what a program naming this declaration is told")
	}
	switch d := m.sym.(type) {
	case *ir.StructDef:
		return claimUnusable(&d.Foreign, reason)
	case *ir.StructField:
		return claimUnusable(&d.Foreign, reason)
	case *ir.Func:
		return claimUnusable(&d.Foreign, reason)
	case *ir.Var:
		return claimUnusable(&d.Foreign, reason)
	}
	return fmt.Errorf("#[unusable] cannot mark %s", ast.DeclFormName(m.decl))
}

// claimUnusable refuses a second reason rather than overwriting the first, the
// rule every other mark is held to: two reasons for one declaration is a
// question about which is true, and silence picks one.
func claimUnusable(f *ir.Foreign, reason string) error {
	if f.Unusable != "" {
		return fmt.Errorf("#[unusable]: already unusable (%s)", f.Unusable)
	}
	f.Unusable = reason
	return nil
}

// markedNames counts the names one declaration binds. A foreign name stands
// for one declaration, so a grouped one cannot carry the mark.
func markedNames(decl markTarget) int {
	switch d := decl.(type) {
	case *ast.StructField:
		return len(d.Names)
	case *ast.ConstDecl:
		return specNameCount(d.Specs)
	case *ast.VarDecl:
		return specNameCount(d.Specs)
	}
	return 1
}

func specNameCount(specs []ast.VarSpec) int {
	n := 0
	for _, s := range specs {
		n += len(s.Names)
	}
	return n
}

// uniqueFlags rejects a repeated flag. The enum membership of each one is
// already checked against the declared parameter type.
func uniqueFlags(flags []string, mark string) ([]string, error) {
	for i, f := range flags {
		if slices.Contains(flags[:i], f) {
			return nil, fmt.Errorf("%s repeats flag %s", mark, f)
		}
	}
	return flags, nil
}

// markFamilyEventless implements #[family.eventless]: the members of this family
// raise no events (checkFamilyMember).
func markFamilyEventless(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[family.eventless] cannot mark %s; only a family has members", ast.DeclFormName(m.decl))
	}
	comp.Eventless = true
	return nil
}

// markFamilyCrosses implements #[tree.crosses]: this placement may stand where
// its family is not the one accepted. It marks the placement and never the
// declaration, so a platform says exactly which use of a node it permits.
func markFamilyCrosses(m *mark) error {
	switch s := m.sym.(type) {
	case *ir.NodeInst:
		s.Crosses = true
		return nil
	case *ir.SlotInst:
		s.Crosses = true
		return nil
	}
	form := ast.DeclFormName(m.decl)
	switch m.sym.(type) {
	case *ir.ErrorBoundary:
		form = "a boundary"
	case *ir.ContextProvider:
		form = "a context override"
	}
	return fmt.Errorf("#[family.crosses] cannot mark %s; only a node or a slot insertion in a view is placed in a family", form)
}

// markWildcard implements #[macro.wildcard("pattern")], which says what a
// name nobody declared resolves to: a component reached by any matching name
// in its package's namespace, or a prop bound by any matching prop name.
//
// The pattern is anchored to the whole name, so a partial match is not one.
// It is compiled here, where the mark is written, so a pattern RE2 cannot
// parse is reported at its own position rather than at the first call site
// that would have matched it.
func markWildcard(m *mark) error {
	pat := m.args.String("pattern")
	if pat == "" {
		return fmt.Errorf("#[wildcard] requires a non-empty pattern")
	}
	if err := compileWildcard(pat); err != nil {
		return fmt.Errorf("#[wildcard(%q)]: %w", pat, err)
	}
	switch d := m.sym.(type) {
	case *ir.Component:
		if d.Wildcard != "" {
			return fmt.Errorf("#[wildcard(%q)]: already a wildcard for %q", pat, d.Wildcard)
		}
		into := m.args.String("into")
		if err := checkWildcardInto(d, into); err != nil {
			return err
		}
		d.Wildcard, d.WildcardInto = pat, into
	case *ir.Prop:
		if d.Wildcard != "" {
			return fmt.Errorf("#[wildcard(%q)]: already a wildcard for %q", pat, d.Wildcard)
		}
		if m.args.Has("into") && d.IsEvent() {
			return fmt.Errorf("#[wildcard(%q)]: `into` names where a matched name is bound, which only a component's mark has to say; a handler already carries the name it was written under", pat)
		}
		if m.args.Has("into") {
			return fmt.Errorf("#[wildcard(%q)]: `into` names where a matched name is bound, which only a component's mark has to say; a prop's matched names are its own keys", pat)
		}
		// No map for an event: a handler is bound under its own name in the
		// IR, so the names a wildcard event matched are already distinct
		// without being collected anywhere.
		if d.IsEvent() {
			d.Wildcard = pat
			return nil
		}
		if err := checkWildcardPropType(d); err != nil {
			return fmt.Errorf("#[wildcard(%q)] on prop %q: %w", pat, d.Name, err)
		}
		d.Wildcard = pat
	default:
		return fmt.Errorf("#[wildcard(%q)] cannot mark %s; only a component, one of its props or one of its events stands for names nobody declared", pat, ast.DeclFormName(m.decl))
	}
	return nil
}

// checkWildcardPropType requires a wildcard prop to be a map keyed by string.
// A wildcard prop stands for many names at once, so one call site can bind it
// many times; a scalar has room for one of them, and the rest were being
// accepted and then dropped on the floor.
func checkWildcardPropType(p *ir.Prop) error {
	t := p.Holds()
	if t == nil || t.Kind != ir.TypeMap || len(t.Elems) != 2 || t.Elems[0].Kind != ir.TypeString {
		got := "no type"
		if t != nil {
			got = t.String()
		}
		return fmt.Errorf("a wildcard prop collects every name it matches, so it is a map keyed by that name; declare it map[string, V] rather than %s", got)
	}
	return nil
}

// checkWildcardInto holds the `into` prop a component's wildcard mark names
// to existing and holding a string: the matched name is a name. A component's
// marks run once its props are built.
func checkWildcardInto(comp *ir.Component, into string) error {
	if into == "" {
		return nil
	}
	for p := range comp.ValueProps() {
		if p.Name != into {
			continue
		}
		if p.Holds() == nil || p.Holds().Kind != ir.TypeString {
			return fmt.Errorf("#[wildcard(..., %q)] on component %s: the matched name is a name, so %q holds a string", into, comp.Name, p.Name)
		}
		return nil
	}
	return fmt.Errorf("#[wildcard(..., %q)] on component %s: no prop %q to bind the matched name to", into, comp.Name, into)
}

// markConstruct implements #[macro.construct], which says a prop is read while
// its instance is being built and never again.
//
// Only a prop, because the mark is about a value arriving from outside: a `var`
// is written by definition, and a declaration with no instance behind it has
// nothing to rebuild.
//
// The type is the mark's one requirement, and it is the same one an effect's
// `on` carries (checkEffectKey): the value the instance was built from is kept
// and compared against what the next render describes, so every target has to
// agree on when two of them are the same value. A type that does not compare
// alike -- a list, a map, an option, an opaque `date` -- leaves the site
// rebuilding its instance on every render, which throws away exactly the state
// the mark exists to preserve. Refused where the mark is written rather than
// lowered into a program whose instances live different lengths on each target.
//
// The diagnostic mirrors checkEffectKey's, which is the same rule for the
// same reason, down to naming the offending field of a struct rather than
// the struct. A mark runs once its package is registered, every struct body
// included, so a struct named here has its fields to walk.
func markConstruct(m *mark) error {
	p, ok := m.sym.(*ir.Prop)
	if !ok {
		return fmt.Errorf("#[construct] cannot mark %s; only a component prop is read once while its instance is built", ast.DeclFormName(m.decl))
	}
	if p.Construct {
		return fmt.Errorf("#[construct]: prop %q is already construct-only", p.Name)
	}
	if p.Const {
		return fmt.Errorf("prop %q is const, which already says it is read once while the instance is built; drop #[construct]", p.Name)
	}
	// Refused, the prop is an ordinary one: leaving Construct set would have
	// lowering build the memory and the comparison for a value it has just
	// been told it cannot compare.
	if why := ir.RebuildIncomparable(p.Holds()); why != "" {
		return fmt.Errorf("#[construct] on prop %q: the instance is rebuilt when this value changes, "+
			"so it must compare alike on every target, and %s does not", p.Name, why)
	}
	p.Construct = true
	return nil
}

// claimForeign records fm on a declaration that has no host identity yet.
//
// A second native mark is refused rather than overwriting the first: ir.Foreign
// holds one scheme and one name, so `#[go.native]` and `#[js.native]` written
// on one declaration kept whichever ran last, silently, and the *Go* output
// said `Math.PI`. A value each language spells differently is an
// `#[marks.intrinsic]`, which is what `math.sin` already is.
//
// The one pair kept is a C declaration and its Go wrapper (sngl tool
// cgogen): the C spelling stays the primary, whichever is written first,
// and the Go one is in Foreign.Also.
func claimForeign(dst *ir.Foreign, fm ir.Foreign, name string) error {
	if dst.Name != "" {
		c, wrapper := *dst, fm
		if fm.Scheme == "c" {
			c, wrapper = fm, *dst
		}
		if c.Scheme == "c" && wrapper.Scheme == "go" && len(c.Also) == 0 && len(wrapper.Also) == 0 {
			c.Also = []ir.Foreign{wrapper}
			*dst = c
			return nil
		}
		return fmt.Errorf("#[native(%q)] is a second host identity; %q already names this declaration's, and a declaration names one identifier", name, dst.Name)
	}
	*dst = fm
	return nil
}

// markGenCan, markGenCannot and markGenWants implement the sngl:x/gen marks:
// what a target emits natively, what it refuses, and which lowering passes it
// asks for.
//
// Three marks rather than one with a polarity argument, because they are three
// different statements and a reader of a target package should not have to
// decode which one is being made. The names are stored as written -- the enum
// they were checked against is the vocabulary, and what each one gates is the
// lowering's to know.
func markGenCan(m *mark) error     { return markGen(m, "can") }
func markGenCannot(m *mark) error  { return markGen(m, "cannot") }
func markGenWants(m *mark) error   { return markGen(m, "wants") }
func markGenRenders(m *mark) error { return markGen(m, "renders") }

// markGenName implements #[gen.name]: the string a build-target node is known
// by outside SNGL. Where it may be written -- a build-target node, and only
// one -- is finishTreeMarks' question, for the reason the other gen marks'
// placement is.
func markGenName(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[gen.name] cannot mark %s; it belongs on the build-tree node a target package declares", ast.DeclFormName(m.decl))
	}
	name := m.args.String("target")
	if name == "" {
		return fmt.Errorf("#[gen.name] requires a non-empty name")
	}
	if comp.Gen == nil {
		comp.Gen = &ir.GenCaps{}
	}
	if comp.Gen.TargetName != "" {
		return fmt.Errorf("#[gen.name(%q)]: already named %q", name, comp.Gen.TargetName)
	}
	comp.Gen.TargetName = name
	comp.Gen.TargetLanguage = m.args.String("language")
	comp.Gen.Library = m.args.Bool("library")
	return nil
}

// markGenNative implements #[gen.native]: the key of the Go generator a
// build-target node's target is generated by. Placement is finishTreeMarks',
// as #[gen.name]'s is.
func markGenNative(m *mark) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[gen.native] cannot mark %s; it belongs on the build-tree node a target package declares", ast.DeclFormName(m.decl))
	}
	key := m.args.String("generator")
	if key == "" {
		return fmt.Errorf("#[gen.native] requires a non-empty generator")
	}
	if comp.Gen == nil {
		comp.Gen = &ir.GenCaps{}
	}
	if comp.Gen.Native != "" {
		return fmt.Errorf("#[gen.native(%q)]: already generated by %q", key, comp.Gen.Native)
	}
	comp.Gen.Native = key
	return nil
}

// markGenProtocol implements #[gen.protocol(op)]: the function is that
// operation of the protocol its component's widget is built with. What the
// signature alone decides is judged here; which component it serves, and
// whether that one may have it, once every mark of the package has run
// (bindProtocols), since the component's own #[intrinsic] may run after.
func markGenProtocol(m *mark) error {
	fn, ok := m.sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[gen.protocol] cannot mark %s; it marks a function", ast.DeclFormName(m.decl))
	}
	op := ir.ProtocolOp(m.args.Ident("op"))
	if fn.Protocol != ir.ProtocolNone {
		return fmt.Errorf("#[gen.protocol(%s)]: already the %s operation", op, fn.Protocol)
	}
	switch op {
	case ir.ProtocolCreate:
		if len(fn.Params) > 0 {
			return fmt.Errorf("#[gen.protocol(create)] takes no parameters: the widget is made before any prop is written")
		}
		// Declared, not inferred: an `=>` body's type is not known until the
		// body is checked, which is after every mark has run.
		if fn.Return == nil || fn.Return.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(create)] declares the #[intrinsic] component it returns: func f() C { return … }")
		}
	case ir.ProtocolAppend, ir.ProtocolRemove:
		if len(fn.Params) != 2 {
			return fmt.Errorf("#[gen.protocol(%s)] takes the parent and the child: func f(parent P, child ui.node)", op)
		}
		if t := fn.Params[0].Type; t == nil || t.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(%s)] declares the #[intrinsic] component it adds to as its first parameter", op)
		}
	case ir.ProtocolConnect:
		if len(fn.Params) != 3 {
			return fmt.Errorf("#[gen.protocol(connect)] takes the node, the event's name and the handler: func f(w ui.node, event string, handler func())")
		}
		if t := fn.Params[0].Type; t == nil || t.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(connect)] declares the node it connects to as its first parameter")
		}
		if t := fn.Params[1].Type; t == nil || t.Kind != ir.TypeString {
			return fmt.Errorf("#[gen.protocol(connect)] is handed the event's name, a string, as its second parameter")
		}
		if t := fn.Params[2].Type; t == nil || t.Kind != ir.TypeFunc {
			return fmt.Errorf("#[gen.protocol(connect)] is handed the handler, a function, as its third parameter")
		}
	case ir.ProtocolInsertBefore:
		if len(fn.Params) != 3 {
			return fmt.Errorf("#[gen.protocol(insertBefore)] takes the parent, the child and the child it goes before: func f(parent P, child ui.node, before ui.node)")
		}
		for _, p := range fn.Params {
			if p.Type == nil || p.Type.Kind != ir.TypeComponent {
				return fmt.Errorf("#[gen.protocol(insertBefore)] declares the #[intrinsic] component it adds to, then the two nodes")
			}
		}
	case ir.ProtocolHandle:
		if len(fn.Params) != 1 || fn.Params[0].Type == nil || fn.Params[0].Type.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(handle)] takes a node: func f(n ui.node) H")
		}
		if fn.Return == nil || fn.Return.Kind == ir.TypeVoid || fn.Return.Kind == ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(handle)] declares the type a node is held as, which is no component, as its return type")
		}
	case ir.ProtocolContents:
		if len(fn.Params) != 0 || fn.Return == nil || fn.Return.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(contents)] takes nothing and returns the container it makes: func f() Box")
		}
	case ir.ProtocolAnchor:
		if len(fn.Params) != 2 || fn.Params[0].Type == nil || fn.Params[0].Type.Kind != ir.TypeComponent || fn.Params[1].Type == nil || fn.Params[1].Type.Kind != ir.TypeComponent || fn.Return == nil || fn.Return.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(anchor)] takes the container and the anchor a render slot holds, and returns the anchor: func f(parent ui.node, anchor ui.node) ui.node")
		}
	case ir.ProtocolRedraw:
		if len(fn.Params) != 1 || fn.Params[0].Type == nil || fn.Params[0].Type.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(redraw)] takes the #[intrinsic] canvas it asks to paint again: func f(w C)")
		}
	case ir.ProtocolAttach, ir.ProtocolDetach:
		if len(fn.Params) != 1 || fn.Params[0].Type == nil || fn.Params[0].Type.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(%s)] takes the node at the program's root: func f(w Window)", op)
		}
	case ir.ProtocolSet:
		if len(fn.Params) != 2 {
			return fmt.Errorf("#[gen.protocol(set)] takes the widget and the value, named as the prop it sets: func f(w W, label string)")
		}
		if t := fn.Params[0].Type; t == nil || t.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(set)] declares the #[intrinsic] component it sets as its first parameter")
		}
	case ir.ProtocolOn:
		if len(fn.Params) != 2 {
			return fmt.Errorf("#[gen.protocol(on)] takes the widget and the handler, named as the event it connects: func f(w W, reachEnd func())")
		}
		if t := fn.Params[0].Type; t == nil || t.Kind != ir.TypeComponent {
			return fmt.Errorf("#[gen.protocol(on)] declares the #[intrinsic] component it connects to as its first parameter")
		}
		if t := fn.Params[1].Type; t == nil || t.Kind != ir.TypeFunc {
			return fmt.Errorf("#[gen.protocol(on)] is handed the handler, a function, as its second parameter")
		}
	default:
		return fmt.Errorf("#[gen.protocol(%s)]: the compiler implements no such operation", op)
	}
	fn.Protocol = op
	m.c.protocols = append(m.c.protocols, protocolMark{fn: fn, pos: m.attr.Pos})
	return nil
}

// markGenFires implements #[gen.fires(event)]: the function is how a test
// fires event on a node of the component its first parameter is, handed what
// the test hands the event after it. Which component, and whether it has
// the event, is bindProtocols' question, as for #[gen.protocol].
func markGenFires(m *mark) error {
	fn, ok := m.sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[gen.fires] cannot mark %s; it marks a function", ast.DeclFormName(m.decl))
	}
	event := m.args.String("event")
	if event == "" {
		return fmt.Errorf("#[gen.fires] names the event it fires, and the name is empty")
	}
	if fn.Protocol != ir.ProtocolNone {
		return fmt.Errorf("#[gen.fires(%q)]: already the %s operation", event, fn.Protocol)
	}
	if len(fn.Params) == 0 || fn.Params[0].Type == nil || fn.Params[0].Type.Kind != ir.TypeComponent {
		return fmt.Errorf("#[gen.fires] declares the #[intrinsic] component it fires on as its first parameter: func f(w W, value string)")
	}
	fn.Protocol = ir.ProtocolFire
	m.c.protocols = append(m.c.protocols, protocolMark{fn: fn, pos: m.attr.Pos, event: event})
	return nil
}

// markGenEntry implements #[gen.entry]: a function the generated entry
// calls, which lower.LibFuncs promotes for the target declaring it.
func markGenEntry(m *mark) error {
	fn, ok := m.sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[gen.entry] cannot mark %s; it marks a function", ast.DeclFormName(m.decl))
	}
	if fn.IsMethod() || fn.AST != nil && fn.AST.Body == nil && fn.AST.Block.Pos == (ast.Pos{}) || fn.Foreign.Path != "" || fn.Protocol != ir.ProtocolNone {
		return fmt.Errorf("#[gen.entry] marks a function with a body, no method, native or protocol operation")
	}
	fn.GenEntry = true
	return nil
}

// markGenConnects implements #[gen.connects(name)]: the event's name as the
// host knows it, which the connect operation is handed in place of the
// event's own.
func markGenConnects(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[gen.connects] names the event as its host knows it, and the name is empty")
	}
	evt, prop := m.sym.(*ir.Prop)
	if !evt.IsEvent() {
		what := ast.DeclFormName(m.decl)
		if prop {
			what = "a parameter"
		}
		return fmt.Errorf("#[gen.connects] cannot mark %s; it marks an event", what)
	}
	if evt.Connects != "" {
		return fmt.Errorf("#[gen.connects(%q)]: @%s already connects %q", name, evt.Name, evt.Connects)
	}
	evt.Connects = name
	return nil
}

func markGen(m *mark, kind string) error {
	comp, ok := m.sym.(*ir.Component)
	if !ok {
		return fmt.Errorf("#[gen.%s] cannot mark %s; it belongs on the build-tree node a target package declares, or on an #[intrinsic] primitive", kind, ast.DeclFormName(m.decl))
	}
	// Which component it may be written on is finishTreeMarks' question,
	// asked of the return position bindTree read, beside the other rules
	// about what a component's marks say of its tree.
	arg := "caps"
	switch kind {
	case "wants":
		arg = "passes"
	case "renders":
		arg = "these"
	}
	names := m.args.Idents(arg)
	if len(names) == 0 {
		return fmt.Errorf("#[gen.%s] names nothing", kind)
	}
	if comp.Gen == nil {
		comp.Gen = &ir.GenCaps{}
	}
	switch kind {
	case "can":
		comp.Gen.Can = append(comp.Gen.Can, names...)
	case "cannot":
		comp.Gen.Cannot = append(comp.Gen.Cannot, names...)
	case "wants":
		comp.Gen.Wants = append(comp.Gen.Wants, names...)
	case "renders":
		comp.Gen.Renders = append(comp.Gen.Renders, names...)
	}
	// Both ways on one declaration is an error rather than a precedence rule
	// nobody can remember. Across declarations it is the whole point: a
	// platform's `cannot` overrules the language's `can`.
	for _, n := range comp.Gen.Can {
		if slices.Contains(comp.Gen.Cannot, n) {
			return fmt.Errorf("#[gen] names %q both ways on one declaration", n)
		}
	}
	for _, set := range [][]string{comp.Gen.Can, comp.Gen.Cannot, comp.Gen.Wants, comp.Gen.Renders} {
		if n, dup := firstDuplicate(set); dup {
			return fmt.Errorf("#[gen] names %q twice", n)
		}
	}
	return nil
}

func firstDuplicate(names []string) (string, bool) {
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if seen[n] {
			return n, true
		}
		seen[n] = true
	}
	return "", false
}

// markBuildOpt implements #[build.opt]: a const whose value the command line
// may give. What its type must be is asked once the initializer has been
// checked (checkPendingConstInits), the type being the initializer's where
// none is written.
func markBuildOpt(m *mark) error {
	v, ok := m.sym.(*ir.Var)
	if !ok || !v.IsConst {
		return fmt.Errorf("#[build.opt] cannot mark %s; a build option is a const", ast.DeclFormName(m.decl))
	}
	v.Option = true
	return nil
}
