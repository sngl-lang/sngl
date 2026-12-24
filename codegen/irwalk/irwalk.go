// Package irwalk drives the recursive walk over IR expression and
// statement trees that each backend language used to duplicate inside
// its own IRContext.EvalExpr / EvalStmt. Languages implement Renderer
// to plug in their leaf encoding, name mangling, and lang-owned
// subgraphs (Call, Conversion, Lambda); irwalk owns the dispatch and
// the structural recursion.
package irwalk

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ir"
)

// Renderer is the per-language plug-in for irwalk. Each Render*
// method returns the rendered string (or lines) for one IR node;
// composites have their children pre-walked by irwalk and passed in
// as already-rendered strings. The three big subgraphs — Call,
// Conversion, Lambda — are renderer-driven because their internal
// shape varies too much per language; those methods can call back
// into irwalk.EvalExpr to render their own sub-expressions.
type Renderer interface {
	// — Leaves
	Literal(*ir.Literal) string
	Ident(*ir.Ident) string
	NilExpr() string

	// — Composites (children pre-walked by irwalk)
	Binary(n *ir.Binary, left, right string) string
	Unary(n *ir.Unary, operand string) string
	Ternary(n *ir.Ternary, cond, then_, else_ string) string
	Select(n *ir.Select, operand string) string
	Index(n *ir.Index, operand, idx string) string
	ListLit(n *ir.ListLit, elems []string) string
	MapLit(n *ir.MapLitIR, keys, vals []string) string
	StructLit(n *ir.StructLit, fieldStrs []string) string
	Spread(n *ir.Spread, operand string) string

	// — Lang-owned subgraphs (renderer drives, may call back via irwalk.EvalExpr)
	Call(*ir.Call) string
	Conversion(*ir.Conversion) string
	Lambda(*ir.Lambda) string
	// MatchExpr renders a match expression: the language's own switch
	// expression, or the ternaries it means (ir.MatchExpr.TernaryChain).
	MatchExpr(*ir.MatchExpr) string

	// — Stmt single-liners (walker handles StmtPrefix)
	AssignText(n *ir.Assign, target, value string) string
	ToggleText(n *ir.Toggle, target string) string
	CallStmtLines(*ir.CallStmt) []string
	EmitText(event string, argStrs []string) string
	LocalVarText(n *ir.LocalVar, initStr string) string
	ReturnText(n *ir.Return, valueStr string) string
	// BreakText is a break, naming its Label where the language's switch
	// would otherwise take it as its own.
	BreakText(n *ir.Break) string

	// — Stmt blocks (walker controls body recursion, indent, close)
	// ForHead opens a loop, labeled with n.Label where the language's
	// BreakText names one.
	ForHead(n *ir.For, iterStr string) string
	IfHead(n *ir.If, condStr string) string
	// Catch renders a catch block (If.Catch set): body is the rendered Body,
	// and the renderer renders the handler itself.
	Catch(n *ir.If, body []string) []string
	// Finally renders body, then finally however body ends (If.Finally set),
	// both already rendered.
	Finally(n *ir.If, body, finally []string) []string
	ElseHead() string
	// Match renders a match statement as the language's own switch: its
	// subject rendered ("" for a headless match), each arm's patterns
	// rendered, and each arm's body rendered unindented. Nil asks the walker
	// to write it as the if chain it means (ir.Match.Chain).
	Match(n *ir.Match, subject string, patterns, bodies [][]string) []string
	BlockEnd() string
	Indent() string

	// — Mut targets (leaf hooks; walker composes Select/Index)
	MutTargetIdent(*ir.Ident) string
	MutTargetField(*ir.Select) string

	// — Hooks
	StmtPrefix(s ir.Stmt) []string
	Scoped(name string) Renderer
}

