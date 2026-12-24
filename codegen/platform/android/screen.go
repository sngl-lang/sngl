package android

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// mainScreen is the composable of the launcher activity, which a test, a
// sources-only build and a batch snapshot compose.
const mainScreen = "MainScreen"

// activityView is what one activity shows: the statements its composable
// draws and its own nodes around them (activityContent).
type activityView struct {
	Class  *ir.HostClass // nil for the one view of a build reaching fewer than two activities
	Screen string        // "MainScreen", or "<Class>Screen"
	View   []ir.Stmt
	Around []*ir.NodeInst
}

// buildViews is what the build's composables draw: the package body cut
// into one view per activity (activityViews) -- or, for a harness that
// isolated a component, that component's body, one view with nothing around
// it.
func buildViews(ctx *codegen.CodegenCtx, activities []*ir.HostClass, launches func(*ir.HostClass) bool) (views []activityView, beside []ir.Stmt, err error) {
	if h := ctx.Harness(); h != nil {
		return []activityView{{Screen: mainScreen, View: h.Body}}, nil, nil
	}
	if ctx.Pkg == nil {
		return []activityView{{Screen: mainScreen}}, nil, nil
	}
	return activityViews(ctx.Pkg, ctx.Pkg.Body, activities, launches, func(s ir.Stmt) bool {
		n, ok := s.(*ir.NodeInst)
		return ok && isEffectNode(ctx.Pkg, n)
	})
}

// activityViews cuts body by ir.ActivityOf. Fewer than two activities: one
// view, activityContent(pkg, body), as before. Two or more: one view per
// class in activities' order; a statement of no activity is returned in
// beside where it is a root effect and declined otherwise, nothing dropped.
// (A component with no view, as one holding only a #[kt.override] func,
// leaves no statement behind at all.) The launcher's view (the first activity
// where none is one, as launches says) is MainScreen, which a test composes; every other is
// <Class>Screen. A launcher starts one activity, so two are declined, and two
// activities making one composable -- `main` beside a launcher `home` -- are
// declined, naming both.
func activityViews(pkg *ir.Package, body []ir.Stmt, activities []*ir.HostClass, launches func(*ir.HostClass) bool, rootEffect func(ir.Stmt) bool) (views []activityView, beside []ir.Stmt, err error) {
	if len(activities) < 2 {
		view, around, err := activityContent(pkg, body)
		if err != nil {
			return nil, nil, err
		}
		return []activityView{{Screen: mainScreen, View: view, Around: around}}, nil, nil
	}
	launcher := -1
	for i, hc := range activities {
		if !launches(hc) {
			continue
		}
		if launcher >= 0 {
			return nil, nil, ir.Decline("android", "components %s and %s both hold android.launcher (the MAIN/LAUNCHER intent filter); a launcher starts one activity", activities[launcher].Component, hc.Component)
		}
		launcher = i
	}
	launcher = max(launcher, 0)
	views = make([]activityView, len(activities))
	stmts := make([][]ir.Stmt, len(activities))
	for i, hc := range activities {
		views[i].Class, views[i].Screen = hc, hc.Name+"Screen"
		if i == launcher {
			views[i].Screen = mainScreen
		}
	}
	for i, v := range views {
		for _, w := range views[:i] {
			if v.Screen == w.Screen {
				a, b := v.Class, w.Class
				if i == launcher {
					a, b = b, a
				}
				return nil, nil, ir.Decline("android", "activity %s and %s both make the composable %s; rename one", a.Component, b.Component, v.Screen)
			}
		}
	}
	for _, s := range body {
		i := slices.IndexFunc(activities, func(hc *ir.HostClass) bool { return hc.Name == ir.ActivityOf(s) })
		switch {
		case i >= 0:
			stmts[i] = append(stmts[i], s)
		case rootEffect(s):
			beside = append(beside, s)
		default:
			return nil, nil, ir.Decline("android", "%s: this is drawn in no activity, and the app has %d (%s); write it inside one", stmtWhere(pkg, s), len(activities), activityNames(activities))
		}
	}
	for i := range views {
		if views[i].View, views[i].Around, err = activityContent(pkg, stmts[i]); err != nil {
			return nil, nil, err
		}
	}
	return views, beside, nil
}

// stmtWhere is where s was written, for a diagnostic about it: its own
// position, or the app's host's where the lowering made s.
func stmtWhere(pkg *ir.Package, s ir.Stmt) string {
	if p := ir.StmtPos(s); p.IsValid() {
		return p.String()
	}
	for _, o := range pkg.Outputs {
		if o.AST != nil && o.AST.Pos.IsValid() {
			return o.AST.Pos.String()
		}
	}
	return "android.app"
}

