package lower

import (
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A slot places its children instead of rebuilding them, where the platform's
// container can put a child at a position.
//
// Without that, a re-render removes every child and appends them all back. It
// is correct and it is what every target still does by default, but it detaches
// and reattaches nodes that did not move -- so focus, selection and scroll go
// with them, and appending one row to a list of a hundred touches a hundred and
// one nodes.
//
// With it the render only lists the nodes the slot now holds, and one func the
// package keeps per kind of container (placeFunc) walks that order against the
// one the parent already has.
type slotPlacement struct {
	// prev is the order the parent held when the render began, and slot is the
	// order it is being given. Both are node handles.
	prev *ir.Var
	slot *ir.Var
	// parent is the container being placed into.
	parent *ir.Ident
	// anchor is the hidden node the slot keeps in parent, which an entry past
	// the old ones goes before, where the platform declares one
	// (#[gen.protocol(anchor)]); nil otherwise, and such an entry goes last.
	anchor   *ir.Var
	anchorOp *ir.Func
}

// newSlotPlacement is the placement state for one slot render, or nil when the
// target cannot place a child and the caller should keep rebuilding.
func (st *reactivityState) newSlotPlacement(slotID string, slotVar *ir.Var, parent *ir.Ident) *slotPlacement {
	if !st.caps.placesSlots() {
		return nil
	}
	sp := &slotPlacement{
		prev:   &ir.Var{Name: "__placed", Type: slotVar.Type, Synthesized: true},
		slot:   slotVar,
		parent: parent,
	}
	// A slot rendering into a container it shares keeps its place there: one
	// emptied and filled again went after every node written below it.
	if st.caps.platform != nil && st.caps.platform.Op(ir.ProtocolAnchor) != nil {
		sp.anchor = &ir.Var{Name: "__anchor" + strings.TrimPrefix(slotID, ir.SlotVarPrefix), Type: slotVar.Type.Elems[0], Synthesized: true}
		st.owner.addVar(sp.anchor)
		if o, ok := st.owner.(compOwner); ok {
			st.anchors[o.c] = append(st.anchors[o.c], sp.anchor)
		}
		sp.anchorOp = nodeOpFunc(ir.NodeOpSlotAnchor)
	}
	return sp
}

// open records the order the parent already holds.
func (sp *slotPlacement) open() []ir.Stmt {
	var keep []ir.Stmt
	if sp.anchor != nil {
		keep = append(keep, &ir.CallStmt{Call: &ir.Call{
			Type: ir.TypVoid,
			Func: ir.RefTo(sp.anchorOp),
			Args: []ir.CallArg{{Value: ir.CloneExprSharingDecls(sp.parent)}, {Value: varRef(sp.anchor)}},
		}})
	}
	return append(keep,
		&ir.LocalVar{Name: sp.prev.Name, Type: sp.prev.Type, Sym: sp.prev, Init: varRef(sp.slot)},
		&ir.Assign{Target: varRef(sp.slot), Op: ast.AssignSet, Value: &ir.ListLit{Type: sp.slot.Type}},
	)
}

// closeSlotPlacement gives the parent the order the render listed.
func (st *reactivityState) closeSlotPlacement(sp *slotPlacement) []ir.Stmt {
	args := []ir.CallArg{{Value: ir.CloneExprSharingDecls(sp.parent)}, {Value: varRef(sp.prev)}, {Value: varRef(sp.slot)}}
	if st.caps.PlaceSlot {
		return []ir.Stmt{&ir.CallStmt{Call: &ir.Call{
			Type: ir.TypVoid,
			Func: ir.RefTo(st.intrinsics[ir.NodeOpPlaceSlot]),
			Args: args,
		}}}
	}
	if sp.anchor != nil {
		args = append(args, ir.CallArg{Value: varRef(sp.anchor)})
	}
	return []ir.Stmt{&ir.CallStmt{Call: &ir.Call{
		Type: ir.TypVoid,
		Func: ir.RefTo(st.placeFunc(sp)),
		Args: args,
	}}}
}

// placeKey is what decides a placeFunc's body: the container, whose protocol
// its ops are, and what the lists hold.
type placeKey struct {
	parent ir.Ref[ir.Symbol]
	elem   ir.Ref[ir.Symbol]
	anchor bool
}

// placeFunc is the package's func giving a container of sp's kind the entries
// of a slot in order:
//
//	func __place(parent, prev, next, anchor) {
//	    var i = 0
//	    for n in next {
//	        var before = anchor
//	        if i < prev.length() { before = prev[i] }
//	        if before == n { i = i + 1 } else { insertBefore(parent, n, before) }
//	    }
//	    for e in prev { if next.indexOf(e) < 0 { remove(parent, e) } }
//	}
//
// The cursor stays put on a mismatch because the old node there has not been
// matched yet; the next one listed may well be it. Appending is then one
// operation -- every existing row matches, the cursor reaches the end, and the
// new row goes before the anchor, or before nothing, which the protocol defines
// as the end. Inserting at the front is also one.
func (st *reactivityState) placeFunc(sp *slotPlacement) *ir.Func {
	elem := sp.prev.Type.Elems[0]
	name := "__place"
	key := placeKey{elem: elem.Decl, anchor: sp.anchor != nil}
	// A target that places a child itself does it one way for every parent.
	if comp, ok := sp.parent.Type.Decl.In(st.pkg).(*ir.Component); ok && st.caps.Placement {
		key.parent = sp.parent.Type.Decl
		name += "In" + upperFirst(comp.Name)
	}
	if fn := st.places[key]; fn != nil {
		return fn
	}
	if slices.ContainsFunc(st.pkg.Funcs, func(f *ir.Func) bool { return f.Name == name }) {
		name += strconv.Itoa(len(st.places))
	}
	parent := &ir.Param{Name: sp.parent.Name, Type: sp.parent.Type}
	prev := &ir.Param{Name: "prev", Type: sp.prev.Type}
	next := &ir.Param{Name: "next", Type: sp.prev.Type}
	params := []*ir.Param{parent, prev, next}
	node := func(v ir.Symbol, name string) *ir.Ident {
		return &ir.Ident{Name: name, Type: elem, IsElementRef: true, Sym: ir.RefTo(v), Synthesized: true}
	}
	param := func(p *ir.Param) *ir.Ident {
		return &ir.Ident{Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}
	}
	parentRef := func() *ir.Ident {
		id := param(parent)
		id.IsElementRef = true
		return id
	}

	// The ref answers both questions at once. In range it is the old node at
	// the cursor, so matching it means the node is already there; out of range
	// it is the anchor or null, and a node listed is neither.
	i := &ir.Var{Name: "i", Type: ir.TypInt, Synthesized: true}
	before := &ir.Var{Name: "before", Type: elem, Synthesized: true}
	var end, old ir.Expr = nil, &ir.Index{Type: elem, Operand: param(prev), Idx: varRef(i)}
	if sp.anchor != nil {
		anchor := &ir.Param{Name: "anchor", Type: elem}
		params = append(params, anchor)
		end = param(anchor)
	} else {
		before.Type = ir.OptionOf(elem)
		end = &ir.Literal{Type: ir.TypNull}
		// Wrapped as the option it is assigned to, which a language holding
		// an option as a struct of its own (C) writes.
		old = &ir.Conversion{Type: before.Type, Operand: old}
	}
	n := &ir.LoopVar{Name: "n", Type: elem}
	e := &ir.LoopVar{Name: "e", Type: elem}
	fn := &ir.Func{
		Name:        name,
		Params:      params,
		Return:      ir.TypVoid,
		Synthesized: true,
		Block: []ir.Stmt{
			&ir.LocalVar{Name: i.Name, Type: i.Type, Sym: i, Init: intLiteralLit(0)},
			&ir.For{Key: n.Name, KeySym: n, Iter: param(next), ElemType: elem, Body: []ir.Stmt{
				&ir.LocalVar{Name: before.Name, Type: before.Type, Sym: before, Init: end},
				&ir.If{
					Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: varRef(i), Right: callListLength(param(prev))},
					Body: []ir.Stmt{&ir.Assign{Target: varRef(before), Op: ast.AssignSet, Value: old}},
				},
				&ir.If{
					Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinEq, Left: varRef(before), Right: node(n, n.Name)},
					Body: []ir.Stmt{&ir.Assign{
						Target: varRef(i),
						Op:     ast.AssignSet,
						Value:  &ir.Binary{Type: ir.TypInt, Op: ast.BinAdd, Left: varRef(i), Right: intLiteralLit(1)},
					}},
					Else: []ir.Stmt{&ir.CallStmt{Call: &ir.Call{
						Type: ir.TypVoid,
						Func: ir.RefTo(st.intrinsics[ir.NodeOpInsertBefore]),
						Args: []ir.CallArg{{Value: parentRef()}, {Value: node(n, n.Name)}, {Value: varRef(before)}},
					}}},
				},
			}},
			&ir.For{Key: e.Name, KeySym: e, Iter: param(prev), ElemType: elem, Body: []ir.Stmt{&ir.If{
				Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: callListIndexOf(param(next), node(e, e.Name)), Right: intLiteralLit(0)},
				Body: []ir.Stmt{st.childOp(ir.ProtocolRemove, parentRef(), node(e, e.Name))},
			}}},
		},
	}
	st.places[key] = fn
	st.pkg.Funcs = append(st.pkg.Funcs, fn)
	return fn
}

// callListIndexOf builds `xs.indexOf(item)`. The derived `contains` is SNGL
// source rather than an intrinsic, and by this pass there is nothing left to
// inline it from.
func callListIndexOf(xs, item ir.Expr) *ir.Call {
	return &ir.Call{
		Type: ir.TypInt,
		Func: ir.RefTo(ir.IntrinsicMethod("indexOf", "list.indexOf", xs.ExprType(), ir.TypInt)),
		Args: []ir.CallArg{{Value: xs}, {Value: item}},
	}
}
