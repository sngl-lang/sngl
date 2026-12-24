package checker

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// markTarget is a syntax form a mark can be written on. The AST knows only
// that some forms carry `#[...]` attributes; a mark is what this package makes
// of one, so the interface that names them marks lives here rather than there.
type markTarget interface {
	MacroAttrs() []ast.MacroAttr
}

// markKey identifies a mark by the lib/ declaration it was written from,
// which is what an implementation is bound to.
type markKey struct{ pkg, name string }

// markImpl is what a mark does. It is handed the arguments the checker
// validated against the declared signature, the declaration as written, and
// the IR the checker has just built for it.
type markImpl func(*mark) error

type mark struct {
	c    *checker
	attr ast.MacroAttr
	args markArgs
	// decl is what the mark was written on, as written: an ast.Attributed
	// declaration form, or an ast.Param for a component prop. A mark reads it
	// for the facts the IR does not carry — how many names a field declares,
	// whether a component declared a children type of its own.
	decl markTarget
	// sym is the IR the declaration registered as: *ir.StructDef, *ir.Func,
	// *ir.Component, *ir.Var, *ir.UnitDef, *ir.StructField, *ir.Prop.
	sym any
}

// applyMarks resolves and runs the marks written on decl. sym is the IR the
// checker has just built for it; every mark writes what it has to say there.
//
// Called from each registration site, so a mark applies once and to the
// declaration it was written on -- but during pass1's registration it runs
// later, once every declaration of the package is registered (afterMarks):
// a mark resolves its macro through the scope, and the macro may be a func
// of this package that registers further down.
func (c *checker) applyMarks(decl ast.Stmt, sym any) {
	a, ok := decl.(ast.Attributed)
	if !ok || len(a.MacroAttrs()) == 0 {
		return
	}
	c.afterMarks(func() {
		for _, attr := range a.MacroAttrs() {
			c.applyMark(attr, a, sym, nil, "")
		}
	})
}

// applyViewMarks runs the marks of a declaration written in a block.
func (c *checker) applyViewMarks(decl ast.Stmt, sym ir.Symbol) {
	defer c.enterProgramDecl(sym)()
	c.applyMarks(decl, sym)
}

// enterProgramDecl notes sym while its marks run, where it is declared in the
// program's own block. The func returned ends that.
func (c *checker) enterProgramDecl(sym ir.Symbol) func() {
	prev := c.programDecl
	if c.once && c.funcDepth == 0 && c.currentComponent == nil {
		c.programDecl = sym
	}
	return func() { c.programDecl = prev }
}

// afterMarks runs f once the marks registered ahead of it have run: at the
// end of pass1's registration while that is under way, in the order queued,
// and at once anywhere else. A check reading what a mark said about a
// declaration is queued after the declaration's marks, which is all the
// ordering it needs.
func (c *checker) afterMarks(f func()) {
	if c.pendingMarks == nil {
		f()
		return
	}
	*c.pendingMarks = append(*c.pendingMarks, pendingMark{c.doc, f})
}

// runPendingMarks runs what afterMarks queued and closes the queue, so every
// later registrar marks as it goes. The file is restored per entry: a mark
// resolves through the scope of the file it was written in, and the queue
// spans every file of the package.
func (c *checker) runPendingMarks() {
	q := c.pendingMarks
	c.pendingMarks = nil
	if q == nil {
		return
	}
	for _, m := range *q {
		if m.doc != nil {
			c.resumeFile(m.doc)
		}
		m.run()
	}
}

// pendingMark is one declaration's marks, or a check reading them, held
// until the package is registered.
type pendingMark struct {
	doc *ast.Document
	run func()
}

// paramMarks are the marks that may be written in a component's parameter
// list. Every other mark says something about a declaration that a parameter is
// not, so the position is refused rather than left to the mark to notice.
var paramMarks = map[markKey]bool{
	{"macro", "wildcard"}:  true,
	{"macro", "construct"}: true,
	{"macro", "untracked"}: true,
	{"x/gen", "connects"}:  true,
}

