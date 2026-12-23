package kotlin

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/assertmsg"
	"duckfam.us/sngl/ir"
)

// testFallbackCtx is the KtIRContext used to render call shapes and any
// expression that lowerTestExpr's test-specific special-cases don't handle.
// It is backed by an empty package, matching the legacy empty-scope
// semantics the two fallbacks here previously relied on: idents resolve to
// themselves and no scope-specific rewriting applies. Built once and reused
// (it carries no per-test state), mirroring golang's testIRContext pattern.
var (
	testFallbackCtxOnce sync.Once
	testFallbackCtx     *KtIRContext
)

func testIRContext() *KtIRContext {
	testFallbackCtxOnce.Do(func() {
		testFallbackCtx = NewIRContext(codegen.NewExprCtx(&ir.Package{}))
	})
	return testFallbackCtx
}

// lowerTestBody lowers a test body's statements, keeping a write and the
// synthesized calls a lowering placed after it -- passEffect's mark and settle
// -- on the UI thread together, with one wait for idle after them: waiting
// between the two let Compose recompose, rekeying a DisposableEffect, before
// the `@update` the write owed had run.
func lowerTestBody(block []ir.Stmt, surf TestSurface, compRecvs map[string]bool, ctxCounts map[string]int, mode TestEmitMode) []string {
	var out []string
	for _, s := range block {
		lines := lowerTestStmt(s, surf, compRecvs, ctxCounts, mode)
		if synthesizedCall(surf.Pkg, s) {
			if n := len(out); n >= 2 && out[n-2] == "}" && out[n-1] == testIdleLine {
				inner, wrapped := uiThreadBody(lines)
				if !wrapped {
					inner = lines
				}
				for i, l := range inner {
					if !wrapped {
						inner[i] = "    " + l
					}
				}
				out = append(append(out[:n-2], inner...), "}", testIdleLine)
				continue
			}
		}
		out = append(out, lines...)
	}
	return out
}

const testIdleLine = "composeTestRule.waitForIdle()"

// uiThreadBody is the statements lines runs on the UI thread, when lines is
// one runOnUiThread block followed by a wait for idle.
func uiThreadBody(lines []string) ([]string, bool) {
	n := len(lines)
	if n < 3 || lines[0] != "composeTestRule.runOnUiThread {" || lines[n-2] != "}" || lines[n-1] != testIdleLine {
		return nil, false
	}
	return lines[1 : n-2], true
}

func synthesizedCall(pkg *ir.Package, s ir.Stmt) bool {
	cs, ok := s.(*ir.CallStmt)
	return ok && cs.Call != nil && cs.Call.Func.In(pkg) != nil && cs.Call.Func.In(pkg).Synthesized
}

func lowerTestStmt(s ir.Stmt, surf TestSurface, compRecvs map[string]bool, ctxCounts map[string]int, mode TestEmitMode) []string {
	switch n := s.(type) {
	case *ir.CallStmt:
		if line, ok := lowerTestAssert(n, surf, compRecvs, mode); ok {
			return []string{line}
		}
		if line, ok := lowerEventTrigger(n, surf, compRecvs); ok {
			return []string{line}
		}
		if line, ok := lowerMobileCall(surf.Pkg, n.Call); ok {
			return []string{line}
		}
		if line, ok := lowerInstanceRead(n.Call, surf, compRecvs); ok {
			return []string{"composeTestRule.runOnUiThread {", "    " + line, "}", testIdleLine}
		}
		// The function a call site gave a func prop, called where the test
		// calls the prop: it writes the program's state, as a handler does.
		if n.Call != nil {
			if _, ok := n.Call.Callee.(*ir.Lambda); ok {
				return []string{"composeTestRule.runOnUiThread {", "    " + lowerTestExpr(n.Call, surf, compRecvs), "}", testIdleLine}
			}
		}
		if c := n.Call; ir.IsTestMethodCall(c) {
			if lines, ok := lowerTestSetContext(surf.Pkg, c, ctxCounts); ok {
				return lines
			}
			// t.snapshot(name): agent-mode routes through the testagent
			// runtime's T.snapshot which invokes the platform-registered
			// capture and posts a snapshotAssert RPC. Native mode has no
			// snapshot story today, so it remains a TODO.
			if ir.IsTestCall(c, ir.TestSnapshotID) && mode == TestEmitAgent && len(c.Args) >= 2 {
				name := lowerTestExpr(c.Args[1].Value, TestSurface{}, nil)
				return []string{fmt.Sprintf("t.snapshot(%s)", name)}
			}
			if ir.IsTestCall(c, ir.TestWaitID) && len(c.Args) == 3 {
				return lowerTestWait(c, surf, compRecvs)
			}
			return []string{fmt.Sprintf("// TODO: lower t.%s — not implemented in android test runner", c.Func.In(surf.Pkg).Name)}
		}
		if c := n.Call; c != nil && c.Func.In(surf.Pkg) != nil && c.Func.In(surf.Pkg).IsMethod() && len(c.Args) > 0 {
			if id, ok := c.Args[0].Value.(*ir.Ident); ok && compRecvs[id.Name] {
				return []string{
					"composeTestRule.runOnUiThread {",
					"    " + lowerTestExpr(c, surf, compRecvs),
					"}",
					"composeTestRule.waitForIdle()",
				}
			}
		}
		// A method mutating the component's state through what it is called
		// on, `c.names.remove(0)`, writes as an assignment does: on the UI
		// thread, and waited for, so what renders from it has recomposed --
		// a keyed loop's copies have moved -- before the next assertion.
		if writesState(s, surf, compRecvs) {
			lines := []string{"composeTestRule.runOnUiThread {"}
			for _, l := range surf.translator().EvalStmt(s) {
				lines = append(lines, "    "+l)
			}
			return append(lines, "}", testIdleLine)
		}
		// A package func writing state is a write as a test's own is: run
		// where Compose recomposes, and waited for, so the effects keyed on
		// what it wrote have run before the next assertion.
		if c := n.Call; c != nil && c.Func.In(surf.Pkg) != nil && !c.Func.In(surf.Pkg).IsMethod() && c.Func.In(surf.Pkg).Purity == ir.PurityMutates {
			lines := []string{"composeTestRule.runOnUiThread {"}
			for _, l := range surf.translator().EvalStmt(s) {
				lines = append(lines, "    "+l)
			}
			return append(lines, "}", testIdleLine)
		}
	case *ir.If:
		// A trigger on a node that may not be rendered is written under the
		// null test that says it is, so the branches are a test's own lines.
		out := []string{"if (" + lowerTestExpr(n.Cond, surf, compRecvs) + ") {"}
		for _, b := range n.Body {
			for _, l := range lowerTestStmt(b, surf, compRecvs, ctxCounts, mode) {
				out = append(out, "    "+l)
			}
		}
		if len(n.Else) > 0 {
			out = append(out, "} else {")
			for _, b := range n.Else {
				for _, l := range lowerTestStmt(b, surf, compRecvs, ctxCounts, mode) {
					out = append(out, "    "+l)
				}
			}
		}
		return append(out, "}")
	case *ir.For:
		iter := ""
		if n.Iter != nil {
			iter = lowerTestExpr(n.Iter, surf, compRecvs)
		}
		out := []string{surf.translator().ForHead(n, iter)}
		for _, b := range n.Body {
			for _, l := range lowerTestStmt(b, surf, compRecvs, ctxCounts, mode) {
				out = append(out, "    "+l)
			}
		}
		return append(out, "}")
	case *ir.LocalVar:
		// `var name T [= expr]` inside a test body. `var`, as the ordinary
		// translator spells it: a SNGL local is mutable, and a test that
		// assigns to one -- `s = s.digit(d)` in a loop -- is Kotlin refusing
		// to reassign a val. The case exists at all so the initializer goes
		// through lowerTestExpr, which is what lets it read `c.<id>.<prop>`.
		// Initializer is the IR-provided Init when present (ir.Normalize
		// injects the zero value otherwise). The declaration is the ordinary
		// translator's, which is what makes a list local one a push adds to.
		if n.Init != nil {
			return []string{surf.translator().LocalVarText(n, lowerTestExpr(n.Init, surf, compRecvs))}
		}
		if ir.PayloadEnum(surf.Pkg, n.Type) != nil {
			return []string{fmt.Sprintf("var %s: %s = null", n.Name, IRTypeToKt(surf.Pkg, n.Type))}
		}
		return []string{fmt.Sprintf("var %s = null", n.Name)}
	case *ir.Assign, *ir.Toggle:
		// A write to state -- `c.<var>…`, or a package var -- runs on the UI
		// thread so Compose recomposes before the next assertion. The write
		// itself is the ordinary translator's, which is what knows a list is a
		// SnapshotStateList and a map a read-only Map.
		if a, ok := s.(*ir.Assign); ok && writesState(s, surf, compRecvs) && readsRefPresence(a.Value, compRecvs) {
			// The ordinary translator has no answer for whether a node is
			// rendered, so the value is the test's own, read first.
			w := *a
			w.Value = &ir.Ident{Name: "__value", Type: a.Value.ExprType()}
			lines := []string{"run {", "    val __value = " + lowerTestExpr(a.Value, surf, compRecvs), "    composeTestRule.runOnUiThread {"}
			for _, l := range surf.translator().EvalStmt(&w) {
				lines = append(lines, "        "+l)
			}
			return append(lines, "    }", "}", "composeTestRule.waitForIdle()")
		}
		if writesState(s, surf, compRecvs) {
			lines := []string{"composeTestRule.runOnUiThread {"}
			for _, l := range surf.translator().EvalStmt(s) {
				lines = append(lines, "    "+l)
			}
			return append(lines, "}", "composeTestRule.waitForIdle()")
		}
	}
	// Anything with no test-specific meaning is an ordinary statement, so the
	// ordinary translator emits it -- which is what `lowerTestExpr` already
	// does on the expression side and what Go's lowerTestStmt does here. A
	// comment instead meant a test calling one of its component's own methods
	// (`c.press(key)`) lowered to nothing at all, and the assertions after it
	// ran against a component nobody had touched.
	return surf.translator().EvalStmt(s)
}

