package lower

import (
	"fmt"
	"slices"

	"duckfam.us/sngl/ir"
)

// passConstContext lowers `component const` (compile-time) contexts, before
// passContext handles the `component var` (runtime) ones.
//
// A const context's value is known at build time -- the default, and every
// provider's value, is a constant (the checker enforces this). So rather than
// thread the value as a hidden parameter the way passContext does for a runtime
// context, this pass SUBSTITUTES the constant into every read and SPECIALIZES
// the subtree on it: a component or function reached under two distinct const
// values is cloned once per value, exactly as a generic is monomorphized per
// type argument (passMonomorphize). One body cannot hold two substituted
// values, so the clone is what makes the fold sound.
//
// After this pass a `const host = ...` read is a plain constant, so the
// post-lower optimizer folds `if host == gtk4.host` and drops the dead branch
// (foldIfStmt) and shakeUnused prunes the unreached specialization. The
// interpreter, which runs no post-lower optimizer, evaluates the substituted
// comparison dynamically to the same answer.
//
// It must run BEFORE passContext, which iterates pkg.Contexts and would
// otherwise thread a hidden parameter for the const context too; this pass
// removes the const contexts from pkg.Contexts when it is done.
var passConstContext = pass{
	name:    "ConstContext",
	enabled: func(c Features) bool { return c.StructComponents || c.StdlibContextParam },
	apply:   applyConstContext,
}

func applyConstContext(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil || len(pkg.Contexts) == 0 {
		return nil
	}
	s := newConstSpec(pkg)
	if s == nil {
		return nil
	}
	if err := s.run(); err != nil {
		return err
	}
	// Done: passContext must not also thread these.
	pkg.Contexts = slices.DeleteFunc(pkg.Contexts, func(ctx *ir.Context) bool { return ctx.Const })
	return nil
}

// newConstSpec is the specializer for pkg's const contexts, nil where it
// declares none.
func newConstSpec(pkg *ir.Package) *constSpec {
	var consts []*ir.Context
	for _, ctx := range pkg.Contexts {
		if ctx.Const {
			consts = append(consts, ctx)
		}
	}
	if len(consts) == 0 {
		return nil
	}
	extra := collectReachableExternalFuncs(pkg)
	s := &constSpec{
		pkg:          pkg,
		consts:       consts,
		extra:        extra,
		reach:        computeReachability(pkg, extra),
		root:         ir.RootDynScope(pkg),
		compConsts:   map[*ir.Component][]*ir.Context{},
		funcConsts:   map[*ir.Func][]*ir.Context{},
		compUse:      map[*ir.Component]map[string]*ir.Component{},
		funcUse:      map[*ir.Func]map[string]*ir.Func{},
		pristineComp: map[*ir.Component]*ir.Component{},
		pristineFunc: map[*ir.Func]*ir.Func{},
		methodOwner:  map[*ir.Func]*ir.Component{},
		names:        map[string]bool{},
	}
	for _, c := range pkg.Components {
		s.names[c.Name] = true
		for _, m := range c.Funcs {
			s.methodOwner[m] = c
		}
	}
	for _, f := range pkg.Funcs {
		s.names[f.Name] = true
	}
	return s
}

// run specializes the package. It walks it twice in the same order. The first
// walk changes nothing and finds, for each const-reading declaration, the
// distinct tuples it is reached under. The second lowers: a declaration
// reached under one tuple -- the common case, a `host` that has one value per
// build and is read all over the platform libraries -- is lowered in place, and
// only one reached under two or more is copied, once per further tuple, from a
// copy taken before its first lowering.
func (s *constSpec) run() error {
	a := &constUses{s: s, comps: map[*ir.Component]map[string]bool{}, funcs: map[*ir.Func]map[string]bool{}}
	s.order(a)
	s.multiComp = map[*ir.Component]bool{}
	for c, keys := range a.comps {
		if len(keys) > 1 {
			s.multiComp[c] = true
		}
	}
	s.multiFunc = map[*ir.Func]bool{}
	for fn, keys := range a.funcs {
		if len(keys) > 1 {
			s.multiFunc[fn] = true
		}
	}
	s.order(s)
	return s.err
}

