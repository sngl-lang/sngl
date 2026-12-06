package bubbletea

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// spanCascade is what a run of words has been told about its appearance by the
// time it is rendered: the flow it sits in, and every span between.
//
// lipgloss has no inheritance -- a style renders a string and the result is a
// string -- so the nesting an author wrote is flattened here and each leaf is
// rendered exactly once with the style it ends up with. Rendering a joined flow
// a second time is not the tidier alternative it looks like: the runs inside it
// have left their reset sequences in the string, and an outer color stops at
// the first of them.
//
// A terminal has one face and one size, so `fontFamily` and `fontSize` are read
// and dropped rather than mapped. That is what `monospace` amounts to here: the
// words are already in the only face there is.
type spanCascade struct {
	// color is the argument to lipgloss.Color(...), already quoted, or "" for
	// the terminal's own foreground.
	color string
	// The flags are Go bool expressions: "" is off, "true" on, and anything
	// else is read at render time because a style field read state.
	bold      string
	italic    string
	underline string
	strike    string
	faint     string
}

// empty reports whether this run needs a style at all. A flow of plain words
// is the common case, and a lipgloss.NewStyle().Render around each of them
// would be an ANSI reset per leaf for no visible difference.
func (c spanCascade) empty() bool { return c == spanCascade{} }

// style renders the cascade as a lipgloss builder chain, or "" when empty.
func (c spanCascade) style() string {
	if c.empty() {
		return ""
	}
	chain := []string{"lipgloss.NewStyle()"}
	if c.color != "" {
		chain = append(chain, fmt.Sprintf("Foreground(lipgloss.Color(%s))", c.color))
	}
	for _, flag := range []struct{ on, method string }{
		{c.bold, "Bold"}, {c.italic, "Italic"}, {c.underline, "Underline"}, {c.strike, "Strikethrough"}, {c.faint, "Faint"},
	} {
		if flag.on != "" {
			chain = append(chain, flag.method+"("+flag.on+")")
		}
	}
	return strings.Join(chain, ".")
}

// tokenColors is what a `markup.Token` looks like in a terminal.
//
// The numbers are the terminal's own sixteen colors and not values this
// compiler chose: a document that named #7DAEA3 would be unreadable against a
// theme it never heard of, and a terminal already has a palette its owner
// picked. So the mapping answers the family's "a kind is answered by whoever is
// drawing" with an index into that palette, which is the closest a target with
// no stylesheet comes to letting an application override it.
//
// Three kinds map to nothing on purpose. `variable`, `operator` and
// `punctuation` are what most themes leave in the foreground color, and
// sixteen colors is a vocabulary to spend on the kinds a reader scans for.
var tokenColors = map[string]string{
	"keyword":  "5", // magenta
	"type":     "3", // yellow
	"function": "4", // blue
	"constant": "6", // cyan
	"number":   "6",
	"string":   "2", // green
	"comment":  "8", // bright black
}

// withToken overlays what a `token` span says it is. A kind read at run time
// asks tui.TokenColor, which holds the same table.
func (vc *irViewContext) withToken(c spanCascade, e ir.Expr) spanCascade {
	kind := enumMember(e)
	if kind == "" {
		vc.requireImport(tuiImportPath)
		k := vc.gc.EvalExpr(e)
		fallback := c.color
		if fallback == "" {
			fallback = `""`
		}
		c.color = fmt.Sprintf("tui.TokenColor(%s, %s)", k, fallback)
		c.faint = orGo(c.faint, fmt.Sprintf("%s == %q", k, "comment"))
		return c
	}
	if col, ok := tokenColors[kind]; ok {
		c.color = strconv.Quote(col)
	}
	if kind == "comment" {
		c.faint = "true"
	}
	return c
}