// applyParamMarks resolves and runs the marks written on a component prop.
// prop is the ir.Prop the checker has just built for it, which is what a mark
// legal here writes to.
func (c *checker) applyParamMarks(p ast.Param, prop *ir.Prop) {
	if len(p.MacroAttrs()) == 0 {
		return
	}
	// Copied past the return so only a marked declaration moves to the heap.
	marked := p
	c.afterMarks(func() {
		for _, attr := range marked.MacroAttrs() {
			c.applyMark(attr, marked, prop, paramMarks, "a parameter")
		}
	})
}

// applyMark runs one mark. allowed is what site, a position that admits only
// some marks, admits, nil for a declaration.
func (c *checker) applyMark(attr ast.MacroAttr, decl markTarget, sym any, allowed map[markKey]bool, site string) {
	uri, fn, ok := c.resolveMacro(attr)
	if !ok {
		return
	}
	if allowed != nil && !allowed[markKey{uri, attr.Name}] {
		c.error(attr.Pos, "#[%s] cannot mark %s", attr.MacroName(), site)
		return
	}
	args, err := markArgsFor(fn, attr.Args, c.markConstValue)
	if err != nil {
		pos := attr.Pos
		if e, ok := err.(*markArgError); ok {
			pos = e.pos
		}
		c.error(pos, "macro %s: %s", attr.MacroName(), err)
		return
	}
	impl, ok := markImpls[markKey{uri, attr.Name}]
	if !ok {
		// The declaration says the macro exists; nothing in the compiler says
		// what it does.
		c.error(attr.Pos, "macro %s is declared by sngl:%s but the compiler implements no mark for it", attr.MacroName(), uri)
		return
	}
	if err := impl(&mark{c: c, attr: attr, args: args, decl: decl, sym: sym}); err != nil {
		c.error(attr.Pos, "%s", err)
	}
}

// resolveMacro finds the macro declaration an attribute names.
//
// Through the ordinary scope, the same way every other name resolves. A macro
// used to be looked up in a table this package built by re-scanning the import
// statements — a second resolver for one question, which is why a package could
// not use a macro it declared itself: its own declarations were never in that
// table, though they were always in scope.
//
// Only a sngl: import maps an alias to a package. An alias naming nothing
// imported is an error rather than an ambient lookup — a macro package is a
// dependency, and resolving it from the bare name would make `#[draw.shape]`
// mean something different depending on what was linked in.
func (c *checker) resolveMacro(attr ast.MacroAttr) (uri string, fn *ir.Func, ok bool) {
	if attr.Alias == "" {
		sym, found := c.scope.Lookup(attr.Name)
		if !found {
			c.error(attr.Pos, "unknown macro %q: nothing in scope declares it", attr.Name)
			return "", nil, false
		}
		return c.macroFrom(attr, sym)
	}
	nsSym, found := c.scope.Lookup(attr.Alias)
	if !found {
		if hint := macroImportHint(attr.Alias, attr.Name); hint != "" {
			c.error(attr.Pos, "unknown macro package %q: import it with import %q", attr.Alias, hint)
		} else {
			c.error(attr.Pos, "unknown macro package %q: nothing is imported as %s, and no library package declares a mark %s.%s", attr.Alias, attr.Alias, attr.Alias, attr.Name)
		}
		return "", nil, false
	}
	ns, isNS := nsSym.(*ir.Namespace)
	if !isNS || ns.Pkg == nil {
		c.error(attr.Pos, "%q is not a library package, so it declares no macros", attr.Alias)
		return "", nil, false
	}
	member, found := ns.Pkg.Symbols.LookupMember(attr.Name)
	if !found {
		c.error(attr.Pos, "unknown macro %q: package %q declares none of that name", attr.Name, pkgURIOf(ns.Pkg, attr.Alias))
		return "", nil, false
	}
	return c.macroFrom(attr, member)
}

