package kotlin

import (
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

func init() {
	codegen.DeclareLangImplements(langKt, lower.AsyncStartIntrinsic)
	// The arguments are read before the dispatcher is left.
	codegen.RegisterIntrinsic(langKt, lower.AsyncComputeIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		var b strings.Builder
		b.WriteString("run { ")
		names := make([]string, len(args)-1)
		for i, a := range args[1:] {
			names[i] = "computeArg" + strconv.Itoa(i)
			b.WriteString("val " + names[i] + " = " + tr(a) + "; ")
		}
		b.WriteString("SnglCodec.compute { (" + tr(args[0]) + ")(" + strings.Join(names, ", ") + ") } }")
		return b.String(), nil
	})
}

// startCall writes a start that waits as a coroutine on the drawing thread.
// passAsyncStart has made any other a plain call.
func (kc *KtIRContext) startCall(n *ir.Call) (string, bool) {
	if fn := n.Func.In(kc.Ctx.Pkg); fn == nil || fn.Intrinsic != lower.AsyncStartIntrinsic || len(n.Args) != 1 {
		return "", false
	}
	l, ok := n.Args[0].Value.(*ir.Lambda)
	if !ok {
		return "", false
	}
	inner := kc
	for _, name := range codegen.BodyLocals(l.Func.Block) {
		inner = inner.WithLocal(name)
	}
	return strings.Join(inner.Coroutine(l.Func.Block), "\n"), true
}
