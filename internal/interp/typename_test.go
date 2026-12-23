package interp

import (
	"testing"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// The checker refuses each of these, so it takes IR it did not see to reach
// the interpreter's own diagnostic, which names the type as SNGL writes it
// rather than the Go value holding it.
func TestDiagnosticsNameSnglTypes(t *testing.T) {
	size := &ir.StructDef{Name: "Size"}
	list := &ir.Type{Kind: ir.TypeList, Elems: []*ir.Type{ir.TypInt}}
	lit := func(typ *ir.Type, v string) *ir.Literal { return &ir.Literal{Type: typ, Value: v} }
	call := func(recv ir.Expr) *ir.Call {
		return &ir.Call{AST: &ast.CallExpr{Func: &ast.SelectExpr{Field: "bogus"}}, Receiver: recv, Type: ir.TypInvalid}
	}
	for _, c := range []struct {
		name string
		e    ir.Expr
		want string
	}{
		{"field of an int", &ir.Select{Operand: lit(ir.TypInt, "1"), Field: "bogus"}, `cannot select field "bogus" on int`},
		{"field of a list", &ir.Select{Operand: &ir.ListLit{Type: list}, Field: "bogus"}, `cannot select field "bogus" on list[int]`},
		{"field of an untyped value", &ir.Select{Operand: lit(nil, "1"), Field: "bogus"}, `cannot select field "bogus" on string`},
		{"method of a struct", call(&ir.StructLit{Type: size.SymType(), Def: ir.RefTo(size)}), `unsupported method "bogus" on Size`},
		{"index of a bool", &ir.Index{Operand: lit(ir.TypBool, "true"), Idx: lit(ir.TypInt, "0")}, `cannot index bool`},
		{"not of an int", &ir.Unary{Op: ast.UnaryNot, Operand: lit(ir.TypInt, "1")}, `! requires bool operand, got int`},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewEnv().Eval(c.e)
			if err == nil || err.Error() != c.want {
				t.Errorf("got %v, want %s", err, c.want)
			}
		})
	}
	v := &ir.Var{Name: "n", Type: ir.TypInt}
	env := NewEnv()
	env.Set(v, 1)
	id := &ir.Ident{Name: "n", Type: ir.TypInt, Sym: ir.SymRef(v)}
	err := env.Exec(&ir.Assign{Target: &ir.Select{Operand: id, Field: "bogus"}, Value: lit(ir.TypInt, "2")})
	if want := `cannot assign to field "bogus" on int`; err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
}
