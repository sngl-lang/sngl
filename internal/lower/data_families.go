package lower

import (
	"fmt"
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// DataFamilies builds, at each call site, the list a data family's slot is
// read as (ir.Component.Data, ir.SlotDecl.Values), and drops the population it
// was written as. What a caller writes is members, and `if`s, `for`s and
// components that compose members; what the container is handed is the
// records those render, in order, bound to the slot's prop like any other
// argument -- so reactivity, a component built at run time, the interpreter
// and every backend read it as the prop it is.
//
// A component composing members is spliced first, which is what puts the
// members where the list can be read off them: a composition is how members
// got there, not a member. One with state of its own is refused, since it is
// spliced away.
//
// It runs on checked IR ahead of the first optimize, which would otherwise
// fold an unwritten prop to its empty default, and ahead of the interpreter.
// analyze, when non-nil, gives a lambda it synthesizes its reads and purity.
// Of an imported package it reads only the components reach holds; a nil reach
// holds every one.
//
// A record of a family that declares content (ir.Component.ContentSlot) is
// numbered, ir.RecordID, and what it was written with is not dropped: it
// becomes a branch of the population of the content slot the container was
// given (ir.SlotDecl.Shows), chosen by the number of the record the container
// hands it -- the shape navigation gives a page's content under
// `if pages.current.id == N`. Numbers are unique across the run, so a
// container forwarding another's records hands what it cannot show on to the
// content slot of the component the population was written in.
func DataFamilies(pkg *ir.Package, reach *ir.Reached, analyze func(owner *ir.Component, fn *ir.Func)) error {
	if pkg == nil {
		return nil
	}
	// A population may be written in any package the program renders from --
	// an md: document's tables, a library body -- and each is spliced into
	// the program only later, so every package the import closure reaches is
	// read here. A package read before is left as it was: the population has
	// been consumed and the prop written.
	d := &dataFamilies{pkg: pkg, analyze: analyze}
	seen := map[*ir.Package]bool{}
	var visit func(p *ir.Package)
	visit = func(p *ir.Package) {
		if p == nil || seen[p] || d.err != nil {
			return
		}
		seen[p] = true
		for _, o := range ir.Owners(p) {
			if p != pkg && o.Comp != nil && !reach.Has(o.Comp) {
				continue
			}
			d.owner = o.Comp
			d.walk(*o.Body)
			if d.err != nil {
				return
			}
		}
		for _, imp := range p.Imports {
			visit(imp.Pkg)
		}
	}
	visit(pkg)
	return d.err
}

type dataFamilies struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	owner   *ir.Component
	analyze func(owner *ir.Component, fn *ir.Func)
	err     error
	// nextID numbers the records written with content, and contents is,
	// per family, what each record of the node being read was written with.
	nextID   int
	contents map[*ir.Component][]recordContent
	// forwards is each family whose records the node being read is handed
	// from a data slot of the component it is written in.
	forwards map[*ir.Component]bool
	// loops is the `for`s among records around the member being read.
	loops []*ir.For
	// rec is the record type of the data slot being read.
	rec *ir.Type
}

// recordContent is what one record was written with, its number, and the
// names its population gave what the content binds.
type recordContent struct {
	id     int
	body   []ir.Stmt
	params []*ir.Param
}

func (d *dataFamilies) walk(stmts []ir.Stmt) {
	for _, s := range stmts {
		if d.err != nil {
			return
		}
		if n, ok := s.(*ir.NodeInst); ok {
			d.node(n)
		}
		for _, b := range ir.ViewBlocks(s) {
			d.walk(*b)
		}
	}
}

// node binds each of n's data slots to the list its population renders.
func (d *dataFamilies) node(n *ir.NodeInst) {
	if n.Component.In(d.pkg) == nil {
		return
	}
	outer, outerFwd := d.contents, d.forwards
	d.contents, d.forwards = map[*ir.Component][]recordContent{}, map[*ir.Component]bool{}
	defer func() { d.contents, d.forwards = outer, outerFwd }()
	for _, slot := range n.Component.In(d.pkg).Slots {
		if slot.Values == nil {
			continue
		}
		if list := d.slotList(n, slot, 0); list != nil {
			n.Props = append(n.Props, ir.Arg{Name: slot.Name, Value: list})
		}
	}
	for _, slot := range n.Component.In(d.pkg).Slots {
		if slot.Shows != nil {
			d.populateContent(n, slot)
		}
	}
}

