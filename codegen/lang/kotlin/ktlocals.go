package kotlin

import (
	"slices"
	"strings"
)

// ktDecl is a name a file declares: fixed where nothing can change what it
// holds, so that a test of it goes on holding.
type ktDecl struct {
	fixed bool
}

var ktAssigns = map[string]bool{"=": true, "+=": true, "-=": true, "*=": true, "/=": true, "%=": true, "++": true, "--": true}

// settleLocals declares each local nothing assigns again a val.
func settleLocals(toks []ktToken) {
	for _, block := range blocksOf(toks) {
		if block < 0 || declaresMembers(toks, block) {
			continue
		}
		for i := block + 1; i < toks[block].pair; i++ {
			if toks[i].pair > i {
				i = toks[i].pair
				continue
			}
			if toks[i].text != "var" {
				continue
			}
			name, _ := neighbour(toks, i, 1)
			if name >= 0 && toks[name].kind == ktName && initialized(toks, name) && !assigned(toks, name, toks[block].pair) {
				toks[i].text = "val"
			}
		}
	}
}

func blocksOf(toks []ktToken) []int {
	blocks := []int{-1}
	for i, t := range toks {
		if t.text == "{" && t.pair > i {
			blocks = append(blocks, i)
		}
	}
	return blocks
}

// declaresMembers reports whether the brace at i opens the body of a class,
// an interface or an object rather than a block of statements.
func declaresMembers(toks []ktToken, i int) bool {
	for j := i - 1; j >= 0; j-- {
		switch t := toks[j]; {
		case t.pair >= 0 && t.pair < j:
			j = t.pair
		case t.pair > j || t.kind == ktNewline || t.text == "=" || t.text == "->" || t.text == "fun":
			return false
		case t.text == "class" || t.text == "object" || t.text == "interface":
			return true
		}
	}
	return false
}

// initialized reports whether the declaration of the name at i goes on to
// its value, which a delegate and a later assignment do not count as.
func initialized(toks []ktToken, i int) bool {
	for i++; i < len(toks) && toks[i].kind != ktNewline; i++ {
		switch {
		case toks[i].pair > i:
			i = toks[i].pair
		case toks[i].text == "=":
			return true
		case toks[i].text == "by" || toks[i].text == "{":
			return false
		}
	}
	return false
}

func assigned(toks []ktToken, decl, end int) bool {
	name := toks[decl].text
	for i := decl + 1; i < end; i++ {
		t := toks[i]
		if t.kind == ktValue && strings.Contains(t.text, "${") && strings.Contains(t.text, name) {
			return true
		}
		if t.kind != ktName || t.text != name {
			continue
		}
		prev, _ := neighbour(toks, i, -1)
		if p := toks[prev].text; p == "." || p == "?." {
			continue
		} else if p == "++" || p == "--" {
			return true
		}
		next, _ := neighbour(toks, i, 1)
		if next < 0 || !ktAssigns[toks[next].text] {
			continue
		}
		if p := toks[prev].text; toks[next].text == "=" && (p == "(" || p == "," || p == "val" || p == "var") {
			continue
		}
		return true
	}
	return false
}

// dropAsserts drops the `!!` after a name, and the cast around one, that a
// test Kotlin follows has settled.
func dropAsserts(toks []ktToken) {
	var decls map[int]*ktDecl
	outer := enclosing(toks)
	settled := func(name, end int, class string) bool {
		if name < 0 || toks[name].kind != ktName {
			return false
		}
		if decls == nil {
			decls = resolveKt(toks)
		}
		d := decls[name]
		if d == nil || !d.fixed || infersFrom(toks, name, end) {
			return false
		}
		return ktGuards{toks: toks, outer: outer, decls: decls, want: d, class: class}.shown(name)
	}
	for i := range toks {
		switch toks[i].text {
		case "!!":
			if name, _ := neighbour(toks, i, -1); settled(name, i, "") {
				toks[i].dropped = true
			}
		case "as":
			opening := outer[i]
			if opening < 0 || toks[opening].text != "(" || toks[opening].dropped {
				continue
			}
			closing := toks[opening].pair
			name, _ := neighbour(toks, i, -1)
			if first, _ := neighbour(toks, opening, 1); first != name {
				continue
			}
			if before, _ := neighbour(toks, opening, -1); before < 0 || endsOperand(toks[before]) || toks[before].text == ">" {
				continue
			}
			if !settled(name, closing, spelled(toks, i+1, closing)) {
				continue
			}
			toks[opening].dropped, toks[closing].dropped = true, true
			for j := name + 1; j < closing; j++ {
				toks[j].dropped = true
			}
		}
	}
}

