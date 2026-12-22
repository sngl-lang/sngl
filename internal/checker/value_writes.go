package checker

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// checkValueFuncWrites refuses a function that returns a value and writes
// state, directly or through what it calls. A host's own effect is not the
// program's state, so a native that has one is callable anywhere, and what a
// call of one can write is what it is handed: a `ref`, or a func it runs.
//
// A target's package is that host written in SNGL -- a window procedure
// answers what C asks of it and records the window it was asked about -- so
// its functions are natives here and what they keep is the host's.
//
// A value function is taken at its word by its callers, so each write is
// reported once, at the function nearest to it.
func (c *checker) checkValueFuncWrites(pkg *ir.Package, funcs []*ir.Func) {
	if isTargetPackage(pkg) {
		return
	}
	w := &writeFinder{pkg: pkg, sums: map[*ir.Func]*writeSummary{}, inits: map[ir.Symbol][]ir.Expr{}}
	seen := map[*ir.Func]bool{}
	reported := map[ast.Pos]bool{}
	judge := func(fn *ir.Func, label string, pos ast.Pos) {
		if fn == nil || seen[fn] {
			return
		}
		seen[fn] = true
		if fn.Untracked || !returnsValue(fn.Return) {
			return
		}
		for _, e := range w.of(fn).effects {
			if p, ok := e.root.(*ir.Param); ok && e.runs && slices.Contains(fn.Params, p) {
				continue
			}
			// checkConstFuncs has reported any other write of a const func.
			if _, ok := e.root.(*ir.Param); !ok && fn.Const {
				return
			}
			if e.pos.IsSet() {
				pos = e.pos
			}
			if !reported[pos] {
				reported[pos] = true
				hint := ""
				if fn.KtOverride != "" {
					hint = "; one the host calls may where it is marked #[macro.untracked]"
				}
				c.error(pos, "%s returns a value, so it may not %s %s%s", label, e.verb, e.object, hint)
			}
			return
		}
	}
	lambdas := func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			if l, ok := n.(*ir.Lambda); ok && l.Func != nil {
				var pos ast.Pos
				if l.AST != nil {
					pos = *l.AST.ExprPos()
				}
				judge(l.Func, "func literal", pos)
			}
			return nil
		})
	}
	for _, fn := range funcs {
		judge(fn, "func "+funcDeclName(fn), funcDeclPos(fn))
		for _, body := range w.bodies(fn) {
			lambdas(body)
		}
	}
	lambdas(pkg)
	overridden := bySymName(maps.Keys(pkg.Overlay.Overrides))
	for _, comp := range pkg.Components {
		overridden = append(overridden, comp)
	}
	for _, sym := range overridden {
		for _, o := range overridesIn(pkg, sym) {
			lambdas(o.Stmts)
			for _, v := range o.Vars {
				lambdas(v.Init)
			}
		}
	}
}

func isTargetPackage(pkg *ir.Package) bool {
	if pkg == nil {
		return false
	}
	_, ok := targetNamespaceName(strings.TrimPrefix(pkg.Path, "sngl:"))
	return ok
}

// declaredFuncs is every func pkg declares, an override's body included, a
// program's overrides of another package's component among them.
func (c *checker) declaredFuncs(pkg *ir.Package) []*ir.Func {
	funcs := slices.Clone(pkg.Funcs)
	for _, comp := range pkg.Components {
		funcs = append(funcs, ir.BodyFuncs(comp)...)
	}
	for _, sym := range bySymName(maps.Keys(pkg.Overlay.Overrides)) {
		if fn, ok := sym.(*ir.Func); ok {
			funcs = append(funcs, fn)
			continue
		}
		for _, o := range overridesIn(pkg, sym) {
			funcs = append(funcs, o.Funcs...)
		}
	}
	return funcs
}

func returnsValue(t *ir.Type) bool {
	return t != nil && t.Kind != ir.TypeVoid && t.Kind != ir.TypeInvalid
}