// markSymNoun says what a symbol a mark named is, in the program's words.
func markSymNoun(sym ir.Symbol) string {
	switch sym.(type) {
	case *ir.Var:
		return "value"
	case *ir.Component:
		return "component"
	case *ir.StructDef:
		return "struct"
	case *ir.EnumDef:
		return "enum"
	case *ir.UnitDef:
		return "unit"
	case *ir.Namespace:
		return "package"
	}
	return "declaration"
}

// macroFrom accepts a resolved symbol as a macro, or says why it is not one.
//
// A macro is a declaration whose return type is sngl:internal/ir's Macro, and
// nothing else about it is special — which is the point of resolving it here
// rather than in a table of its own.
func (c *checker) macroFrom(attr ast.MacroAttr, sym ir.Symbol) (string, *ir.Func, bool) {
	fn, isFunc := sym.(*ir.Func)
	if !isFunc {
		c.error(attr.Pos, "%q is not a macro: it is a %s; a mark names a declaration returning ir.Macro", attr.MacroName(), markSymNoun(sym))
		return "", nil, false
	}
	// `#[_builtin(null)]`: sngl:builtin is in every scope, and its unexported
	// marks are the library's, which reached a program's declarations.
	if !isExportedMemberName(fn.Name) && !c.inLibSource() && c.macroHome(fn) != c.declPkg() {
		c.error(attr.Pos, "%q is unexported and cannot be used outside its package", attr.MacroName())
		return "", nil, false
	}
	if !c.isMacroSig(fn.Return) {
		c.error(attr.Pos, "%q is not a macro: it answers %s; a mark names a declaration returning ir.Macro", attr.MacroName(), fn.Return)
		return "", nil, false
	}
	// The package the macro was declared in, whose root scope its parameter
	// types resolve against. Asking libPkg for the package currently loading
	// would re-enter its own load, which is what kept a package from using a
	// macro it declares; the one being built is already in hand.
	// Symbols may be nil for a package still assembling its own: the signature
	// is resolved once, and a mark applied before there is a scope to resolve
	// against gets the declared types as written.
	if pkg := c.macroHome(fn); pkg != nil && pkg.Symbols != nil {
		c.resolveMacroSig(pkg, fn)
	}
	return strings.TrimPrefix(fn.PkgPath(), "sngl:"), fn, true
}

// refuseParamMarks reports the marks written on a function or lambda
// parameter. The grammar accepts one there, but a mark annotates a
// declaration and such a parameter is not one: there is nothing for a mark to
// say about it. Refusing at registration puts the report where the parameter
// is known, so no walk of the document is needed to find one.
//
// A component prop is the exception and goes through applyParamMarks.
// refuseConstParams refuses the `const` prefix in a list whose values arrive
// from something other than a call site: a lambda's, a handler's, a slot
// population's. The prefix says every caller passes a compile-time value, and
// what supplies these is not a call the checker reads -- a host, an event, an
// insertion -- so the promise would be kept by nobody. The grammar admits it in
// every parameter list, the trade ArgList makes.
func (c *checker) refuseConstParams(params []ast.Param, where string) {
	for _, p := range params {
		if p.Const {
			c.error(p.Pos, "%s parameter %q cannot be const: only a declaration's callers can promise a compile-time value", where, p.Name)
		}
	}
}

func (c *checker) refuseParamMarks(params []ast.Param) {
	for _, p := range params {
		for _, attr := range p.MacroAttrs() {
			c.error(attr.Pos, "#[%s] cannot mark a parameter", attr.MacroName())
		}
	}
}

// markArgs holds a mark's arguments, checked against the declared parameter
// list and addressable by parameter name.
type markArgs struct {
	params []*ir.Param
	vals   []markVal
}

type markVal struct {
	set    bool // false when an optional parameter was omitted
	str    string
	num    int64
	ident  string
	idents []string
	flag   bool
	expr   ast.Expr
}

func (a markArgs) index(name string) int {
	for i, p := range a.params {
		if p.Name == name {
			return i
		}
	}
	return -1
}

