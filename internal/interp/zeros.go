package interp

import "duckfam.us/sngl/ir"

// zeroLiterals keeps, for one run, the literal ir.ZeroExpr spells a type's
// zero with. A struct literal is given every field it left unwritten
// (fillOmittedFields), and a `ui.Style` writing two of its fifty made
// forty-eight literals to read `null` out of, each time one was evaluated: a
// tenth of what the script suite allocated (design/performance.md).
//
// Only a literal is kept. It is read for its text and nothing else, so one
// node answers every evaluation; a list, a map or a struct literal is
// evaluated to a value of its own each time, and stays made per use.
type zeroLiterals struct {
	of map[*ir.Type]*ir.Literal
}

// zeroCache is the run's zero literals, shared by every scope as its write
// log is (writes).
func (env *Env) zeroCache() *zeroLiterals {
	if env.zeros == nil {
		env.zeros = &zeroLiterals{of: map[*ir.Type]*ir.Literal{}}
	}
	return env.zeros
}

// zeroExpr is ir.ZeroExpr(t), its literal kept for the next field of t.
func (env *Env) zeroExpr(t *ir.Type) ir.Expr {
	z := env.zeroCache()
	if lit, ok := z.of[t]; ok {
		return lit
	}
	e := ir.ZeroExpr(t)
	if lit, ok := e.(*ir.Literal); ok {
		z.of[t] = lit
	}
	return e
}
