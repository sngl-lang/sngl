package checker

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// ownedMark is a #[owned] whose release is judged once every body is checked:
// a `=>` release has no return type until its body is read.
type ownedMark struct {
	pos ast.Pos
	def *ir.StructDef
}

// markOwned implements #[owned(release)]: a value of the struct is the
// program's to give back, and release is how.
func markOwned(m *mark) error {
	sd, ok := m.sym.(*ir.StructDef)
	if !ok {
		return fmt.Errorf("#[owned] cannot mark %s; only a struct is a type a value of which is owned", ast.DeclFormName(m.decl))
	}
	e := m.args.Expr("release")
	sym, name, ok := m.c.lookupMarkRef(e)
	switch {
	case !ok && name == "":
		return fmt.Errorf("#[owned] names its release, a function, by name")
	case !ok:
		return fmt.Errorf("undefined: %s", name)
	}
	fn, ok := sym.(*ir.Func)
	if !ok {
		return fmt.Errorf("#[owned]: %s is not a function; the release is the function that gives a %s back", name, sd.Name)
	}
	sd.Release = fn
	if m.args.Has("retain") {
		sym, name, ok := m.c.lookupMarkRef(m.args.Expr("retain"))
		switch {
		case !ok && name == "":
			return fmt.Errorf("#[owned] names its retain, a function, by name")
		case !ok:
			return fmt.Errorf("undefined: %s", name)
		}
		fn, ok := sym.(*ir.Func)
		if !ok {
			return fmt.Errorf("#[owned]: %s is not a function; the retain is the function that gives a second holder its own %s", name, sd.Name)
		}
		sd.Retain = fn
	}
	m.c.ownedMarks = append(m.c.ownedMarks, ownedMark{pos: m.attr.Pos, def: sd})
	return nil
}

// lookupMarkRef resolves a declaration a mark's argument names, bare or
// through an import's alias.
func (c *checker) lookupMarkRef(e ast.Expr) (ir.Symbol, string, bool) {
	switch x := e.(type) {
	case *ast.IdentExpr:
		sym, ok := c.scope.Lookup(x.Name)
		return sym, x.Name, ok
	case *ast.SelectExpr:
		id, ok := x.Operand.(*ast.IdentExpr)
		if !ok {
			break
		}
		name := id.Name + "." + x.Field
		nsSym, ok := c.scope.Lookup(id.Name)
		ns, isNS := nsSym.(*ir.Namespace)
		if !ok || !isNS || ns.Pkg == nil {
			return nil, name, false
		}
		sym, ok := ns.Pkg.Symbols.LookupMember(x.Field)
		return sym, name, ok
	}
	return nil, "", false
}

// checkOwnedReleases refuses a release that is not a func(T) of its own type
// returning nothing, and a retain that is not a func(T) T.
func (c *checker) checkOwnedReleases() {
	for _, om := range c.ownedMarks {
		fn := om.def.Release
		ok := len(fn.Params) == 1 && fn.Params[0].Type != nil && fn.Params[0].Type.Decl.In(c.pkg) == om.def &&
			(fn.Return == nil || fn.Return.Kind == ir.TypeVoid)
		if !ok {
			c.error(om.pos, "#[owned]: release %s must be func(%s), taking the value it gives back and answering nothing; it is %s", fn.Name, om.def.Name, fn.SymType())
		}
		if rt := om.def.Retain; rt != nil {
			ok := len(rt.Params) == 1 && rt.Params[0].Type != nil && rt.Params[0].Type.Decl.In(c.pkg) == om.def &&
				rt.Return != nil && rt.Return.Decl.In(c.pkg) == om.def
			if !ok {
				c.error(om.pos, "#[owned]: retain %s must be func(%s) %s, taking the value a second holder stores and answering it; it is %s", rt.Name, om.def.Name, om.def.Name, rt.SymType())
			}
		}
	}
	c.ownedMarks = nil
}

// funcParam is what a mark on a declared function's parameter is handed.
type funcParam struct {
	param  *ir.Param
	bodied bool
}

func markRetains(m *mark) error { return markTransfer(m, ir.TransferRetains, "retains") }

func markMoves(m *mark) error { return markTransfer(m, ir.TransferMoves, "moves") }

// markTransfer implements #[retains] and #[moves]: what a native does with
// an argument once the call returns. A function with a body says what it does
// with one itself, so only a bodyless declaration needs telling.
func markTransfer(m *mark, t ir.Transfer, name string) error {
	fp, ok := m.sym.(funcParam)
	if !ok || fp.bodied {
		what := "a parameter of a function with a body, which says what it does with its argument itself"
		if !ok {
			what = ast.DeclFormName(m.decl)
		}
		return fmt.Errorf("#[%s] cannot mark %s; only a parameter of a function with no body", name, what)
	}
	switch fp.param.Transfer {
	case ir.TransferBorrow:
		fp.param.Transfer = t
		return nil
	case t:
		return fmt.Errorf("parameter %q is already marked %s", fp.param.Name, name)
	}
	return fmt.Errorf("parameter %q is marked both retains and moves; a native either keeps a pointer the caller still owns or takes the value", fp.param.Name)
}