func spelled(toks []ktToken, from, to int) string {
	var b strings.Builder
	for _, t := range toks[from:to] {
		if !t.dropped && t.kind != ktSpace {
			b.WriteString(t.text)
		}
	}
	return b.String()
}

// enclosing is the bracket each token is directly in, or -1; a bracket is in
// the one around it.
func enclosing(toks []ktToken) []int {
	out := make([]int, len(toks))
	at := -1
	for i, t := range toks {
		if t.pair >= 0 && t.pair < i {
			at = out[t.pair]
		}
		out[i] = at
		if t.pair > i {
			at = i
		}
	}
	return out
}

// infersFrom reports whether the assertion at i ends the value a declaration
// takes its type from.
func infersFrom(toks []ktToken, name, i int) bool {
	prev, _ := neighbour(toks, name, -1)
	_, broken := neighbour(toks, i, 1)
	return broken && prev >= 0 && toks[prev].text == "="
}

// resolveKt is the declaration in the file each name reads, less those it
// cannot place.
func resolveKt(toks []ktToken) map[int]*ktDecl {
	type scope struct {
		end   int
		names map[string]*ktDecl
	}
	out := map[int]*ktDecl{}
	scopes := []scope{{end: len(toks), names: map[string]*ktDecl{}}}
	declare := func(end int, name string, d *ktDecl) {
		scopes = append(scopes, scope{end: end, names: map[string]*ktDecl{name: d}})
	}
	members := map[int]bool{}
	var open []int
	for i, t := range toks {
		for len(scopes) > 1 && scopes[len(scopes)-1].end <= i {
			scopes = scopes[:len(scopes)-1]
		}
		switch {
		case t.pair > i:
			open = append(open, i)
			if t.text != "{" {
				break
			}
			members[i] = declaresMembers(toks, i)
			for _, p := range lambdaParams(toks, i) {
				declare(t.pair, toks[p].text, &ktDecl{fixed: true})
			}
		case t.pair >= 0:
			open = open[:len(open)-1]
		case t.text == "fun" || t.text == "for" || t.text == "catch":
			params, end := headParams(toks, i)
			for _, p := range params {
				declare(end, toks[p].text, &ktDecl{fixed: true})
			}
		case t.text == "val" || t.text == "var":
			name, _ := neighbour(toks, i, 1)
			if name < 0 {
				break
			}
			end, member := len(toks), true
			if len(open) > 0 {
				end, member = toks[open[len(open)-1]].pair, toks[open[len(open)-1]].text != "{" || members[open[len(open)-1]]
			}
			d := &ktDecl{fixed: t.text == "val" && !member && initialized(toks, name)}
			names := []int{name}
			if toks[name].text == "(" {
				names = nil
				for j := name + 1; j < toks[name].pair; j++ {
					if toks[j].kind == ktName {
						names = append(names, j)
					}
				}
			}
			for _, n := range names {
				declare(end, toks[n].text, d)
			}
		case t.kind == ktName:
			if prev, _ := neighbour(toks, i, -1); prev >= 0 && (toks[prev].text == "." || toks[prev].text == "?.") {
				break
			}
			for _, scope := range slices.Backward(scopes) {
				if d := scope.names[t.text]; d != nil {
					out[i] = d
					break
				}
			}
		}
	}
	return out
}

// lambdaParams is the names before the arrow of the lambda the brace at i
// opens.
func lambdaParams(toks []ktToken, i int) []int {
	var params []int
	fresh := true
	for j := i + 1; j < toks[i].pair; j++ {
		switch t := toks[j]; {
		case t.text == "->":
			return params
		case t.pair > j:
			if t.text == "{" {
				return nil
			}
			if fresh {
				for k := j + 1; k < t.pair; k++ {
					if toks[k].kind == ktName {
						params = append(params, k)
					}
				}
			}
			j = t.pair
		case t.kind == ktNewline && !fresh, t.text == "=", t.text == ";", t.text == "is":
			return nil
		case t.text == ",":
			fresh = true
		case t.kind == ktName && fresh:
			params, fresh = append(params, j), false
		}
	}
	return nil
}

