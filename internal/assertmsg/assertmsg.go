// Package assertmsg words a failed assertion alike for every target.
package assertmsg

import (
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

type Part struct {
	Text  string
	Value ir.Expr
}

// src tells a literal once lowering has replaced value.
type side struct {
	value ir.Expr
	src   ast.Expr
}

func Compare(e *ir.Binary) []Part {
	left, right := side{e.Left, ir.ExprAST(e.Left)}, side{e.Right, ir.ExprAST(e.Right)}
	if e.AST != nil {
		left.src, right.src = e.AST.Left, e.AST.Right
	}
	switch e.Op {
	case ast.BinEq:
		if right.literal() && !left.literal() {
			left, right = right, left
		}
		return join(text("wanted "), left.parts(), text(", got "), right.parts())
	case ast.BinNeq:
		return join(text("didn't want "), []Part{{Value: e.Left}}, text(parens(unwanted(left, right))))
	}
	return join(text("wanted "), left.parts(), text(" "+opSymbol[e.Op]+" "), right.parts())
}

func unwanted(left, right side) string {
	l, r := left.source(), right.source()
	if l == "" || r == "" {
		return l + r
	}
	return l + " == " + r
}

func Contains(container, needle ir.Expr) []Part {
	return join(text("wanted "), side{container, ir.ExprAST(container)}.parts(), text(" to contain "), side{needle, ir.ExprAST(needle)}.parts())
}

func Not(e *ir.Unary) string { return "didn't want true" + parens(source(ir.ExprAST(e.Operand))) }

func Plain(src ast.Expr) string { return "wanted true, got false" + parens(source(src)) }

func Of(e ir.Expr, written ast.Expr) []Part {
	if b, ok := e.(*ir.Binary); ok && ShowsOperands(b, written) {
		return Compare(b)
	}
	if u, ok := written.(*ast.UnaryExpr); ok && u.Op == ast.UnaryNot {
		return text("didn't want true" + parens(source(u.Operand)))
	}
	return text(Plain(written))
}

// Lowering may have rewritten e, whose operands are then not what was written.
func ShowsOperands(e *ir.Binary, written ast.Expr) bool {
	return opSymbol[e.Op] != "" && e.AST != nil && ast.Expr(e.AST) == written &&
		scalar(e.Left.ExprType()) && scalar(e.Right.ExprType())
}

func Written(stmt ast.Stmt) ast.Expr {
	call, ok := stmt.(*ast.CallStmt)
	if !ok || call.Call == nil || len(call.Call.Args.Args) != 1 {
		return nil
	}
	arg, _ := call.Call.Args.Args[0].(ast.Arg)
	return arg.Value
}

func scalar(t *ir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeString, ir.TypeInt, ir.TypeFloat, ir.TypeBool:
		return true
	}
	return false
}

var opSymbol = map[ast.BinaryOp]string{
	ast.BinEq: "==", ast.BinNeq: "!=", ast.BinLt: "<", ast.BinLte: "<=", ast.BinGt: ">", ast.BinGte: ">=",
}

func (s side) parts() []Part { return append([]Part{{Value: s.value}}, text(parens(s.source()))...) }

func (s side) source() string {
	if s.literal() {
		return ""
	}
	return source(s.src)
}

func (s side) literal() bool {
	if s.src == nil {
		_, ok := s.value.(*ir.Literal)
		return ok
	}
	src := s.src
	if call, ok := src.(*ast.CallExpr); ok && len(call.Args.Args) == 1 {
		fn, named := call.Func.(*ast.IdentExpr)
		arg, plain := call.Args.Args[0].(ast.Arg)
		if named && plain && fn.Name == s.value.ExprType().String() {
			src = arg.Value
		}
	}
	if u, ok := src.(*ast.UnaryExpr); ok && u.Op == ast.UnaryNeg {
		src = u.Operand
	}
	_, ok := src.(*ast.LiteralExpr)
	return ok
}

func text(s string) []Part { return []Part{{Text: s}} }

func parens(src string) string {
	if src == "" || strings.ContainsRune(src, '\n') {
		return ""
	}
	return " (" + src + ")"
}

func join(parts ...[]Part) []Part {
	var out []Part
	for _, ps := range parts {
		for _, p := range ps {
			if p.Value == nil && p.Text == "" {
				continue
			}
			if n := len(out); n > 0 && p.Value == nil && out[n-1].Value == nil {
				out[n-1].Text += p.Text
				continue
			}
			out = append(out, p)
		}
	}
	return out
}

func source(e ast.Expr) string {
	if p, ok := e.(*ast.ParenExpr); ok {
		return source(p.Inner)
	}
	if e == nil {
		return ""
	}
	return parser.FormatExpr(e)
}
