package javascript

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	snglI18n "duckfam.us/sngl/codegen/i18n"
	"duckfam.us/sngl/codegen/irwalk"
	jsscheme "duckfam.us/sngl/codegen/scheme/js"
	"duckfam.us/sngl/ir"
)

// JsIRContext translates IR expressions and statements into JavaScript code.
type JsIRContext struct {
	Ctx      *codegen.ExprCtx
	EventVar string
	// EventParam is the handler parameter EventVar stands for; see
	// codegen.ExprCtx.
	EventParam ir.Symbol

	// EmitPositionMarkers prepends inline `/*@SNGL:file:line@*/` markers at
	// statement boundaries, which renderJSSourceMap later scans and strips.
	EmitPositionMarkers bool
}

func NewIRContext(ctx *codegen.ExprCtx) *JsIRContext {
	jc := &JsIRContext{Ctx: ctx}
	if ctx != nil {
		jc.EmitPositionMarkers = ctx.Maps
	}
	return jc
}

func (jc *JsIRContext) EvalExpr(e ir.Expr) string { return irwalk.EvalExpr(jc, e) }

func (jc *JsIRContext) EvalStmt(s ir.Stmt) []string { return irwalk.EvalStmt(jc, s) }

// stateRecv is the object state vars are fields of: the page's `state`, or
// the instance a test module was handed, which cannot see the page's closure.
func (jc *JsIRContext) stateRecv() string {
	if jc.Ctx != nil && jc.Ctx.StateReceiver != "" {
		return jc.Ctx.StateReceiver
	}
	return "state"
}

func (jc *JsIRContext) NilExpr() string              { return "null" }
func (jc *JsIRContext) Literal(n *ir.Literal) string { return jc.evalLiteral(n) }
func (jc *JsIRContext) Ident(n *ir.Ident) string     { return jc.evalIdent(n) }

func (jc *JsIRContext) Binary(n *ir.Binary, left, right string) string {
	if out, ok := jc.multiBaseUnitBinary(n, left, right); ok {
		return out
	}
	if out, ok := colorEqualJS(jc.Ctx.Pkg, n, left, right); ok {
		return out
	}
	if out, ok := enumEqualJS(jc.Ctx.Pkg, n, left, right); ok {
		return out
	}
	if ir.IsUnitRatio(n) {
		number := func(e ir.Expr, v string) string {
			if jsIsBigInt(ir.NumberType(jc.Ctx.Pkg, e.ExprType())) {
				return "Number(" + v + ")"
			}
			return v
		}
		return "(" + number(n.Left, left) + " / " + number(n.Right, right) + ")"
	}
	if ud, scalar, unitLeft := scaledSingleBaseJS(jc.Ctx.Pkg, n); ud != nil {
		b := ud.Bases()[0]
		if unitLeft {
			right = scalarJS(b, scalar, right)
		} else {
			left = scalarJS(b, scalar, left)
		}
		if b.CountType().IsSized() {
			return jc.Binary(b.Counted(n), left, right)
		}
		return scaleBaseJS(b, n.Op, left, right)
	}
	if t := ir.UnitDeclOf(jc.Ctx.Pkg, n.Type).CountType(); t != nil && t.IsSized() {
		return jsWrapArith("("+left+" "+binaryOpStr(n.Op)+" "+right+")", t)
	}
	if n.Op == ast.BinDiv && isIntIR(n.Left) && isIntIR(n.Right) {
		// BigInt division truncates toward zero natively; Number division needs
		// an explicit Math.trunc to match integer semantics.
		if jsIsBigInt(n.Type) {
			return jsWrapArith("("+left+" / "+right+")", n.Type)
		}
		return jsWrapArith("Math.trunc("+left+" / "+right+")", n.Type)
	}
	// A product of 32-bit ints is past what a double holds exactly.
	if n.Op == ast.BinMul && n.Type != nil && n.Type.Kind == ir.TypeInt && n.Type.Bits == 32 {
		return jsWrapInt("Math.imul("+left+", "+right+")", n.Type)
	}
	return jsWrapArith("("+left+" "+binaryOpStr(n.Op)+" "+right+")", n.Type)
}
func (jc *JsIRContext) Unary(n *ir.Unary, operand string) string {
	if n.Op == ast.UnaryNot {
		return "!" + operand
	}
	if n.Type != nil && n.Type.IsSized() {
		return jsWrapArith("(-"+operand+")", n.Type)
	}
	return "-" + operand
}
func (jc *JsIRContext) Ternary(_ *ir.Ternary, cond, then_, else_ string) string {
	return "(" + cond + " ? " + then_ + " : " + else_ + ")"
}
func (jc *JsIRContext) Select(n *ir.Select, operand string) string {
	// A MethodFields field is a zero-arg method, so `c.greeting` must invoke
	// it rather than compare the function object. Only of the instance: a
	// struct's field named like one of its methods -- `stage.forms` in a page
	// declaring `func forms()` -- is the field.
	if jc.Ctx != nil && jc.Ctx.MethodFields != nil && jc.Ctx.MethodFields[n.Field] && isInstance(n.Operand) {
		return operand + "." + n.Field + "()"
	}
	if n.Field == "length" {
		if t := n.Operand.ExprType(); t != nil && t.Kind == ir.TypeMap {
			return operand + ".size"
		}
	}
	if ir.PayloadEnum(jc.Ctx.Pkg, n.Operand.ExprType()) != nil {
		return enumSelectJS(n.Field, operand)
	}
	return operand + "." + jc.fieldKey(n)
}

// fieldKey is the property a Select reaches, for reads and for assignment
// targets alike: a write spelled the SNGL way would not fail, it would create
// a second, lowercase property alongside the one the module declared.
func (jc *JsIRContext) fieldKey(n *ir.Select) string {
	if t := n.Operand.ExprType(); t != nil && t.Kind == ir.TypeStruct {
		sd, _ := t.Decl.In(jc.Ctx.Pkg).(*ir.StructDef)
		return jsFieldKey(sd, n.Field)
	}
	return n.Field
}
func (jc *JsIRContext) Index(n *ir.Index, operand, idx string) string {
	if t := n.Operand.ExprType(); t != nil && t.Kind == ir.TypeMap {
		return jc.mapEntry(t, operand, idx)
	}
	return operand + "[" + idx + "]"
}

// Map's own get answers undefined for a missing key.
func (jc *JsIRContext) mapEntry(t *ir.Type, m, key string) string {
	return "(" + m + ".get(" + key + ") ?? " + jc.mapZero(t) + ")"
}

