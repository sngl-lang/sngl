package checker

import (
	"slices"

	"duckfam.us/sngl/ir"
)

// analyzeEffects computes a function's direct purity and its Reads/Writes sets
// by walking the checked IR body (fn.Block), using resolved identifier symbols
// rather than names. varSet is the set of *reactive* vars in scope (package +
// component vars, by pointer) — locals, params, loop vars, and consts are not
// members, so a write to a local that shadows a package var is correctly seen
// as internal, not a mutation of external state.
//
// This computes only *direct* effects. Transitive purity (a function that
// calls an impure one) is propagated separately by the call-graph fixed point
// in checkBodies, after every function has its direct purity.
func analyzeEffects(lib *ir.Builtins, f *ir.Func, varSet map[*ir.Var]struct{}) {
	w := &effectWalker{
		lib:    lib,
		vars:   varSet,
		reads:  make(map[*ir.Var]struct{}),
		writes: make(map[*ir.Var]struct{}),
		locals: freshLocals(f.Block),
		params: map[*ir.Param]bool{},
	}
	for _, p := range f.Params {
		w.params[p] = true
	}
	ir.Walk(f.Block, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && l.Func != nil {
			for _, p := range l.Func.Params {
				w.params[p] = true
			}
		}
		return nil
	})
	ir.Walk(f.Block, w.visit)

	switch {
	case f.Foreign.Name != "":
		// A #[foreign] function's purity is asserted by its mark, not read off
		// a body that only describes the foreign declaration (see buildFunc).
	case w.mutates:
		f.Purity = ir.PurityMutates
	case len(w.reads) > 0 || w.writesUntracked:
		f.Purity = ir.PurityReadonly
	default:
		f.Purity = ir.PurityPure
	}

	f.Reads = append(f.Reads[:0], w.readOrder...)
	f.Writes = append(f.Writes[:0], w.writeOrder...)
	f.WritesUntracked = w.writesUntracked
}

type effectWalker struct {
	// lib says which intrinsics write through their receiver.
	lib    *ir.Builtins
	vars   map[*ir.Var]struct{}
	reads  map[*ir.Var]struct{}
	writes map[*ir.Var]struct{}
	// readOrder and writeOrder are the same vars in the order the body first
	// names them, so Reads and Writes do not follow map iteration.
	readOrder, writeOrder []*ir.Var
	// locals are the vars the function declares itself whose value nothing else
	// holds (freshLocals), so writing into one is no effect.
	locals          map[*ir.Var]struct{}
	params          map[*ir.Param]bool
	mutates         bool
	writesUntracked bool
}

// externalVar returns the reactive var an expression refers to, or nil when the
// expression is not a plain identifier bound to a reactive var (i.e. it is a
// local/param/loop-var, a const, or a non-identifier).
func (w *effectWalker) externalVar(e ir.Expr) *ir.Var {
	id, ok := e.(*ir.Ident)
	if !ok {
		return nil
	}
	v, ok := id.Sym.Raw.(*ir.Var)
	if !ok {
		return nil
	}
	if _, ok := w.vars[v]; ok {
		return v
	}
	return nil
}

// visit is the shared-visitor callback for the effect analysis. An Assign/Toggle
// target is a write (via recordWrite), not a read, so those nodes are pruned
// (SkipDir) and their read-bearing operands walked explicitly; raising an event is an
// observable side effect; every other expression records a read of an external
// reactive var. Every other statement is descended into by the walker, which
// visits its expressions (recording reads) and reaches statements nested inside
// handler, timer, and lambda/closure bodies.
func (w *effectWalker) visit(n ir.Node) error {
	switch x := n.(type) {
	case *ir.Assign:
		w.recordWrite(x.Target)
		ir.Walk(x.Value, w.visit)
		return ir.SkipDir
	case *ir.Toggle:
		w.recordWrite(x.Target)
		return ir.SkipDir
	case *ir.CallStmt:
		// Raising an event runs the caller's handler — an observable side
		// effect. Args are read; the walker descends into them.
		if event, _ := ir.Raised(x); event != nil {
			w.mutates = true
		}
	case *ir.Call:
		// `l.push(x)` is a call, and push is the only form push has. The
		// receiver is named by the intrinsic's own MutatesReceiver, which is
		// what passReactivity reads for the same question -- so the two agree
		// on what a write is without either of them listing method names.
		//
		// The call is judged here, by what its receiver is, and the call-graph
		// fixed point does not lift the caller to the callee's own purity
		// (calledEffects): a list the function built itself is a write
		// nothing outside the call sees, and anything else -- a parameter, a
		// loop variable, a field -- may be a value the caller holds.
		if x.Func.Raw != nil && x.Func.Raw.Intrinsic != "" && len(x.Args) > 0 {
			if def, ok := w.lib.IntrinsicByName(x.Func.Raw.Intrinsic); ok && def.MutatesReceiver {
				recv := x.Args[0].Value
				if v := w.rootVar(recv); v != nil {
					w.write(v)
				} else if !w.freshLocal(recv) {
					w.mutates = true
				}
			}
		}
	case ir.Expr:
		if v := w.externalVar(x); v != nil {
			w.read(v)
		}
	}
	return nil
}

