package ir

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
)

//go:generate go tool stringer -type=TypeKind -trimprefix Type

// TypeKind classifies the shape of a type.
type TypeKind int

const (
	TypeInvalid TypeKind = iota // error sentinel
	TypeBool
	TypeInt
	TypeFloat
	TypeString
	TypeList      // Elem set
	TypeMap       // Elems = [K, V]
	TypeOption    // Elem set
	TypeStruct    // Decl set
	TypeEnum      // Decl set
	TypeUnit      // Decl set
	TypeFunc      // Sig set
	TypeComponent // Decl set
	TypeNull      // type of null literal
	TypeTypeParam // unresolved generic param; ParamName set
	TypeVoid      // void — a call that yields no value; not usable as an expression
	TypeRef       // Elem set — ref[T], used by NoLambda for mutable captures
	TypeIter      // Elems = [T] for iter[T]
	TypeNative    // platform-provided foreign type; Meta carries the platform-specific descriptor
	TypeInstance  // Decl set — a live instance in the rendered tree
	// TypeReadonly is readonly[T] (Elems set): a loop variable bound by copy,
	// which a program reads and may not write. The checker's own -- a read
	// unwraps it to T, and the loop erases it from its variables once its body
	// is checked -- so nothing after the check meets one.
	TypeReadonly
	// TypeAny is `any`, the constraint that says nothing about a type
	// parameter. It is a constraint only -- the checker refuses it where a
	// value's type is written -- so it is met on a TypeParamSym's Constraint
	// and nowhere else.
	TypeAny
	// TypeConstraint is a constraint that says something about a type
	// parameter: Decl is the sngl:builtin struct whose kind says what
	// (BuiltinAnyStruct …), and Elems holds the struct `fieldsOf[S]` and
	// `methodsOf[S]` name. Like TypeAny it is met on a TypeParamSym's
	// Constraint and nowhere else.
	TypeConstraint
)

// Type is the unified representation of all SNGL types.
// Zero value is TypeInvalid.
type Type struct {
	Kind      TypeKind
	Elems     []*Type     // type arguments: list[T], option[T], map[K, V], etc.
	Decl      Ref[Symbol] // struct, enum, unit, component declaration, read under a view
	Sig       *FuncSig    // function types
	ParamName string      // generic type param name ("T")
	Package   string      // import origin for qualified types
	Meta      any         // importer-provided side-channel (e.g. Go types.Type) read by language codegen

	// Bits is the explicit width of a sized numeric type (TypeInt: 8/16/32/64;
	// TypeFloat: 32/64). Bits==0 means unspecified width — the default int/
	// float, where the compiler picks the width and the interpreter does
	// 64-bit math. Unsigned is meaningful only for TypeInt with Bits!=0.
	Bits     uint8
	Unsigned bool
}

// Predefined singleton types for primitives.
var (
	// TypInvalid is the type of what has none: an expression the checker
	// reported an error about, and a host declaration with no SNGL spelling,
	// which is marked unusable. Nothing typed invalid reaches a program or a
	// library package that checked clean.
	TypInvalid = &Type{Kind: TypeInvalid}
	TypBool    = &Type{Kind: TypeBool}
	TypInt     = &Type{Kind: TypeInt}
	TypFloat   = &Type{Kind: TypeFloat}
	TypString  = &Type{Kind: TypeString}
	TypNull    = &Type{Kind: TypeNull}
	TypVoid    = &Type{Kind: TypeVoid}
	TypAny     = &Type{Kind: TypeAny}
)

// Sized numeric singletons. Plain int/float (TypInt/TypFloat) keep Bits==0.
var (
	TypInt8    = &Type{Kind: TypeInt, Bits: 8}
	TypInt16   = &Type{Kind: TypeInt, Bits: 16}
	TypInt32   = &Type{Kind: TypeInt, Bits: 32}
	TypInt64   = &Type{Kind: TypeInt, Bits: 64}
	TypUint8   = &Type{Kind: TypeInt, Bits: 8, Unsigned: true}
	TypUint16  = &Type{Kind: TypeInt, Bits: 16, Unsigned: true}
	TypUint32  = &Type{Kind: TypeInt, Bits: 32, Unsigned: true}
	TypUint64  = &Type{Kind: TypeInt, Bits: 64, Unsigned: true}
	TypFloat32 = &Type{Kind: TypeFloat, Bits: 32}
	TypFloat64 = &Type{Kind: TypeFloat, Bits: 64}
)

