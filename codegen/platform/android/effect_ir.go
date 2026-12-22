package android

import (
	"fmt"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// renderEffect emits an `effect` node as Compose's own lifetime bracket.
//
// Android is the platform that asks for the node rather than the calls
// passEffect lowers it to (Features.Effects), because DisposableEffect is the
// same construct: a block that runs when it enters the composition, an
// onDispose that runs when it leaves, and a key that ends one lifetime and
// begins the next when it changes. Nothing here schedules or cancels anything
// -- Compose does, and it does it against a composition the framework owns
// rather than a teardown an exit path has to remember to call.
//
// A key of `Unit` is the idiom for "once, for as long as this composition
// lives", which is what an effect with no `on` means.
//
// onDispose is mandatory in the API, so a bracket with only an @mount still
// emits an empty one.
func (cc *irComposeContext) renderEffect(n *ir.NodeInst) {
	mount := codegen.NodeHandler(n, "mount")
	unmount := codegen.NodeHandler(n, "unmount")
	if (mount == nil || mount.Func == nil) && (unmount == nil || unmount.Func == nil) {
		return
	}

	key := "Unit"
	if on := effectKeyArg(n); on != nil {
		key = cc.kc.EvalExpr(on)
	}

	// Bound outside the bracket and read by both halves. onDispose runs when
	// the composition leaves -- by which time the state the key reads already
	// holds the next value, so a handler evaluating the key expression there
	// would see what it is not tearing down.
	if wantsKey(mount) || wantsKey(unmount) {
		cc.effectSeq++
		local := fmt.Sprintf("%s%d", effectKeyLocal, cc.effectSeq)
		cc.line("val %s = %s", local, key)
		key = local
	}
	cc.line("%s(%s) {", cc.kc.Name(ktDisposableEffect), key)
	cc.indent++
	cc.emitEffectBody(mount, key)
	cc.line("onDispose {")
	cc.indent++
	cc.emitEffectBody(unmount, key)
	cc.indent--
	cc.line("}")
	cc.indent--
	cc.line("}")
}

// effectKeyLocal holds the value the running lifetime is keyed on, for as long
// as that lifetime lasts.
const effectKeyLocal = "__snglEffectKey"

// wantsKey reports whether a handler declared a parameter to receive the key.
func wantsKey(h *ir.EventHandler) bool {
	return h != nil && h.Func != nil && len(h.Func.Params) > 0
}

// emitEffectBody writes one side of the bracket, aliasing the captured key to
// the handler's parameter when it declared one.
//
// The mount body goes in a block of its own so two handlers naming their
// parameter the same thing do not shadow one another: onDispose nests inside
// this scope, and Kotlin warns on every effect that used one name twice, which
// is the obvious thing to write.
func (cc *irComposeContext) emitEffectBody(h *ir.EventHandler, key string) {
	if h == nil || h.Func == nil {
		return
	}
	block := wantsKey(h)
	if block {
		cc.line("run {")
		cc.indent++
		cc.line("val %s = %s", h.Func.Params[0].Name, key)
	}
	// A mount that waits is started, as html starts it without waiting
	// (ir.Call.Detached): Compose runs the bracket on the thread it draws on,
	// with nowhere to wait. One that returns leaves its own body.
	var lines []string
	switch {
	case ir.BlockHasAsyncCall(h.Func.Block):
		lines = cc.kc.Coroutine(h.Func.Block)
	case ir.BlockReturns(h.Func.Block):
		lines = cc.kc.Labeled(h.Func.Block)
	default:
		for _, stmt := range h.Func.Block {
			lines = append(lines, cc.kc.EvalStmt(stmt)...)
		}
	}
	for _, line := range lines {
		cc.line("%s", line)
	}
	if block {
		cc.indent--
		cc.line("}")
	}
}

// effectKeyArg is the `on` argument, or nil when the call site wrote none.
func effectKeyArg(n *ir.NodeInst) ir.Expr {
	for _, arg := range n.Props {
		if arg.Name == "on" {
			return arg.Value
		}
	}
	return nil
}

// isEffectNode reports whether a node is a lifetime bracket, by the kind its
// declaration carries rather than by its name.
func isEffectNode(pkg *ir.Package, n *ir.NodeInst) bool {
	return n != nil && n.Component.In(pkg) != nil && n.Component.In(pkg).Builtin == ir.BuiltinEffect
}

// rootEffectNodes are the effects written above the window: at the root of a
// file, or in the app's slot beside the window. A harness view is a
// component's body, which has none.
func rootEffectNodes(ctx *codegen.CodegenCtx, view []ir.Stmt) []*ir.NodeInst {
	if ctx.Harness() != nil {
		return nil
	}
	var out []*ir.NodeInst
	for _, s := range view {
		if n, ok := s.(*ir.NodeInst); ok && isEffectNode(ctx.Pkg, n) {
			out = append(out, n)
		}
	}
	return out
}

// renderRootEffect mounts an effect above the window where the process
// starts. With no `on` it mounts once, and nothing ends the process's
// lifetime but the system, which says nothing. A keyed one is the bracket a
// DisposableEffect is, kept by hand: an apply observer reads the key after
// each write is applied and, when it changed, ends the old lifetime and
// begins the new one -- with no composition to recompose, an observer is what
// sees the write.
func (cc *irComposeContext) renderRootEffect(n *ir.NodeInst) {
	mount := codegen.NodeHandler(n, "mount")
	unmount := codegen.NodeHandler(n, "unmount")
	if (mount == nil || mount.Func == nil) && (unmount == nil || unmount.Func == nil) {
		return
	}
	on := effectKeyArg(n)
	if on == nil {
		cc.line("run {")
		cc.indent++
		cc.emitEffectBody(mount, effectKeyLocal)
		cc.indent--
		cc.line("}")
		return
	}
	key := cc.kc.EvalExpr(on)
	cc.line("run {")
	cc.indent++
	cc.line("var %s = %s", effectKeyLocal, key)
	cc.emitEffectBody(mount, effectKeyLocal)
	cc.line("%s { _, _ ->", cc.kc.Name("androidx.compose.runtime.snapshots.Snapshot")+".registerApplyObserver")
	cc.indent++
	cc.line("val __snglNext = %s", key)
	cc.line("if (__snglNext != %s) {", effectKeyLocal)
	cc.indent++
	cc.emitEffectBody(unmount, effectKeyLocal)
	cc.line("%s = __snglNext", effectKeyLocal)
	cc.emitEffectBody(mount, effectKeyLocal)
	cc.indent--
	cc.line("}")
	cc.indent--
	cc.line("}")
	cc.indent--
	cc.line("}")
}
