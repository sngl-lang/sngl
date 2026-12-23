package checker

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/imports"
	"duckfam.us/sngl/internal/opeval"
	"duckfam.us/sngl/ir"
)

// resolveType converts an AST TypeExpr to an IR *Type. A nil TypeExpr yields
// TypInvalid; callers that must not tolerate a missing annotation should use
// resolveTypeRequired instead.
func (c *checker) resolveType(te ast.TypeExpr) *ir.Type {
	if te == nil {
		return TypInvalid
	}
	switch t := te.(type) {
	case *ast.NamedType:
		return c.resolveNamedType(t)
	case *ast.FuncType:
		return c.resolveFuncType(t)
	case *ast.StructDef:
		return c.resolveAnonStruct(t)
	case *ast.EnumDef:
		return c.resolveAnonEnum(t)
	case *ast.UnitDef:
		return c.resolveAnonUnit(t)
	case *ast.ComponentType:
		// The grammar admits a component type wherever a type is written; what
		// it *means* is a slot, and only a component's parameter list has one.
		// registerComponentDecl reads a slot's type itself and never gets here.
		c.error(t.Pos, "a component type declares a slot, so only a parameter of a component may have one")
		return TypInvalid
	case *ast.VariadicType:
		c.error(t.Pos, "`...` bounds how many nodes a slot takes, so only a slot's type may carry one")
		return TypInvalid
	default:
		c.error(ast.Pos{}, "internal: unknown type expression %T", te)
		return TypInvalid
	}
}

// resolveTypeRequired resolves a TypeExpr and errors at pos if it is nil.
// Use this at sites where an explicit type annotation is mandatory.
func (c *checker) resolveTypeRequired(te ast.TypeExpr, pos ast.Pos, what string) *ir.Type {
	if te == nil {
		c.error(pos, "type annotation required for %s", what)
		return TypInvalid
	}
	return c.resolveType(te)
}

// namesType reports whether t is the type called name, ignoring any type
// arguments: the receiver of a `list[T]` method is a `list[T]`, and of a
// `Box[T]` method a `Box[T]`, whichever element types they carry.
func namesType(t *ir.Type, name string) bool {
	if t == nil || name == "" {
		return false
	}
	s := t.String()
	if i := strings.IndexByte(s, '['); i >= 0 {
		s = s[:i]
	}
	return s == name
}

// derefType is what a `ref[T]` refers to, and any other type itself.
func derefType(t *ir.Type) *ir.Type {
	if t != nil && t.Kind == ir.TypeRef && len(t.Elems) == 1 {
		return t.Elems[0]
	}
	return t
}

// constructBuiltinGeneric applies a generic built-in constructor (identified by
// its #[builtin] kind) to the type arguments of t. The construction logic stays
// in the compiler; only the name→kind binding lives in scope.
func (c *checker) constructBuiltinGeneric(id ir.BuiltinKind, sd *ir.StructDef, t *ast.NamedType) *ir.Type {
	switch id {
	case ir.BuiltinList:
		if len(t.TypeArgs) == 0 {
			c.error(t.Pos, "list requires a type argument, e.g. list[int]")
			return c.listOf(TypInvalid)
		}
		return c.listOf(c.resolveType(t.TypeArgs[0]))
	case ir.BuiltinOption:
		if len(t.TypeArgs) == 0 {
			c.error(t.Pos, "option requires a type argument, e.g. option[int]")
			return OptionOf(TypInvalid)
		}
		return OptionOf(c.resolveType(t.TypeArgs[0]))
	case ir.BuiltinMap:
		if len(t.TypeArgs) != 2 {
			c.error(t.Pos, "map requires exactly 2 type arguments (key, value), got %d", len(t.TypeArgs))
			return TypInvalid
		}
		k := c.resolveType(t.TypeArgs[0])
		v := c.resolveType(t.TypeArgs[1])
		if !isComparable(k) {
			c.error(t.Pos, "map key type %s is not comparable", k)
			return TypInvalid
		}
		return c.mapOf(k, v)
	case ir.BuiltinIter:
		if len(t.TypeArgs) != 1 {
			c.error(t.Pos, "iter requires exactly 1 type argument, got %d", len(t.TypeArgs))
			return TypInvalid
		}
		return IterOf(c.resolveType(t.TypeArgs[0]))
	case ir.BuiltinRef:
		if len(t.TypeArgs) == 0 {
			c.error(t.Pos, "ref requires a type argument, e.g. ref[int]")
			return ir.RefOf(TypInvalid)
		}
		return ir.RefOf(c.resolveType(t.TypeArgs[0]))
	case ir.BuiltinReadonly:
		// The checker's own: what it gives a loop variable bound by copy. The
		// argument is what the program meant, so it stands in after the error.
		c.error(t.Pos, "readonly[T] is the type of a loop variable bound by copy, and a program may not write it")
		if len(t.TypeArgs) == 1 {
			return c.resolveType(t.TypeArgs[0])
		}
		return TypInvalid
	}
	// The macro validates the id set, so an unhandled kind is a compiler bug.
	panic(fmt.Sprintf("sngl: builtin generic kind %v has no constructor", id))
}

