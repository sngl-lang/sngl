package checker

import (
	"fmt"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// A slot is a position a value is written into: an initializer, an argument,
// a prop, a field, a return, an assignment, a default. What a value has to be
// to go there is one rule whichever slot it is, so it is one function
// (coerce), and a slot says only what is particular to it: how a mismatch is
// worded and where it is reported, and the few allowances that belong to one
// position.
//
// Each position used to restate the rule, and each restatement drifted: the
// implicit call reached arguments and props but not initializers, a color
// literal was validated in a var and not a const, a prop default refused the
// literal 0, and a func parameter's or struct field's default was not checked
// at all.
type slot struct {
	// pos is where a mismatch is reported; unset, the expression's own.
	pos ast.Pos
	// mismatch words the error from the two types, contrasted.
	mismatch func(want, got string) string
	// later leaves a slot whose type names a type parameter to the inference
	// that binds it, and an unresolved type parameter on either side is the
	// tail of an earlier error.
	later bool
	// keepShape mints no conversion but the T -> option[T] promotion: a
	// struct literal's field is read by pattern (see wrapOptionIfNeeded).
	keepShape bool
	// accept admits a value no general rule does, and says so by returning
	// true; the value then stands as it is.
	accept func(val ir.Expr, got *ir.Type) bool
	// bound is set for a two-way prop's position, which takes a reference as
	// well as a value: a reference is held to the type it refers to, comes
	// back as what it refers to, and sets it.
	bound *bool
}

// checkExprAs checks e where a value of type want is written. want may be
// nil, where nothing constrains the value: e is then checked on its own, and
// is still held to yielding one.
func (c *checker) checkExprAs(e ast.Expr, want *ir.Type, s slot) ir.Expr {
	if e == nil {
		return nil
	}
	if lit, ok := e.(*ast.StructExpr); ok && s.mismatch != nil && c.bareLiteralMisses(lit, want) {
		c.error(*e.ExprPos(), "%s%s", s.mismatch(want.String(), "a struct literal"), structConversionHint(want))
		return &ir.Literal{Type: TypInvalid}
	}
	return c.coerce(e, c.checkExprExpecting(e, want), want, s)
}

// bareLiteralMisses reports whether lit names no type and want is a list,
// which no `{…}` is. Checked on, its fields would take no type from want, and
// the first unit among them was the error, naming neither the slot nor what
// it takes.
func (c *checker) bareLiteralMisses(lit *ast.StructExpr, want *ir.Type) bool {
	return want != nil && want.Kind == ir.TypeList && !c.nativeValues &&
		lit.Name == "" && lit.Package == "" && lit.Anon == nil && lit.Native == nil
}

// structConversionHint names the function of want's package that makes a
// want from a struct -- `html.css` for an element's declarations -- or is
// empty where it declares none.
func structConversionHint(want *ir.Type) string {
	elem := want
	if want.Kind == ir.TypeList && len(want.Elems) == 1 {
		elem = want.Elems[0]
	}
	sd, ok := elem.Decl.Raw.(*ir.StructDef)
	if !ok || sd.Pkg == nil {
		return ""
	}
	for _, fn := range sd.Pkg.Funcs {
		if len(fn.Params) != 1 || !exported(fn) || fn.Return == nil || !fn.Return.Equal(want) {
			continue
		}
		from, ok := fn.Params[0].Type.Decl.Raw.(*ir.StructDef)
		if !ok || fn.Params[0].Type.Kind != ir.TypeStruct {
			continue
		}
		return fmt.Sprintf("; write %s.%s({…}), which makes one from a %s", NamespaceFromPath(sd.PkgPath()), fn.Name, qualifiedName(from))
	}
	return ""
}

// qualifiedName is a library declaration as a program importing its package
// under the default alias spells it.
func qualifiedName(sd *ir.StructDef) string {
	if p := sd.PkgPath(); p != "" {
		return NamespaceFromPath(p) + "." + sd.Name
	}
	return sd.Name
}

// coerce holds val, checked from written, to want. written may be nil for a
// value the program did not write as an expression (a spread's field), which
// is then never called implicitly.
//
// A value reaches want when it is assignable to it, or when it is one of two
// spellings that mean a value of it: the literal 0 for any unit's zero, and a
// zero-argument function whose result reaches want, which is called. Anything
// else is the slot's mismatch, unless the slot accepts it.
func (c *checker) coerce(written ast.Expr, val ir.Expr, want *ir.Type, s slot) ir.Expr {
	if val == nil {
		return nil
	}
	pos := s.pos
	if !pos.IsSet() && written != nil {
		pos = *written.ExprPos()
	}
	got := exprType(val)
	if elem, isRef := refElem(got); isRef && s.bound != nil {
		*s.bound = true
		val, got = derefExpr(val, elem, nil), elem
	}
	if c.requireValueType(got, pos) || want == nil {
		return val
	}
	if got.Kind == ir.TypeInvalid || want.Kind == ir.TypeInvalid {
		return val
	}
	if s.later && (want.HasTypeParam() || got.Kind == ir.TypeTypeParam) {
		// Left to the specialization, which binds what the parameters
		// stand for -- but nothing a binding does makes a func of one
		// parameter a func of two, and a generic component's fetch of the
		// wrong arity passed its own T straight through.
		if s.mismatch != nil && shapeMismatch(got, want) {
			w, g := ir.Contrast(want, got)
			c.error(pos, "%s", s.mismatch(w, g))
		}
		return val
	}
	if !got.IsAssignableTo(want) {
		if adapted, ok := adaptLiteralZero(val, want); ok {
			return adapted
		}
		// `padding=0` to an option[measurement] is the unit's 0, wrapped as
		// any value of the element type is.
		if want.Kind == ir.TypeOption && len(want.Elems) == 1 {
			if adapted, ok := adaptLiteralZero(val, want.Elems[0]); ok {
				return c.shape(adapted, want, s)
			}
		}
		if written != nil {
			if call, _ := c.implicitCall(written, got, want); call != nil {
				return c.shape(c.checkExpr(call), want, s)
			}
		}
		if s.accept != nil && s.accept(val, got) {
			return val
		}
		w, g := ir.Contrast(want, got)
		c.error(pos, "%s%s", s.mismatch(w, g), derefHint(written, got))
		return val
	}
	c.validateStringDomainLiteral(pos, want, val)
	return c.shape(val, want, s)
}

// shapeMismatch reports whether got differs from want in a way no binding of
// want's type parameters could mend: a func of another arity, or a list or
// map whose element does. Anything less certain is left to the
// specialization.
func shapeMismatch(got, want *ir.Type) bool {
	if got == nil || want == nil || got.Kind == ir.TypeTypeParam || want.Kind == ir.TypeTypeParam {
		return false
	}
	switch {
	case got.Kind == ir.TypeFunc && want.Kind == ir.TypeFunc && got.Sig != nil && want.Sig != nil:
		if len(got.Sig.Params) != len(want.Sig.Params) {
			return true
		}
		for i, p := range want.Sig.Params {
			if p != nil && got.Sig.Params[i] != nil && shapeMismatch(got.Sig.Params[i].Type, p.Type) {
				return true
			}
		}
		return shapeMismatch(got.Sig.Return, want.Sig.Return)
	case got.Kind == want.Kind && (got.Kind == ir.TypeList || got.Kind == ir.TypeMap) && len(got.Elems) == len(want.Elems):
		for i := range want.Elems {
			if shapeMismatch(got.Elems[i], want.Elems[i]) {
				return true
			}
		}
	}
	return false
}

// shape is the conversion a value that reached want is wrapped in, if any.
func (c *checker) shape(val ir.Expr, want *ir.Type, s slot) ir.Expr {
	if s.keepShape {
		return wrapOptionIfNeeded(val, want)
	}
	return wrapIfNeeded(val, want)
}

// The wordings of the slots more than one position shares.

func initSlot(pos ast.Pos) slot {
	return slot{pos: pos, mismatch: func(want, got string) string {
		return "cannot initialize " + want + " with " + got
	}}
}

func returnSlot(pos ast.Pos) slot {
	return slot{pos: pos, mismatch: func(want, got string) string {
		return "cannot return " + got + " as " + want
	}}
}

func passSlot() slot {
	return slot{mismatch: func(want, got string) string {
		return "cannot pass " + got + " as " + want
	}}
}

func defaultSlot(pos ast.Pos) slot {
	return slot{pos: pos, later: true, mismatch: func(want, got string) string {
		return "default value type " + got + " does not match param type " + want
	}}
}
