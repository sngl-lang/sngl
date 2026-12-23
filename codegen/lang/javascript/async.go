package javascript

import (
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// A start that waits is an async function called without `await`, which runs
// to its first one. passAsyncStart has made any other a plain call.
func init() {
	codegen.RegisterIntrinsic(langJS, lower.AsyncStartIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "(" + tr(args[0]) + ")()", nil
	})
}