// IsSized reports whether t is an explicitly-sized numeric type (Bits!=0).
func (t *Type) IsSized() bool {
	return t != nil && (t.Kind == TypeInt || t.Kind == TypeFloat) && t.Bits != 0
}

// OptionOf returns an option type wrapping the given type.
func OptionOf(inner *Type) *Type {
	return &Type{Kind: TypeOption, Elems: []*Type{inner}}
}

// ReadonlyOf builds a readonly[elem] Type.
func ReadonlyOf(elem *Type) *Type {
	return &Type{Kind: TypeReadonly, Elems: []*Type{elem}}
}

// IsReadonly reports whether t is readonly[T].
func (t *Type) IsReadonly() bool {
	return t != nil && t.Kind == TypeReadonly && len(t.Elems) == 1
}

// RefOf builds a ref[elem] Type.
func RefOf(elem *Type) *Type {
	return &Type{Kind: TypeRef, Elems: []*Type{elem}}
}

// FuncOf returns a func type. A nil ret is a void function.
func FuncOf(params []*Param, ret *Type) *Type {
	return &Type{Kind: TypeFunc, Sig: &FuncSig{Params: params, Return: ret}}
}

// IterOf returns an iter[T] type.
func IterOf(elem *Type) *Type {
	return &Type{Kind: TypeIter, Elems: []*Type{elem}}
}

// anonStructString spells an interned anonymous struct structurally. No cycle
// guard: a field cannot name a type that has no name.
// A constraint's functions are spelled after its fields, each as declared.
func anonUnitString(ud *UnitDef) string {
	suffixes := make([]string, len(ud.Suffixes))
	for i, s := range ud.Suffixes {
		if s.IsBase() {
			suffixes[i] = s.Name + " " + s.CountType().String()
		} else {
			suffixes[i] = s.Name + " = " + FormatUnitTerm(s.Factor, &UnitSuffix{Name: s.BaseName})
		}
	}
	return "unit { " + strings.Join(suffixes, ", ") + " }"
}

func anonStructString(sd *StructDef) string {
	if len(sd.Fields) == 0 && len(sd.Methods) == 0 {
		return "struct {}"
	}
	parts := make([]string, 0, len(sd.Fields)+len(sd.Methods))
	for _, f := range sd.Fields {
		if f == nil {
			continue
		}
		parts = append(parts, f.Name+" "+f.Type.String())
	}
	for _, name := range slices.Sorted(maps.Keys(sd.Methods)) {
		parts = append(parts, constraintFuncString(sd.Methods[name]))
	}
	return "struct { " + strings.Join(parts, ", ") + " }"
}

// constraintFuncString spells fn, a constraint's function, as declared:
// `const func format(base int) string`.
func constraintFuncString(fn *Func) string {
	var b strings.Builder
	if fn.Const {
		b.WriteString("const ")
	}
	b.WriteString("func " + fn.Name + "(")
	for i, p := range fn.Params {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(p.Name + " " + p.Type.String())
	}
	b.WriteString(")")
	if fn.Return != nil && fn.Return.Kind != TypeVoid {
		b.WriteString(" " + fn.Return.String())
	}
	return b.String()
}