// withPaletteColor overlays what a palette the program set says a token is,
// over the terminal color its kind would have had. Unset, the palette says
// nothing: at build time that is no change, and at run time it is the color
// already chosen, handed to `Or` as the fallback.
func (vc *irViewContext) withPaletteColor(c spanCascade, e ir.Expr) spanCascade {
	if e == nil || codegen.SpanStyleUnsetColor(e) {
		return c
	}
	if codegen.SpanStyleKnownColor(e) {
		c.color = lipglossColor(e, vc.gc)
		return c
	}
	fallback := c.color
	if fallback == "" {
		fallback = `""`
	}
	vc.requireImport("duckfam.us/sngl/pkg/go/snglcolor")
	c.color = fmt.Sprintf("snglcolor.Or(%s, %s)", vc.gc.EvalExpr(e), fallback)
	return c
}

// withSpanStyle overlays what one run said about its own words.
//
// A field the run left alone leaves the enclosing run's answer standing, which
// is the whole reason `markup.SpanStyle`'s two enums lead with `inherit` and
// its color says "unset" with alpha zero. The decorations are the exception the
// declaration documents: a span inside one that turned underline on cannot turn
// it off, because there is no fourth state to say so with.
func (vc *irViewContext) withSpanStyle(c spanCascade, e ir.Expr) spanCascade {
	sl, ok := e.(*ir.StructLit)
	if !ok {
		return c
	}
	for _, f := range sl.Fields {
		switch f.Name {
		case "color":
			// The palette's rule, and for the same reason: alpha zero is unset,
			// at run time as much as in a literal.
			c = vc.withPaletteColor(c, f.Value)
		case "fontWeight":
			member := enumMember(f.Value)
			if member == "" {
				v := vc.gc.EvalExpr(f.Value)
				c.bold = cascadeFlag(v, c.bold, "bold", "bolder")
				c.faint = cascadeFlag(v, c.faint, "lighter")
				continue
			}
			switch member {
			case "bold", "bolder":
				c.bold = "true"
			case "lighter":
				c.faint = "true"
			case "normal":
				c.bold, c.faint = "", ""
			}
		case "fontStyle":
			member := enumMember(f.Value)
			if member == "" {
				c.italic = cascadeFlag(vc.gc.EvalExpr(f.Value), c.italic, "italic", "oblique")
				continue
			}
			switch member {
			case "italic", "oblique":
				c.italic = "true"
			case "normal":
				c.italic = ""
			}
		case "underline":
			c.underline = orGo(c.underline, vc.boolFlag(f.Value))
		case "strike":
			c.strike = orGo(c.strike, vc.boolFlag(f.Value))
		case "fontSize", "fontFamily":
			vc.discard(f.Value)
		}
	}
	return c
}

// cascadeFlag is a run-time enum value's answer for one flag: on for the
// members listed, off for `normal`, and the enclosing run's answer for the
// rest, which is `inherit` and whichever other member leaves this flag alone --
// the same table the literal cases above spell out.
//
// v is a Go string expression, usually the temp NoTernary hoisted. Anything
// that is not a plain name is bound once per flag, though still evaluated
// again by each flag and each run below it.
func cascadeFlag(v, parent string, on ...string) string {
	param := v
	if !isRepeatable(v) {
		param = "__w"
	}
	terms := make([]string, 0, len(on)+1)
	for _, m := range on {
		terms = append(terms, fmt.Sprintf("%s == %q", param, m))
	}
	switch parent {
	case "":
	case "true":
		terms = append(terms, param+` != "normal"`)
	default:
		terms = append(terms, fmt.Sprintf(`%s != "normal" && %s`, param, parent))
	}
	expr := strings.Join(terms, " || ")
	if param != v {
		return fmt.Sprintf("func(__w string) bool { return %s }(%s)", expr, v)
	}
	return "(" + expr + ")"
}

// isRepeatable reports whether a Go expression is a name or selector, which can
// be written several times without being evaluated several times.
func isRepeatable(s string) bool {
	for i, r := range s {
		if r != '_' && r != '.' && !('a' <= r && r <= 'z') && !('A' <= r && r <= 'Z') && (i == 0 || !('0' <= r && r <= '9')) {
			return false
		}
	}
	return s != ""
}