// recordWrite classifies an assignment/toggle target. A plain identifier bound
// to a reactive var is a mutation of external state; a plain identifier bound
// to a local/param is internal (pure). Any other target shape (field, index,
// deref) may reach external state, so it is treated conservatively as a
// mutation. The target is also walked for reads (e.g. `m[k] = v` reads m, k).
func (w *effectWalker) recordWrite(target ir.Expr) {
	if v := w.externalVar(target); v != nil {
		w.write(v)
		return
	}
	if id, ok := target.(*ir.Ident); ok {
		// A parameter the function does not declare is a two-way prop, whose
		// writes are the caller's.
		if p, ok := id.Sym.Raw.(*ir.Param); ok && !w.params[p] {
			w.mutates = true
		}
		return
	}
	// A field or element of a value the function built itself: filling in a
	// struct field by field (`ret.r = …` in color.lighten) writes nothing
	// outside the call.
	if w.rootLocal(target) {
		ir.Walk(target, w.visit)
		return
	}
	// Field/index target: conservatively a side effect, and a write of the var
	// at the root of the chain. `u.score += 10` and `items[i] = x` are writes
	// of `u` and `items`, which is how passReactivity has always read them --
	// recording only `mutates` here left Writes naming a strictly narrower set
	// than the one the lowering acts on. The target is still walked for the
	// reads it performs (`m[k] = v` reads m and k).
	if v := w.rootVar(target); v != nil {
		w.write(v)
	} else {
		w.mutates = true
	}
	ir.Walk(target, w.visit)
}

// freshLocals is the vars a block declares that hold a value of their own: one
// of a type every store copies (ir.HoldsValue), and one started from a fresh
// value and never assigned anything else whole -- `ret = c` would make a color
// c's on a host that shares it.
func freshLocals(block []ir.Stmt) map[*ir.Var]struct{} {
	out := map[*ir.Var]struct{}{}
	shared := map[*ir.Var]bool{}
	ir.Walk(block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil && (ir.HoldsValue(x.Sym.Type) || freshValue(x.Init)) {
				out[x.Sym] = struct{}{}
			}
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok && !freshValue(x.Value) {
				if v, ok := id.Sym.Raw.(*ir.Var); ok && !ir.HoldsValue(v.Type) {
					shared[v] = true
				}
			}
		}
		return nil
	})
	for v := range shared {
		delete(out, v)
	}
	return out
}

// freshValue reports whether an initializer is a value nothing else holds:
// none, or a literal built where it is written.
func freshValue(init ir.Expr) bool {
	switch init.(type) {
	case nil, *ir.Literal, *ir.StructLit, *ir.ListLit, *ir.MapLitIR:
		return true
	}
	return false
}

// rootLocal reports whether target is a field or element of a var the function
// declared fresh, at any depth that stays inside values a store copies. A step
// through anything else -- a box, a host's type -- may reach what another holds.
func (w *effectWalker) rootLocal(target ir.Expr) bool {
	for {
		switch n := target.(type) {
		case *ir.Select:
			target = n.Operand
		case *ir.Index:
			target = n.Operand
		default:
			return false
		}
		if id, ok := target.(*ir.Ident); ok {
			v, ok := id.Sym.Raw.(*ir.Var)
			if !ok {
				return false
			}
			_, local := w.locals[v]
			return local
		}
		if !ir.HoldsValue(target.ExprType()) {
			return false
		}
	}
}