func (t *Type) String() string {
	if t == nil {
		return "<nil>"
	}
	switch t.Kind {
	case TypeInvalid:
		return "<invalid>"
	case TypeAny:
		return "any"
	case TypeConstraint:
		// The constraint as written: `fieldsOf[struct { name string }]`.
		if t.Decl.Raw == nil {
			return "constraint"
		}
		if len(t.Elems) == 0 {
			return t.Decl.Raw.SymName()
		}
		return t.Decl.Raw.SymName() + "[" + t.Elems[0].String() + "]"
	case TypeBool:
		return "bool"
	case TypeInt:
		if t.Bits != 0 {
			if t.Unsigned {
				return fmt.Sprintf("uint%d", t.Bits)
			}
			return fmt.Sprintf("int%d", t.Bits)
		}
		return "int"
	case TypeFloat:
		if t.Bits != 0 {
			return fmt.Sprintf("float%d", t.Bits)
		}
		return "float"
	case TypeString:
		return "string"
	case TypeList:
		if len(t.Elems) > 0 {
			return fmt.Sprintf("list[%s]", t.Elems[0])
		}
		return "list"
	case TypeMap:
		if len(t.Elems) == 2 {
			return fmt.Sprintf("map[%s, %s]", t.Elems[0], t.Elems[1])
		}
		return "map[?]"
	case TypeOption:
		if len(t.Elems) > 0 {
			return fmt.Sprintf("option[%s]", t.Elems[0])
		}
		return "option"
	case TypeRef:
		if len(t.Elems) > 0 {
			return fmt.Sprintf("ref[%s]", t.Elems[0])
		}
		return "ref"
	case TypeReadonly:
		if len(t.Elems) > 0 {
			return fmt.Sprintf("readonly[%s]", t.Elems[0])
		}
		return "readonly"
	case TypeIter:
		if len(t.Elems) == 1 {
			return fmt.Sprintf("iter[%s]", t.Elems[0])
		}
		return "iter[?]"
	case TypeStruct:
		name := "struct"
		// A diagnostic says what the program wrote, never the synthesized name.
		if sd, ok := t.Decl.Raw.(*StructDef); ok && sd.Anon {
			return anonStructString(sd)
		}
		if t.Decl.Raw != nil {
			name = t.Decl.Raw.SymName()
		}
		// A data component's record is written as the component's name.
		if sd, ok := t.Decl.Raw.(*StructDef); ok && sd.RecordOf.Raw != nil {
			name = sd.RecordOf.Raw.Name
		}
		// A generic instantiation prints its arguments: two Box types that
		// differ only in them are different types, and a diagnostic that
		// called both "Box" said nothing.
		if len(t.Elems) > 0 {
			args := make([]string, len(t.Elems))
			for i, e := range t.Elems {
				args[i] = e.String()
			}
			return name + "[" + strings.Join(args, ", ") + "]"
		}
		return name
	case TypeEnum:
		if t.Decl.Raw != nil {
			if len(t.Elems) > 0 {
				args := make([]string, len(t.Elems))
				for i, e := range t.Elems {
					args[i] = e.String()
				}
				return t.Decl.Raw.SymName() + "[" + strings.Join(args, ", ") + "]"
			}
			return t.Decl.Raw.SymName()
		}
		return "enum"
	case TypeUnit:
		if ud, ok := t.Decl.Raw.(*UnitDef); ok && ud.Anon {
			return anonUnitString(ud)
		}
		if t.Decl.Raw != nil {
			return t.Decl.Raw.SymName()
		}
		return "unit"
	case TypeFunc:
		// The signature, not the bare word: the two sides of a func-vs-func
		// mismatch are the parameters and the return, so a diagnostic naming
		// only the kind reads as if the types were equal.
		if t.Sig == nil {
			return "func"
		}
		params := make([]string, len(t.Sig.Params))
		for i, p := range t.Sig.Params {
			params[i] = p.Type.String()
		}
		sig := "func(" + strings.Join(params, ", ") + ")"
		if t.Sig.Return != nil {
			sig += " " + t.Sig.Return.String()
		}
		return sig
	case TypeComponent:
		if t.Decl.Raw == nil {
			return "component"
		}
		if len(t.Elems) == 0 {
			return t.Decl.Raw.SymName()
		}
		args := make([]string, len(t.Elems))
		for i, e := range t.Elems {
			args[i] = e.String()
		}
		return t.Decl.Raw.SymName() + "[" + strings.Join(args, ", ") + "]"
	case TypeInstance:
		if t.Decl.Raw != nil {
			return "instance[" + t.Decl.Raw.SymName() + "]"
		}
		return "instance"
	case TypeNative:
		// A foreign type has no SNGL spelling, so a diagnostic names it the
		// way the host does.
		if ref, ok := t.Meta.(NativeTypeRef); ok && ref.Name != "" {
			return ref.Name
		}
		return "native"
	case TypeNull:
		return "null"
	case TypeTypeParam:
		return t.ParamName
	case TypeVoid:
		return "void"
	}
	return "<unknown>"
}

// IsNumeric reports whether the type is int or float.
func (t *Type) IsNumeric() bool {
	return t.Kind == TypeInt || t.Kind == TypeFloat
}

// IsNumericOrUnit reports whether the type is int, float, or a unit type.
func (t *Type) IsNumericOrUnit() bool {
	return t.Kind == TypeInt || t.Kind == TypeFloat || t.Kind == TypeUnit
}