// headParams is the names the parentheses of the fun, for or catch at i
// declare, and where the last of what reads them ends.
func headParams(toks []ktToken, i int) ([]int, int) {
	opening := i + 1
	for ; opening < len(toks) && toks[opening].text != "("; opening++ {
		if toks[opening].kind == ktNewline || toks[opening].text == "{" {
			return nil, 0
		}
	}
	if opening == len(toks) {
		return nil, 0
	}
	var params []int
	fresh := true
	for j := opening + 1; j < toks[opening].pair; j++ {
		switch t := toks[j]; {
		case t.text == "in":
			fresh = false
		case t.pair > j:
			if fresh && toks[i].text == "for" {
				for k := j + 1; k < t.pair; k++ {
					if toks[k].kind == ktName {
						params = append(params, k)
					}
				}
			}
			j = t.pair
		case t.text == ",":
			fresh = true
		case t.kind == ktName && fresh:
			params, fresh = append(params, j), false
		}
	}
	return params, statementEnd(toks, toks[opening].pair)
}

// statementEnd is where the statement going on past i ends: at the close of
// its block, or at the line's end.
func statementEnd(toks []ktToken, i int) int {
	for i++; i < len(toks); i++ {
		switch t := toks[i]; {
		case t.pair > i:
			i = t.pair
			if t.text == "{" {
				return i
			}
		case t.pair >= 0:
			return i
		case t.kind == ktNewline:
			if prev, _ := neighbour(toks, i, -1); !awaitsMore(toks, prev) {
				return i
			}
		}
	}
	return i
}

// ktGuards looks for a test that a read of want is of the class named, or is
// not null where none is.
type ktGuards struct {
	toks  []ktToken
	outer []int
	decls map[int]*ktDecl
	want  *ktDecl
	class string
}

// shown reports whether one is passed on every way to the token at i.
func (g ktGuards) shown(i int) bool {
	for i >= 0 {
		if g.shownBeside(i) {
			return true
		}
		i = g.outer[i]
	}
	return false
}

// shownBeside is shown of the tests in the bracket i is directly in: a guard
// clause above it, and those of the expression it is part of.
func (g ktGuards) shownBeside(i int) bool {
	toks, start := g.toks, g.outer[i]+1
	inBlock := start == 0 || toks[start-1].text == "{"
	for j := start; j < i; j++ {
		switch t := toks[j]; {
		case t.pair > j:
			j = t.pair
		case t.text == ",", t.text == ";", t.text == "->":
			if t.text == "->" && g.armProves(start, j) {
				return true
			}
			start = j + 1
		case t.kind == ktNewline && inBlock && g.endsStatement(j):
			if g.leavesUnless(start, j) {
				return true
			}
			start = j + 1
		}
	}
	joint := ""
	for j := i - 1; j >= start; j-- {
		t := toks[j]
		if t.dropped {
			continue
		}
		switch {
		case t.pair >= 0:
			closing := j
			j = t.pair
			if head, _ := neighbour(toks, j, -1); t.text == ")" && head >= start && toks[head].text == "if" {
				if g.proves(j+1, closing, true) {
					return true
				}
				j, joint = head, ""
			}
		case t.text == "else":
			head := g.ifOf(start, j)
			if head < 0 {
				return false
			}
			cond, _ := neighbour(toks, head, 1)
			if g.proves(cond+1, toks[cond].pair, false) {
				return true
			}
			j, joint = head, ""
		case t.text == "&&" || t.text == "||":
			if joint != "||" {
				joint = t.text
			}
			if joint != t.text {
				continue
			}
			from := j - 1
			for ; from >= start; from-- {
				if p := toks[from]; p.pair >= 0 {
					from = p.pair
				} else if p.text == "&&" || p.text == "||" || p.text == "else" || p.text == "return" || p.text == "=" {
					break
				}
			}
			if g.proves(from+1, j, t.text == "&&") {
				return true
			}
		}
	}
	return false
}

// endsStatement reports whether the newline at i is the end of a statement.
func (g ktGuards) endsStatement(i int) bool {
	prev, _ := neighbour(g.toks, i, -1)
	next, _ := neighbour(g.toks, i, 1)
	return prev < 0 || next < 0 || !awaitsMore(g.toks, prev) && !leadsOn(g.toks[next]) && g.toks[next].text != "else"
}