// readsRefPresence reports whether e asks whether one of a test's refs is
// rendered.
func readsRefPresence(e ir.Expr, compRecvs map[string]bool) bool {
	found := false
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if recv, _, _, _, ok := codegen.RefNullTest(x); ok && compRecvs[recv] {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// writesState reports whether an assignment's target is rooted at the
// instance a test holds, or is a member the instance holds by name.
func writesState(s ir.Stmt, surf TestSurface, compRecvs map[string]bool) bool {
	var target ir.Expr
	switch n := s.(type) {
	case *ir.Assign:
		target = n.Target
	case *ir.Toggle:
		target = n.Target
	case *ir.CallStmt:
		c := n.Call
		if c == nil || c.Func.In(surf.Pkg) == nil || c.Func.In(surf.Pkg).Purity != ir.PurityMutates {
			return false
		}
		target = c.Receiver
		if target == nil && len(c.Args) > 0 {
			target = c.Args[0].Value
		}
	}
	for {
		switch n := target.(type) {
		case *ir.Select:
			target = n.Operand
		case *ir.Index:
			target = n.Operand
		case *ir.Ident:
			if compRecvs[n.Name] {
				return true
			}
			kt := surf.translator()
			_, member := kt.IdentRewrites[n.Name]
			return member
		default:
			return false
		}
	}
}

// lowerTestSetContext recognizes a `t.setContext(ctxName, value)` call and
// emits a placeholder val for the context override. The emitted val
// `__test_ctx_<name>` records the intended value so it is visible in the
// generated source, but does NOT yet wire the override into the composable
// tree at test mount time — that requires deeper integration with the
// Android test scaffold and is left for a follow-up task.
//
// The generated statement always compiles: a leading @Suppress annotation
// prevents unused-variable warnings.
func lowerTestSetContext(pkg *ir.Package, c *ir.Call, ctxCounts map[string]int) ([]string, bool) {
	ctxName, val, ok := codegen.TestSetContext(pkg, c)
	if !ok {
		return nil, false
	}
	valExpr := lowerTestExpr(val, TestSurface{}, nil)
	varName := "__test_ctx_" + ctxName
	if ctxCounts != nil {
		if n := ctxCounts[ctxName]; n > 0 {
			varName = fmt.Sprintf("%s_%d", varName, n)
		}
		ctxCounts[ctxName]++
	}
	return []string{
		fmt.Sprintf("// t.setContext(%q, ...): context override recorded; full mount-time wiring is a TODO.", ctxName),
		fmt.Sprintf("@Suppress(\"UNUSED_VARIABLE\") val %s = %s", varName, valExpr),
	}, true
}

func lowerTestAssert(call *ir.CallStmt, surf TestSurface, compRecvs map[string]bool, mode TestEmitMode) (string, bool) {
	c := call.Call
	must := ir.IsTestCall(c, ir.TestMustID)
	if !must && !ir.IsTestCall(c, ir.TestAssertID) || len(c.Args) != 2 {
		return "", false
	}
	expr := lowerTestExpr(c.Args[1].Value, surf, compRecvs)
	name, fail := "assert", "t.error"
	if must {
		name, fail = "must", "t.fatal"
	}
	// junit has no failure that lets the test go on.
	if mode != TestEmitAgent {
		fail = "org.junit.Assert.fail"
	}
	return fmt.Sprintf("if (!(%s)) %s(%s)", expr, fail, assertMessage(call, name, surf, compRecvs)), true
}

func assertMessage(call *ir.CallStmt, name string, surf TestSurface, compRecvs map[string]bool) string {
	out := name + " failed: "
	var parts []string
	for _, p := range assertmsg.Of(call.Call.Args[1].Value, assertmsg.Written(call.AST)) {
		if p.Value == nil {
			out += p.Text
			continue
		}
		value, quote := "("+lowerTestExpr(p.Value, surf, compRecvs)+")", ""
		switch p.Value.ExprType().Kind {
		case ir.TypeString:
			value += `.replace("\\", "\\\\").replace("\"", "\\\"").replace("\n", "\\n")`
			quote = `"`
		case ir.TypeFloat:
			value = FloatStringFn + value
		}
		parts = append(parts, Quote(out+quote), value)
		out = quote
	}
	if out != "" {
		parts = append(parts, Quote(out))
	}
	return strings.Join(parts, " + ")
}

func lowerEventTrigger(call *ir.CallStmt, surf TestSurface, compRecvs map[string]bool) (string, bool) {
	c := call.Call
	tt, ok := codegen.EventTriggerTarget(c)
	if !ok {
		return "", false
	}
	id, event := tt.ID, c.Event
	// A window's back is its app bar's up arrow, which android's SnglAppBar
	// tags with the window's id.
	if event == "back" && tt.Key() == nil && len(c.Args) == 0 {
		return fmt.Sprintf("composeTestRule.onNodeWithTag(%q)%s; composeTestRule.waitForIdle()", id+"__back", clickAction), true
	}
	// A window's key is heard by the window's `@key` as the test gives it,
	// and pressed on, unless the handler stopped it, as a hardware keyboard
	// presses it, handed to the activity's decor view (keys.kt's
	// snglPressKey), so it goes where it would have gone. The test's stop is
	// told of a stopped key once the UI thread is done with it.
	if event == "key" && tt.Key() == nil && len(c.Args) == 2 && windowHandle(surf.Pkg, c.Receiver) {
		press := lowerTestExpr(c.Args[0].Value, surf, compRecvs)
		stop := lowerTestExpr(c.Args[1].Value, surf, compRecvs)
		return fmt.Sprintf("run { val __press = %s; val __stop: () -> Unit = %s; var __stopped = false; composeTestRule.runOnUiThread { __stopped = snglPressKey(%s, __press, __press.key, __press.ctrl, __press.alt, __press.shift, __press.meta) }; composeTestRule.waitForIdle(); if (__stopped) __stop() }", press, stop, testActivity), true
	}
	// A window's search is a person's: the app bar's search action pressed
	// where the field is not open yet, the text put in the field, and the
	// keyboard's search action, each tagged with the window's id by
	// SnglAppBar.
	if event == "search" && tt.Key() == nil && len(c.Args) == 1 && windowHandle(surf.Pkg, c.Receiver) {
		text := lowerTestExpr(c.Args[0].Value, surf, compRecvs)
		field := fmt.Sprintf("composeTestRule.onNode(androidx.compose.ui.test.hasTestTag(%q))", id+"__query")
		return fmt.Sprintf("run { if (composeTestRule.onAllNodes(androidx.compose.ui.test.hasTestTag(%q)).fetchSemanticsNodes().isEmpty()) { composeTestRule.onNode(androidx.compose.ui.test.hasTestTag(%q))%s; composeTestRule.waitForIdle() }; %s.performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.SetText) { it(androidx.compose.ui.text.AnnotatedString(%s)) }; composeTestRule.waitForIdle(); %s.performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.OnImeAction); composeTestRule.waitForIdle() }",
			id+"__query", id+"__search", clickAction, field, text, field), true
	}
	tag := copyMatcher(id, tt.Key())
	if carriesState(c.Args) {
		// The tag sits on the override's root, the Row around the control and
		// its label, so the click targets the toggleable inside it. It flips
		// the control whatever the test passed: this is the input path, as
		// bubbletea's key press is.
		return fmt.Sprintf("composeTestRule.onNode(androidx.compose.ui.test.isToggleable() and (%s or androidx.compose.ui.test.hasAnyAncestor(%s)))%s; composeTestRule.waitForIdle()", tag, tag, clickAction), true
	}
	if carriesProgress(c.Args) {
		// A slider's commit is its SetProgress action, which Material's
		// Slider answers as a drag ending at the value: it reports the value
		// and then that the change is finished. The tag sits on the
		// override's root, which is the slider itself or holds it.
		v := lowerTestExpr(c.Args[0].Value, surf, compRecvs)
		return fmt.Sprintf("composeTestRule.onNode(androidx.compose.ui.test.SemanticsMatcher.keyIsDefined(androidx.compose.ui.semantics.SemanticsActions.SetProgress) and (%s or androidx.compose.ui.test.hasAnyAncestor(%s))).performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.SetProgress) { it((%s).toFloat()) }; composeTestRule.waitForIdle()", tag, tag, v), true
	}
	finder := "composeTestRule.onNode(" + tag + ")"
	// The argument is the test's own expression, read as an assertion reads
	// one: a function of the page it calls is a member of the state object.
	action := composeAction(event, c.Args, func(e ir.Expr) string { return lowerTestExpr(e, surf, compRecvs) })
	if action == "" {
		return fmt.Sprintf("// TODO: no Compose-test action mapped for @%s on #%s", event, id), true
	}
	return fmt.Sprintf("%s.%s; composeTestRule.waitForIdle()", finder, action), true
}

// testActivity is the activity a test's composition is shown in, read on the
// UI thread: the one resumed. The rule a test is handed is not always the
// AndroidComposeTestRule that knows it -- a program with work in flight is
// handed one waiting for that work too, which delegates to it.
const testActivity = "androidx.test.runner.lifecycle.ActivityLifecycleMonitorRegistry.getInstance().getActivitiesInStage(androidx.test.runner.lifecycle.Stage.RESUMED).first()"

// windowHandle reports whether e is a `ui.window`'s `#id`.
func windowHandle(pkg *ir.Package, e ir.Expr) bool {
	for cv, ok := e.(*ir.Conversion); ok; cv, ok = e.(*ir.Conversion) {
		e = cv.Operand
	}
	t := e.ExprType()
	if t == nil || t.Kind != ir.TypeComponent {
		return false
	}
	comp, ok := t.Decl.In(pkg).(*ir.Component)
	return ok && comp.Name == "window" && ir.IsSurfaceFamily(comp.Family.In(pkg))
}

// clickAction clicks the node a trigger found by running its click action, as
// fyne and gtk4 run a widget's callback, rather than by a touch: a touch lands
// where the node is drawn, and on a node past the bottom of the screen it
// lands nowhere.
const clickAction = ".performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.OnClick)"

// composeActionImports are what lowerEventTrigger's finder and actions name:
// extension functions, so a test file that clicks does not compile without
// them. Written only into a file that triggers an event, at the marker.
const (
	composeActionImports = "import androidx.compose.ui.test.onNodeWithTag\n" +
		"import androidx.compose.ui.test.performSemanticsAction\n"
	composeActionMarker = "\x00composeActions\x00"
)

// composeAction maps a SNGL event name + invocation args to its
// Compose-UI-test equivalent. Input/change events take the text the field
// now holds, which the node's SetText action puts there in place of what it
// held, as clickAction runs its OnClick: performTextReplacement asks first
// that the node be an editable text field, and a select is a read-only one
// that answers SetText with the choice it names. A typed select's value is
// written out as text (its toString, which an enum spells as SNGL does), and
// the select chooses the choice whose value it spells.
func composeAction(event string, args []ir.CallArg, lower func(ir.Expr) string) string {
	switch event {
	case "click":
		return strings.TrimPrefix(clickAction, ".")
	case "focus":
		// A field is focused as a tap or a Tab focuses it: what a hardware
		// keyboard types then goes to it.
		return "performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.RequestFocus)"
	case "submit":
		// The keyboard's action key, Done on a field that commits there.
		return "performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.OnImeAction)"
	case "input", "change", "changed":
		text := extractEventValue(args, lower)
		if len(args) == 1 {
			if t := args[0].Value.ExprType(); t != nil && t.Kind != ir.TypeString {
				text = "(" + text + ").toString()"
			}
		}
		return fmt.Sprintf("performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.SetText) { it(androidx.compose.ui.text.AnnotatedString(%s)) }", text)
	case "reachEnd":
		// A scroll's end is reached by scrolling to it, which SnglScroll's
		// effect reports as it would a finger's: the scroll's own semantics
		// action, as far as it goes along either axis, since the trigger
		// does not know which one the scroll has. Content too short to
		// scroll reported its end as it arrived.
		return "performSemanticsAction(androidx.compose.ui.semantics.SemanticsActions.ScrollBy) { it(Float.MAX_VALUE, Float.MAX_VALUE) }"
	}
	return ""
}

// lowerMobileCall answers sngl:test/mobile. A swipe is a finger's, injected
// into what scrolls in the node -- a tabs' pager, or the node where it
// scrolls itself -- since the tag sits on the override's root, around the
// strip as well.
func lowerMobileCall(pkg *ir.Package, c *ir.Call) (string, bool) {
	// The system back is the activity's: its dispatcher asks the handlers a
	// composition registered, the last added first, as the back key does.
	if c != nil && c.Func.In(pkg) != nil && c.Func.In(pkg).Intrinsic == "mobile.back" {
		return "composeTestRule.runOnUiThread { (" + testActivity + " as androidx.activity.ComponentActivity).onBackPressedDispatcher.onBackPressed() }; composeTestRule.waitForIdle()", true
	}
	if c == nil || c.Func.In(pkg) == nil || c.Func.In(pkg).Intrinsic != "mobile.swipe" || len(c.Args) != 2 {
		return "", false
	}
	node := c.Args[0].Value
	for cv, ok := node.(*ir.Conversion); ok; cv, ok = node.(*ir.Conversion) {
		node = cv.Operand
	}
	var path []ir.Expr
	for ix, ok := node.(*ir.Index); ok; ix, ok = node.(*ir.Index) {
		path = append([]ir.Expr{ix.Idx}, path...)
		node = ix.Operand
	}
	sel, ok := node.(*ir.Select)
	if !ok {
		return "", false
	}
	gesture := "swipeRight()"
	if member, ok := codegen.EnumMemberName(c.Args[1].Value); ok && member == "left" {
		gesture = "swipeLeft()"
	}
	tag := copyMatcher(sel.Field, ir.CopyKey(path))
	return fmt.Sprintf("composeTestRule.onAllNodes(androidx.compose.ui.test.hasScrollAction() and (%s or androidx.compose.ui.test.hasAnyAncestor(%s))).onFirst().performTouchInput { %s }; composeTestRule.waitForIdle()", tag, tag, gesture), true
}

// swipeImports are what lowerMobileCall's swipe names: extension functions.
const swipeImports = "import androidx.compose.ui.test.onFirst\n" +
	"import androidx.compose.ui.test.performTouchInput\n" +
	"import androidx.compose.ui.test.swipeLeft\n" +
	"import androidx.compose.ui.test.swipeRight\n"

// carriesProgress reports whether a trigger hands a control a number it
// takes as its position -- a slider's `@change(value float)`.
func carriesProgress(args []ir.CallArg) bool {
	if len(args) != 1 || args[0].Value == nil {
		return false
	}
	t := args[0].Value.ExprType()
	return t != nil && t.Kind == ir.TypeFloat
}

// carriesState reports whether a trigger hands a control its on/off state --
// a checkbox's or a toggle's `@change(checked bool)`.
func carriesState(args []ir.CallArg) bool {
	if len(args) != 1 || args[0].Value == nil {
		return false
	}
	t := args[0].Value.ExprType()
	return t != nil && t.Kind == ir.TypeBool
}

// extractEventValue is the Kotlin source for the value a trigger hands an
// input or change event, its one argument, or an empty literal when it hands
// none.
func extractEventValue(args []ir.CallArg, lower func(ir.Expr) string) string {
	if len(args) != 1 {
		return "\"\""
	}
	return lower(args[0].Value)
}

// lowerTestExpr translates a SNGL test expression to Kotlin source.
// `c.<var>` is a direct field read on MainScreenState. A node's prop read
// (`c.<id>.<prop>`) arrives answered: passTestReach and passNodePropReads
// turn it into the expression the program gave the prop.
//
// surf is what the receiver exposes. MethodFields names component ids that
// are NOT MainScreenState fields — they correspond to widgets gated by `if` /
// `for`, so presence goes through Compose finders rather than the state
// object.
func lowerTestExpr(e ir.Expr, surf TestSurface, compRecvs map[string]bool) string {
	// `<recv>.<id> == null` asks whether the node is rendered now, which is
	// whether the semantics tree holds a node carrying its tag -- and, for
	// `<recv>.<id>[1] == null`, its copy's key.
	if present, ok := ir.RenderedNullTest(e); ok {
		return strconv.FormatBool(present)
	}
	if recv, id, path, present, ok := codegen.RefNullTest(e); ok && compRecvs[recv] {
		nodes := fmt.Sprintf("composeTestRule.onAllNodes(%s).fetchSemanticsNodes().isNotEmpty()", copyMatcher(id, ir.CopyKey(path)))
		if len(path) == 0 {
			// An instance built at run time has no node of its own: it
			// counts itself in PresentRegistry instead.
			nodes = fmt.Sprintf("(%s || %s.containsValue(%q))", nodes, PresentRegistry, id)
		} else if surf.KeyedInstances[id] {
			nodes = fmt.Sprintf("(%s || %s.containsValue(%s))", nodes, PresentRegistry, PresentCopyEntry(id, lowerTestExpr(ir.CopyKey(path), TestSurface{}, nil)))
		}
		if !present {
			return "!" + nodes
		}
		return nodes
	}
	if line, ok := lowerInstanceRead(e, surf, compRecvs); ok {
		return line
	}
	switch n := e.(type) {
	case *ir.Binary:
		left := lowerTestExpr(n.Left, surf, compRecvs)
		right := lowerTestExpr(n.Right, surf, compRecvs)
		if n.Op == ast.BinEq || n.Op == ast.BinNeq {
			left, right = comparableList(n.Left, left), comparableList(n.Right, right)
		}
		left, right = literalAs(surf.Pkg, n.Left, n.Right, left), literalAs(surf.Pkg, n.Right, n.Left, right)
		return arith(n, "("+left+" "+n.Op.String()+" "+right+")")
	case *ir.Unary:
		if n.Op == ast.UnaryNot {
			return "!" + lowerTestExpr(n.Operand, surf, compRecvs)
		}
		return narrowed(n.ExprType(), "-"+lowerTestExpr(n.Operand, surf, compRecvs))
	case *ir.Ternary:
		return surf.translator().Ternary(n, lowerTestExpr(n.Cond, surf, compRecvs), lowerTestExpr(n.Then, surf, compRecvs), lowerTestExpr(n.Else, surf, compRecvs))
	case *ir.Literal:
		if ir.StringReprStruct(n.Type) {
			return Quote(n.Value)
		}
		switch n.Type.Kind {
		case ir.TypeString:
			return Quote(n.Value)
		case ir.TypeNull:
			return "null"
		case ir.TypeInt, ir.TypeFloat:
			return ktLiteral(surf.Pkg, n)
		}
		return n.Value
	case *ir.Ident:
		if compRecvs[n.Name] {
			return n.Name
		}
		return surf.translator().EvalExpr(n)
	case *ir.Select:
		if id, ok := n.Operand.(*ir.Ident); ok && compRecvs[id.Name] {
			return id.Name + "." + SafeIdent(n.Field)
		}
		if t := n.Operand.ExprType(); ir.PayloadEnum(surf.Pkg, t) != nil {
			return "(" + lowerTestExpr(n.Operand, surf, compRecvs) + " as? " + enumVariant(surf.Pkg, t, n.Field) + ")?.value"
		}
		return lowerTestExpr(n.Operand, surf, compRecvs) + "." + selectField(n)
	case *ir.Index:
		operand := lowerTestExpr(n.Operand, surf, compRecvs)
		idx := lowerTestExpr(n.Idx, surf, compRecvs)
		return indexExpr(surf.Pkg, n, operand, idx)
	case *ir.Call:
		// `c.f(…)` on the instance: a method of the state object, or a
		// `derivedStateOf` property when f is a computed.
		if f := n.Func.In(surf.Pkg); f != nil && f.IsMethod() && len(n.Args) > 0 {
			if id, ok := n.Args[0].Value.(*ir.Ident); ok && compRecvs[id.Name] {
				if codegen.IsComputed(f) {
					return id.Name + "." + f.Name
				}
				args := make([]string, 0, len(n.Args)-1)
				for _, a := range n.Args[1:] {
					args = append(args, lowerTestExpr(a.Value, surf, compRecvs))
				}
				return id.Name + "." + f.Name + "(" + strings.Join(args, ", ") + ")"
			}
		}
		// Delegate to the full expression translator for calls and any
		// shape lowerTestExpr's special-cases above don't already cover.
		// Method calls like `c.formatted()` and stdlib calls inside test
		// assertions both flow through here.
		return surf.translator().EvalExpr(e)
	}
	// Final fallback: defer to the full IR translator. Keeps test
	// expressions in lockstep with non-test Kotlin codegen rather than
	// emitting a TODO placeholder that fails Kotlin compilation.
	return surf.translator().EvalExpr(e)
}

// TestEmitMode selects how LowerTestFile wraps per-test bodies.
type TestEmitMode int

const (
	// TestEmitNative produces a JUnit-style class with @Test methods,
	// suitable for inclusion in the user's gradle test sourceset.
	TestEmitNative TestEmitMode = iota
	// TestEmitAgent produces a Kotlin source file with standalone
	// fun testX(t: T) declarations plus a Registry.register init
	// pulling in the per-platform testagent runtime.
	TestEmitAgent
)

// LowerTestFile produces the entire source of a generated Kotlin test
// file. Body lowering is identical across modes; the wrapper differs:
//
//	Native: package + JUnit imports + class MainScreenTest { @Test fun testFoo() { ... } }
//	        Wraps each @Test body with a Compose test rule so that
//	        mutableStateOf-backed MainScreenState fields work without
//	        the "Composer not present" crash. The JUnit runner is
//	        selected via testRunner:
//	          "robolectric" / "" → RobolectricTestRunner (JVM unit tests)
//	          "device"           → AndroidJUnit4         (instrumented tests)
//	Agent:  package + testagent imports + fun testFoo(t: T) { ... } + Registry.register init.
//
// Both modes render every function in fns through the same lowerTestStmt
// walker, so a test body translates identically either way.
// testInstanceVar names the component a test drives. Deliberately not a name
// SNGL source can produce, so a local in the test body never collides.
const testInstanceVar = "__snglTestComponent"

func LowerTestFile(pkg string, fns []*ir.Func, suffixes []string, surf TestSurface, mode TestEmitMode, testRunner string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	switch mode {
	case TestEmitNative:
		// Default to robolectric since that's android.sngl's default
		// for testRunner — native mode without an explicit runner
		// means "run under :app:testDebugUnitTest".
		runner := testRunner
		if runner == "" {
			runner = "robolectric"
		}
		switch runner {
		case "device":
			b.WriteString("import androidx.activity.ComponentActivity\n")
			b.WriteString("import androidx.compose.ui.test.junit4.createAndroidComposeRule\n")
			b.WriteString(composeActionMarker)
			b.WriteString("import androidx.test.ext.junit.runners.AndroidJUnit4\n")
			b.WriteString("import org.junit.Assert.assertTrue\n")
			b.WriteString("import org.junit.Rule\n")
			b.WriteString("import org.junit.Test\n")
			b.WriteString("import org.junit.runner.RunWith\n\n")
			b.WriteString("@RunWith(AndroidJUnit4::class)\n")
			b.WriteString("class MainScreenTest {\n")
			b.WriteString("    @get:Rule val composeRule = createAndroidComposeRule<ComponentActivity>()\n\n")
		default: // robolectric
			b.WriteString("import androidx.activity.ComponentActivity\n")
			b.WriteString("import androidx.compose.ui.test.junit4.createAndroidComposeRule\n")
			b.WriteString(composeActionMarker)
			b.WriteString("import org.junit.Assert.assertTrue\n")
			b.WriteString("import org.junit.Rule\n")
			b.WriteString("import org.junit.Test\n")
			b.WriteString("import org.junit.runner.RunWith\n")
			b.WriteString("import org.robolectric.RobolectricTestRunner\n")
			b.WriteString("import org.robolectric.annotation.Config\n")
			b.WriteString("import org.robolectric.annotation.GraphicsMode\n\n")
			b.WriteString("@RunWith(RobolectricTestRunner::class)\n")
			b.WriteString("@Config(sdk = [33])\n")
			b.WriteString("@GraphicsMode(GraphicsMode.Mode.NATIVE)\n")
			b.WriteString("class MainScreenTest {\n")
			b.WriteString("    @get:Rule val composeRule = createAndroidComposeRule<ComponentActivity>()\n\n")
		}
	case TestEmitAgent:
		b.WriteString("import androidx.compose.ui.test.junit4.ComposeContentTestRule\n")
		b.WriteString(composeActionMarker)
		b.WriteString("import us.duckfam.git.jonathan.sngl.testagent.T\n")
		b.WriteString("import us.duckfam.git.jonathan.sngl.testagent.Registry\n\n")
		// Test bodies emitted below reference `composeTestRule` for
		// runOnUiThread / waitForIdle / onNodeWithTag. These functions
		// are package-level (not members of the JUnit wrapper class
		// MainScreenAgentTest), so they can't see the @Rule field
		// directly. Expose the rule as a package-scope lateinit var
		// initialized by MainScreenAgentTest before its @Test body
		// touches anything that calls into the test functions.
		b.WriteString("lateinit var composeTestRule: ComposeContentTestRule\n\n")
	}

	// What a body's translation requires -- the i18n runtime a context's
	// default spells -- written at the marker with the actions' imports.
	var required []string
	for i, fn := range fns {
		suffix := suffixes[i]
		compRecvs := compReceiverSet(fn)
		// Pick the first component-typed param's name as the local
		// receiver so `<recv>.<field>` reads in the lowered body
		// resolve. Falls back to "c" for assertion-only tests with
		// no component param.
		recv := "c"
		for _, p := range fn.Params {
			if p.Type != nil && p.Type.Kind == ir.TypeComponent {
				recv = p.Name
				break
			}
		}
		ctxCounts := map[string]int{}
		switch mode {
		case TestEmitNative:
			fmt.Fprintf(&b, "    @Test fun test%s() {\n", suffix)
			// Native mode has no TestModelAccessor; construct the
			// hoisted state directly. composeRule.setContent mounts
			// the screen so mutableStateOf-backed fields work.
			block, isurf := spellInstanceReads(codegen.LowerInstanceReads(fn.Block, surf.Pkg), surf.forInstance(recv, fn), compRecvs)
			setup, block := splitAtMount(block)
			pre := ""
			if lines := lowerTestSetup(setup, isurf, compRecvs); len(lines) > 0 {
				b.WriteString("        val __pre = mutableMapOf<String, Any?>()\n")
				for _, line := range lines {
					fmt.Fprintf(&b, "        %s\n", line)
				}
				pre = "__pre"
			}
			fmt.Fprintf(&b, "        val %s = MainScreenState(%s)\n", recv, pre)
			// lowerTestStmt emits `composeTestRule`; the native
			// wrapper names the rule `composeRule`. Bind one to the
			// other so those per-stmt lowerings resolve.
			b.WriteString("        @Suppress(\"UNUSED_VARIABLE\") val composeTestRule = composeRule\n")
			// A test starts no process; android.appContext() is the test
			// application's.
			b.WriteString("        SnglProcess.context = composeRule.activity.applicationContext\n")
			fmt.Fprintf(&b, "        composeRule.setContent { MainScreen(%s) }\n", recv)
			for _, line := range lowerTestBody(block, isurf, compRecvs, ctxCounts, TestEmitNative) {
				fmt.Fprintf(&b, "        %s\n", line)
			}
			required = append(required, isurf.required()...)
			b.WriteString("    }\n\n")
		case TestEmitAgent:
			fmt.Fprintf(&b, "fun test%s(t: T) {\n", suffix)
			// See the Go and JS lowerers: the instance is always built, the
			// declared name bound only when the test declared one.
			b.WriteString("    clearCurrentTestModel()\n")
			block, isurf := spellInstanceReads(codegen.LowerInstanceReads(fn.Block, surf.Pkg), surf.forInstance(testInstanceVar, fn), compRecvs)
			// What the test sets up before it needs its component is what
			// the state is made from, where it mounts (passTestMount).
			setup, block := splitAtMount(block)
			pre := ""
			if lines := lowerTestSetup(setup, isurf, compRecvs); len(lines) > 0 {
				b.WriteString("    val __pre = mutableMapOf<String, Any?>()\n")
				for _, line := range lines {
					b.WriteString("    " + line + "\n")
				}
				pre = "__pre"
			}
			b.WriteString("    val " + testInstanceVar + " = newTestComponent(" + pre + ")\n")
			b.WriteString("    setCurrentTestModel(" + testInstanceVar + ")\n")
			if recv := codegen.TestComponentParam(fn); recv != "" {
				fmt.Fprintf(&b, "    val %s = %s\n", recv, testInstanceVar)
			}
			// A test that waits waits where it calls, in a coroutine of its
			// own the harness's thread blocks on.
			indent := "    "
			if fn.IsAsync {
				b.WriteString("    kotlinx.coroutines.runBlocking {\n")
				indent = "        "
			}
			for _, line := range lowerTestBody(block, isurf, compRecvs, ctxCounts, TestEmitAgent) {
				fmt.Fprintf(&b, "%s%s\n", indent, line)
			}
			required = append(required, isurf.required()...)
			if fn.IsAsync {
				b.WriteString("    }\n")
			}
			b.WriteString("}\n\n")
		}
	}

	switch mode {
	case TestEmitNative:
		b.WriteString("}\n")
	case TestEmitAgent:
		// SnglTestRegistration is a singleton with an init {} block so
		// callers can force-load registration by referencing the class
		// (Kotlin top-level `val` initializers only run when something
		// touches the file's facade class, which can be optimized away
		// on Android).
		b.WriteString("object SnglTestRegistration {\n")
		b.WriteString("    init {\n")
		for i := range fns {
			suffix := suffixes[i]
			fmt.Fprintf(&b, "        Registry.register(%q, ::test%s)\n", suffix, suffix)
		}
		b.WriteString("    }\n")
		b.WriteString("    fun ensure() {}\n")
		b.WriteString("}\n")
	}

	src := b.String()
	imports := ""
	if strings.Contains(src, ".onAllNodesWithTag(") {
		imports = "import androidx.compose.ui.test.onAllNodesWithTag\n"
	}
	if strings.Contains(src, ".onNodeWithTag(") || strings.Contains(src, ".performSemanticsAction(") {
		imports += composeActionImports
	}
	if strings.Contains(src, ".performTouchInput {") {
		imports += swipeImports
	}
	for _, path := range slices.Compact(slices.Sorted(slices.Values(required))) {
		imports += "import " + path + "\n"
	}
	return strings.Replace(src, composeActionMarker, imports, 1)
}

// required is what the surface's own translator was asked to import. The
// shared fallback is no file's, so it answers nothing.
func (surf TestSurface) required() []string {
	if surf.kt == nil {
		return nil
	}
	return surf.kt.Imports()
}

// lowerInstanceRead spells a codegen.InstanceReadMethod call through the
// InstanceRegistry entry the instance registered under.
func lowerInstanceRead(e ir.Expr, surf TestSurface, compRecvs map[string]bool) (string, bool) {
	c, ok := e.(*ir.Call)
	if !ok || c.Func.In(surf.Pkg) == nil {
		return "", false
	}
	r, ok := surf.InstanceReads[c.Func.In(surf.Pkg).Name]
	if !ok {
		return "", false
	}
	args := c.Args
	entry := fmt.Sprintf("%q", r.ID)
	if r.Keyed && len(args) > 0 {
		entry = PresentCopyEntry(r.ID, lowerTestExpr(args[0].Value, surf, compRecvs))
		args = args[1:]
	}
	vals := make([]string, len(args))
	for i, a := range args {
		vals[i] = lowerTestExpr(a.Value, surf, compRecvs)
	}
	call := InstanceMemberCall(entry, r.Member, "listOf("+strings.Join(vals, ", ")+")")
	if t := r.Type(); t != nil && t.Kind != ir.TypeVoid {
		return "(" + call + " as " + IRTypeToKt(surf.Pkg, t) + ")", true
	}
	return call, true
}

// spellInstanceReads stands each instance read a test's value reads in for a
// name the translator spells as lowerInstanceRead does, so a read inside an
// interpolation or a conversion, which reach the translator whole, is spelled
// too. A call made as a statement is left for lowerTestStmt.
func spellInstanceReads(block []ir.Stmt, surf TestSurface, compRecvs map[string]bool) ([]ir.Stmt, TestSurface) {
	if len(surf.InstanceReads) == 0 || surf.kt == nil {
		return block, surf
	}
	rewrites := maps.Clone(surf.kt.IdentRewrites)
	n := 0
	_ = ir.Rewrite(block, func(node ir.Node) (ir.Node, error) {
		if cs, ok := node.(*ir.CallStmt); ok {
			if _, isRead := lowerInstanceRead(cs.Call, surf, compRecvs); isRead {
				return node, ir.SkipDir
			}
			return node, nil
		}
		e, ok := node.(ir.Expr)
		if !ok {
			return node, nil
		}
		text, isRead := lowerInstanceRead(e, surf, compRecvs)
		if !isRead {
			return node, nil
		}
		name := fmt.Sprintf("__snglRead%d", n)
		n++
		rewrites[name] = text
		return &ir.Ident{Name: name, Type: e.ExprType()}, ir.SkipDir
	})
	kc := *surf.kt
	kc.IdentRewrites = rewrites
	surf.kt = &kc
	return block, surf
}

// compReceiverSet returns the names of fn's component-typed params. It is what
// lowerTestStmt takes as compRecvs, so `<recv>.<field>` reads are recognized
// whatever the param is called.
func compReceiverSet(fn *ir.Func) map[string]bool {
	out := map[string]bool{}
	for _, p := range fn.Params {
		if p.Type != nil && p.Type.Kind == ir.TypeComponent {
			out[p.Name] = true
		}
	}
	return out
}

// TestSurface is what a test's component receiver exposes, as the emitters
// need to tell one read from another.
type TestSurface struct {
	// MethodFields is every component func and computed package func: a name
	// the state object does not hold a cell for.
	MethodFields map[string]bool
	// Pkg is the package under test, and Members what MainScreen spells each
	// state member as (`state.<name>`). With both, an expression the test
	// lowerer has no special case for renders the way MainScreen renders it,
	// through the instance the test holds.
	Pkg     *ir.Package
	Members map[string]string
	// Platform is the build's, which a platform's intrinsic emitters are
	// keyed by: android answers sngl:ui/nav's `current` that way, read
	// through the instance as MainScreen reads it.
	Platform string
	// KeyedInstances is codegen.KeyedInstanceIDs: the ids a copy of which
	// may be an instance built at run time, registered in PresentRegistry
	// under its key.
	KeyedInstances map[string]bool
	// InstanceReads is codegen.InstanceReads by the method each is lowered
	// to (codegen.LowerInstanceReads): a member read through an instance the
	// screen composes, which registers in InstanceRegistry.
	InstanceReads map[string]codegen.InstanceRead

	kt *KtIRContext
}

// forInstance is surf with its translator bound to the instance named recv.
// A test's own locals are left out of the rewrites, so a local sharing a
// state member's name stays a local.
func (surf TestSurface) forInstance(recv string, fn *ir.Func) TestSurface {
	if surf.Pkg == nil {
		return surf
	}
	locals := map[string]bool{}
	for _, p := range fn.Params {
		locals[p.Name] = true
	}
	_ = ir.WalkStmts(fn.Block, func(s ir.Stmt) error {
		switch n := s.(type) {
		case *ir.LocalVar:
			locals[n.Name] = true
		case *ir.For:
			locals[n.Key] = true
			if n.Value != "" {
				locals[n.Value] = true
			}
		}
		return nil
	})
	rewrites := map[string]string{}
	for name, spelled := range surf.Members {
		if locals[name] {
			continue
		}
		rewrites[name] = recv + strings.TrimPrefix(spelled, "state")
	}
	ec := codegen.NewExprCtx(surf.Pkg)
	ec.Platform = surf.Platform
	kc := NewIRContext(ec)
	kc.IdentRewrites = rewrites
	surf.kt = kc
	return surf
}

func (surf TestSurface) translator() *KtIRContext {
	if surf.kt != nil {
		return surf.kt
	}
	return testIRContext()
}

// A test body's sngl:test calls are answered here, where the body is lowered,
// rather than by an emitter.
func init() {
	codegen.DeclareLangImplements("kotlin", ir.TestAssertID, ir.TestMustID, ir.TestSnapshotID, ir.TestSetContextID)
}

// CopySemanticsKey is the semantics property the screen declares and sets on
// each copy of a node a test indexes, holding the copy's key (ir.CopyProp).
const CopySemanticsKey = "SnglCopy"

// copyMatcher finds the node carrying the tag id, and where key is not nil
// the copy of it a loop rendered whose SnglCopy holds key.
func copyMatcher(id string, key ir.Expr) string {
	tag := fmt.Sprintf("androidx.compose.ui.test.hasTestTag(%q)", id)
	if key == nil {
		return tag
	}
	return fmt.Sprintf("(%s and androidx.compose.ui.test.SemanticsMatcher.expectValue(%s, %s))", tag, CopySemanticsKey, lowerTestExpr(key, TestSurface{}, nil))
}

// PresentRegistry is the map the screen declares in a test build, holding a
// token for each instance built at run time that a test null-tests while it is
// composed, under the id its call site gave it -- or for one copy of it,
// PresentCopyEntry. Each test's state empties it, since a composition an
// earlier test left is never disposed.
const PresentRegistry = "SnglPresent"

// InstanceRegistry is the map an instance a test reads a member of registers
// itself in while it is composed, under its PresentRegistry entry: a closure
// per member, handed a call's arguments.
const InstanceRegistry = "SnglInstances"

// InstanceKeyParam is the parameter such an instance's composable is handed
// its InstanceRegistry entry in.
const InstanceKeyParam = "__sngl"

// InstanceMemberCall is the registry's closure for r called with args, a
// Kotlin list of the call's arguments, from the instance registered under
// entry.
func InstanceMemberCall(entry, member, args string) string {
	return fmt.Sprintf("%s[%s]!![%q]!!(%s)", InstanceRegistry, entry, member, args)
}

// PresentCopyEntry is the PresentRegistry entry of one copy of an instance,
// the Kotlin string naming the id and the key the copy stands in.
func PresentCopyEntry(id, key string) string {
	return fmt.Sprintf("%q + %s + \"]\"", id+"[", key)
}

// lowerTestWait renders `t.wait(predicate, ms)`: the predicate asked until it
// holds or the timeout passes, Compose's test clock moved on between, so a
// LaunchedEffect's delay -- a timer's -- elapses as it does on a device. It
// was a TODO, so a test waiting on a timer saw it never tick.
func lowerTestWait(c *ir.Call, surf TestSurface, compRecvs map[string]bool) []string {
	// A predicate written `func() => …` is its expression, read as an
	// assertion reads one -- a node's presence included, which a lambda's own
	// rendering spells as a member of the instance it has none of.
	pred := lowerTestExpr(c.Args[1].Value, surf, compRecvs)
	if l, ok := c.Args[1].Value.(*ir.Lambda); ok && l.Func != nil && len(l.Func.Params) == 0 && len(l.Func.Block) == 1 {
		if ret, ok := l.Func.Block[0].(*ir.Return); ok && ret.Value != nil {
			pred = "{ " + lowerTestExpr(ret.Value, surf, compRecvs) + " }"
		}
	}
	return []string{
		"run {",
		"    val __snglWait = " + pred,
		"    val __snglEnd = System.currentTimeMillis() + (" + lowerTestExpr(c.Args[2].Value, surf, compRecvs) + ")",
		"    while (!__snglWait() && System.currentTimeMillis() < __snglEnd) {",
		"        composeTestRule.mainClock.advanceTimeBy(5)",
		"        " + testIdleLine,
		"    }",
		"}",
	}
}

// splitAtMount is what a test sets up before it mounts its component, and the
// rest, without the mount (passTestMount). A test whose block holds no mount
// mounts first.
func splitAtMount(block []ir.Stmt) (setup, rest []ir.Stmt) {
	for i, s := range block {
		if _, _, ok := codegen.TestMount(s); ok {
			return block[:i], block[i+1:]
		}
	}
	return nil, block
}

// lowerTestSetup writes what setup sets into `__pre`, which the state is made
// from: a context under the name of the var its body reads, a prop or var
// under its own.
func lowerTestSetup(setup []ir.Stmt, surf TestSurface, compRecvs map[string]bool) []string {
	var out []string
	for _, s := range setup {
		switch x := s.(type) {
		case *ir.CallStmt:
			if name, val, ok := codegen.TestSetContext(surf.Pkg, x.Call); ok {
				out = append(out, fmt.Sprintf("__pre[%q] = %s", "__ctx_"+name, lowerTestExpr(val, surf, compRecvs)))
			}
		case *ir.Assign:
			if sel, ok := x.Target.(*ir.Select); ok {
				out = append(out, fmt.Sprintf("__pre[%q] = %s", sel.Field, lowerTestExpr(x.Value, surf, compRecvs)))
			}
		}
	}
	return out
}
