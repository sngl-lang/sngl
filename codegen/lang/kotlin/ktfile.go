package kotlin

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Format is src laid out by its brackets at four spaces a level, less the
// parentheses an expression rendered on its own wrote and its surroundings
// make redundant, the `!!` and casts a test already answers, and the var of
// what is never assigned again. A file whose brackets do not pair is returned as it is.
func Format(src string) string {
	toks, ok := scanKotlin(src)
	if !ok {
		return src
	}
	settleLocals(toks)
	dropAsserts(toks)
	typeLiterals(toks)
	dropEmptyChains(toks)
	dropParens(toks)
	return layOut(toks)
}

type ktKind uint8

const (
	ktName ktKind = iota
	ktValue
	ktOp
	ktSpace
	ktNewline
	ktComment
)

type ktToken struct {
	text string
	// pair is the index of the bracket this one opens or closes with.
	pair    int
	kind    ktKind
	dropped bool
}

// ktOps are the operators longer than a character, longest first.
var ktOps = []string{
	"===", "!==", "..<", "->", "?.", "?:", "!!", "::", "..", "==", "!=", "<=", ">=", "&&", "||",
	"++", "--", "+=", "-=", "*=", "/=", "%=",
}

// scanKotlin is src in tokens, a string literal one of them with whatever its
// templates hold. It answers false where a bracket or a literal is left open.
func scanKotlin(src string) ([]ktToken, bool) {
	toks := make([]ktToken, 0, len(src)/3)
	var open []int
	for i := 0; i < len(src); {
		start, kind := i, ktOp
		switch c := src[i]; {
		case c == '\n':
			kind, i = ktNewline, i+1
		case c == ' ' || c == '\t' || c == '\r':
			for kind = ktSpace; i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r'); i++ {
			}
		case strings.HasPrefix(src[i:], "//"):
			kind = ktComment
			if n := strings.IndexByte(src[i:], '\n'); n >= 0 {
				i += n
			} else {
				i = len(src)
			}
		case strings.HasPrefix(src[i:], "/*"):
			kind = ktComment
			n := strings.Index(src[i:], "*/")
			if n < 0 {
				return nil, false
			}
			i += n + 2
		case c == '"' || c == '\'' || c == '`':
			kind = ktValue
			if c == '`' {
				kind = ktName
			}
			i = literalEnd(src, i)
			if i < 0 {
				return nil, false
			}
		case c >= '0' && c <= '9':
			kind = ktValue
			for i < len(src) && (isKtWord(rune(src[i])) || src[i] == '.' && i+1 < len(src) && src[i+1] >= '0' && src[i+1] <= '9') {
				i++
			}
		default:
			r, size := utf8.DecodeRuneInString(src[i:])
			if isKtWord(r) {
				kind = ktName
				for i < len(src) && isKtWord(r) {
					i += size
					r, size = utf8.DecodeRuneInString(src[i:])
				}
				break
			}
			i += size
			for _, op := range ktOps {
				if strings.HasPrefix(src[start:], op) {
					i = start + len(op)
					break
				}
			}
		}
		tok := ktToken{kind: kind, text: src[start:i], pair: -1}
		if kind == ktOp {
			switch tok.text {
			case "(", "[", "{":
				open = append(open, len(toks))
			case ")", "]", "}":
				if len(open) == 0 {
					return nil, false
				}
				tok.pair = open[len(open)-1]
				if toks[tok.pair].text+tok.text != "()" && toks[tok.pair].text+tok.text != "[]" && toks[tok.pair].text+tok.text != "{}" {
					return nil, false
				}
				toks[tok.pair].pair = len(toks)
				open = open[:len(open)-1]
			}
		}
		toks = append(toks, tok)
	}
	return toks, len(open) == 0
}

