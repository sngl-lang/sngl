package golang

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/assertmsg"
	"duckfam.us/sngl/ir"
)

// testIRContext builds a GoIRContext for rendering a test body.
//
//   - Component-typed params get RawFieldAccess so `c.count` reads the
//     unexported Model field directly.
//   - MethodFields names the fields whose `recv.<field>` lowers to a
//     zero-arg method call (component methods / computeds).
//   - Each param binds as a Local.
//
// The ExprCtx is backed by the package being compiled, because the test file
// lands in the same Go package as the model and has to name things the way the
// model emitter named them: a method on a user type as the free
// `CalcDigit(…)`, a top-level func as the free `Format(…)`. Over an empty
// package it knew neither, and emitted `Calc{…}.digit(…)` against a Go type
// with no such method.
func testIRContext(irPkg *ir.Package, platform string, fn *ir.Func, methodFields map[string]bool, instance string) *GoIRContext {
	if irPkg == nil {
		irPkg = &ir.Package{}
	}
	ctx := codegen.NewExprCtx(irPkg)
	ctx.Platform = platform
	// The component under test is the state a read names: a cell the
	// lowering repointed a test's `c.box.checked` at is one of its vars.
	if root := irPkg.RootDecl(); root != nil {
		ctx = ctx.ForComponent(root)
	}
	ctx.FreeFuncs = ModelFreeFuncs(irPkg)
	ctx.RawFieldAccess = map[string]bool{}
	ctx.MethodFields = methodFields
	// Package state and the funcs reading it are Model members, and a test
	// holds its Model as the instance rather than as `m`.
	ctx.StateReceiver = instance
	var params []string
	for _, p := range fn.Params {
		params = append(params, p.Name)
		if p.Type != nil && p.Type.Kind == ir.TypeComponent {
			ctx.RawFieldAccess[p.Name] = true
		}
	}
	return NewIRContext(ctx.WithLocals(append(params, codegen.BodyLocals(fn.Block)...)...))
}

// lowerTestStmt translates one statement of a SNGL test body to Go.
// `t.assert(expr)` becomes an `if !(expr)` failure check; other Test-
// namespace calls (setLocale, tick, test, wait, …) are stubbed as
// comments so the lowered file still compiles while the runner's
// support for them is incrementally filled in. Everything else falls
// through to the generic Go statement renderer (assigns, toggles,
// component-method calls) on GoIRContext, which lets test bodies exercise
// component state and methods.
func lowerTestStmt(s ir.Stmt, gc *GoIRContext) []string {
	if _, preset, ok := codegen.TestMount(s); ok {
		if gc.placedTests {
			return []string{"snglBuild()"}
		}
		return []string{mountLine(gc.Ctx.StateReceiver, preset)}
	}
	if call, ok := s.(*ir.CallStmt); ok {
		if line, ok := lowerTestAssert(call, gc); ok {
			return []string{line}
		}
		if line, ok := lowerEventTrigger(call, gc); ok {
			return []string{line}
		}
		if c := call.Call; ir.IsTestMethodCall(c) {
			if lines, ok := lowerTestSetContext(c, gc); ok {
				return lines
			}
			if line, ok := lowerTestSnapshot(c, gc); ok {
				return []string{line}
			}
			if line, ok := lowerTestWait(c, gc); ok {
				return []string{line}
			}
			return []string{fmt.Sprintf("// TODO: lower t.%s — not implemented in this platform's test runner", c.Func.In(gc.Ctx.Pkg).Name)}
		}
	}
	if ifStmt, ok := s.(*ir.If); ok {
		return lowerTestIf(ifStmt, gc)
	}
	if forStmt, ok := s.(*ir.For); ok {
		return lowerTestFor(forStmt, gc)
	}
	if line, ok := lowerTestRawFieldWrite(s, gc); ok {
		return []string{line}
	}
	return gc.EvalStmt(s)
}