// constOrder is one of run's two walks: what it does with a declaration first
// reached under a tuple, and with a root.
type constOrder interface {
	useComp(c *ir.Component, sc ir.DynScope)
	useFunc(fn *ir.Func, sc ir.DynScope)
	used(c *ir.Component, fn *ir.Func) bool
	stmts(stmts []ir.Stmt, sc ir.DynScope) []ir.Stmt
	expr(e ir.Expr, sc ir.DynScope) ir.Expr
}

// order is the walk both of run's passes take, so they reach the same
// declarations under the same tuples.
func (s *constSpec) order(o constOrder) {
	// Roots: the package body (where windows live), top-level vars, and test
	// functions are each entered with every const context at its default; a
	// provider inside overrides it for its subtree.
	s.pkg.Body = o.stmts(s.pkg.Body, s.root)
	for _, v := range s.pkg.Vars {
		v.Init = o.expr(v.Init, s.root)
	}
	for _, fn := range s.pkg.Funcs {
		if fn.IsTest && hasBody(fn) {
			fn.Block = o.stmts(fn.Block, s.root)
		}
	}
	// Any const-reading component or function not reached from a root is dead
	// code the optimizer will drop, but its reads must still be substituted so
	// none survives to codegen: it is entered at the defaults. A range over a
	// slice the walk appends copies to sees only the declarations it began with.
	for _, c := range s.pkg.Components {
		if s.readsAnyConst(c) && !o.used(c, nil) {
			o.useComp(c, s.root)
		}
	}
	for _, fn := range contextFuncs(s.pkg, s.extra) {
		if s.readsAnyConstFunc(fn) && !o.used(nil, fn) {
			o.useFunc(fn, s.root)
		}
	}
}

// constSpec carries the specializer's state across the recursive walk.
type constSpec struct {
	pkg    *ir.Package
	consts []*ir.Context
	extra  []*ir.Func
	reach  Reachable
	// root is the scope every root is entered under: nothing bound, so a const
	// read answers its default, and the slot table built before any body is
	// lowered.
	root ir.DynScope
	// compConsts and funcConsts are the const contexts a declaration reaches,
	// in declaration order: the tuple it is specialized on.
	compConsts map[*ir.Component][]*ir.Context
	funcConsts map[*ir.Func][]*ir.Context
	// multiComp and multiFunc are the declarations the first walk found
	// reached under more than one tuple, the only ones copied.
	multiComp map[*ir.Component]bool
	multiFunc map[*ir.Func]bool
	// compUse[c][key] is the component a call under tuple `key` must point at:
	// the original c for the first key it is reached under, a clone for each
	// further one. funcUse is the same for functions (free, methods, wrappers).
	compUse map[*ir.Component]map[string]*ir.Component
	funcUse map[*ir.Func]map[string]*ir.Func
	// pristine holds a clean copy of each declaration in multiComp/multiFunc,
	// taken before the original is lowered in place for its first tuple: a
	// clone for a later tuple is made from this, not from the original, which
	// by then has its reads folded to the first value.
	pristineComp map[*ir.Component]*ir.Component
	pristineFunc map[*ir.Func]*ir.Func
	// methodOwner maps a component method to its component, so a specialized
	// copy of it is appended to that component's Funcs (where it stays a method)
	// rather than to the package's free functions.
	methodOwner map[*ir.Func]*ir.Component
	names       map[string]bool
	err         error
}

func (s *constSpec) readsAnyConst(c *ir.Component) bool {
	return len(s.compTuple(c)) > 0
}