// ifOf is the if the else at i answers, or -1.
func (g ktGuards) ifOf(start, i int) int {
	depth := 0
	for i--; i >= start; i-- {
		switch t := g.toks[i]; {
		case t.pair >= 0:
			i = t.pair
		case t.text == "else":
			depth++
		case t.text == "if":
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// leavesUnless reports whether the statement between start and end is an if
// that goes no further where want is not what is asked.
func (g ktGuards) leavesUnless(start, end int) bool {
	head, _ := neighbour(g.toks, start-1, 1)
	if head < 0 || head >= end || g.toks[head].text != "if" {
		return false
	}
	cond, _ := neighbour(g.toks, head, 1)
	body, _ := neighbour(g.toks, g.toks[cond].pair, 1)
	if body < 0 || body >= end || !g.proves(cond+1, g.toks[cond].pair, false) {
		return false
	}
	if g.toks[body].text == "{" {
		closing := g.toks[body].pair
		if after, _ := neighbour(g.toks, closing, 1); after >= 0 && after < end {
			return false
		}
		last := body + 1
		for j := body + 1; j < closing; j++ {
			if g.toks[j].pair > j {
				j = g.toks[j].pair
			} else if next, _ := neighbour(g.toks, j, 1); g.toks[j].kind == ktNewline && g.endsStatement(j) && next < closing {
				last = j + 1
			}
		}
		body, _ = neighbour(g.toks, last-1, 1)
	} else {
		for j := body; j < end; j++ {
			if g.toks[j].text == "else" {
				return false
			}
		}
	}
	switch g.toks[body].text {
	case "return", "throw", "break", "continue":
		return true
	}
	return false
}

// armProves reports whether the condition between start and the arrow at i is
// a when's arm that shows it.
func (g ktGuards) armProves(start, i int) bool {
	brace := g.outer[i]
	if brace < 0 || g.toks[brace].text != "{" {
		return false
	}
	closing, _ := neighbour(g.toks, brace, -1)
	if closing >= 0 && g.toks[closing].text == "when" {
		return g.proves(start, i, true)
	}
	if g.class == "" || closing < 0 || g.toks[closing].text != ")" {
		return false
	}
	opening := g.toks[closing].pair
	head, _ := neighbour(g.toks, opening, -1)
	subject, _ := neighbour(g.toks, opening, 1)
	last, _ := neighbour(g.toks, closing, -1)
	is, _ := neighbour(g.toks, start-1, 1)
	return head >= 0 && g.toks[head].text == "when" && subject == last && g.decls[subject] == g.want &&
		g.toks[is].text == "is" && strings.TrimSpace(spelled(g.toks, is+1, i)) == g.class
}

// proves reports whether the condition between from and to being what truth
// says shows it.
func (g ktGuards) proves(from, to int, truth bool) bool {
	first, _ := neighbour(g.toks, from-1, 1)
	last, _ := neighbour(g.toks, to, -1)
	if first >= from && first < to && g.toks[first].text == "(" && g.toks[first].pair == last {
		return g.proves(first+1, last, truth)
	}
	splits, breaks := "&&", "||"
	if !truth {
		splits, breaks = breaks, splits
	}
	parts := [][2]int{}
	at := from
	for i := from; i < to; i++ {
		switch t := g.toks[i]; {
		case t.pair > i:
			i = t.pair
		case t.text == breaks:
			return false
		case t.text == splits:
			parts, at = append(parts, [2]int{at, i}), i+1
		}
	}
	for _, p := range append(parts, [2]int{at, to}) {
		if inner, _ := neighbour(g.toks, p[0]-1, 1); len(parts) > 0 && inner >= 0 && g.toks[inner].text == "(" {
			if g.proves(p[0], p[1], truth) {
				return true
			}
		} else if g.tests(p[0], p[1], truth) {
			return true
		}
	}
	return false
}

func (g ktGuards) tests(from, to int, truth bool) bool {
	name, _ := neighbour(g.toks, from-1, 1)
	if name < 0 || name >= to || g.decls[name] != g.want {
		return false
	}
	asks := spelled(g.toks, name+1, to)
	switch {
	case g.class != "":
		return truth && asks == "is"+g.class || !truth && asks == "!is"+g.class
	case truth:
		return asks == "!=null"
	}
	return asks == "==null"
}