// lowerTestRawFieldWrite handles a test-scope write to `c.<field>` where `c`
// is a RawFieldAccess receiver. The generic GoIRContext mutation path
// capitalizes the field via ExportName (`c.Sel`), but in test scope the
// lowered `_test.go` lives in the same Go package as the Model and must
// write the unexported field directly (`c.sel`). Going through the
// Set<Field> setter is platform-dependent (value-receiver returns Model on
// bubbletea, pointer-receiver returns void on fyne/gtk4), so direct field
// writes are the simplest correct lowering; tests assert on raw field state,
// not reactively-derived view output. Event-driven reactivity is exercised
// via the `c.<id>.<event>()` form (lowerEventTrigger).
//
// The target is any chain of selects and indexes rooted at the instance --
// `c.xs[0]`, `c.ps[1].a` -- and is spelled by the same Select that spells
// the read, so a write and a read of one place cannot disagree.
func lowerTestRawFieldWrite(s ir.Stmt, gc *GoIRContext) (string, bool) {
	switch n := s.(type) {
	case *ir.Assign:
		if !rootedAtRawField(n.Target, gc) {
			return "", false
		}
		return gc.EvalExpr(n.Target) + " " + n.Op.String() + " " + gc.EvalExpr(n.Value), true
	case *ir.Toggle:
		if !rootedAtRawField(n.Target, gc) {
			return "", false
		}
		target := gc.EvalExpr(n.Target)
		return target + " = !" + target, true
	}
	return "", false
}

func rootedAtRawField(e ir.Expr, gc *GoIRContext) bool {
	for {
		switch n := e.(type) {
		case *ir.Select:
			if gc.rawFieldAccess(n.Operand) {
				return true
			}
			e = n.Operand
		case *ir.Index:
			e = n.Operand
		default:
			return false
		}
	}
}

// lowerTestIf emits `if <cond> { <body> } [else { <else> }]` where each
// branch's statements recurse through lowerTestStmt so test intrinsics
// (t.assert, event triggers, t.setContext) keep their dedicated lowering
// inside conditionals.
func lowerTestIf(s *ir.If, gc *GoIRContext) []string {
	cond := gc.EvalExpr(s.Cond)
	out := []string{fmt.Sprintf("if %s {", cond)}
	for _, b := range s.Body {
		for _, line := range lowerTestStmt(b, gc) {
			out = append(out, "\t"+line)
		}
	}
	if len(s.Else) > 0 {
		out = append(out, "} else {")
		for _, b := range s.Else {
			for _, line := range lowerTestStmt(b, gc) {
				out = append(out, "\t"+line)
			}
		}
	}
	out = append(out, "}")
	return out
}

// lowerTestFor emits a for-loop in a test body, recursing on body statements
// through lowerTestStmt so test intrinsics inside the loop still get their
// dedicated lowering. Loop vars bind as locals on a forked context.
//
// The head itself is ForHead's, not a copy of it. It used to be a copy, and a
// copy of only the two shapes that existed when it was written: a counted loop
// in a test emitted `range slices.Values(...)` with two variables, a condition
// loop emitted the condition as a range operand, and `for { }` dereferenced a
// nil Iter and took the test launcher down with it. There is one right answer
// per IterKind and it is already written down once.
func lowerTestFor(s *ir.For, gc *GoIRContext) []string {
	iterExpr := gc.EvalExpr(s.Iter)
	loopGC := gc.WithLocal(s.Key)
	if s.Value != "" {
		loopGC = loopGC.WithLocal(s.Value)
	}

	lines := []string{gc.ForHead(s, iterExpr)}
	for _, stmt := range s.Body {
		for _, l := range lowerTestStmt(stmt, loopGC) {
			lines = append(lines, "\t"+l)
		}
	}
	lines = append(lines, "}")
	return lines
}

