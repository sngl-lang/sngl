package lower

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

// passHoistState makes a `var` written in a block of a view state of that
// block, as a component's `var` is state of the component.
//
// The checker collects a component's own `var` into comp.Vars and the
// package's into pkg.Vars; one written anywhere else in a view -- a node's
// children, a loop's body, a branch, a page, a window's body -- it leaves as
// an *ir.LocalVar statement where it was written. No target implements that
// shape: bubbletea and gtk4 emitted it as a local of the render function,
// reset on every frame, with the handler writing a name the Model does not
// have, and android and html declared it nowhere at all.
//
// What the block is decides where the state lives, and nothing about a
// window does:
//
//   - A block rendered once -- a window's top level, a vbox outside any loop
//     or branch over state -- is an instance spliced where it is written, so
//     its vars join its owner (the component it is in, or the package) under
//     their own names, renamed only where the owner already has the name.
//   - A block under a `for`, an `if` over state, a page or a slot's population
//     is wrapped in a component synthesized for it, `__block_state<N>`, whose
//     vars are the block's, and the inliner does with the instance what it
//     does with any component with state: one per copy under the loop, built
//     again when the branch or the page comes back. What the block reads of
//     the scope it is written in arrives as props -- a loop's variable, a
//     slot's parameter, the owner's props -- and what it reads of the owner's
//     state as a two-way prop bound to it, so a write in a copy is a write of
//     the owner's.
//
// First of the lowering, so every pass after it sees state where state is.
var passHoistState = pass{
	name:    "HoistState",
	enabled: func(Features) bool { return true },
	apply:   applyHoistState,
}

func applyHoistState(pkg *ir.Package, _ Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	st := &blockState{pkg: pkg, renamed: map[*ir.Var]string{}, home: map[*ir.Var]*ir.Component{}, sites: map[*ir.Component]*ir.NodeInst{}, parent: map[*ir.Component]*ir.Component{}}
	// The package's own top level is its state, as a component's is.
	pkg.Body, pkg.Vars = promoteLocalVarsToVars(pkg.Body, pkg.Vars)
	po := st.packageOwner()
	pkg.Body = st.walk(po, pkg.Body, false, true, hostedBy(pkg, ir.Published().ApplicationType()))
	for _, comp := range pkg.Components {
		if comp != nil {
			comp.Stmts = st.walk(st.componentOwner(comp), comp.Stmts, false, true, comp.Family.In(pkg))
		}
	}
	pkg.Components = append(pkg.Components, st.made...)
	if opts.blocks != nil {
		for _, w := range st.made {
			opts.blocks[w] = true
		}
	}
	if st.err != nil {
		return st.err
	}
	if err := st.placeTestReads(opts.blockReads, namesOrOwn(opts.names)); err != nil {
		return err
	}
	if len(st.renamed) == 0 {
		return nil
	}
	return ir.Rewrite(pkg, func(n ir.Node) (ir.Node, error) {
		if id, ok := n.(*ir.Ident); ok {
			if v, ok := id.Sym.In(pkg).(*ir.Var); ok {
				if name, ok := st.renamed[v]; ok {
					id.Name = name
				}
			}
		}
		return n, nil
	})
}

type blockState struct {
	pkg     *ir.Package
	made    []*ir.Component
	renamed map[*ir.Var]string
	err     error
	// home is the component each block var joined, nil for the package; sites
	// each synthesized component's one instantiation, and parent the
	// component that instantiation stands in.
	home   map[*ir.Var]*ir.Component
	sites  map[*ir.Component]*ir.NodeInst
	parent map[*ir.Component]*ir.Component
}

// stateOwner is what a block's vars join when the block is rendered once.
type stateOwner struct {
	comp  *ir.Component // nil for the package
	vars  *[]*ir.Var
	names map[string]bool
}

func (st *blockState) packageOwner() *stateOwner {
	o := &stateOwner{vars: &st.pkg.Vars, names: map[string]bool{}}
	for _, v := range st.pkg.Vars {
		o.names[v.Name] = true
	}
	for _, v := range st.pkg.Consts {
		o.names[v.Name] = true
	}
	for _, f := range st.pkg.Funcs {
		o.names[f.Name] = true
	}
	return o
}

func (st *blockState) componentOwner(c *ir.Component) *stateOwner {
	o := &stateOwner{comp: c, vars: &c.Vars, names: map[string]bool{}}
	for _, v := range c.Vars {
		o.names[v.Name] = true
	}
	for _, p := range c.Props {
		o.names[p.Name] = true
	}
	for _, f := range c.Funcs {
		o.names[f.Name] = true
	}
	return o
}

