package build

import (
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/ir"
)

// installRun makes the `@run` handler the program wrote on t's host a
// function of the program's, ir.Package.Run.
//
// A function rather than a handler kept on the output: a handler reached only
// through ir.Output is in no body, so every pass that enumerates what a
// program runs would skip it -- the timer-in-a-window history, where a
// schedule on an owner no walk named compiled and never ran. As a function it
// is lowered like any other, and the host's entry point is the one caller.
func installRun(pkg *ir.Package, t Target) {
	var h *ir.Func
	for _, o := range pkg.Outputs {
		if o.Lang == t.Lang && o.Platform == t.Platform && o.Run != nil {
			h, pkg.RunPos = o.Run, o.RunPos
		}
	}
	if h == nil {
		return
	}
	fn := &ir.Func{
		Name:   uniqueFuncName(pkg, "__run"),
		Params: h.Params,
		Return: ir.TypVoid,
		Block:  h.Block,
	}
	checker.AnalyzeSynthesizedFunc(pkg, nil, fn)
	pkg.Funcs = append(pkg.Funcs, fn)
	pkg.Run = fn
}