// funcParamMarks are the marks a declared function's parameter may carry.
var funcParamMarks = map[markKey]bool{
	{"macro", "retains"}:      true,
	{"macro", "moves"}:        true,
	{"language/c", "context"}: true,
	{"language/c", "release"}: true,
	{"language/c", "type"}:    true,
	{"language/c", "static"}:  true,
	{"language/c", "outs"}:    true,
	{"language/c", "frees"}:   true,
}

// applyFuncParamMarks runs the marks written on a declared function's
// parameters.
func (c *checker) applyFuncParamMarks(f *ast.FuncDef, fn *ir.Func) {
	bodied := funcHasBody(f)
	// A bare component func has its receiver prepended.
	skip := len(fn.Params) - len(f.Params.Params)
	for i, p := range f.Params.Params {
		if len(p.MacroAttrs()) == 0 || skip < 0 {
			continue
		}
		marked, fp := p, funcParam{param: fn.Params[skip+i], bodied: bodied}
		c.afterMarks(func() {
			for _, attr := range marked.MacroAttrs() {
				c.applyMark(attr, marked, fp, funcParamMarks, "a parameter")
			}
		})
	}
}

// checkRetainsOutsideNode refuses an allocation handed to a `#[retains]`
// parameter where no component encloses the call. The native keeps the value
// as long as the node that made the call, and the node is what releases it;
// a free function, a test, a package var's initializer and the package's own
// body have none. A value some other holder owns may be handed over
// anywhere: it lives as long as that holder.
func (c *checker) checkRetainsOutsideNode() {
	var roots []any
	for _, fn := range c.pkg.Funcs {
		if !fn.OnComponent() {
			roots = append(roots, fn)
		}
	}
	for _, v := range c.pkg.Vars {
		if v.Init != nil {
			roots = append(roots, v.Init)
		}
	}
	roots = append(roots, c.pkg.Body)
	for _, root := range roots {
		_ = ir.Walk(root, func(n ir.Node) error {
			call, ok := n.(*ir.Call)
			if !ok || call.Func.In(c.pkg) == nil || call.AST == nil {
				return nil
			}
			for i, a := range call.Args {
				p := call.ParamFor(c.pkg, i)
				if p == nil || p.Transfer != ir.TransferRetains || !ir.Allocates(a.Value) {
					continue
				}
				c.error(call.AST.Pos, "parameter %s of %s retains the %s it is handed, which lives as long as the node that made the call, and no component encloses this one; call %s from a component's handler or function", p.Name, call.Func.In(c.pkg).Name, a.Value.ExprType(), call.Func.In(c.pkg).Name)
			}
			return nil
		})
	}
}

// checkOwnedDerived refuses a component's owned derived value that reads
// something no lifetime can be keyed on. Such a value is released and
// recomputed when what it reads changes, so each read is part of its key.
func (c *checker) checkOwnedDerived() {
	for _, comp := range c.pkg.Components {
		for _, fn := range comp.Funcs {
			if !ir.Owned(fn.Return) || !isDerived(fn) {
				continue
			}
			c.reportUnkeyableReads(fn)
		}
	}
}

// isDerived reports whether fn is a derived value: a function of no
// arguments, its component's receiver aside.
func isDerived(fn *ir.Func) bool {
	for _, p := range fn.Params {
		if !p.Receiver {
			return false
		}
	}
	return true
}

func (c *checker) reportUnkeyableReads(fn *ir.Func) {
	own := map[ir.Symbol]bool{}
	for _, p := range fn.Params {
		own[p] = true
	}
	reported := map[ir.Symbol]bool{}
	_ = ir.Walk(fn.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil {
				own[x.Sym] = true
			}
		case *ir.Lambda:
			for _, p := range x.Func.Params {
				own[p] = true
			}
		case *ir.Ident:
			if x.AST == nil || own[x.Sym.In(c.pkg)] || reported[x.Sym.In(c.pkg)] || !isStateRead(x.Sym.In(c.pkg)) {
				return nil
			}
			t := x.Sym.In(c.pkg).SymType()
			if ir.Keyable(t) {
				return nil
			}
			reported[x.Sym.In(c.pkg)] = true
			c.error(x.AST.Pos, "derived value %s is owned (%s), so it is released and recomputed when what it reads changes; it reads %s, a %s, which cannot key that: %s does not compare alike on every target",
				fn.Name, fn.Return, x.Name, t, ir.RebuildIncomparable(t))
		}
		return nil
	})
}

// isStateRead reports whether sym is something a derived value is recomputed
// on: a variable or a parameter (a prop is one), as opposed to a constant or a
// declaration called by name.
func isStateRead(sym ir.Symbol) bool {
	switch s := sym.(type) {
	case *ir.Var:
		return !s.IsConst
	case *ir.Param:
		return true
	}
	return false
}

