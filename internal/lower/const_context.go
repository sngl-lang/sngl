package lower

import (
	"fmt"
	"slices"
	"strings"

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
		reach:        computeReachability(pkg, extra),
		slots:        computeSlotEnvs(pkg),
		defaults:     map[*ir.Context]ir.Expr{},
		compUse:      map[*ir.Component]map[string]*ir.Component{},
		funcUse:      map[*ir.Func]map[string]*ir.Func{},
		pristineComp: map[*ir.Component]*ir.Component{},
		pristineFunc: map[*ir.Func]*ir.Func{},
		methodOwner:  map[*ir.Func]*ir.Component{},
		names:        map[string]bool{},
	}
	for _, ctx := range consts {
		s.defaults[ctx] = ctx.Default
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

	// Roots: the package body (where windows live), top-level vars, and test
	// functions are each entered with every const context at its default; a
	// provider inside overrides it for its subtree.
	pkg.Body = s.lowerStmts(pkg.Body, s.rootActive())
	for _, v := range pkg.Vars {
		v.Init = s.lowerExpr(v.Init, s.rootActive())
	}
	for _, fn := range pkg.Funcs {
		if fn.IsTest && hasBody(fn) {
			fn.Block = s.lowerStmts(fn.Block, s.rootActive())
		}
	}

	// Any const-reading component or function not reached from a root is dead
	// code the optimizer will drop, but its reads must still be substituted so
	// none survives to codegen: lower it in place at the defaults.
	for _, c := range pkg.Components {
		if s.readsAnyConst(c) && s.compUse[c] == nil {
			entry := s.entryActiveComp(c, s.rootActive())
			s.compUse[c] = map[string]*ir.Component{s.tupleKey(entry): c}
			s.lowerComponentInPlace(c, entry)
		}
	}
	for _, fn := range contextFuncs(pkg, extra) {
		if s.readsAnyConstFunc(fn) && s.funcUse[fn] == nil {
			entry := s.entryActiveFunc(fn, s.rootActive())
			s.funcUse[fn] = map[string]*ir.Func{s.tupleKey(entry): fn}
			s.lowerFuncInPlace(fn, entry)
		}
	}

	// Done: passContext must not also thread these.
	pkg.Contexts = slices.DeleteFunc(pkg.Contexts, func(ctx *ir.Context) bool { return ctx.Const })
	return nil
}

// constSpec carries the specializer's state across the recursive walk.
type constSpec struct {
	pkg      *ir.Package
	consts   []*ir.Context
	reach    Reachable
	slots    slotEnvs
	defaults map[*ir.Context]ir.Expr
	// compUse[c][key] is the component a call under value-key `key` must point
	// at: the original c for the first key it is reached under, a clone for each
	// further one. funcUse is the same for functions (free, methods, wrappers).
	compUse map[*ir.Component]map[string]*ir.Component
	funcUse map[*ir.Func]map[string]*ir.Func
	// pristine holds a clean clone of each specialized declaration's body,
	// snapshotted before the original is lowered in place for its first tuple:
	// a clone for a later tuple is made from this, not from the mutated
	// original, which by then has its reads already folded to the first value.
	pristineComp map[*ir.Component]*ir.Component
	pristineFunc map[*ir.Func]*ir.Func
	// methodOwner maps a component method to its component, so a specialized
	// copy of it is appended to that component's Funcs (where it stays a method)
	// rather than to the package's free functions.
	methodOwner map[*ir.Func]*ir.Component
	names       map[string]bool
}

func (s *constSpec) rootActive() map[*ir.Context]ir.Expr {
	out := make(map[*ir.Context]ir.Expr, len(s.consts))
	for _, ctx := range s.consts {
		out[ctx] = ctx.Default
	}
	return out
}

func (s *constSpec) readsAnyConst(c *ir.Component) bool {
	for _, ctx := range s.consts {
		if s.reach.Components[ctx][c] {
			return true
		}
	}
	return false
}

