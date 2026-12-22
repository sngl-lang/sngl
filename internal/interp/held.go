package interp

import "duckfam.us/sngl/ir"

// The interpreter mounts the whole view after everything that runs, so what a view
// evaluates over an untracked var is held until state is next written.
type heldViews struct {
	values map[heldKey]any
	reads  map[ir.Expr]bool
}

type heldKey struct {
	scope *Env
	at    string
	expr  ir.Expr
}

func (env *Env) view(e ir.Expr) (any, error) {
	return env.viewOf(e, func() (any, error) {
		v, err := env.Eval(e)
		if err != nil {
			return nil, err
		}
		return copyOf(v, e.ExprType()), nil
	}, func() (any, error) { return env.Eval(e) })
}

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

func (env *Env) Redraws() { env.writes().held.values = nil }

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
