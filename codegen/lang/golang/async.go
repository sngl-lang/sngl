package golang

import (
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// Running something without waiting for it is the half of the offload the
// *language* answers: `go f()` needs no toolkit and no thread of anyone's in
// particular. Getting back to the thread that draws is the other half, and no
// language has an opinion about that -- each platform registers its own
// async.do.
func init() {
	codegen.RegisterIntrinsic(langGo, lower.AsyncStartIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		if len(args) != 1 {
			return "", nil
		}
		return "go " + tr(args[0]) + "()", nil
	})
}

// RegisterRun answers async.run on platform with post, what its async.do
// calls.
func RegisterRun(platform, post string) {
	codegen.RegisterPlatformLangIntrinsic(platform, langGo, lower.AsyncRunIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return runPosted(post, tr(args[0])), []string{asyncRuntime}
	})
}

func runPosted(post, f string) string { return "snglasync.Run(" + post + ", " + f + ")" }