func (s *constSpec) readsAnyConstFunc(fn *ir.Func) bool {
	for _, ctx := range s.consts {
		if s.reach.Funcs[ctx][fn] {
			return true
		}
	}
	return false
}

// entryActiveComp restricts active to the const contexts comp reaches, which is
// the tuple comp is specialized on; the rest do not reach it and need not key
// its clone.
func (s *constSpec) entryActiveComp(comp *ir.Component, active map[*ir.Context]ir.Expr) map[*ir.Context]ir.Expr {
	out := map[*ir.Context]ir.Expr{}
	for _, ctx := range s.consts {
		if s.reach.Components[ctx][comp] {
			out[ctx] = s.valueOf(ctx, active)
		}
	}
	return out
}

func (s *constSpec) entryActiveFunc(fn *ir.Func, active map[*ir.Context]ir.Expr) map[*ir.Context]ir.Expr {
	out := map[*ir.Context]ir.Expr{}
	for _, ctx := range s.consts {
		if s.reach.Funcs[ctx][fn] {
			out[ctx] = s.valueOf(ctx, active)
		}
	}
	return out
}

func (s *constSpec) valueOf(ctx *ir.Context, active map[*ir.Context]ir.Expr) ir.Expr {
	if v, ok := active[ctx]; ok {
		return v
	}
	return s.defaults[ctx]
}

// specComponent returns the component a call to comp under `active` must point
// at, specializing (cloning) comp per distinct value tuple and lowering each
// body exactly once. The first tuple a component is reached under is lowered in
// place; each further tuple gets a clone appended to the package.
func (s *constSpec) specComponent(comp *ir.Component, active map[*ir.Context]ir.Expr) *ir.Component {
	entry := s.entryActiveComp(comp, active)
	key := s.tupleKey(entry)
	if s.compUse[comp] == nil {
		s.compUse[comp] = map[string]*ir.Component{}
	}
	if existing, ok := s.compUse[comp][key]; ok {
		return existing
	}
	// First tuple: snapshot a clean copy, then lower the original in place.
	// Later tuples: clone from the clean copy, since the original is folded now.
	target := comp
	if len(s.compUse[comp]) == 0 {
		s.pristineComp[comp] = ir.InstantiateComponent(comp, nil)
	} else {
		target = ir.InstantiateComponent(s.pristineComp[comp], nil)
		target.Name = s.fresh(comp.Name)
		s.pkg.Components = append(s.pkg.Components, target)
	}
	// Record before lowering, so a recursive call to comp under the same tuple
	// finds this target instead of recursing without end.
	s.compUse[comp][key] = target
	s.lowerComponentInPlace(target, entry)
	return target
}