// walk lowers the blocks of a view. dyn says the statements are rendered
// other than once -- under a loop, a branch over state, a page; top that they
// are the owner's own body, whose vars the checker already made its state;
// host the family the position the statements stand in accepts, or nil.
func (st *blockState) walk(o *stateOwner, stmts []ir.Stmt, dyn, top bool, host *ir.Component) []ir.Stmt {
	if !top && hasLocalVar(stmts) {
		if !dyn {
			stmts = st.promote(o, stmts)
		} else {
			return []ir.Stmt{st.wrap(o, stmts, host)}
		}
	}
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			d := dyn
			if n.Component.In(st.pkg) != nil && n.Component.In(st.pkg).Builtin == ir.BuiltinNavPage {
				// A page is mounted while it shows and gone when it does not.
				d = true
			}
			// A node that takes the family it is placed in names none of its
			// own, and hosts what its position accepts.
			n.Children = st.walk(o, n.Children, d, false, orHost(hostedBy(st.pkg, handleType(st.pkg, n)), host))
			for _, name := range ir.SlotNames(n.Slots) {
				// A population renders where the component inserts it, which
				// may be any number of times.
				n.Slots[name].Body = st.walk(o, n.Slots[name].Body, true, false, orHost(slotHost(st.pkg, n.Component.In(st.pkg), name), host))
			}
		case *ir.If:
			d := dyn || !ir.IsConst(n.Cond)
			n.Body = st.walk(o, n.Body, d, false, host)
			n.Else = st.walk(o, n.Else, d, false, host)
		case *ir.Match:
			d := dyn || (n.Subject != nil && !ir.IsConst(n.Subject))
			for _, arm := range n.Arms {
				for _, p := range arm.Patterns {
					d = d || !ir.IsConst(p)
				}
			}
			for _, arm := range n.Arms {
				arm.Body = st.walk(o, arm.Body, d, false, host)
			}
		case *ir.For:
			n.Body = st.walk(o, n.Body, true, false, host)
			n.Else = st.walk(o, n.Else, dyn, false, host)
		case *ir.ErrorBoundary:
			n.Children = st.walk(o, n.Children, dyn, false, host)
			n.Failed = st.walk(o, n.Failed, dyn, false, host)
		case *ir.ContextProvider:
			// passContext splices a provider's children into the body around it
			// and promotes the vars it held there, with the provided value in
			// scope for their initializers; rendered once, they are its to
			// promote. Rendered other than once, the block is an instance like
			// any other, and the provided value reaches it as a context does.
			n.Children = st.walk(o, n.Children, dyn, !dyn, host)
		case *ir.SlotInst:
			n.Children = st.walk(o, n.Children, dyn, false, host)
			for _, name := range ir.SlotNames(n.Slots) {
				// An entry's population renders wherever the population it
				// was handed inserts the entry -- any number of times, as a
				// node's population does.
				n.Slots[name].Body = st.walk(o, n.Slots[name].Body, true, false, orHost(entryHost(st.pkg, n, name), host))
			}
		}
	}
	return stmts
}

func hasLocalVar(stmts []ir.Stmt) bool {
	for _, s := range stmts {
		if _, ok := s.(*ir.LocalVar); ok {
			return true
		}
	}
	return false
}

// promote makes a block's vars its owner's, under their own names where the
// owner has none of the name.
func (st *blockState) promote(o *stateOwner, stmts []ir.Stmt) []ir.Stmt {
	var vars []*ir.Var
	stmts, vars = promoteLocalVarsToVars(stmts, nil)
	for _, v := range vars {
		if o.names[v.Name] {
			name := v.Name
			for i := 1; o.names[name]; i++ {
				name = v.Name + "__block" + strconv.Itoa(i)
			}
			v.Name = name
			st.renamed[v] = name
		}
		o.names[v.Name] = true
		*o.vars = append(*o.vars, v)
		st.home[v] = o.comp
	}
	return stmts
}

