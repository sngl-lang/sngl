package lower

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ir"
)

// monomorphizeStructs gives each instantiation of a generic struct a
// declaration of its own, `Box__int` for `Box[int]`, with its fields at the
// bound types, and points every type naming the instantiation at it. It is
// passMonomorphize's other half, for the same targets and the same reason: Go
// erased a generic struct's field to `any`, so `box.value + 1` added an int
// to an interface, and Kotlin declared it `Any = null`, which does not
// compile. A struct whose instantiation still names a type parameter -- in a
// generic function kept whole -- keeps the original, which is then still
// declared.
//
// Where it copies one it leaves the types it was handed out of date, by the
// receivers it moves to a copy, and answers a set made afresh.
func monomorphizeStructs(types *typeSet, names map[string]bool) *typeSet {
	pkg := types.pkg
	generic := map[*ir.StructDef]bool{}
	for _, sd := range pkg.Structs {
		if len(sd.TypeParams) > 0 && sd.Builtin == ir.BuiltinNone && sd.Foreign.Name == "" && !sd.Frozen {
			generic[sd] = true
		}
	}
	if len(generic) == 0 {
		return types
	}
	ms := &monoStructs{pkg: pkg, generic: generic, names: names, copies: map[*ir.StructDef][]structInstance{}, copyOf: map[*ir.StructDef]*ir.StructDef{}}
	// A copying before this one -- ahead of the splice -- made what it made.
	for _, sd := range pkg.Structs {
		if generic[sd.InstanceOf] {
			ms.copies[sd.InstanceOf] = append(ms.copies[sd.InstanceOf], structInstance{sd.InstanceArgs, sd})
			ms.copyOf[sd] = sd.InstanceOf
		}
	}
	types.rewrite(ms.rewrite)
	if len(ms.copies) == 0 {
		return types
	}
	// A literal names its declaration as well as its type.
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if lit, ok := n.(*ir.StructLit); ok && lit.Type != nil {
			if sd, ok := lit.Type.Decl.In(pkg).(*ir.StructDef); ok && lit.Def.In(pkg) != sd && generic[lit.Def.In(pkg)] {
				lit.Def = ir.RefTo(sd)
			}
		}
		return nil
	})
	// A method's copy is a method of the struct's: its receiver, whose type
	// still names the generic declaration, is the instantiation its receiver
	// parameter was bound to. Left on the original, a target emitting a
	// method beside its type found no type to emit it beside.
	reattach := func(funcs []*ir.Func) {
		for _, fn := range funcs {
			if fn.Receiver == nil || len(fn.TypeParams)+len(fn.RecvTypeParams) > 0 {
				continue
			}
			orig, ok := fn.Receiver.Decl.In(pkg).(*ir.StructDef)
			if !ok || !generic[orig] {
				continue
			}
			// A receiver carrying its bindings -- a static method's copy,
			// which has no receiver parameter -- is that instantiation.
			if len(fn.Receiver.Elems) == len(orig.TypeParams) {
				fn.Receiver = ms.rewrite(fn.Receiver)
				continue
			}
			recv := fn.RecvParam
			if recv == nil && len(fn.Params) > 0 {
				recv = fn.Params[0]
			}
			if recv == nil || recv.Type == nil {
				continue
			}
			if inst, ok := recv.Type.Decl.In(pkg).(*ir.StructDef); ok && ms.copyOf[inst] == orig {
				fn.Receiver = recv.Type
			}
		}
	}
	reattach(pkg.Funcs)
	for _, c := range pkg.Components {
		reattach(c.Funcs)
	}
	// An original nothing names any more is declared by nobody.
	still := map[*ir.StructDef]bool{}
	types = typesOf(pkg)
	for _, t := range types.types {
		markStructs(pkg, t, generic, still)
	}
	pkg.Structs = slices.DeleteFunc(pkg.Structs, func(sd *ir.StructDef) bool {
		return generic[sd] && len(ms.copies[sd]) > 0 && !still[sd]
	})
	return types
}

type structInstance struct {
	args []*ir.Type
	sd   *ir.StructDef
}

type monoStructs struct {
	pkg     *ir.Package
	generic map[*ir.StructDef]bool
	names   map[string]bool
	copies  map[*ir.StructDef][]structInstance
	copyOf  map[*ir.StructDef]*ir.StructDef
}

// rewrite is t with every concrete instantiation of a generic struct in it
// replaced by that instantiation's declaration, or t where there is none.
func (ms *monoStructs) rewrite(t *ir.Type) *ir.Type {
	if t == nil {
		return t
	}
	t = t.MapChildren(ms.rewrite)
	if sd, ok := t.Decl.In(ms.pkg).(*ir.StructDef); ok && t.Kind == ir.TypeStruct && ms.generic[sd] &&
		len(t.Elems) == len(sd.TypeParams) && !t.HasTypeParam() {
		return ms.instance(sd, t.Elems).SymType()
	}
	return t
}

// instance is sd's declaration at args, made the first time it is asked for
// and declared right after sd.
func (ms *monoStructs) instance(sd *ir.StructDef, args []*ir.Type) *ir.StructDef {
	for _, in := range ms.copies[sd] {
		if slices.EqualFunc(in.args, args, (*ir.Type).Equal) {
			return in.sd
		}
	}
	b := map[string]*ir.Type{}
	key := make([]string, len(args))
	for i, tp := range sd.TypeParams {
		b[tp.Name] = args[i]
		key[i] = typeKey(args[i])
	}
	cp := *sd
	cp.TypeParams = nil
	cp.InstanceOf, cp.InstanceArgs = sd, args
	cp.Name = freshName(ms.names, sd.Name+"__"+strings.Join(key, "_"))
	cp.Fields = make([]*ir.StructField, len(sd.Fields))
	cp.Methods = nil
	in := &cp
	// Recorded before the fields are rewritten, so a field naming the
	// instantiation it belongs to -- a tree of nodes -- finds this one.
	ms.copies[sd] = append(ms.copies[sd], structInstance{args, in})
	ms.copyOf[in] = sd
	for i, f := range sd.Fields {
		fc := *f
		fc.Type = ms.rewrite(f.Type.Substitute(b))
		if f.Default != nil {
			fc.Default = ir.SubstituteExprTypes(ir.CloneExprSharingDecls(f.Default), b)
		}
		cp.Fields[i] = &fc
	}
	i := slices.Index(ms.pkg.Structs, sd)
	ms.pkg.Structs = slices.Insert(ms.pkg.Structs, i+len(ms.copies[sd]), in)
	return in
}

// markStructs records which of generic t still names, anywhere in it.
func markStructs(pkg *ir.Package, t *ir.Type, generic, still map[*ir.StructDef]bool) {
	t.Any(func(c *ir.Type) bool {
		if sd, ok := c.Decl.In(pkg).(*ir.StructDef); ok && generic[sd] {
			still[sd] = true
		}
		return false
	})
}
