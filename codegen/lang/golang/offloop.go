package golang

import (
	"go/ast"
	"go/parser"

	"duckfam.us/sngl/codegen"
)

// postedModel opens a closure posted from an off-loop literal, naming the
// Model the literal was made from as the Model.
const postedModel = codegen.ModelReceiver + " := " + liveModelVar + "\n\t\t_ = " + codegen.ModelReceiver

// readsModel reports whether an off-loop literal's text reads the Model
// outside the closures it posts, which read the live one.
func readsModel(body string) bool {
	expr, err := parser.ParseExpr(body)
	if err != nil {
		return true
	}
	reads := false
	var visit func(ast.Node) bool
	visit = func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			reads = reads || n.Name == codegen.ModelReceiver
		case *ast.SelectorExpr:
			ast.Inspect(n.X, visit)
			return false
		case *ast.KeyValueExpr:
			if _, field := n.Key.(*ast.Ident); field {
				ast.Inspect(n.Value, visit)
				return false
			}
		case *ast.FuncLit:
			return !bindsLiveModel(n)
		}
		return !reads
	}
	ast.Inspect(expr, visit)
	return reads
}

func bindsLiveModel(f *ast.FuncLit) bool {
	if len(f.Body.List) == 0 {
		return false
	}
	a, ok := f.Body.List[0].(*ast.AssignStmt)
	if !ok || len(a.Rhs) != 1 {
		return false
	}
	id, ok := a.Rhs[0].(*ast.Ident)
	return ok && id.Name == liveModelVar
}