// wrap is the instantiation of a component synthesized for a block rendered
// other than once, with the block as its body and the block's vars its own.
//
// Its family is the one the first node the block renders belongs to, or, for
// a block rendering nothing but nodes that take the family they are placed in
// -- an effect, a timer -- the family its position accepts, host.
func (st *blockState) wrap(o *stateOwner, stmts []ir.Stmt, host *ir.Component) ir.Stmt {
	family := treeOfStmts(st.pkg, stmts)
	if family == nil {
		family = host
	}
	w := &ir.Component{Name: "__block_state" + strconv.Itoa(len(st.made)), Family: ir.RefTo(family)}
	st.made = append(st.made, w)
	w.Stmts, w.Vars = promoteLocalVarsToVars(stmts, nil)
	for _, v := range w.Vars {
		st.home[v] = w
	}
	w.Stmts = st.walk(st.componentOwner(w), w.Stmts, false, true, family)

	site := &ir.NodeInst{Name: w.Name, Component: ir.RefTo(w)}
	st.sites[w] = site
	st.parent[w] = o.comp
	inside := declaredWithin(w.Stmts)
	for _, v := range w.Vars {
		inside[v] = true
	}
	ownerVars := map[*ir.Var]bool{}
	if o.comp != nil {
		for _, v := range *o.vars {
			ownerVars[v] = true
		}
	}
	params := map[ir.Symbol]*ir.Param{}
	propNames := map[string]bool{}
	for _, v := range w.Vars {
		propNames[v.Name] = true
	}
	free := func(sym ir.Symbol, name string, t *ir.Type, twoWay bool) *ir.Param {
		if p := params[sym]; p != nil {
			return p
		}
		pn := name
		for i := 1; propNames[pn]; i++ {
			pn = name + "__" + strconv.Itoa(i)
		}
		propNames[pn] = true
		p := &ir.Param{Name: pn, Type: t}
		params[sym] = p
		w.Props = append(w.Props, &ir.Prop{Name: pn, Type: t, Bidirectional: twoWay, Sym: p})
		arg := &ir.Ident{Name: name, Type: t, Sym: ir.RefTo(sym)}
		site.Props = append(site.Props, ir.Arg{Name: pn, Value: arg})
		if twoWay {
			site.Bindings = append(site.Bindings, ir.PropBinding{PropName: pn, Target: &ir.Ident{Name: name, Type: t, Sym: ir.RefTo(sym)}})
		}
		return p
	}
	_ = ir.RewriteExprs(w, func(e ir.Expr) (ir.Expr, error) {
		id, ok := e.(*ir.Ident)
		if !ok || id.Sym.In(st.pkg) == nil || inside[id.Sym.In(st.pkg)] {
			return e, nil
		}
		var p *ir.Param
		switch s := id.Sym.In(st.pkg).(type) {
		case *ir.LoopVar:
			p = free(s, s.Name, s.Type, false)
		case *ir.Param:
			if !s.Receiver {
				p = free(s, s.Name, s.Type, false)
			}
		case *ir.Var:
			if ownerVars[s] {
				p = free(s, s.Name, s.Type, true)
			}
		case *ir.Func:
			if o.comp != nil && st.err == nil && containsFunc(o.comp.Funcs, s) {
				st.err = fmt.Errorf("%s: a block that declares state here is built once per copy, and it calls %s, a function of %s around it, which a copy cannot reach; call it from a handler outside the block, or move the state into a component", stmtsPos(stmts), s.Name, o.comp.Name)
			}
		}
		if p == nil {
			return e, nil
		}
		return &ir.Ident{AST: id.AST, Name: p.Name, Type: id.Type, Sym: ir.SymRef(p)}, ir.SkipDir
	})
	return site
}

// bindLateState is what wrap does with a read of its owner's state, for
// state a pass declares on comp after the blocks were wrapped: a block comp's
// view instantiates whose body, or a body it instantiates in turn, reads one
// of cells takes it as a two-way prop bound to what comp reads it as. A copy
// the inliner splices where it stands, as a link's is, reads what comp does.
// cells maps each var to that.
func bindLateState(pkg *ir.Package, comp *ir.Component, blocks map[*ir.Component]bool, cells map[ir.Symbol]ir.Symbol) {
	ir.WalkView(comp.Stmts, func(s ir.Stmt) bool {
		site, ok := s.(*ir.NodeInst)
		if !ok {
			return true
		}
		w := site.Component.In(pkg)
		if w == nil || w == comp || w.Builtin != ir.BuiltinNone {
			return true
		}
		if !blocks[w] {
			if !slices.Contains(pkg.Components, w) {
				rebindReads(pkg, w, cells)
				bindLateState(pkg, w, blocks, cells)
			}
			return true
		}
		read := lateStateReads(pkg, w, cells, map[*ir.Component]bool{comp: true})
		if len(read) == 0 {
			return true
		}
		names := map[string]bool{}
		for _, p := range w.Props {
			names[p.Name] = true
		}
		for _, v := range w.Vars {
			names[v.Name] = true
		}
		inner := map[ir.Symbol]ir.Symbol{}
		for _, v := range read {
			pn := v.Name
			for i := 1; names[pn]; i++ {
				pn = v.Name + "__" + strconv.Itoa(i)
			}
			names[pn] = true
			p := &ir.Param{Name: pn, Type: v.Type}
			inner[v] = p
			w.Props = append(w.Props, &ir.Prop{Name: pn, Type: v.Type, Bidirectional: true, Sym: p})
			outer := cells[v]
			site.Props = append(site.Props, ir.Arg{Name: pn, Value: &ir.Ident{Name: outer.SymName(), Type: v.Type, Sym: ir.RefTo(outer)}})
			site.Bindings = append(site.Bindings, ir.PropBinding{PropName: pn, Target: &ir.Ident{Name: outer.SymName(), Type: v.Type, Sym: ir.RefTo(outer)}})
		}
		rebindReads(pkg, w, inner)
		bindLateState(pkg, w, blocks, inner)
		return true
	})
}