// overridesIn is the per-target bodies sym has in pkg: its declaration's and
// the ones pkg adds.
func overridesIn(pkg *ir.Package, sym ir.Symbol) []ir.Override {
	var out []ir.Override
	for _, o := range []*ir.Overrides{ir.OverridesOf(sym), pkg.Overlay.Overrides[sym]} {
		if o != nil {
			out = append(out, sortedOverrides(o.Platform)...)
			out = append(out, sortedOverrides(o.Language)...)
		}
	}
	return out
}

// bodies is every body fn runs: its own, unless that only describes a host's
// function, and each target's override.
func (w *writeFinder) bodies(fn *ir.Func) [][]ir.Stmt {
	if isTargetPackage(fn.Pkg) {
		return nil
	}
	var out [][]ir.Stmt
	if hasDeclaredBody(fn) && fn.Foreign.Name == "" {
		out = append(out, fn.Block)
	}
	for _, o := range overridesIn(w.pkg, fn) {
		out = append(out, o.Stmts)
	}
	return out
}

func sortedOverrides(m map[string]ir.Override) []ir.Override {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	slices.Sort(names)
	out := make([]ir.Override, len(names))
	for i, name := range names {
		out[i] = m[name]
	}
	return out
}

// writeEffect is one write a body makes outside itself. root is what it is
// reached through: a var, a parameter, or nil for state no expression names.
// runs says it is what a func held by the parameter root does, which only a
// caller can say.
type writeEffect struct {
	root         ir.Symbol
	runs         bool
	pos          ast.Pos
	verb, object string
}

type writeSummary struct {
	effects      []writeEffect
	active, done bool
	pass         int
}

type writeFinder struct {
	pkg  *ir.Package
	sums map[*ir.Func]*writeSummary
	// inits is each local's initializer and what is assigned it whole, which
	// is where a local holding a ref or a func got it.
	inits map[ir.Symbol][]ir.Expr
	pass  int
	// partial says a summary was read while it was being computed, so the
	// pass is repeated until none grows.
	partial, grew bool
}

func (w *writeFinder) of(fn *ir.Func) *writeSummary {
	for {
		w.pass++
		w.partial, w.grew = false, false
		s := w.visit(fn)
		if w.partial && w.grew {
			continue
		}
		for _, s := range w.sums {
			s.done = true
		}
		return s
	}
}

func (w *writeFinder) visit(fn *ir.Func) *writeSummary {
	s := w.sums[fn]
	if s == nil {
		s = &writeSummary{}
		w.sums[fn] = s
	}
	if s.done || s.pass == w.pass {
		w.partial = w.partial || s.active
		return s
	}
	s.pass, s.active = w.pass, true
	defer func() { s.active = false }()
	b := &writeBody{writeFinder: w, sum: s, kept: true, own: map[ir.Symbol]bool{}}
	b.params(fn)
	for _, o := range overridesIn(w.pkg, fn) {
		if o.RecvParam != nil {
			b.own[o.RecvParam] = true
		}
	}
	for _, body := range w.bodies(fn) {
		b.read(body)
	}
	return s
}

// writeBody reads one function's bodies, or a func literal's, for the writes
// that land outside it.
type writeBody struct {
	*writeFinder
	sum *writeSummary
	// kept says sum outlives the pass, as a declared function's does.
	kept bool
	own  map[ir.Symbol]bool
}

func (b *writeBody) params(fn *ir.Func) {
	for _, p := range fn.Params {
		b.own[p] = true
	}
	if fn.RecvParam != nil {
		b.own[fn.RecvParam] = true
	}
}