// lowerTestSetContext recognizes a `t.setContext(ctxName, value)` call and
// emits a placeholder variable assignment for the context override. The
// emitted var `__test_ctx_<name>` records the intended value so it is
// visible in the generated source, but does NOT yet wire the override into
// the test component's mount-time provider tree — that requires deeper
// integration with the platform's newTestComponent scaffold and is left for
// a follow-up task.
//
// The generated statement always compiles: a blank-identifier assignment
// prevents "declared and not used" errors when the var is referenced nowhere
// else.
func lowerTestSetContext(c *ir.Call, gc *GoIRContext) ([]string, bool) {
	ctxName, val, ok := codegen.TestSetContext(gc.Ctx.Pkg, c)
	if !ok {
		return nil, false
	}
	valExpr := gc.EvalExpr(val)
	// Direct field assignment: after NoContext, every component in
	// Reach(ctx) has a synthesized __ctx_<name> Var on its Model. Tests
	// reach state via the same-package field (newTestComponent returns
	// the Model with raw-field access) so the override propagates into
	// any subsequent c.<method>() call without needing a setter.
	fieldName := "__ctx_" + ctxName
	// Find the component-typed test param to assign on. Tests typically
	// declare a single component param (e.g. `c Counter`); for multiple,
	// emit one assignment per matching receiver to keep behavior explicit.
	var receivers []string
	for name := range gc.Ctx.RawFieldAccess {
		receivers = append(receivers, name)
	}
	// A component whose body reads no context has no field for one: what its
	// methods read, passContext passed them at each call after this one.
	if !codegen.StateFieldNames(gc.Ctx.Pkg)[fieldName] {
		receivers = nil
	}
	if len(receivers) == 0 {
		// Fallback: no component-typed param. Record intent so the test still
		// compiles; the override won't reach a Model field, but the value is
		// referenced (via blank) to avoid unused-variable errors.
		note := fmt.Sprintf("// t.setContext(%q, ...): no Model field holds it; the calls after it are passed the value.", ctxName)
		// Go has no type for a bare nil to take.
		if ir.IsNullLiteral(val) {
			return []string{note}, true
		}
		return []string{note, fmt.Sprintf("_ = %s", valExpr)}, true
	}
	lines := make([]string, 0, len(receivers))
	for _, r := range receivers {
		lines = append(lines, fmt.Sprintf("%s.%s = %s", r, fieldName, valExpr))
	}
	return lines, true
}

// lowerEventTrigger matches the IR shape produced by an SNGL test body
// line like `c.inc.click()` — a CallStmt the checker tagged with an
// Event name (its callee is a chain of SelectExprs ending in the event
// field). Lowers to `<receiver>.<id><Event>()`, which platform codegen
// (gtk4 today) surfaces as a method on *Model that fires the matching
// widget signal / event so the test exercises the real bridge. One copy of a
// node loops rendered, `c.cell[1][0].click()`, is its invoker's `At`
// variant, handed the copy's key first.
func lowerEventTrigger(call *ir.CallStmt, gc *GoIRContext) (string, bool) {
	c := call.Call
	tt, ok := codegen.EventTriggerTarget(c)
	if !ok {
		return "", false
	}
	methodName := tt.ID + ExportName(c.Event)
	// The event's own arguments, as the program would emit them: the invoker
	// takes what the widget would have reported, which is what the event's
	// parameters are.
	var args []string
	if key := tt.Key(); key != nil {
		methodName = codegen.InvokerAt(methodName)
		args = append(args, gc.EvalExpr(key))
	}
	for _, a := range c.Args {
		args = append(args, gc.EvalExpr(a.Value))
	}
	return fmt.Sprintf("%s.%s(%s)", tt.Recv, methodName, strings.Join(args, ", ")), true
}

// lowerTestSnapshot recognizes a `t.snapshot(name)` call and emits a
// `t.Snapshot(name)` invocation. The capitalized method matches the
// runtime exposed by *testing.T-style wrappers (testagent.T.Snapshot in
// agent mode; native mode uses a small shim — see platform code).
func lowerTestSnapshot(c *ir.Call, gc *GoIRContext) (string, bool) {
	if !ir.IsTestCall(c, ir.TestSnapshotID) {
		return "", false
	}
	// Args[0] is the t receiver; Args[1] is the snapshot name.
	if len(c.Args) != 2 {
		return "", false
	}
	nameExpr := gc.EvalExpr(c.Args[1].Value)
	return fmt.Sprintf("%s.Snapshot(%s)", testRecv(c, gc), nameExpr), true
}

