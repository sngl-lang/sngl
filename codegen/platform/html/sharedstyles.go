package html

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// minStyled is how many elements of one style are worth a class of their own.
const minStyled = 3

// styledElem is an element whose style attribute a class could hold.
type styledElem struct {
	id, css string
}

func styleMark(i int) string { return fmt.Sprintf("\x01style%d\x01", i) }

// styleAttr is the style attribute of n, or a mark for one shareStyles
// writes once every element's is known.
func (g *htmlGen) styleAttr(id string, n *ir.NodeInst, props map[string]ir.Expr, tag, css string) string {
	attr := fmt.Sprintf(" style=\"%s\"", css)
	if !g.sharesStyles || tag == "img" || !strings.Contains(css, ";") || strings.ContainsAny(css, "&<{}\\") {
		return attr
	}
	if props["class"] != nil {
		return attr
	}
	style := codegen.NodeProp(g.pkg, n, "style")
	if style != nil {
		if _, known := declarationsOf(style); !known {
			return attr
		}
		if _, writes := splitStyle(style); len(writes) > 0 {
			return attr
		}
	}
	if span := codegen.NodeProp(g.pkg, n, spanStyleProp); span != nil && codegen.IRIsReactive(span) {
		return attr
	}
	g.styled = append(g.styled, styledElem{id: id, css: css})
	return styleMark(len(g.styled) - 1)
}

// noteRestyled records that the script writes an element's style or class
// whole, which would leave a class's declarations standing or take them away.
func (g *htmlGen) noteRestyled(node ir.Expr) {
	if id, ok := node.(*ir.Ident); ok {
		if g.restyled == nil {
			g.restyled = map[string]bool{}
		}
		g.restyled[id.Name] = true
	}
}

// shareStyles writes each mark in page: a class, whose rule it registers
// after every other, for a style several elements have, and the attribute
// for the rest. A page with a stylesheet of the program's keeps every
// attribute, since a rule there might outrank a class and never one.
func (g *htmlGen) shareStyles(page, script string) string {
	own := g.stylesheet == ""
	_, body, _ := strings.Cut(page, "<body>")
	for _, sheet := range []string{"<link", "<style", `createElement("style")`, `createElement("link")`} {
		if strings.Contains(script, sheet) || strings.Contains(body, sheet) {
			own = false
		}
	}
	uses := map[string]int{}
	for _, e := range g.styled {
		if own && !g.restyled[e.id] {
			uses[e.css]++
		}
	}
	class := map[string]string{}
	marks := make([]string, 0, 2*len(g.styled))
	for i, e := range g.styled {
		attr := fmt.Sprintf(" style=\"%s\"", e.css)
		if uses[e.css] >= minStyled && !g.restyled[e.id] {
			if class[e.css] == "" {
				name := fmt.Sprintf("style%d", len(class)+1)
				class[e.css] = name
				g.AddStyle(fmt.Sprintf(".%s { %s; }", name, strings.ReplaceAll(e.css, ";", "; ")))
			}
			attr = fmt.Sprintf(" class=%q", class[e.css])
		}
		marks = append(marks, styleMark(i), attr)
	}
	return strings.NewReplacer(marks...).Replace(page)
}