func (c *checker) resolveNamedType(t *ast.NamedType) *ir.Type {
	// Qualified type: pkg.Type
	if t.Package != "" {
		return c.resolveQualifiedType(t)
	}

	// A scalar is its declaration in sngl:builtin, or its name in the
	// universe before that package is in scope; either stands for the type
	// its kind does. A program's own declaration of the name is found first
	// and shadows it, as any declaration does.
	if sym, ok := c.scope.Lookup(t.Name); ok {
		if typ, _, ok := scalarOf(sym); ok {
			if typ == ir.TypAny {
				if c.anyWritten != nil {
					*c.anyWritten = append(*c.anyWritten, t.Pos)
					return TypInvalid
				}
				c.error(t.Pos, anyNotAType)
				return TypInvalid
			}
			return typ
		}
	}

	// Generic built-in constructors resolve through scope: a #[builtin]-marked
	// StructDef (lib/types.sngl) carries the constructor id, and the compiler
	// applies the type arguments. Because this goes through the scope chain, a
	// user declaration of the same name shadows the built-in like any other.
	if sym, ok := c.lookupTypeName(t.Name); ok {
		if sd, ok := sym.(*ir.StructDef); ok && sd.Builtin.IsGeneric() {
			return c.constructBuiltinGeneric(sd.Builtin, sd, t)
		}
		if sd, ok := sym.(*ir.StructDef); ok && sd.Builtin.IsConstraint() {
			c.error(t.Pos, "`%s` is a constraint, not a type: only a type parameter's constraint names it", t.Name)
			return TypInvalid
		}
		if typ, ok := c.aliasType(t, sym); ok {
			return typ
		}
	}
	// `component` has no `<T>` decl to carry a marker; it is a bare kind.
	if t.Name == "component" {
		return &ir.Type{Kind: ir.TypeComponent}
	}

	if sym, ok := c.lookupTypeName(t.Name); ok {
		// The export rule is the one between packages: a bare name declared
		// in this one -- a library's own `_page` -- is its own to name.
		if !c.inLibSource() && !c.resolvedInPackage(t.Name) && c.rejectUnexported(t.Pos, sym) {
			return TypInvalid
		}
		// A value's name is not its type's: `var z y`, y a var, named int,
		// and `_ null` a field of null's own type, which no target writes.
		switch sym.(type) {
		case *ir.Var, *ir.Param, *ir.LoopVar, *ir.Func:
			c.error(t.Pos, "%s is a value, not a type", t.Name)
			return TypInvalid
		}
		if typ := sym.SymType(); typ != nil {
			if typ.Kind == ir.TypeStruct {
				if sd, ok := typ.Decl.In(c.pkg).(*ir.StructDef); ok && len(sd.TypeParams) > 0 {
					return c.applyStructTypeArgs(t.Pos, typ, sd, t.TypeArgs)
				}
			}
			if typ.Kind == ir.TypeComponent {
				if comp, ok := typ.Decl.In(c.pkg).(*ir.Component); ok && len(comp.TypeParams) > 0 {
					return c.dataRecord(c.applyComponentTypeArgs(t.Pos, typ, comp, t.TypeArgs))
				}
			}
			if typ.Kind == ir.TypeEnum {
				if ed, ok := typ.Decl.In(c.pkg).(*ir.EnumDef); ok && len(ed.TypeParams) > 0 {
					return c.applyEnumTypeArgs(t.Pos, typ, ed, t.TypeArgs)
				}
			}
			if len(t.TypeArgs) > 0 && c.refuseTypeArgs(t, sym) {
				return TypInvalid
			}
			return c.dataRecord(typ)
		}
	}

	c.error(t.Pos, "unknown type %q%s", t.Name, c.stdlibHintFor(t.Name, hintType))
	return TypInvalid
}

// applyComponentTypeArgs is a component type carrying the type arguments it
// was written with, `page[P]`: the instances whose call sites bound the
// declaration's parameters that way. An argument list stopping short fills
// from each parameter's default, as a struct type's does, so a bare `page` is
// `page[struct {}]` -- and one with no default has to be written.
func (c *checker) applyComponentTypeArgs(pos ast.Pos, base *ir.Type, comp *ir.Component, args []ast.TypeExpr) *ir.Type {
	if len(args) > len(comp.TypeParams) {
		c.error(pos, "%s takes %d type argument(s), got %d", comp.Name, len(comp.TypeParams), len(args))
		return base
	}
	elems := make([]*ir.Type, len(comp.TypeParams))
	for i, tp := range comp.TypeParams {
		switch {
		case i < len(args):
			elems[i] = c.resolveType(args[i])
		case tp.Default != nil:
			elems[i] = tp.Default
		default:
			c.error(pos, "component type %s requires a type argument for %s, which has no default", comp.Name, tp.Name)
			return base
		}
	}
	c.checkWrittenArgs(comp.TypeParams, elems, args)
	cp := *base
	cp.Elems = elems
	return &cp
}

// applyStructTypeArgs produces a concrete *ir.Type for a parameterized struct
// by substituting the supplied type arguments for the struct's type parameters.
// The result's Kind is TypeStruct; Elems holds the bound type arguments in
// declaration order (matching TypeParams on the StructDef).
func (c *checker) applyStructTypeArgs(pos ast.Pos, base *ir.Type, sd *ir.StructDef, args []ast.TypeExpr) *ir.Type {
	elems := make([]*ir.Type, 0, len(sd.TypeParams))
	for i := range sd.TypeParams {
		switch {
		case i < len(args):
			elems = append(elems, c.resolveType(args[i]))
		default:
			def := c.typeParamDefault(sd, i)
			if def == nil {
				c.error(pos, "type %s requires a type argument for %s, which has no default",
					sd.Name, sd.TypeParams[i].Name)
				// The unparameterized base rather than invalid, so downstream code
				// can still see the struct shape.
				return base
			}
			elems = append(elems, def)
		}
	}
	if len(args) > len(sd.TypeParams) {
		c.error(pos, "type %s takes %d type argument(s), got %d",
			sd.Name, len(sd.TypeParams), len(args))
		return base
	}
	params := make([]ir.TypeParam, len(sd.TypeParams))
	for i, tp := range sd.TypeParams {
		params[i] = tp
		params[i].Constraint = c.typeParamConstraint(sd, i)
	}
	c.checkWrittenArgs(params, elems, args)
	return &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(sd), Elems: elems}
}

// checkWrittenArgs holds each type argument a type was written with to its
// parameter's constraint, measured with every parameter bound -- the rest by
// their defaults -- and reports it where it is written. A default is checked
// where it is declared.
func (c *checker) checkWrittenArgs(params []ir.TypeParam, elems []*ir.Type, args []ast.TypeExpr) {
	bindings := make(map[string]*ir.Type, len(params))
	for i, tp := range params {
		bindings[tp.Name] = elems[i]
	}
	for i, a := range args {
		if i < len(params) {
			c.checkConstraint(*a.ExprPos(), params[i], elems[i], bindings)
		}
	}
}

