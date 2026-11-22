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
			for _, h := range x.Handlers {
				own(h.Func)
			}
		case *ErrorBoundary:
			if x.Handler != nil {
				own(x.Handler.Func)
			}
		case *Lambda:
			own(x.Func)
		case *Emit:
			for _, a := range x.Args {
				_ = Walk(a.Value, func(n Node) error {
					if id, ok := n.(*Ident); ok {
						if _, ok := id.Sym.(*Param); ok {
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
		if !inner[id.Sym.(*Param)] {
			out[id.Name] = true
		}
	}
	return out
}

// ReadsAlike reports whether e reads the same value whenever it is evaluated:
// it names no variable but a constant, calls nothing but pure functions, and
// asks nothing the render answers (a context, a slot's presence). A loop
// variable and a parameter are values, bound where the code naming them was
// drawn. A lambda is a value too, whatever its body reads when it is called.
//
// `queue[i].index` is not: the queue is state, and a handler reading it after
// the queue moved reads another row's index, or none.
func ReadsAlike(e Expr) bool {
	return ReadsAlikeBut(e, nil)
}

// ReadsAlikeBut is ReadsAlike counting each variable in values as one that
// cannot change while the expression waits to be read.
func ReadsAlikeBut(e Expr, values map[*Var]bool) bool {
	if e == nil {
		return true
	}
	alike := true
	_ = Walk(e, func(n Node) error {
		switch x := n.(type) {
		case *Lambda:
			return SkipDir
		case *Ident:
			if v, ok := x.Sym.(*Var); ok && !v.IsConst && !values[v] {
				alike = false
			}
		case *Call:
			if x.Func == nil || x.Func.Purity != PurityPure {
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

// ReadsLiveLater reports whether an event c's body raises carries a prop that
// args bind to an expression that may read otherwise by the time it fires. A
// splice would put that expression in the handler, read when the event fires:
// `@click { play(index) }` handed `index = queue[i].index` played whatever row
// the queue held at i by then. A component instance holds the value it was
// drawn with, so a splicer leaves such a call site one.
//
// A prop args leave out is bound to its default, which is the declaration's
// and is asked the same question. A two-way prop is not asked.
func ReadsLiveLater(c *Component, args []Arg) bool {
	if c == nil || len(c.Props) == 0 {
		return false
	}
	later := ReadsLater(c.Stmts)
	if len(later) == 0 {
		return false
	}
	for _, p := range c.Props {
		// A two-way prop names the caller's own place, which the body writes
		// back as well as reads: reading it is reading that place.
		if !later[p.Name] || p.Bidirectional {
			continue
		}
		val := p.Default
		for _, a := range args {
			if a.Name == p.Name {
				val = a.Value
				break
			}
		}
		if !ReadsAlike(val) {
			return true
		}
	}
	return false
}