// rebindReads points each read in w of a var cells holds at what it maps to.
func rebindReads(pkg *ir.Package, w *ir.Component, cells map[ir.Symbol]ir.Symbol) {
	_ = ir.RewriteExprs(w, func(e ir.Expr) (ir.Expr, error) {
		id, ok := e.(*ir.Ident)
		if !ok {
			return e, nil
		}
		sym := id.Sym.In(pkg)
		to, ok := cells[sym]
		if !ok || to == sym {
			return e, nil
		}
		return &ir.Ident{AST: id.AST, Name: to.SymName(), Type: id.Type, Sym: ir.SymRef(to)}, ir.SkipDir
	})
}

// lateStateReads is each of cells w's body reads, or a body it instantiates
// does, in the order first read.
func lateStateReads(pkg *ir.Package, w *ir.Component, cells map[ir.Symbol]ir.Symbol, seen map[*ir.Component]bool) []*ir.Var {
	if seen[w] {
		return nil
	}
	seen[w] = true
	var out []*ir.Var
	have := map[*ir.Var]bool{}
	_ = ir.Walk(w, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if v, ok := x.Sym.In(pkg).(*ir.Var); ok && cells[v] != nil && !have[v] {
				have[v] = true
				out = append(out, v)
			}
		case *ir.NodeInst:
			if c := x.Component.In(pkg); c != nil && c.Builtin == ir.BuiltinNone {
				for _, v := range lateStateReads(pkg, c, cells, seen) {
					if !have[v] {
						have[v] = true
						out = append(out, v)
					}
				}
			}
		}
		return nil
	})
	return out
}

// blockRead is a test's read of a view block's var, which passTestReach
// answers as a member of the instance whose node's prop the test read
// (blockReads.answer) before this pass says which instance holds it.
type blockRead struct {
	v    *ir.Var
	node *ir.Select // the ref the test read the prop off
	idxs []ir.Expr
	at   *ir.Select // the prop read
}

type blockReads map[*ir.Select]blockRead

// answer is out with each var a block of comp's view declares read off inst.
func (r blockReads) answer(pkg *ir.Package, out ir.Expr, at *ir.Select, comp *ir.Component, inst ir.Expr, idxs []ir.Expr) ir.Expr {
	vars := map[ir.Symbol]bool{}
	ir.WalkView(comp.Stmts, func(s ir.Stmt) bool {
		if lv, ok := s.(*ir.LocalVar); ok && lv.Sym != nil {
			vars[lv.Sym] = true
		}
		return true
	})
	if len(vars) == 0 {
		return out
	}
	node, _ := unnarrowedRef(at.Operand).(*ir.Select)
	return newExprWalker(func(x ir.Expr) ir.Expr {
		id, ok := x.(*ir.Ident)
		if !ok || !vars[id.Sym.In(pkg)] {
			return x
		}
		sel := &ir.Select{Type: id.Type, Operand: ir.CloneExprSharingDecls(inst), Field: id.Name}
		r[sel] = blockRead{v: id.Sym.In(pkg).(*ir.Var), node: node, idxs: idxs, at: at}
		return sel
	}).expr(out)
}