func (c *checker) resolveQualifiedType(t *ast.NamedType) *ir.Type {
	pkg, name, args := t.Package, t.Name, t.TypeArgs
	sym, ok := c.scope.Lookup(pkg)
	if !ok {
		c.error(t.Pos, "unknown namespace %q", pkg)
		return TypInvalid
	}
	ns, ok := sym.(*ir.Namespace)
	if !ok {
		c.error(t.Pos, "%q is not a namespace", pkg)
		return TypInvalid
	}
	if ns.Pkg == nil {
		// An import that resolved to no package -- a check with no resolver
		// -- has no members, and the import is where that is the problem.
		return TypInvalid
	}
	if a := c.qualifiedAlias(t); a != nil {
		if c.rejectUnexported(t.Pos, a) {
			return TypInvalid
		}
		typ, _ := c.aliasType(t, a)
		return typ
	}
	if tsym, ok := ns.Pkg.Symbols.LookupMemberType(name); ok {
		if c.rejectUnexported(t.Pos, tsym) {
			return TypInvalid
		}
		typ := tsym.SymType()
		if typ != nil && typ.Kind == ir.TypeStruct {
			if sd, ok := typ.Decl.In(c.pkg).(*ir.StructDef); ok {
				// A #[builtin] generic is the built-in however it was reached.
				// Unqualified resolution dispatches on the kind a few lines up;
				// without the same dispatch here, `go.chan[T]` would come back an
				// ordinary generic struct that shared a declaration with the
				// built-in but not a type, and fail to unify with itself. list,
				// map and option are ambient, and importing sngl:builtin
				// explicitly is an error, so a generic built-in reached
				// qualified is one a target package declares.
				if sd.Builtin.IsGeneric() {
					return c.constructBuiltinGeneric(sd.Builtin, sd, t)
				}
				if len(sd.TypeParams) > 0 {
					return c.applyStructTypeArgs(t.Pos, typ, sd, args)
				}
			}
		}
		if typ != nil && typ.Kind == ir.TypeEnum {
			if ed, ok := typ.Decl.In(c.pkg).(*ir.EnumDef); ok && len(ed.TypeParams) > 0 {
				return c.applyEnumTypeArgs(t.Pos, typ, ed, args)
			}
		}
		if len(args) > 0 {
			c.error(t.Pos, "type %q in namespace %q takes no type arguments", name, pkg)
		}
		return typ
	}
	// A component names a type two ways: a family, in a return position or a
	// slot saying which family, and any other component as the type of a
	// handle to one of its instances -- `nav.page` for a page's value, as the
	// bare `page` names it inside its own package.
	if sym, ok := ns.Pkg.Symbols.LookupMember(name); ok {
		if f, ok := sym.(*ir.Component); ok {
			if c.rejectUnexported(t.Pos, sym) {
				return TypInvalid
			}
			if len(f.TypeParams) > 0 {
				return c.applyComponentTypeArgs(t.Pos, f.SymType(), f, args)
			}
			return c.dataRecord(f.SymType())
		}
	}
	c.error(t.Pos, "unknown type %q in namespace %q", name, pkg)
	return TypInvalid
}

func (c *checker) resolveFuncType(t *ast.FuncType) *ir.Type {
	params := make([]*ir.Param, len(t.Params))
	for i, p := range t.Params {
		typ := c.resolveTypeRequired(p.Type, ast.Pos{}, "function-type parameter")
		// A static callback's C function takes each as the alias spells
		// it, which the type alone no longer says.
		params[i] = &ir.Param{Name: p.Name, Type: typ, CAlias: c.cAliasOf(p.Type, typ)}
	}
	var ret *ir.Type
	var retAlias *ir.Alias
	if t.Return != nil {
		ret = c.resolveType(t.Return)
		retAlias = c.cAliasOf(t.Return, ret)
	}
	return &ir.Type{
		Kind: ir.TypeFunc,
		Sig: &ir.FuncSig{
			Params:       params,
			Return:       ret,
			ReturnCAlias: retAlias,
		},
	}
}

// resolveAnonStruct types a written `struct { … }` through the same interning
// a literal uses, so the two positions name one declaration. A generic one is
// left alone: a type parameter has no canonical spelling until it is bound.
func (c *checker) resolveAnonStruct(s *ast.StructDef) *ir.Type {
	sd := c.buildStructDef(s)
	if len(sd.TypeParams) > 0 {
		return sd.SymType()
	}
	return c.anonStructType(sd.Fields)
}

func (c *checker) resolveAnonEnum(e *ast.EnumDef) *ir.Type {
	ed := c.buildEnumDef(e)
	if len(e.TypeParams) > 0 {
		c.error(e.Pos, "an enum written in place takes no type parameters: declare it with a name")
		ed.TypeParams = nil
	}
	c.resolveEnumBody(ed)
	return ed.SymType()
}

func (c *checker) resolveAnonUnit(u *ast.UnitDef) *ir.Type {
	t := c.tables()
	if ud, ok := t.anonUnits[u]; ok {
		return ud.SymType()
	}
	ud := c.buildUnitDef(u)
	ud.Anon = true
	ud.Name = t.anonName(c.declPkg(), ir.AnonUnitBaseName(c.libPkgName+c.cfg.PkgPath, ud))
	if t.anonUnits == nil {
		t.anonUnits = map[*ast.UnitDef]*ir.UnitDef{}
	}
	t.anonUnits[u] = ud
	return ud.SymType()
}

func (c *checker) buildStructDef(s *ast.StructDef) *ir.StructDef {
	defer pushTypeParams(c, s.TypeParams)()
	return &ir.StructDef{
		AST:        s,
		Name:       s.Name,
		Pkg:        c.declPkg(),
		TypeParams: c.resolveTypeParams(s.TypeParams),
		Fields:     c.resolveStructFields(s),
	}
}

// typeParamDefault is the default for a struct's i-th type parameter, or nil.
// A struct shell exists before its defaults are resolved, and a use site can
// come first, so the written form is resolved on demand when it does.
func (c *checker) typeParamDefault(sd *ir.StructDef, i int) *ir.Type {
	if i < len(sd.TypeParams) && sd.TypeParams[i].Default != nil {
		return sd.TypeParams[i].Default
	}
	if sd.AST == nil || i >= len(sd.AST.TypeParams) || sd.AST.TypeParams[i].Default == nil {
		return nil
	}
	// `struct t[T = t]`: a bare t is t bound by its defaults, so resolving
	// the default asks for the default again, and the type never ends.
	p := &sd.AST.TypeParams[i]
	if c.defaultsResolving[p] {
		c.error(*p.Default.ExprPos(), "the default of %s in %s is defined in terms of itself", p.Name, sd.Name)
		return TypInvalid
	}
	if c.defaultsResolving == nil {
		c.defaultsResolving = map[*ast.TypeParam]bool{}
	}
	c.defaultsResolving[p] = true
	defer delete(c.defaultsResolving, p)
	return c.resolveType(p.Default)
}

// typeParamConstraint is the constraint on a struct's i-th type parameter.
// A struct shell exists before its constraints are resolved, as before its
// defaults, so a use site that comes first resolves the written one quietly:
// the declaration reports it.
func (c *checker) typeParamConstraint(sd *ir.StructDef, i int) *ir.Type {
	if i < len(sd.TypeParams) && sd.TypeParams[i].Constraint != nil {
		return sd.TypeParams[i].Constraint
	}
	if sd.AST == nil || i >= len(sd.AST.TypeParams) || sd.AST.TypeParams[i].Constraint == nil {
		return nil
	}
	var t *ir.Type
	c.quietly(func() {
		defer pushTypeParams(c, sd.AST.TypeParams)()
		p := sd.AST.TypeParams[i]
		t = c.resolveConstraint(p.Constraint, c.typeParamSym(p.Name, p.Pos).SymType())
	})
	return t
}