func orGo(a, b string) string {
	switch {
	case a == "" || b == "true":
		return b
	case b == "" || a == "true":
		return a
	}
	return "(" + a + " || " + b + ")"
}

// boolFlag is a bool field as a cascade flag.
func (vc *irViewContext) boolFlag(e ir.Expr) string {
	if v, ok := codegen.IRLiteralBool(e); ok {
		if v {
			return "true"
		}
		return ""
	}
	return vc.gc.EvalExpr(e)
}

// enumMember names the member an enum-valued prop holds: an *ir.Ident carrying
// it, whether the member was written bare or as `Weight.bold`. Mirrors
// extractJoinDir, which asks the same question of JoinDir.
func enumMember(e ir.Expr) string {
	if v, ok := e.(*ir.Ident); ok {
		return v.Member
	}
	s, _ := codegen.IRLiteralString(e)
	return s
}

// renderFlow emits one flow of rich text: the words appended in order, from
// the cascade its seed starts, then the block's look applied to the whole of
// it.
func (vc *irViewContext) renderFlow(n *ir.NodeInst, resultVar, look string) {
	saved := vc.gc
	defer func() { vc.gc = saved }()
	seed := vc.withSpanStyle(spanCascade{}, vc.spanStyleFields(codegen.NodeProp(saved.Ctx.Pkg, n, "seed"), resultVar+"Seed"))
	vc.line(`%s = ""`, resultVar)
	for _, child := range n.Children {
		vc.renderSpan(child, resultVar, seed)
	}
	if look != plainLook || vc.fits(n) {
		vc.line(`%s = %s`, resultVar, vc.render(n, look, resultVar))
	}
}

// spanStyleFields is a SpanStyle as a literal withSpanStyle reads field by
// field: e itself, or one reading each field off a local holding e's value.
func (vc *irViewContext) spanStyleFields(e ir.Expr, local string) ir.Expr {
	if e == nil {
		return nil
	}
	if _, ok := e.(*ir.StructLit); ok {
		return e
	}
	sd, ok := e.ExprType().Decl.In(vc.gc.Ctx.Pkg).(*ir.StructDef)
	if !ok || sd == nil {
		return nil
	}
	vc.line("%s := %s", local, vc.gc.EvalExpr(e))
	vc.line("_ = %s", local)
	vc.gc = vc.gc.WithLocal(local)
	held := &ir.Ident{Name: local, Type: e.ExprType()}
	lit := &ir.StructLit{Type: e.ExprType(), Def: ir.RefTo(sd)}
	for _, f := range sd.Fields {
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: f.Name, Value: &ir.Select{Type: f.Type, Operand: held, Field: f.Name}})
	}
	return lit
}