// markCContext implements sngl:language/c's #[context]: the parameter is the
// `void *` a C function hands back to its callback, which the translator
// passes and no caller does. checkCCallbacks judges the function once its
// own marks say whether it is C's.
func markCContext(m *mark) error {
	return markCompilerPassed(m, "context", func(p *ir.Param) { p.CContext = true })
}

// markCRelease implements sngl:language/c's #[release]: the parameter takes the
// function C calls with the context once it is done with the callback,
// which the translator passes.
func markCRelease(m *mark) error {
	return markCompilerPassed(m, "release", func(p *ir.Param) { p.CRelease = true })
}

// markCStatic implements sngl:language/c's #[static]: the parameter is a callback
// C calls with no context, so its argument names a function of a package.
// checkCCallbacks judges the function and checkCStaticArgs each call.
//
// Its convention, where given, is written into the definition of the
// function C is handed, and is C's to judge: only an empty one is refused.
func markCStatic(m *mark) error {
	conv := m.args.String("convention")
	if m.args.Has("convention") && strings.TrimSpace(conv) == "" {
		return fmt.Errorf("#[c.static(convention=%q)] names no calling convention: leave it out for the platform's default, or name one as C writes it (`CALLBACK`)", conv)
	}
	return markCallbackParam(m, "static", func(p *ir.Param) { p.CStatic, p.CConvention = true, conv })
}

// markCOuts implements sngl:language/c's #[outs]: C reads the callback's result
// through the pointers it hands it after its arguments.
func markCOuts(m *mark) error {
	return markCallbackParam(m, "outs", func(p *ir.Param) { p.COuts = true })
}

// markCFrees implements sngl:language/c's #[frees]: the string a C function
// answers, or stores through its `ref[string]` parameter, is handed over,
// and the named C function frees it once the call has copied it.
// checkCFrees judges what it marks once the function's own marks say
// whether it is C's.
func markCFrees(m *mark) error {
	name := m.args.String("name")
	if name == "" {
		return fmt.Errorf("#[c.frees]: the C function freeing the string is required")
	}
	if !ir.IsCIdent(name) {
		return fmt.Errorf("#[c.frees(%q)] names no C function: it is the identifier of the one freeing the string", name)
	}
	switch d := m.sym.(type) {
	case *ir.Func:
		d.CFrees = name
	case funcParam:
		if d.bodied {
			return fmt.Errorf("#[c.frees] cannot mark a parameter of a function with a body; only a ref[string] parameter of a #[c.native] function")
		}
		d.param.CFrees = name
	default:
		return fmt.Errorf("#[c.frees] cannot mark %s; only a #[c.native] function answering a string, or its ref[string] parameter", ast.DeclFormName(m.decl))
	}
	return nil
}

func markCallbackParam(m *mark, name string, set func(*ir.Param)) error {
	fp, ok := m.sym.(funcParam)
	if !ok || fp.bodied || fp.param.Type == nil || fp.param.Type.Kind != ir.TypeFunc {
		what := "a parameter that is no func"
		switch {
		case !ok:
			what = ast.DeclFormName(m.decl)
		case fp.bodied:
			what = "a parameter of a function with a body"
		}
		return fmt.Errorf("#[c.%s] cannot mark %s; only a func parameter of a #[c.native] function", name, what)
	}
	set(fp.param)
	return nil
}

// markCType implements sngl:language/c's #[type]: the C function-pointer type a
// callback or a release parameter of a #[c.native] function is, or the
// pointer typedef a held parameter is.
func markCType(m *mark) error {
	fp, ok := m.sym.(funcParam)
	if !ok || fp.bodied {
		what := "a parameter of a function with a body"
		if !ok {
			what = ast.DeclFormName(m.decl)
		}
		return fmt.Errorf("#[c.type] cannot mark %s; only a parameter of a #[c.native] function", what)
	}
	name := m.args.String("name")
	t, err := ir.ParseCType(name)
	if err != nil {
		return err
	}
	if t.Ptr > 0 || t.Const {
		return fmt.Errorf("#[c.type(%q)] names a pointer; name the function-pointer typedef, as GLib's GCallback is one", name)
	}
	fp.param.CFuncType = t
	return nil
}

// markCompilerPassed marks a parameter of a bodyless function as one the
// translator passes. Its default is a placeholder that says so to the call
// checker.
func markCompilerPassed(m *mark, name string, set func(*ir.Param)) error {
	fp, ok := m.sym.(funcParam)
	if !ok || fp.bodied {
		what := "a parameter of a function with a body"
		if !ok {
			what = ast.DeclFormName(m.decl)
		}
		return fmt.Errorf("#[c.%s] cannot mark %s; only a parameter of a #[c.native] function", name, what)
	}
	if fp.param.CompilerPassed() {
		return fmt.Errorf("parameter %q is marked both #[c.context] and #[c.release]", fp.param.Name)
	}
	if fp.param.Default != nil {
		return fmt.Errorf("parameter %q is a callback's %s, which the compiler passes, so it takes no default", fp.param.Name, name)
	}
	set(fp.param)
	fp.param.Default = ir.ZeroExpr(fp.param.Type)
	return nil
}