// inheritReceiverConstraints gives a method's receiver parameters the
// constraints of the declaration they restate, `func Holder[T].label()` or
// `func stack[M].current()`: in the body a T is what the declaration says it
// is. A constraint the list writes, `func list[T ordered].sort()`, narrows
// one that says nothing: the method is the receiver's only where its T
// satisfies it, and resolveTypeParams gives it.
// It runs before the signature is resolved, which may hand a T on to the
// declaration's own type, `_page[M]`.
func (c *checker) inheritReceiverConstraints(recv *ir.Type, written []ast.TypeParam) {
	if recv == nil || len(written) == 0 {
		return
	}
	var constraint func(i int) *ir.Type
	var declared []ir.TypeParam
	switch d := recv.Decl.In(c.pkg).(type) {
	case *ir.StructDef:
		declared = d.TypeParams
		constraint = func(i int) *ir.Type { return c.typeParamConstraint(d, i) }
	case *ir.Component:
		declared = d.TypeParams
		constraint = func(i int) *ir.Type { return d.TypeParams[i].Constraint }
	default:
		return
	}
	if len(declared) != len(written) {
		return
	}
	// A constraint naming the declaration's parameters names the receiver's
	// here, which may be spelled differently: `func Pair[X, Y].left()`.
	renamed := make(map[string]*ir.Type, len(written))
	for i, p := range written {
		renamed[declared[i].Name] = c.typeParamSym(p.Name, p.Pos).SymType()
	}
	for i, p := range written {
		con := constraint(i).Substitute(renamed)
		sym := c.typeParamSym(p.Name, p.Pos)
		if p.Constraint != nil {
			// A constraint written narrows one that says nothing, and
			// resolveTypeParams gives it; narrowing one that says something
			// would ask for both, which no constraint spells. `any`, or the
			// declaration's own, leaves the parameter as it is: a list
			// narrowing one parameter writes one for each.
			if con == nil || con.Kind == ir.TypeAny {
				continue
			}
			if !writesAny(p.Constraint) && !c.resolveConstraint(p.Constraint, sym.SymType()).Equal(con) {
				c.error(p.Pos, "%s's %s is already constrained by its declaration, to %s; a method narrows only a parameter constrained to any", recv.Decl.In(c.pkg).SymName(), p.Name, con)
				continue
			}
			sym.Constraint = con
			continue
		}
		if con != nil && sym.Constraint == nil {
			sym.Constraint = con
		}
	}
}

// writesAny reports whether a constraint is written `any`.
func writesAny(t ast.TypeExpr) bool {
	n, ok := t.(*ast.NamedType)
	return ok && n.Name == "any" && n.Package == "" && len(n.TypeArgs) == 0
}

// typeParamShells records the names before any other declaration exists. A
// default may name a type declared further down the file, so it is left to
// resolveStructBody the way a field is.
func typeParamShells(ps []ast.TypeParam) []ir.TypeParam {
	if len(ps) == 0 {
		return nil
	}
	out := make([]ir.TypeParam, len(ps))
	for i, p := range ps {
		out[i] = ir.TypeParam{Pos: p.Pos, Name: p.Name}
	}
	return out
}

// resolveTypeParams resolves each parameter's constraint and its written
// default, if it has one. A receiver's list restates names and carries no
// constraint; every other list carries one per parameter, which the grammar
// requires.
func (c *checker) resolveTypeParams(ps []ast.TypeParam) []ir.TypeParam {
	if len(ps) == 0 {
		return nil
	}
	out := make([]ir.TypeParam, len(ps))
	for i, p := range ps {
		out[i] = ir.TypeParam{Pos: p.Pos, Name: p.Name}
		if p.Constraint != nil {
			sym := c.typeParamSym(p.Name, p.Pos)
			out[i].Constraint = c.resolveConstraint(p.Constraint, sym.SymType())
			if sym.Constraint == nil {
				sym.Constraint = out[i].Constraint
			}
		}
		if p.Default != nil {
			out[i].Default = c.resolveType(p.Default)
		}
	}
	// A default is a binding like any other, and is held to the constraint
	// written beside it. What that constraint names of the list is bound from
	// the default's own fields, since nothing else is bound where a
	// declaration is checked.
	for i, p := range ps {
		if p.Default != nil {
			bindings := map[string]*ir.Type{p.Name: out[i].Default}
			inferFromConstraints(out, bindings)
			c.checkConstraint(*p.Default.ExprPos(), out[i], out[i].Default, bindings)
		}
	}
	return out
}

// resolveStructFields resolves a struct's field types. Split out from
// buildStructDef so the top-level pass1 path can register a field-less shell
// first (making the name visible for forward/mutually-recursive references)
// and resolve fields in a second sub-pass once every type shell exists.
func (c *checker) resolveStructFields(s *ast.StructDef) []*ir.StructField {
	var fields []*ir.StructField
	seen := make(map[string]struct{})
	for _, f := range s.Fields() {
		// A field's marks apply to the declaration, which may bind several
		// names; the mark refuses that itself, so applying to the first is
		// enough to reach the one it allows.
		var first *ir.StructField
		fieldLabel := "struct field"
		if len(f.Names) > 0 {
			fieldLabel = "struct field " + strconv.Quote(f.Names[0])
		}
		var typ *ir.Type
		anyAt := c.holdAny(f, func() { typ = c.resolveTypeRequired(f.Type, f.Pos, fieldLabel) })
		for _, name := range f.Names {
			if _, dup := seen[name]; dup {
				c.error(f.Pos, "duplicate struct field %q", name)
			}
			seen[name] = struct{}{}
			var def ir.Expr
			if f.Default != nil {
				// Placeholder; actual default checked later when scope is ready.
				def = &ir.Literal{Type: typ}
			}
			fld := &ir.StructField{Name: name, Type: typ, Default: def, DefaultWritten: f.Default != nil, CAlias: c.cAliasOf(f.Type, typ)}
			if first == nil {
				first = fld
			}
			fields = append(fields, fld)
		}
		c.applyMarks(f, first)
		if first != nil {
			c.refuseAnyUnlessUnusable(anyAt, &first.Foreign)
		}
	}
	return fields
}

func (c *checker) buildEnumDef(e *ast.EnumDef) *ir.EnumDef {
	astMembers := e.Members()
	members := make([]*ir.EnumMember, len(astMembers))
	for i, m := range astMembers {
		var val ir.Expr
		if m.Value != nil {
			// The host value a member records: a literal is that literal,
			// which a target reads (sngl:language/c's Optimization names its
			// flags so); anything else is a placeholder, since the scope it
			// would resolve in is not ready.
			val = &ir.Literal{Type: TypInvalid}
			if t := literalConstType(m.Value); t != nil {
				lit := m.Value.(*ast.LiteralExpr)
				v := lit.Raw
				if s, ok := lit.StringValue(); ok {
					v = s
				}
				val = &ir.Literal{Type: t, Value: v}
			}
		}
		members[i] = &ir.EnumMember{
			Name:  m.Name,
			Value: val,
		}
		c.applyMarks(m, members[i])
	}
	ed := &ir.EnumDef{
		AST:        e,
		Name:       e.Name,
		Pkg:        c.declPkg(),
		TypeParams: typeParamShells(e.TypeParams),
		Members:    members,
	}
	ed.Format = ir.NewDefaultFormat(ed.SymType(), ed.Pkg)
	return ed
}