// renderSpan appends one span's words to the flow's accumulator, carrying the
// cascade down to the leaves.
//
// It is a walk of its own rather than a case in renderStmt because the cascade
// is what it carries: renderStmt hands each child a var of its own and joins
// the results, which is exactly the second render a flow cannot afford.
func (vc *irViewContext) renderSpan(stmt ir.Stmt, accVar string, c spanCascade) {
	switch s := stmt.(type) {
	case *ir.NodeInst:
		if btIntrinsic(vc.gc.Ctx.Pkg, s) != "Span" {
			// A span that is not the primitive: a recursive component in the
			// family, which nothing substitutes away. It renders its words
			// through the ordinary path, which is to say without the cascade.
			vc.renderSpanFallback(s, accVar)
			return
		}
		c = vc.withSpanStyle(c, codegen.NodeProp(vc.gc.Ctx.Pkg, s, "spanStyle"))
		if k := codegen.NodeProp(vc.gc.Ctx.Pkg, s, "kind"); k != nil {
			c = vc.withToken(c, k)
		}
		c = vc.withPaletteColor(c, codegen.NodeProp(vc.gc.Ctx.Pkg, s, "color"))
		if text := codegen.NodeProp(vc.gc.Ctx.Pkg, s, "text"); text != nil {
			vc.requireImport("fmt")
			words := fmt.Sprintf("fmt.Sprint(%s)", vc.gc.EvalExpr(text))
			if style := c.style(); style != "" {
				words = fmt.Sprintf("%s.Render(%s)", style, words)
			}
			vc.line(`%s += %s`, accVar, words)
		}
		for _, child := range s.Children {
			vc.renderSpan(child, accVar, c)
		}
	case *ir.If:
		if s.FromTernary {
			// The assignments a hoisted ternary makes, not spans.
			vc.emitIRStmt(s)
			return
		}
		vc.line("%s", vc.gc.IfHead(s, vc.gc.EvalExpr(s.Cond)))
		vc.indent++
		for _, child := range s.Body {
			vc.renderSpan(child, accVar, c)
		}
		vc.indent--
		if len(s.Else) > 0 {
			vc.line("%s", vc.gc.ElseHead())
			vc.indent++
			for _, child := range s.Else {
				vc.renderSpan(child, accVar, c)
			}
			vc.indent--
		}
		vc.line("%s", vc.gc.BlockEnd())
	case *ir.Match:
		if s.FromValue {
			vc.emitIRStmt(s)
			return
		}
		vc.line("%s", vc.gc.SwitchHead(&s.MatchArms))
		for i, arm := range s.Arms {
			vc.line("%s", vc.gc.SwitchCase(&s.MatchArms, i))
			vc.indent++
			for _, child := range arm.Body {
				vc.renderSpan(child, accVar, c)
			}
			vc.indent--
		}
		vc.line("%s", vc.gc.BlockEnd())
	case *ir.For:
		vc.renderSpanFor(s, accVar, c)
	case *ir.ErrorBoundary:
		for _, child := range s.Children {
			vc.renderSpan(child, accVar, c)
		}
	case *ir.SlotInst:
		fn, call := vc.slotCall(s, accVar)
		vc.line("if %s != nil {", fn)
		vc.indent++
		vc.line("%s += %s", accVar, call)
		vc.indent--
		if len(s.Children) > 0 {
			vc.line("} else {")
			vc.indent++
			for _, child := range s.Children {
				vc.renderSpan(child, accVar, c)
			}
			vc.indent--
		}
		vc.line("}")
	default:
		// Anything else in a flow renders nothing: an imperative statement a
		// lowering pass hoisted here has no words to contribute.
		vc.renderStmt(stmt, "")
	}
}

// renderSpanFor walks a loop inside a flow. The loop head is the Go driver's,
// as it is everywhere else; what differs is that each iteration appends to the
// one accumulator rather than to a slice that is joined afterwards.
func (vc *irViewContext) renderSpanFor(s *ir.For, accVar string, c spanCascade) {
	loopGC := vc.gc
	if s.Key != "" && s.Key != "_" {
		loopGC = loopGC.WithLocal(s.Key)
	}
	if s.Value != "" && s.Value != "_" {
		loopGC = loopGC.WithLocal(s.Value)
	}
	saved := vc.gc
	vc.gc = loopGC
	vc.line("%s", vc.gc.ForHead(s, vc.gc.EvalExpr(s.Iter)))
	vc.indent++
	for _, child := range s.Body {
		vc.renderSpan(child, accVar, c)
	}
	vc.indent--
	vc.line("%s", vc.gc.BlockEnd())
	vc.gc = saved
}

// renderSpanFallback renders a node in a flow that is not the Span primitive
// through the ordinary path and appends the string it produced.
func (vc *irViewContext) renderSpanFallback(n *ir.NodeInst, accVar string) {
	tmp := accVar + "Part"
	vc.line("var %s string", tmp)
	vc.renderNode(n, tmp)
	vc.line(`%s += %s`, accVar, tmp)
}
