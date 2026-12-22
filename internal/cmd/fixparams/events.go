package main

import (
	"fmt"
	"os"

	"duckfam.us/sngl/internal/parser"
)

var onlyEvents bool

// head is a component declaration as its tokens show it: the parameter list
// between open and close, and the body between start and end, where it has
// one. A declaration of the old syntax does not parse, so it is read lexically.
type head struct {
	name        string
	override    bool
	open, close int
	start, end  int
}

func code(toks []parser.Token) []parser.Token {
	var out []parser.Token
	for _, t := range toks {
		switch t.Type {
		case parser.LINE_COMMENT, parser.BLOCK_COMMENT, parser.SEMICOLON:
		default:
			out = append(out, t)
		}
	}
	return out
}

// closing is the index of the token closing the bracket at i, len(toks) where
// nothing does.
func closing(toks []parser.Token, i int) int {
	depth := 0
	for ; i < len(toks); i++ {
		switch toks[i].Type {
		case parser.LPAREN, parser.LBRACE, parser.LBRACKET, parser.ATTR_OPEN:
			depth++
		case parser.RPAREN, parser.RBRACE, parser.RBRACKET:
			if depth--; depth == 0 {
				return i
			}
		}
	}
	return i
}

func heads(toks []parser.Token) []head {
	var out []head
	for i := 0; i+2 < len(toks); i++ {
		if toks[i].Type != parser.KW_COMPONENT || toks[i+1].Type != parser.IDENT {
			continue
		}
		h := head{name: toks[i+1].Literal}
		j := i + 2
		for j+1 < len(toks) && toks[j].Type == parser.DOT {
			h.name = toks[j+1].Literal
			j += 2
		}
		if j < len(toks) && toks[j].Type == parser.LBRACKET {
			end := closing(toks, j)
			// `[html.platform]` names a target, `[T any]` declares a type.
			h.override = end == j+2 || end == j+4 && toks[j+2].Type == parser.DOT
			j = end + 1
		}
		if j >= len(toks) || toks[j].Type != parser.LPAREN {
			continue
		}
		h.open, h.close = j, closing(toks, j)
		for k := h.close + 1; k < len(toks) && k < h.close+8; k++ {
			if toks[k].Type == parser.LBRACE {
				h.start, h.end = k, closing(toks, k)
				break
			}
			if toks[k].Type == parser.KW_COMPONENT || toks[k].Type == parser.KW_FUNC {
				break
			}
		}
		if h.close < len(toks) {
			out = append(out, h)
		}
	}
	return out
}

// each calls f with the index of every `@` in h that declares an event, or
// selects one.
func (h head) each(toks []parser.Token, f func(i int)) {
	depth := 0
	for i := h.open; i < h.close; i++ {
		switch toks[i].Type {
		case parser.LPAREN, parser.LBRACE, parser.LBRACKET, parser.ATTR_OPEN:
			depth++
		case parser.RPAREN, parser.RBRACE, parser.RBRACKET:
			depth--
		case parser.AT:
			if depth == 1 && toks[i+1].Type == parser.IDENT {
				f(i)
			}
		}
	}
}

// declareEvents rewrites `@name(a A)` in a component's parameters to
// `name func(a A) = null`, and in an override's to `name`.
func declareEvents(path, src string) string {
	all, _ := parser.Tokenize(src)
	toks, lines := code(all), lineStarts(src)
	var edits []edit
	for _, h := range heads(toks) {
		h.each(toks, func(i int) {
			at := offset(src, lines, toks[i])
			edits = append(edits, edit{at, at + 1, ""})
			if h.override {
				return
			}
			name := offset(src, lines, toks[i+1]) + len(toks[i+1].Literal)
			if toks[i+2].Type != parser.LPAREN {
				edits = append(edits, edit{name, name, " func() = null"})
				return
			}
			end := offset(src, lines, toks[closing(toks, i+2)]) + 1
			edits = append(edits, edit{name, name, " func"}, edit{end, end, " = null"})
		})
	}
	return apply(src, edits)
}

func (d *decls) addEvents(src string) {
	all, _ := parser.Tokenize(src)
	toks := code(all)
	for _, h := range heads(toks) {
		if h.override {
			continue
		}
		h.each(toks, func(i int) {
			n := 0
			if toks[i+2].Type == parser.LPAREN {
				end := closing(toks, i+2)
				depth := 0
				for j := i + 3; j < end; j++ {
					switch toks[j].Type {
					case parser.LPAREN, parser.LBRACKET, parser.LBRACE:
						depth++
					case parser.RPAREN, parser.RBRACKET, parser.RBRACE:
						depth--
					case parser.COMMA:
						if depth == 0 && j+1 < end {
							n++
						}
					}
				}
				if end > i+3 {
					n++
				}
			}
			if d.events[h.name] == nil {
				d.events[h.name] = map[string]int{}
			}
			d.events[h.name][toks[i+1].Literal] = n
		})
	}
}

// forwardEvents rewrites `@host { name() }`, where name is an event of the
// component that passes something, to `host=name`.
func forwardEvents(path, src string) string {
	all, _ := parser.Tokenize(src)
	toks, lines := code(all), lineStarts(src)
	own := newDecls()
	own.addEvents(src)
	var edits []edit
	done := map[int]bool{}
	for _, h := range heads(toks) {
		events := own.events[h.name]
		for _, d := range []*decls{around, library} {
			if events == nil {
				events = d.events[h.name]
			}
		}
		if events == nil || h.end == 0 {
			continue
		}
		for i := h.start; i+2 < h.end; i++ {
			if toks[i].Type != parser.IDENT || events[toks[i].Literal] == 0 || done[i] ||
				toks[i+1].Type != parser.LPAREN || toks[i+2].Type != parser.RPAREN || toks[i-1].Type == parser.DOT {
				continue
			}
			done[i] = true
			at := -1
			if toks[i-1].Type == parser.LBRACE && toks[i+3].Type == parser.RBRACE {
				j := i - 2
				if toks[j].Type == parser.RPAREN {
					for j > h.start && toks[j].Type != parser.LPAREN {
						j--
					}
					j--
				}
				if toks[j].Type == parser.IDENT && toks[j-1].Type == parser.AT {
					at = j
				}
			}
			if at < 0 {
				fmt.Fprintf(os.Stderr, "%s:%d: %s() forwards from more than its own handler\n", path, toks[i].Line, toks[i].Literal)
				continue
			}
			edits = append(edits, edit{offset(src, lines, toks[at-1]), offset(src, lines, toks[i+3]) + 1, toks[at].Literal + "=" + toks[i].Literal})
		}
	}
	return apply(src, edits)
}