// resolveEnumBody resolves what each member carries, which may name any
// type the package declares -- so a top-level enum's body waits for every
// type's shell, as a struct's fields do -- and the enum's own type
// parameters.
func (c *checker) resolveEnumBody(ed *ir.EnumDef) {
	defer pushTypeParams(c, ed.AST.TypeParams)()
	ed.TypeParams = c.resolveTypeParams(ed.AST.TypeParams)
	shared := 0
	for i, m := range ed.AST.Members() {
		if m.Payload == nil {
			continue
		}
		if m.SharesPayload {
			shared++
			continue
		}
		payload := c.resolveType(m.Payload)
		for ; shared > 0; shared-- {
			ed.Members[i-shared].Payload = payload
		}
		ed.Members[i].Payload = payload
		if m.Value != nil {
			c.error(m.Pos, "member %s carries a payload, so it takes no value", m.Name)
			ed.Members[i].Value = nil
		}
	}
}

// reportZeroIsItself refuses a struct or enum whose zero would hold another
// of it, once every declaration its zero reaches has its body.
func (c *checker) reportZeroIsItself(decl ir.Symbol) {
	via, ok := ir.ZeroIsItself(decl)
	if !ok {
		return
	}
	switch d := decl.(type) {
	case *ir.StructDef:
		c.error(d.AST.Pos, "struct %s has no zero value: its field %s would hold another %s, so make that field an option or a list", d.Name, via, d.Name)
	case *ir.EnumDef:
		c.error(d.AST.Pos, "enum %s has no zero value: the zero of its first member %s would hold another %s, so put a member that holds none first", d.Name, via, d.Name)
	}
}

// applyEnumTypeArgs is a generic enum's type at the arguments it was written
// with, `Result[int]`: Elems holds them in declaration order, as a struct
// type's do.
func (c *checker) applyEnumTypeArgs(pos ast.Pos, base *ir.Type, ed *ir.EnumDef, args []ast.TypeExpr) *ir.Type {
	if len(args) != len(ed.TypeParams) {
		c.error(pos, "type %s takes %d type argument(s), got %d", ed.Name, len(ed.TypeParams), len(args))
		return base
	}
	elems := make([]*ir.Type, len(args))
	for i, a := range args {
		elems[i] = c.resolveType(a)
	}
	c.checkWrittenArgs(ed.TypeParams, elems, args)
	return &ir.Type{Kind: ir.TypeEnum, Decl: ir.SymRef(ed), Elems: elems}
}

// buildUnitDef builds an IR UnitDef from an AST UnitDef,
// resolving suffix conversion factors.
func (c *checker) buildUnitDef(u *ast.UnitDef) *ir.UnitDef {
	astSuffixes := u.Suffixes()
	if u.Alias == nil && !slices.ContainsFunc(astSuffixes, func(s *ast.UnitSuffix) bool { return s.Factor == nil }) {
		name := "unit " + u.Name
		if u.Name == "" {
			name = "a unit written in place"
		}
		c.error(u.Pos, "%s declares no base: a value of a unit is a magnitude per base, so it has none", name)
	}
	suffixes := make([]*ir.UnitSuffix, len(astSuffixes))
	// Stash factor lookups for suffixes defined earlier in this same unit so
	// expressions like `s = 1000ms` resolve against `ms` before registration.
	localFactors := map[string]float64{}
	localBaseNames := map[string]string{}
	baseTypes := map[string]*ir.Type{}
	for i, s := range astSuffixes {
		us := &ir.UnitSuffix{
			Name:     s.Name,
			Factor:   1.0,
			BaseName: s.Name,
		}
		if s.Factor != nil {
			us.Factor = c.evalUnitFactorWithLocals(s.Factor, localFactors)
			if base, ok := unitFactorBaseName(s.Factor, localBaseNames); ok {
				us.BaseName = base
			}
			us.Type = baseTypes[us.BaseName]
			if s.Type != nil {
				c.error(s.Pos, "suffix %s counts in what its base does, so it takes no type", s.Name)
			} else if us.Integer() {
				c.wholeUnitFactor(s, us, localFactors)
			}
		} else if s.Type != nil {
			us.Type = c.unitBaseType(s)
			baseTypes[s.Name] = us.Type
		}
		localFactors[s.Name] = us.Factor
		localBaseNames[s.Name] = us.BaseName
		suffixes[i] = us
	}
	ud := &ir.UnitDef{
		AST:      u,
		Name:     u.Name,
		Pkg:      c.declPkg(),
		Suffixes: suffixes,
	}
	// The member table, built here so it exists wherever a UnitDef does --
	// registration is the only place that knows the suffixes have been
	// resolved, and a lookup that had to derive it would be a second answer.
	ud.Fields = ir.UnitFields(ud)
	ud.Format = ir.NewDefaultFormat(ud.SymType(), ud.Pkg)
	return ud
}

// unitBaseType is the number type s, a base, names, or nil for float.
func (c *checker) unitBaseType(s *ast.UnitSuffix) *ir.Type {
	t := c.resolveType(s.Type)
	switch {
	case t.IsNumeric() && !t.Equal(TypFloat):
		return t
	case t.Kind != ir.TypeInvalid && !t.IsNumeric():
		c.error(s.Pos, "base %s counts in a number type, not %s", s.Name, t)
	}
	return nil
}

// wholeUnitFactor settles us, a suffix of an int base, on a whole number of
// it, so a whole number of us is one too.
func (c *checker) wholeUnitFactor(s *ast.UnitSuffix, us *ir.UnitSuffix, local map[string]float64) {
	num, factor := strconv.FormatFloat(us.Factor, 'f', -1, 64), 1.0
	if ul, ok := s.Factor.(*ast.UnitLiteral); ok {
		if f, ok := local[ul.Suffix]; ok {
			num, factor = strings.TrimSuffix(ul.Raw, ul.Suffix), f
		}
	}
	count, err := ir.UnitCount(num, factor, us.Type)
	n, _ := opeval.ConvertFloat(count, 64)
	exact, _ := opeval.ConvertInt(n, us.Type.Bits, us.Type.Unsigned)
	us.Factor = 1
	switch {
	case err == ir.ErrUnitNotWhole || err == nil && n.(float64) < 1:
		c.error(s.Pos, "1%s is not a whole number of %s, which counts in %s", s.Name, us.BaseName, us.Type)
	case err != nil:
		c.error(s.Pos, "1%s is more %s than %s", s.Name, us.BaseName, countLimit(us.Type))
	case exact != count:
		c.error(s.Pos, "1%s is a number of %s past 2^53 that a float does not hold exactly", s.Name, us.BaseName)
	default:
		us.Factor = n.(float64)
	}
}

