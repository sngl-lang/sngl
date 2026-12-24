package ir

// A splice substitutes the expression a call site binds a prop to wherever the
// body reads the prop. In the rendered tree that is the same read at the same
// time. In a handler or a lambda it is not: the body runs when the event
// fires, and the expression is read then rather than when the copy was drawn.
// The two helpers here are the question a splicer asks before it does that.

// ReadsLater is the name of each parameter an event raised under stmts
// carries: one its arguments read, in a handler's body, a lambda's
// (`onClick = func() { click(n) }`, a host widget's callback) or a boundary's
// @error, all of which run when something fires rather than when the body is
// drawn. A parameter of a function written under stmts is that function's and
// is not counted, whatever it is called.
//
// Only what an event carries is asked. A drawing's @draw is the render's own
// and reads what the copy shows now, and a handler's other reads of a prop
// stay what they were (the Pokédex's `cached` writes its cache under its
// `key` when its query answers, and keeping it an instance for that lost the
// answers on html).
func ReadsLater(stmts []Stmt) map[string]bool {
	inner := map[*Param]bool{}
	var reads []*Ident
	own := func(f *Func) {
		if f != nil {
			for _, p := range f.Params {
				inner[p] = true
			}
		}
	}
	_ = Walk(stmts, func(n Node) error {
		switch x := n.(type) {
		case *NodeInst:
			for h := range x.Handlers() {
				own(h.Func())
			}
		case *ErrorBoundary:
			if x.Handler != nil {
				own(x.Handler)
			}
		case *Lambda:
			own(x.Func)
		case *CallStmt:
			p, raise := Raised(x)
			if p == nil {
				return nil
			}
			for _, a := range raise.Args {
				_ = Walk(a.Value, func(n Node) error {
					if id, ok := n.(*Ident); ok {
						if _, ok := id.Sym.Raw.(*Param); ok {
							reads = append(reads, id)
						}
					}
					return nil
				})
			}
		}
		return nil
	})
	out := map[string]bool{}
	for _, id := range reads {
		if !inner[id.Sym.Raw.(*Param)] {
			out[id.Name] = true
		}
	}
	return out
}

// ReadsAlike reports whether e reads the same value whenever it is evaluated:
// it names nothing but literals and constants, and calls nothing but pure
// functions of them. A lambda is a value too, whatever its body reads when it
// is called.
//
// Nothing else is, however unlikely it looks to move. A component's prop is
// the caller's expression once its component is spliced, or a reference to
// the caller's list -- `rows[i].n` in a `list(rows=items)` read the moved
// list. A loop variable aliases its list's element where the language passes
// records by reference (`it.n` on html read the element a handler had just
// written). A parameter or a local of the function raising the event may name
// state the same way. A name whose symbol is unknown is not asked either.
func ReadsAlike(e Expr) bool {
	return ReadsAlikeBut(e, nil)
}

// ReadsAlikeBut is ReadsAlike counting each symbol in values as a value too:
// one its caller has shown nothing can write while the expression waits.
func ReadsAlikeBut(e Expr, values map[Symbol]bool) bool {
	if e == nil {
		return true
	}
	alike := true
	_ = Walk(e, func(n Node) error {
		switch x := n.(type) {
		case *Lambda:
			return SkipDir
		case *Ident:
			if x.Member != "" || !x.Sym.IsNil() && values[x.Sym.Raw] {
				return nil
			}
			switch v := x.Sym.Raw.(type) {
			case *Var:
				alike = v.IsConst
			case *Param:
				alike = v.Const
			case nil, *LoopVar:
				alike = false
			}
		case *Call:
			if x.Func.IsNil() || x.Func.Raw.Purity != PurityPure {
				alike = false
			}
		case *ContextRead, *SlotEmpty, *Closure:
			alike = false
		}
		if !alike {
			return SkipAll
		}
		return nil
	})
	return alike
}

// HasEffects reports whether evaluating e may do something besides reading:
// a call of anything but a pure function. Such an expression is evaluated
// exactly once, where it is written, whoever reads its value and however
// often.
func HasEffects(e Expr) bool { return callsAbove(e, PurityPure) }

// Discardable reports whether nothing is lost by not evaluating e, whose value
// nobody reads: what it calls writes nothing, though it may read state.
func Discardable(e Expr) bool { return !callsAbove(e, PurityReadonly) }

// callsAbove reports whether e calls a function that does more than most, or
// one whose purity is not known.
func callsAbove(e Expr, most Purity) bool {
	above := false
	_ = Walk(e, func(n Node) error {
		switch x := n.(type) {
		case *Lambda:
			return SkipDir
		case *Call:
			if x.Func.IsNil() || x.Func.Raw.Purity == PurityUnknown || x.Func.Raw.Purity > most {
				above = true
				return SkipAll
			}
		case *Closure:
			above = true
			return SkipAll
		}
		return nil
	})
	return above
}

// ReadsLiveLater reports whether an event c's body raises carries a prop that
// args bind to an expression that may read otherwise by the time it fires. A
// splice would put that expression in the handler, read when the event fires:
// `@click { play(index) }` handed `index = queue[i].index` played whatever row
// the queue held at i by then. A component instance holds the value it was
// drawn with, so a splicer leaves such a call site one.
//
// A prop args leave out is bound to its default, which is the declaration's
// and is asked the same question. A two-way prop is not asked.
func ReadsLiveLater(c *Component, n *NodeInst) bool {
	if c == nil || !c.HasValueProps() {
		return false
	}
	later := ReadsLater(c.Stmts)
	if len(later) == 0 {
		return false
	}
	for p := range c.ValueProps() {
		// A two-way prop names the caller's own place, which the body writes
		// back as well as reads: reading it is reading that place.
		if !later[p.Name] || p.TwoWay() || c.Reports(p.Name) != nil {
			continue
		}
		val := p.Default
		if a := n.PropArg(p.Name); a != nil {
			val = a.Value
		}
		if !ReadsAlike(val) {
			return true
		}
	}
	return false
}
