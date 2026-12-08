package android

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// Rich text on Compose, which is the second target where the *host* resolves
// the cascade and the one it fits best.
//
// A Compose span is not a composable: it is a piece of an `AnnotatedString`
// *value*, built by a `buildAnnotatedString { … }` block. So this file looks
// like gtk4's and not like fyne's or bubbletea's -- a flow is one `Text` and a
// span is no widget at all -- and what it builds is a Kotlin expression.
//
// Nothing is flattened. A Compose `SpanStyle` leaves every field unset by
// default and overlapping styles merge in the order they were pushed, with an
// unset field leaving the enclosing one standing -- which is exactly what
// `markup.SpanStyle`'s `inherit` members mean. So `withStyle` nests the way
// `bold { italic { … } }` nests and Compose does the resolving.
//
// `textDecoration` is the one field that does not work that way, and the only
// thing carried down this walk. Compose applies a decoration as a single span
// setting both of the paint's flags, so an inner run naming LineThrough turns
// the enclosing underline *off* rather than adding to it. A run therefore
// writes the whole set it has accumulated, not just its own.
//
// The tree is read straight off the `ir.NodeInst` children, because android is
// a RenderModel target and that is what its emitter walks. gtk4 needs a
// package-wide pre-pass only because it reads lowered CreateNode statements,
// where a reactive splice assigns a prop in a scope that never saw the flow.
// Reactivity costs nothing here for the same reason bubbletea's does: Compose
// re-renders from state, so the flow is rebuilt with the rest of the screen.

const (
	flowTag = "Flow"
	spanTag = "Span"
)

// decoration is the underline and strikethrough a run has been told about by
// the flow it sits in and every span between. Each is a Kotlin Boolean
// expression, "" for off and "true" for on.
type decoration struct{ underline, strike string }

func orBool(a, b string) string {
	switch {
	case a == "" || b == "true":
		return b
	case b == "" || a == "true":
		return a
	}
	return "(" + a + " || " + b + ")"
}

// textDecoration renders the accumulated set as the Compose value, or "" for
// no decoration at all.
// textDecoration is the set as Compose writes it; name is what the file calls
// TextDecoration.
func (d decoration) textDecoration(name string) string {
	type line struct{ on, value string }
	lines := []line{{d.underline, name + ".Underline"}, {d.strike, name + ".LineThrough"}}
	var fixed, terms []string
	for _, l := range lines {
		switch l.on {
		case "":
		case "true":
			fixed = append(fixed, l.value)
			terms = append(terms, l.value)
		default:
			terms = append(terms, fmt.Sprintf("if (%s) %s else null", l.on, l.value))
		}
	}
	switch {
	case len(terms) == 0:
		return ""
	case len(terms) > len(fixed):
		return name + ".combine(listOfNotNull(" + strings.Join(terms, ", ") + "))"
	case len(fixed) == 1:
		return fixed[0]
	}
	return name + ".combine(listOf(" + strings.Join(fixed, ", ") + "))"
}

// renderFlow emits one flow of rich text as the single `Text` it is.
//
// The `AnnotatedString` is built from the span tree, which no prop can carry,
// so this tag is answered before renderIntrinsic reads the declaration. The
// two Styles are still the declaration's and still go through the paths every
// other node's do: `modifier` is the box the flow sits in, `style` the
// typography its words start from -- which is the seed every other target has
// to apply itself and Compose inherits from the `Text`.
func (cc *irComposeContext) renderFlow(n *ir.NodeInst, comp *ir.Component) {
	build := cc.kc.Name(ktBuildAnnotated)
	body := cc.renderAnnotated(n.Children)
	args := []string{"text = " + build + " {\n" + body + strings.Repeat("    ", cc.indent) + "}"}
	args = append(args, "modifier = "+cc.intrinsicModifier(n))
	if ts := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "style"); ts != nil {
		args = append(args, "style = "+cc.kc.EvalExpr(ts))
	}
	cc.line("%s(%s)", cc.kc.Name(ktText), strings.Join(args, ", "))
}

// renderAnnotated renders the spans of a flow into a buffer of their own, one
// level in. Mirrors renderNested, which does the same for a Compose slot.
func (cc *irComposeContext) renderAnnotated(stmts []ir.Stmt) string {
	savedBuf, savedRoot, savedTagged := cc.buf, cc.atRoot, cc.rootTagged
	cc.buf, cc.atRoot, cc.rootTagged = &strings.Builder{}, false, false
	cc.indent++
	for _, stmt := range stmts {
		cc.renderSpan(stmt, decoration{})
	}
	cc.indent--
	body := cc.buf.String()
	cc.buf, cc.atRoot, cc.rootTagged = savedBuf, savedRoot, savedTagged
	return body
}