func (b *writeBody) read(body []ir.Stmt) {
	_ = ir.Walk(body, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.LocalVar:
			if x.Sym != nil {
				b.own[x.Sym] = true
				if x.Init != nil && !slices.Contains(b.inits[x.Sym], x.Init) {
					b.inits[x.Sym] = append(b.inits[x.Sym], x.Init)
				}
			}
		case *ir.For:
			if x.KeySym != nil {
				b.own[x.KeySym] = true
			}
			if x.ValueSym != nil {
				b.own[x.ValueSym] = true
			}
			if x.RefElem {
				elem := x.ValueSym
				if elem == nil {
					elem = x.KeySym
				}
				b.inits[elem] = []ir.Expr{&ir.Unary{Op: ast.UnaryAddr, Operand: x.Iter}}
			}
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok && x.Value != nil && !slices.Contains(b.inits[id.Sym.Raw], x.Value) {
				b.inits[id.Sym.Raw] = append(b.inits[id.Sym.Raw], x.Value)
			}
		case *ir.Call:
			if x.ErrorHandler != nil && x.ErrorHandler.Func != nil {
				b.params(x.ErrorHandler.Func)
			}
		}
		return nil
	})
	_ = ir.Walk(body, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			return ir.SkipDir
		case *ir.Assign:
			b.place(x.Target, b.writeAt(writePos(x.Target, x.AST)), nil)
		case *ir.Toggle:
			b.place(x.Target, b.writeAt(writePos(x.Target, x.AST)), nil)
		case *ir.Emit:
			b.add(writeEffect{pos: emitPos(x), verb: "emit", object: strconv.Quote(x.Name)})
		case *ir.Call:
			b.call(x)
		}
		return nil
	})
}

func writePos(target ir.Expr, at ast.Stmt) ast.Pos {
	if pos := exprIdentPos(target); pos.IsSet() {
		return pos
	}
	if p := stmtPos(at); p != nil {
		return *p
	}
	return ast.Pos{}
}

// add keeps e unless it stays inside the function: a write of the function's
// own local, or of a parameter that is a copy. A write of an untracked var is
// no write of state.
func (b *writeBody) add(e writeEffect) {
	if v, ok := e.root.(*ir.Var); ok && v.Untracked {
		return
	}
	if e.root != nil && b.own[e.root] && !e.runs {
		if p, ok := e.root.(*ir.Param); !ok || !passedByRef(p) {
			return
		}
	}
	for _, have := range b.sum.effects {
		if have.root == e.root && have.runs == e.runs {
			return
		}
	}
	b.sum.effects = append(b.sum.effects, e)
	b.grew = b.grew || b.kept
}

// passedByRef reports whether a write of p is a write of what the caller
// holds: a `ref`, or the ambient receiver of a method written in its type.
func passedByRef(p *ir.Param) bool {
	return p.Type != nil && p.Type.Kind == ir.TypeRef || p.Receiver && p.Ambient
}

// found is what a walk to a write's root reports: the root, and how the
// place is named.
type found func(root ir.Symbol, name string)

func (b *writeBody) writeAt(pos ast.Pos) found {
	return func(root ir.Symbol, name string) {
		b.add(writeEffect{root: root, pos: pos, verb: "write", object: name})
	}
}

// place reports what a write to e writes. seen stops a local whose
// initializers name each other.
func (b *writeBody) place(e ir.Expr, report found, seen []ir.Symbol) {
	var operand ir.Expr
	switch x := e.(type) {
	case *ir.Ident:
		if isRef(x.Type) && !b.own[x.Sym.Raw] {
			b.pointee(x, report, seen)
			return
		}
		report(x.Sym.Raw, strconv.Quote(x.Name))
		return
	case *ir.Unary:
		if x.Op == ast.UnaryDeref {
			b.pointee(x.Operand, report, seen)
		} else if x.Op == ast.UnaryAddr {
			b.place(x.Operand, report, seen)
		}
		return
	case *ir.Select:
		if t := x.Operand.ExprType(); t != nil && (t.Kind == ir.TypeComponent || t.Kind == ir.TypeInstance) {
			report(nil, strconv.Quote(x.Field))
			return
		}
		if id, ok := x.Operand.(*ir.Ident); ok {
			if p, ok := id.Sym.Raw.(*ir.Param); ok && p.Ambient {
				report(p, strconv.Quote(x.Field))
				return
			}
		}
		operand = x.Operand
	case *ir.Index:
		operand = x.Operand
	default:
		return
	}
	if isRef(operand.ExprType()) {
		b.pointee(operand, report, seen)
		return
	}
	b.place(operand, report, seen)
}