// testRecv is the test a call of sngl:test's is made through: a test body's
// own `t`, or the parameter a helper it hands its Test to holds it in.
func testRecv(c *ir.Call, gc *GoIRContext) string {
	if gc.placedTests {
		return gc.EvalExpr(c.Args[0].Value)
	}
	return "t"
}

// lowerTestWait renders `t.wait(predicate, ms)`: the predicate asked until it
// holds or the timeout passes, with the test's goroutine sleeping between, so
// work a handler started off it -- a request -- lands meanwhile.
func lowerTestWait(c *ir.Call, gc *GoIRContext) (string, bool) {
	if !ir.IsTestCall(c, ir.TestWaitID) || len(c.Args) != 3 {
		return "", false
	}
	// A platform whose test runs on the thread its loop does says how to let
	// the loop run meanwhile.
	if out, imports, ok := codegen.EmitIntrinsicCall(gc.Ctx.Pkg, langGo, gc.Ctx.Platform, c, gc.EvalExpr); ok {
		for _, p := range imports {
			gc.RequireImport(p)
		}
		return out, true
	}
	gc.RequireImport("time")
	return fmt.Sprintf("for __snglWait, __snglEnd := %s, time.Now().Add(time.Duration(%s)*time.Millisecond); !__snglWait() && time.Now().Before(__snglEnd); { time.Sleep(5 * time.Millisecond) }",
		gc.EvalExpr(c.Args[1].Value), gc.EvalExpr(c.Args[2].Value)), true
}

func lowerTestAssert(call *ir.CallStmt, gc *GoIRContext) (string, bool) {
	c := call.Call
	if c == nil || c.Func.In(gc.Ctx.Pkg) == nil {
		return "", false
	}
	var method, name string
	switch {
	case ir.IsTestCall(c, ir.TestAssertID):
		method, name = "Errorf", "assert"
	case ir.IsTestCall(c, ir.TestMustID):
		method, name = "Fatalf", "must"
	default:
		return "", false
	}
	// Args[0] is the t receiver; assert expression is Args[1].
	if len(c.Args) != 2 {
		return "", false
	}
	format, args := name+" failed: ", ""
	for _, p := range assertmsg.Of(c.Args[1].Value, assertmsg.Written(call.AST)) {
		if p.Value == nil {
			format += strings.ReplaceAll(p.Text, "%", "%%")
			continue
		}
		verb := "%v"
		if p.Value.ExprType().Kind == ir.TypeString {
			verb = "%q"
		}
		format += verb
		args += ", " + gc.EvalExpr(p.Value)
	}
	return fmt.Sprintf("if !(%s) { %s.%s(%q%s) }", gc.EvalExpr(c.Args[1].Value), testRecv(c, gc), method, format, args), true
}

// testInstanceVar names the component a test drives. Deliberately not a name
// SNGL source can produce, so a local in the test body never collides.
const testInstanceVar = "__snglTestComponent"

// TestEmitMode selects how LowerTestFile wraps the per-test bodies.
type TestEmitMode int

const (
	// TestEmitNative produces *_test.go-style funcs taking *testing.T;
	// the resulting file is consumed by `go test`.
	TestEmitNative TestEmitMode = iota
	// TestEmitAgent produces test funcs taking *testagent.T plus an
	// init() that RegisterTests each one. The resulting file is
	// linked alongside main.go in the agent-mode binary.
	TestEmitAgent
)