// populateContent writes the population of n's content slot: a branch per
// record written with content, on the record's number, and where n is handed
// records it forwards, an insertion of the content slot of the component it is
// written in for the rest.
func (d *dataFamilies) populateContent(n *ir.NodeInst, slot *ir.SlotDecl) {
	fam := slot.Params[0].Type.Decl.In(d.pkg).(*ir.StructDef).RecordOf.In(d.pkg)
	contents := d.contents[fam]
	var rest []ir.Stmt
	r := &ir.Param{Name: "__record", Type: slot.Params[0].Type}
	// What the content binds, which each record's population named for
	// itself: one population stands for them all, so each branch reads these.
	params := []*ir.Param{r}
	for i, p := range slot.Params[1:] {
		params = append(params, &ir.Param{Name: "__arg" + strconv.Itoa(i), Type: p.Type})
	}
	if d.forwards[fam] && d.owner != nil {
		for _, os := range d.owner.Slots {
			if os.Shows == slot.Shows {
				args := make([]ir.Expr, len(params))
				for i, p := range params {
					args[i] = &ir.Ident{Name: p.Name, Type: p.Type, Sym: ir.SymRef(p)}
				}
				rest = []ir.Stmt{&ir.SlotInst{Name: os.Name, Decl: os, Args: args}}
			}
		}
	}
	if len(contents) == 0 && len(rest) == 0 {
		return
	}
	body := rest
	for _, c := range slices.Backward(contents) {
		for i, p := range c.params {
			if i+1 < len(params) {
				rebind(d.pkg, c.body, p, params[i+1])
			}
		}

		cond := &ir.Binary{
			Type:  ir.TypBool,
			Op:    ast.BinEq,
			Left:  &ir.Select{Type: ir.TypInt, Operand: &ir.Ident{Name: r.Name, Type: r.Type, Sym: ir.SymRef(r)}, Field: ir.RecordID},
			Right: &ir.Literal{Type: ir.TypInt, Value: strconv.Itoa(c.id)},
		}
		body = []ir.Stmt{&ir.If{Cond: cond, Body: c.body, Else: body}}
	}
	if n.Slots == nil {
		n.Slots = map[string]*ir.SlotContent{}
	}
	n.Slots[slot.Name] = &ir.SlotContent{Params: params, Body: body}
}

// takePopulation removes from n what its call site wrote in slot, and
// returns it: the bare children for a rest slot and the population written by
// name.
func takePopulation(n *ir.NodeInst, slot *ir.SlotDecl) []ir.Stmt {
	var pop []ir.Stmt
	if slot.Rest {
		pop, n.Children = n.Children, nil
	}
	if sc := n.Slots[slot.Name]; sc != nil {
		pop = append(pop, sc.Body...)
		delete(n.Slots, slot.Name)
	}
	return pop
}

// slotList is the list of records n's population of the data slot renders,
// or nil where the call site gave the list itself.
func (d *dataFamilies) slotList(n *ir.NodeInst, slot *ir.SlotDecl, depth int) ir.Expr {
	pop := takePopulation(n, slot)
	if n.Prop(slot.Name) != nil {
		if len(pop) > 0 {
			d.fail(n, "%s is given %q twice: as a list and as the members written in it", n.Component.In(d.pkg).Name, slot.Name)
		}
		return nil
	}
	outer := d.rec
	d.rec = slot.Values.Holds().Elems[0]
	if len(n.TypeArgs) == len(n.Component.In(d.pkg).TypeParams) && len(n.TypeArgs) > 0 {
		bindings := make(map[string]*ir.Type, len(n.TypeArgs))
		for i, tp := range n.Component.In(d.pkg).TypeParams {
			bindings[tp.Name] = n.TypeArgs[i]
		}
		d.rec = d.rec.Substitute(bindings)
	}
	// The family is read off a type, which names the checked declaration
	// where the slot is a shared component's, so it is read under the build:
	// the members are compared as the build holds them.
	elems := d.elems(ir.TypeFamily(d.pkg, slot.Content), pop, depth)
	rec := d.rec
	d.rec = outer
	if d.err != nil {
		return nil
	}
	return &ir.ListLit{Type: ir.ListOf(rec), Elems: elems}
}