// IsSingleBaseUnit reports whether a unit type has exactly one base suffix,
// meaning all suffixes are convertible to a common base.
func (t *Type) IsSingleBaseUnit() bool {
	if t.Kind != TypeUnit || t.Decl.Raw == nil {
		return false
	}
	ud, ok := t.Decl.Raw.(*UnitDef)
	if !ok {
		return false
	}
	bases := 0
	for _, s := range ud.Suffixes {
		if s.IsBase() {
			bases++
		}
	}
	return bases == 1
}

// SameUnitType reports whether two unit types are the same unit. It asks the
// same question Equal does, by the same rule: a library unit reached through a
// second load of the library is still that unit, so unit arithmetic must not
// depend on which check declared the operands.
func (t *Type) SameUnitType(other *Type) bool {
	return t.Kind == TypeUnit && other.Kind == TypeUnit && t.Decl.Raw != nil && other.Decl.Raw != nil && sameDecl(t, other)
}

// nativeIdentity returns the descriptor the importer recorded for a foreign
// declaration. A declaration with none compares by pointer instead, so an
// importer that has not been taught to record one matches nothing it should
// not.
func nativeIdentity(sym Symbol) (any, bool) {
	d, ok := sym.(*StructDef)
	if !ok || d.Foreign.Origin == nil {
		return nil, false
	}
	return d.Foreign.Origin, true
}

// declRef is a named declaration's identity: the package that declared it and
// the name it declared there.
type declRef struct{ pkg, name string }

// declIdentity returns the declaring package and name of a named declaration,
// for a declaration that records one. A declaration with no recorded package —
// an anonymous type, or one belonging to a program rather than to a globally
// named package — has no identity beyond its pointer and reports false.
func declIdentity(sym Symbol) (declRef, bool) {
	var ref declRef
	switch d := sym.(type) {
	case *StructDef:
		ref = declRef{d.PkgPath(), d.Name}
	case *EnumDef:
		ref = declRef{d.PkgPath(), d.Name}
	case *UnitDef:
		ref = declRef{d.PkgPath(), d.Name}
	case *Component:
		ref = declRef{d.PkgPath(), d.Name}
	default:
		return declRef{}, false
	}
	if ref.pkg == "" || ref.name == "" {
		return declRef{}, false
	}
	return ref, true
}

// sameDecl reports whether two named types name the same declaration. The
// pointer settles it when both came from the same load. They need not have:
// two files importing one Go package each resolve it, so `SearchEntry` is a
// different *StructDef on each side though it is one type — and a value of it
// could not be passed where it was expected. The same holds for the embedded
// library, which every check loads its own copy of: one `unit duration`
// declaration is as many *UnitDefs as there are checkers in the process.
// Falling back to the declaring package and the name is what makes those the
// same type again — and keeps a program's own `unit duration` a different one,
// since a program records no package.
func sameDecl(t, other *Type) bool {
	if t.Decl.Raw == other.Decl.Raw {
		return true
	}
	// A foreign declaration is keyed by its importer's descriptor, which is a
	// stronger key than any string; one that has it is never matched by name.
	if a, aok := nativeIdentity(t.Decl.Raw); aok {
		b, bok := nativeIdentity(other.Decl.Raw)
		return bok && a == b
	}
	if _, bok := nativeIdentity(other.Decl.Raw); bok {
		return false
	}
	a, aok := declIdentity(t.Decl.Raw)
	b, bok := declIdentity(other.Decl.Raw)
	return aok && bok && a == b
}

// typeOrigin describes where a named type was declared, for a diagnostic that
// has two same-named types to tell apart. It is the declaring package when the
// declaration records one, and otherwise the source position, which is what a
// program's own declaration has instead.
func typeOrigin(t *Type) string {
	if t == nil || t.Decl.Raw == nil {
		return ""
	}
	var pkg string
	var pos ast.Pos
	switch d := t.Decl.Raw.(type) {
	case *StructDef:
		pkg = d.PkgPath()
		if d.AST != nil {
			pos = d.AST.Pos
		}
	case *EnumDef:
		pkg = d.PkgPath()
		if d.AST != nil {
			pos = d.AST.Pos
		}
	case *UnitDef:
		pkg = d.PkgPath()
		if d.AST != nil {
			pos = d.AST.Pos
		}
	case *Component:
		pkg = d.PkgPath()
		if d.AST != nil {
			pos = d.AST.Pos
		}
	default:
		return ""
	}
	if pkg != "" {
		return pkg
	}
	return pos.String()
}