// freshLocal reports whether e names a var the function declared fresh, or
// one field or element of one (rootLocal).
func (w *effectWalker) freshLocal(e ir.Expr) bool {
	if id, ok := e.(*ir.Ident); ok {
		v, ok := id.Sym.Raw.(*ir.Var)
		if !ok {
			return false
		}
		_, local := w.locals[v]
		return local
	}
	return w.rootLocal(e)
}

// rootVar peels a Select/Index chain to the reactive var it is rooted at, or
// nil when it is rooted at anything else. Reactivity tracks a whole var, so a
// write to any part of one is a write to it.
func (w *effectWalker) rootVar(e ir.Expr) *ir.Var {
	for {
		switch n := e.(type) {
		case *ir.Select:
			e = n.Operand
		case *ir.Index:
			e = n.Operand
		default:
			return w.externalVar(e)
		}
	}
}

// AnalyzeSynthesizedFunc gives fn, a function the build wrote after the
// check, the Purity, Reads and Writes the checker's own analysis gives one
// written in source: its direct effects over the state it can reach, then the
// highest purity of what it calls. owner is the component fn joins, or nil for
// the package. The lowering reads both -- what a key reads is which writes
// settle it -- so a function without them would be a key nothing rekeys.
func AnalyzeSynthesizedFunc(pkg *ir.Package, owner *ir.Component, fn *ir.Func) {
	analyzeEffects(ir.Published(), fn, stateVars(pkg, owner))
	raiseToCalled(fn)
}

// ProgramVars is the state the program itself holds: its package vars, and
// those its body declares in a block.
func ProgramVars(pkg *ir.Package) []*ir.Var {
	return slices.Concat(pkg.Vars, viewStateVars(pkg.Body))
}

// stateVars is the state a function owner declares can read and write: the
// package's vars, and the owner's when it is a component. A var written in a
// block of a view counts as its owner's -- the checker leaves it an
// ir.LocalVar where it stands, and passHoistState later moves it there -- and
// so does one an override body declares, which is the body the target
// renders. Left out, a write to one is recorded nowhere, and the function
// writing it reads as pure, which is const-foldable.
//
// The set is by pointer, so a local shadowing one of these is not in it.
func stateVars(pkg *ir.Package, owner *ir.Component) map[*ir.Var]struct{} {
	set := map[*ir.Var]struct{}{}
	add := func(vs []*ir.Var) {
		for _, v := range vs {
			set[v] = struct{}{}
		}
	}
	add(pkg.Vars)
	add(viewStateVars(pkg.Body))
	if owner != nil {
		add(owner.Vars)
		add(viewStateVars(owner.Stmts))
		bodies := []map[string]ir.Override{owner.PlatformOverrides, owner.LanguageOverrides}
		if added := pkg.Overlay.Overrides[owner]; added != nil {
			bodies = append(bodies, added.Platform, added.Language)
		}
		for _, overrides := range bodies {
			for _, b := range overrides {
				add(b.Vars)
				add(viewStateVars(b.Stmts))
			}
		}
	}
	return set
}

// viewStateVars is the state the blocks of a view declare: a `var` written
// anywhere below the top level of a body -- a node's block, an `if`'s -- which
// the checker leaves an ir.LocalVar where it stands. Only the view's own
// blocks: a handler's local is a handler's.
func viewStateVars(stmts []ir.Stmt) []*ir.Var {
	var out []*ir.Var
	for _, s := range stmts {
		for _, b := range ir.ViewBlocks(s) {
			ir.WalkView(*b, func(s ir.Stmt) bool {
				if lv, ok := s.(*ir.LocalVar); ok && lv.Sym != nil {
					out = append(out, lv.Sym)
				}
				return true
			})
		}
	}
	return out
}

func (w *effectWalker) read(v *ir.Var) {
	if _, ok := w.reads[v]; !ok {
		w.reads[v] = struct{}{}
		w.readOrder = append(w.readOrder, v)
	}
}

func (w *effectWalker) write(v *ir.Var) {
	if v.Untracked {
		w.writesUntracked = true
		return
	}
	w.mutates = true
	if _, ok := w.writes[v]; !ok {
		w.writes[v] = struct{}{}
		w.writeOrder = append(w.writeOrder, v)
	}
}