// maxComposeDepth bounds a composition of members that renders a composition,
// which only one rendering itself reaches.
const maxComposeDepth = 16

// elems is the list elements a population renders: a record per member, and
// a spread for what an `if`, a `for` or a forwarded data slot renders.
func (d *dataFamilies) elems(fam *ir.Component, stmts []ir.Stmt, depth int) []ir.Expr {
	var out []ir.Expr
	list := ir.ListOf(d.recordType(fam))
	for _, s := range stmts {
		if d.err != nil {
			return nil
		}
		switch n := s.(type) {
		case *ir.NodeInst:
			c := n.Component.In(d.pkg)
			switch {
			case c == fam:
				if depth > maxComposeDepth {
					d.fail(n, "%s nests records deeper than %d", fam.Name, maxComposeDepth)
					return nil
				}
				out = append(out, d.record(fam, n, depth))
			case c != nil && c.Family.In(d.pkg) == fam && !c.Bodyless:
				if depth > maxComposeDepth {
					d.fail(n, "%s renders itself among the records of %s", c.Name, fam.Name)
					return nil
				}
				if len(c.Vars) > 0 || len(c.Funcs) > 0 {
					d.fail(n, "%s composes members of %s, which are read as a value: what composes them keeps no state of its own", c.Name, fam.Name)
					return nil
				}
				out = append(out, d.elems(fam, d.composed(c, n, depth), depth+1)...)
			default:
				d.fail(n, "%s is not a %s", n.Name, fam.Name)
			}
		case *ir.SlotInst:
			// A data slot of the component the population was written in,
			// forwarded: its list, spread where it stands.
			decl := n.Decl
			if decl == nil && d.owner != nil {
				for _, sl := range d.owner.Slots {
					if sl.Name == n.Name {
						decl = sl
					}
				}
			}
			if decl == nil || decl.Values == nil {
				d.fail(n, "slot %s holds no members of %s to read", n.Name, fam.Name)
				return nil
			}
			d.forwards[fam] = true
			out = append(out, &ir.Spread{Type: list, Operand: &ir.Ident{Name: decl.Values.Name, Type: list, Sym: ir.SymRef(decl.Values.Sym)}})
		case *ir.If:
			out = append(out, &ir.Spread{Type: list, Operand: &ir.Ternary{
				Type: list,
				Cond: n.Cond,
				Then: &ir.ListLit{Type: list, Elems: d.elems(fam, n.Body, depth)},
				Else: &ir.ListLit{Type: list, Elems: d.elems(fam, n.Else, depth)},
			}})
		case *ir.Match:
			// The chain it means, which reads the subject again per arm: a
			// population is a view, where the checker refused a subject that
			// writes state.
			out = append(out, d.elems(fam, n.Chain(), depth)...)
		case *ir.For:
			if e := d.loop(fam, n, depth); e != nil {
				out = append(out, e)
			}
		default:
			d.fail(s, "a population of %s holds records, and `if`s and `for`s around them", fam.Name)
		}
	}
	return out
}

// composed is the body of c, a component composing records, as n calls it.
// A data slot c forwards was read when c's own body was, into a reference to
// the slot's list, so it is bound to the list n's population renders; bound
// by name with c's props, it took the slot's empty default.
func (d *dataFamilies) composed(c *ir.Component, n *ir.NodeInst, depth int) []ir.Stmt {
	binds := pageBindings(c, n)
	var forwarded []*ir.SlotDecl
	for _, slot := range c.Slots {
		if slot.Values != nil && n.Prop(slot.Name) == nil {
			delete(binds, slot.Values.Name)
			forwarded = append(forwarded, slot)
		}
	}
	body := substituteParams(d.pkg, deepCloneStmts(c.Stmts), binds)
	body = substituteSlots(d.pkg, body, n)
	for _, slot := range forwarded {
		if !readsSym(d.pkg, body, slot.Values.Sym) {
			continue
		}
		list := d.slotList(n, slot, depth+1)
		if list == nil {
			return nil
		}
		body = newExprWalker(func(e ir.Expr) ir.Expr {
			if id, ok := e.(*ir.Ident); ok && id.Sym.In(d.pkg) == slot.Values.Sym {
				return deepCloneExpr(list)
			}
			return e
		}).stmts(body)
	}
	return body
}