// Contrast renders two types for a diagnostic that reports one where the other
// was wanted. Two different types can print identically — a program's own
// `unit duration` and the library's — and "cannot initialize duration with
// duration" names neither of them, so when the names collide each is qualified
// by where it was declared. Types that print differently are left alone: the
// names already say which is which.
func Contrast(a, b *Type) (string, string) {
	as, bs := a.String(), b.String()
	if as != bs || a.Equal(b) {
		return as, bs
	}
	ao, bo := typeOrigin(a), typeOrigin(b)
	if ao != "" && bo != "" && ao != bo {
		return as + " (" + ao + ")", bs + " (" + bo + ")"
	}
	// The collision is inside: list[Todo] against another package's
	// list[Todo]. Name the element that differs and where each came from.
	if ia, ib := collidingElems(a, b); ia != nil {
		name := ia.String()
		return as + " (" + name + " from " + typeOrigin(ia) + ")", bs + " (" + name + " from " + typeOrigin(ib) + ")"
	}
	return as, bs
}

// collidingElems is the first pair of element types, found walking a and b
// together, that print alike and are not the same type, each with an origin
// that tells them apart.
func collidingElems(a, b *Type) (*Type, *Type) {
	if a == nil || b == nil || a.Kind != b.Kind || len(a.Elems) != len(b.Elems) {
		return nil, nil
	}
	for i := range a.Elems {
		ea, eb := a.Elems[i], b.Elems[i]
		if ea.Equal(eb) || ea.String() != eb.String() {
			continue
		}
		if ao, bo := typeOrigin(ea), typeOrigin(eb); ao != "" && bo != "" && ao != bo {
			return ea, eb
		}
		if ia, ib := collidingElems(ea, eb); ia != nil {
			return ia, ib
		}
	}
	return nil, nil
}

// Substitute replaces TypeTypeParam nodes with concrete types from bindings.
// Returns t unchanged if no substitution is needed.
func (t *Type) Substitute(bindings map[string]*Type) *Type {
	if t == nil {
		return nil
	}
	if t.Kind == TypeTypeParam {
		if bound, ok := bindings[t.ParamName]; ok {
			return bound
		}
		return t
	}
	return t.MapChildren(func(c *Type) *Type { return c.Substitute(bindings) })
}

// Substitute replaces TypeTypeParam in params and return type.
func (s *FuncSig) Substitute(bindings map[string]*Type) *FuncSig {
	if len(bindings) == 0 {
		return s
	}
	return s.mapTypes(func(c *Type) *Type { return c.Substitute(bindings) })
}

