package lower

import (
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// heldMounts holds the first settle of an instance built inside the page's
// first build until that build ends: its mount may patch a node of the page
// the build has not made yet, as golang.HoldMountsDuring says of fyne.
//
//	__building = true
//	…                                  // the build, each record's constructor
//	                                   // taking a ticket for its settle
//	__settleHeld()                     // every ticket in the order taken
//
// Each kind of record waits in a map of its own, since no language holds two
// in one list, and a record destroyed while it waits leaves it: a target that
// gives a destroyed record back would settle freed memory.
type heldMounts struct {
	building *ir.Var
	tickets  *ir.Var
	kinds    []heldKind
}

type heldKind struct {
	waiting *ir.Var
	typ     *ir.Type
	settle  *ir.Func
}

func newHeldMounts() *heldMounts {
	return &heldMounts{
		building: &ir.Var{Name: "__building", Type: ir.TypBool, Init: &ir.Literal{Type: ir.TypBool, Value: "false"}, Synthesized: true},
		tickets:  &ir.Var{Name: "__heldTickets", Type: ir.TypInt, Init: intLiteralLit(0), Synthesized: true},
	}
}

// heldMount is one record's part: the ticket it holds, and what it waits in.
type heldMount struct {
	held   *heldMounts
	kind   heldKind
	ticket *ir.Var
	at     int
}

// of is r's, or nil where its body settles nothing. The ticket is a var of
// the component's, so buildRecord makes it a field.
func (h *heldMounts) of(pkg *ir.Package, r *record) *heldMount {
	at := slices.IndexFunc(r.comp.Stmts, func(s ir.Stmt) bool { return isMount(pkg, s) })
	if at < 0 {
		return nil
	}
	mt := ir.MapOf(ir.TypString, r.typ)
	kind := heldKind{
		waiting: &ir.Var{Name: "__held_" + r.comp.Name, Type: mt, Init: &ir.MapLitIR{Type: mt}, Synthesized: true},
		typ:     r.typ,
		settle:  r.comp.Stmts[at].(*ir.CallStmt).Call.Func.In(pkg),
	}
	h.kinds = append(h.kinds, kind)
	ticket := &ir.Var{Name: "__ticket", Type: ir.TypString, Init: stringLit(""), Synthesized: true}
	r.comp.Vars = append(r.comp.Vars, ticket)
	return &heldMount{held: h, kind: kind, ticket: ticket, at: at}
}

func isMount(pkg *ir.Package, s ir.Stmt) bool {
	cs, ok := s.(*ir.CallStmt)
	return ok && cs.Call != nil && slices.Contains(pkg.Mounts, cs.Call.Func.In(pkg))
}

// hold replaces the settle in the constructor's stmts, where self is the
// record it builds.
func (m *heldMount) hold(stmts []ir.Stmt, self ir.Expr) {
	h := m.held
	stmts[m.at] = &ir.If{
		Cond: varRef(h.building),
		Body: []ir.Stmt{
			&ir.Assign{Target: varRef(h.tickets), Op: ast.AssignSet, Value: &ir.Binary{Type: ir.TypInt, Op: ast.BinAdd, Left: varRef(h.tickets), Right: intLiteralLit(1)}},
			&ir.Assign{Target: varRef(m.ticket), Op: ast.AssignSet, Value: &ir.Conversion{Type: ir.TypString, Operand: varRef(h.tickets)}},
			&ir.Assign{Target: &ir.Index{Type: m.kind.typ, Operand: varRef(m.kind.waiting), Idx: varRef(m.ticket)}, Op: ast.AssignSet, Value: self},
		},
		Else: []ir.Stmt{stmts[m.at]},
	}
}

// drop is what the record's destroy does first.
func (m *heldMount) drop(self ir.Expr) ir.Stmt {
	return callMapRemove(varRef(m.kind.waiting), &ir.Select{Type: ir.TypString, Operand: self, Field: m.ticket.Name})
}

// wrap brackets the package body, the page's own first settles included: the
// interpreter mounts a page before the instances it renders.
func (h *heldMounts) wrap(pkg *ir.Package) {
	if len(h.kinds) == 0 {
		return
	}
	setBuilding := func(v string) ir.Stmt {
		return &ir.Assign{Target: varRef(h.building), Op: ast.AssignSet, Value: &ir.Literal{Type: ir.TypBool, Value: v}}
	}
	at := &ir.Var{Name: "__at", Type: ir.TypInt, Synthesized: true}
	key := &ir.Var{Name: "__key", Type: ir.TypString, Synthesized: true}
	body := []ir.Stmt{
		&ir.Assign{Target: varRef(at), Op: ast.AssignSet, Value: &ir.Binary{Type: ir.TypInt, Op: ast.BinAdd, Left: varRef(at), Right: intLiteralLit(1)}},
		&ir.LocalVar{Name: key.Name, Type: key.Type, Sym: key, Init: &ir.Conversion{Type: ir.TypString, Operand: varRef(at)}},
	}
	pkg.Vars = append(pkg.Vars, h.building, h.tickets)
	for _, k := range h.kinds {
		pkg.Vars = append(pkg.Vars, k.waiting)
		inst := &ir.Var{Name: "__inst", Type: k.typ, Synthesized: true}
		body = append(body, &ir.If{
			Cond: callMapContains(varRef(k.waiting), varRef(key), k.typ),
			Body: []ir.Stmt{
				&ir.LocalVar{Name: inst.Name, Type: inst.Type, Sym: inst, Init: &ir.Index{Type: k.typ, Operand: varRef(k.waiting), Idx: varRef(key)}},
				callMapRemove(varRef(k.waiting), varRef(key)),
				&ir.CallStmt{Call: &ir.Call{Type: ir.TypVoid, Func: ir.RefTo(k.settle), Args: []ir.CallArg{{Value: varRef(inst)}}}},
			},
		})
	}
	settle := &ir.Func{Name: "__settleHeld", Return: ir.TypVoid, Synthesized: true, Purity: ir.PurityMutates, Block: []ir.Stmt{
		setBuilding("false"),
		&ir.LocalVar{Name: at.Name, Type: at.Type, Sym: at, Init: intLiteralLit(0)},
		&ir.For{Iter: &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: varRef(at), Right: varRef(h.tickets)}, Body: body},
	}}
	pkg.Funcs = append(pkg.Funcs, settle)

	pkg.Body = slices.Concat([]ir.Stmt{setBuilding("true")}, pkg.Body, []ir.Stmt{callOf(settle)})
}

func callMapRemove(m, key ir.Expr) ir.Stmt {
	return &ir.CallStmt{Call: &ir.Call{
		Type: ir.TypVoid,
		Func: ir.RefTo(ir.IntrinsicMethod("remove", "map.remove", m.ExprType(), nil)),
		Args: []ir.CallArg{{Value: m}, {Value: key}},
	}}
}