// loop is what a `for` among members renders: a map over its iterable, and a
// filter before it where the body is a member under an `if`. A body of more
// than one member would map to a list of lists, which nothing flattens yet.
func (d *dataFamilies) loop(fam *ir.Component, fs *ir.For, depth int) ir.Expr {
	list := ir.ListOf(d.recordType(fam))
	if fs.Iter == nil || fs.Iter.ExprType() == nil || fs.Iter.ExprType().Kind != ir.TypeList ||
		fs.Value != "" || len(fs.Else) > 0 {
		d.fail(fs, "a `for` among the records of %s walks a list with one variable and no else", fam.Name)
		return nil
	}
	d.loops = append(d.loops, fs)
	body := d.elems(fam, fs.Body, depth)
	d.loops = d.loops[:len(d.loops)-1]
	if d.err != nil {
		return nil
	}
	var cond ir.Expr
	if len(body) == 1 {
		if sp, ok := body[0].(*ir.Spread); ok {
			if t, ok := sp.Operand.(*ir.Ternary); ok {
				then, _ := t.Then.(*ir.ListLit)
				els, _ := t.Else.(*ir.ListLit)
				if then != nil && els != nil && len(then.Elems) == 1 && len(els.Elems) == 0 {
					cond, body = t.Cond, then.Elems
				}
			}
		}
	}
	// A body rendering no member contributes no records, whatever the list
	// holds.
	if len(body) == 0 {
		return nil
	}
	if len(body) != 1 {
		d.fail(fs, "a `for` among the records of %s renders one member each time round", fam.Name)
		return nil
	}
	if _, spread := body[0].(*ir.Spread); spread {
		d.fail(fs, "a `for` among the records of %s renders one member each time round", fam.Name)
		return nil
	}
	iter := fs.Iter
	if cond != nil {
		iter = d.method(iter, "filter", fs.Iter.ExprType(), d.lambda(fs, cond, ir.TypBool))
	}
	return &ir.Spread{Type: list, Operand: d.method(iter, "map", list, d.lambda(fs, body[0], d.recordType(fam)))}
}

// lambda is `func(<loop variable>) => e`, e reading the loop's variable
// through the lambda's parameter.
func (d *dataFamilies) lambda(fs *ir.For, e ir.Expr, ret *ir.Type) *ir.Lambda {
	name := fs.Key
	if name == "" {
		name = "_"
	}
	param := &ir.Param{Name: name, Type: fs.ElemType}
	body := ir.CloneExprSharingDecls(e)
	if fs.KeySym != nil {
		body = newExprWalker(func(x ir.Expr) ir.Expr {
			if id, ok := x.(*ir.Ident); ok && id.Sym.In(d.pkg) == fs.KeySym {
				return &ir.Ident{Name: id.Name, Type: id.Type, Sym: ir.SymRef(param)}
			}
			return x
		}).expr(body)
	}
	fn := &ir.Func{Params: []*ir.Param{param}, Return: ret, Block: []ir.Stmt{&ir.Return{Value: body}}}
	if d.analyze != nil {
		d.analyze(d.owner, fn)
	}
	return &ir.Lambda{Type: &ir.Type{Kind: ir.TypeFunc, Sig: fn.FuncSig()}, Func: fn}
}

// method is a call of one of sngl:builtin's list methods on recv.
func (d *dataFamilies) method(recv ir.Expr, name string, ret *ir.Type, fn *ir.Lambda) ir.Expr {
	m, ok := ir.MemberOf(recv.ExprType().Decl.In(d.pkg), name)
	if !ok {
		panic(fmt.Sprintf("DataFamilies: list has no %s", name))
	}
	return &ir.Call{Type: ret, Func: ir.RefTo(m), Args: []ir.CallArg{{Value: recv}, {Value: fn}}}
}