// placeTestReads points each read a test makes of a block's var at the
// instance holding it: the one it is read off, where the block joined that
// instance's component, or else the instance of the component synthesized for
// the block, whose call site is given an id for the read to reach it by, named
// for the node the test read since a target spells no `__` name. That
// instance is one per copy of the node the test read, so the read takes the
// node's indices into the loops around the call site.
func (st *blockState) placeTestReads(reads blockReads, names renamer) error {
	sels := slices.Collect(maps.Keys(reads))
	slices.SortFunc(sels, func(a, b *ir.Select) int {
		return cmp.Compare(exprPos(reads[a].at), exprPos(reads[b].at))
	})
	for _, sel := range sels {
		r := reads[sel]
		home, ok := st.home[r.v]
		if !ok {
			continue
		}
		sel.Field = r.v.Name
		site := st.sites[home]
		if site == nil {
			continue
		}
		param, isParam := unnarrowed(sel.Operand).(*ir.Ident)
		refuse := fmt.Errorf("%s: `%s` reads `%s`, state of a block rendered once per copy or branch, which a test reaches only where the block is written in the body of the component the test takes, outside any other such block; assert on what the state is written from", exprPos(r.at), r.at.Field, r.v.Name)
		if !isParam || r.node == nil || st.parent[home] != componentOf(st.pkg, param) {
			return refuse
		}
		_, inner := ir.RefIn(home.Stmts, func(n *ir.NodeInst) bool { return n.ID == r.node.Field })
		k := r.node.Ref
		if inner == ir.RefNone || !strings.HasSuffix(string(k), string(inner)) {
			return refuse
		}
		k = k[:len(k)-len(inner)] + ir.RefOne
		n := len(r.idxs) - strings.Count(string(inner), string(ir.RefList))
		if n < 0 {
			return refuse
		}
		if site.ID == "" {
			site.ID = names.next(r.node.Field, "state")
			site.Handle = &ir.Var{Name: site.ID, Type: home.SymType(), IsConst: true, NodeHandle: true}
		}
		var ref ir.Expr = &ir.Select{Type: k.Wrap(home.SymType(), ir.ListOf), Operand: ir.CloneExprSharingDecls(param), Field: site.ID, Ref: k}
		for _, idx := range r.idxs[:n] {
			elem := ref.ExprType()
			if elem != nil && elem.Kind == ir.TypeList && len(elem.Elems) == 1 {
				elem = elem.Elems[0]
			}
			ref = &ir.Index{Type: elem, Operand: ref, Idx: ir.CloneExprSharingDecls(idx)}
		}
		if t := ref.ExprType(); t != nil && !t.Equal(home.SymType()) {
			ref = &ir.Conversion{Type: home.SymType(), Operand: ref}
		}
		sel.Operand = ref
	}
	return nil
}

// slotHost is the family a population of comp's slot name accepts: the one
// the slot names, or, where it names none of its own, comp's.
func slotHost(pkg *ir.Package, comp *ir.Component, name string) *ir.Component {
	if comp == nil {
		return nil
	}
	for _, s := range comp.Slots {
		if s.Name == name {
			return slotDeclHost(pkg, s, comp.Family.In(pkg))
		}
	}
	return comp.Family.In(pkg)
}

// entryHost is the family a population of the entry name, handed to an
// insertion of in, accepts; nil where the entry names none, which then takes
// the family of the position the insertion stands in.
func entryHost(pkg *ir.Package, in *ir.SlotInst, name string) *ir.Component {
	slot := in.Decl
	if in.Entry != nil {
		slot = in.Entry
	}
	if slot == nil {
		return nil
	}
	for _, e := range slot.Slots {
		if e.Name == name {
			return slotDeclHost(pkg, e, nil)
		}
	}
	return nil
}

// orHost is f, or host where f is nil.
func orHost(f, host *ir.Component) *ir.Component {
	if f == nil {
		return host
	}
	return f
}

func slotDeclHost(pkg *ir.Package, s *ir.SlotDecl, fallback *ir.Component) *ir.Component {
	if f := ir.TypeFamily(pkg, s.Content); f != nil {
		return f
	}
	return fallback
}

// treeOfStmts is the family the first node a block renders belongs to,
// which is the one the block's component stands in.
func treeOfStmts(pkg *ir.Package, stmts []ir.Stmt) *ir.Component {
	var tree *ir.Component
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		if n, ok := s.(*ir.NodeInst); ok && n.Component.In(pkg) != nil && n.Component.In(pkg).Family.In(pkg) != nil {
			tree = n.Component.In(pkg).Family.In(pkg)
			return ir.SkipAll
		}
		return nil
	})
	return tree
}

func containsFunc(fs []*ir.Func, f *ir.Func) bool {
	return slices.Contains(fs, f)
}

func stmtsPos(stmts []ir.Stmt) string {
	for _, s := range stmts {
		if lv, ok := s.(*ir.LocalVar); ok && lv.AST != nil {
			return lv.AST.Pos.String()
		}
	}
	return "<unknown>"
}