// EvalExpr dispatches an IR expression through r, recursing into
// children via this same function. Call / Conversion / Lambda are
// renderer-driven; everything else has its children pre-walked.
func EvalExpr(r Renderer, e ir.Expr) string {
	if e == nil {
		return r.NilExpr()
	}
	switch n := e.(type) {
	case *ir.Literal:
		return r.Literal(n)
	case *ir.Ident:
		return r.Ident(n)
	case *ir.Binary:
		return r.Binary(n, EvalExpr(r, n.Left), EvalExpr(r, n.Right))
	case *ir.Unary:
		return r.Unary(n, EvalExpr(r, n.Operand))
	case *ir.Ternary:
		return r.Ternary(n, EvalExpr(r, n.Cond), EvalExpr(r, n.Then), EvalExpr(r, n.Else))
	case *ir.Select:
		return r.Select(n, EvalExpr(r, n.Operand))
	case *ir.Index:
		return r.Index(n, EvalExpr(r, n.Operand), EvalExpr(r, n.Idx))
	case *ir.ListLit:
		parts := make([]string, len(n.Elems))
		for i, el := range n.Elems {
			parts[i] = EvalExpr(r, el)
		}
		return r.ListLit(n, parts)
	case *ir.MapLitIR:
		keys := make([]string, len(n.Entries))
		vals := make([]string, len(n.Entries))
		for i, ent := range n.Entries {
			keys[i] = EvalExpr(r, ent.Key)
			vals[i] = EvalExpr(r, ent.Value)
		}
		return r.MapLit(n, keys, vals)
	case *ir.StructLit:
		// Every field the literal holds, as ir.StructLit.EachField answers
		// it: the language decides which of them its host gives a field left
		// out, and spells the rest. One it omits is not evaluated, which would
		// ask for the imports it names.
		omits := func(ir.FieldInit) bool { return false }
		if o, ok := r.(interface{ OmitsField(ir.FieldInit) bool }); ok && !isEnumLit(n) {
			omits = o.OmitsField
		}
		full := *n
		full.Fields = make([]ir.FieldInit, 0, len(n.Fields))
		n.EachField(func(f ir.FieldInit) { full.Fields = append(full.Fields, f) })
		fieldStrs := make([]string, len(full.Fields))
		for i, f := range full.Fields {
			if !omits(f) {
				fieldStrs[i] = EvalExpr(r, f.Value)
			}
		}
		return r.StructLit(&full, fieldStrs)
	case *ir.Spread:
		return r.Spread(n, EvalExpr(r, n.Operand))
	case *ir.Call:
		return r.Call(n)
	case *ir.Conversion:
		return r.Conversion(n)
	case *ir.CConvert:
		// Only a language that calls C renders one (codegen.CInterop), and
		// lower.CMarshal writes one only for a call of a C function.
		if c, ok := r.(interface{ CConvert(*ir.CConvert) string }); ok {
			return c.CConvert(n)
		}
		panic(fmt.Sprintf("irwalk.EvalExpr: %T calls no C, and is handed a conversion to %s", r, n.To))
	case *ir.Lambda:
		return r.Lambda(n)
	case *ir.Closure:
		// Only a language with no closure of its own meets one: passLambda
		// writes it where the language claims no `lambda`.
		if c, ok := r.(interface{ Closure(*ir.Closure) string }); ok {
			return c.Closure(n)
		}
		panic(fmt.Sprintf("irwalk.EvalExpr: %T writes closures itself, and is handed a lifted one", r))
	case *ir.MatchExpr:
		return r.MatchExpr(n)
	default:
		panic(fmt.Sprintf("irwalk.EvalExpr: unhandled ir.Expr %T", e))
	}
}

// EvalStmt dispatches an IR statement through r, recursing into
// nested statement bodies (For/If) with a child renderer obtained
// via r.WithLocal for loop-variable scope.
func EvalStmt(r Renderer, s ir.Stmt) []string {
	seq, _ := r.(Sequencer)
	if seq != nil {
		seq.StmtStart(s)
	}
	lines := evalStmtImpl(r, s)
	var temps []string
	if seq != nil {
		temps = seq.StmtEnd(s)
	}
	if lines == nil {
		return nil
	}
	if prefix := r.StmtPrefix(s); len(prefix) > 0 {
		lines = append(prefix, lines...)
	}
	if len(temps) > 0 {
		lines = append(temps, lines...)
	}
	return lines
}

