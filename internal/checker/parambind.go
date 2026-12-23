package checker

import (
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A written type is held to the signature; an unknown want means there is none.
func (c *checker) bindParamType(written ast.TypeExpr, want *ir.Type, what string) *ir.Type {
	unknown := want == nil || want.Kind == ir.TypeInvalid
	if written == nil {
		if unknown {
			return TypInvalid
		}
		return want
	}
	got := c.resolveType(written)
	if unknown {
		return got
	}
	if !want.Equal(got) {
		c.error(*written.ExprPos(), "cannot use %s as %s for %s", got, want, what)
	}
	return want
}

func bindParamWhat(name, owner string) string {
	return "parameter " + strconv.Quote(name) + " of " + owner
}

// bindParams builds the parameters a handler binds. The list is the ParamList a
// function declares its parameters with, so it admits a default value and a
// mark; supplier is what hands the values over, and names it in the report.
//
// want is the supplier's signature, bound by position the way a func literal
// binds its parameters: a handler may stop short, but may not name a parameter
// the supplier does not pass. A nil want is a supplier with no signature to
// read -- an undeclared event on a component the checker could not resolve --
// and binds every name as invalid; an empty one passes nothing.
func (c *checker) bindParams(pl ast.ParamList, want []*ir.Param, owner, supplier string) []*ir.Param {
	c.refuseParamMarks(pl.Params)
	c.refuseConstParams(pl.Params, "a handler's")
	if want != nil && len(pl.Params) > len(want) {
		passes := "none"
		if len(want) > 0 {
			passes = strconv.Itoa(len(want))
		}
		c.error(pl.Params[len(want)].Pos, "%s binds %s, but %s passes %s", owner, countOf(len(pl.Params), "parameter"), supplier, passes)
	}
	params := make([]*ir.Param, len(pl.Params))
	for i, p := range pl.Params {
		what := bindParamWhat(p.Name, owner)
		if p.Default != nil {
			c.rejectBindDefault(ast.Pos(*p.Default.ExprPos()), what, supplier)
		}
		var wt *ir.Type
		if i < len(want) {
			wt = want[i].Type
		}
		params[i] = &ir.Param{Name: p.Name, Type: c.bindParamType(p.Type, wt, what)}
	}
	return params
}

func (c *checker) rejectBindDefault(pos ast.Pos, what, supplier string) {
	c.error(pos, "%s takes no default value: %s supplies what the name is bound to", what, supplier)
}

// isEventType reports whether pd, whose type resolved to typ, declares an
// event: a `func` with no result, which `= null` says a caller may leave out.
func isEventType(typ *ir.Type, pd ast.Param) bool {
	null, ok := pd.Default.(*ast.IdentExpr)
	return ok && null.Name == "null" && !pd.Const && answersNothing(typ)
}

// answersNothing reports whether t is a function with no result.
func answersNothing(t *ir.Type) bool {
	return t != nil && t.Kind == ir.TypeFunc && t.Sig != nil && (t.Sig.Return == nil || t.Sig.Return.Kind == ir.TypeVoid)
}

// eventParams is what a handler of an event of type typ receives.
func eventParams(typ *ir.Type) []*ir.Param {
	out := make([]*ir.Param, len(typ.Sig.Params))
	for i, p := range typ.Sig.Params {
		out[i] = &ir.Param{Name: p.Name, Type: p.Type}
	}
	return out
}
