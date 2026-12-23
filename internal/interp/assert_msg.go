package interp

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/assertmsg"
	"duckfam.us/sngl/internal/opeval"
	"duckfam.us/sngl/ir"
)

// RunAssert evaluates the expression passed to t.assert/t.must and, on
// failure, returns an *AssertError whose message reads as a complete
// statement of what the assertion expected vs what it observed. A second
// return value carries any runtime-evaluation error (always fatal).
//
// Operand rendering rule: each operand is shown as its evaluated value;
// when the operand is a non-literal, non-multiline expression, the source
// form follows in parens — e.g. "0 (c.count)". Literals and multiline
// expressions don't include the source form, since the value already
// stands for itself or wouldn't fit cleanly on the line.
func (env *Env) RunAssert(expr ir.Expr) (*AssertError, error) {
	switch e := expr.(type) {
	case *ir.Binary:
		// A copy's null test is answered whole: its operand alone may index
		// past the copies rendered now.
		if _, path, _, ok := ir.NullTestedCopy(e); ok && len(path) > 0 {
			return env.assertDefault(expr)
		}
		switch e.Op {
		case ast.BinEq, ast.BinNeq, ast.BinLt, ast.BinLte, ast.BinGt, ast.BinGte:
			return env.assertCompare(expr, e)
		}
	case *ir.Unary:
		if e.Op == ast.UnaryNot {
			return env.assertNot(expr, e)
		}
	case *ir.Call:
		if container, needle, ok := containsCallShape(e); ok {
			return env.assertContains(expr, container, needle)
		}
	}
	return env.assertDefault(expr)
}

func (env *Env) assertCompare(top ir.Expr, e *ir.Binary) (*AssertError, error) {
	left, err := env.Eval(e.Left)
	if err != nil {
		return nil, err
	}
	right, err := env.Eval(e.Right)
	if err != nil {
		return nil, err
	}
	pass, err := compareOp(e.Op, left, right)
	if err != nil {
		return nil, err
	}
	if pass {
		return nil, nil
	}

	msg := message(assertmsg.Compare(e), map[ir.Expr]any{e.Left: left, e.Right: right})
	return &AssertError{Expr: top, Got: false, Msg: msg}, nil
}

func message(parts []assertmsg.Part, values map[ir.Expr]any) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Value != nil {
			v := values[p.Value]
			if f, ok := v.(float64); ok {
				b.WriteString(opeval.Text(f, p.Value.ExprType(), ""))
			} else {
				b.WriteString(formatValue(v))
			}
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

func (env *Env) assertNot(top ir.Expr, e *ir.Unary) (*AssertError, error) {
	v, err := env.Eval(e.Operand)
	if err != nil {
		return nil, err
	}
	b, ok := v.(bool)
	if !ok {
		return nil, fmt.Errorf("! requires bool operand, got %s", ValueTypeName(v))
	}
	if !b {
		return nil, nil
	}
	return &AssertError{Expr: top, Got: true, Msg: assertmsg.Not(e)}, nil
}

func (env *Env) assertContains(top ir.Expr, containerExpr, needleExpr ir.Expr) (*AssertError, error) {
	container, err := env.Eval(containerExpr)
	if err != nil {
		return nil, err
	}
	switch container.(type) {
	case []any, string:
	default:
		return env.assertDefault(top)
	}
	needle, err := env.Eval(needleExpr)
	if err != nil {
		return nil, err
	}
	if containsValue(container, needle) {
		return nil, nil
	}
	msg := message(assertmsg.Contains(containerExpr, needleExpr), map[ir.Expr]any{containerExpr: container, needleExpr: needle})
	return &AssertError{Expr: top, Got: false, Msg: msg}, nil
}

func (env *Env) assertDefault(expr ir.Expr) (*AssertError, error) {
	v, err := env.Eval(expr)
	if err != nil {
		return nil, err
	}
	b, ok := v.(bool)
	if !ok {
		return nil, fmt.Errorf("t.assert() requires bool argument, got %s (%v)", ValueTypeName(v), v)
	}
	if b {
		return nil, nil
	}
	return &AssertError{Expr: expr, Got: v, Msg: assertmsg.Plain(ir.ExprAST(expr))}, nil
}

// containsCallShape recognizes list.contains / string.contains calls in
// either of the two IR shapes the checker can produce:
//   - normalized: Func != nil with Func.Receiver in {"list","string"} and
//     Func.Name=="contains"; Args=[container, needle]
//   - receiver-form: Func == nil with Receiver carrying the container value
//     and the method name reachable via methodNameFromCall; Args=[needle]
//
// Receiver-typed dispatch is decided at runtime in assertContains, from the
// evaluated container.
func containsCallShape(c *ir.Call) (container, needle ir.Expr, ok bool) {
	if c.Func.Raw != nil && c.Func.Raw.Name == "contains" &&
		(c.Func.Raw.RecvName() == "list" || c.Func.Raw.RecvName() == "string") &&
		len(c.Args) == 2 {
		return c.Args[0].Value, c.Args[1].Value, true
	}
	if c.Receiver != nil && methodNameFromCall(c) == "contains" && len(c.Args) == 1 {
		return c.Receiver, c.Args[0].Value, true
	}
	return nil, nil, false
}

func compareOp(op ast.BinaryOp, left, right any) (bool, error) {
	switch op {
	case ast.BinEq:
		if lu, ok := left.(unitValue); ok {
			if ru, ok := right.(unitValue); ok {
				return lu.Equal(ru), nil
			}
			return false, nil
		}
		return equals(left, right), nil
	case ast.BinNeq:
		if lu, ok := left.(unitValue); ok {
			if ru, ok := right.(unitValue); ok {
				return !lu.Equal(ru), nil
			}
			return true, nil
		}
		return !equals(left, right), nil
	case ast.BinLt, ast.BinLte, ast.BinGt, ast.BinGte:
		if err := orderable(left, right); err != nil {
			return false, err
		}
		switch cmp := compareOrdered(left, right); op {
		case ast.BinLt:
			return cmp < 0, nil
		case ast.BinLte:
			return cmp <= 0, nil
		case ast.BinGt:
			return cmp > 0, nil
		default:
			return cmp >= 0, nil
		}
	}
	return false, fmt.Errorf("compareOp: not a comparison op %d", op)
}

func containsValue(container, needle any) bool {
	if list, ok := container.([]any); ok {
		for _, v := range list {
			if equals(v, needle) {
				return true
			}
		}
		return false
	}
	if s, ok := container.(string); ok {
		return strings.Contains(s, fmt.Sprintf("%v", needle))
	}
	return false
}

// formatValue renders a runtime value for assertion messages. Strings are
// quoted, lists bracketed, units use their suffixed form, structs print
// field=value pairs.
func formatValue(v any) string {
	switch val := v.(type) {
	case nil:
		return "null"
	case string:
		return fmt.Sprintf("%q", val)
	case bool:
		if val {
			return "true"
		}
		return "false"
	case unitValue:
		return val.String()
	case []any:
		parts := make([]string, len(val))
		for i, item := range val {
			parts[i] = formatValue(item)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *Struct:
		parts := make([]string, len(val.Fields))
		for i, f := range val.Fields {
			parts[i] = f.Name + ": " + formatValue(f.Value)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sortStrings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + ": " + formatValue(val[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return fmt.Sprintf("%v", v)
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j-1] > s[j]; j-- {
			s[j-1], s[j] = s[j], s[j-1]
		}
	}
}