// renderSpan emits one span into the builder block.
//
// A walk of its own rather than a case in renderStmt, for the reason
// bubbletea's has one: what it carries is the decoration set, and renderStmt
// hands each child a composable rather than a piece of a value.
func (cc *irComposeContext) renderSpan(stmt ir.Stmt, dec decoration) {
	switch s := stmt.(type) {
	case *ir.NodeInst:
		if _, tag := composeIntrinsic(cc.kc.Ctx.Pkg, s); tag != spanTag {
			// A span that is not the primitive: a recursive component in the
			// family, which nothing substitutes away. There is no composable
			// to call from inside a builder block, so what it says is lost --
			// the same limit fyne and bubbletea reach through their own
			// fallbacks, stated here by rendering nothing.
			return
		}
		cc.renderSpanPrimitive(s, dec)
	case *ir.If:
		cc.line("%s", cc.kc.IfHead(s, cc.kc.EvalExpr(s.Cond)))
		cc.indent++
		for _, child := range s.Body {
			cc.renderSpan(child, dec)
		}
		cc.indent--
		if len(s.Else) > 0 {
			cc.line("%s", cc.kc.ElseHead())
			cc.indent++
			for _, child := range s.Else {
				cc.renderSpan(child, dec)
			}
			cc.indent--
		}
		cc.line("%s", cc.kc.BlockEnd())
	case *ir.Match:
		cc.renderWhen(s, func(arm []ir.Stmt) {
			for _, child := range arm {
				cc.renderSpan(child, dec)
			}
		})
	case *ir.For:
		cc.renderSpanFor(s, dec)
	case *ir.ErrorBoundary:
		for _, child := range s.Children {
			cc.renderSpan(child, dec)
		}
	}
	// Anything else contributes no words: an imperative statement a lowering
	// pass hoisted into the flow has nothing to append.
}

// renderSpanPrimitive emits the Span primitive: its link, then its style, then
// its words and the spans written inside it.
//
// The link is outside the style because that is the order the two nest in:
// `withLink` marks the range and `withStyle` colors it, and the underline this
// platform's `link` override asks for is a style like any other.
func (cc *irComposeContext) renderSpanPrimitive(n *ir.NodeInst, dec decoration) {
	closes := 0
	if href := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "href"); href != nil {
		if h := cc.kc.EvalExpr(href); h != "" && h != `""` {
			cc.line("%s(%s.Url(%s)) {", cc.kc.Name(ktWithLink), cc.kc.Name(ktLinkAnnotation), h)
			cc.indent++
			closes++
		}
	}
	style, dec := cc.spanStyleExpr(n, dec)
	if style != "" {
		cc.line("%s(%s) {", cc.kc.Name(ktWithStyle), style)
		cc.indent++
		closes++
	}
	if text := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "text"); text != nil {
		cc.line("append(%s)", cc.kc.EvalExpr(text))
	}
	for _, child := range n.Children {
		cc.renderSpan(child, dec)
	}
	for range closes {
		cc.indent--
		cc.line("}")
	}
}

// renderSpanFor walks a loop inside a flow. The head is the Kotlin driver's,
// as it is everywhere else; what differs is that the body appends to the one
// builder rather than emitting composables.
func (cc *irComposeContext) renderSpanFor(s *ir.For, dec decoration) {
	loopKC := cc.kc
	if s.Key != "" && s.Key != "_" {
		loopKC = loopKC.WithLocal(s.Key)
	}
	if s.Value != "" && s.Value != "_" {
		loopKC = loopKC.WithLocal(s.Value)
	}
	saved := cc.kc
	cc.kc = loopKC
	cc.line("%s", cc.kc.ForHead(s, cc.kc.EvalExpr(s.Iter)))
	cc.indent++
	for _, child := range s.Body {
		cc.renderSpan(child, dec)
	}
	cc.indent--
	cc.line("%s", cc.kc.BlockEnd())
	cc.kc = saved
}