func (s *constSpec) readsAnyConstFunc(fn *ir.Func) bool {
	return len(s.funcTuple(fn)) > 0
}

// compTuple is the const contexts comp reaches, which is the tuple comp is
// specialized on; the rest do not reach it and need not key its clone.
func (s *constSpec) compTuple(c *ir.Component) []*ir.Context {
	if out, ok := s.compConsts[c]; ok {
		return out
	}
	var out []*ir.Context
	for _, ctx := range s.consts {
		if s.reach.Components[ctx][c] {
			out = append(out, ctx)
		}
	}
	s.compConsts[c] = out
	return out
}

func (s *constSpec) funcTuple(fn *ir.Func) []*ir.Context {
	if out, ok := s.funcConsts[fn]; ok {
		return out
	}
	var out []*ir.Context
	for _, ctx := range s.consts {
		if s.reach.Funcs[ctx][fn] {
			out = append(out, ctx)
		}
	}
	s.funcConsts[fn] = out
	return out
}

func (s *constSpec) used(c *ir.Component, fn *ir.Func) bool {
	if c != nil {
		return s.compUse[c] != nil
	}
	return s.funcUse[fn] != nil
}

func (s *constSpec) useComp(c *ir.Component, sc ir.DynScope) { s.specComponent(c, sc) }
func (s *constSpec) useFunc(fn *ir.Func, sc ir.DynScope)     { s.specFunc(fn, sc) }

// specComponent returns the component a call to comp under sc must point at,
// lowering each tuple's body exactly once: the first tuple a component is
// reached under is lowered in place, and each further one gets a clone appended
// to the package. sc is the call site's scope, which is what the callee's body
// is entered with.
func (s *constSpec) specComponent(comp *ir.Component, sc ir.DynScope) *ir.Component {
	key := sc.Key(s.compTuple(comp))
	if s.compUse[comp] == nil {
		s.compUse[comp] = map[string]*ir.Component{}
	}
	if existing, ok := s.compUse[comp][key]; ok {
		return existing
	}
	target := comp
	if len(s.compUse[comp]) == 0 {
		if s.multiComp[comp] {
			s.pristineComp[comp] = ir.InstantiateComponent(comp, nil)
		}
	} else {
		pristine := s.pristineComp[comp]
		if pristine == nil {
			s.fail("component %s", comp.Name)
			return comp
		}
		target = ir.InstantiateComponent(pristine, nil)
		target.Name = s.fresh(comp.Name)
		s.pkg.Components = append(s.pkg.Components, target)
	}
	// Record before lowering, so a recursive call to comp under the same tuple
	// finds this target instead of recursing without end.
	s.compUse[comp][key] = target
	target.Stmts = s.stmts(target.Stmts, sc)
	for _, v := range target.Vars {
		v.Init = s.expr(v.Init, sc)
	}
	return target
}

func (s *constSpec) specFunc(fn *ir.Func, sc ir.DynScope) *ir.Func {
	key := sc.Key(s.funcTuple(fn))
	if s.funcUse[fn] == nil {
		s.funcUse[fn] = map[string]*ir.Func{}
	}
	if existing, ok := s.funcUse[fn][key]; ok {
		return existing
	}
	target := fn
	if len(s.funcUse[fn]) == 0 {
		if s.multiFunc[fn] {
			s.pristineFunc[fn] = ir.CopyFunc(fn)
		}
	} else {
		pristine := s.pristineFunc[fn]
		if pristine == nil {
			s.fail("function %s", fn.Name)
			return fn
		}
		target = ir.CopyFunc(pristine)
		target.Name = s.fresh(fn.Name)
		// A method copy stays a method of its component; a free function's copy
		// joins the package's functions.
		if owner := s.methodOwner[fn]; owner != nil {
			owner.Funcs = append(owner.Funcs, target)
		} else {
			s.pkg.Funcs = append(s.pkg.Funcs, target)
		}
	}
	s.funcUse[fn][key] = target
	target.Block = s.stmts(target.Block, sc)
	return target
}

