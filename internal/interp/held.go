package interp

import "duckfam.us/sngl/ir"

// A write of an untracked var redraws nothing, and the interpreter mounts the
// whole view after everything that runs. So what a view evaluates over one is
// held from the mount that drew it until the program next writes state, which
// is when a compiled target draws at all.
type heldViews struct {
	values map[heldKey]any
	// reads answers whether an expression reads an untracked var.
	reads map[ir.Expr]bool
}

// heldKey is one expression of a view as one instance, and one iteration of
// the loops around it, evaluates it.
type heldKey struct {
	scope *Env
	at    string
	expr  ir.Expr
}

// view evaluates e where a view draws it.
func (env *Env) view(e ir.Expr) (any, error) {
	return env.viewOf(e, func() (any, error) {
		v, err := env.Eval(e)
		if err != nil {
			return nil, err
		}
		return copyOf(v, e.ExprType()), nil
	}, func() (any, error) { return env.Eval(e) })
}

// viewOf is draw's answer, held under e where e reads an untracked var, and
// eval's anywhere else.
func (env *Env) viewOf(e ir.Expr, draw, eval func() (any, error)) (any, error) {
	h := &env.writes().held
	reads, known := h.reads[e]
	if !known {
		if h.reads == nil {
			h.reads = map[ir.Expr]bool{}
		}
		reads = ir.ReadsUntracked(env.Pkg, e)
		h.reads[e] = reads
	}
	if !reads {
		return eval()
	}
	key := heldKey{scope: env.canonical(), at: env.viewAt, expr: e}
	if v, ok := h.values[key]; ok {
		return v, nil
	}
	v, err := draw()
	if err != nil {
		return nil, err
	}
	if h.values == nil {
		h.values = map[heldKey]any{}
	}
	h.values[key] = v
	return v, nil
}

// Redraws lets go of what views hold: something they draw has changed.
func (env *Env) Redraws() { env.writes().held.values = nil }

// wroteState is Redraws for a write to target, unless it is one of an
// untracked var.
func (env *Env) wroteState(target ir.Expr) {
	if len(env.writes().held.values) == 0 {
		return
	}
	if at, ok := env.cellOf(target); ok && isUntracked(at.sym) {
		return
	}
	env.Redraws()
}

func isUntracked(sym ir.Symbol) bool {
	v, ok := sym.(*ir.Var)
	return ok && v.Untracked
}

// viewArm is the arm of a view's match that is drawn.
func (env *Env) viewArm(m *ir.MatchArms) (int, error) {
	key := m.Subject
	for _, a := range m.Arms {
		for _, p := range a.Patterns {
			if key == nil || !ir.ReadsUntracked(env.Pkg, key) {
				key = p
			}
		}
	}
	if key == nil {
		return env.matchArm(m)
	}
	arm := func() (any, error) { return env.matchArm(m) }
	i, err := env.viewOf(key, arm, arm)
	if err != nil {
		return -1, err
	}
	return i.(int), nil
}