// spanStyleExpr is what one run says about its own words, as the Compose
// `SpanStyle` to push around them, and the decoration set its children inherit.
//
// Read off the `*ir.StructLit` rather than asked of the prop: which fields a
// `SpanStyle` literal set is a question about the literal, and a prop is
// opaque to the `if` that would ask it. A field the run left alone contributes
// nothing, which is what lets Compose merge the nesting.
func (cc *irComposeContext) spanStyleExpr(n *ir.NodeInst, dec decoration) (string, decoration) {
	var parts []string
	themed := cc.tokenColor(codegen.NodeProp(cc.kc.Ctx.Pkg, n, "kind"))
	// A palette the program set wins over the scheme's role, and the unset
	// color is the palette saying nothing -- at run time too, where the role
	// is what `let` falls back to.
	switch pal := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "color"); {
	case pal == nil || codegen.SpanStyleUnsetColor(pal):
		if themed != "" {
			parts = append(parts, "color = "+themed)
		}
	case codegen.SpanStyleKnownColor(pal):
		parts = append(parts, "color = "+cc.colorExpr(pal))
	default:
		color := composeColor(cc.kc)
		if themed == "" {
			themed = color + ".Unspecified"
		}
		parts = append(parts, fmt.Sprintf("color = (%s).let { if (it.a == 0.toUByte()) %s else %s(%s) }", cc.kc.EvalExpr(pal), themed, color, channelsInt))
	}
	own := decoration{}
	sl, _ := codegen.NodeProp(cc.kc.Ctx.Pkg, n, "spanStyle").(*ir.StructLit)
	if sl != nil {
		for _, f := range sl.Fields {
			switch f.Name {
			case "color":
				if codegen.SpanStyleUnsetColor(f.Value) {
					continue
				}
				parts = append(parts, "color = "+cc.spanColorExpr(f.Value))
			case "fontSize":
				if _, isLit := f.Value.(*ir.Literal); !isLit {
					// 0px is the declaration's "unset", which a read of state can
					// arrive at too, and 0.sp would draw the words at no size.
					parts = append(parts, fmt.Sprintf("fontSize = (%s).let { if (it > 0) %s else %s.Unspecified }", cc.styleValue(f.Value), sp(cc.kc, "it"), cc.kc.Name(ktTextUnit)))
				} else if v := cc.styleValue(f.Value); v != "" && v != "0" && v != "0.0" {
					parts = append(parts, "fontSize = "+sp(cc.kc, v))
				}
			case "fontFamily":
				if s, ok := codegen.IRLiteralString(f.Value); ok && s != "" {
					parts = append(parts, "fontFamily = "+fontFamilyExpr(cc.kc, s))
				}
			case "fontWeight":
				if w := cc.composeEnum(f.Value, ktFontWeight, composeWeight); w != "" {
					parts = append(parts, "fontWeight = "+w)
				}
			case "fontStyle":
				if st := cc.composeEnum(f.Value, ktFontStyle, composeSlant); st != "" {
					parts = append(parts, "fontStyle = "+st)
				}
			case "underline":
				own.underline = cc.boolFlag(f.Value)
			case "strike":
				own.strike = cc.boolFlag(f.Value)
			}
		}
	}
	// A run that names a decoration writes the whole accumulated set, since
	// the one it names would otherwise turn the enclosing one off; a run that
	// names none writes nothing and leaves the enclosing span's standing.
	if own.underline != "" || own.strike != "" {
		dec.underline = orBool(dec.underline, own.underline)
		dec.strike = orBool(dec.strike, own.strike)
		parts = append(parts, "textDecoration = "+dec.textDecoration(cc.kc.Name(ktTextDecoration)))
	}
	if len(parts) == 0 {
		return "", dec
	}
	return cc.kc.Name(ktSpanStyle) + "(" + strings.Join(parts, ", ") + ")", dec
}

// fontFamilyExpr is a face name as Compose spells one. Only the generic
// families are names Compose has: anything else is a font resource an
// application registers, which SNGL has no way to name yet, so it falls back
// to the default rather than to a lookup that would not compile.
func fontFamilyExpr(kc *kotlin.KtIRContext, name string) string {
	member := "Default"
	switch name {
	case "monospace":
		member = "Monospace"
	case "serif":
		member = "Serif"
	case "sans-serif":
		member = "SansSerif"
	case "cursive":
		member = "Cursive"
	}
	return kc.Name(ktFontFamily) + "." + member
}

// composeWeight maps a markup.Weight to the FontWeight member, or "" for the
// `inherit` that leaves the enclosing run's alone.
func composeWeight(member string) string {
	switch member {
	case "normal":
		return "Normal"
	case "bold":
		return "Bold"
	case "lighter":
		return "Light"
	case "bolder":
		return "ExtraBold"
	}
	return ""
}

// composeSlant maps a markup.Slant. Compose has upright and italic and no
// third face, so `oblique` is italic -- which is what a font without a true
// italic is synthesized into anyway.
func composeSlant(member string) string {
	switch member {
	case "normal":
		return "Normal"
	case "italic", "oblique":
		return "Italic"
	}
	return ""
}