// Has reports whether an optional argument was supplied.
func (a markArgs) Has(name string) bool {
	i := a.index(name)
	return i >= 0 && a.vals[i].set
}

// Expr is an argument as written, for a parameter whose form is no constant.
func (a markArgs) Expr(name string) ast.Expr {
	if i := a.index(name); i >= 0 {
		return a.vals[i].expr
	}
	return nil
}

func (a markArgs) String(name string) string {
	if i := a.index(name); i >= 0 {
		return a.vals[i].str
	}
	return ""
}

// Int is the value of an integer-typed parameter.
func (a markArgs) Int(name string) int64 {
	if i := a.index(name); i >= 0 {
		return a.vals[i].num
	}
	return 0
}

// Bool is the value of a bool-typed parameter.
func (a markArgs) Bool(name string) bool {
	if i := a.index(name); i >= 0 {
		return a.vals[i].flag
	}
	return false
}

// Ident is the enum member an enum-typed parameter was given.
func (a markArgs) Ident(name string) string {
	if i := a.index(name); i >= 0 {
		return a.vals[i].ident
	}
	return ""
}

// Idents is the value of a list-typed parameter, empty when the mark supplied
// none.
func (a markArgs) Idents(name string) []string {
	if i := a.index(name); i >= 0 {
		return a.vals[i].idents
	}
	return nil
}

// argKind is how a declared parameter type is written at a mark's use site.
// A mark's arguments are constants read at check time, so a parameter's type
// says which constant form its argument takes rather than what a value of it
// would be.
type argKind int

const (
	argExpr    argKind = iota // any expression; nothing reads one yet
	argString                 // constant string
	argInt                    // constant integer
	argBool                   // true or false
	argIdent                  // one enum member, written bare
	argIdents                 // enum members: the remaining positional arguments, or a list by name
	argStrings                // a list literal of constant strings
)

// markArgKind reads a parameter's declared type as an argument form, plus the
// member names an enum-typed one accepts. A list of enum members is variadic:
// the flags a mark carries are written as bare identifiers after its other
// arguments, not as a list literal. A list of strings is a list literal, by
// name or position, whose every element is a constant string.
func markArgKind(t *ir.Type) (argKind, []string) {
	if t == nil {
		return argExpr, nil
	}
	switch t.Kind {
	case ir.TypeString:
		return argString, nil
	case ir.TypeInt:
		return argInt, nil
	case ir.TypeBool:
		return argBool, nil
	case ir.TypeEnum:
		return argIdent, enumMemberNames(t)
	case ir.TypeList:
		if len(t.Elems) == 1 && t.Elems[0] != nil && t.Elems[0].Kind == ir.TypeEnum {
			return argIdents, enumMemberNames(t.Elems[0])
		}
		if len(t.Elems) == 1 && t.Elems[0] != nil && t.Elems[0].Kind == ir.TypeString {
			return argStrings, nil
		}
	}
	return argExpr, nil
}

func enumMemberNames(t *ir.Type) []string {
	ed, ok := t.Decl.Raw.(*ir.EnumDef)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(ed.Members))
	for _, m := range ed.Members {
		names = append(names, m.Name)
	}
	return names
}

