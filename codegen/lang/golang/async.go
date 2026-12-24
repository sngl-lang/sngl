package golang

import (
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// Running something without waiting for it is the half of the offload the
// *language* answers: `go f()` needs no toolkit and no thread of anyone's in
// particular. Getting back to the thread that draws is the other half, and no
// language has an opinion about that -- each platform registers its own
// lower.AsyncDoIntrinsic.
func init() {
	codegen.RegisterIntrinsic(langGo, lower.AsyncSpawnIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		if len(args) == 0 {
			return "", nil
		}
		if len(args) > 1 {
			spelled := make([]string, len(args))
			for i, a := range args {
				spelled[i] = tr(a)
			}
			return "snglasync.Go(" + strings.Join(spelled, ", ") + ")", []string{asyncRuntime}
		}
		return "go " + tr(args[0]) + "()", nil
	})
	// The goroutine the call waits on is already off the drawing thread.
	codegen.RegisterIntrinsic(langGo, lower.AsyncComputeIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		spelled := make([]string, len(args)-1)
		for i, a := range args[1:] {
			spelled[i] = tr(a)
		}
		return tr(args[0]) + "(" + strings.Join(spelled, ", ") + ")", nil
	})
}

func RegisterRun(platform, post string) {
	codegen.RegisterPlatformLangIntrinsic(platform, langGo, lower.AsyncRunIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return runPosted(post, tr(args[0])), []string{asyncRuntime}
	})
}

func runPosted(post, f string) string { return "snglasync.Run(" + post + ", " + f + ")" }