// Equal reports structural type equality.
func (t *Type) Equal(other *Type) bool {
	if t == other {
		return true
	}
	if t == nil || other == nil {
		return false
	}
	if t.Kind != other.Kind {
		return false
	}
	switch t.Kind {
	case TypeInt, TypeFloat:
		// Width and signedness distinguish sized numerics; Bits==0 (plain
		// int/float) is a distinct type from any sized width.
		return t.Bits == other.Bits && t.Unsigned == other.Unsigned
	case TypeList, TypeMap, TypeOption, TypeRef, TypeIter:
		if len(t.Elems) != len(other.Elems) {
			return false
		}
		for i, e := range t.Elems {
			if !e.Equal(other.Elems[i]) {
				return false
			}
		}
		return true
	case TypeStruct:
		// Two anonymous structs are the same type when they have the same
		// fields: the program never named either, so there is no declaration
		// for identity to be. Each package interns its own -- `sngl:ui/nav`'s
		// `struct {}` is not the program's -- and both spell one host name,
		// which is derived from the fields alone.
		if a, b := anonStructDef(nil, t), anonStructDef(nil, other); a != nil && b != nil {
			return sameFields(a.Fields, b.Fields)
		}
		// Two struct types are equal when they share the same declaration AND
		// their type arguments (if any) are pairwise equal. This covers both
		// non-generic structs (no Elems) and generic instantiations like Box[int]
		// vs Box[string].
		if !sameDecl(t, other) {
			return false
		}
		if len(t.Elems) != len(other.Elems) {
			return false
		}
		for i, e := range t.Elems {
			if !e.Equal(other.Elems[i]) {
				return false
			}
		}
		return true
	case TypeComponent, TypeEnum, TypeConstraint:
		// `page[P]` is the instances whose call site bound the declaration's
		// type parameters that way, and a handle carries what its call site
		// bound. A bare `component` names no declaration and carries none.
		// `Result[int]` is the enum whose payloads are read at those arguments.
		if !sameDecl(t, other) {
			return false
		}
		if len(t.Elems) != len(other.Elems) {
			return false
		}
		for i, e := range t.Elems {
			if !e.Equal(other.Elems[i]) {
				return false
			}
		}
		return true
	case TypeUnit, TypeInstance:
		return sameDecl(t, other)
	case TypeFunc:
		return t.Sig.Equal(other.Sig)
	case TypeTypeParam:
		return t.ParamName == other.ParamName
	case TypeNative:
		// A native type's whole identity is the descriptor in Meta: two GTK
		// widget types differ in nothing else. This arm used to fall through
		// to the blanket `return true` below, which made every native type
		// equal — and assignable to — every other.
		a, aok := t.Meta.(NativeTypeRef)
		b, bok := other.Meta.(NativeTypeRef)
		return aok && bok && a == b
	case TypeInvalid, TypeBool, TypeString, TypeNull, TypeVoid, TypeAny:
		// Kinds carrying no distinguishing payload: the Kind comparison above
		// has already settled them. Listed explicitly rather than defaulted so
		// that a new kind with an identity field cannot be answered "equal" by
		// a fall-through, which is how TypeNative got through.
		return true
	}
	panic(fmt.Sprintf("ir.Type.Equal: unhandled ir.TypeKind %v", t.Kind))
}

// IsAssignableTo reports whether a value of type t can be assigned to target.
// An invalid type is a mistake reported where it was made, and is assignable
// both ways so that nothing downstream reports it again.
func (t *Type) IsAssignableTo(target *Type) bool {
	if t.Equal(target) {
		return true
	}
	if t.Kind == TypeInvalid || target.Kind == TypeInvalid {
		return true
	}
	// Widening a number is lossless, so it needs no cast. An untyped numeric
	// literal is an int until something asks otherwise, which is why this is
	// stated here rather than at each assignment: `var x float = 1` and
	// `progress(value=1)` are the same question.
	if t.Kind == TypeInt && target.Kind == TypeFloat {
		return true
	}
	if t.Kind == TypeNull && target.Kind == TypeOption {
		return true
	}
	if t.Kind == TypeNull && target.Kind == TypeFunc {
		return true
	}
	// The color/date/time/datetime value types are carried as stdlib-
	// StructDef-backed TypeStructs with a canonical string form. They
	// participate in string<->string implicit conversion just like the
	// kind-backed string-domain types above. A color is written as a color
	// literal and never as a string.
	if t.Kind == TypeString && StringReprStruct(target) && !IsColorStruct(target) {
		return true
	}
	if StringReprStruct(t) && target.Kind == TypeString {
		return true
	}
	if t.Kind == TypeList && target.Kind == TypeList {
		return t.Elems[0].IsAssignableTo(target.Elems[0])
	}
	// list[T] implicitly converts to iter[T].
	if t.Kind == TypeList && target.Kind == TypeIter && len(t.Elems) == 1 && len(target.Elems) == 1 {
		return t.Elems[0].IsAssignableTo(target.Elems[0])
	}
	// map[K, V] → map[K, V'] where V is assignable to V'. The keys must be
	// equal: a key converted on the way in would be a different key.
	if t.Kind == TypeMap && target.Kind == TypeMap && len(t.Elems) == 2 && len(target.Elems) == 2 {
		return t.Elems[0].Equal(target.Elems[0]) && t.Elems[1].IsAssignableTo(target.Elems[1])
	}
	if t.Kind == TypeOption && target.Kind == TypeOption {
		return t.Elems[0].IsAssignableTo(target.Elems[0])
	}
	if target.Kind == TypeOption {
		return t.IsAssignableTo(target.Elems[0])
	}
	// A handle to a member of a family is a value of the family: one record
	// of the props the family declares, which every member declares too. One
	// way only -- nothing turns a family value back into a member, since
	// which member it holds is known only when the program runs.
	if t.Kind == TypeComponent && target.Kind == TypeComponent {
		if f, ok := target.Decl.Raw.(*Component); ok && f.IsFamily() {
			m, ok := t.Decl.Raw.(*Component)
			if !ok || m.IsFamily() || !IsFamilyValue(m) || m.Family.Raw != f {
				return false
			}
			if len(target.Elems) == 0 {
				return true
			}
			got := FamilyArgs(m, t.Elems)
			if len(got) != len(target.Elems) {
				return false
			}
			for i, e := range got {
				if !e.Equal(target.Elems[i]) {
					return false
				}
			}
			return true
		}
	}
	return false
}