// countLimit is what a count that does not fit t is more than.
func countLimit(t *ir.Type) string {
	if t.Equal(TypInt) {
		return "an int holds on every target"
	}
	return t.String() + " holds"
}

// unitFactorBaseName walks a suffix's factor expression to find which base
// suffix it ultimately reduces to. For `rem = 16em` where em is a base,
// returns ("em", true). For `m = 60s` where s = 1000ms and ms is the base,
// recurses through localBaseNames["s"] = "ms" and returns ("ms", true).
// Returns ("", false) when no source unit literal is found.
func unitFactorBaseName(e ast.Expr, localBaseNames map[string]string) (string, bool) {
	switch n := e.(type) {
	case *ast.UnitLiteral:
		if base, ok := localBaseNames[n.Suffix]; ok {
			return base, true
		}
		return n.Suffix, true
	case *ast.BinaryExpr:
		if base, ok := unitFactorBaseName(n.Left, localBaseNames); ok {
			return base, true
		}
		return unitFactorBaseName(n.Right, localBaseNames)
	case *ast.UnaryExpr:
		return unitFactorBaseName(n.Operand, localBaseNames)
	case *ast.ParenExpr:
		return unitFactorBaseName(n.Inner, localBaseNames)
	}
	return "", false
}

func (c *checker) evalUnitFactorWithLocals(e ast.Expr, local map[string]float64) float64 {
	if ul, ok := e.(*ast.UnitLiteral); ok {
		raw := strings.TrimSuffix(ul.Raw, ul.Suffix)
		raw = strings.ReplaceAll(raw, "_", "")
		num, _ := strconv.ParseFloat(raw, 64)
		if f, ok := local[ul.Suffix]; ok {
			return num * f
		}
		return num
	}
	return c.evalUnitFactor(e)
}

// evalUnitFactor evaluates a unit suffix factor expression to a float64.
// Handles simple numeric literals and unit literals with known suffixes.
func (c *checker) evalUnitFactor(e ast.Expr) float64 {
	switch x := e.(type) {
	case *ast.LiteralExpr:
		switch x.Kind {
		case ast.LiteralInt:
			v, _ := strconv.ParseFloat(x.Raw, 64)
			return v
		case ast.LiteralFloat:
			v, _ := strconv.ParseFloat(x.Raw, 64)
			return v
		}
	case *ast.UnitLiteral:
		raw := strings.TrimSuffix(x.Raw, x.Suffix)
		raw = strings.ReplaceAll(raw, "_", "")
		num, _ := strconv.ParseFloat(raw, 64)
		// Only this declaration's own suffixes, which the caller supplies as
		// `local`: a factor written in one unit cannot be denominated in
		// another's.
		return num
	case *ast.BinaryExpr:
		left := c.evalUnitFactor(x.Left)
		right := c.evalUnitFactor(x.Right)
		switch x.Op {
		case ast.BinMul:
			return left * right
		case ast.BinDiv:
			if right != 0 {
				return left / right
			}
		case ast.BinAdd:
			return left + right
		case ast.BinSub:
			return left - right
		}
	}
	return 1.0
}

// ParseScheme extracts the scheme and URI from an import path.
// Returns ("go", "pkg/path") for "go:pkg/path", or ("", path) for directory imports.
func ParseScheme(path string) (scheme, uri string) {
	return imports.ParseScheme(path)
}

// NamespaceFromPath derives a namespace alias from an import path.
// Uses the last path segment: "widgets/counter" → "counter".
func NamespaceFromPath(path string) string {
	return imports.NamespaceFromPath(path)
}

// buildLambdaParams mirrors buildParams but accepts a contextual signature so
// unannotated lambda params can adopt the expected parameter types. With no
// context available, an unannotated lambda param keeps TypInvalid — lambdas are
// often handed to dynamically-dispatched callers (e.g. the testrunner's
// `t.test("...", func(t, c) { ... })`) where the surrounding method is
// resolved at runtime rather than through a typed stdlib signature.
func (c *checker) buildLambdaParams(pl ast.ParamList, expected *ir.FuncSig) []*ir.Param {
	params := make([]*ir.Param, len(pl.Params))
	for i, p := range pl.Params {
		var typ *ir.Type
		switch {
		case p.Type != nil:
			typ = c.resolveType(p.Type)
		case expected != nil && i < len(expected.Params):
			typ = expected.Params[i].Type
		default:
			c.error(p.Pos, "lambda parameter %q needs a type: nothing it is handed to says what it takes", p.Name)
			typ = TypInvalid
		}
		var def ir.Expr
		if p.Default != nil {
			def = &ir.Literal{Type: typ}
		}
		params[i] = &ir.Param{
			Name:    p.Name,
			Type:    typ,
			Default: def,
		}
	}
	return params
}

func (c *checker) buildParams(pl ast.ParamList) []*ir.Param {
	params := make([]*ir.Param, len(pl.Params))
	seen := make(map[string]struct{}, len(pl.Params))
	for i, p := range pl.Params {
		if _, dup := seen[p.Name]; dup {
			c.error(p.Pos, "duplicate parameter %q", p.Name)
		}
		seen[p.Name] = struct{}{}
		// `...T` on a function's parameter collects the arguments past the
		// others. A slot is the other thing `...` bounds, and a component's
		// parameters never reach here.
		variadic := false
		var typ *ir.Type
		if vt, ok := p.Type.(*ast.VariadicType); ok {
			if i != len(pl.Params)-1 {
				c.error(vt.Pos, "`...` collects the arguments past the others, so only the last parameter may carry one")
			}
			if p.Default != nil {
				c.error(vt.Pos, "parameter %q collects the arguments past the others, so it has no default: given none it is the empty list", p.Name)
			}
			variadic = true
			typ = c.listOf(c.resolveTypeRequired(vt.Elem, p.Pos, "parameter "+strconv.Quote(p.Name)))
		} else {
			typ = c.resolveTypeRequired(p.Type, p.Pos, "parameter "+strconv.Quote(p.Name))
		}
		var def ir.Expr
		if p.Default != nil {
			// Use a placeholder to signal "has default" for arity checks.
			// The actual default is checked later when the scope is ready.
			def = &ir.Literal{Type: typ}
		}
		params[i] = &ir.Param{
			Name:     p.Name,
			Type:     typ,
			Default:  def,
			Const:    p.Const,
			Variadic: variadic,
			Doc:      p.Doc(),
		}
		if !variadic {
			params[i].CAlias = c.cAliasOf(p.Type, typ)
		}
	}
	return params
}