func (s *constSpec) specFunc(fn *ir.Func, active map[*ir.Context]ir.Expr) *ir.Func {
	entry := s.entryActiveFunc(fn, active)
	key := s.tupleKey(entry)
	if s.funcUse[fn] == nil {
		s.funcUse[fn] = map[string]*ir.Func{}
	}
	if existing, ok := s.funcUse[fn][key]; ok {
		return existing
	}
	target := fn
	if len(s.funcUse[fn]) == 0 {
		s.pristineFunc[fn] = ir.CopyFunc(fn)
	} else {
		target = ir.CopyFunc(s.pristineFunc[fn])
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
	s.lowerFuncInPlace(target, entry)
	return target
}

// lowerComponentInPlace lowers a component's body and vars under its entry
// tuple: substituting const reads, splicing const providers, and specializing
// every callee it reaches.
func (s *constSpec) lowerComponentInPlace(comp *ir.Component, entry map[*ir.Context]ir.Expr) {
	comp.Stmts = s.lowerStmts(comp.Stmts, entry)
	for _, v := range comp.Vars {
		v.Init = s.lowerExpr(v.Init, entry)
	}
}

func (s *constSpec) lowerFuncInPlace(fn *ir.Func, entry map[*ir.Context]ir.Expr) {
	fn.Block = s.lowerStmts(fn.Block, entry)
}

// lowerStmts walks stmts under active, then splices every const provider out of
// this block and of all blocks beneath it. Returns the (possibly reshaped) top
// block for the caller to store back.
func (s *constSpec) lowerStmts(stmts []ir.Stmt, active map[*ir.Context]ir.Expr) []ir.Stmt {
	s.lowerScope(stmts, active)
	return spliceConstProviders(stmts)
}

// lowerScope walks stmts under active without splicing: the splice is done once
// from the top block by lowerStmts. Nested scopes standing under other values
// recurse through here with their own active.
func (s *constSpec) lowerScope(stmts []ir.Stmt, active map[*ir.Context]ir.Expr) {
	w := &constWalker{s: s, active: active}
	if err := ir.Rewrite(stmts, w.visit); err != nil {
		panic(err)
	}
}

func (s *constSpec) lowerExpr(e ir.Expr, active map[*ir.Context]ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	w := &constWalker{s: s, active: active}
	out, err := ir.RewriteExpr(e, w.visit)
	if err != nil {
		panic(err)
	}
	return out
}

// constWalker is one ir.Rewrite over a scope holding one set of active const
// values. What turns on a const context -- a read, a provider, a call that must
// be specialized -- is answered here; a subtree standing under other values is
// walked by a walker of its own and skipped by this one.
type constWalker struct {
	s          *constSpec
	active     map[*ir.Context]ir.Expr
	bareCallee ir.Expr
}

func (w *constWalker) visit(n ir.Node) (ir.Node, error) {
	switch x := n.(type) {
	case *ir.ContextProvider:
		// A runtime provider is left standing for passContext, but a const read
		// may sit inside its subtree, so descend under the same const values. A
		// const provider overrides its context for its children, and is spliced
		// away afterward.
		x.Value = w.s.lowerExpr(x.Value, w.active)
		inner := w.active
		if x.Ref.Const {
			inner = copyExprMap(w.active)
			inner[x.Ref] = x.Value
		}
		w.s.lowerScope(x.Children, inner)
		return x, ir.SkipDir

	case *ir.NodeInst:
		orig := x.Component
		if orig != nil && w.s.readsAnyConst(orig) {
			x.Component = w.s.specComponent(orig, w.active)
		}
		for i := range x.Props {
			x.Props[i].Value = w.s.lowerExpr(x.Props[i].Value, w.active)
		}
		for i := range x.Handlers {
			w.lowerHandler(&x.Handlers[i])
		}
		// A slot population renders where the callee inserts it, under the
		// providers the callee wraps that insertion in (slotActive), even though
		// it is written here. The env is the original callee's: a clone shares
		// its slot structure.
		env := w.s.slots[orig]
		entry := w.active
		if len(env) > 0 {
			entry = w.calleeEntry(w.active)
		}
		w.s.lowerScope(x.Children, w.slotActive(w.active, entry, env[""]))
		for _, name := range ir.SlotNames(x.Slots) {
			w.s.lowerScope(x.Slots[name].Body, w.slotActive(w.active, entry, env[name]))
		}
		return x, ir.SkipDir

	case *ir.Call:
		if fn := calledFunc(x); fn != nil && w.s.readsAnyConstFunc(fn) {
			sp := w.s.specFunc(fn, w.active)
			if x.Func != nil {
				x.Func = sp
			} else if id, ok := x.Callee.(*ir.Ident); ok {
				id.Sym = sp
				id.Name = sp.Name
			}
		}
		if calledFunc(x) != x.Func {
			w.bareCallee = x.Callee
		}

	case *ir.ContextRead:
		if x.Ref.Const {
			return ir.CloneExprSharingDecls(w.s.valueOf(x.Ref, w.active)), ir.SkipDir
		}

	case *ir.Ident:
		// A function taken as a value is bound where it is taken: specialize it
		// to the const values in scope here.
		if fn, ok := x.Sym.(*ir.Func); ok && ir.Expr(x) != w.bareCallee && w.s.readsAnyConstFunc(fn) {
			sp := w.s.specFunc(fn, w.active)
			x.Sym = sp
			x.Name = sp.Name
		}

	case *ir.Closure:
		if w.s.readsAnyConstFunc(x.Func) {
			x.Func = w.s.specFunc(x.Func, w.active)
		}
	}
	return n, nil
}

func (w *constWalker) lowerHandler(h *ir.EventHandler) {
	if h != nil && h.Func != nil {
		w.s.lowerScope(h.Func.Block, w.active)
	}
}

// calleeEntry is what a callee reads for each const context on entry: the value
// active here, or the default where none is.
func (w *constWalker) calleeEntry(active map[*ir.Context]ir.Expr) map[*ir.Context]ir.Expr {
	out := copyExprMap(active)
	for _, ctx := range w.s.consts {
		if _, ok := out[ctx]; !ok {
			out[ctx] = w.s.defaults[ctx]
		}
	}
	return out
}

// slotActive is the active map for content written into a callee's slot: the
// caller's own values, overridden by whatever the callee's body wraps that slot
// in (recorded by computeSlotEnvs in the callee's terms, substituted against
// its entry).
func (w *constWalker) slotActive(active, entry, env map[*ir.Context]ir.Expr) map[*ir.Context]ir.Expr {
	if len(env) == 0 {
		return active
	}
	out := copyExprMap(active)
	for ctx, ex := range env {
		if !ctx.Const {
			continue
		}
		out[ctx] = substituteReads(ex, entry)
	}
	return out
}

// spliceConstProviders replaces each const ContextProvider in any block under
// stmts with its children, leaving runtime providers standing for passContext.
func spliceConstProviders(stmts []ir.Stmt) []ir.Stmt {
	return ir.RewriteBlocks(stmts, func(block []ir.Stmt) []ir.Stmt {
		if !slices.ContainsFunc(block, func(s ir.Stmt) bool {
			p, ok := s.(*ir.ContextProvider)
			return ok && p.Ref.Const
		}) {
			return block
		}
		out := make([]ir.Stmt, 0, len(block))
		for _, st := range block {
			if p, ok := st.(*ir.ContextProvider); ok && p.Ref.Const {
				out = append(out, p.Children...)
				continue
			}
			out = append(out, st)
		}
		return out
	})
}

// tupleKey is a stable key for a value tuple: the contexts in declaration
// order, each with a structural key of its const value. Equal values share a
// key (one clone); distinct values do not.
func (s *constSpec) tupleKey(active map[*ir.Context]ir.Expr) string {
	var b strings.Builder
	for _, ctx := range s.consts {
		v, ok := active[ctx]
		if !ok {
			continue
		}
		b.WriteString(ctx.Name)
		b.WriteByte('=')
		b.WriteString(constExprKey(v))
		b.WriteByte(';')
	}
	return b.String()
}

// constExprKey renders a structural key for a constant expression. Two reads of
// the same enum member, const or target node resolve to the same symbol, so
// keying an Ident by its symbol identity makes equal values merge. A shape it
// does not recognize keys by position, which only over-specializes (a separate
// clone for a value that might have merged) and never merges two distinct ones.
func constExprKey(e ir.Expr) string {
	switch x := e.(type) {
	case *ir.Literal:
		return fmt.Sprintf("lit(%v:%v)", x.Type, x.Value)
	case *ir.Ident:
		if x.Sym != nil {
			return fmt.Sprintf("sym(%p)", x.Sym)
		}
		return "id(" + x.Name + ")"
	case *ir.Select:
		return "sel(" + constExprKey(x.Operand) + "." + x.Field + ")"
	case *ir.Binary:
		return fmt.Sprintf("bin(%v,%s,%s)", x.Op, constExprKey(x.Left), constExprKey(x.Right))
	case *ir.Unary:
		return fmt.Sprintf("un(%v,%s)", x.Op, constExprKey(x.Operand))
	case nil:
		return "nil"
	default:
		return fmt.Sprintf("node(%p)", e)
	}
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