// builtinOf returns the BuiltinKind of t's backing StructDef, or
// BuiltinNone. The mark is stamped by the #[builtin] macro, so string-repr
// and generic behavior travel with the type rather than with a hardcoded name.
func builtinOf(t *Type) BuiltinKind {
	if t == nil {
		return BuiltinNone
	}
	sd, ok := t.Decl.Raw.(*StructDef)
	if !ok {
		return BuiltinNone
	}
	return sd.Builtin
}

// IsColorStruct reports whether t is the color value type. A color is a
// TypeStruct backed by its stdlib StructDef and marked #[builtin("color")];
// call this to detect the shape.
func IsColorStruct(t *Type) bool { return builtinOf(t) == BuiltinColor }

// StringReprStruct reports whether t is a struct with a canonical string form
// (coerces to/from string): color, date, time, datetime.
func StringReprStruct(t *Type) bool { return builtinOf(t).IsStringRepr() }

// IsDateStruct/IsTimeStruct/IsDateTimeStruct report whether t is the date/
// time/datetime value type. These three were formerly the TypeDate/TypeTime/
// TypeDateTime kinds; they are now carried uniformly as TypeStruct backed by
// the StructDef (like color).
func IsDateStruct(t *Type) bool     { return builtinOf(t) == BuiltinDate }
func IsTimeStruct(t *Type) bool     { return builtinOf(t) == BuiltinTime }
func IsDateTimeStruct(t *Type) bool { return builtinOf(t) == BuiltinDateTime }

// FuncSig describes a function signature.
type FuncSig struct {
	Params []*Param
	Return *Type // nil for void/action
	// ReturnCAlias is the `#[c.native]` alias the result was written as,
	// as Param.CAlias is a parameter's: a static callback C calls answers
	// the C type it spells (sngl:language/c's #[static]).
	ReturnCAlias   *Alias `json:",omitempty"`
	TypeParams     []TypeParam
	RecvTypeParams []TypeParam // receiver-level; consumed (set to nil) after substitution
	Purity         Purity
	Color          Color // Sync (default), Async, or Param.
	PolyParam      int   // when Color == ColorParam: index of the funcvar param the color depends on.
}

// IsPoly reports whether this signature's color depends on a funcvar
// parameter. False for concrete Sync/Async sigs.
func (s *FuncSig) IsPoly() bool {
	return s != nil && s.Color == ColorParam
}

// Equal reports structural signature equality (ignoring parameter names).
func (s *FuncSig) Equal(other *FuncSig) bool {
	if s == other {
		return true
	}
	if s == nil || other == nil {
		return false
	}
	if len(s.Params) != len(other.Params) {
		return false
	}
	for i, p := range s.Params {
		if !p.Type.Equal(other.Params[i].Type) {
			return false
		}
	}
	if s.Return == nil && other.Return == nil {
		return true
	}
	if s.Return == nil || other.Return == nil {
		return false
	}
	return s.Return.Equal(other.Return)
}

//go:generate go tool stringer -type=Purity -trimprefix Purity

// Purity describes the side-effect level of a function.
type Purity int

const (
	PurityUnknown  Purity = iota
	PurityPure            // no reads or mutations of mutable state
	PurityReadonly        // reads mutable state but doesn't modify
	PurityMutates         // modifies mutable state
)

// NativeTypeRef describes a foreign-language type referenced by a
// platform translator. The CgoC flag selects the rendering style:
// true → cgo C type (*C.X with unsafe.Pointer casts); false → plain
// Go-package type (*pkg.X with regular type-conversion casts).
type NativeTypeRef struct {
	CgoC bool   // true → cgo type, false → Go-package type
	Name string // "GtkLabel" or "fyne.Container"
	// Bare renders Name as-is (no leading "*"/"C."), for named Go types that
	// are already pointer-like (e.g. an opaque handle "cbind.Handle").
	Bare bool
}