// cAliasOf is the `#[c.native]` alias te was written as, itself or as the
// element of an option, which typ is te resolved: the alias is expanded
// there, and a C function's argument crosses as the C type it spells. Nil
// for any other type. The mark may not have run yet, so an alias written
// with any mark is the one recorded; an alias takes no other.
func (c *checker) cAliasOf(te ast.TypeExpr, typ *ir.Type) *ir.Alias {
	nt, ok := te.(*ast.NamedType)
	if !ok {
		return nil
	}
	if typ != nil && (typ.Kind == ir.TypeOption || typ.Kind == ir.TypeRef) && len(nt.TypeArgs) == 1 {
		if elem, ok := nt.TypeArgs[0].(*ast.NamedType); ok {
			if a := c.namedCAlias(elem); a != nil {
				return a
			}
		}
	}
	return c.namedCAlias(nt)
}

// namedCAlias is the alias nt names where a mark says it crosses to C
// otherwise than as what it names, or nil. One taking type arguments is
// sngl:language/c's `held`, the one alias a mark leaves generic (Alias.IsCHeld).
func (c *checker) namedCAlias(nt *ast.NamedType) *ir.Alias {
	var a *ir.Alias
	if nt.Package != "" {
		a = c.qualifiedAlias(nt)
	} else if sym, found := c.scope.Lookup(nt.Name); found {
		a, _ = sym.(*ir.Alias)
	}
	if a == nil {
		return nil
	}
	if marked, ok := a.Decl.(ast.Attributed); a.C == nil && a.Builtin == ir.BuiltinNone && (!ok || len(marked.MacroAttrs()) == 0) {
		return nil
	}
	if len(nt.TypeArgs) > 0 && len(a.WrittenParams) == 0 {
		return nil
	}
	return a
}

// funcHasBody reports whether a declaration was written with a body, either
// form.
func funcHasBody(f *ast.FuncDef) bool {
	return f.Body != nil || f.Block.IsDefined()
}

func (c *checker) buildFunc(f *ast.FuncDef) *ir.Func {
	typeName, methodName, isMethod := ast.SplitMethodName(f.Name)

	// Set type params so T resolves during param/return type resolution.
	// Include both method-level TypeParams and receiver-level RecvTypeParams so
	// that e.g. `func list[T].filter(f func(T) bool) list[T]` resolves T correctly.
	// Receiver parameters come first so the receiver type `list[T]` resolves.
	if isMethod {
		c.inheritReceiverConstraints(c.receiverType(typeName), f.RecvTypeParams)
	}
	popTypeParams := pushTypeParams(c, f.RecvTypeParams, f.TypeParams)
	// nil ReturnType means void (block body) or pending-inference (expression body);
	// leave Return nil here so checkFuncBody can infer from a `=>` body.
	var ret *ir.Type
	if f.ReturnType != nil {
		ret = c.resolveType(f.ReturnType)
	}
	fn := &ir.Func{
		AST:            f,
		Name:           f.Name,
		Pkg:            c.declPkg(),
		TypeParams:     c.resolveTypeParams(f.TypeParams),
		RecvTypeParams: c.resolveTypeParams(f.RecvTypeParams),
		Params:         c.buildParams(f.Params),
		Return:         ret,
		IsTest:         f.IsTest(),
		Const:          f.Const,
	}
	if f.ReturnType != nil {
		fn.ReturnCAlias = c.cAliasOf(f.ReturnType, ret)
	}
	for i, p := range f.RecvTypeParams {
		fn.RecvTypeParams[i].Constraint = c.typeParamSym(p.Name, p.Pos).Constraint
	}
	// A bodyless `const func` is trusted: it is a host's identifier, an
	// intrinsic or an import, and nothing in the program says what the host
	// does, so the declaration is the whole of what is known. A bodied one is
	// held to its body by checkConstFuncs.
	if f.Const && !funcHasBody(f) {
		fn.Purity = ir.PurityPure
	}
	c.applyFuncParamMarks(f, fn)
	popTypeParams()
	if isMethod {
		fn.Receiver = c.receiverType(typeName)
		fn.Name = methodName
		// The receiver convention: a method's first param is the receiver when
		// its type is the type the method is attached to, or a `ref` to it,
		// whatever it is called -- written out, or prepended synthetically
		// for a method written in a type's body or a bare component func. It
		// is what lets `func int.ident(n int)` be reached as `1.ident()` and
		// as `int.ident(1)`, and `func Counter.bump(c ref[Counter])` write the
		// counter it is called on; a first parameter named `this` of another
		// type is an ordinary parameter of a static method. Mark it
		// structurally here, the one place that owns the convention, so
		// codegen/interp/lowering find the receiver by Param.Receiver rather
		// than re-matching a name.
		if len(fn.Params) > 0 && namesType(derefType(fn.Params[0].Type), typeName) {
			fn.Params[0].Receiver = true
		}
	}
	return fn
}

// isComparable reports whether values of t can be used as map keys.
// Primitives and structs of comparable fields qualify; lists, maps,
// and functions do not.
func isComparable(t *ir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeBool, ir.TypeInt, ir.TypeFloat, ir.TypeString:
		return true
	case ir.TypeStruct:
		// Conservative: accept any named struct as comparable. Refine
		// in a follow-up if we want to actually check field types. This
		// also covers the string-representable structs (color/date/time/
		// datetime).
		return t.Decl.Raw != nil
	case ir.TypeEnum, ir.TypeUnit:
		return true
	case ir.TypeTypeParam:
		// An unbound type parameter is not judgeable here; whether the key is
		// comparable is decided where the parameter is bound to a concrete
		// type. Rejecting it would make `map[K, V]` undeclarable as a
		// parameter, which the map intrinsics need.
		return true
	}
	return false
}

// resolveSlotContent reads a slot's declared type as what each supplied node
// must be, plus how many are accepted. Bare `T` takes any number; the two
// wrappers narrow it, and neither is a type the slot content ever has — they
// say a count, so they are read here rather than constructed as types.
func (c *checker) resolveSlotContent(t ast.TypeExpr) (*ir.Type, ir.SlotCard) {
	c.familyPosition++
	defer func() { c.familyPosition-- }()
	nt, ok := t.(*ast.NamedType)
	if !ok {
		return c.resolveType(t), ir.SlotAny
	}
	if card, elem := c.slotWrapper(nt); card != ir.SlotAny {
		return c.requireFamily(nt.Pos, elem), card
	}
	return c.requireFamily(nt.Pos, c.resolveType(t)), ir.SlotAny
}

// requireFamily holds a slot's content to naming a tree. What lands in a slot is
// components, so a value type there says nothing a caller could satisfy.
func (c *checker) requireFamily(pos ast.Pos, t *ir.Type) *ir.Type {
	if t == nil || t.Kind == ir.TypeInvalid {
		return t
	}
	if ir.TypeFamily(c.pkg, t) != nil {
		return t
	}
	// A type parameter is a tree the call site names: the wrapper that returns
	// one accepts whatever family it was handed. Which parameter, and that the
	// component declares it, is finishTreeMarks' question.
	if t.Kind == ir.TypeTypeParam {
		return t
	}
	c.error(pos, "a slot accepts a family, and %s is not one", t)
	return nil
}

