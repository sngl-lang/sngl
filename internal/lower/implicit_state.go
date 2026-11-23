package lower

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passImplicitState gives a two-way prop the call site left unbound a cell of
// the instance's own (ir.UnboundProps).
//
// `checkbox #box(label="x")` becomes an instantiation of a component written
// for it,
//
//	component __checkbox_state0(__start_checked bool = false, label string) node {
//	    var checked = __start_checked
//	    checkbox #box(:checked=checked, label=label)
//	}
//
// which is the whole of the meaning: the cell starts from what the call gave
// the prop, the host's reports write it through the ordinary binding, and the
// instance is a component with a `var`. So the inliner does with it what it
// does with any such component -- splices it once where it is written, builds
// it at run time in a reactive position, keeps a cell per copy under a `for`
// where the target keeps no instance state -- and no backend is told.
//
// A read of the prop off the node's `#id` names the cell. The inliner repoints
// it at the copy it splices (repointCellReads), since the read sits outside
// the component the cell belongs to.
//
// One component per call site rather than per declaration, because the `#id`
// goes inside with the node: the handle is what a test reaches the widget
// through, and it must name the widget rather than the wrapper.
//
// A node under a `for` whose host holds a lifetime and no var -- an override
// pushing its value from an `effect` -- is wrapped too, with nothing unbound:
// the inliner builds the wrapper per copy (reactiveCtx.perCopy), where
// splicing the node gave every copy one effect and one handle. A host with a
// var is built per copy already. So is one deriving an owned value, which
// OwnedState makes a var and an effect of, under any branch as well as a
// loop: spliced there, the value was made where the owner was built, for a
// branch not yet shown and from what the branch guards (gtk4's `ui.remote`
// in the pokedex's form card).
//
// After PlatformExtensionBody, so an override body the program wrote is
// reached; before PropBindings, which lowers the binding this writes, and
// NodePropReads, which would otherwise answer the read with the value the call
// site wrote.
var passImplicitState = pass{
	name:    "ImplicitState",
	enabled: func(Features) bool { return true },
	apply:   lowerImplicitState,
}

func lowerImplicitState(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	st := &implicitState{pkg: pkg, reads: map[*ir.Var]map[string]*ir.Var{}, through: map[*ir.Component]map[string]*ir.Var{}}
	for _, o := range ir.Owners(pkg) {
		st.owner = o.Comp
		var hosted *ir.Component
		if o.Comp != nil {
			hosted = o.Comp.Family
		}
		if err := st.stmts(*o.Body, hosted, false, false); err != nil {
			return err
		}
	}
	pkg.Components = append(pkg.Components, st.made...)
	if len(st.reads) == 0 {
		return nil
	}
	return ir.Rewrite(pkg, func(n ir.Node) (ir.Node, error) {
		sel, ok := n.(*ir.Select)
		if !ok {
			return n, nil
		}
		h := handleThrough(sel.Operand, st.through)
		if h == nil {
			return n, nil
		}
		cell := st.reads[h][sel.Field]
		if cell == nil {
			return n, nil
		}
		return &ir.Ident{Name: cell.Name, Type: cell.Type, Sym: cell}, ir.SkipDir
	})
}

// hostReports is whether this target can write p of an instance of comp: a
// cell is what the host's reports land in, and a prop nothing reports needs
// none. Without one, the node stays a plain node -- static markup under a
// const `for` rather than a component built at run time.
//
// The host is what this target renders comp as, which by now is its
// override's body (passPlatformExtensionBody). A primitive is the host
// itself, and a bodyless declaration with no override is one this build
// cannot see into; both may report anything. Otherwise the body has to name
// the prop for a report to reach it -- read it, bind a primitive's prop to
// it, or name it in a descriptor, which is how bubbletea's `Widget.binds`
// says which handler writes which prop (`Bind{prop="selected"}`). A name
// matched rather than a symbol errs towards a cell, which is the safe side.
//
// Only asked of a node with no `#id`: a read of the prop through the handle
// names the cell, so a node something reads keeps one.
func hostReports(comp *ir.Component, p *ir.Prop) bool {
	if isPrimitiveComponent(comp) || len(comp.Stmts) == 0 {
		return true
	}
	named := false
	_ = ir.Walk(comp.Stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			named = x.Name == p.Name
		case *ir.Literal:
			named = x.Value == p.Name
		case *ir.NodeInst:
			named = slices.ContainsFunc(x.Bindings, func(b ir.PropBinding) bool { return b.PropName == p.Name })
		}
		if named {
			return ir.SkipAll
		}
		return nil
	})
	return named
}

