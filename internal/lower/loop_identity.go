package lower

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passLoopIdentity tells apart the copies of a keyed loop over a list whose
// elements share an identity. Every target keeps a copy's state under its
// identity (CopyIdentity), so two copies of "a" were one: on bubbletea they
// shared their cells, and an effect under the loop mounted once for both --
// the Pokédex asks again for a species by pushing its slug a second time, and
// the second copy never asked.
//
// The loop walks a list of records instead, `{id, elem}`, which a function the
// pass declares builds from the list in one pass: each element's identity,
// the second and later of one suffixed `#1`, `#2`. The loop's element is
// `rec.elem` wherever the body read it, and its identity is `rec.id`. Built
// from the iterable, so every walk that evaluates the head -- a settle's
// rebuilt loops, a handler's scan for its copy, a test's read of one -- sees
// the same identities the render did, which a counter beside the loop would
// not have given them.
//
// A loop over constants is keyed by position, since no element of it moves.
//
// A loop whose element is bound by `&` is left as it is: its element is a
// place in the list, which a record's field is not. Its copies sharing a
// `key()` share it.
var passLoopIdentity = pass{
	name:    "LoopIdentity",
	enabled: func(Features) bool { return true },
	apply:   lowerLoopIdentity,
}

func lowerLoopIdentity(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	st := &loopIdentityState{pkg: pkg, fixed: map[ir.Symbol]bool{}}
	for _, c := range pkg.Components {
		st.stmts(c.Stmts)
		for _, fn := range c.Funcs {
			if fn != nil {
				st.stmts(fn.Block)
			}
		}
	}
	for _, fn := range pkg.Funcs {
		if fn != nil {
			st.stmts(fn.Block)
		}
	}
	st.stmts(pkg.Body)
	pkg.Funcs = append(pkg.Funcs, st.added...)
	return nil
}

type loopIdentityState struct {
	pkg   *ir.Package
	added []*ir.Func
	// base is how many of the functions the package held before this walk.
	base int
	// blanks is how many loops bound to `_` this walk has named.
	blanks int
	// fixed is the elements of the loops over constants.
	fixed map[ir.Symbol]bool
}

// identifiedPrefix names the function a keyed loop's records come from.
const identifiedPrefix = "__identified"

// identified reports whether fs already walks its records.
func identified(pkg *ir.Package, fs *ir.For) bool {
	call, ok := fs.Iter.(*ir.Call)
	return ok && !call.Func.IsNil() && strings.HasPrefix(call.Func.In(pkg).Name, identifiedPrefix)
}

// bindLoopIdentities is passLoopIdentity for stmts, a generic component's body
// just spliced or copied at the types its call site bound: a loop over a type
// parameter's values has its element's type only now, and with it the
// identity its copies are told apart by. A body spliced at another
// component's parameters is left for that one's splice.
func bindLoopIdentities(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	if pkg == nil {
		return stmts
	}
	st := &loopIdentityState{pkg: pkg, fixed: map[ir.Symbol]bool{}}
	for _, fn := range pkg.Funcs {
		if fn != nil && strings.HasPrefix(fn.Name, identifiedPrefix) {
			st.base++
		}
	}
	st.stmts(stmts)
	pkg.Funcs = append(pkg.Funcs, st.added...)
	return stmts
}

func (st *loopIdentityState) stmts(stmts []ir.Stmt) {
	_ = ir.Walk(stmts, func(n ir.Node) error {
		if fs, ok := n.(*ir.For); ok {
			st.loop(fs)
		}
		return nil
	})
}

// nameBlank names the element of a loop bound to `_` where the loop's identity
// reads it.
func (st *loopIdentityState) nameBlank(fs *ir.For) {
	name, sym := &fs.Key, &fs.KeySym
	if fs.Value != "" {
		name, sym = &fs.Value, &fs.ValueSym
	}
	if *name != "_" || *sym == nil || fs.Identity == nil {
		return
	}
	named := &ir.LoopVar{Name: fmt.Sprintf("__each%d_%d", st.base, st.blanks), Type: (*sym).Type}
	st.blanks++
	fs.Identity = renameInExpr(st.pkg, fs.Identity, map[ir.Symbol]string{*sym: named.Name}, map[ir.Symbol]ir.Symbol{*sym: named})
	*name, *sym = named.Name, named
}

