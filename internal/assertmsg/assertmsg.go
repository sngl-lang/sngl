// Package assertmsg reads the shape of a test's assertion and says what its
// failure reports, for the interpreter and every compiled target alike.
package assertmsg

import (
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// Part is a piece of a failed assertion's message: text, or, where Value is
// set, what that operand evaluated to.
type Part struct {
	Text  string
	Value ir.Expr
}

// side is one operand of an assertion: its value, and what it was written as,
// which is all that is left of a literal once lowering has replaced it.
type side struct {
	value ir.Expr
	src   ast.Expr
}

// Compare is the message of a comparison that did not hold. A literal is the
// side that was wanted; the other carries its source after its value.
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

// unwanted is the source of two sides that were equal and should not have
// been: the one that is no literal, or both.
func unwanted(left, right side) string {
	l, r := left.source(), right.source()
	if l == "" || r == "" {
		return l + r
	}
	return l + " == " + r
}

// Contains is the message of a list or string that did not hold needle.
func Contains(container, needle ir.Expr) []Part {
	return join(text("wanted "), side{container, ir.ExprAST(container)}.parts(), text(" to contain "), side{needle, ir.ExprAST(needle)}.parts())
}

// Not is the message of a `!x` whose x was true.
func Not(e *ir.Unary) string { return "didn't want true" + parens(source(ir.ExprAST(e.Operand))) }

// Plain is the message of an assertion that only says it was false.
func Plain(src ast.Expr) string { return "wanted true, got false" + parens(source(src)) }

// Of is the message of a compiled target's assertion of e, written in the
// source as written. shows says whether the target can write a value of a
// type. An expression lowering rewrote no longer has the shape its source had,
// so it is reported by the source alone.
func Of(e ir.Expr, written ast.Expr) []Part {
	if b, ok := e.(*ir.Binary); ok && ShowsOperands(b, written) {
		return Compare(b)
	}
	if u, ok := written.(*ast.UnaryExpr); ok && u.Op == ast.UnaryNot {
		return text("didn't want true" + parens(source(u.Operand)))
	}
	return text(Plain(written))
}

// ShowsOperands says whether e's message on a compiled target holds its
// operands' values, rather than its source alone.
func ShowsOperands(e *ir.Binary, written ast.Expr) bool {
	return opSymbol[e.Op] != "" && e.AST != nil && ast.Expr(e.AST) == written &&
		scalar(e.Left.ExprType()) && scalar(e.Right.ExprType())
}

// Written is the expression stmt's assertion was written with, or nil for one
// the compiler made.
func Written(stmt ast.Stmt) ast.Expr {
	call, ok := stmt.(*ast.CallStmt)
	if !ok || call.Call == nil || len(call.Call.Args.Args) != 1 {
		return nil
	}
	arg, _ := call.Call.Args.Args[0].(ast.Arg)
	return arg.Value
}

// Scalar says whether t is a type every language writes a value of itself.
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
	if u, ok := src.(*ast.UnaryExpr); ok && u.Op == ast.UnaryNeg {
		src = u.Operand
	}
	_, ok := src.(*ast.LiteralExpr)
	return ok
}

func text(s string) []Part { return []Part{{Text: s}} }

// parens is src after a value, or nothing where it spans lines.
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