// activityNames is the components of activities as a diagnostic lists them.
func activityNames(activities []*ir.HostClass) string {
	names := make([]string, len(activities))
	for i, hc := range activities {
		names[i] = hc.Component
	}
	return strings.Join(names, ", ")
}

// activityContent parts the package body where the activity's body ends and
// what its slot holds begins. A native composable of the surface family holds
// surfaces and so stands outside the window: the activity's `theme`. Those
// nodes, outermost first, are around; what they hold is the view, in their
// place. So MainScreen is the window and what is written beside it, as it
// was before the activity was a component, and only the activity's class
// composes its body around MainScreen (activityBodyKt). A test, a
// sources-only build and a batch snapshot compose MainScreen and never the
// activity, as they never ran MainActivity: the theme is not theirs.
func activityContent(pkg *ir.Package, stmts []ir.Stmt) (view []ir.Stmt, around []*ir.NodeInst, err error) {
	for _, s := range stmts {
		n, ok := s.(*ir.NodeInst)
		if !ok || !outsideWindow(pkg, n) {
			view = append(view, s)
			continue
		}
		if len(around) > 0 {
			return nil, nil, ir.Decline("android", "the activity's body holds %s beside %s; the class sets one content, so nest them", n.Name, around[0].Name)
		}
		inner, more, err := activityContent(pkg, n.Children)
		if err != nil {
			return nil, nil, err
		}
		view = append(view, inner...)
		around = append([]*ir.NodeInst{n}, more...)
	}
	return view, around, nil
}

// outsideWindow reports whether n is a native composable of the surface
// family, which holds a window rather than standing in one.
func outsideWindow(pkg *ir.Package, n *ir.NodeInst) bool {
	comp := n.Component.In(pkg)
	return comp != nil && comp.IsNative() && comp.Foreign.Scheme == nativeScheme && ir.IsSurfaceFamily(comp.Family.In(pkg))
}

// activityBodyKt is the Kotlin an activity sets as its content: its body's
// nodes around its composable, screen, which stands where they held the
// window, written at indent.
func activityBodyKt(kc *kotlin.KtIRContext, ctx *codegen.CodegenCtx, around []*ir.NodeInst, indent int, screen string) string {
	var b strings.Builder
	at := &ir.NodeInst{}
	cc := &irComposeContext{kc: kc, ctx: ctx, buf: &b, indent: indent, content: at, contentScreen: screen}
	var top ir.Stmt = at
	for _, a := range slices.Backward(around) {
		cp := *a
		cp.Frozen, cp.Children = false, []ir.Stmt{top}
		top = &cp
	}
	cc.renderStmt(top)
	return b.String()
}

// screenPos is where a window was written, for a diagnostic about it.
func screenPos(n *ir.NodeInst) string {
	if p := ir.NodePos(n); p.IsValid() {
		return p.String()
	}
	return "window"
}

// renderContent draws a window's content: its one node, or its nodes in a
// Column.
//
// Content that arrives through a slot -- a window that is an instance of its
// own, under a reactive `if`, handed its body by the caller -- is rendered in
// the caller's lambda, where nothing is the window's root, so the inset is
// put on a Column around the insertion here instead. It is also what lays out
// a body of several nodes there: the lambda hands them to the Screen with no
// layout of their own.
func (cc *irComposeContext) renderContent(stmts []ir.Stmt) {
	if len(stmts) == 0 {
		return
	}
	if slices.ContainsFunc(stmts, func(s ir.Stmt) bool { _, ok := s.(*ir.SlotInst); return ok }) {
		outerRoot := cc.atRoot
		cc.atRoot = false
		cc.writtenColumn(fmt.Sprintf("modifier = %s.%s()", cc.kc.Name(ktModifier), cc.kc.Name(ktSafeDrawingPadding)), stmts)
		cc.atRoot = outerRoot
		return
	}
	if len(stmts) == 1 {
		cc.renderStmt(stmts[0])
		return
	}
	cc.writtenColumn("", stmts)
}