// slotWrapper reports the count a wrapper names, and the type it wraps. The
// wrappers are recognized by their #[builtin] kind so a user declaration of
// either name shadows them like any other built-in.
func (c *checker) slotWrapper(nt *ast.NamedType) (ir.SlotCard, *ir.Type) {
	name := nt.Name
	var sym ir.Symbol
	if nt.Package != "" {
		name = nt.Package + "." + nt.Name
		nsSym, ok := c.scope.Lookup(nt.Package)
		if !ok {
			return ir.SlotAny, nil
		}
		ns, ok := nsSym.(*ir.Namespace)
		if !ok {
			return ir.SlotAny, nil
		}
		if ns.Pkg == nil {
			return ir.SlotAny, nil
		}
		var found bool
		if sym, found = ns.Pkg.Symbols.LookupMemberType(nt.Name); !found {
			return ir.SlotAny, nil
		}
	} else {
		var ok bool
		if sym, ok = c.scope.Lookup(nt.Name); !ok {
			return ir.SlotAny, nil
		}
	}
	sd, ok := sym.(*ir.StructDef)
	if !ok {
		return ir.SlotAny, nil
	}
	var card ir.SlotCard
	switch sd.Builtin {
	case ir.BuiltinFamilyOne:
		card = ir.SlotOne
	case ir.BuiltinOption:
		card = ir.SlotOptional
	default:
		return ir.SlotAny, nil
	}
	switch {
	case len(nt.TypeArgs) == 1:
		return card, c.resolveType(nt.TypeArgs[0])
	case len(nt.TypeArgs) == 0 && card == ir.SlotOne:
		// Bare `family.one` is a count and no family: one of whatever the slot
		// already accepts, which is the tree its owner belongs to. `option`
		// has a type to name and no such reading.
		return card, nil
	case len(nt.TypeArgs) == 0 && c.typeParamDefault(sd, 0) != nil:
		return card, c.typeParamDefault(sd, 0)
	}
	c.error(nt.Pos, "%s takes exactly one type argument", name)
	return card, &ir.Type{Kind: ir.TypeComponent}
}

// slotInserts reads the `option[…]` or `list[…]` written around a named slot's
// component type. Like the node-count wrappers it is recognized by #[builtin]
// kind, so a program's own `option` is no count and the slot is refused.
func (c *checker) slotInserts(w *ast.NamedType) ir.SlotInserts {
	if sym, ok := c.lookupTypeName(w.Name); ok {
		// An alias is what it names: sngl:ui writes the builtin list as
		// `_list`, its own `list` being a component.
		if sd, ok := c.aliasedDecl(sym).(*ir.StructDef); ok {
			switch sd.Builtin {
			case ir.BuiltinOption:
				return ir.InsertOptional
			case ir.BuiltinList:
				return ir.InsertMany
			}
		}
	}
	if w.Name != "option" && w.Name != "list" {
		c.error(w.Pos, "%s[…] around a slot counts nothing; a slot's count is option[…] or list[…]", w.Name)
		return ir.InsertOne
	}
	c.error(w.Pos, "%s[…] around a slot is not the builtin %s, so it counts nothing; a slot's count is option[…] or list[…]", w.Name, w.Name)
	return ir.InsertOne
}

// dataRecord is the type a data component's name stands for in a value
// position: its record (Component.Data). In a family position -- a return
// position, a slot's content -- the name is the family, and typ is returned as
// it is.
func (c *checker) dataRecord(typ *ir.Type) *ir.Type {
	if c.familyPosition > 0 || typ == nil || typ.Kind != ir.TypeComponent {
		return typ
	}
	if f, ok := typ.Decl.In(c.pkg).(*ir.Component); ok && f.Data && f.Record.In(c.pkg) != nil {
		// A generic data component's record takes its arguments:
		// `choice[T]` is `choice__record[T]`.
		return &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(f.Record.In(c.pkg)), Elems: typ.Elems}
	}
	return typ
}

// refuseTypeArgs reports type arguments written on a declaration that takes
// none, naming it and the builtin it shadows, if any, and reports whether it
// did. Dropped, they left `list[string]` under a `component list` the
// component, and the error a "cannot infer element type of empty list
// literal" at an unrelated `[]`.
func (c *checker) refuseTypeArgs(t *ast.NamedType, sym ir.Symbol) bool {
	what := sym.SymName()
	switch sym.(type) {
	case *ir.Component:
		what = "component " + what
	case *ir.StructDef:
		what = "struct " + what
	case *ir.EnumDef:
		what = "enum " + what
	case *ir.UnitDef:
		what = "unit " + what
	default:
		return false
	}
	if pos := declPos(sym); pos.Line > 0 {
		what += fmt.Sprintf(" (at %s)", pos)
	}
	if b := c.shadowedBuiltin(t.Name, sym); b != nil {
		what += fmt.Sprintf(", which shadows the builtin %s and", b.Name)
	} else {
		what += ", which"
	}
	c.error(t.Pos, "%s here is %s takes no type arguments", t.Name, what)
	return true
}

// lookupTypeName is what name means where a type is written. That is what it
// means anywhere, with one exception: a component another package declares,
// found by its bare name -- one a dot import lifted -- that is no type at all,
// neither data nor a family, does not hide the builtin generic type of its
// name. `import . "sngl:ui"` lifts the `list` component, and a file that
// writes `list[string]` beside it means the type: there is nothing else the
// component could be there, and no other spelling of the builtin the file
// could use. A declaration of the file's own package still shadows the
// builtin and says so (refuseTypeArgs), since the file can name it otherwise.
func (c *checker) lookupTypeName(name string) (ir.Symbol, bool) {
	sym, ok := c.scope.Lookup(name)
	if !ok {
		return nil, false
	}
	comp, isComp := sym.(*ir.Component)
	if !isComp || comp.Data || comp.IsFamily() || comp.Pkg == nil || comp.Pkg == c.declPkg() {
		return sym, true
	}
	if b := c.shadowedBuiltin(name, sym); b != nil {
		return b, true
	}
	return sym, true
}

// shadowedBuiltin is the generic builtin type called name that sym, found
// first, hides from an enclosing scope, or nil.
func (c *checker) shadowedBuiltin(name string, sym ir.Symbol) *ir.StructDef {
	found := false
	for s := c.scope; s != nil; s = s.Parent {
		other, ok := s.Symbols[name]
		if !ok {
			continue
		}
		if !found {
			found = other == sym
			continue
		}
		if sd, ok := other.(*ir.StructDef); ok && sd.Builtin.IsGeneric() {
			return sd
		}
	}
	return nil
}