// markArgsFor binds a mark's arguments to the macro's declared parameters and
// reads each to its form. A mark's argument list is a call's: positional
// arguments fill the parameters in order, a named one the parameter it names,
// and a parameter with a default may be omitted. A trailing list of enum
// members is a rest, taking the positional arguments past the others, or a
// list literal written by name.
func markArgsFor(fn *ir.Func, raw []ast.Arg, constVal func(string) (ast.Expr, bool)) (markArgs, error) {
	params := fn.Params
	n := len(params)
	variadic := -1
	if n > 0 {
		if kind, _ := markArgKind(params[n-1].Type); kind == argIdents {
			variadic = n - 1
		}
	}
	vals := make([]markVal, n)
	var rest []string
	var restPos *ast.Pos
	positional, seenNamed := 0, false
	for _, a := range raw {
		pos := a.Value.ExprPos()
		idx := positional
		if a.Name == "" {
			switch {
			case seenNamed:
				return markArgs{}, argErr(pos, "positional argument after named argument")
			case variadic >= 0 && idx >= variadic:
				_, enum := markArgKind(params[variadic].Type)
				v, err := readMarkArg(argIdent, enum, a.Value, constVal)
				if err != nil {
					return markArgs{}, argErr(pos, "argument %q: %s", params[variadic].Name, err)
				}
				rest = append(rest, v.ident)
				if restPos == nil {
					restPos = pos
				}
				continue
			case idx >= n:
				return markArgs{}, argErr(pos, "too many arguments: expected at most %d", n)
			}
			positional++
		} else {
			seenNamed = true
			pos = &a.NamePos
			idx = slices.IndexFunc(params, func(p *ir.Param) bool { return p.Name == a.Name })
			if idx < 0 {
				return markArgs{}, argErr(pos, "unknown parameter %q", a.Name)
			}
			if vals[idx].set {
				return markArgs{}, argErr(pos, "parameter %q already provided", a.Name)
			}
		}
		p := params[idx]
		kind, enum := markArgKind(p.Type)
		v, err := readMarkArg(kind, enum, a.Value, constVal)
		if err != nil {
			return markArgs{}, argErr(a.Value.ExprPos(), "argument %q: %s", p.Name, err)
		}
		vals[idx] = v
	}
	if variadic >= 0 {
		if vals[variadic].set && rest != nil {
			return markArgs{}, argErr(restPos, "parameter %q already provided", params[variadic].Name)
		}
		if !vals[variadic].set {
			vals[variadic] = markVal{set: true, idents: rest}
		}
	}
	for i, p := range params {
		if !vals[i].set && p.Default == nil {
			return markArgs{}, fmt.Errorf("missing required argument %q", p.Name)
		}
	}
	return markArgs{params: params, vals: vals}, nil
}

// markArgError is a mark's argument refused at the argument, where the
// position is known; an error without one is reported at the mark.
type markArgError struct {
	pos ast.Pos
	msg string
}

func (e *markArgError) Error() string { return e.msg }

func argErr(pos *ast.Pos, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if pos == nil || !pos.IsSet() {
		return errors.New(msg)
	}
	return &markArgError{*pos, msg}
}

func readMarkArg(kind argKind, enum []string, e ast.Expr, constVal func(string) (ast.Expr, bool)) (markVal, error) {
	switch kind {
	case argString:
		// Resolving names, which is what lets twenty declarations share one
		// import path instead of spelling it: `_canvasPkg` alone, or
		// `base + "/api"`, since the value substitutes into an ordinary
		// constant string expression.
		//
		// An `argIdent` parameter below is deliberately not given the resolver:
		// there the identifier *is* the value -- a flag name -- and resolving
		// it would turn a flag that happened to share a const's name into that
		// const's value.
		s, err := ast.EvalStringWith(e, constVal)
		if err != nil {
			return markVal{}, err
		}
		return markVal{set: true, str: s}, nil
	case argInt:
		n, err := ast.EvalInt(e)
		if err != nil {
			return markVal{}, err
		}
		return markVal{set: true, num: n}, nil
	case argBool:
		// true and false are names, not literals, in the source.
		id, ok := e.(*ast.IdentExpr)
		if !ok || (id.Name != "true" && id.Name != "false") {
			return markVal{}, fmt.Errorf("expected true or false")
		}
		return markVal{set: true, flag: id.Name == "true"}, nil
	case argIdents:
		list, ok := e.(*ast.ListExpr)
		if !ok {
			return markVal{}, fmt.Errorf("expected a list of identifiers")
		}
		idents := make([]string, 0, len(list.Elements))
		for _, el := range list.Elements {
			v, err := readMarkArg(argIdent, enum, el, constVal)
			if err != nil {
				return markVal{}, err
			}
			idents = append(idents, v.ident)
		}
		return markVal{set: true, idents: idents}, nil
	case argStrings:
		// Each element as argString reads one, names resolved.
		list, ok := e.(*ast.ListExpr)
		if !ok {
			return markVal{}, fmt.Errorf("expected a list of strings")
		}
		strs := make([]string, 0, len(list.Elements))
		for _, el := range list.Elements {
			s, err := ast.EvalStringWith(el, constVal)
			if err != nil {
				return markVal{}, err
			}
			strs = append(strs, s)
		}
		return markVal{set: true, idents: strs}, nil
	case argIdent:
		id, ok := e.(*ast.IdentExpr)
		if !ok {
			return markVal{}, fmt.Errorf("expected an identifier")
		}
		if len(enum) > 0 && !slices.Contains(enum, id.Name) {
			return markVal{}, fmt.Errorf("unknown value %q (want one of: %s)", id.Name, strings.Join(enum, ", "))
		}
		return markVal{set: true, ident: id.Name}, nil
	default:
		return markVal{set: true, expr: e}, nil
	}
}