// deadAtSite reports whether the body comp renders names p only where the call
// site n leaves it unreachable: under an `if`, a `&&` or a `?:` whose
// condition is false for the bool props n gives literally or leaves at a
// literal default -- a window's search state, which its override names only
// under `if searchable`, at a site that does not make it searchable. Such a
// prop needs no cell, so a site that does not use it renders as it did
// before the prop was declared. A prop the body never names is left to
// hostReports, and a read of the prop through a handle anywhere in pkg keeps
// the cell, a read being the cell's.
func deadAtSite(pkg *ir.Package, comp *ir.Component, n *ir.NodeInst, p *ir.Prop) bool {
	if isPrimitiveComponent(comp) || len(comp.Stmts) == 0 {
		return false
	}
	literal := func(name string) (bool, bool) {
		for _, a := range n.Props {
			if a.Name == name {
				lit, ok := a.Value.(*ir.Literal)
				if !ok || lit.Type == nil || lit.Type.Kind != ir.TypeBool {
					return false, false
				}
				return lit.Value == "true", true
			}
		}
		if slices.ContainsFunc(n.Bindings, func(b ir.PropBinding) bool { return b.PropName == name }) {
			return false, false
		}
		d := declaredPropOf(comp, name)
		if d == nil {
			return false, false
		}
		lit, ok := d.Default.(*ir.Literal)
		if !ok || lit.Type == nil || lit.Type.Kind != ir.TypeBool {
			return false, false
		}
		return lit.Value == "true", true
	}
	var falseAt func(e ir.Expr) bool
	falseAt = func(e ir.Expr) bool {
		switch x := e.(type) {
		case *ir.Ident:
			v, ok := literal(x.Name)
			return ok && !v
		case *ir.Literal:
			return x.Type != nil && x.Type.Kind == ir.TypeBool && x.Value == "false"
		case *ir.Binary:
			return x.Op == ast.BinAnd && (falseAt(x.Left) || falseAt(x.Right))
		}
		return false
	}
	named := false
	var visit func(n ir.Node) error
	visit = func(node ir.Node) error {
		switch x := node.(type) {
		case *ir.If:
			if falseAt(x.Cond) {
				_ = ir.Walk(x.Else, visit)
				return ir.SkipDir
			}
		case *ir.Binary:
			if x.Op == ast.BinAnd && falseAt(x.Left) {
				return ir.SkipDir
			}
		case *ir.Ternary:
			if falseAt(x.Cond) {
				_ = ir.Walk(x.Else, visit)
				return ir.SkipDir
			}
		case *ir.Ident:
			named = named || x.Name == p.Name
		case *ir.Literal:
			named = named || x.Value == p.Name
		case *ir.NodeInst:
			named = named || slices.ContainsFunc(x.Bindings, func(b ir.PropBinding) bool { return b.PropName == p.Name })
		}
		if named {
			return ir.SkipAll
		}
		return nil
	}
	_ = ir.Walk(comp.Stmts, visit)
	if named || !hostReports(comp, p) {
		// Named where it is live, or nowhere at all, which is hostReports'
		// to answer.
		return false
	}
	read := false
	_ = ir.Walk(pkg, func(node ir.Node) error {
		sel, ok := node.(*ir.Select)
		if !ok || sel.Field != p.Name {
			return nil
		}
		if t := typeOf(sel.Operand); t != nil {
			if c, ok := t.Decl.(*ir.Component); ok && c.Name == comp.Name {
				read = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return !read
}

// handleThrough is the node handle e names: the handle itself, or a select of
// it through an instance of the component that declares it -- a test's
// `c.box` -- whose read of `c.box.checked` is the same cell's.
func handleThrough(e ir.Expr, through map[*ir.Component]map[string]*ir.Var) *ir.Var {
	switch x := e.(type) {
	case *ir.Ident:
		if h, ok := x.Sym.(*ir.Var); ok {
			return h
		}
	case *ir.Select:
		if t := typeOf(x.Operand); t != nil {
			if c, ok := t.Decl.(*ir.Component); ok {
				return through[c][x.Field]
			}
		}
	}
	return nil
}

type implicitState struct {
	pkg  *ir.Package
	made []*ir.Component
	// owner is the component whose body is being walked, nil for any other
	// owner, and through each such component's wrapped handles by name.
	owner   *ir.Component
	through map[*ir.Component]map[string]*ir.Var
	// reads is each wrapped node's handle, and the cell behind each prop a
	// read of the handle names.
	reads map[*ir.Var]map[string]*ir.Var
}

// stmts wraps each node in stmts that leaves a two-way prop unbound, holds a
// lifetime under a `for` (inLoop), or derives an owned value under any
// branch or loop (inBranch). hosted is the family the position accepts,
// which a component taking the family it is placed in is a member of
// (rendersAsType).
func (st *implicitState) stmts(stmts []ir.Stmt, hosted *ir.Component, inLoop, inBranch bool) error {
	for i, s := range stmts {
		inner := hosted
		if n, ok := s.(*ir.NodeInst); ok {
			inner = hostedBy(handleType(n))
		}
		_, isFor := s.(*ir.For)
		_, isIf := s.(*ir.If)
		_, isMatch := s.(*ir.Match)
		for _, b := range ir.ViewBlocks(s) {
			if err := st.stmts(*b, inner, inLoop || isFor, inBranch || isFor || isIf || isMatch); err != nil {
				return err
			}
		}
		if n, ok := s.(*ir.NodeInst); ok {
			w, err := st.wrap(n, hosted, inLoop, inBranch)
			if err != nil {
				return err
			}
			if w != nil {
				stmts[i] = w
			}
		}
	}
	return nil
}

// wrap is the instantiation that takes n's place, or nil when n leaves no
// two-way prop unbound, holds no lifetime under a `for` and derives no owned
// value under a branch.
func (st *implicitState) wrap(n *ir.NodeInst, hosted *ir.Component, inLoop, inBranch bool) (*ir.NodeInst, error) {
	comp := n.Component
	if comp == nil {
		return nil, nil
	}
	unbound := ir.UnboundProps(comp, n.Bindings)
	if n.Handle == nil && n.ID == "" {
		unbound = slices.DeleteFunc(unbound, func(p *ir.Prop) bool { return !hostReports(comp, p) })
	}
	unbound = slices.DeleteFunc(unbound, func(p *ir.Prop) bool { return deadAtSite(st.pkg, comp, n, p) })
	if len(unbound) == 0 && !(inLoop && len(comp.Vars) == 0 && holdsLifetime(comp.Stmts)) && !(inBranch && len(comp.Vars) == 0 && derivesOwned(comp)) {
		return nil, nil
	}
	rest := comp.RestSlot()
	if len(n.Children) > 0 && rest == nil || slices.ContainsFunc(ir.SlotNames(n.Slots), func(name string) bool { return slotDeclOf(comp, name) == nil }) {
		if len(unbound) == 0 {
			return nil, fmt.Errorf("%s: %s holds a lifetime and is given content under a for, which is not supported yet", nodePos(n), comp.DisplayName())
		}
		return nil, fmt.Errorf("%s: %s is given content and leaves :%s unbound, which is not supported yet; bind :%s", nodePos(n), comp.DisplayName(), unbound[0].Name, unbound[0].Name)
	}

	// What the wrapper declares is at the types the call site bound. Where
	// the call site is in a generic component and bound one of comp's
	// parameters to one of its owner's -- `async.query(fetch=fetch)` in a
	// component over T -- the wrapper is generic in the owner's parameters,
	// and its instantiation binds each to itself, so a splice of the owner at
	// its types binds the wrapper's too.
	bound := st.siteBindings(n)
	w := &ir.Component{
		Name:   "__" + identSafe(comp.Name) + "_state" + strconv.Itoa(len(st.made)),
		Family: wrapperFamily(comp, bound, hosted),
	}
	var typeArgs []*ir.Type
	if st.owner != nil && len(st.owner.TypeParams) > 0 && slices.ContainsFunc(n.TypeArgs, func(t *ir.Type) bool { return t != nil && t.HasTypeParam() }) {
		w.TypeParams = st.owner.TypeParams
		for _, tp := range st.owner.TypeParams {
			typeArgs = append(typeArgs, &ir.Type{Kind: ir.TypeTypeParam, ParamName: tp.Name})
		}
		if w.Family == nil && comp.FamilyParam != nil {
			if f := comp.FamilyParam.Substitute(bound); f != nil && f.Kind == ir.TypeTypeParam {
				w.FamilyParam = f
			}
		}
	}
	st.made = append(st.made, w)

	inner := &ir.NodeInst{
		AST:       n.AST,
		Name:      n.Name,
		Component: comp,
		ID:        n.ID,
		Handle:    n.Handle,
		// The node is what renders, and the wrapper only holds its cells: a
		// surface marked the document stays marked where it now stands.
		Document: n.Document,
		TypeArgs: n.TypeArgs,
	}
	cells := map[string]*ir.Var{}
	for _, p := range unbound {
		typ := p.Type.Substitute(bound)
		start := ir.InstantiateExpr(p.Default, bound)
		if start == nil {
			start = ir.ZeroExpr(typ)
		}
		init := &ir.Prop{Name: cellStartProp(p.Name), Type: typ, Default: start}
		init.Sym = &ir.Param{Name: init.Name, Type: typ}
		w.Props = append(w.Props, init)
		cell := &ir.Var{
			Name: p.Name,
			Type: typ,
			Init: &ir.Ident{Name: init.Name, Type: typ, Sym: init.Sym},
			Cell: true,
		}
		w.Vars = append(w.Vars, cell)
		cells[p.Name] = cell
		inner.Props = append(inner.Props, ir.Arg{Name: p.Name, Value: &ir.Ident{Name: cell.Name, Type: cell.Type, Sym: cell}})
		inner.Bindings = append(inner.Bindings, ir.PropBinding{PropName: p.Name, Target: &ir.Ident{Name: cell.Name, Type: cell.Type, Sym: cell}})
	}
	// A two-way prop the call site did bind is the wrapper's own, bound to
	// what the call site bound and bound through to the node, as an override
	// binds a prop of its base through to the primitive it renders.
	through := map[string]bool{}
	for _, b := range n.Bindings {
		decl := declaredPropOf(comp, b.PropName)
		if decl == nil {
			continue
		}
		typ := decl.Type.Substitute(bound)
		wp := &ir.Prop{Name: decl.Name, Type: typ, Bidirectional: true}
		wp.Sym = &ir.Param{Name: wp.Name, Type: typ}
		w.Props = append(w.Props, wp)
		through[decl.Name] = true
		inner.Props = append(inner.Props, ir.Arg{Name: decl.Name, Value: &ir.Ident{Name: wp.Name, Type: typ, Sym: wp.Sym}})
		inner.Bindings = append(inner.Bindings, ir.PropBinding{PropName: decl.Name, Target: &ir.Ident{Name: wp.Name, Type: typ, Sym: wp.Sym}})
	}

	// What the call site gave every other prop travels in as a prop of the
	// same name; what it gave an unbound one is the cell's start.
	site := make([]ir.Arg, 0, len(n.Props))
	for _, a := range n.Props {
		if _, isCell := cells[a.Name]; isCell {
			site = append(site, ir.Arg{Name: cellStartProp(a.Name), NamePos: a.NamePos, Value: a.Value})
			continue
		}
		if through[a.Name] {
			site = append(site, a)
			continue
		}
		decl := declaredPropOf(comp, a.Name)
		if decl == nil {
			// A wildcard's entries, or a positional arg the checker already
			// named: nothing declares it to forward through.
			inner.Props = append(inner.Props, a)
			continue
		}
		// An empty list -- a data slot the call site left unpopulated, a
		// window's menu -- goes straight to the node, so a body walking it
		// folds as it does spliced. As the wrapper's prop it was a list the
		// instance is built with, whose type every target then declared.
		if l, ok := a.Value.(*ir.ListLit); ok && len(l.Elems) == 0 {
			inner.Props = append(inner.Props, a)
			continue
		}
		p := &ir.Prop{Name: a.Name, Type: decl.Type.Substitute(bound), Construct: decl.Construct}
		p.Sym = &ir.Param{Name: p.Name, Type: p.Type}
		w.Props = append(w.Props, p)
		inner.Props = append(inner.Props, ir.Arg{Name: a.Name, Value: &ir.Ident{Name: p.Name, Type: p.Type, Sym: p.Sym}})
		site = append(site, a)
	}

	// The events the call site subscribes to are the wrapper's too, and the
	// node inside hands each on as it arrives.
	for _, h := range n.Handlers {
		decl := eventDeclOf(comp, h.Name)
		if decl == nil {
			continue
		}
		fwd := &ir.EventDecl{Name: decl.Name}
		relay := &ir.Func{Synthesized: true}
		emit := &ir.Emit{Name: decl.Name}
		for j, p := range decl.Params {
			pt := p.Type.Substitute(bound)
			fp := &ir.Param{Name: "__" + decl.Name + strconv.Itoa(j), Type: pt}
			fwd.Params = append(fwd.Params, &ir.Param{Name: p.Name, Type: pt})
			relay.Params = append(relay.Params, fp)
			emit.Args = append(emit.Args, ir.CallArg{Value: &ir.Ident{Name: fp.Name, Type: fp.Type, Sym: fp}})
		}
		relay.Block = []ir.Stmt{emit}
		w.Events = append(w.Events, fwd)
		inner.Handlers = append(inner.Handlers, ir.EventHandler{Name: decl.Name, Func: relay})
	}
	// Bare children stay at the call site, written in its scope, and the
	// wrapper's own rest slot hands them on to the node. It takes no
	// arguments even where the node's rest slot is scoped -- a window's
	// `content ...component(v T)` -- because bare children bind none.
	//
	// A population written by name -- a window's `component content(v)`, or
	// its `component favicon` -- is handed on the same way with its
	// arguments: the wrapper's slot takes it, and the node's own population
	// inserts that slot with what the node hands it.
	for _, name := range ir.SlotNames(n.Slots) {
		decl := slotDeclOf(comp, name)
		fwd := &ir.SlotDecl{Name: decl.Name, Rest: decl.Rest, Content: decl.Content, Card: decl.Card}
		slot := &ir.SlotInst{Name: fwd.Name, Rest: decl.Rest, Decl: fwd}
		var params []*ir.Param
		for _, p := range n.Slots[name].Params {
			fwd.Params = append(fwd.Params, &ir.Param{Name: p.Name, Type: p.Type})
			fp := &ir.Param{Name: "__" + p.Name, Type: p.Type}
			params = append(params, fp)
			slot.Args = append(slot.Args, &ir.Ident{Name: fp.Name, Type: fp.Type, Sym: fp})
		}
		w.Slots = append(w.Slots, fwd)
		if inner.Slots == nil {
			inner.Slots = map[string]*ir.SlotContent{}
		}
		inner.Slots[name] = &ir.SlotContent{Params: params, Body: []ir.Stmt{slot}}
	}
	if len(n.Children) > 0 {
		fwd := &ir.SlotDecl{Name: rest.Name, Rest: true, Content: rest.Content, Card: rest.Card}
		w.Slots = append(w.Slots, fwd)
		inner.Children = []ir.Stmt{&ir.SlotInst{Name: fwd.Name, Rest: true, Decl: fwd}}
	}
	w.Stmts = []ir.Stmt{inner}

	if n.Handle != nil {
		st.reads[n.Handle] = cells
		if st.owner != nil {
			if st.through[st.owner] == nil {
				st.through[st.owner] = map[string]*ir.Var{}
			}
			st.through[st.owner][n.Handle.Name] = n.Handle
		}
	}
	return &ir.NodeInst{
		AST:       n.AST,
		Name:      w.Name,
		Component: w,
		TypeArgs:  typeArgs,
		Props:     site,
		Bindings:  n.Bindings,
		Handlers:  n.Handlers,
		Children:  n.Children,
		Slots:     n.Slots,
		Wraps:     n.Handle,
		Key:       n.Key,
		Ref:       n.Ref,
	}, nil
}

// siteBindings is what n's call site bound each of its component's type
// parameters to, a parameter of the owner included, which
// ir.ComponentBindings leaves out: bound to the owner's T, the query's own T
// stood in the cell's type, a parameter no splice binds.
func (st *implicitState) siteBindings(n *ir.NodeInst) map[string]*ir.Type {
	if st.owner == nil || len(st.owner.TypeParams) == 0 || len(n.TypeArgs) != len(n.Component.TypeParams) {
		return ir.ComponentBindings(n)
	}
	b := map[string]*ir.Type{}
	for i, tp := range n.Component.TypeParams {
		if t := n.TypeArgs[i]; t != nil {
			b[tp.Name] = t
		}
	}
	return b
}

// wrappedNode is the node the wrapper n instantiates renders, nil where n is no
// wrapper's: the one statement of the wrapper's body, which carries the handle
// the call site wrote (Wraps).
func wrappedNode(n *ir.NodeInst) *ir.NodeInst {
	if n.Wraps == nil || n.Component == nil || len(n.Component.Stmts) != 1 {
		return nil
	}
	inner, _ := n.Component.Stmts[0].(*ir.NodeInst)
	return inner
}

// cellStartProp is the wrapper's prop carrying where the cell for prop starts.
// Not `__<prop>`: that is the parameter passPropBindings gives the write-back
// handler of the binding the wrapper writes, and the splice binds a param by
// name, so the handler's `visible = __visible` read the start instead of what
// the host reported.
func cellStartProp(prop string) string { return "__start_" + prop }

// wrapperFamily is the family a wrapper of comp is a member of: comp's own,
// or, for a comp whose family is a type parameter of its own -- async.query,
// effect -- what the call site bound it to, or else the family of the
// position it stands in. A wrapper with none is a root no later pass can
// type once it is built at run time and holds a render slot of its own, as
// a query under an `if` of a component under another `if` is.
func wrapperFamily(comp *ir.Component, bound map[string]*ir.Type, hosted *ir.Component) *ir.Component {
	if comp.Family != nil || comp.FamilyParam == nil {
		return comp.Family
	}
	if t := comp.FamilyParam.Substitute(bound); t != nil {
		if f, ok := t.Decl.(*ir.Component); ok {
			return f
		}
	}
	return hosted
}

func declaredPropOf(comp *ir.Component, name string) *ir.Prop {
	for _, p := range comp.Props {
		if p.Name == name && p.Wildcard == "" {
			return p
		}
	}
	return nil
}

func eventDeclOf(comp *ir.Component, name string) *ir.EventDecl {
	for _, e := range comp.Events {
		if e.Name == name {
			return e
		}
	}
	return nil
}

// identSafe is name with anything an identifier cannot hold replaced.
func identSafe(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, name)
}

// implicitCellOwners is the component passImplicitState wrapped around each
// cell, taken before the inliner drops the ones it splices.
func implicitCellOwners(pkg *ir.Package) map[*ir.Var]*ir.Component {
	out := map[*ir.Var]*ir.Component{}
	for _, c := range pkg.Components {
		if c == nil {
			continue
		}
		for _, v := range c.Vars {
			if v.Cell {
				out[v] = c
			}
		}
	}
	return out
}

// repointCellReads points each read of an implicit cell made outside its
// component at the copy the inliner spliced where the node is rendered.
//
// The read is a `#id` read of the prop, which passImplicitState turned into a
// read of the cell; the component around the node was then spliced, and its
// renames reached only the body it spliced. One copy is the one the read
// means. None -- the node is in a component built at run time -- or several
// is a read that cannot say which instance it asks, the rule uniqueNodeIDs
// holds a handle to.
func repointCellReads(pkg *ir.Package, owners map[*ir.Var]*ir.Component, clones map[*ir.Var][]*ir.Var) error {
	if len(owners) == 0 {
		return nil
	}
	// A kept component's own reads of its cell are the instance reading its
	// state, and stay.
	own := map[*ir.Ident]bool{}
	wrappers := map[*ir.Component]bool{}
	for _, w := range owners {
		wrappers[w] = true
	}
	for _, c := range pkg.Components {
		if wrappers[c] {
			_ = ir.Walk(c, func(n ir.Node) error {
				if id, ok := n.(*ir.Ident); ok {
					own[id] = true
				}
				return nil
			})
		}
	}
	var bad error
	// In a test the read is through the test's instance, as every other
	// read of the instance's state is: a bare write there is the program's,
	// and passReactivity would patch the nodes reading it from the test.
	for _, fn := range pkg.Funcs {
		if fn == nil || !fn.IsTest || len(fn.Params) < 2 {
			continue
		}
		inst := fn.Params[1]
		err := ir.Rewrite(fn, func(n ir.Node) (ir.Node, error) {
			id, ok := n.(*ir.Ident)
			if !ok {
				return n, nil
			}
			v, ok := id.Sym.(*ir.Var)
			if !ok || owners[v] == nil || len(clones[v]) != 1 {
				return n, nil
			}
			cell := clones[v][0]
			return &ir.Select{Type: id.Type, Operand: &ir.Ident{Name: inst.Name, Type: inst.Type, Sym: inst}, Field: cell.Name}, ir.SkipDir
		})
		if err != nil {
			return err
		}
	}
	err := ir.Rewrite(pkg, func(n ir.Node) (ir.Node, error) {
		id, ok := n.(*ir.Ident)
		if !ok || own[id] {
			return n, nil
		}
		v, ok := id.Sym.(*ir.Var)
		if !ok {
			return n, nil
		}
		w := owners[v]
		if w == nil {
			return n, nil
		}
		copies := clones[v]
		if len(copies) == 1 {
			id.Name, id.Sym = copies[0].Name, copies[0]
			return n, nil
		}
		if bad == nil {
			bad = cellReadError(w, v, len(copies))
		}
		return n, nil
	})
	if err != nil {
		return err
	}
	return bad
}

func cellReadError(w *ir.Component, v *ir.Var, copies int) error {
	pos, id := "<unknown>", "?"
	if len(w.Stmts) > 0 {
		if inner, ok := w.Stmts[0].(*ir.NodeInst); ok {
			pos, id = nodePos(inner), writtenID(inner)
		}
	}
	why := "is built at run time here"
	if copies > 1 {
		why = "is rendered more than once"
	}
	return fmt.Errorf("%s: `#%s` %s, so a read of its unbound :%s cannot say which copy it means; bind :%s to a var and read that", pos, id, why, v.Name, v.Name)
}

// repointHandleCalls points each call of a method through a node's `#id` at
// the clone the inliner made of it where it spliced the node: `details.open()`
// is a call of the one instance's `open`, which reads and writes that
// instance's state. The receiver goes with the rewrite, since the clone is a
// method of whatever the node was spliced into, as every other call of it is.
//
// The call names the declaration's method and a handle, and the splice renamed
// neither: left alone it came out as `m.details.open()`, a field and a method
// no emitted type has. A handle whose node was rendered more than once cannot
// say which copy the call means, the rule repointCellReads holds a read to --
// unless one copy was hoisted onto the owner the call is in (owner): a
// component built at run time splices the node into its own body, and spliced
// whole elsewhere it carries a copy of that clone to the owner it lands in.
//
// A call no owner told apart is answered with the error it would be, and
// refused by refuseAmbiguousHandleCalls only where it survives the components
// nothing renders: a component spliced wherever it is written keeps its own
// body until then, and a node under a reactive `if` in it -- built at run
// time, its methods hoisted onto the instance's state -- has a clone in no
// owner that body is. What no splice answered is refused by
// refuseUnsplicedHandleCalls, at the same point.
func repointHandleCalls(pkg *ir.Package, methods map[*ir.Var]map[*ir.Func][]*ir.Func, owner map[*ir.Func]*[]*ir.Func) map[*ir.Call]error {
	if len(methods) == 0 {
		return nil
	}
	ambiguous := map[*ir.Call]error{}
	repoint := func(root any, funcs *[]*ir.Func) {
		_ = ir.Rewrite(root, func(n ir.Node) (ir.Node, error) {
			call, ok := n.(*ir.Call)
			if !ok || call.Func == nil {
				return n, nil
			}
			h, asArg := handleReceiver(call)
			if h == nil {
				return n, nil
			}
			clones := methods[h][call.Func]
			if len(clones) > 1 && funcs != nil {
				var own []*ir.Func
				for _, c := range clones {
					if owner[c] == funcs {
						own = append(own, c)
					}
				}
				if len(own) == 1 {
					clones = own
				}
			}
			switch {
			case len(clones) == 1:
				pointCallAt(call, clones[0], asArg)
			case len(clones) > 1 && funcs == nil:
				ambiguous[call] = fmt.Errorf("%s: `#%s` is rendered more than once, so a call of its %s cannot say which copy it means; give each copy its own id", handleCallPos(call), h.WrittenName(), call.Func.Name)
			}
			return n, nil
		})
	}
	// Each component's own first, its methods being the package's funcs too,
	// then the package's, then whatever is left, which no owner told apart.
	methodsOf := map[*ir.Func]bool{}
	for _, c := range pkg.Components {
		repoint(c.Stmts, &c.Funcs)
		for _, f := range c.Funcs {
			repoint(f, &c.Funcs)
			methodsOf[f] = true
		}
	}
	repoint(pkg.Body, &pkg.Funcs)
	for _, f := range pkg.Funcs {
		if !methodsOf[f] {
			repoint(f, &pkg.Funcs)
		}
	}
	repoint(pkg, nil)
	return ambiguous
}

// refuseAmbiguousHandleCalls reports the first call repointHandleCalls could
// not tell apart that the package still holds.
func refuseAmbiguousHandleCalls(pkg *ir.Package, ambiguous map[*ir.Call]error) error {
	if len(ambiguous) == 0 {
		return nil
	}
	var bad error
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if call, ok := n.(*ir.Call); ok && bad == nil {
			bad = ambiguous[call]
		}
		return nil
	})
	return bad
}

// pointCallAt makes call, a call through a handle, a call of clone.
func pointCallAt(call *ir.Call, clone *ir.Func, asArg bool) {
	call.Func, call.Receiver = clone, nil
	if asArg {
		call.Args = slices.Delete(slices.Clone(call.Args), 0, 1)
	}
	// Handed a copy's key under loops (nodeMethods) that the clone, touching
	// no cell, does not take.
	if len(call.Args) > len(clone.Params) {
		call.Args = call.Args[:len(clone.Params)]
	}
}

// refuseUnsplicedHandleCalls reports a method called through a node's `#id`
// that no splice answered: the node is built at run time, or the target
// renders it as the builtin it is marked -- a window on html -- and in neither
// case is there one instance's method to call. Emitted, it was
// `details.open()` against nothing on html. Asked of what is rendered: a test
// build rooted at one component leaves its siblings' bodies unrendered, and
// a call in one of those is emitted nowhere.
func refuseUnsplicedHandleCalls(pkg *ir.Package) error {
	var bad error
	_ = ir.Walk(pkg, func(n ir.Node) error {
		call, ok := n.(*ir.Call)
		if !ok || call.Func == nil || call.Event != "" || bad != nil {
			return nil
		}
		fn := call.Func
		if fn.Intrinsic != "" || fn.Foreign.Name != "" || len(fn.Block) == 0 {
			return nil
		}
		if h, _ := handleReceiver(call); h != nil && !intrinsicHandle(h) {
			bad = fmt.Errorf("%s: `%s.%s()` calls a method of the node `#%s`, which this target does not splice where it is written, so there is no one instance's method to call", handleCallPos(call), h.WrittenName(), fn.Name, h.WrittenName())
		}
		return nil
	})
	return bad
}

// intrinsicHandle reports whether h names a node the target makes itself, an
// #[intrinsic] component, whose method is a function of the node -- a GTK
// widget's action, `bar.pulse()` -- and not one instance's.
func intrinsicHandle(h *ir.Var) bool {
	if h.Type == nil {
		return false
	}
	comp, ok := h.Type.Decl.(*ir.Component)
	return ok && comp.Intrinsic != ""
}

// handleReceiver is the node handle a method call is made through, and
// whether it is passed as the call's first argument -- the receiver-as-param
// form a component method is called in -- rather than as its Receiver.
func handleReceiver(call *ir.Call) (*ir.Var, bool) {
	if id, ok := call.Receiver.(*ir.Ident); ok {
		if h, ok := id.Sym.(*ir.Var); ok && h.NodeHandle {
			return h, false
		}
	}
	if len(call.Args) > 0 && len(call.Func.Params) > 0 && call.Func.Params[0].Receiver {
		if id, ok := call.Args[0].Value.(*ir.Ident); ok {
			if h, ok := id.Sym.(*ir.Var); ok && h.NodeHandle {
				return h, true
			}
		}
	}
	return nil, false
}

// handleCallPos is where the call is written: the handle it is made through,
// which is where a reader looks for `details.open()`.
func handleCallPos(c *ir.Call) string {
	if c.AST == nil {
		return "<unknown>"
	}
	if sel, ok := c.AST.Func.(*ast.SelectExpr); ok {
		if id, ok := sel.Operand.(*ast.IdentExpr); ok {
			return id.Pos.String()
		}
	}
	return c.AST.Pos.String()
}

func slotDeclOf(comp *ir.Component, name string) *ir.SlotDecl {
	for _, s := range comp.Slots {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// derivesOwned reports whether comp holds an owned derived value, state of
// the node as a `var` is (ir.IsOwnedDerived).
func derivesOwned(comp *ir.Component) bool {
	return slices.ContainsFunc(comp.Funcs, ir.IsOwnedDerived)
}