// LowerTestFile produces the entire source of a generated test file.
// Both modes render a body through the same lowering — testagent.T mirrors
// *testing.T's API — so only the wrapper differs:
//
//   - Native: `package <pkg>` + import "testing" + funcs `func Test<X>(t *testing.T)`.
//   - Agent:  `package <pkg>` + import "duckfam.us/sngl/pkg/go/testagent" + funcs `func test<X>(t *testagent.T)` + an init() that RegisterTests them.
func LowerTestFile(pkg, platform string, irPkg *ir.Package, fns []*ir.Func, suffixes []string, methodFields map[string]bool, mode TestEmitMode) string {
	// Bodies first: what a test body calls decides what the file imports, and
	// the header cannot be written until that is known. A fixed import line
	// left `strings` and `utf8` undefined the moment a test asserted on
	// anything the string builtins lower through.
	var body strings.Builder
	needed := map[string]bool{}
	switch mode {
	case TestEmitNative:
		needed["testing"] = true
	case TestEmitAgent:
		needed["duckfam.us/sngl/pkg/go/testagent"] = true
	}

	for i, fn := range fns {
		suffix := suffixes[i]
		funcName, paramType := wrapperHeader(suffix, mode)
		fmt.Fprintf(&body, "func %s(t *%s) {\n", funcName, paramType)
		// Built whether or not the test names it, since a snapshot needs one.
		// One variable, not a named copy: bubbletea's Model is a value, and
		// package state read through the original missed the copy's clicks.
		instance := testInstanceVar
		if recv := codegen.TestComponentParam(fn); recv != "" {
			instance = recv
		}
		body.WriteString("\t" + instance + " := newTestComponent()\n")
		if mode == TestEmitAgent {
			body.WriteString("\tsetCurrentTestModel(" + instance + ")\n")
		}
		body.WriteString("\t_ = " + instance + "\n")
		// A test taking no component renders the program, which it needs
		// from the start; one taking a component mounts it where it first
		// needs it (passTestMount).
		if codegen.TestComponentParam(fn) == "" {
			body.WriteString("\t" + mountLine(instance, nil) + "\n")
		}
		block, fields := codegen.LowerRefNullTests(codegen.LowerInstanceReads(fn.Block, irPkg), methodFields)
		gc := testIRContext(irPkg, platform, fn, fields, instance)
		for _, s := range block {
			for _, line := range lowerTestStmt(s, gc) {
				fmt.Fprintf(&body, "\t%s\n", line)
			}
		}
		for _, imp := range gc.Imports() {
			needed[imp] = true
		}
		body.WriteString("}\n\n")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n\n", pkg)
	if len(needed) > 0 {
		paths := make([]string, 0, len(needed))
		for p := range needed {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		if len(paths) == 1 {
			fmt.Fprintf(&b, "import %q\n\n", paths[0])
		} else {
			b.WriteString("import (\n")
			for _, p := range paths {
				fmt.Fprintf(&b, "\t%q\n", p)
			}
			b.WriteString(")\n\n")
		}
	}
	b.WriteString(body.String())

	if mode == TestEmitAgent {
		b.WriteString("func init() {\n")
		for i := range fns {
			suffix := suffixes[i]
			fmt.Fprintf(&b, "\ttestagent.RegisterTest(%q, test%s)\n", suffix, suffix)
		}
		b.WriteString("}\n")
	}

	return b.String()
}

// mountLine mounts the test's instance, its initializers leaving what preset
// names as the test set it.
func mountLine(instance string, preset []string) string {
	set := "nil"
	if len(preset) > 0 {
		parts := make([]string, len(preset))
		for i, p := range preset {
			parts[i] = strconv.Quote(p) + ": true"
		}
		set = "map[string]bool{" + strings.Join(parts, ", ") + "}"
	}
	return instance + " = mountTestComponent(" + instance + ", " + set + ")"
}

func wrapperHeader(suffix string, mode TestEmitMode) (funcName, paramType string) {
	switch mode {
	case TestEmitNative:
		return "Test" + suffix, "testing.T"
	case TestEmitAgent:
		return "test" + suffix, "testagent.T"
	}
	return "Test" + suffix, "testing.T"
}

// A test body's sngl:test calls are answered here, where the body is lowered,
// rather than by an emitter.
func init() {
	codegen.DeclareLangImplements(langGo, ir.TestAssertID, ir.TestMustID, ir.TestSnapshotID, ir.TestSetContextID)
}
