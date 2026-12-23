package checker

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// isTwoWay reports whether comp declares name as a two-way prop, `name
// ref[T]`.
func isTwoWay(comp *ir.Component, name string) bool {
	if comp == nil {
		return false
	}
	p := comp.PropNamed(name)
	return p != nil && p.Bidirectional
}

// bindProp adds the binding of a two-way prop to target, what the reference
// arg gave it refers to.
//
// No event handler is synthesized here. The lowering phase is responsible for
// translating a PropBinding into an event and handler for each platform.
func (c *checker) bindProp(bindings []ir.PropBinding, prop string, arg ast.Arg, target ir.Expr) []ir.PropBinding {
	at := arg.NamePos
	if !at.IsSet() {
		at = *arg.Value.ExprPos()
	}
	if !isAssignableTarget(target) {
		if u, ok := arg.Value.(*ast.UnaryExpr); ok && u.Op == ast.UnaryAddr {
			return bindings // `&` said why
		}
		c.error(at, "cannot bind %s: a binding writes the new value back, so it takes a ref to a variable, a field, or an element", prop)
		return bindings
	}
	return append(bindings, ir.PropBinding{PropName: prop, NamePos: at, Target: target})
}

// isAssignableTarget reports whether e is a valid lvalue for a prop binding:
// a plain identifier, field access, index access, or what a reference refers
// to.
func isAssignableTarget(e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Ident:
		return x != nil
	case *ir.Select:
		return x != nil && isAssignableTarget(x.Operand)
	case *ir.Index:
		return x != nil && isAssignableTarget(x.Operand)
	case *ir.Unary:
		return x != nil && x.Op == ast.UnaryDeref && isAssignableTarget(x.Operand)
	}
	return false
}
