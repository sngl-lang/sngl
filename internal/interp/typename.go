package interp

import "duckfam.us/sngl/ir"

// typeNameOf names the type of v, what e evaluated to, as SNGL writes it. The
// checker's type says a list's element and an instance's component, which the
// value does not carry; where it settled none, the value answers.
func typeNameOf(e ir.Expr, v any) string {
	if v == nil {
		return "null"
	}
	if e != nil {
		if t := e.ExprType(); t != nil && t.Kind != ir.TypeInvalid && t.Kind != ir.TypeAny {
			return t.String()
		}
	}
	return ValueTypeName(v)
}

// ValueTypeName names the type v has on its own evidence, for a diagnostic
// saying a value is not of the type the checker gave it.
func ValueTypeName(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case int, uint64:
		return "int"
	case float64:
		return "float"
	case string:
		return "string"
	case bool:
		return "bool"
	case []any:
		return "list"
	case sequence:
		return "iter"
	case *listRef:
		return "ref"
	case *LambdaValue:
		return "func"
	case unitValue:
		if x.Table != nil && x.Table.Decl != nil {
			return x.Table.Decl.SymName()
		}
		return "unit"
	case EnumValue:
		return x.Type.String()
	case *Struct:
		if x.Type != nil {
			return x.Type.String()
		}
		return "struct"
	case map[string]any:
		if n, ok := x["__node"].(*Node); ok && n != nil && n.Component != nil {
			return n.Component.Name
		}
		return "map"
	case ComponentValue:
		return "component"
	case TestingT:
		return "Test"
	}
	return "native"
}
