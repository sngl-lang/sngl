package lower

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passAsyncCapable refuses a program that names `sngl:async` on a target with
// no answer for it.
//
// The two ids are declared now, so a program can write them -- and what a
// target that cannot emit one produced was neither an error nor working code.
// `RequireIntrinsicFallback` is the guard for this, and it never saw the call:
// a backend consults it at the generic path, and bubbletea's Go emitter had
// already spelled the call as a method on the model. So `async.do` there
// emitted `m.post(func(){…})` and the first anyone heard of it was the Go
// compiler reporting an undefined method, with no position in the SNGL that
// asked for it.
//
// It runs ahead of passAsyncOffload rather than beside refuseAsyncOffload,
// which answers the same question for a *blocking call* the offload has to
// move. That pass synthesizes calls to both ids itself, so a check after it
// would report the compiler's own rewrites at whatever position they inherited.
//
// It does *not* see only what a program wrote, though: passPlatformExtensionBody
// has already swapped an override's body into the declaration, so a platform
// package's own `async.do` is walked too. That is right -- a platform whose
// override needs the hand-over must answer for it -- but the first override
// written for a target with AsyncPost false would point its diagnostic inside
// that package's own .sngl, at a target the program author picked and a line
// they cannot act on.
var passAsyncCapable = pass{
	name:    "AsyncCapable",
	enabled: func(Features) bool { return true },
	apply:   applyAsyncCapable,
}

func applyAsyncCapable(pkg *ir.Package, caps Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	for _, block := range allBlocks(pkg) {
		for _, s := range *block {
			for _, c := range asyncIntrinsicCalls(pkg, s) {
				if err := refuseAsyncIntrinsic(pkg, c, s, caps, opts); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// asyncIntrinsicCalls is every async call a statement holds, at any depth of
// its expressions -- a post is as likely to be an argument or an initializer
// as a statement of its own.
//
// Both ids rather than the first one found: a statement may name one the
// target answers and one it does not, and stopping early checks the wrong half.
func asyncIntrinsicCalls(pkg *ir.Package, s ir.Stmt) []*ir.Call {
	var out []*ir.Call
	_ = ir.Walk(s, func(n ir.Node) error {
		c, ok := n.(*ir.Call)
		if !ok || c.Func.In(pkg) == nil {
			return nil
		}
		switch c.Func.In(pkg).Intrinsic {
		case AsyncDoIntrinsic, AsyncStartIntrinsic:
			out = append(out, c)
		}
		return nil
	})
	return out
}

// refuseAsyncIntrinsic names the half of the build that has to change, because
// the two are answered by different ones: a platform reaches the thread it
// draws on, a language starts work that does not block.
func refuseAsyncIntrinsic(pkg *ir.Package, c *ir.Call, s ir.Stmt, caps Features, opts Options) error {
	switch c.Func.In(pkg).Intrinsic {
	case AsyncDoIntrinsic:
		if caps.AsyncPost {
			return nil
		}
		return ir.Decline(opts.Platform, "%s: async.do runs a closure back on the thread the target draws on, and %s has no way to reach one", callPos(c, s), platformOrThis(opts.Platform))
	case AsyncStartIntrinsic:
		if caps.AsyncSpawn {
			return nil
		}
		// Both halves, because either may have withdrawn it: the language
		// answers the id, and a platform whose handlers are not written in
		// that language takes it back -- html's are JavaScript whatever
		// serves the page.
		return ir.Decline(opts.Platform, "%s: async.start runs a closure without waiting for it, and %s has no way to start one", callPos(c, s), describeBuild(opts))
	}
	return nil
}

// callPos is the call's own position rather than the statement's. allBlocks
// hands over a view body before the handler bodies hanging off it, so a post
// written inside a `@click` inside a `vbox` was reported at the vbox.
func callPos(c *ir.Call, s ir.Stmt) ast.Pos {
	if c.AST != nil {
		return c.AST.Pos
	}
	return ir.StmtPos(s)
}

func describeBuild(opts Options) string {
	switch {
	case opts.Language != "" && opts.Platform != "":
		return opts.Language + " on " + opts.Platform
	case opts.Language != "":
		return opts.Language
	case opts.Platform != "":
		return opts.Platform
	}
	return "this build"
}
