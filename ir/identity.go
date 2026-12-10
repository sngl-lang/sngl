package ir

// IdentifiedByPosition is the identity IdentityCall gives a value of a type
// that has none: every copy's is the same, so they are told apart by their
// order among themselves, which is their position.
const IdentifiedByPosition = ""

// IdentityCall is call, of `_identity` at a bound type, as the identity of the
// value it is handed (Identity). ok is false for any other call, and for one
// whose type is not yet bound.
func IdentityCall(v View, scope *Scope, call *Call) (Expr, bool) {
	if call == nil || call.Func.IsNil() || call.Func.Raw.Builtin != BuiltinIdentity || len(call.Args) != 1 {
		return nil, false
	}
	x := call.Args[0].Value
	t := x.ExprType()
	if t == nil || t.HasTypeParam() {
		return nil, false
	}
	if id := Identity(v, scope, x); id != nil {
		return id, true
	}
	return &Literal{Type: TypString, Value: IdentifiedByPosition}, true
}

// Identity is what tells x, the element of a view loop, from the loop's other
// elements, as the string a target keeps a copy's state under: its `key()`
// where its type declares one taking nothing else, where a data family's
// record was written (RecordID), and x itself where it is a scalar or an enum
// carrying no payload. Nil where x has none, and its copy is told apart by
// position; a `key()` no target can keep is the checker's to report, and is
// none here.
func Identity(v View, scope *Scope, x Expr) Expr {
	t := x.ExprType()
	if t == nil || t.Kind == TypeInvalid || t.HasTypeParam() {
		return nil
	}
	if fn, params, result, ok := MethodParams(v, scope, t, "key"); ok && !IsConstraintMethod(fn) && len(params) == 0 {
		if result == nil || result.HasTypeParam() || RebuildIncomparable(result) != "" {
			return nil
		}
		call := &Call{Type: result, Func: RefTo(fn), Args: []CallArg{{Value: x}}, ReceiverArg: fn.RecvParam != nil}
		return identityString(v, scope, call)
	}
	if sd, ok := t.Decl.Raw.(*StructDef); ok && t.Kind == TypeStruct {
		for _, f := range sd.Fields {
			if f.Name == RecordID {
				return identityString(v, scope, &Select{Type: TypInt, Operand: x, Field: RecordID})
			}
		}
	}
	switch t.Kind {
	case TypeBool, TypeInt, TypeFloat, TypeString, TypeUnit:
		return identityString(v, scope, x)
	case TypeEnum:
		if PayloadEnum(v, t) == nil {
			return identityString(v, scope, x)
		}
	}
	return nil
}

// identityString is v as the string its format writes with nothing passed
// it, v itself where it is one already, and nil where its type has no format.
func identityString(v View, scope *Scope, x Expr) Expr {
	t := x.ExprType()
	if t != nil && t.Kind == TypeString {
		return x
	}
	text, ok := formatCall(v, scope, &Call{Type: TypString}, "format", x, nil, &StructLit{})
	if !ok {
		return nil
	}
	return text
}