// writtenColumn lays stmts out in a Column no vbox wrote, with its arguments.
// It provides the share a child's flex takes there, as a vbox's content
// provides flexShare: through Compose (LocalFlexShare, flexshare.kt), since
// a slot's content is composed where the slot is invoked. Without it a
// flexing child read the screen's share and filled it.
func (cc *irComposeContext) writtenColumn(args string, stmts []ir.Stmt) {
	cc.line("%s%s {", cc.kc.Name(ktColumn), parenthesized(args))
	cc.indent++
	_, called := shippedUses(cc.ctx.Pkg)
	shared := called[flexShareName]
	if shared {
		cc.line("%s(%s provides { w: Float -> %s.weight(w).%s() }) {", cc.kc.Name("androidx.compose.runtime.CompositionLocalProvider"), localFlexShare, cc.kc.Name(ktModifier), cc.kc.Name("androidx.compose.foundation.layout.fillMaxWidth"))
		cc.indent++
	}
	for _, s := range stmts {
		cc.renderStmt(s)
	}
	if shared {
		cc.indent--
		cc.line("}")
	}
	cc.indent--
	cc.line("}")
}

// parenthesized is a call's argument list, or nothing where it has none.
func parenthesized(args string) string {
	if args == "" {
		return ""
	}
	return "(" + args + ")"
}

// renderScreen draws the window's content while it is visible, and answers
// the system back at the root by sending the app to the background, as
// Android 12 and later do for a launcher activity: the window stays open and
// its `@closed` does not run, since the application -- the process -- goes on,
// and reopening the app shows what was there. The program closes the window;
// a hidden one is not drawn, so its BackHandler is gone and the back finishes
// the activity as it would with nothing to show. A window with a `@key`
// handler hears, while it is drawn, each key before anything in it does
// (keys.kt's SnglWindowKeys), an Escape it leaves going to the system's back
// while it can go back or its search field is open, which the back closes
// first.
func (cc *irComposeContext) renderScreen(n *ir.NodeInst) {
	gated := false
	if v := cc.screen.Visible(cc.kc.Ctx.Pkg); v != nil {
		cc.line("if (%s) {", cc.kc.EvalExpr(v))
		cc.indent++
		gated = true
	}
	cc.line("val __activity = %s.current as? %s", cc.kc.Name(ktLocalContext), cc.kc.Name("android.app.Activity"))
	cc.line("%s {", cc.kc.Name("androidx.activity.compose.BackHandler"))
	// Only the task's root: an activity another app's task launched hands the
	// back to that task, as finishing it does.
	cc.line("    if (__activity?.isTaskRoot != false) {")
	cc.line("        __activity?.moveTaskToBack(true)")
	cc.line("    } else {")
	cc.line("        __activity.finish()")
	cc.line("    }")
	cc.line("}")
	if screenHearsKeys(cc.kc.Ctx.Pkg, n) {
		lam := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "onKey").(*ir.Lambda)
		escapes := "false"
		if c := screenCanGoBack(cc.kc.Ctx.Pkg, n); c != nil {
			escapes = cc.kc.EvalExpr(c)
		}
		// An open search field is closed by the back an Escape is.
		if sn, _ := screenSearchNode(cc.kc.Ctx.Pkg, n); sn != nil && codegen.NodeProp(cc.kc.Ctx.Pkg, sn, "searching") != nil {
			s := codegen.NodeProp(cc.kc.Ctx.Pkg, sn, "searching")
			escapes = "(" + escapes + ") || (" + cc.kc.EvalExpr(s) + ")"
		}
		cc.line("SnglWindowKeys(passEscape = %s, press = %s, %s)", escapes, screenKeyPress(cc.ctx.Pkg, lam), cc.lambdaArg("onKey", lam, 2))
	}
	if !screenDrawsBar(cc.kc.Ctx.Pkg, n) {
		cc.renderContent(n.Children)
		if gated {
			cc.indent--
			cc.line("}")
		}
		return
	}
	title := `""`
	if t := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "title"); t != nil {
		title = cc.kc.EvalExpr(t)
	}
	can := "false"
	if c := screenCanGoBack(cc.kc.Ctx.Pkg, n); c != nil {
		can = cc.kc.EvalExpr(c)
	}
	var up []string
	if lam, ok := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "onUp").(*ir.Lambda); ok && lam.Func != nil {
		for _, stmt := range lam.Func.Block {
			up = append(up, cc.kc.EvalStmt(stmt)...)
		}
	}
	upTag := ""
	if id := userTestTag(cc.kc.Ctx.Pkg, n); id != "" {
		upTag = id + "__back"
	}
	shown, search := "", ""
	if screenSearchable(cc.kc.Ctx.Pkg, n) {
		shown, search = cc.screenSearch(n)
	}
	cc.line("SnglAppBar(title = %s, canGoBack = %s, upTag = %q, onUp = {", title, can, upTag)
	for _, l := range up {
		cc.line("    %s", l)
	}
	cc.line("}, %sicon = %s, actions = {", search, cc.screenIcon(n))
	cc.indent++
	if sc := n.Slots["actions"]; sc != nil {
		outerRoot := cc.atRoot
		cc.atRoot = false
		for _, s := range sc.Body {
			cc.renderStmt(s)
		}
		cc.atRoot = outerRoot
	}
	cc.indent--
	cc.line("}) {")
	cc.indent++
	cc.renderContent(n.Children)
	cc.indent--
	cc.line("}")
	// After the content, so it is asked before a NavHost's own, which the
	// content composes: the dispatcher asks the last added first.
	if can != "false" {
		cc.line("%s(enabled = %s) {", cc.kc.Name("androidx.activity.compose.BackHandler"), can)
		for _, l := range up {
			cc.line("    %s", l)
		}
		cc.line("}")
	}
	// After the way back, so an open search field is closed before the window
	// goes back.
	if shown != "" {
		cc.line("%s(enabled = %s) {", cc.kc.Name("androidx.activity.compose.BackHandler"), shown)
		cc.line("    __onSearching(false)")
		cc.line("}")
	}
	if gated {
		cc.indent--
		cc.line("}")
	}
}