// loop rewrites fs to walk its records, where it is a keyed loop over a list.
func (st *loopIdentityState) loop(fs *ir.For) {
	if identified(st.pkg, fs) {
		return
	}
	if fs.Iter != nil && ir.ReadsAlikeBut(fs.Iter, st.fixed) {
		fs.Identity = nil
		for _, v := range []*ir.LoopVar{fs.KeySym, fs.ValueSym} {
			if v != nil {
				st.fixed[v] = true
			}
		}
		return
	}
	st.nameBlank(fs)
	// A loop a generic component wrote over its T asks the library's
	// identity builtin, answered once the body is spliced at the caller's
	// type (bindLoopIdentities); until then the loop is left as it is. A type
	// with none answers the same for every element, and the loop is keyed by
	// position.
	if call, ok := fs.Identity.(*ir.Call); ok && !call.Func.IsNil() && call.Func.In(st.pkg).Builtin == ir.BuiltinIdentity {
		if st.pkg.Symbols == nil {
			return
		}
		id, ok := ir.IdentityCall(st.pkg, st.pkg.Symbols.Root, call)
		if !ok {
			return
		}
		fs.Identity = id
	}
	if lit, ok := fs.Identity.(*ir.Literal); ok && lit.Value == ir.IdentifiedByPosition {
		fs.Identity = nil
	}
	if fs.Identity == nil || fs.RefElem || fs.Iter == nil || fs.ValueSym == nil && fs.Value == "_" {
		return
	}
	list := fs.Iter.ExprType()
	if list == nil || list.Kind != ir.TypeList || len(list.Elems) != 1 || list.HasTypeParam() {
		return
	}
	elemSym := fs.KeySym
	if fs.ValueSym != nil {
		elemSym = fs.ValueSym
	}
	if elemSym == nil {
		return
	}
	elemT := list.Elems[0]
	fn := st.shared(fs, elemSym, elemT)
	if fn == nil {
		fn = st.identified(fs, elemSym, elemT)
	}
	recT := fn.Return.Elems[0]

	// The record takes the element's name, which is what an error about the
	// loop's variable says and what the emitted loop reads: `it.elem`.
	rec := &ir.LoopVar{Name: elemSym.Name, Type: recT}
	recRef := func() *ir.Ident { return &ir.Ident{Name: rec.Name, Type: recT, Sym: ir.SymRef(rec), Synthesized: true} }
	field := func(name string, t *ir.Type) ir.Expr {
		return &ir.Select{Type: t, Operand: recRef(), Field: name}
	}
	readsElem := func(nd ir.Node) (ir.Node, error) {
		if id, ok := nd.(*ir.Ident); ok && id.Sym.In(st.pkg) == ir.Symbol(elemSym) {
			return field(ir.IdentifiedElem, id.Type), nil
		}
		return nd, nil
	}
	_ = ir.Rewrite(fs.Body, readsElem)
	_ = ir.Rewrite(fs.Else, readsElem)

	fs.Iter = &ir.Call{Type: ir.ListOf(recT), Func: ir.RefTo(fn), Args: []ir.CallArg{{Value: fs.Iter}}}
	fs.ElemType = recT
	if fs.ValueSym != nil {
		fs.Value, fs.ValueSym = rec.Name, rec
	} else {
		fs.Key, fs.KeySym = rec.Name, rec
	}
	fs.Identity = field("id", ir.TypString)
}

// shared is the function an earlier loop over the same elements by the same
// identity declared, or nil.
func (st *loopIdentityState) shared(fs *ir.For, elemSym *ir.LoopVar, elemT *ir.Type) *ir.Func {
	for _, fn := range slices.Concat(st.pkg.Funcs, st.added) {
		if fn == nil || !strings.HasPrefix(fn.Name, identifiedPrefix) || !fn.Params[0].Type.Elems[0].Equal(elemT) {
			continue
		}
		x, identity := identityRead(fn)
		if x == nil {
			continue
		}
		own := renameInExpr(st.pkg, deepCloneExpr(fs.Identity), map[ir.Symbol]string{elemSym: x.Name}, map[ir.Symbol]ir.Symbol{elemSym: x})
		if sameKey(st.pkg, own, identity) {
			return fn
		}
	}
	return nil
}

// identityRead is the element fn, an __identifiedN, walks and the identity it
// reads of it, or nil where a later pass rewrote the function.
func identityRead(fn *ir.Func) (*ir.LoopVar, ir.Expr) {
	for _, s := range fn.Block {
		loop, ok := s.(*ir.For)
		if !ok || len(loop.Body) == 0 {
			continue
		}
		id, ok := loop.Body[0].(*ir.LocalVar)
		if !ok {
			return nil, nil
		}
		doubled, ok := id.Init.(*ir.Call)
		if !ok || len(doubled.Args) != 3 {
			return nil, nil
		}
		return loop.KeySym, doubled.Args[0].Value
	}
	return nil, nil
}