// Sequencer is a Renderer that declares, ahead of a statement, the
// temporaries its expressions assign to keep their order: a language
// evaluating a call's arguments in no order it promises, C, sequences what
// SNGL evaluates left to right through them. StmtStart opens s's, and
// StmtEnd answers the declarations of those rendering s asked for, which
// a statement nested in s declares for itself.
type Sequencer interface {
	StmtStart(s ir.Stmt)
	StmtEnd(s ir.Stmt) []string
}

func evalStmtImpl(r Renderer, s ir.Stmt) []string {
	switch n := s.(type) {
	case *ir.Assign:
		return []string{r.AssignText(n, EvalMutTarget(r, n.Target), EvalExpr(r, n.Value))}
	case *ir.Toggle:
		return []string{r.ToggleText(n, EvalMutTarget(r, n.Target))}
	case *ir.CallStmt:
		if event, raise := ir.Raised(n); event != nil {
			argStrs := make([]string, len(raise.Args))
			for i, a := range raise.Args {
				argStrs[i] = EvalExpr(r, a.Value)
			}
			return []string{r.EmitText(event.Name, argStrs)}
		}
		return r.CallStmtLines(n)
	case *ir.LocalVar:
		initStr := ""
		if n.Init != nil {
			initStr = EvalExpr(r, n.Init)
		}
		return []string{r.LocalVarText(n, initStr)}
	case *ir.Return:
		valueStr := ""
		if n.Value != nil {
			valueStr = EvalExpr(r, n.Value)
		}
		return []string{r.ReturnText(n, valueStr)}
	case *ir.Break:
		return []string{r.BreakText(n)}
	case *ir.Continue:
		// A language whose statements end in a terminator says so.
		if c, ok := r.(interface{ ContinueText() string }); ok {
			return []string{c.ContinueText()}
		}
		return []string{"continue"}
	case *ir.For:
		return evalFor(r, n)
	case *ir.If:
		return evalIf(r, n)
	case *ir.Match:
		return evalMatch(r, n)
	case *ir.NodeInst:
		// UI-tree statements are platform-specific; the generic
		// per-language stmt path emits nothing for them.
		return nil
	case *ir.CanvasRedrawStmt:
		// Platform-specific canvas redraw; the generic path emits nothing.
		return nil
	default:
		panic(fmt.Sprintf("irwalk.EvalStmt: unhandled ir.Stmt %T", s))
	}
}

// evalFor renders a loop and its body. n.Else is not read: passForElse has
// already rewritten an imperative for-else into a flag and a trailing `if`,
// which is what a host loop can express.
func evalFor(r Renderer, n *ir.For) []string {
	// A loop with no head has no expression to render, and asking for one
	// would render the language's nil. A counted loop's sequence is never
	// built, so its head is its bounds (ir.Counted) and not the call.
	iter := ""
	if n.Iter != nil && n.IterKind != ir.IterCounted {
		iter = EvalExpr(r, n.Iter)
	}
	child := r.Scoped(n.Key)
	if n.Value != "" {
		child = child.Scoped(n.Value)
	}
	lines := []string{r.ForHead(n, iter)}
	lines = append(lines, IndentLines(r.Indent(), EvalBlock(child, n.Body))...)
	if end := r.BlockEnd(); end != "" {
		lines = append(lines, end)
	}
	return lines
}

// EvalBlock renders a block's statements in order, each local it declares a
// local of r from its declaration on (Renderer.Scoped). An emitter that binds
// nothing of a body up front still reads a nested `var count` as the local
// and a read of the page's `count` before it as the page's: one path that
// bound no body locals read the local as the page's var of its name.
func EvalBlock(r Renderer, stmts []ir.Stmt) []string {
	var lines []string
	for _, s := range stmts {
		lines = append(lines, EvalStmt(r, s)...)
		if lv, ok := s.(*ir.LocalVar); ok && lv.Sym != nil && lv.Name != "" {
			r = r.Scoped(lv.Name)
		}
	}
	return lines
}

