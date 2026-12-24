package optimize

import (
	"testing"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

func TestNegated(t *testing.T) {
	n := &ir.Ident{Name: "n", Type: ir.TypInt}
	f := &ir.Ident{Name: "f", Type: ir.TypFloat}
	for _, tc := range []struct {
		name     string
		op, want ast.BinaryOp
		operand  ir.Expr
		folds    bool
	}{
		{"!(n == n)", ast.BinEq, ast.BinNeq, n, true},
		{"!(f != f)", ast.BinNeq, ast.BinEq, f, true},
		{"!(n < n)", ast.BinLt, ast.BinGte, n, true},
		{"!(n >= n)", ast.BinGte, ast.BinLt, n, true},
		{"!(f < f)", ast.BinLt, 0, f, false},
		{"!(n + n)", ast.BinAdd, 0, n, false},
	} {
		in := &ir.Binary{Type: ir.TypBool, Op: tc.op, Left: tc.operand, Right: tc.operand}
		got, ok := negated(&ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: in}).(*ir.Binary)
		if ok != tc.folds {
			t.Errorf("%s: folded %v, want %v", tc.name, ok, tc.folds)
			continue
		}
		if ok && got.Op != tc.want {
			t.Errorf("%s: became %v, want %v", tc.name, got.Op, tc.want)
		}
		if in.Op != tc.op {
			t.Errorf("%s: its operand was written", tc.name)
		}
	}
	twice := &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: n}}
	if negated(twice) != ir.Expr(n) {
		t.Error("!!n is n")
	}
}
