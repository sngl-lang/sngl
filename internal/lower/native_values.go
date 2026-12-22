package lower

import (
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// Only a call of a `#[go.native]` declaration is emitted; its bare name is not.
var passNativeValues = pass{
	name:    "NativeValues",
	enabled: func(Features) bool { return true },
	apply:   lowerNativeValues,
}

func lowerNativeValues(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	return ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) {
		id, ok := e.(*ir.Ident)
		if !ok || id.Type == nil || id.Type.Kind != ir.TypeFunc {
			return e, nil
		}
		fn, ok := id.Sym.In(pkg).(*ir.Func)
		if !ok || fn.Foreign.Scheme == "" || fn.Foreign.Marked {
			return e, nil
		}
		return callingLambda(id, fn), nil
	})
}

func callingLambda(id *ir.Ident, fn *ir.Func) *ir.Lambda {
	wrapper := &ir.Func{Return: fn.Return, IsAsync: fn.IsAsync}
	call := &ir.Call{Type: fn.Return, Func: ir.RefTo(fn)}
	if id.SelAST != nil {
		call.AST = &ast.CallExpr{Pos: id.SelAST.Pos, Func: id.SelAST}
	} else if id.AST != nil {
		call.AST = &ast.CallExpr{Pos: id.AST.Pos, Func: id.AST}
	}
	for i, p := range fn.Params {
		wp := &ir.Param{Name: "__arg" + strconv.Itoa(i), Type: p.Type}
		wrapper.Params = append(wrapper.Params, wp)
		call.Args = append(call.Args, ir.CallArg{Value: &ir.Ident{Name: wp.Name, Type: wp.Type, Sym: ir.SymRef(wp)}})
	}
	if fn.Return == nil || fn.Return.Kind == ir.TypeVoid {
		wrapper.Block = []ir.Stmt{&ir.CallStmt{Call: call}}
	} else {
		wrapper.Block = []ir.Stmt{&ir.Return{Value: call}}
	}
	return &ir.Lambda{Type: id.Type, Func: wrapper}
}