// fail records that the lowering reached a declaration under a tuple the first
// walk did not: the two walks disagree, and the declaration, lowered in place
// for its first tuple with no copy kept, cannot be specialized again.
func (s *constSpec) fail(format string, args ...any) {
	if s.err == nil {
		s.err = fmt.Errorf("const context: "+format+" reached under a tuple the analysis did not find", args...)
	}
}

// stmts lowers stmts under sc, then splices every const provider out of this
// block and of all blocks beneath it. Returns the (possibly reshaped) top
// block for the caller to store back.
func (s *constSpec) stmts(stmts []ir.Stmt, sc ir.DynScope) []ir.Stmt {
	w := &constWalker{pkg: s.pkg, s: s, o: s}
	if err := ir.RewriteScoped(stmts, sc, w.rewrite); err != nil {
		panic(err)
	}
	return spliceConstProviders(s.pkg, stmts)
}

func (s *constSpec) expr(e ir.Expr, sc ir.DynScope) ir.Expr {
	if e == nil {
		return nil
	}
	w := &constWalker{pkg: s.pkg, s: s, o: s}
	out, err := ir.RewriteExprScoped(e, sc, w.rewrite)
	if err != nil {
		panic(err)
	}
	return out
}

// constUses is run's first walk: it records each declaration's tuples and
// changes nothing.
type constUses struct {
	s     *constSpec
	comps map[*ir.Component]map[string]bool
	funcs map[*ir.Func]map[string]bool
}

func (a *constUses) used(c *ir.Component, fn *ir.Func) bool {
	if c != nil {
		return a.comps[c] != nil
	}
	return a.funcs[fn] != nil
}

func (a *constUses) useComp(c *ir.Component, sc ir.DynScope) {
	key := sc.Key(a.s.compTuple(c))
	if a.comps[c][key] {
		return
	}
	if a.comps[c] == nil {
		a.comps[c] = map[string]bool{}
	}
	a.comps[c][key] = true
	a.walk(c.Stmts, sc)
	for _, v := range c.Vars {
		a.walk(v.Init, sc)
	}
}

func (a *constUses) useFunc(fn *ir.Func, sc ir.DynScope) {
	key := sc.Key(a.s.funcTuple(fn))
	if a.funcs[fn][key] {
		return
	}
	if a.funcs[fn] == nil {
		a.funcs[fn] = map[string]bool{}
	}
	a.funcs[fn][key] = true
	a.walk(fn.Block, sc)
}

func (a *constUses) walk(root any, sc ir.DynScope) {
	w := &constWalker{pkg: a.s.pkg, s: a.s, o: a}
	_ = ir.WalkScoped(root, sc, w.find)
}

func (a *constUses) stmts(stmts []ir.Stmt, sc ir.DynScope) []ir.Stmt {
	a.walk(stmts, sc)
	return stmts
}

func (a *constUses) expr(e ir.Expr, sc ir.DynScope) ir.Expr {
	if e != nil {
		a.walk(e, sc)
	}
	return e
}

// constWalker is one scoped walk under the const pass: find is the first
// walk's callback, rewrite the second's. The walk says what each const
// context holds where -- a provider's value, a slot's -- and what turns on it
// -- a read, a call that must be specialized -- is answered here.
type constWalker struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	s          *constSpec
	o          constOrder
	bareCallee ir.Expr
}