func isRef(t *ir.Type) bool { return t != nil && t.Kind == ir.TypeRef }

// pointee reports what a write through e, a ref, writes. A ref whose origin
// is not in sight may be to anything.
func (b *writeBody) pointee(e ir.Expr, report found, seen []ir.Symbol) {
	switch x := e.(type) {
	case *ir.Unary:
		if x.Op == ast.UnaryAddr {
			b.place(x.Operand, report, seen)
			return
		}
	case *ir.Ternary:
		b.pointee(x.Then, report, seen)
		b.pointee(x.Else, report, seen)
		return
	case *ir.Ident:
		sym := x.Sym.Raw
		if _, ok := sym.(*ir.Param); ok || !isRef(x.Type) {
			report(sym, strconv.Quote(x.Name))
			return
		}
		if inits := b.inits[sym]; len(inits) > 0 {
			if !slices.Contains(seen, sym) {
				for _, init := range inits {
					b.pointee(init, report, append(slices.Clip(seen), sym))
				}
			}
			return
		}
		report(nil, strconv.Quote(x.Name))
		return
	}
	if !isRef(e.ExprType()) {
		b.place(e, report, seen)
		return
	}
	report(nil, "through a ref")
}

func (b *writeBody) call(x *ir.Call) {
	pos := callExprPos(x)
	if x.Event != "" {
		b.add(writeEffect{pos: pos, verb: "emit", object: strconv.Quote(x.Event)})
		return
	}
	f := x.Func.Raw
	if f == nil {
		if x.Callee != nil {
			b.runs(x.Callee, pos, nil)
		}
		b.hostArgs(x, pos)
		return
	}
	if f.MutatesReceiver {
		if recv := receiverArg(x); recv != nil {
			b.pointee(recv, b.writeAt(pos), nil)
		}
		return
	}
	if len(b.bodies(f)) == 0 {
		b.hostArgs(x, pos)
		return
	}
	name := funcDeclName(f)
	value := returnsValue(f.Return)
	// By index: a recursive call reads the summary this one is adding to.
	sum := b.visit(f)
	for i := 0; i < len(sum.effects); i++ {
		e := sum.effects[i]
		p, isParam := e.root.(*ir.Param)
		isParam = isParam && (p == f.RecvParam || slices.Contains(f.Params, p) || p.Receiver)
		if e.runs && isParam {
			if arg := argFor(x, f, p); arg != nil {
				b.runs(arg, pos, nil)
			}
			continue
		}
		if value {
			continue
		}
		through := func(root ir.Symbol, object string) {
			b.add(writeEffect{root: root, pos: pos, verb: "call", object: name + ", which " + e.verb + "s " + object})
		}
		if !isParam {
			through(e.root, e.object)
		} else if arg := argFor(x, f, p); arg != nil {
			b.pointee(arg, through, nil)
		}
	}
}

func receiverArg(x *ir.Call) ir.Expr {
	if x.Receiver != nil {
		return x.Receiver
	}
	if len(x.Args) > 0 {
		return x.Args[0].Value
	}
	return nil
}

func argFor(x *ir.Call, f *ir.Func, p *ir.Param) ir.Expr {
	i := slices.Index(f.Params, p)
	if i < 0 {
		return receiverArg(x)
	}
	for _, a := range x.Args {
		if a.Name == p.Name {
			return a.Value
		}
	}
	// Aligned from the front, past a receiver the parameters do not list.
	if x.ReceiverArg {
		i++
	}
	if i < len(x.Args) && x.Args[i].Name == "" {
		return x.Args[i].Value
	}
	return p.Default
}