// identified declares the function a keyed loop's records come from:
//
//	func __identifiedN(__xs list[T]) list[{id string, elem T}] {
//	    var __seen map[string, int] = {}
//	    var __out list[{id string, elem T}] = []
//	    for var __x = __xs {
//	        var __id = <the loop's identity of __x>.replace("#", "##")
//	        var __n = __seen.get(__id, 0)
//	        __seen[__id] = __n + 1
//	        if __n > 0 { __id = __id + "#" + string(__n) }
//	        __out.push({id = __id, elem = __x})
//	    }
//	    return __out
//	}
//
// A repeat is suffixed `#n`, and every identity has its own `#`s doubled
// first, so no suffix spells another element's identity: undoubled, `["a",
// "a", "a#1"]` handed out `a#1` twice, and the two copies shared their cells.
// The interpreter names repeats the same way (interp.iterationID).
//
// Its names are the compiler's, so a golden's line about a program's own
// `n` reads none of them.
func (st *loopIdentityState) identified(fs *ir.For, elemSym *ir.LoopVar, elemT *ir.Type) *ir.Func {
	def := &ir.StructDef{Anon: true, Fields: []*ir.StructField{
		{Name: "id", Type: ir.TypString},
		{Name: ir.IdentifiedElem, Type: elemT},
	}}
	recT := def.SymType()
	n := st.base + len(st.added)
	listT := ir.ListOf(elemT)
	outT := ir.ListOf(recT)
	seenT := ir.MapOf(ir.TypString, ir.TypInt)

	xs := &ir.Param{Name: "__xs", Type: listT}
	x := &ir.LoopVar{Name: "__x", Type: elemT}
	seen := &ir.Var{Name: "__seen", Type: seenT, Synthesized: true}
	out := &ir.Var{Name: "__out", Type: outT, Synthesized: true}
	id := &ir.Var{Name: "__id", Type: ir.TypString, Synthesized: true}
	count := &ir.Var{Name: "__n", Type: ir.TypInt, Synthesized: true}
	xRef := func() *ir.Ident { return &ir.Ident{Name: x.Name, Type: elemT, Sym: ir.SymRef(x), Synthesized: true} }

	identity := renameInExpr(st.pkg, deepCloneExpr(fs.Identity), map[ir.Symbol]string{elemSym: x.Name}, map[ir.Symbol]ir.Symbol{elemSym: x})
	body := []ir.Stmt{
		&ir.LocalVar{Name: id.Name, Type: ir.TypString, Sym: id, Init: &ir.Call{
			Type: ir.TypString,
			Func: ir.RefTo(ir.IntrinsicMethod("replace", "string.replace", ir.TypString, ir.TypString)),
			Args: []ir.CallArg{{Value: identity}, {Value: stringLit("#")}, {Value: stringLit("##")}},
		}},
		&ir.LocalVar{Name: count.Name, Type: ir.TypInt, Sym: count, Init: callMapGet(varRef(seen), varRef(id), intLiteralLit(0), ir.TypInt)},
		&ir.Assign{
			Target: &ir.Index{Type: ir.TypInt, Operand: varRef(seen), Idx: varRef(id)},
			Op:     ast.AssignSet,
			Value:  &ir.Binary{Type: ir.TypInt, Op: ast.BinAdd, Left: varRef(count), Right: intLiteralLit(1)},
		},
		&ir.If{
			Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinGt, Left: varRef(count), Right: intLiteralLit(0)},
			Body: []ir.Stmt{&ir.Assign{
				Target: varRef(id),
				Op:     ast.AssignSet,
				Value: &ir.Binary{Type: ir.TypString, Op: ast.BinAdd,
					Left:  &ir.Binary{Type: ir.TypString, Op: ast.BinAdd, Left: varRef(id), Right: stringLit("#")},
					Right: &ir.Conversion{Type: ir.TypString, Operand: varRef(count)}},
			}},
		},
		callListPush(varRef(out), &ir.StructLit{Type: recT, Def: ir.RefTo(def), Fields: []ir.FieldInit{
			{Name: "id", Value: varRef(id)},
			{Name: ir.IdentifiedElem, Value: xRef()},
		}}, recT),
	}
	fn := &ir.Func{
		Pkg:    st.pkg,
		Name:   fmt.Sprintf("%s%d", identifiedPrefix, n),
		Params: []*ir.Param{xs},
		Return: outT,
		Purity: ir.PurityPure,
		// An ordinary function, not a synthesized one: fyne and gtk4 emit a
		// synthesized package func as a render slot's, which returns nothing.
		Block: []ir.Stmt{
			&ir.LocalVar{Name: seen.Name, Type: seenT, Sym: seen, Init: &ir.MapLitIR{Type: seenT}},
			&ir.LocalVar{Name: out.Name, Type: outT, Sym: out, Init: &ir.ListLit{Type: outT}},
			&ir.For{
				Key:      x.Name,
				KeySym:   x,
				Iter:     &ir.Ident{Name: xs.Name, Type: listT, Sym: ir.SymRef(xs), Synthesized: true},
				ElemType: elemT,
				Body:     body,
			},
			&ir.Return{Value: varRef(out)},
		},
	}
	st.added = append(st.added, fn)
	return fn
}