func (w *constWalker) find(n ir.Node, sc ir.DynScope) error {
	switch x := n.(type) {
	case *ir.NodeInst:
		if x.Component.In(w.pkg) != nil && w.s.readsAnyConst(x.Component.In(w.pkg)) {
			w.o.useComp(x.Component.In(w.pkg), sc)
		}
	case *ir.Call:
		if fn := calledFunc(w.pkg, x); fn != nil && w.s.readsAnyConstFunc(fn) {
			w.o.useFunc(fn, sc)
		}
		if calledFunc(w.pkg, x) != x.Func.In(w.pkg) {
			w.bareCallee = x.Callee
		}
	case *ir.ContextRead:
		if x.Ref.In(w.pkg).Const {
			return ir.SkipDir
		}
	case *ir.Ident:
		if fn, ok := x.Sym.In(w.pkg).(*ir.Func); ok && ir.Expr(x) != w.bareCallee && w.s.readsAnyConstFunc(fn) {
			w.o.useFunc(fn, sc)
		}
	case *ir.Closure:
		if w.s.readsAnyConstFunc(x.Func.In(w.pkg)) {
			w.o.useFunc(x.Func.In(w.pkg), sc)
		}
	}
	return nil
}

func (w *constWalker) rewrite(n ir.Node, sc ir.DynScope) (ir.Node, error) {
	if w.s.err != nil {
		return n, ir.SkipAll
	}
	switch x := n.(type) {
	case *ir.NodeInst:
		// The walk binds the slots by the component it found here, before this
		// repoints it: a clone shares the original's slot structure.
		if orig := x.Component.In(w.pkg); orig != nil && w.s.readsAnyConst(orig) {
			x.Component = ir.RefTo(w.s.specComponent(orig, sc))
		}

	case *ir.Call:
		if fn := calledFunc(w.pkg, x); fn != nil && w.s.readsAnyConstFunc(fn) {
			sp := w.s.specFunc(fn, sc)
			if x.Func.In(w.pkg) != nil {
				x.Func = ir.RefTo(sp)
			} else if id, ok := x.Callee.(*ir.Ident); ok {
				id.Sym = ir.SymRef(sp)
				id.Name = sp.Name
			}
		}
		if calledFunc(w.pkg, x) != x.Func.In(w.pkg) {
			w.bareCallee = x.Callee
		}

	case *ir.ContextRead:
		if x.Ref.In(w.pkg).Const {
			v, _ := sc.Value(x.Ref.In(w.pkg))
			return ir.CloneExprSharingDecls(v), ir.SkipDir
		}

	case *ir.Ident:
		// A function taken as a value is bound where it is taken: specialize it
		// to the const values in scope here.
		if fn, ok := x.Sym.In(w.pkg).(*ir.Func); ok && ir.Expr(x) != w.bareCallee && w.s.readsAnyConstFunc(fn) {
			sp := w.s.specFunc(fn, sc)
			x.Sym = ir.SymRef(sp)
			x.Name = sp.Name
		}

	case *ir.Closure:
		if w.s.readsAnyConstFunc(x.Func.In(w.pkg)) {
			x.Func = ir.RefTo(w.s.specFunc(x.Func.In(w.pkg), sc))
		}
	}
	return n, nil
}

// spliceConstProviders replaces each const ContextProvider in any block under
// stmts with its children, leaving runtime providers standing for passContext.
func spliceConstProviders(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	return ir.RewriteBlocks(stmts, func(block []ir.Stmt) []ir.Stmt {
		if !slices.ContainsFunc(block, func(s ir.Stmt) bool {
			p, ok := s.(*ir.ContextProvider)
			return ok && p.Ref.In(pkg).Const
		}) {
			return block
		}
		out := make([]ir.Stmt, 0, len(block))
		for _, st := range block {
			if p, ok := st.(*ir.ContextProvider); ok && p.Ref.In(pkg).Const {
				out = append(out, p.Children...)
				continue
			}
			out = append(out, st)
		}
		return out
	})
}

// fresh returns a component or function name not yet used, base plus a numeric
// suffix, recording it so the next clone takes a different one.
func (s *constSpec) fresh(base string) string {
	for i := 1; ; i++ {
		name := fmt.Sprintf("%s__const%d", base, i)
		if !s.names[name] {
			s.names[name] = true
			return name
		}
	}
}