// hostArgs is what a call with no body to read can write: a `ref` it is
// handed is taken as filled, and a func as run.
func (b *writeBody) hostArgs(x *ir.Call, pos ast.Pos) {
	f := x.Func.Raw
	reads := f != nil && (f.Purity == ir.PurityPure || f.Purity == ir.PurityReadonly)
	for _, a := range x.Args {
		if t := a.Value.ExprType(); isRef(t) && !reads {
			b.pointee(a.Value, b.writeAt(pos), nil)
		}
		b.runsWithin(a.Value, pos)
	}
}

// runsWithin runs each func value written in e.
func (b *writeBody) runsWithin(e ir.Expr, pos ast.Pos) {
	switch x := e.(type) {
	case *ir.StructLit:
		for _, f := range x.Fields {
			b.runsWithin(f.Value, pos)
		}
	case *ir.ListLit:
		for _, el := range x.Elems {
			b.runsWithin(el, pos)
		}
	default:
		if t := exprTypeOf(e); t != nil && t.Kind == ir.TypeFunc {
			b.runs(e, pos, nil)
		}
	}
}

func exprTypeOf(e ir.Expr) *ir.Type {
	if e == nil {
		return nil
	}
	return e.ExprType()
}

// runs reports what running the func value e, or a func a value of e holds,
// can write. One that returns a value writes nothing, by the rule itself.
func (b *writeBody) runs(e ir.Expr, pos ast.Pos, seen []ir.Symbol) {
	t := exprTypeOf(e)
	if t != nil && t.Kind == ir.TypeFunc && t.Sig != nil && returnsValue(t.Sig.Return) {
		return
	}
	unknown := func(what string) {
		b.add(writeEffect{pos: pos, verb: "call", object: what + ", a func value that returns nothing and so may write state"})
	}
	switch x := e.(type) {
	case nil, *ir.Literal:
	case *ir.Lambda:
		if x.Func == nil {
			return
		}
		inner := &writeBody{writeFinder: b.writeFinder, sum: &writeSummary{}, own: map[ir.Symbol]bool{}}
		inner.params(x.Func)
		inner.read(x.Func.Block)
		for _, eff := range inner.sum.effects {
			if eff.root != nil && inner.own[eff.root] {
				continue
			}
			eff.pos = pos
			b.add(eff)
		}
	case *ir.Ident:
		switch sym := x.Sym.Raw.(type) {
		case *ir.Func:
			for _, eff := range b.visit(sym).effects {
				if p, ok := eff.root.(*ir.Param); ok && (p == sym.RecvParam || slices.Contains(sym.Params, p)) {
					continue
				}
				b.add(writeEffect{root: eff.root, pos: pos, verb: "call", object: funcDeclName(sym) + ", which " + eff.verb + "s " + eff.object})
			}
		case *ir.Param:
			b.add(writeEffect{root: sym, runs: true, pos: pos, verb: "call", object: strconv.Quote(x.Name) + ", a func value that returns nothing and so may write state"})
		default:
			inits := b.inits[x.Sym.Raw]
			if len(inits) == 0 {
				unknown(strconv.Quote(x.Name))
				return
			}
			if !slices.Contains(seen, x.Sym.Raw) {
				for _, init := range inits {
					b.runs(init, pos, append(slices.Clip(seen), x.Sym.Raw))
				}
			}
		}
	case *ir.Ternary:
		b.runs(x.Then, pos, seen)
		b.runs(x.Else, pos, seen)
	case *ir.MatchExpr:
		for _, arm := range x.Arms {
			b.runs(arm.Value, pos, seen)
		}
	case *ir.Conversion:
		b.runs(x.Operand, pos, seen)
	case *ir.StructLit, *ir.ListLit:
		b.runsWithin(x, pos)
	case *ir.Select:
		if id, ok := x.Operand.(*ir.Ident); ok {
			if _, isParam := id.Sym.Raw.(*ir.Param); isParam {
				b.runs(x.Operand, pos, seen)
				return
			}
		}
		unknown(strconv.Quote(x.Field))
	default:
		unknown("it")
	}
}