// screenSearch answers the search arguments of a searchable Screen's
// SnglAppBar call and the expression saying whether its field is drawn:
// open, and searchable as the call site says now. Closing it is the bar's
// and a BackHandler's both, so the Screen's `onSearching` is a local, written
// here before the call, which the call is handed and the handler calls.
func (cc *irComposeContext) screenSearch(screen *ir.NodeInst) (shown, args string) {
	n, guard := screenSearchNode(cc.kc.Ctx.Pkg, screen)
	searchable := "true"
	if guard != nil {
		searchable = cc.kc.EvalExpr(guard)
	}
	searching := "false"
	if e := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "searching"); e != nil {
		searching = cc.kc.EvalExpr(e)
	}
	shown = searching
	if searchable != "true" {
		shown = fmt.Sprintf("(%s) && (%s)", searchable, searching)
	}
	query := `""`
	if e := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "query"); e != nil {
		query = cc.kc.EvalExpr(e)
	}
	hint := `""`
	if e := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "hint"); e != nil {
		hint = cc.kc.EvalExpr(e)
	}
	arg := func(name, as string) string {
		lam, ok := codegen.NodeProp(cc.kc.Ctx.Pkg, n, name).(*ir.Lambda)
		if !ok {
			return as + " = {}"
		}
		return cc.lambdaArg(as, lam, 1)
	}
	open := arg("onSearching", "__onSearching")
	cc.line("val %s", strings.Replace(open, "__onSearching = ", "__onSearching: (Boolean) -> Unit = ", 1))
	args = fmt.Sprintf("searchable = %s, searching = %s, query = %s, searchHint = %s, searchTag = %q, onSearching = __onSearching, %s, %s, ", searchable, searching, query, hint, userTestTag(cc.kc.Ctx.Pkg, screen), arg("onQuery", "onQuery"), arg("onSearch", "onSearch"))
	return shown, args
}

// screenSearchable reports whether a Screen draws a search field: its
// `search` slot holds a SnglSearch.
func screenSearchable(pkg *ir.Package, n *ir.NodeInst) bool {
	sn, _ := screenSearchNode(pkg, n)
	return sn != nil
}

// screenSearchNode is the SnglSearch in a Screen's `search` slot, which the
// window's override writes there under `if searchable`, or nil; and that
// `if`'s condition, nil where the optimizer folded it away. The bar is drawn
// once, so the guard is handed to it as its `searchable` rather than
// composed around the call.
func screenSearchNode(pkg *ir.Package, n *ir.NodeInst) (*ir.NodeInst, ir.Expr) {
	sc := n.Slots["search"]
	if sc == nil {
		return nil, nil
	}
	var find func(body []ir.Stmt, guard ir.Expr) (*ir.NodeInst, ir.Expr)
	find = func(body []ir.Stmt, guard ir.Expr) (*ir.NodeInst, ir.Expr) {
		for _, s := range body {
			switch s := s.(type) {
			case *ir.NodeInst:
				if c := s.Component.In(pkg); c != nil && c.Intrinsic == "android:SnglSearch" {
					return s, guard
				}
			case *ir.If:
				if len(s.Else) == 0 && guard == nil {
					if x, g := find(s.Body, s.Cond); x != nil {
						return x, g
					}
				}
			}
		}
		return nil, nil
	}
	return find(sc.Body, nil)
}