func isKtWord(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// literalEnd is where the literal opening at i ends, or -1.
func literalEnd(src string, i int) int {
	if strings.HasPrefix(src[i:], `"""`) {
		for j := i + 3; j < len(src); j++ {
			switch {
			case strings.HasPrefix(src[j:], `"""`):
				for j += 3; j < len(src) && src[j] == '"'; j++ {
				}
				return j
			case strings.HasPrefix(src[j:], "${"):
				if j = templateEnd(src, j+2); j < 0 {
					return -1
				}
			}
		}
		return -1
	}
	quote := src[i]
	for j := i + 1; j < len(src); j++ {
		switch {
		case src[j] == '\n':
			return -1
		case src[j] == '\\' && quote != '`':
			j++
		case src[j] == quote:
			return j + 1
		case quote == '"' && strings.HasPrefix(src[j:], "${"):
			if j = templateEnd(src, j+2); j < 0 {
				return -1
			}
		}
	}
	return -1
}

// templateEnd is where the brace closing the template whose code starts at i
// stands, or -1.
func templateEnd(src string, i int) int {
	for depth := 1; i < len(src); i++ {
		switch src[i] {
		case '{':
			depth++
		case '}':
			if depth--; depth == 0 {
				return i
			}
		case '"', '\'', '`':
			end := literalEnd(src, i)
			if end < 0 {
				return -1
			}
			i = end - 1
		}
	}
	return -1
}

// Kotlin's precedences, loosest first.
const (
	precWhole = iota
	precLambda
	precOr
	precAnd
	precEqual
	precCompare
	precNamed
	precElvis
	precInfix
	precRange
	precAdd
	precMul
	precAs
	precPrefix
	precPostfix
	// precNone is no expression's place.
	precNone
)

var ktPrec = map[string]int{
	"||": precOr, "&&": precAnd, "==": precEqual, "!=": precEqual, "===": precEqual, "!==": precEqual,
	"<": precCompare, ">": precCompare, "<=": precCompare, ">=": precCompare,
	"in": precNamed, "is": precNamed, "?:": precElvis, "..": precRange, "..<": precRange,
	"+": precAdd, "-": precAdd, "*": precMul, "/": precMul, "%": precMul, "as": precAs,
}

// ktStatementWords open what is no operand: the parentheses after one are its
// own, and an expression holding one runs as far as it can.
var ktStatementWords = map[string]bool{
	"if": true, "else": true, "when": true, "while": true, "for": true, "do": true, "try": true, "catch": true, "finally": true,
	"return": true, "throw": true, "fun": true, "object": true, "val": true, "var": true, "suspend": true, "class": true,
}

// dropEmptyChains writes `Modifier.then(m)`, a chain begun with nothing, as m.
func dropEmptyChains(toks []ktToken) {
	for i := range toks {
		if toks[i].text != "Modifier" || i+3 >= len(toks) || toks[i+1].text != "." || toks[i+2].text != "then" || toks[i+3].text != "(" {
			continue
		}
		if prev, _ := neighbour(toks, i, -1); prev < 0 || toks[prev].text != "=" && toks[prev].text != "(" && toks[prev].text != "else" {
			continue
		}
		for j := i; j < i+3; j++ {
			toks[j].dropped = true
		}
	}
}

func dropParens(toks []ktToken) {
	for closing := range toks {
		opening := toks[closing].pair
		if toks[closing].text != ")" || opening < 0 || !redundantKtParens(toks, opening, closing) {
			continue
		}
		toks[opening].dropped, toks[closing].dropped = true, true
	}
}

func redundantKtParens(toks []ktToken, opening, closing int) bool {
	// A type argument list closes against the call it is for.
	if opening > 0 && toks[opening-1].text == ">" {
		return false
	}
	// Braces after either are a block's, not a lambda's.
	if prev, _ := neighbour(toks, opening, -1); prev >= 0 && (toks[prev].text == "else" || toks[prev].text == "->") {
		if first, _ := neighbour(toks, opening, 1); toks[first].text == "{" {
			return false
		}
	}
	inLines := true
	for i := opening - 1; i >= 0; i-- {
		if toks[i].pair > closing && !toks[i].dropped {
			inLines = toks[i].text == "{"
			break
		}
	}
	inner, ok := looseness(toks, opening, closing, inLines)
	if !ok {
		return false
	}
	// A `when` arm's test, which begins its line or its place on one, where a
	// function type's parameters -- `(List<Int>) -> Unit` -- do not; bare parentheses there may
	// be a lambda's destructured parameter.
	if next, _ := neighbour(toks, closing, 1); next >= 0 && toks[next].text == "->" {
		prev, begins := neighbour(toks, opening, -1)
		begins = begins || prev >= 0 && (toks[prev].text == "{" || toks[prev].text == ";")
		return begins && inner != precPostfix
	}
	before, startsLine := precBefore(toks, opening, inLines)
	if startsLine && inner != precPostfix {
		return false
	}
	after := precAfter(toks, closing, inLines)
	if before == precNone || after == precNone {
		return false
	}
	if next, _ := neighbour(toks, closing, 1); inner == precAs && next >= 0 && toks[next].text == "<" {
		return false
	}
	// Kotlin reads `f(a < b, c > (d))` as a call with type arguments.
	if next, _ := neighbour(toks, closing, 1); inner == precCompare && next >= 0 && toks[next].text == "," {
		return false
	}
	leftmost := after < inner
	switch after {
	case precOr, precAnd, precAdd, precMul, precPostfix:
		leftmost = after <= inner
	}
	if before >= inner || !leftmost {
		return false
	}
	// `(a ?: b) == c` reads worse bare.
	return inner >= precAdd || max(before, after) <= precAnd
}

// looseness is the precedence of the loosest operator between the two
// parentheses that no bracket holds, and false where they do more than group.
func looseness(toks []ktToken, opening, closing int, inLines bool) (int, bool) {
	loosest, empty := precPostfix, true
	operand := false
	for i := opening + 1; i < closing; i++ {
		t := toks[i]
		if t.dropped || t.kind == ktSpace {
			continue
		}
		switch {
		case t.kind == ktNewline:
			if inLines {
				return 0, false
			}
			continue
		case t.kind == ktComment || t.text == "," || t.text == "=" || t.text == ":" || t.text == ";" || t.text == "@":
			return 0, false
		case t.pair > i:
			if t.text == "(" && !operand && holdsTopLevel(toks, i, ",") {
				loosest = min(loosest, precLambda)
			}
			i, operand = t.pair, true
		case ktStatementWords[t.text] || t.text == "->":
			loosest, operand = min(loosest, precLambda), false
		case ktPrec[t.text] != 0:
			p := ktPrec[t.text]
			if !operand {
				p = precPrefix
			}
			loosest, operand = min(loosest, p), false
		case t.text == "!":
			loosest, operand = min(loosest, precPrefix), false
		case t.text == "." || t.text == "?." || t.text == "::":
			operand = false
		case t.text == "!!":
		case t.kind == ktName || t.kind == ktValue:
			if operand {
				loosest, operand = min(loosest, precInfix), false
			} else {
				operand = true
			}
		default:
			return 0, false
		}
		empty = false
	}
	return loosest, !empty
}

func holdsTopLevel(toks []ktToken, opening int, text string) bool {
	for i := opening + 1; i < toks[opening].pair; i++ {
		if toks[i].pair > i {
			i = toks[i].pair
		} else if toks[i].text == text {
			return true
		}
	}
	return false
}

// precBefore is how tightly what stands before the parenthesis at i holds on
// to what follows it, and whether that is only the line's start.
func precBefore(toks []ktToken, i int, inLines bool) (int, bool) {
	prev, broken := neighbour(toks, i, -1)
	if prev < 0 {
		return precNone, false
	}
	t := toks[prev]
	switch t.text {
	case "(", "[", "{", ",", "=", "+=", "-=", "*=", "/=", "%=", "->", "return", "else":
		return precWhole, broken && t.text == "return"
	case "!":
		return precPrefix, false
	case "-", "+":
		if before, _ := neighbour(toks, prev, -1); before >= 0 && !endsOperand(toks[before]) {
			return precPrefix, false
		}
	}
	if p, ok := ktPrec[t.text]; ok && t.text != "as" && t.text != "is" {
		return p, false
	}
	if broken && inLines && endsOperand(t) {
		return precWhole, true
	}
	return precNone, false
}

func endsOperand(t ktToken) bool {
	return (t.kind == ktName || t.kind == ktValue) && ktPrec[t.text] == 0 && !ktStatementWords[t.text] ||
		t.text == ")" || t.text == "]" || t.text == "}" || t.text == "!!"
}

func precAfter(toks []ktToken, i int, inLines bool) int {
	next, broken := neighbour(toks, i, 1)
	if next < 0 {
		return precWhole
	}
	t := toks[next]
	switch t.text {
	case ".", "?.", "!!":
		return precPostfix
	case "?:", "&&", "||":
		return ktPrec[t.text]
	case ")", "]", "}", ",", ";", "else":
		return precWhole
	}
	if broken && inLines {
		if t.text == "{" || t.text == "->" {
			return precNone
		}
		return precWhole
	}
	if p, ok := ktPrec[t.text]; ok {
		return p
	}
	if t.kind == ktName && !ktStatementWords[t.text] {
		return precInfix
	}
	return precNone
}

// neighbour is the nearest token on a side of i that is code, and whether a
// line ends between them.
func neighbour(toks []ktToken, i, step int) (int, bool) {
	broken := false
	for i += step; i >= 0 && i < len(toks); i += step {
		switch {
		case toks[i].kind == ktNewline:
			broken = true
		case toks[i].dropped || toks[i].kind == ktSpace || toks[i].kind == ktComment:
		default:
			return i, broken
		}
	}
	return -1, broken
}

const ktIndent = "    "

// layOut writes toks with each line indented one level past the line whose
// bracket it is in, or whose statement it goes on with.
func layOut(toks []ktToken) string {
	var out strings.Builder
	// levels is each token's line's level, by the token an open bracket is.
	levels := map[int]int{}
	var open []int
	var last struct {
		level     int
		continues bool
		depth     int
		end       int
	}
	last.end = -1
	for i := 0; i < len(toks); {
		end := i
		for end < len(toks) && toks[end].kind != ktNewline {
			end++
		}
		first := i
		for first < end && (toks[first].kind == ktSpace || toks[first].dropped) {
			first++
		}
		if first == end {
			if end < len(toks) {
				out.WriteByte('\n')
			}
			i = end + 1
			continue
		}
		level, continues := 0, false
		if t := toks[first]; t.pair >= 0 && t.pair < first {
			level = levels[t.pair]
		} else {
			if len(open) > 0 {
				level = levels[open[len(open)-1]] + 1
			}
			if last.end >= 0 && last.depth == len(open) {
				switch {
				case leadsOn(toks[first]):
					level, continues = last.level, true
					if !last.continues {
						level++
					}
				case awaitsMore(toks, last.end) && toks[first].text != "{":
					level = last.level + 1
				}
			}
		}
		out.WriteString(strings.Repeat(ktIndent, level))
		for j := first; j < end; j++ {
			t := toks[j]
			if t.dropped || t.kind == ktSpace && restIsBlank(toks[j:end]) {
				continue
			}
			if t.kind == ktComment && j == first {
				out.WriteString(shifted(t.text, indentOf(toks, i, first), level))
			} else {
				out.WriteString(t.text)
			}
			if t.pair > j {
				open = append(open, j)
				levels[j] = level
			} else if t.pair >= 0 {
				open = open[:len(open)-1]
			}
		}
		if toks[first].kind != ktComment {
			last.level, last.continues, last.depth = level, continues, len(open)
			last.end = first
			for j := first; j < end; j++ {
				if k := toks[j].kind; !toks[j].dropped && k != ktSpace && k != ktComment {
					last.end = j
				}
			}
		}
		if end < len(toks) {
			out.WriteByte('\n')
		}
		i = end + 1
	}
	return out.String()
}

func restIsBlank(toks []ktToken) bool {
	for _, t := range toks {
		if !t.dropped && t.kind != ktSpace {
			return false
		}
	}
	return true
}

func indentOf(toks []ktToken, from, to int) string {
	var b strings.Builder
	for _, t := range toks[from:to] {
		b.WriteString(t.text)
	}
	return b.String()
}

// shifted is a block comment moved from the indent it was written at.
func shifted(comment, from string, level int) string {
	lines := strings.Split(comment, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = strings.Repeat(ktIndent, level) + strings.TrimPrefix(lines[i], from)
	}
	return strings.Join(lines, "\n")
}

// leadsOn reports whether a line starting with t goes on with the statement
// the line before it holds.
func leadsOn(t ktToken) bool {
	switch t.text {
	case ".", "?.", "?:", "&&", "||":
		return true
	}
	return false
}

// awaitsMore reports whether the line ending in the token at i has yet to
// write the expression or statement it introduces.
func awaitsMore(toks []ktToken, i int) bool {
	switch t := toks[i]; t.text {
	case "=", "->", "else", "+", "-", "*", "/", "&&", "||", "?:":
		return true
	case ")":
		before, _ := neighbour(toks, t.pair, -1)
		return before >= 0 && (toks[before].text == "if" || toks[before].text == "for" || toks[before].text == "while" && !closesDo(toks, before))
	}
	return false
}

// closesDo reports whether the while at i ends a do's block.
func closesDo(toks []ktToken, i int) bool {
	before, _ := neighbour(toks, i, -1)
	if before < 0 || toks[before].text != "}" {
		return false
	}
	do, _ := neighbour(toks, toks[before].pair, -1)
	return do >= 0 && toks[do].text == "do"
}