func (jc *JsIRContext) mapZero(t *ir.Type) string {
	if len(t.Elems) == 2 {
		if z := ir.ZeroExpr(t.Elems[1]); z != nil {
			if _, fn := z.(*ir.Lambda); fn {
				return "(" + jc.EvalExpr(z) + ")"
			}
			return jc.EvalExpr(z)
		}
	}
	return "null"
}
func (jc *JsIRContext) ListLit(_ *ir.ListLit, elems []string) string {
	return "[" + strings.Join(elems, ", ") + "]"
}
func (jc *JsIRContext) MapLit(n *ir.MapLitIR, keys, vals []string) string {
	if isPluralKeyMapType(jc.Ctx.Pkg, n.Type) {
		var b strings.Builder
		b.WriteString("{")
		for i := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString("[")
			b.WriteString(keys[i])
			b.WriteString("]: ")
			b.WriteString(vals[i])
		}
		b.WriteString("}")
		return b.String()
	}
	var b strings.Builder
	b.WriteString("new Map([")
	for i := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("[")
		b.WriteString(keys[i])
		b.WriteString(", ")
		b.WriteString(vals[i])
		b.WriteString("]")
	}
	b.WriteString("])")
	return b.String()
}
func (jc *JsIRContext) StructLit(n *ir.StructLit, fieldStrs []string) string {
	if member, _, ok := ir.EnumLitMember(n); ok {
		return enumLitJS(member, fieldStrs[0])
	}
	parts := make([]string, len(n.Fields))
	for i, f := range n.Fields {
		if f.Spread {
			panic("javascript: struct spread must be lowered by flatten_struct_spread")
		}
		parts[i] = jsFieldKey(n.Def.In(jc.Ctx.Pkg), f.Name) + ": " + fieldStrs[i]
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// jsFieldKey is the property name a field is written under in JavaScript. For
// a struct read out of a JavaScript module that is the name the module
// declared, since the importer lowered its leading capital to reach the SNGL
// field name.
//
// Only that scheme's declarations: a go: struct's native names are Go's, and
// nothing in a generated page reads them.
func jsFieldKey(sd *ir.StructDef, name string) string {
	if sd == nil || !jsscheme.DeclaredHere(sd.Foreign) {
		return name
	}
	for _, f := range sd.Fields {
		if f.Name == name && f.Foreign.Name != "" {
			return f.Foreign.Name
		}
	}
	return name
}
func (jc *JsIRContext) Spread(_ *ir.Spread, operand string) string { return "..." + operand }

func (jc *JsIRContext) Call(n *ir.Call) string             { return jc.evalCall(n) }
func (jc *JsIRContext) Conversion(n *ir.Conversion) string { return jc.evalConversion(n) }
func (jc *JsIRContext) Lambda(n *ir.Lambda) string         { return jc.evalLambda(n) }

func (jc *JsIRContext) AssignText(n *ir.Assign, target, value string) string {
	// A map entry is written through the Map API, not by index. JS is the one
	// target where the two differ: Go and Kotlin both spell an entry write
	// `m[k] = v`, and rendering that here set a *property* on the Map object
	// while the entry -- and `.size` -- stayed exactly as they were. Reads
	// were already right, which is what made it quiet: `m["a"] = 1` followed
	// by `m.get("a")` returned the default.
	if idx, ok := n.Target.(*ir.Index); ok && isMapExpr(idx.Operand) {
		recv := irwalk.EvalMutTarget(jc, idx.Operand)
		key := jc.EvalExpr(idx.Idx)
		if n.Op == ast.AssignSet {
			return recv + ".set(" + key + ", " + value + ")"
		}
		// A compound write reads the entry, applies the operator, and sets it
		// back. The read needs a default, which for a map SNGL types as the
		// value type's zero.
		return recv + ".set(" + key + ", " + jc.compound(n, jc.mapEntry(idx.Operand.ExprType(), recv, key), value) + ")"
	}
	if n.Op != ast.AssignSet && narrowsCompound(n) {
		return target + " = " + jc.compound(n, target, value)
	}
	return target + " " + n.Op.String() + " " + value
}

// narrowsCompound reports whether JavaScript's own `op=` would leave n's
// target outside its type: a sized number's width, an int's truncation.
func narrowsCompound(n *ir.Assign) bool {
	t := n.Target.ExprType()
	switch {
	case t == nil:
		return false
	case t.Kind == ir.TypeInt:
		return t.Bits != 0 || n.Op == ast.AssignDiv
	case t.Kind == ir.TypeFloat:
		return t.Bits == 32
	}
	return false
}

// compound is the value `cur op= value` assigns, as the binary expression it
// stands for, so an integer target wraps and divides as its type does: a bare
// `x += 100` left an int8 at 200.
func (jc *JsIRContext) compound(n *ir.Assign, cur, value string) string {
	bin := &ir.Binary{Type: n.Target.ExprType(), Op: n.Op.Binary(), Left: n.Target, Right: n.Value}
	return jc.Binary(bin, cur, value)
}

// isMapExpr reports whether e is typed as a map.
func isMapExpr(e ir.Expr) bool {
	if e == nil {
		return false
	}
	t := e.ExprType()
	return t != nil && t.Kind == ir.TypeMap
}
func (jc *JsIRContext) ToggleText(_ *ir.Toggle, target string) string {
	return target + " = !" + target
}
func (jc *JsIRContext) CallStmtLines(n *ir.CallStmt) []string {
	if n.Call != nil && n.Call.ErrorMode != ir.ErrorNone {
		if lines := jc.evalErrorAwareCall(n.Call); lines != nil {
			return lines
		}
		if lines := jc.catchAtCall(n.Call); lines != nil {
			return lines
		}
		if lines := jc.raiseFailure(n.Call); lines != nil {
			return lines
		}
	}
	if n.Call != nil && (ir.IsTestCall(n.Call, ir.TestAssertID) || ir.IsTestCall(n.Call, ir.TestMustID)) {
		if line, ok := lowerTestAssert(jc.Ctx.Pkg, n, jc.EvalExpr(n.Call.Args[0].Value), jc); ok {
			return []string{line}
		}
	}
	line := jc.EvalExpr(n.Call)
	if strings.HasPrefix(line, "(") || strings.HasPrefix(line, "[") {
		// A line opening with either continues the one before it where that
		// one ends in no semicolon.
		line = ";" + line
	}
	return []string{line}
}

// raiseFailure turns a bubbling `fails` native's exception into a raise, so the
// catch block around it takes it for one.
func (jc *JsIRContext) raiseFailure(call *ir.Call) []string {
	if call.ErrorMode != ir.ErrorBubble || call.Func.In(jc.Ctx.Pkg) == nil || !call.Func.In(jc.Ctx.Pkg).HasErrorReturn {
		return nil
	}
	return []string{
		"try {",
		"\t" + jc.EvalExpr(call),
		"} catch (__err) {",
		"\tif (__err?.kind !== undefined) throw __err;",
		"\tthrow Object.assign(new Error(__err?.message ?? String(__err)), {kind: \"\"});",
		"}",
	}
}

// catchAtCall emits a call to a fallible function under a try whose catch is
// the handler this site resolved to. A raise is an Error carrying a `kind`;
// anything else thrown is rethrown, as Go re-panics what is not an
// ErrorEvent -- except from a `fails` native called here, whose failure is an
// ordinary exception.
func (jc *JsIRContext) catchAtCall(call *ir.Call) []string {
	handler := ir.CatchingHandler(call)
	if handler == nil {
		return nil
	}
	lines := []string{
		"try {",
		"\t" + jc.EvalExpr(call),
		"} catch (__err) {",
	}
	if call.Func.In(jc.Ctx.Pkg) == nil || !call.Func.In(jc.Ctx.Pkg).HasErrorReturn {
		lines = append(lines, "\tif (__err?.kind === undefined) throw __err;")
	}
	if len(handler.Params) > 0 {
		lines = append(lines, fmt.Sprintf("\tlet %s = {message: __err?.message ?? String(__err), kind: __err?.kind ?? \"\"}", handler.Params[0].Name))
	}
	lines = append(lines, jc.handlerBody(handler)...)
	return append(lines, "}")
}

// handlerBody renders an inlined @error body one indent in. A `return` there
// ends the handler, not the function it was inlined into, so a body holding
// one runs as a function of its own.
func (jc *JsIRContext) handlerBody(handler *ir.Func) []string {
	var body []string
	for _, stmt := range handler.Block {
		body = append(body, jc.EvalStmt(stmt)...)
	}
	if ir.BlockReturns(handler.Block) {
		open, closeLine := "(() => {", "})()"
		if ir.BlockHasAsyncCall(handler.Block) {
			open, closeLine = "await (async () => {", "})()"
		}
		wrapped := []string{open}
		for _, l := range body {
			wrapped = append(wrapped, "\t"+l)
		}
		body = append(wrapped, closeLine)
	}
	out := make([]string, len(body))
	for i, l := range body {
		out[i] = "\t" + l
	}
	return out
}
func (jc *JsIRContext) EmitText(event string, argStrs []string) string {
	return "emit(" + fmt.Sprintf("%q", event) + ", " + strings.Join(argStrs, ", ") + ")"
}
func (jc *JsIRContext) LocalVarText(n *ir.LocalVar, initStr string) string {
	if n.Init != nil {
		return "let " + n.Name + " = " + initStr
	}
	return "let " + n.Name
}

func (jc *JsIRContext) ReturnText(n *ir.Return, valueStr string) string {
	if n.Value != nil {
		return "return " + valueStr
	}
	return "return"
}

func (jc *JsIRContext) ForHead(n *ir.For, iter string) string {
	if n.Label != "" {
		return n.Label + ": " + jc.forHead(n, iter)
	}
	return jc.forHead(n, iter)
}

// BreakText names the loop a labeled break leaves: JavaScript's switch takes
// a bare break as its own.
func (jc *JsIRContext) BreakText(n *ir.Break) string {
	if n.Label != "" {
		return "break " + n.Label
	}
	return "break"
}

func (jc *JsIRContext) forHead(n *ir.For, iter string) string {
	// A loop that declared no variable still binds one here: JS has no
	// discard in a binding position, and an unused const is not an error.
	key, valueVar := n.Key, n.Value
	if key == "" {
		key, valueVar = "__x", "__v"
	}
	switch n.IterKind {
	case ir.IterForever:
		// `while` rather than `for (;;)`: the two are the same loop, and this
		// one reads as the condition loop below with the condition left out.
		return "while (true) {"
	case ir.IterCondition:
		return "while (" + iter + ") {"
	case ir.IterCounted:
		c := n.Counted
		start, end := jc.EvalExpr(c.Start), jc.EvalExpr(c.End)
		cmp, step := "<", fmt.Sprintf(" += %d", c.Step)
		switch {
		case c.Step == 1:
			step = "++"
		case c.Step < 0:
			cmp, step = ">", fmt.Sprintf(" -= %d", -c.Step)
		}
		if n.Value != "" {
			// Two variables: Key is the ordinal, Value the number, and both
			// are counters.
			return fmt.Sprintf("for (let %s = 0, %s = %s, __end = %s; %s %s __end; %s++, %s%s) {",
				n.Key, n.Value, start, end, n.Value, cmp, n.Key, n.Value, step)
		}
		// __end is bound in the init clause: the condition reads it every
		// iteration, and SNGL evaluates the iterable once.
		return fmt.Sprintf("for (let %s = %s, __end = %s; %s %s __end; %s%s) {",
			key, start, end, key, cmp, key, step)
	case ir.IterMapEntries:
		if valueVar == "" {
			valueVar = "_"
		}
		return fmt.Sprintf("for (const [%s, %s] of %s.entries()) {", key, valueVar, iter)
	case ir.IterIndexed:
		return fmt.Sprintf("for (const [%s, %s] of %s.entries()) {", key, valueVar, iter)
	default:
		return fmt.Sprintf("for (const %s of %s) {", key, iter)
	}
}
func (jc *JsIRContext) IfHead(_ *ir.If, cond string) string { return "if (" + cond + ") {" }
func (jc *JsIRContext) ElseHead() string                    { return "} else {" }
func (jc *JsIRContext) BlockEnd() string                    { return "}" }
func (jc *JsIRContext) Indent() string                      { return "\t" }

func (jc *JsIRContext) MutTargetIdent(n *ir.Ident) string {
	if host, ok := jc.hostValueIdent(n); ok {
		return host
	}
	// A synthesized ref is a plain module-scoped local, not a state field, as
	// evalIdent's read path also treats it. Emitting `state.__slotN = []` never
	// clears the real accumulator, and the slot's removeChild loop then throws
	// on the second update.
	if n.Synthesized {
		return n.Name
	}
	if field, ok := jc.shadowedState(n); ok {
		return field
	}
	_, kind := jc.Ctx.Resolve(n.Name)
	if kind == codegen.NameStateVar {
		return jc.stateRecv() + "." + n.Name
	}
	if kind == codegen.NameLocal {
		return jc.Ctx.RenamedName(n.Name)
	}
	return n.Name
}

// shadowedState is the state field n names where a local of the function
// spelled the same hides it by name (codegen.ExprCtx.ShadowedStateVar), for a
// read and a write alike -- except in an html instance factory, whose
// component's vars are the factory's own closure locals.
func (jc *JsIRContext) shadowedState(n *ir.Ident) (string, bool) {
	if jc.Ctx.ClosureMethods {
		return "", false
	}
	if _, ok := jc.Ctx.ShadowedStateVar(n.Sym.In(jc.Ctx.Pkg)); !ok {
		return "", false
	}
	return jc.stateRecv() + "." + n.Name, true
}

// A missing key gets its entry first, so a write into it is kept.
func (jc *JsIRContext) MutTargetIndex(n *ir.Index, operand, idx string) string {
	if t := n.Operand.ExprType(); t != nil && t.Kind == ir.TypeMap {
		return "(" + operand + ".get(" + idx + ") ?? " + operand + ".set(" + idx + ", " + jc.mapZero(t) + ").get(" + idx + "))"
	}
	return operand + "[" + idx + "]"
}

func (jc *JsIRContext) writtenReceiver(e ir.Expr) string {
	for at := e; ; {
		switch n := at.(type) {
		case *ir.Select:
			at = n.Operand
			continue
		case *ir.Index:
			if isMapExpr(n.Operand) {
				return irwalk.EvalMutTarget(jc, e)
			}
			at = n.Operand
			continue
		}
		return jc.EvalExpr(e)
	}
}

func (jc *JsIRContext) MutTargetField(n *ir.Select) string { return jc.fieldKey(n) }

func (jc *JsIRContext) StmtPrefix(s ir.Stmt) []string {
	if !jc.EmitPositionMarkers {
		return nil
	}
	pos := ir.StmtPos(s)
	if !pos.IsValid() || pos.File == "" {
		return nil
	}
	return []string{fmt.Sprintf("/*@SNGL:%s:%d@*/", pos.File, pos.Line)}
}

func (jc *JsIRContext) Scoped(name string) irwalk.Renderer { return jc.WithLocal(name) }

// evalErrorAwareCall emits JS statements for a fallible call whose error
// handler effect analysis resolved. Only error.raise is recognized; anything
// else returns nil and falls back to the normal call path.
func (jc *JsIRContext) evalErrorAwareCall(call *ir.Call) []string {
	if call == nil || call.Func.In(jc.Ctx.Pkg) == nil {
		return nil
	}
	if !ir.IsErrorRaiseFunc(call.Func.In(jc.Ctx.Pkg)) {
		return nil
	}
	msg := `""`
	kind := `""`
	if len(call.Args) >= 1 {
		msg = jc.EvalExpr(call.Args[0].Value)
	}
	if len(call.Args) >= 2 {
		kind = jc.EvalExpr(call.Args[1].Value)
	}
	evt := fmt.Sprintf("{message: %s, kind: %s}", msg, kind)

	throw := "throw Object.assign(new Error(" + msg + "), {kind: " + kind + "})"
	switch call.ErrorMode {
	case ir.ErrorPropagateNative, ir.ErrorBubble:
		return []string{throw}
	case ir.ErrorInvokeAndTerminate:
		if call.ResolvedHandler == nil {
			return []string{throw}
		}
		return jc.emitHandlerInvoke(evt, call.ResolvedHandler)
	case ir.ErrorPerCall:
		if call.ErrorHandler == nil {
			return []string{"void " + evt}
		}
		return jc.emitHandlerInvoke(evt, call.ErrorHandler)
	}
	return nil
}

// Finally renders a finally block as try/finally.
func (jc *JsIRContext) Finally(_ *ir.If, body, finally []string) []string {
	lines := []string{"try {"}
	lines = append(lines, irwalk.IndentLines("\t", body)...)
	lines = append(lines, "} finally {")
	lines = append(lines, irwalk.IndentLines("\t", finally)...)
	return append(lines, "}")
}

// Catch renders a catch block as try/catch. Only a raise is caught, which is
// what carries a `kind`: a host exception is a bug in the program or the
// runtime, not an error the program raised.
func (jc *JsIRContext) Catch(n *ir.If, body []string) []string {
	h := n.Catch
	lines := []string{"try {"}
	for _, l := range body {
		lines = append(lines, "\t"+l)
	}
	lines = append(lines,
		"} catch (__e) {",
		"\tif (__e?.kind === undefined) throw __e;",
	)
	if h != nil && len(h.Params) > 0 {
		p := h.Params[0].Name
		lines = append(lines, fmt.Sprintf("\tlet %s = {message: __e.message, kind: __e.kind}", p), "\tvoid "+p)
	}
	if h != nil {
		lines = append(lines, jc.handlerBody(h)...)
	}
	return append(lines, "}")
}

// emitHandlerInvoke inlines the handler body in a JS block scope, for a raise
// no catch block covers; see the Go translator's.
func (jc *JsIRContext) emitHandlerInvoke(evt string, handler *ir.Func) []string {
	paramName := "e"
	if handler != nil && len(handler.Params) > 0 {
		paramName = handler.Params[0].Name
	}
	lines := []string{
		"{",
		fmt.Sprintf("\tlet %s = %s", paramName, evt),
		fmt.Sprintf("\tvoid %s", paramName),
	}
	lines = append(lines, jc.handlerBody(handler)...)
	lines = append(lines, "}")
	return lines
}

// evalLiteral defers to the package-level translateIRLiteral so the IRContext
// and lang-translator paths stay identical.
func (jc *JsIRContext) evalLiteral(n *ir.Literal) string {
	return translateIRLiteral(jc.Ctx.Pkg, n)
}

func (jc *JsIRContext) evalIdent(n *ir.Ident) string {
	if s := snglI18n.PluralKeyConstString(n); s != "" {
		return s
	}
	// A member of a bundled native module, named through its import:
	// registered so the platform emits the `import * as` prelude. Any other
	// package's declarations are emitted into this module, where the import
	// names nothing.
	if n.Qualifier != nil {
		if jsAlias, importPath := nativeBundledNamespaceAliasCtx(jc.Ctx, n.Qualifier.Name); jsAlias != "" {
			jc.registerNativeImport(importPath, n.Name)
			return jsAlias + "." + n.Name
		}
	}
	if n.Member != "" {
		if ir.PayloadEnum(jc.Ctx.Pkg, n.Type) != nil {
			return enumLitJS(n.Member, "")
		}
		if src, ok := nativeEnumMemberJS(jc.Ctx.Pkg, n.Type, n.Member); ok {
			return src
		}
		return fmt.Sprintf("%q", n.Member)
	}
	// A synthesized ref is a bare identifier: JS has no Model receiver. Unless
	// the scope it is being emitted into renamed it -- html promotes the vars
	// of a component whose body it renders in place onto `state`, and a
	// synthesized one is promoted with the rest, so a context provider inside
	// an imported component declared `state.__ctx_depth_1` and read a bare
	// `__ctx_depth` that nothing bound.
	if v, ok := n.Sym.In(jc.Ctx.Pkg).(*ir.Var); ok && v.NodeHandle && jc.Ctx.NodeVar != nil {
		if el, ok := jc.Ctx.NodeVar(n); ok {
			return el
		}
	}
	if n.Synthesized {
		return jc.Ctx.RenamedName(n.Name)
	}
	// IsElementRef deliberately does NOT become a querySelector here: in the
	// htmlTranslator pipeline those idents are bound to local JS vars and must
	// stay bare, and the IR does not reliably mark them Synthesized, so a
	// blanket branch wraps them in a querySelector against a not-yet-attached
	// node.
	//
	// passNoImplicitRecv's synthesized receiver renders as `state`.
	if _, ok := n.Sym.In(jc.Ctx.Pkg).(*ir.Component); ok {
		return "state"
	}
	if host, ok := jc.hostValueIdent(n); ok {
		return host
	}
	if fn, ok := n.Sym.In(jc.Ctx.Pkg).(*ir.Func); ok && fn.Foreign.Name != "" && jc.Ctx.Helpers != nil {
		jc.Ctx.Helpers["native:"+fn.Foreign.Name] = true
	}
	name := n.Name
	if jc.EventVar != "" && jc.EventParam != nil && n.Sym.In(jc.Ctx.Pkg) == jc.EventParam {
		return jc.EventVar
	}
	if field, ok := jc.shadowedState(n); ok {
		return field
	}
	if method, ok := jc.boundMethod(n); ok {
		return method
	}
	sym, kind := jc.Ctx.Resolve(name)
	switch kind {
	case codegen.NameLocal:
		return jc.Ctx.RenamedName(name)
	case codegen.NameComputed:
		if t := n.ExprType(); t != nil && t.Kind == ir.TypeFunc {
			return name
		}
		return name + "()"
	case codegen.NameStateVar:
		return jc.stateRecv() + "." + name
	case codegen.NameConst:
		// A component-scoped const is a per-instance state field, since it may
		// need runtime construction; a package-level const stays a bare
		// top-level var.
		if jc.Ctx.Component != nil {
			for _, v := range jc.Ctx.Component.Vars {
				if v == sym {
					return "state." + name
				}
			}
		}
		return name
	default:
		return name
	}
}

// boundMethod is an arrow because the function takes the instance's state first.
func (jc *JsIRContext) boundMethod(n *ir.Ident) (string, bool) {
	fn, ok := n.Sym.In(jc.Ctx.Pkg).(*ir.Func)
	if !ok || !fn.OnComponent() || n.Type == nil || n.Type.Kind != ir.TypeFunc {
		return "", false
	}
	if jc.Ctx.ClosureMethods && jc.Ctx.Component != nil && slices.Contains(jc.Ctx.Component.Funcs, fn) {
		return "", false
	}
	if _, ok := codegen.OwnerMethod(jc.Ctx.Pkg, fn.RecvName(), fn.Name); !ok {
		return "", false
	}
	var params []string
	for _, p := range fn.Params {
		if !p.Receiver {
			params = append(params, p.Name)
		}
	}
	args := append([]string{"state"}, params...)
	return "((" + strings.Join(params, ", ") + ") => " + fn.RecvName() + "_" + fn.Name + "(" + strings.Join(args, ", ") + "))", true
}

// nativeEnumMemberJS returns the JavaScript a member of t erases to in the
// module that declared it, for an enum a scheme importer built.
//
// A SNGL enum member is its own name in generated JS; a TypeScript member is
// the value its declaration gives it, and that value is what the module's own
// code compares against. Which of the two applies is the scheme's answer, read
// off Origin the way jsFieldKey reads it for a field.
func nativeEnumMemberJS(pkg *ir.Package, t *ir.Type, member string) (string, bool) {
	if t == nil || t.Kind != ir.TypeEnum {
		return "", false
	}
	ed, _ := t.Decl.In(pkg).(*ir.EnumDef)
	if ed == nil || !jsscheme.DeclaredHere(ed.Foreign) {
		return "", false
	}
	for _, m := range ed.Members {
		if m.Name != member {
			continue
		}
		lit, _ := m.Value.(*ir.Literal)
		if lit == nil || lit.Value == "" || lit.Type == nil {
			return "", false
		}
		if lit.Type.Kind == ir.TypeString {
			return fmt.Sprintf("%q", lit.Value), true
		}
		if _, err := strconv.ParseFloat(lit.Value, 64); err != nil {
			return "", false
		}
		return lit.Value, true
	}
	return "", false
}

func (jc *JsIRContext) evalCall(n *ir.Call) string {
	if out, ok := jc.computeCall(n); ok {
		return out
	}
	// Intrinsic dispatch by ID — never by method name — and uniformly whether
	// the call reached codegen as a type-method call or was inlined to a direct
	// intrinsic call. Must precede every other branch so e.g. an inlined
	// `stdlib.StrUpper(s)` is emitted as `s.toUpperCase()`, not a bare call.
	// A codec call reads the type it reads or writes, which is the call's,
	// and names the page's runtime.
	if out, ok := jc.codecCall(n); ok {
		return out
	}
	if out, ok := jc.lifetimeCall(n); ok {
		return out
	}
	operand := jc.EvalExpr
	if fn := n.Func.In(jc.Ctx.Pkg); fn != nil && fn.MutatesReceiver {
		recv := n.Receiver
		if recv == nil && len(n.Args) > 0 {
			recv = n.Args[0].Value
		}
		operand = func(e ir.Expr) string {
			if e == recv {
				return jc.writtenReceiver(e)
			}
			return jc.EvalExpr(e)
		}
	}
	if out, _, ok := codegen.EmitIntrinsicCall(jc.Ctx.Pkg, langJS, jc.Ctx.Platform, n, operand); ok {
		// The style intrinsic's expansion names a page helper. Recorded here
		// because the expansion is a package-level registration with no access
		// to the per-build Emission, and this is the one place that knows the
		// call was emitted: html used to write the helper beside every canvas
		// whether anything called it, which left it dead the moment a shape
		// drew from an override instead.
		return out
	}
	// Native scheme-import call (e.g. js:): emit through the bundler
	// alias when the module is in BundledNativePkgs, recording the
	// module → name binding for top-level `import * as` emission. Only for a
	// declaration JavaScript has: a #[foreign] mark naming another language
	// would otherwise rewrite the call to a name nothing here declares.
	if n.Func.In(jc.Ctx.Pkg) != nil && jsscheme.CallsHere(n.Func.In(jc.Ctx.Pkg).Foreign) {
		return jc.evalNativeCall(n)
	}
	if out, ok := jc.evalCreateComponent(n); ok {
		return out
	}
	if n.Qualifier != nil && n.Func.In(jc.Ctx.Pkg) != nil {
		if out, ok := jc.evalQualifiedCall(n); ok {
			return out
		}
	}
	// A member nothing declares -- an import that resolved to no package --
	// is named as the call site wrote it.
	if n.Qualifier != nil && n.Func.In(jc.Ctx.Pkg) == nil {
		return n.QualifiedName() + "(" + strings.Join(jc.evalCallArgs(n.Args), ", ") + ")"
	}
	if n.Receiver != nil {
		return jc.evalNamespaceCall(n)
	}
	if n.Func.In(jc.Ctx.Pkg) != nil && n.Func.In(jc.Ctx.Pkg).IsMethod() {
		return jc.evalTypeMethodCall(n)
	}
	if n.Func.In(jc.Ctx.Pkg) != nil {
		fname := n.Func.In(jc.Ctx.Pkg).Name
		args := jc.evalCallArgs(n.Args)
		codegen.RequireIntrinsicFallback(jc.Ctx.Pkg, langJS, n)
		call := fname + "(" + strings.Join(args, ", ") + ")"
		if n.Func.In(jc.Ctx.Pkg).IsAsync {
			call = "await " + call
		}
		return call
	}
	// Funcvar invocation: Func is nil, Callee holds the funcvar expression.
	// Prepend `await` when the slot's points-to color is Async; without a
	// color entry fall back to "any async candidate ⇒ await".
	if n.Callee != nil {
		return jc.evalFuncvarCall(n)
	}
	// Codegen-only fallback: neither Func nor Callee resolved. Emit a
	// valid no-op expression so the surrounding statement parses.
	return "void 0 /* unresolved call */"
}

func (jc *JsIRContext) evalNativeCall(n *ir.Call) string {
	mod := n.Func.In(jc.Ctx.Pkg).Foreign.Path
	name := n.Func.In(jc.Ctx.Pkg).Foreign.Name
	if name == "" {
		name = n.Func.In(jc.Ctx.Pkg).Name
	}
	// A #[js.native] naming a module is imported from it, as a js: import is;
	// called bare, its identifier named a global nothing declares. A plain
	// #[foreign] is Marked: the program emits the declaration itself, and the
	// module is only what it corresponds to.
	fn := n.Func.In(jc.Ctx.Pkg)
	bundled := isBundledNativePkg(jc.Ctx.Pkg, mod) || (mod != "" && fn.Foreign.Scheme == langJS && !fn.Foreign.Marked)
	if bundled {
		jc.registerNativeImport(mod, name)
	}
	// A platform may have to emit something alongside a native it declared:
	// html's canvas image shim is a function on the page rather than a host
	// API, and only a call reaching it says the page needs it. The name is
	// recorded so the platform can ask; nothing here knows which names matter.
	if jc.Ctx != nil && jc.Ctx.Helpers != nil {
		jc.Ctx.Helpers["native:"+name] = true
	}
	args := jc.evalCallArgs(n.Args)
	var call string
	switch {
	// `method` says the identifier is a method of its first argument, which is
	// the only shape a DOM API has: `ctx.arc(x, y, r)`, never `arc(ctx, …)`.
	case n.Func.In(jc.Ctx.Pkg).NativeMethod && len(args) > 0:
		call = args[0] + "." + jsMethodTail(name) + "(" + strings.Join(args[1:], ", ") + ")"
	case bundled:
		call = codegen.NativeAlias(mod) + "." + name + "(" + strings.Join(args, ", ") + ")"
	default:
		call = name + "(" + strings.Join(args, ", ") + ")"
	}
	if n.Func.In(jc.Ctx.Pkg).IsAsync {
		call = "await " + call
	}
	return call
}

// jsMethodTail is the last segment of a dotted native name: the method to
// invoke on the receiver, with any type or namespace prefix dropped because
// the receiver supplies it.
func jsMethodTail(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func (jc *JsIRContext) evalFuncvarCall(n *ir.Call) string {
	calleeJS := jc.EvalExpr(n.Callee)
	// A function literal called where it is written -- a slot's func argument
	// substituted for the parameter its population calls -- is parenthesized:
	// `function() {…}()` is a declaration followed by a stray `()`, and an
	// arrow binds looser than a call.
	if _, ok := n.Callee.(*ir.Lambda); ok {
		calleeJS = "(" + calleeJS + ")"
	}
	args := jc.evalCallArgs(n.Args)
	call := calleeJS + "(" + strings.Join(args, ", ") + ")"

	if ir.CallsAsyncValue(n) {
		return "await " + call
	}
	if jc.Ctx.Pkg != nil && jc.Ctx.Pkg.PointsTo != nil {
		if k, ok := ir.CalleeSlotKey(n.Callee); ok {
			pts := jc.Ctx.Pkg.PointsTo
			if color, present := pts.SlotColor[k]; present {
				if color == ir.ColorAsync {
					call = "await " + call
				}
				return call
			}
			for _, fn := range pts.Candidates(k) {
				if fn.IsAsync {
					call = "await " + call
					break
				}
			}
		}
	}
	return call
}

func (jc *JsIRContext) registerNativeImport(mod, name string) {
	if jc.Ctx.NativeImports == nil {
		// Caller didn't preallocate — nothing to record into.
		return
	}
	if jc.Ctx.NativeImports[mod] == nil {
		jc.Ctx.NativeImports[mod] = map[string]bool{}
	}
	jc.Ctx.NativeImports[mod][name] = true
}

// evalCreateComponent is lower.CreateComponent(comp, props), which builds a
// component instance: __cf_<name>(props).
func (jc *JsIRContext) evalCreateComponent(n *ir.Call) (string, bool) {
	if !ir.IsNodeOpCall(n) || n.Func.In(jc.Ctx.Pkg).Intrinsic != "CreateComponent" {
		return "", false
	}
	if len(n.Args) != 2 {
		return "/* CreateComponent: wrong arity */", true
	}
	compIdent, ok := n.Args[0].Value.(*ir.Ident)
	if !ok {
		return "/* CreateComponent: arg[0] not an Ident */", true
	}
	comp, ok := compIdent.Sym.In(jc.Ctx.Pkg).(*ir.Component)
	if !ok {
		return "/* CreateComponent: arg[0].Sym not a Component */", true
	}
	return FactoryName(comp) + "(" + jc.EvalExpr(n.Args[1].Value) + ")", true
}

// evalQualifiedCall is a call named through an import, where the import
// still means something in JavaScript. A SNGL package's declarations are
// emitted into this very module, so for one of those the alias names nothing
// and the call is an ordinary one: false.
func (jc *JsIRContext) evalQualifiedCall(n *ir.Call) (string, bool) {
	fname := n.Func.In(jc.Ctx.Pkg).Name
	qualName := n.Qualifier.Name + "." + fname
	args := jc.evalCallArgs(n.Args)
	// An i18n.* entry point maps to the runtime's module object.
	if ir.IsI18nCall(n) {
		if result := jsBuiltinMethodFromArgs("i18n."+fname, args); result != "" {
			return result, true
		}
	}
	if n.Func.In(jc.Ctx.Pkg).Foreign.Path == "" {
		return "", false
	}
	// A native import JavaScript does not call here: named through its alias.
	codegen.RequireIntrinsicFallback(jc.Ctx.Pkg, langJS, n)
	call := qualName + "(" + strings.Join(args, ", ") + ")"
	if n.Func.In(jc.Ctx.Pkg).IsAsync {
		call = "await " + call
	}
	return call, true
}

func (jc *JsIRContext) evalNamespaceCall(n *ir.Call) string {
	receiver := jc.EvalExpr(n.Receiver)
	args := jc.evalCallArgs(n.Args)

	if n.Func.In(jc.Ctx.Pkg) != nil {
		fname := n.Func.In(jc.Ctx.Pkg).Name
		// A package function called through its import has no receiver on the
		// declaration — the namespace is the alias at the call site. Name it
		// from there so a qualified call reads the same either way.
		receiverName := n.Func.In(jc.Ctx.Pkg).RecvName()
		qualName := receiverName + "." + fname

		allArgs := append([]string{receiver}, args...)
		if result := jsBuiltinMethodFromArgs(qualName, allArgs); result != "" {
			return result
		}
		// Only for a receiver whose type the checker could not resolve. With an id
		// in hand the registry is the answer, and its absence has to reach
		// RequireIntrinsicFallback rather than be hidden by a name match.
		if nameMatchable(n.Func.In(jc.Ctx.Pkg)) {
			if result := jsBuiltinMethodFromArgs("*."+fname, allArgs); result != "" {
				return result
			}
		}

		// User-defined namespace-qualified function: emitted as a free
		// function `<Receiver>_<Method>(receiver, args...)`. Mirrors legacy
		// translate_ir.go:431-433 (scope.FuncNames path), which joins the
		// receiver expression plus the call args. Here the equivalent is a
		// scan of Pkg.Funcs for a matching Receiver+Name (same source the
		// type-method path uses).
		// Nothing above recognized it, so this is the generic emission and
		// the same guard the other paths carry applies.
		codegen.RequireIntrinsicFallback(jc.Ctx.Pkg, langJS, n)
		var call string
		if jc.Ctx != nil && jc.Ctx.Pkg != nil && jc.userFuncMatches(receiverName, fname) {
			jsName := strings.ReplaceAll(qualName, ".", "_")
			call = jsName + "(" + strings.Join(allArgs, ", ") + ")"
		} else {
			call = receiver + "." + fname + "(" + strings.Join(args, ", ") + ")"
		}
		if n.Func.In(jc.Ctx.Pkg).IsAsync {
			call = "await " + call
		}
		return call
	}
	if receiver == "" {
		// Codegen-only fallback: receiver resolved to nothing (e.g. an
		// @event propagation site where the user didn't supply a handler).
		// Emit a no-op so the surrounding statement parses.
		return "void 0 /* unresolved namespace call */"
	}
	return receiver + "(" + strings.Join(args, ", ") + ")"
}

// nameMatchable reports whether a call of f may be answered by a builtin
// method's name: f carries no intrinsic id, and is not a function someone
// wrote a body for. A program's method is emitted as itself, so a component's
// `replace` is no string's.
func nameMatchable(f *ir.Func) bool {
	if f == nil {
		return true
	}
	if f.Intrinsic != "" {
		return false
	}
	return f.AST == nil || (f.AST.Body == nil && !f.AST.Block.IsDefined())
}

// userFuncMatches reports whether Pkg.Funcs holds a user-defined function with
// the given receiver type/namespace and name. This is the Pkg.Funcs analog of
// the legacy scope.FuncNames lookup used by both the namespace-call and
// type-method dispatch paths.
func (jc *JsIRContext) userFuncMatches(receiver, name string) bool {
	if jc.Ctx == nil || jc.Ctx.Pkg == nil {
		return false
	}
	for _, f := range jc.Ctx.Pkg.Funcs {
		if f.RecvName() == receiver && f.Name == name {
			return true
		}
	}
	return false
}

func (jc *JsIRContext) evalTypeMethodCall(n *ir.Call) string {
	method := n.Func.In(jc.Ctx.Pkg).Name
	receiverName := n.Func.In(jc.Ctx.Pkg).RecvName()
	qualName := receiverName + "." + method

	args := jc.evalCallArgs(n.Args)
	if jc.Ctx != nil && jc.Ctx.ClosureMethods && jc.Ctx.Component != nil &&
		slices.Contains(jc.Ctx.Component.Funcs, n.Func.In(jc.Ctx.Pkg)) && len(args) > 0 {
		call := method + "(" + strings.Join(args[1:], ", ") + ")"
		if n.Func.In(jc.Ctx.Pkg).IsAsync {
			call = "await " + call
		}
		return call
	}
	if result := jsBuiltinMethodFromArgs(qualName, args); result != "" {
		return result
	}
	// Only for a receiver whose type the checker could not resolve. With an id
	// in hand the registry is the answer, and its absence has to reach
	// RequireIntrinsicFallback rather than be hidden by a name match.
	if nameMatchable(n.Func.In(jc.Ctx.Pkg)) {
		if result := jsBuiltinMethodFromArgs("*."+method, args); result != "" {
			return result
		}
	}

	// User-defined method on a user type: emitted as a free function
	// `<Receiver>_<Method>(args...)`. After passNoImplicitRecv, Args[0]
	// is the receiver expression (component-self ident → "state").
	// codegen.OwnerMethod searches every owner's funcs, not just the
	// package's: the inliner hoists a component's methods onto whatever it
	// inlined that component into, so an instance's copy is a func of main or
	// of the window. Searching package scope alone missed it and fell through
	// to the receiver-method form below, which named a method on `state` that
	// nothing declares. Go's translator asks the same question, and spells the
	// answer as a method on its Model rather than as a free function.
	if jc.Ctx != nil {
		if _, ok := codegen.OwnerMethod(jc.Ctx.Pkg, receiverName, method); ok {
			call := receiverName + "_" + method + "(" + strings.Join(args, ", ") + ")"
			if n.Func.In(jc.Ctx.Pkg).IsAsync {
				call = "await " + call
			}
			return call
		}
	}

	codegen.RequireIntrinsicFallback(jc.Ctx.Pkg, langJS, n)
	if len(args) >= 1 {
		recv := args[0]
		rest := args[1:]
		return recv + "." + method + "(" + strings.Join(rest, ", ") + ")"
	}
	return "null /* unresolved method " + qualName + " */"
}

func (jc *JsIRContext) evalConversion(n *ir.Conversion) string {
	if ir.IsNullToFuncConv(n) {
		return nullFuncStubJS(n.Type)
	}
	operand := jc.EvalExpr(n.Operand)
	// A narrowed option: JavaScript's option[T] is the value or null, so the
	// unwrap is the value as it stands.
	if ir.IsOptionUnwrap(n) {
		return operand
	}
	// And the promotion the other way, which is the same nothing: an option is
	// the value or null, so a T already is one.
	if ir.IsOptionWrap(n) {
		return operand
	}
	if n.Type != nil {
		switch n.Type.Kind {
		case ir.TypeInt, ir.TypeFloat:
			return jsConvert(operand, ir.NumberType(jc.Ctx.Pkg, n.Operand.ExprType()), n.Type)
		case ir.TypeString:
			// Flag the String() helper for emission, mirroring legacy
			// translateIRConversion. The plain-call string(x) path flags it
			// too; without this, an ir.Conversion-to-string would drop the
			// `function String(v)` helper once emitJSFunc/exprToJS migrate.
			if s, ok := UnitToString(jc.Ctx.Pkg, n, operand); ok {
				return s
			}
			if s, _, ok := codegen.ColorStringConversion(jc.Ctx.Pkg, langJS, n, jc.EvalExpr); ok {
				return s
			}
			if isFloat32(n.Operand.ExprType()) {
				return float32Text(operand)
			}
			if jc.Ctx != nil && jc.Ctx.Helpers != nil {
				jc.Ctx.Helpers["String"] = true
			}
			return "String(" + operand + ")"
		case ir.TypeBool:
			return "Boolean(" + operand + ")"
		}
	}
	return operand
}

// paramNames is a parameter list as JavaScript binds it. A parameter named
// `_` is one nothing reads, which Go and Kotlin let a list hold any number
// of; JavaScript binds a name once per list, so the second is `_1`.
func paramNames(params []*ir.Param) []string {
	out := make([]string, len(params))
	ignored := 0
	for i, p := range params {
		out[i] = p.Name
		if p.Name == "_" {
			out[i] = ignoredParam(ignored)
			ignored++
		}
	}
	return out
}

// ignoredParam is the name of the i-th parameter nothing reads.
func ignoredParam(i int) string {
	if i == 0 {
		return "_"
	}
	return "_" + strconv.Itoa(i)
}

func nullFuncStubJS(t *ir.Type) string {
	if t == nil || t.Sig == nil {
		return "() => null"
	}
	params := make([]string, len(t.Sig.Params))
	for i := range params {
		params[i] = ignoredParam(i)
	}
	zero := jsZeroFor(t.Sig.Return)
	return "(" + strings.Join(params, ", ") + ") => " + zero
}

func jsZeroFor(t *ir.Type) string {
	if t == nil {
		return "null"
	}
	if s, ok := NumericLiteral(&ir.Literal{Type: ir.NumberType(nil, t), Value: "0"}); ok {
		return s
	}
	switch t.Kind {
	case ir.TypeBool:
		return "false"
	case ir.TypeString:
		return `""`
	case ir.TypeList:
		return "[]"
	}
	return "null"
}

func (jc *JsIRContext) evalLambda(n *ir.Lambda) string {
	if n.Func == nil {
		return "() => null"
	}
	params := paramNames(n.Func.Params)
	asyncPrefix := ""
	// A handler a lowering made a lambda of was colored nowhere: what it
	// awaits says so.
	if n.Func.IsAsync || ir.BlockHasAsyncCall(n.Func.Block) {
		asyncPrefix = "async "
	}
	bodyJC := jc
	for _, p := range n.Func.Params {
		bodyJC = bodyJC.WithLocal(p.Name)
	}
	for _, name := range codegen.BodyLocals(n.Func.Block) {
		bodyJC = bodyJC.WithLocal(name)
	}
	if len(n.Func.Block) == 1 {
		if ret, ok := n.Func.Block[0].(*ir.Return); ok && ret.Value != nil {
			body := bodyJC.EvalExpr(ret.Value)
			// An arrow reads `{` as the start of a block, so a body that is an
			// object literal -- a struct value -- is parenthesized.
			if strings.HasPrefix(body, "{") {
				body = "(" + body + ")"
			}
			if asyncPrefix == "" && len(params) == 1 {
				return params[0] + " => " + body
			}
			return asyncPrefix + "(" + strings.Join(params, ", ") + ") => " + body
		}
	}
	var b strings.Builder
	b.WriteString(asyncPrefix + "(" + strings.Join(params, ", ") + ") => {\n")
	for _, stmt := range n.Func.Block {
		for _, line := range bodyJC.EvalStmt(stmt) {
			b.WriteString("  " + line + ";\n")
		}
	}
	b.WriteString("}")
	return b.String()
}

func (jc *JsIRContext) evalCallArgs(args []ir.CallArg) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = jc.EvalExpr(a.Value)
	}
	return out
}

// WithLocal returns a new context with an additional local variable.
func (jc *JsIRContext) WithLocal(name string) *JsIRContext {
	return &JsIRContext{
		Ctx:      jc.Ctx.WithLocal(name),
		EventVar: jc.EventVar,
	}
}

// WithRenamedLocal binds name as a local that renders as `as`. SNGL's method
// receiver is spelled `this`, which JavaScript will not accept as a parameter
// name, so the emitter picks another and the body has to agree with it.
func (jc *JsIRContext) WithRenamedLocal(name, as string) *JsIRContext {
	ctx := jc.Ctx.WithRenamedLocal(name, as)
	return &JsIRContext{
		Ctx:      ctx,
		EventVar: jc.EventVar,
	}
}

// ForComponent returns a new context scoped to a component.
func (jc *JsIRContext) ForComponent(comp *ir.Component) *JsIRContext {
	return &JsIRContext{
		Ctx:      jc.Ctx.ForComponent(comp),
		EventVar: jc.EventVar,
	}
}

// --- JS builtin methods ---

func jsBuiltinMethodFromArgs(qualName string, argExprs []string) string {
	a := func(i int) string {
		if i < len(argExprs) {
			return argExprs[i]
		}
		return "undefined"
	}

	switch qualName {
	case "*.min":
		return "Math.min(" + a(0) + ", " + a(1) + ")"
	case "*.max":
		return "Math.max(" + a(0) + ", " + a(1) + ")"
	case "*.abs":
		return "Math.abs(" + a(0) + ")"
	case "*.length":
		return a(0) + ".length"
	case "*.upper":
		return a(0) + ".toUpperCase()"
	case "*.lower":
		return a(0) + ".toLowerCase()"
	case "*.trim":
		return a(0) + ".trim()"
	case "*.replace":
		return a(0) + ".replaceAll(" + a(1) + ", " + a(2) + ")"
	case "*.indexOf":
		return a(0) + ".indexOf(" + a(1) + ")"
	case "*.substring":
		return a(0) + ".substring(" + a(1) + ", " + a(2) + ")"
	case "*.join":
		return a(0) + ".join(" + a(1) + ")"
	case "*.filter":
		return a(0) + ".filter(" + a(1) + ")"
	case "*.map":
		return a(0) + ".map(" + a(1) + ")"
	case "*.reverse":
		return "[..." + a(0) + "].reverse()"
	case "*.floor":
		return "Math.floor(" + a(0) + ")"
	case "*.ceil":
		return "Math.ceil(" + a(0) + ")"
	case "*.round":
		return "Math.round(" + a(0) + ")"
	case "*.sqrt":
		return "Math.sqrt(" + a(0) + ")"
	// map
	// i18n -- an entry point a test body still calls by name, where the
	// program's own have been inlined to the primitives: NoContext threads the
	// active locale as its trailing argument, and the runtime's per-locale
	// entry point takes it first, as Go's emitter answers it. With no locale
	// threaded, the process translator answers. Without this a test's read of
	// a `$"..."` the program wrote was translated for the browser's locale
	// whatever the test's t.setContext said.
	case "i18n.tr":
		// Wrapper params: (key, args, __ctx_locale). The key doubles as the
		// inlined template.
		if len(argExprs) >= 3 {
			return "i18n.translate(" + a(2) + ", " + a(0) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.getTranslator().tr(" + a(0) + ", " + a(0) + ", " + a(1) + ")"
	case "i18n.trInline":
		// Wrapper params: (key, inlinedTemplate, args, __ctx_locale).
		if len(argExprs) >= 4 {
			return "i18n.translate(" + a(3) + ", " + a(0) + ", " + a(1) + ", " + a(2) + ")"
		}
		return "i18n.getTranslator().tr(" + a(0) + ", " + a(1) + ", " + a(2) + ")"
	case "i18n.format":
		// Wrapper params: (template, args, __ctx_locale).
		if len(argExprs) >= 3 {
			return "i18n.format(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.getTranslator().format(" + a(0) + ", " + a(1) + ")"
	case "i18n.numberInt", "i18n.numberFloat", "i18n.date", "i18n.time", "i18n.select", "i18n.plural", "i18n.selectordinal":
		// Wrapper params: (value, style or cases, __ctx_locale).
		name := strings.TrimPrefix(qualName, "i18n.")
		if len(argExprs) >= 3 {
			return "i18n." + name + "(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.getTranslator()." + name + "(" + a(0) + ", " + a(1) + ")"
	case "i18n.datetime":
		// Wrapper params: (dt, dateStyle, timeStyle, __ctx_locale).
		if len(argExprs) >= 4 {
			return "i18n.datetime(" + a(3) + ", " + a(0) + ", " + a(1) + ", " + a(2) + ")"
		}
		return "i18n.getTranslator().datetime(" + a(0) + ", " + a(1) + ", " + a(2) + ")"
	case "i18n.defaultLocale":
		// No args. Returns the process-startup BCP-47 locale string.
		return "i18n.defaultLocale()"
	}
	return ""
}

// EmitFuncDef renders a complete JavaScript function definition from
// an *ir.Func. JS has no method receivers — emits as a top-level
// declaration:
//
//	function <name>(params...) { body... }
//
// Returns lines without trailing newlines. Caller joins with "\n".
func (jc *JsIRContext) EmitFuncDef(fn *ir.Func) []string {
	var lines []string
	params := paramNames(fn.Params)
	// The same color the call sites read: EvalStmt writes `await` in front of a
	// call to an async func, so a definition that dropped the keyword produced
	// an await in a sync function -- text no bundler parses.
	keyword := "function "
	if fn.IsAsync {
		keyword = "async function "
	}
	lines = append(lines, keyword+fn.Name+"("+strings.Join(params, ", ")+") {")

	bodyJC := jc
	for _, p := range fn.Params {
		bodyJC = bodyJC.WithLocal(p.Name)
	}
	for _, name := range codegen.BodyLocals(fn.Block) {
		bodyJC = bodyJC.WithLocal(name)
	}
	for _, stmt := range fn.Block {
		for _, line := range bodyJC.EvalStmt(stmt) {
			lines = append(lines, "\t"+line)
		}
	}

	lines = append(lines, "}")
	return lines
}

// hostValueIdent resolves a reference to a const or var that *is* a JavaScript
// identifier -- `Math.PI`, a property whose call form is a TypeError rather
// than a compile error -- to that identifier, registering its import where it
// has one. Nothing is emitted for the declaration. Asked on the read and the
// write path both, a host var being assignable.
func (jc *JsIRContext) hostValueIdent(n *ir.Ident) (string, bool) {
	v, ok := n.Sym.In(jc.Ctx.Pkg).(*ir.Var)
	if !ok || !ir.IsHostValue(v) {
		return "", false
	}
	if v.Foreign.Path != "" {
		jc.registerNativeImport(v.Foreign.Path, v.Foreign.Name)
		return codegen.NativeAlias(v.Foreign.Path) + "." + v.Foreign.Name, true
	}
	return v.Foreign.Name, true
}

// Match writes a match statement as a switch, each arm in a block of its own
// so its declarations are its own. A headless match is the if chain it means:
// a switch compares, and there is nothing to compare with.
//
// The switch opens on the line of its first case, and an arm's cases share a
// line: a caller ends every line with a semicolon, and a switch's body holds
// nothing but case clauses.
func (jc *JsIRContext) Match(n *ir.Match, subject string, patterns, bodies [][]string) []string {
	if n.Subject == nil {
		return nil
	}
	in := jc.Indent()
	var lines []string
	for i, arm := range n.Arms {
		head := "default: {"
		if !n.Unasked(i) {
			head = "case " + strings.Join(patterns[i], ": case ") + ": {"
		}
		if i == 0 {
			lines = append(lines, "switch ("+subject+") { "+head)
		} else {
			lines = append(lines, in+head)
		}
		lines = append(lines, irwalk.IndentLines(in+in, bodies[i])...)
		if i < len(n.Arms)-1 && !endsInJump(arm.Body) {
			lines = append(lines, in+in+"break")
		}
		lines = append(lines, in+"}")
	}
	return append(lines, "}")
}

// endsInJump reports whether the last statement of a block leaves it -- a
// return, a labeled break, a continue -- after which a break is unreachable.
func endsInJump(stmts []ir.Stmt) bool {
	if len(stmts) == 0 {
		return false
	}
	switch s := stmts[len(stmts)-1].(type) {
	case *ir.Return, *ir.Continue:
		return true
	case *ir.Break:
		return s.Label != ""
	}
	return false
}

// MatchExpr writes a match expression as the ternaries it means: JavaScript
// has no switch expression, so it declares no `matchValues`, and passMatch
// writes these before they reach here.
func (jc *JsIRContext) MatchExpr(n *ir.MatchExpr) string {
	return irwalk.EvalExpr(jc, n.TernaryChain())
}

// isInstance reports whether e is a component's instance, whose zero-arg
// methods a test reads as fields.
func isInstance(e ir.Expr) bool {
	t := e.ExprType()
	return t == nil || t.Kind == ir.TypeComponent
}

func isFloat32(t *ir.Type) bool { return t != nil && t.Kind == ir.TypeFloat && t.Bits == 32 }

// float32Text writes the fewest digits that read back as the same float32,
// where String writes those of the double holding it.
func float32Text(operand string) string {
	return `((v) => { let p = 1; while (p < 9 && Math.fround(+v.toPrecision(p)) !== v) p++; return "" + +v.toPrecision(p); })(` + operand + ")"
}