// NativePointerOf returns an *ir.Type representing *C.<name>.
// Cgo-only — use NativeGoPointerOf for Go-package types.
func NativePointerOf(name string) *Type {
	return &Type{Kind: TypeNative, Meta: NativeTypeRef{CgoC: true, Name: name}}
}

// NativeGoPointerOf returns an *ir.Type representing *<name>
// where name is a fully-qualified Go-package type
// (e.g. "fyne.Container", "widget.Label").
func NativeGoPointerOf(name string) *Type {
	return &Type{Kind: TypeNative, Meta: NativeTypeRef{CgoC: false, Name: name}}
}

// NativeNamed is a host type spelled name in the target's own language --
// `HTMLElement` on JavaScript -- for a value only emitted code holds.
func NativeNamed(name string) *Type {
	return &Type{Kind: TypeNative, Meta: NativeTypeRef{Name: name, Bare: true}}
}

// NativeGoNamed returns an *ir.Type that renders as the bare Go type name
// (no leading "*"), for already-pointer-like named types such as an opaque
// handle (e.g. "cbind.Handle").
func NativeGoNamed(name string) *Type {
	return &Type{Kind: TypeNative, Meta: NativeTypeRef{CgoC: false, Name: name, Bare: true}}
}

// anonStructDef is t's declaration, as v holds it, when it is an anonymous
// struct the checker interned, nil otherwise.
func anonStructDef(v View, t *Type) *StructDef {
	sd, ok := t.Decl.In(v).(*StructDef)
	if !ok || !sd.Anon || len(t.Elems) > 0 {
		return nil
	}
	return sd
}

// AnonStructDef is t's declaration, as v holds it, when t is an anonymous
// struct, nil otherwise.
func AnonStructDef(v View, t *Type) *StructDef {
	if t == nil {
		return nil
	}
	return anonStructDef(v, t)
}

// ParamNamed is the parameter of params called name, nil for none.
func ParamNamed(params []*Param, name string) *Param {
	for _, p := range params {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// FieldNamed is the field of fields called name, nil for none.
func FieldNamed(fields []*StructField, name string) *StructField {
	for _, f := range fields {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// IsUninternedAnon reports whether sd is an anonymous struct the checker
// declared without interning it: one whose fields name a type parameter, or
// what substituting one made. Only an interned declaration is named, so the
// missing name is what says so.
func IsUninternedAnon(sd *StructDef) bool {
	return sd != nil && sd.Anon && sd.Name == ""
}

// FieldsOf is the fields a value of type t is known to have, each at its
// type: a struct's own with t's type arguments bound, or those a type
// parameter's constraint asks for. ok is false for a type that has no fields to measure.
func FieldsOf(t *Type) (fields []*StructField, ok bool) {
	if t == nil {
		return nil, false
	}
	if t.Kind == TypeTypeParam {
		if con := paramConstraint(t); ConstraintFielded(con) {
			return ConstraintFields(con), true
		}
		return nil, false
	}
	if t.Kind != TypeStruct {
		return nil, false
	}
	sd, _ := t.Decl.Raw.(*StructDef)
	if sd == nil {
		return nil, false
	}
	if len(sd.TypeParams) == 0 || len(t.Elems) != len(sd.TypeParams) {
		return sd.Fields, true
	}
	bindings := make(map[string]*Type, len(sd.TypeParams))
	for i, tp := range sd.TypeParams {
		bindings[tp.Name] = t.Elems[i]
	}
	out := make([]*StructField, len(sd.Fields))
	for i, f := range sd.Fields {
		out[i] = &StructField{Name: f.Name, Type: f.Type.Substitute(bindings)}
	}
	return out, true
}

// sameFields reports whether two field lists, each in the name order an
// interned anonymous struct keeps them in, name the same fields at equal
// types.
func sameFields(a, b []*StructField) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || !a[i].Type.Equal(b[i].Type) {
			return false
		}
	}
	return true
}

// HasLength is whether t is a type whose `length` is its built-in measure --
// a list, a map or a string -- rather than a member of that name. A type the
// IR did not record is taken to have one, as every reader assumed before.
func HasLength(t *Type) bool {
	return t == nil || t.Kind == TypeList || t.Kind == TypeMap || t.Kind == TypeString
}