// record is a data component's record: each of its props, as the call site
// wrote it or as its default, and each of its data slots, the list its
// population renders.
func (d *dataFamilies) record(fam *ir.Component, n *ir.NodeInst, depth int) ir.Expr {
	lit := &ir.StructLit{Type: d.recordType(fam), Def: ir.RefTo(fam.Record.In(d.pkg))}
	for _, fp := range fam.Props {
		if slot := fam.DataSlotOf(fp); slot != nil {
			if list := d.slotList(n, slot, depth+1); list != nil {
				lit.Fields = append(lit.Fields, ir.FieldInit{Name: fp.Name, Value: list})
				continue
			}
			if d.err != nil {
				return nil
			}
		}
		v := n.Prop(fp.Name)
		if v == nil && fp.Default != nil {
			v = ir.CloneExprSharingDecls(fp.Default)
		}
		if v == nil {
			continue
		}
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: fp.Name, Value: v})
	}
	for _, e := range fam.Events {
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: e.Name, Value: d.eventFunc(e, n)})
	}
	if cs := fam.ContentSlot(); cs != nil {
		id := d.nextID
		d.nextID++
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: ir.RecordID, Value: &ir.Literal{Type: ir.TypInt, Value: strconv.Itoa(id)}})
		var names []*ir.Param
		if sc := n.Slots[cs.Name]; sc != nil {
			names = sc.Params
		}
		body := takePopulation(n, cs)
		if v := d.readsLoopVar(body); v != "" {
			d.fail(n, "this %s is one record mapped over the `for` around it, so what it is written with is written once and cannot read %s; pass what differs as a prop of the %s", fam.Name, v, fam.Name)
			return nil
		}
		if len(body) > 0 {
			d.contents[fam] = append(d.contents[fam], recordContent{id: id, body: body, params: names})
		}
	}
	return lit
}

// readsLoopVar is the name of a variable of a `for` among records that body
// reads, or "". A record under one is a single record mapped over the list,
// so its content is written once and cannot see the element.
func (d *dataFamilies) readsLoopVar(body []ir.Stmt) string {
	if len(d.loops) == 0 {
		return ""
	}
	vars := map[ir.Symbol]bool{}
	for _, fs := range d.loops {
		if fs.KeySym != nil {
			vars[fs.KeySym] = true
		}
		if fs.ValueSym != nil {
			vars[fs.ValueSym] = true
		}
	}
	found := ""
	_ = ir.Walk(body, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && vars[id.Sym.In(d.pkg)] && found == "" {
			found = id.Name
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// eventFunc is what a record's event field holds: the handler n's call site
// wrote, as a function taking every parameter the event declares -- a handler
// may bind fewer -- or, where none was written, one that does nothing.
func (d *dataFamilies) eventFunc(e *ir.EventDecl, n *ir.NodeInst) *ir.Lambda {
	typ := ir.EventFuncType(e)
	fn := &ir.Func{}
	for _, h := range n.Handlers {
		if h.Name == e.Name && h.Func != nil {
			fn = h.Func
			break
		}
	}
	params := make([]*ir.Param, len(e.Params))
	for i, p := range e.Params {
		if i < len(fn.Params) {
			params[i] = fn.Params[i]
			continue
		}
		params[i] = &ir.Param{Name: fmt.Sprintf("__unbound%d", i), Type: p.Type}
	}
	fn.Params = params
	fn.Return = nil
	if d.analyze != nil {
		d.analyze(d.owner, fn)
	}
	return &ir.Lambda{Type: typ, Func: fn}
}

// recordType is the type of a record of fam in the slot being read: the
// slot's, which binds a generic record's parameters.
func (d *dataFamilies) recordType(fam *ir.Component) *ir.Type {
	if d.rec != nil && d.rec.Decl.In(d.pkg) == ir.Symbol(fam.Record.In(d.pkg)) {
		return d.rec
	}
	return &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(fam.Record.In(d.pkg))}
}

// fail records the first population of a data family the lowering cannot
// turn into records, at the position it was written. Each is a program that
// checked clean and a shape this lowering has no records for, so it is an
// ir.Declined, not a fault.
func (d *dataFamilies) fail(at any, format string, args ...any) {
	if d.err != nil {
		return
	}
	msg := fmt.Sprintf(format, args...)
	switch n := at.(type) {
	case *ir.NodeInst:
		d.err = ir.Decline("", "%s: %s", ir.NodePos(n), msg)
		return
	case *ir.For:
		if n.AST != nil {
			d.err = ir.Decline("", "%s: %s", n.AST.Pos, msg)
			return
		}
	case *ir.SlotInst:
		if n.AST != nil {
			d.err = ir.Decline("", "%s: %s", n.AST.Pos, msg)
			return
		}
	case ir.Stmt:
		if p := ir.StmtPos(n); p.IsValid() {
			d.err = ir.Decline("", "%s: %s", p, msg)
			return
		}
	}
	d.err = ir.Decline("", "%s", msg)
}