// screenIcon is the bar's icon: the window's favicon, drawn by the Screen's
// icon slot, or the launcher's where the window gives none and the output
// has one.
func (cc *irComposeContext) screenIcon(n *ir.NodeInst) string {
	if sc := n.Slots["icon"]; sc != nil && len(sc.Body) > 0 {
		var b strings.Builder
		sub := *cc
		sub.buf, sub.indent, sub.atRoot = &b, cc.indent+1, false
		for _, s := range sc.Body {
			sub.renderStmt(s)
		}
		return "{\n" + b.String() + strings.Repeat("    ", cc.indent) + "}"
	}
	if cc.icon != "" {
		return fmt.Sprintf("{ %s(%s(%s), contentDescription = null, modifier = %s.%s(%s)) }",
			cc.kc.Name("androidx.compose.foundation.Image"), cc.kc.Name("androidx.compose.ui.res.painterResource"), cc.icon,
			cc.kc.Name(ktModifier), cc.kc.Name("androidx.compose.foundation.layout.size"), dp(cc.kc, "24"))
	}
	return "null"
}

// screenKeyPress is the lambda SnglWindowKeys builds the program's KeyPress
// with from the SnglKeyPress it heard, field by field.
func screenKeyPress(pkg *ir.Package, lam *ir.Lambda) string {
	var parts []string
	for _, f := range []string{"key", "ctrl", "alt", "shift", "meta", "editing"} {
		parts = append(parts, f+" = it."+f)
	}
	return "{ " + kotlin.IRTypeToKt(pkg, lam.Func.Params[0].Type) + "(" + strings.Join(parts, ", ") + ") }"
}

// screenHearsKeys reports whether a Screen's `onKey` does anything: the
// window's `@key` has a handler. One with none puts nothing in front of the
// activity's keys.
func screenHearsKeys(pkg *ir.Package, n *ir.NodeInst) bool {
	lam, ok := codegen.NodeProp(pkg, n, "onKey").(*ir.Lambda)
	return ok && lam.Func != nil && len(lam.Func.Block) > 0
}

// screenDrawsBar reports whether a Screen draws its app bar: given a way back
// that is more than the literal `false` a window's default is, or actions.
func screenDrawsBar(pkg *ir.Package, n *ir.NodeInst) bool {
	if screenCanGoBack(pkg, n) != nil || screenSearchable(pkg, n) {
		return true
	}
	sc := n.Slots["actions"]
	return sc != nil && len(sc.Body) > 0
}

// screenCanGoBack is a Screen's `canGoBack`, or nil where it is the literal
// `false`.
func screenCanGoBack(pkg *ir.Package, n *ir.NodeInst) ir.Expr {
	c := codegen.NodeProp(pkg, n, "canGoBack")
	if lit, ok := c.(*ir.Literal); c == nil || ok && lit.Value == "false" {
		return nil
	}
	return c
}

// closeWithWindow finishes the activity when the program closes its window,
// as closing the last window ends the application elsewhere. The state is the
// process's, so the window's own `visible` still says closed when the app is
// opened again: an activity that starts over a window closed that way opens
// it, launched ahead of the finish so the finish sees it open. Only a window
// MainScreen draws itself, whose conditions it can read; a test's activity is
// the test's.
func (cc *irComposeContext) closeWithWindow() {
	sc := cc.screen
	if sc == nil || sc.Owner != nil {
		return
	}
	shown := sc.Shown(cc.kc.Ctx.Pkg, cc.kc.EvalExpr)
	if shown == "" {
		return
	}
	launched := cc.kc.Name("androidx.compose.runtime.LaunchedEffect")
	if v, ok := sc.Visible(cc.kc.Ctx.Pkg).(*ir.Ident); ok {
		own := cc.kc.EvalExpr(v)
		cc.line("%s(Unit) {", launched)
		cc.line("    if (!(%s)) {", own)
		cc.line("        %s = true", own)
		cc.line("    }")
		cc.line("}")
	}
	cc.line("val __closing = %s.current as? %s", cc.kc.Name(ktLocalContext), cc.kc.Name("android.app.Activity"))
	cc.line("%s(%s) {", launched, shown)
	cc.line("    if (!(%s)) {", shown)
	cc.line("        __closing?.finish()")
	cc.line("    }")
	cc.line("}")
}