func evalIf(r Renderer, n *ir.If) []string {
	if len(n.Finally) > 0 {
		body := EvalBlock(r, n.Body)
		if n.Catch != nil {
			body = r.Catch(n, body)
		}
		return r.Finally(n, body, EvalBlock(r, n.Finally))
	}
	if n.Catch != nil {
		return r.Catch(n, EvalBlock(r, n.Body))
	}
	cond := EvalExpr(r, n.Cond)
	lines := []string{r.IfHead(n, cond)}
	indent := r.Indent()
	lines = append(lines, IndentLines(indent, EvalBlock(r, n.Body))...)
	if len(n.Else) > 0 {
		body := EvalBlock(r, n.Else)
		if chain, ok := elseIf(r, n.Else, body); ok {
			return append(lines, chain...)
		}
		lines = append(lines, r.ElseHead())
		lines = append(lines, IndentLines(indent, body)...)
	}
	if end := r.BlockEnd(); end != "" {
		lines = append(lines, end)
	}
	return lines
}

// elseIf is body, the rendered block of an else, joined to it as `else if`
// where the block is one plain `if`. The branch it ends with closes both.
func elseIf(r Renderer, block []ir.Stmt, body []string) ([]string, bool) {
	if len(block) != 1 || r.BlockEnd() == "" || len(body) < 2 {
		return nil, false
	}
	n, ok := block[0].(*ir.If)
	if !ok || n.Catch != nil || len(n.Finally) > 0 {
		return nil, false
	}
	open, ok := strings.CutSuffix(r.ElseHead(), "{")
	if !ok || !strings.HasPrefix(body[0], "if ") || body[len(body)-1] != r.BlockEnd() {
		return nil, false
	}
	return append([]string{open + body[0]}, body[1:]...), true
}

func evalMatch(r Renderer, n *ir.Match) []string {
	subject := ""
	if n.Subject != nil {
		subject = EvalExpr(r, n.Subject)
	}
	patterns := make([][]string, len(n.Arms))
	bodies := make([][]string, len(n.Arms))
	for i, arm := range n.Arms {
		for _, p := range arm.Patterns {
			patterns[i] = append(patterns[i], EvalExpr(r, p))
		}
		bodies[i] = EvalBlock(r, arm.Body)
	}
	if lines := r.Match(n, subject, patterns, bodies); lines != nil {
		return lines
	}
	var lines []string
	for _, s := range n.Chain() {
		lines = append(lines, EvalStmt(r, s)...)
	}
	return lines
}

// IndentLines puts indent before each of lines.
func IndentLines(indent string, lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = indent + l
	}
	return out
}

// EvalMutTarget renders the left-hand-side of an assignment.
// Recurses on Select/Index using MutTargetIdent at the leaf and
// MutTargetField for Select's field name; index expressions render
// as ordinary expressions via EvalExpr. Falls back to EvalExpr for
// anything that isn't a structural lvalue.
func EvalMutTarget(r Renderer, e ir.Expr) string {
	switch n := e.(type) {
	case *ir.Ident:
		return r.MutTargetIdent(n)
	case *ir.Select:
		// A language selecting through a pointer otherwise than a value
		// says how.
		if s, ok := r.(interface {
			MutTargetSelect(n *ir.Select, operand string) string
		}); ok {
			return s.MutTargetSelect(n, EvalMutTarget(r, n.Operand))
		}
		return EvalMutTarget(r, n.Operand) + "." + r.MutTargetField(n)
	case *ir.Index:
		if x, ok := r.(interface {
			MutTargetIndex(n *ir.Index, operand, idx string) string
		}); ok {
			return x.MutTargetIndex(n, EvalMutTarget(r, n.Operand), EvalExpr(r, n.Idx))
		}
		return EvalMutTarget(r, n.Operand) + "[" + EvalExpr(r, n.Idx) + "]"
	default:
		return EvalExpr(r, e)
	}
}

func isEnumLit(n *ir.StructLit) bool {
	_, _, ok := ir.EnumLitMember(n)
	return ok
}