// tokenColors is what a `markup.Token` looks like on this host: a role in the
// Material color scheme, which is the answer fyne gives in its own vocabulary
// and the better half of the family's "a kind is answered by whoever is
// drawing". An application that themes its app themes its code samples with
// it, light and dark come out right without this compiler naming a value, and
// every role is a color Material guarantees reads against the surface it is
// drawn on.
//
// What a scheme does not have is seven hues. Three accents, an error color and
// two muted roles is the vocabulary, so the kinds are grouped by what they
// are: a keyword is the primary accent, the names of things share the
// secondary, the literals share the tertiary, and a comment is
// onSurfaceVariant -- which is the one mapping that is exactly right, a
// comment being what a reader is meant to scan past.
//
// Four kinds are absent and render in the flow's own color, as they do on
// every other target: `variable`, `operator`, `punctuation` and `plain`.
var tokenColors = map[string]string{
	"keyword":  "primary",
	"function": "secondary",
	"type":     "secondary",
	"string":   "tertiary",
	"constant": "tertiary",
	"number":   "tertiary",
	"comment":  "onSurfaceVariant",
}

// tokenColor is the scheme role a token's kind draws in, or "" for none. A
// kind read at run time is a `when` over the enum, Unspecified for a kind
// with no role, which leaves the enclosing span's color standing as a
// literal kind with none does.
func (cc *irComposeContext) tokenColor(kind ir.Expr) string {
	if kind == nil {
		return ""
	}
	scheme := cc.kc.Name(ktMaterialTheme) + ".colorScheme."
	if m := enumMember(kind); m != "" {
		if role, ok := tokenColors[m]; ok {
			return scheme + role
		}
		return ""
	}
	ed, ok := kind.ExprType().Decl.In(cc.kc.Ctx.Pkg).(*ir.EnumDef)
	if !ok || ed == nil {
		return ""
	}
	var roles []string
	members := map[string][]string{}
	for _, m := range ed.Members {
		role, ok := tokenColors[m.Name]
		if !ok {
			continue
		}
		if _, seen := members[role]; !seen {
			roles = append(roles, role)
		}
		members[role] = append(members[role], cc.kc.EvalExpr(&ir.Ident{Member: m.Name, Type: kind.ExprType()}))
	}
	arms := make([]string, 0, len(roles)+1)
	for _, role := range roles {
		arms = append(arms, strings.Join(members[role], ", ")+" -> "+scheme+role)
	}
	arms = append(arms, "else -> "+composeColor(cc.kc)+".Unspecified")
	return fmt.Sprintf("when (%s) { %s }", cc.kc.EvalExpr(kind), strings.Join(arms, "; "))
}

// enumMember names the member an enum-valued prop holds: an *ir.Ident carrying
// it, whether the member was written bare or as `Weight.bold`.
func enumMember(e ir.Expr) string {
	if v, ok := e.(*ir.Ident); ok {
		return v.Member
	}
	s, _ := codegen.IRLiteralString(e)
	return s
}

// boolFlag is a Bool field as a decoration expression: "" for a literal false,
// "true" for a literal true, and the Kotlin expression when it reads state.
func (cc *irComposeContext) boolFlag(e ir.Expr) string {
	if v, ok := codegen.IRLiteralBool(e); ok {
		if v {
			return "true"
		}
		return ""
	}
	return cc.kc.EvalExpr(e)
}

// composeEnum is an enum-valued style field as the Compose value toCompose
// maps its members to, or "" when it says nothing.
//
// A value that reads state is a ternary here -- Kotlin keeps them -- and each
// branch is mapped rather than the whole evaluated: the stdlib's enums are not
// declared on this target, and `FontWeight` is Compose's own name. A member
// the mapping has no answer for is `null` inside a branch, which is what an
// `inherit` means to a SpanStyle.
func (cc *irComposeContext) composeEnum(e ir.Expr, typ string, toCompose func(string) string) string {
	t, ok := e.(*ir.Ternary)
	if !ok {
		if m := toCompose(enumMember(e)); m != "" {
			return cc.kc.Name(typ) + "." + m
		}
		return ""
	}
	then, els := cc.composeEnum(t.Then, typ, toCompose), cc.composeEnum(t.Else, typ, toCompose)
	if then == "" && els == "" {
		return ""
	}
	if then == "" {
		then = "null"
	}
	if els == "" {
		els = "null"
	}
	return fmt.Sprintf("(if (%s) %s else %s)", cc.kc.EvalExpr(t.Cond), then, els)
}

// spanColorExpr is colorExpr for a run, where a branch holding the unset color
// is the run saying nothing -- the enclosing color, not a transparent one.
func (cc *irComposeContext) spanColorExpr(e ir.Expr) string {
	if t, ok := e.(*ir.Ternary); ok {
		return fmt.Sprintf("(if (%s) %s else %s)", cc.kc.EvalExpr(t.Cond), cc.spanColorExpr(t.Then), cc.spanColorExpr(t.Else))
	}
	if codegen.SpanStyleUnsetColor(e) {
		return composeColor(cc.kc) + ".Unspecified"
	}
	return cc.colorExpr(e)
}