// MacroIsImplemented reports whether the compiler implements the macro
// `sngl:<pkg>` declares as name. A declaration is what makes a macro exist,
// so this is the one thing about a macro that Go still decides; lib's drift
// test asserts that every declaration has an answer here.
func MacroIsImplemented(pkg, name string) bool {
	_, ok := markImpls[markKey{pkg, name}]
	return ok
}

// macroImportHint is the import a mark written with an alias nothing imports
// wanted: the one package declaring a mark of that name the compiler
// implements whose path is the alias or ends in it, so `c.native` is
// sngl:language/c and `go.native` sngl:language/go. It is empty where no package or
// more than one does, which a diagnostic says rather than guess.
func macroImportHint(alias, name string) string {
	found := ""
	for k := range markImpls {
		if k.name != name || k.pkg != alias && !strings.HasSuffix(k.pkg, "/"+alias) {
			continue
		}
		if found != "" {
			return ""
		}
		found = "sngl:" + k.pkg
	}
	return found
}

// pkgURIOf names a package the way an import writes it, for a diagnostic about
// one. A Package does not carry its own URI, so it is read off a declaration in
// it; a package with nothing to read falls back to the alias the mark used.
func pkgURIOf(pkg *ir.Package, alias string) string {
	if pkg != nil {
		for _, sd := range pkg.Structs {
			if sd.PkgPath() != "" {
				return sd.PkgPath()
			}
		}
		for _, fn := range pkg.Funcs {
			if fn.PkgPath() != "" {
				return fn.PkgPath()
			}
		}
		for _, m := range pkg.Macros {
			if m.PkgPath() != "" {
				return m.PkgPath()
			}
		}
	}
	return alias
}

// macroHome is the package a macro was declared in, without re-entering a load.
func (c *checker) macroHome(fn *ir.Func) *ir.Package {
	if fn.Pkg == nil || fn.PkgPath() == "" {
		return c.declPkg()
	}
	return fn.Pkg
}

// markConstValue resolves a package-level `const NAME = <expr>` for a mark
// argument.
//
// From the declarations rather than from a scope: a const's value is checked
// after the marks run (checkPendingConstInits), since what an initializer
// reads may be what a mark said, so the registered const has no value yet to
// hand over. The same reason `ast.EvalString` never consults scope.
//
// Package-level only, and the first spec of that name wins. A duplicate is
// `claimTopLevel`'s to report, and reporting it here as well would name the
// mark rather than the declaration.
func (c *checker) markConstValue(name string) (ast.Expr, bool) {
	for _, d := range c.docs {
		for _, stmt := range d.Stmts {
			cd, ok := stmt.(*ast.ConstDecl)
			if !ok {
				continue
			}
			for _, spec := range cd.Specs {
				if slices.Contains(spec.Names, name) && spec.Default != nil {
					return spec.Default, true
				}
			}
		}
	}
	return nil, false
}
