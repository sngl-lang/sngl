package ir

import "duckfam.us/sngl/ast"

// ExprAST is the expression e was checked from, or nil for one the compiler
// made.
func ExprAST(e Expr) ast.Expr {
	switch x := e.(type) {
	case *Literal:
		if x.AST != nil {
			return x.AST
		}
	case *Ident:
		if x.AST != nil {
			return x.AST
		}
	case *Binary:
		if x.AST != nil {
			return x.AST
		}
	case *Unary:
		if x.AST != nil {
			return x.AST
		}
	case *Ternary:
		if x.AST != nil {
			return x.AST
		}
	case *MatchExpr:
		if x.AST != nil {
			return x.AST
		}
	case *Call:
		if x.AST != nil {
			return x.AST
		}
	case *Conversion:
		if x.AST != nil {
			return x.AST
		}
	case *Select:
		if x.AST != nil {
			return x.AST
		}
	case *Index:
		if x.AST != nil {
			return x.AST
		}
	case *StructLit:
		if x.AST != nil {
			return x.AST
		}
	case *ListLit:
		if x.AST != nil {
			return x.AST
		}
	case *Lambda:
		if x.AST != nil {
			return x.AST
		}
	}
	return nil
}
