package parser

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
)

// builder converts an egg parse tree ([]int32) into AST nodes.
type builder struct {
	// unnamedParams admits a parameter that is a type and no name, which only
	// a func literal's list may hold: one with no body is a func type.
	unnamedParams bool
	file          string
	filtered      []Token
	comments      []Token
	// firstCodeCol maps a line to the column its leftmost code token starts
	// at, which is how a trailing comment is told from one on its own line.
	firstCodeCol map[int]int
	// claimed marks comments an expression took for itself — inside an i18n
	// placeholder, where there is no statement list for them to land in — so
	// that the statement-level pass does not place them a second time.
	claimed map[int]bool
	errors  []string
	// native holds the expression of a native-value parse; nil for a document.
	native ast.Expr
	// nativeMode is set for that parse, and is the whole of what keeps an
	// import in expression position out of ordinary source.
	nativeMode bool
}

func newBuilder(file string, filtered, comments []Token) *builder {
	b := &builder{file: file, filtered: filtered, comments: comments}
	if len(comments) > 0 {
		b.firstCodeCol = make(map[int]int, len(filtered))
		for _, tok := range filtered {
			if c, ok := b.firstCodeCol[tok.Line]; !ok || tok.Column < c {
				b.firstCodeCol[tok.Line] = tok.Column
			}
		}
	}
	return b
}

func (b *builder) errorf(pos ast.Pos, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	b.errors = append(b.errors, fmt.Sprintf("%s:%d:%d: %s", pos.File, pos.Line, pos.Column, msg))
}

// body returns the children portion of a non-terminal parse tree node.
// Given tree = [-sym, count, ...children], returns tree[2:2+count].
func body(tree []int32) []int32 {
	if len(tree) < 2 {
		return nil
	}
	count := int(tree[1])
	return tree[2 : 2+count]
}

// --- nodeIter: cursor over sibling elements in a flat parse tree ---

type nodeIter struct {
	tree     []int32
	pos      int
	filtered []Token
}

func (b *builder) iter(children []int32) nodeIter {
	return nodeIter{tree: children, filtered: b.filtered}
}

func (it *nodeIter) done() bool { return it.pos >= len(it.tree) }

func (it *nodeIter) isNonTerminal() bool { return it.tree[it.pos] < 0 }

func (it *nodeIter) symbol() Symbol { return Symbol(-it.tree[it.pos]) }

func (it *nodeIter) token() Token { return tokenAt(it.filtered, it.tree[it.pos]) }

func (it *nodeIter) tokenType() TokenType { return it.token().Type }

// shift consumes a terminal and returns its Token.
func (it *nodeIter) shift() Token {
	tok := tokenAt(it.filtered, it.tree[it.pos])
	it.pos++
	return tok
}

// skip advances past the current element (terminal or non-terminal).
func (it *nodeIter) skip() {
	if it.tree[it.pos] < 0 {
		count := int(it.tree[it.pos+1])
		it.pos += 2 + count
	} else {
		it.pos++
	}
}

// enter consumes a non-terminal and returns an iterator over its children.
func (it *nodeIter) enter() nodeIter {
	count := int(it.tree[it.pos+1])
	children := it.tree[it.pos+2 : it.pos+2+count]
	it.pos += 2 + count
	return nodeIter{tree: children, filtered: it.filtered}
}

func (b *builder) posFromToken(tok Token) ast.Pos {
	return ast.Pos{File: b.file, Line: tok.Line, Column: tok.Column}
}

// --- MacroAttr ---

func (b *builder) buildMacroAttr(it nodeIter) ast.MacroAttr {
	// MacroAttr = attr_open ( ident [ dot ( ident | kw_component ) ] | kw_component ) [ lparen [ ArgList ] rparen ] rbracket .
	attrOpenTok := it.shift() // attr_open
	pos := b.posFromToken(attrOpenTok)

	// The keyword's literal is its name, so `component` reads as an ident.
	firstIdent := it.shift() // first name (always present)
	firstName := firstIdent.Literal

	var alias, name string
	if !it.done() && !it.isNonTerminal() && it.tokenType() == DOT {
		it.skip() // dot
		secondIdent := it.shift()
		alias = firstName
		name = secondIdent.Literal
	} else {
		// bare name without alias
		alias = ""
		name = firstName
	}

	var args []ast.Arg
	multiline := false
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		lparenLine := it.token().Line
		it.skip() // lparen
		for !it.done() {
			if it.isNonTerminal() {
				args = b.buildMarkArgs(it.enter(), lparenLine)
				continue
			}
			tok := it.token()
			it.skip()
			if tok.Type == RPAREN {
				// The author broke the list across lines, so it stays
				// broken: a capability list runs to twenty names, and
				// joining one gives a line no reader can scan.
				multiline = tok.Line > lparenLine
				break
			}
		}
	}
	// consume rbracket
	endPos := pos
	if !it.done() && !it.isNonTerminal() && it.tokenType() == RBRACKET {
		endPos = b.posFromToken(it.token())
		it.skip()
	}

	return ast.MacroAttr{Pos: pos, Alias: alias, Name: name, Args: args, IsMultiline: multiline, EndPos: ast.Pos(endPos)}
}

// buildMarkArgs builds a mark's argument list, which is a call's: positional
// or by name. A mark is read at check time, so what a call's list holds beyond
// values -- a binding, a spread, a handler -- has nothing to mean here and is
// refused where it is written.
func (b *builder) buildMarkArgs(it nodeIter, openLine int) []ast.Arg {
	var args []ast.Arg
	for _, a := range b.buildArgs(it, openLine, false).Args {
		switch v := a.(type) {
		case ast.EventHandler:
			b.errorf(v.Pos, "a mark takes values, not a handler")
		case ast.Arg:
			switch {
			case strings.HasPrefix(v.Name, ":"):
				b.errorf(v.NamePos, "a mark takes values, not a binding")
			case isSpread(v.Value):
				b.errorf(*v.Value.ExprPos(), "a mark's arguments cannot be spread")
			default:
				args = append(args, v)
			}
		}
	}
	return args
}

func isSpread(e ast.Expr) bool {
	_, ok := e.(*ast.SpreadExpr)
	return ok
}

// buildParamAttrs consumes the leading { MacroAttr } of a Param or CompParam.
func (b *builder) buildParamAttrs(it *nodeIter) []ast.MacroAttr {
	var attrs []ast.MacroAttr
	for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
		attrs = append(attrs, b.buildMacroAttr(it.enter()))
	}
	return attrs
}

// --- Document ---

func (b *builder) buildDocument(children []int32) *ast.Document {
	doc := &ast.Document{}
	it := b.iter(children)
	// Document = native_value Expr [ semi ] | { … } .
	if !it.done() && !it.isNonTerminal() && it.tokenType() == NATIVE_VALUE {
		it.skip()
		b.nativeMode = true
		if !it.done() && it.isNonTerminal() {
			b.native = b.buildExpr(it.enter())
		}
		return doc
	}
	for !it.done() {
		// Document = { [ slashdash ] { MacroAttr } Stmt semi } .
		if !it.isNonTerminal() {
			tok := it.token()
			if tok.Type == SLASHDASH {
				sdPos := it.shift()
				// consume any MacroAttr non-terminals after slashdash
				for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
					it.skip()
				}
				if !it.done() && it.isNonTerminal() && it.symbol() == Stmt {
					inner := b.buildStmt(it.enter())
					doc.Stmts = append(doc.Stmts, &ast.DisabledDecl{
						Pos:   b.posFromToken(sdPos),
						Inner: inner,
					})
				}
				continue
			}
			it.skip() // semi
			continue
		}
		if it.symbol() == MacroAttr {
			// Collect consecutive MacroAttr non-terminals.
			var attrs []ast.MacroAttr
			for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
				attrs = append(attrs, b.buildMacroAttr(it.enter()))
			}
			if !it.done() && it.isNonTerminal() && it.symbol() == Stmt {
				if inner := b.buildStmt(it.enter()); inner != nil {
					doc.Stmts = append(doc.Stmts, b.attach(attrs, inner))
				}
			} else {
				b.errorf(attrs[0].Pos, "macro attribute has no following declaration")
			}
		} else if it.symbol() == Stmt {
			s := b.buildStmt(it.enter())
			if s != nil {
				doc.Stmts = append(doc.Stmts, s)
			}
		} else {
			it.skip()
		}
	}
	b.injectComments(doc)
	doc.BlankLines = b.blankLines()
	return doc
}

// blankLines finds the lines the source left empty, by looking for a gap
// between one token's last line and the next token's first. A line inside a
// triple-quoted string is not a gap, which is why the scan measures the token
// it just passed rather than counting line numbers.
func (b *builder) blankLines() map[int]bool {
	// filtered and comments are each already in source order, so this walks
	// them together rather than concatenating and sorting: the copy was most
	// of a megabyte on a large document, and the sort was O(n log n)
	// reflective swaps over a sequence that was two sorted runs to begin with.
	blank := map[int]bool{}
	prevEnd := 0
	i, j := 0, 0
	for i < len(b.filtered) || j < len(b.comments) {
		var tok Token
		switch {
		case j == len(b.comments):
			tok, i = b.filtered[i], i+1
		case i == len(b.filtered):
			tok, j = b.comments[j], j+1
		case earlierInSource(b.filtered[i], b.comments[j]):
			tok, i = b.filtered[i], i+1
		default:
			tok, j = b.comments[j], j+1
		}
		if prevEnd > 0 && tok.Line-prevEnd >= 2 {
			blank[tok.Line-1] = true
		}
		if end := tok.Line + strings.Count(tok.Literal, "\n"); end > prevEnd {
			prevEnd = end
		}
	}
	return blank
}

// earlierInSource orders two tokens by where they were written.
func earlierInSource(a, b Token) bool {
	if a.Line != b.Line {
		return a.Line < b.Line
	}
	return a.Column < b.Column
}

// injectComments inserts comment tokens into the statement lists they were
// written in, at positions determined by their source line numbers. Comments
// arrive in one document-order list because the grammar does not carry them;
// placing them means walking the tree in the same order and handing each block
// the comments that fall inside its braces.
func (b *builder) injectComments(doc *ast.Document) {
	if len(b.comments) == 0 {
		return
	}
	ci := 0
	doc.Stmts = b.placeComments(doc.Stmts, &ci, math.MaxInt)
}

// placeComments merges every comment up to endLine into stmts, descending into
// each statement's blocks so that a block takes the comments written between
// its braces. A comment written after a statement starts but before one of its
// blocks opens — on a mark's line, or inside a parameter list — belongs to
// neither, and follows the statement.
func (b *builder) placeComments(stmts []ast.Stmt, ci *int, endLine int) []ast.Stmt {
	merged := make([]ast.Stmt, 0, len(stmts)+1)
	take := func(before int) {
		for *ci < len(b.comments) && b.comments[*ci].Line < before {
			if !b.claimed[*ci] {
				merged = append(merged, b.commentToStmt(b.comments[*ci]))
			}
			*ci++
		}
	}
	for _, s := range stmts {
		line := 0
		if pos := s.StmtPos(); pos != nil {
			line = pos.Line
		}
		if line == 0 {
			// A statement with no position cannot order comments against
			// itself; the comments still standing go ahead of it.
			take(endLine)
		} else {
			take(line)
		}
		b.placeAttrComments(s, ci)
		merged = append(merged, s)

		blocks, commit := stmtBlocks(s)
		for _, block := range blocks {
			// A block the parser synthesized has no closing brace to bound
			// it, so nothing inside it can be claimed.
			if !block.EndPos.IsSet() {
				continue
			}
			take(block.Pos.Line)
			block.Stmts = b.placeComments(block.Stmts, ci, block.EndPos.Line)
		}
		commit()
	}
	take(endLine)
	return merged
}

// placeAttrComments gives the comments written among a declaration's marks to
// the marks they were written above.
//
// A declaration's marks are collected onto the declaration and its position is
// the first mark's, so the ordering placeComments does against a statement
// cannot see inside the run: every comment after the first mark is later than
// the statement and falls through to after it. The prose explaining a mark
// came out below the declaration it explained.
//
// A comment after the *last* mark is deliberately not taken. That is where a
// declaration's own trailing comment sits too, and the formatter already holds
// it for the reason `#[go.async] // ERROR(check) ...` exists: the directive
// names the line the diagnostic lands on.
func (b *builder) placeAttrComments(s ast.Stmt, ci *int) {
	a, ok := s.(ast.Attributed)
	if !ok {
		return
	}
	attrs := a.MacroAttrs()
	for i := range attrs {
		if i == len(attrs)-1 {
			break
		}
		for *ci < len(b.comments) && b.comments[*ci].Line <= attrs[i+1].Pos.Line {
			tok := b.comments[*ci]
			if tok.Line == attrs[i+1].Pos.Line {
				break // the mark's own line; nothing above it is left
			}
			*ci++
			if b.claimed[*ci-1] {
				continue
			}
			c := b.commentToStmt(tok)
			// Inside mark i's own argument list, which a multiline mark has
			// lines for: it belongs to the argument it sits after, not to the
			// mark below.
			if tok.Line > attrs[i].Pos.Line && tok.Line < attrs[i].EndPos.Line {
				b.claimArgComment(&attrs[i], tok, c)
				continue
			}
			if c.Inline && tok.Line == attrs[i].EndPos.Line {
				attrs[i].Trailing = c
				continue
			}
			attrs[i+1].Leading = append(attrs[i+1].Leading, c)
		}
	}
	// The last mark's own argument list, which the pairwise loop above never
	// reaches: there is no attrs[i+1] to bound the scan with, so it is bounded
	// by that mark's own closing line instead.
	if n := len(attrs); n > 0 {
		last := &attrs[n-1]
		for *ci < len(b.comments) && b.comments[*ci].Line < last.EndPos.Line {
			tok := b.comments[*ci]
			if tok.Line <= last.Pos.Line {
				break
			}
			*ci++
			if b.claimed[*ci-1] {
				continue
			}
			b.claimArgComment(last, tok, b.commentToStmt(tok))
		}
	}
}

// claimArgComment gives a comment written inside a mark's argument list to the
// argument it follows.
func (b *builder) claimArgComment(attr *ast.MacroAttr, tok Token, c *ast.Comment) {
	if attr.ArgTrailing == nil {
		attr.ArgTrailing = make([]*ast.Comment, len(attr.Args))
	}
	for i := len(attr.Args) - 1; i >= 0; i-- {
		if p := attr.Args[i].Value.ExprPos(); p != nil && p.Line <= tok.Line {
			attr.ArgTrailing[i] = c
			return
		}
	}
}

func (b *builder) commentToStmt(tok Token) *ast.Comment {
	return &ast.Comment{
		Pos:    ast.Pos(b.posFromToken(tok)),
		Text:   tok.Literal,
		Block:  tok.Type == BLOCK_COMMENT,
		Inline: b.isInlineComment(tok),
	}
}

// isInlineComment reports whether code precedes tok on its line, which makes
// it a comment about that line rather than about what follows. The difference
// is load-bearing in testdata, where an `// ERROR(check)` directive names the
// line it sits on.
func (b *builder) isInlineComment(tok Token) bool {
	col, ok := b.firstCodeCol[tok.Line]
	return ok && col < tok.Column
}

// --- Stmt dispatch ---

func (b *builder) buildStmt(it nodeIter) ast.Stmt {
	if it.done() {
		return nil
	}
	if it.isNonTerminal() {
		switch it.symbol() {
		case ImportDecl:
			return b.buildImportDecl(it.enter())
		case StructDecl:
			return b.buildStructDecl(it.enter())
		case EnumDecl:
			return b.buildEnumDecl(it.enter())
		case UnitDecl:
			return b.buildUnitDecl(it.enter())
		case ConstDecl:
			return b.buildConstDecl(it.enter())
		case VarDecl:
			return b.buildVarDecl(it.enter())
		case FuncDecl:
			return b.buildFuncDecl(it.enter())
		case ComponentDecl:
			return b.buildComponentDecl(it.enter())
		case IfNode:
			return b.buildIfNode(it.enter())
		case ForNode:
			return b.buildForNode(it.enter())
		case Match:
			return &ast.MatchStmt{Match: b.buildMatch(it.enter())}
		case VisualOrStmt:
			return b.buildVisualOrStmt(it.enter())
		}
		it.skip()
		return nil
	}
	// kw_return [ Expr ] | kw_break | kw_continue
	tok := it.token()
	switch tok.Type {
	case KW_RETURN:
		pos := b.posFromToken(it.shift())
		var val ast.Expr
		if !it.done() && it.isNonTerminal() {
			val = b.buildExpr(it.enter())
		}
		return &ast.ReturnStmt{Pos: ast.Pos(pos), Value: val}
	case KW_BREAK:
		return &ast.BreakStmt{Pos: ast.Pos(b.posFromToken(it.shift()))}
	case KW_CONTINUE:
		return &ast.ContinueStmt{Pos: ast.Pos(b.posFromToken(it.shift()))}
	}
	it.skip()
	return nil
}

// --- Imports ---

func (b *builder) buildImportDecl(it nodeIter) *ast.Import {
	// ImportDecl = kw_import [ ident | dot ] str_full [ fat_arrow str_full ] .
	pos := b.posFromToken(it.shift()) // kw_import
	imp := &ast.Import{Pos: pos}
	switch {
	case !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT:
		imp.Alias = it.shift().Literal
	case !it.done() && !it.isNonTerminal() && it.tokenType() == DOT:
		it.skip()
		imp.Alias = "."
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == STR_FULL {
		imp.Path = stripQuotes(it.shift().Literal)
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == FAT_ARROW {
		it.skip() // fat_arrow
		if !it.done() && !it.isNonTerminal() && it.tokenType() == STR_FULL {
			imp.Replace = stripQuotes(it.shift().Literal)
		}
	}
	return imp
}

// --- Struct declaration ---

// buildAlias reads `assign Type`, the type an alias declaration names; ok is
// false where the declaration has a body instead.
func (b *builder) buildAlias(it *nodeIter) (ast.TypeExpr, bool) {
	if it.done() || it.isNonTerminal() || it.tokenType() != ASSIGN {
		return nil, false
	}
	it.skip() // assign
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		return b.buildType(it.enter()), true
	}
	return nil, true
}

func (b *builder) buildStructDecl(it nodeIter) *ast.StructDef {
	// StructDecl = kw_struct [ ident ] [ TypeParamList ] ( lbrace { StructBodyItem } rbrace | assign Type ) .
	pos := b.posFromToken(it.shift()) // kw_struct
	s := &ast.StructDef{Pos: pos}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
		s.Name = it.shift().Literal
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == TypeParamList {
		s.TypeParams = b.buildTypeParams(it.enter())
	}
	if alias, ok := b.buildAlias(&it); ok {
		s.Alias = alias
		return s
	}
	lbraceLine, rbraceLine := 0, 0
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LBRACE {
		lbraceLine = it.token().Line
		it.skip() // lbrace
	}
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == StructBodyItem {
			if item := b.buildStructBodyItem(it.enter()); item != nil {
				s.Body = append(s.Body, item)
			}
		} else {
			if !it.isNonTerminal() && it.tokenType() == RBRACE {
				rbraceLine = it.token().Line
				if it.token().Line > lbraceLine {
					s.IsMultiline = true
				}
			}
			it.skip() // rbrace or semi
		}
	}
	s.Body = interleaveComments(b, lbraceLine, rbraceLine, s.Body,
		func(i ast.StructBodyItem) int { return bodyItemLine(i) },
		func(c *ast.Comment) ast.StructBodyItem { return c })
	return s
}

// bodyItemLine is the source line a struct or enum body item starts on.
func bodyItemLine(item any) int {
	if s, ok := item.(ast.Stmt); ok {
		if p := s.StmtPos(); p != nil {
			return p.Line
		}
	}
	switch v := item.(type) {
	case *ast.EnumMember:
		return v.Pos.Line
	case *ast.UnitSuffix:
		return v.Pos.Line
	}
	return 0
}

// interleaveComments puts the comments written inside a braced body among its
// items. A struct or enum body is a list of declarations rather than of
// statements, so the statement-level pass cannot reach into it — left alone,
// a comment on a field ends up below the closing brace.
func interleaveComments[T any](b *builder, openLine, closeLine int, items []T, line func(T) int, wrap func(*ast.Comment) T) []T {
	if openLine == 0 || closeLine <= openLine || len(b.comments) == 0 {
		return items
	}
	out := make([]T, 0, len(items))
	prev := openLine
	for i, item := range items {
		at := line(item)
		if at == 0 {
			out = append(out, item)
			continue
		}
		for _, c := range b.claimComments(prev, at) {
			out = append(out, wrap(c))
		}
		out = append(out, item)
		// Items sharing a line share its comment: the last one's.
		if i+1 == len(items) || line(items[i+1]) != at {
			if c := b.claimInlineComment(at); c != nil {
				out = append(out, wrap(c))
			}
		}
		prev = at + 1
	}
	for _, c := range b.claimComments(prev, closeLine) {
		out = append(out, wrap(c))
	}
	return out
}

func (b *builder) buildStructBodyItem(it nodeIter) ast.StructBodyItem {
	// StructBodyItem = { MacroAttr } StructBodyDecl .
	var attrs []ast.MacroAttr
	for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
		attrs = append(attrs, b.buildMacroAttr(it.enter()))
	}
	var inner ast.StructBodyItem
	if !it.done() && it.isNonTerminal() && it.symbol() == StructBodyDecl {
		sub := it.enter()
		if !sub.done() && sub.isNonTerminal() {
			switch sub.symbol() {
			case FuncDecl:
				inner = b.buildFuncDecl(sub.enter())
			case StructField:
				inner = b.buildStructField(sub.enter())
			}
		} else if !sub.done() && sub.tokenType() == KW_CONST {
			sub.skip() // kw_const
			if !sub.done() && sub.isNonTerminal() && sub.symbol() == FuncDecl {
				f := b.buildFuncDecl(sub.enter())
				f.Const = true
				inner = f
			}
		}
	}
	if len(attrs) == 0 || inner == nil {
		return inner
	}
	item, _ := b.attach(attrs, inner.(ast.Stmt)).(ast.StructBodyItem)
	return item
}

// attach records the marks written before a declaration on the declaration
// itself. A statement form that cannot carry one is refused here, where the
// mark's position is known — a mark annotates a declaration, and nothing
// downstream would have anything to annotate.
func (b *builder) attach(attrs []ast.MacroAttr, inner ast.Stmt) ast.Stmt {
	target, ok := inner.(ast.Attributed)
	if !ok {
		b.errorf(attrs[0].Pos, "#[%s] cannot mark %s", attrs[0].MacroName(), ast.DeclFormName(inner))
		return inner
	}
	target.SetMacroAttrs(attrs[0].Pos, attrs)
	return target
}

func (b *builder) buildStructField(it nodeIter) *ast.StructField {
	// StructField = IdentList Type [ assign Expr ] semi .
	f := &ast.StructField{}
	if !it.done() && it.isNonTerminal() && it.symbol() == IdentList {
		sub := it.enter()
		if !sub.done() {
			f.Pos = b.posFromToken(sub.token())
		}
		f.Names, f.NamePositions = b.buildIdentListWithPos(sub)
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		f.Type = b.buildType(it.enter())
	}
	// [ assign Expr ]
	for !it.done() {
		if !it.isNonTerminal() && it.tokenType() == ASSIGN {
			it.skip() // assign
			if !it.done() && it.isNonTerminal() {
				f.Default = b.buildExpr(it.enter())
			}
		} else {
			it.skip() // semi
		}
	}
	return f
}

// --- Enum declaration ---

func (b *builder) buildEnumDecl(it nodeIter) *ast.EnumDef {
	// EnumDecl = kw_enum [ ident ] [ TypeParamList ] ( lbrace { EnumBodyItem (comma|semi) } rbrace | assign Type ) .
	pos := b.posFromToken(it.shift()) // kw_enum
	e := &ast.EnumDef{Pos: pos}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
		e.Name = it.shift().Literal
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == TypeParamList {
		e.TypeParams = b.buildTypeParams(it.enter())
	}
	if alias, ok := b.buildAlias(&it); ok {
		e.Alias = alias
		return e
	}
	lbraceLine, rbraceLine := 0, 0
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LBRACE {
		lbraceLine = it.token().Line
	}
	// `enum[T] { a }`: recovery can end the declaration at its type
	// parameters, and the parse error already says so.
	if it.done() {
		return e
	}
	it.skip() // lbrace
	var list []*ast.EnumMember
	endList := func() {
		b.shareEnumPayloads(list)
		list = nil
	}
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == EnumBodyItem {
			if item := b.buildEnumBodyItem(it.enter()); item != nil {
				e.Body = append(e.Body, item)
				if m, ok := item.(*ast.EnumMember); ok {
					list = append(list, m)
				} else {
					endList()
				}
			}
		} else {
			if !it.isNonTerminal() {
				switch tok := it.token(); tok.Type {
				case SEMICOLON:
					e.IsMultiline = true
					endList()
				case RBRACE:
					rbraceLine = tok.Line
				}
			}
			it.skip() // comma or semi or rbrace
		}
	}
	endList()
	e.Body = interleaveComments(b, lbraceLine, rbraceLine, e.Body,
		func(i ast.EnumBodyItem) int { return bodyItemLine(i) },
		func(c *ast.Comment) ast.EnumBodyItem { return c })
	for _, item := range e.Body {
		if _, ok := item.(*ast.Comment); ok {
			// A comment needs a line of its own, so the body needs lines.
			e.IsMultiline = true
		}
	}
	return e
}

// shareEnumPayloads gives each name of one comma list the type written after
// the next one that has it, so `a, b int` is `a int, b int`.
func (b *builder) shareEnumPayloads(list []*ast.EnumMember) {
	if !slices.ContainsFunc(list, func(m *ast.EnumMember) bool { return m.Payload != nil }) {
		return
	}
	var payload ast.TypeExpr
	for _, m := range slices.Backward(list) {
		switch {
		case m.Payload != nil:
			payload = m.Payload
		case payload == nil || m.Value != nil:
			b.errorf(m.Pos, "member %s has no type in a list where others do: write it on its own line or after a `;`", m.Name)
		default:
			m.Payload, m.SharesPayload = payload, true
		}
	}
}

func (b *builder) buildEnumBodyItem(it nodeIter) ast.EnumBodyItem {
	// EnumBodyItem = { MacroAttr } EnumBodyDecl .
	var attrs []ast.MacroAttr
	for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
		attrs = append(attrs, b.buildMacroAttr(it.enter()))
	}
	var inner ast.EnumBodyItem
	if !it.done() && it.isNonTerminal() && it.symbol() == EnumBodyDecl {
		sub := it.enter()
		if !sub.done() && sub.isNonTerminal() {
			switch sub.symbol() {
			case FuncDecl:
				inner = b.buildFuncDecl(sub.enter())
			case EnumMember:
				inner = b.buildEnumMember(sub.enter())
			}
		} else if !sub.done() && sub.tokenType() == KW_CONST {
			sub.skip() // kw_const
			if !sub.done() && sub.isNonTerminal() && sub.symbol() == FuncDecl {
				f := b.buildFuncDecl(sub.enter())
				f.Const = true
				inner = f
			}
		}
	}
	if len(attrs) == 0 || inner == nil {
		return inner
	}
	item, _ := b.attach(attrs, inner.(ast.Stmt)).(ast.EnumBodyItem)
	return item
}

func (b *builder) buildEnumMember(it nodeIter) *ast.EnumMember {
	m := &ast.EnumMember{}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
		nameTok := it.shift()
		m.Pos = b.posFromToken(nameTok)
		m.Name = nameTok.Literal
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		m.Payload = b.buildType(it.enter())
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
		it.skip() // assign
		if !it.done() && it.isNonTerminal() {
			m.Value = b.buildExpr(it.enter())
		}
	}
	return m
}

// --- Unit declaration ---

func (b *builder) buildUnitDecl(it nodeIter) *ast.UnitDef {
	// UnitDecl = kw_unit [ ident ] ( lbrace [ ArgList ] rbrace | assign Type ) .
	pos := b.posFromToken(it.shift()) // kw_unit
	u := &ast.UnitDef{Pos: pos}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
		u.Name = it.shift().Literal
	}
	if it.done() {
		return u
	}
	if alias, ok := b.buildAlias(&it); ok {
		u.Alias = alias
		return u
	}
	lbraceLine, rbraceLine := 0, 0
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LBRACE {
		lbraceLine = it.token().Line
	}
	it.skip() // lbrace
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == ArgList {
			for _, s := range b.buildUnitSuffixes(it.enter(), &u.IsMultiline) {
				u.Body = append(u.Body, s)
			}
		} else {
			if !it.isNonTerminal() && it.tokenType() == RBRACE {
				rbraceLine = it.token().Line
			}
			it.skip() // rbrace
		}
	}
	u.Body = interleaveComments(b, lbraceLine, rbraceLine, u.Body,
		func(i ast.UnitBodyItem) int { return bodyItemLine(i) },
		func(c *ast.Comment) ast.UnitBodyItem { return c })
	for _, item := range u.Body {
		if _, ok := item.(*ast.Comment); ok {
			// A comment needs a line of its own, so the body needs lines.
			u.IsMultiline = true
		}
	}
	return u
}

func (b *builder) buildUnitSuffixes(it nodeIter, multiline *bool) []*ast.UnitSuffix {
	var suffixes []*ast.UnitSuffix
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == Arg {
			sub := it.enter()
			if s := b.buildUnitSuffix(sub); s != nil {
				suffixes = append(suffixes, s)
			}
		} else {
			if !it.isNonTerminal() && it.tokenType() == SEMICOLON {
				*multiline = true
			}
			it.skip() // comma or semi
		}
	}
	return suffixes
}

func (b *builder) buildUnitSuffix(it nodeIter) *ast.UnitSuffix {
	start := firstToken(it)
	bad := func() *ast.UnitSuffix {
		b.errorf(b.posFromToken(start), "a unit's suffix is a name, or a name = its factor")
		return nil
	}
	if it.done() || it.isNonTerminal() || it.tokenType() != IDENT {
		return bad()
	}
	nameTok := it.shift()
	s := &ast.UnitSuffix{Pos: b.posFromToken(nameTok), Name: nameTok.Literal}
	if !it.done() && it.isNonTerminal() && it.symbol() == IdentArgCont {
		sub := it.enter()
		if sub.done() || sub.isNonTerminal() || sub.tokenType() != ASSIGN {
			return bad()
		}
		sub.skip() // assign
		if !sub.done() && sub.isNonTerminal() {
			s.Factor = b.buildExpr(sub.enter())
		}
	}
	if !it.done() {
		return bad()
	}
	return s
}

// firstToken is the first token under it.
func firstToken(it nodeIter) Token {
	for it.isNonTerminal() {
		it = it.enter()
	}
	return it.token()
}

// --- Style declaration ---

// --- Const/Var declarations ---

func (b *builder) buildConstDecl(it nodeIter) ast.Stmt {
	// ConstDecl = kw_const ( ConstSpec | lparen { ConstSpec } rparen | FuncDecl | ComponentDecl ) .
	pos := b.posFromToken(it.shift()) // kw_const
	if !it.done() && it.isNonTerminal() {
		switch it.symbol() {
		case FuncDecl:
			f := b.buildFuncDecl(it.enter())
			f.Const = true
			return f
		case ComponentDecl:
			s := b.buildComponentDecl(it.enter())
			c, ok := s.(*ast.ComponentDecl)
			if !ok {
				// `const component var/const …`: the context form already says
				// whether it is compile-time; a `const` prefix on top is noise.
				b.errorf(ast.Pos(pos), "a context is declared `component var` or `component const`, without a leading const")
				return s
			}
			c.Const = true
			return c
		}
	}
	c := &ast.ConstDecl{Pos: ast.Pos(pos)}
	openLine := 0
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		c.IsGrouped = true
		openLine = b.posFromToken(it.shift()).Line // lparen
	}
	for !it.done() {
		switch {
		case it.isNonTerminal() && it.symbol() == ConstSpec:
			c.Specs = append(c.Specs, b.buildConstSpec(it.enter()))
		case !it.isNonTerminal() && it.tokenType() == RPAREN:
			c.EndPos = ast.Pos(b.posFromToken(it.shift()))
		default:
			it.skip() // comma
		}
	}
	c.Tail = b.attachSpecComments(openLine, c.EndPos.Line, c.Specs)
	return c
}

func (b *builder) buildConstSpec(it nodeIter) ast.VarSpec {
	// ConstSpec = IdentList [ Type ] [ assign Expr ] .
	var spec ast.VarSpec
	if !it.done() && it.isNonTerminal() && it.symbol() == IdentList {
		spec.Names, spec.NamePositions = b.buildIdentListWithPos(it.enter())
		if len(spec.NamePositions) > 0 {
			spec.Pos = spec.NamePositions[0]
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		spec.Type = b.buildType(it.enter())
	}
	for !it.done() {
		if !it.isNonTerminal() && it.tokenType() == ASSIGN {
			it.skip() // assign
		} else if it.isNonTerminal() {
			spec.Default = b.buildExpr(it.enter())
		} else {
			it.skip()
		}
	}
	return spec
}

func (b *builder) buildVarDecl(it nodeIter) *ast.VarDecl {
	// VarDecl = kw_var VarSpec | kw_var lparen VarSpec { comma VarSpec } rparen .
	pos := b.posFromToken(it.shift()) // kw_var
	v := &ast.VarDecl{Pos: ast.Pos(pos)}
	openLine := 0
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		v.IsGrouped = true
		openLine = b.posFromToken(it.shift()).Line // lparen
	}
	for !it.done() {
		switch {
		case it.isNonTerminal() && it.symbol() == VarSpec:
			v.Specs = append(v.Specs, b.buildVarSpec(it.enter()))
		case !it.isNonTerminal() && it.tokenType() == RPAREN:
			v.EndPos = ast.Pos(b.posFromToken(it.shift()))
		default:
			it.skip() // comma
		}
	}
	v.Tail = b.attachSpecComments(openLine, v.EndPos.Line, v.Specs)
	return v
}

// attachSpecComments hands each spec in a group the comments written above it
// and after it, and returns the ones left between the last spec and the closing
// paren.
//
// A group is not a StmtBlock, so the statement-level pass cannot descend into
// it: everything written inside came out below the whole declaration, in a pile
// and detached from what it documented. A one-line group shares its line with
// whatever follows, so it claims nothing.
func (b *builder) attachSpecComments(openLine, endLine int, specs []ast.VarSpec) []*ast.Comment {
	if openLine == 0 || endLine <= openLine {
		return nil
	}
	prev := openLine
	for i := range specs {
		line := specs[i].Pos.Line
		if line == 0 {
			continue
		}
		specs[i].Leading = b.claimComments(prev, line)
		specs[i].Trailing = b.claimInlineComment(line)
		prev = line
	}
	return b.claimComments(prev, endLine)
}

func (b *builder) buildVarSpec(it nodeIter) ast.VarSpec {
	// VarSpec = IdentList [ Type ] assign Expr { VarHandler } .
	var spec ast.VarSpec
	if !it.done() && it.isNonTerminal() && it.symbol() == IdentList {
		spec.Names, spec.NamePositions = b.buildIdentListWithPos(it.enter())
		if len(spec.NamePositions) > 0 {
			spec.Pos = spec.NamePositions[0]
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		spec.Type = b.buildType(it.enter())
	}
	for !it.done() {
		if !it.isNonTerminal() && it.tokenType() == ASSIGN {
			it.skip()
		} else if it.isNonTerminal() && it.symbol() == VarHandler {
			spec.Handlers = append(spec.Handlers, b.buildAtHandler(it.enter()))
		} else if it.isNonTerminal() {
			spec.Default = b.buildExprNonTerminal(&it)
		} else {
			it.skip()
		}
	}
	return spec
}

// buildAtHandler builds either of the two identical productions
//
//	VarHandler = at ident [ lparen [ ParamList ] rparen ] StmtBlock .
//	EventArg   = at ident [ lparen [ ParamList ] rparen ] StmtBlock .
//
// -- a handler declared on a var and one supplied as an argument are the same
// construct in two positions, so they share a builder.
func (b *builder) buildAtHandler(it nodeIter) ast.EventHandler {
	it.skip() // at
	nameTok := it.shift()
	h := ast.EventHandler{
		Pos:  ast.Pos(b.posFromToken(nameTok)),
		Name: nameTok.Literal,
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		lparen := it.shift()
		if !it.done() && it.isNonTerminal() && it.symbol() == ParamList {
			h.Params = b.buildParamList(it.enter(), lparen.Line)
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
			it.skip() // rparen
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
		h.Body = b.buildStmtBlock(it.enter())
	}
	return h
}

// buildIdentListWithPos returns parallel slices of names and their
// source positions, in iteration order.
func (b *builder) buildIdentListWithPos(it nodeIter) ([]string, []ast.Pos) {
	// IdentList = ident { comma ident } .
	var names []string
	var positions []ast.Pos
	for !it.done() {
		if !it.isNonTerminal() && it.tokenType() == IDENT {
			tok := it.shift()
			names = append(names, tok.Literal)
			positions = append(positions, ast.Pos(b.posFromToken(tok)))
		} else {
			it.skip() // comma
		}
	}
	return names, positions
}

// --- Functions ---

func (b *builder) buildFuncDecl(it nodeIter) *ast.FuncDef {
	// FuncDecl = kw_func FuncName FuncTail .
	pos := b.posFromToken(it.shift()) // kw_func
	f := &ast.FuncDef{Pos: pos}
	if !it.done() && it.isNonTerminal() && it.symbol() == FuncName {
		b.buildFuncName(it.enter(), f)
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == FuncTail {
		b.buildFuncTail(it.enter(), f)
	}
	return f
}

// buildTargetIndex builds the `[name]` or `[pkg.name]` index that names the
// target a declaration implements.
func (b *builder) buildTargetIndex(it nodeIter) ast.Expr {
	// TargetIndex = lbracket ident [ dot ident ] rbracket .
	it.skip() // lbracket
	return b.buildTargetName(&it)
}

// buildTargetName reads a target's name, `ident [ dot ident ]`, as the
// expression it would be anywhere else: a bare name, or a select off one.
// The closing bracket is left for the caller.
func (b *builder) buildTargetName(it *nodeIter) ast.Expr {
	if it.done() || it.isNonTerminal() || it.tokenType() != IDENT {
		return nil
	}
	tok := it.shift()
	return b.buildTargetSelect(it, &ast.IdentExpr{Pos: b.posFromToken(tok), Name: tok.Literal})
}

// buildTargetSelect finishes a target whose first name is already read.
func (b *builder) buildTargetSelect(it *nodeIter, head *ast.IdentExpr) ast.Expr {
	if it.done() || it.isNonTerminal() || it.tokenType() != DOT {
		return head
	}
	dot := it.shift()
	if it.done() || it.isNonTerminal() || it.tokenType() != IDENT {
		return head
	}
	return &ast.SelectExpr{Pos: b.posFromToken(dot), Operand: head, Field: it.shift().Literal}
}

// buildNameBracket reads what follows a declaration's name: its own type
// parameters, the target it overrides, or both. The two open alike, and the
// token after the first name says which: a Type is a constraint, and a `dot`
// or the closing bracket a target.
func (b *builder) buildNameBracket(it nodeIter) (params []ast.TypeParam, target ast.Expr) {
	// NameBracket = lbracket ident ( [ dot ident ] rbracket | TypeParamRest [ TargetIndex ] ) .
	if it.done() || it.isNonTerminal() {
		return nil, nil
	}
	it.skip() // lbracket
	if it.done() || it.isNonTerminal() || it.tokenType() != IDENT {
		return nil, nil
	}
	tok := it.shift()
	if !it.done() && it.isNonTerminal() && it.symbol() == TypeParamRest {
		params = b.buildTypeParamRest(it.enter(), ast.TypeParam{Pos: b.posFromToken(tok), Name: tok.Literal})
		if !it.done() && it.isNonTerminal() && it.symbol() == TargetIndex {
			target = b.buildTargetIndex(it.enter())
		}
		return params, target
	}
	return nil, b.buildTargetSelect(&it, &ast.IdentExpr{Pos: b.posFromToken(tok), Name: tok.Literal})
}

func (b *builder) buildFuncName(it nodeIter, f *ast.FuncDef) {
	// FuncName = ( ident | kw_component ) { dot ident | lbracket ident FuncNameBracket } .
	//
	// The names are joined by dots, and each bracketed list is read by where
	// it stands:
	//   recv[T].method              → RecvTypeParams=[T], Name="recv.method"
	//   ui.select[T].change         → RecvTypeParams=[T], Name="ui.select.change"
	//   name[T any]                 → TypeParams=[T]
	//   name[platform], [html.platform] → Target
	//   name[T any][html.platform]  → both, in that order
	type list struct {
		funcNameList
		pos   ast.Pos
		after int // the number of names read before it
	}
	var names []string
	var lists []list
	for !it.done() {
		if it.isNonTerminal() {
			it.skip()
			continue
		}
		switch it.tokenType() {
		case IDENT, KW_COMPONENT:
			names = append(names, it.shift().Literal)
		case DOT:
			it.skip()
		case LBRACKET:
			open := it.shift()
			if it.done() || it.isNonTerminal() || it.tokenType() != IDENT {
				return
			}
			tok := it.shift()
			head := ast.TypeParam{Pos: b.posFromToken(tok), Name: tok.Literal}
			if it.done() || !it.isNonTerminal() || it.symbol() != FuncNameBracket {
				return
			}
			l := b.buildFuncNameBracket(it.enter(), head)
			lists = append(lists, list{pos: b.posFromToken(open), after: len(names), funcNameList: l})
		default:
			it.skip()
		}
	}
	f.Name = strings.Join(names, ".")
	for _, l := range lists {
		switch {
		case l.after < len(names):
			// Before the last dot: a receiver's names, and only the
			// receiver's -- the list right before the method's name. A
			// constraint there narrows the declaration's: the method is
			// the receiver's only where the type bound satisfies it.
			if l.target != nil {
				b.errorf(l.pos, "a receiver's list names its type parameters, not a target")
				continue
			}
			if l.after != len(names)-1 {
				b.errorf(l.pos, "only the receiver type takes type parameters, the list before the method's name")
				continue
			}
			if l.params != nil {
				if i := slices.IndexFunc(l.params, func(p ast.TypeParam) bool { return p.Default != nil }); i >= 0 {
					b.errorf(l.params[i].Pos, "a receiver's type parameter has no default: the receiver binds it")
					continue
				}
				f.RecvTypeParams = l.params
				continue
			}
			f.RecvTypeParams = l.names
		case l.params != nil:
			if f.TypeParams != nil || f.Target != nil {
				b.errorf(l.pos, "a function's own type parameters come once, before the target it overrides")
				continue
			}
			f.TypeParams = l.params
		default:
			if f.Target != nil {
				b.errorf(l.pos, "a declaration overrides one target")
				continue
			}
			if l.target == nil {
				if len(l.names) != 1 {
					b.errorf(l.pos, "a list of names after a function's name is a receiver's, and is followed by the method's name")
					continue
				}
				l.target = &ast.IdentExpr{Pos: l.names[0].Pos, Name: l.names[0].Name}
			}
			f.Target = l.target
		}
	}
}

// funcNameList is one bracketed list in a function's name: a receiver's
// names, the function's own parameters, or a qualified target.
type funcNameList struct {
	names  []ast.TypeParam
	params []ast.TypeParam
	target ast.Expr
}

// buildFuncNameBracket reads the rest of a bracket in a function's name,
// whose first ident buildFuncName has already read as head. A Type after the
// head is a type parameter list, a `dot` a qualified target, and anything
// else a list of names: a receiver's, or a bare target when it ends the name.
func (b *builder) buildFuncNameBracket(it nodeIter, head ast.TypeParam) funcNameList {
	// FuncNameBracket = rbracket
	//                 | comma ident { comma ident } rbracket
	//                 | dot ident rbracket
	//                 | TypeParamRest .
	if !it.done() && it.isNonTerminal() && it.symbol() == TypeParamRest {
		return funcNameList{params: b.buildTypeParamRest(it.enter(), head)}
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == DOT {
		return funcNameList{target: b.buildTargetSelect(&it, &ast.IdentExpr{Pos: head.Pos, Name: head.Name})}
	}
	out := funcNameList{names: []ast.TypeParam{head}}
	for !it.done() {
		if !it.isNonTerminal() && it.tokenType() == IDENT {
			tok := it.shift()
			out.names = append(out.names, ast.TypeParam{Pos: b.posFromToken(tok), Name: tok.Literal})
			continue
		}
		it.skip() // comma, rbracket
	}
	return out
}

// buildTypeParamRest finishes a function's own list, whose first parameter's
// name buildFuncName has already read as head.
func (b *builder) buildTypeParamRest(it nodeIter, head ast.TypeParam) []ast.TypeParam {
	// TypeParamRest = Type [ assign Type ] { comma TypeParam } rbracket .
	b.buildTypeParamTypes(&it, &head)
	out := []ast.TypeParam{head}
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == TypeParam {
			out = append(out, b.buildTypeParam(it.enter()))
			continue
		}
		it.skip() // comma, rbracket
	}
	return out
}

// buildTypeParamTypes reads a parameter's constraint and its default, if it
// has one: `Type [ assign Type ]`.
func (b *builder) buildTypeParamTypes(it *nodeIter, tp *ast.TypeParam) {
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		tp.Constraint = b.buildType(it.enter())
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
		it.skip() // assign
		if !it.done() && it.isNonTerminal() && it.symbol() == Type {
			tp.Default = b.buildType(it.enter())
		}
	}
}

func (b *builder) buildFuncTail(it nodeIter, f *ast.FuncDef) {
	// FuncTail = lparen [ ParamList ] rparen FuncBodyTail | FuncBodyTail .
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		open := it.shift() // lparen
		if !it.done() && it.isNonTerminal() && it.symbol() == ParamList {
			f.Params = b.buildParamList(it.enter(), open.Line)
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
			it.skip() // rparen
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == FuncBodyTail {
		b.buildFuncBodyTail(it.enter(), f)
	}
}

func (b *builder) buildFuncBodyTail(it nodeIter, f *ast.FuncDef) {
	// FuncBodyTail = fat_arrow Expr | [ Type ] StmtBlock .
	if !it.done() && !it.isNonTerminal() && it.tokenType() == FAT_ARROW {
		it.skip() // fat_arrow
		if !it.done() && it.isNonTerminal() {
			f.Body = b.buildExpr(it.enter())
		}
		return
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		f.ReturnType = b.buildType(it.enter())
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
		f.Block = b.buildStmtBlock(it.enter())
	}
}

func (b *builder) buildTypeParams(it nodeIter) []ast.TypeParam {
	// TypeParamList = lbracket TypeParam { comma TypeParam } rbracket .
	var out []ast.TypeParam
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == TypeParam {
			out = append(out, b.buildTypeParam(it.enter()))
			continue
		}
		it.skip() // lbracket, rbracket, comma
	}
	return out
}

func (b *builder) buildTypeParam(it nodeIter) ast.TypeParam {
	// TypeParam = ident Type [ assign Type ] .
	var tp ast.TypeParam
	if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
		tok := it.shift()
		tp.Pos, tp.Name = b.posFromToken(tok), tok.Literal
	}
	b.buildTypeParamTypes(&it, &tp)
	return tp
}

// buildParamList is the ParamList production read where only ordinary
// parameters are legal — a function, a lambda, a handler. The `:name` and
// `@name` forms the production also admits are refused here, since neither
// binds a name the body can read.
func (b *builder) buildParamList(it nodeIter, openLine int) ast.ParamList {
	var pl ast.ParamList
	var lines []int
	for _, entry := range b.buildParamEntries(it, openLine, &pl.IsMultiline, &lines) {
		p, ok := entry.(ast.Param)
		if !ok {
			e := entry.(ast.EventDecl)
			b.errorf(ast.Pos(e.Pos), "an event is declared on a component, not in this parameter list")
			continue
		}
		if p.Bidirectional {
			b.errorf(p.Pos, "a prop binding is declared on a component, not in this parameter list")
			continue
		}
		if !pl.Pos.IsSet() {
			pl.Pos = p.Pos
		}
		pl.Params = append(pl.Params, p)
	}
	pl.IsMultiline = pl.IsMultiline || spansLines(openLine, lines)
	b.attachParamComments(openLine, &pl)
	return pl
}

// buildPropList is the ParamList production read as a component's declaration,
// where all three forms mean something.
func (b *builder) buildPropList(it nodeIter, openLine int) ast.PropList {
	var pl ast.PropList
	var lines []int
	pl.Props = b.buildParamEntries(it, openLine, &pl.IsMultiline, &lines)
	pl.IsMultiline = pl.IsMultiline || spansLines(openLine, lines)
	b.attachPropComments(openLine, &pl)
	return pl
}

// buildParamEntries walks one ParamList, reporting each entry's line so a
// caller can decide whether the list was written across lines.
func (b *builder) buildParamEntries(it nodeIter, openLine int, multiline *bool, lines *[]int) []ast.ParamOrEventDecl {
	// ParamList = Param { comma Param } [ comma ] .
	var out []ast.ParamOrEventDecl
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == Param {
			p := b.buildParam(it.enter())
			out = append(out, p)
			*lines = append(*lines, propPos(p).Line)
			continue
		}
		if !it.isNonTerminal() && it.tokenType() == SEMICOLON {
			*multiline = true
		}
		it.skip() // comma or semi
	}
	return out
}

func (b *builder) buildParam(it nodeIter) ast.ParamOrEventDecl {
	// Param = { MacroAttr } ( colon ident [ Type ] | at ident [ EventParams | Type ] | kw_const ident [ Type ] | ident [ Type ] ) [ assign Expr ] .
	attrs := b.buildParamAttrs(&it)
	if it.done() {
		return ast.Param{Attrs: attrs}
	}
	// A type with no name: `func(int) bool`, `struct {}` as a parameter.
	if it.isNonTerminal() && it.symbol() == KeywordType {
		t := b.buildType(it.enter())
		return b.unnamedParam(&it, ast.Param{Pos: *t.ExprPos(), Type: t, Attrs: attrs})
	}
	bidi, event, isConst := false, false, false
	switch it.tokenType() {
	case COLON:
		bidi = true
		it.skip()
	case AT:
		event = true
		it.skip()
	case KW_CONST:
		isConst = true
		it.skip()
	}
	// `func f(const)`: recovery leaves the marker with no name after it, and
	// the parse error already says so.
	if it.done() {
		return ast.Param{Attrs: attrs}
	}
	nameTok := it.shift()
	p := ast.Param{
		Pos:           ast.Pos(b.posFromToken(nameTok)),
		Name:          nameTok.Literal,
		Bidirectional: bidi,
		Const:         isConst,
		Attrs:         attrs,
	}
	// A name-led type with no name: `ui.Style`, `list[int]`.
	if !it.done() && !it.isNonTerminal() && it.tokenType() == DOT {
		it.skip() // dot
		nt := &ast.NamedType{Pos: p.Pos, Package: p.Name}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
			nt.Name = it.shift().Literal
		}
		if !it.done() && it.isNonTerminal() && it.symbol() == TypeArgs {
			nt.TypeArgs = b.buildTypeArgs(it.enter())
		}
		return b.unnamedParam(&it, ast.Param{Pos: p.Pos, Type: nt, Attrs: attrs})
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == TypeArgs {
		nt := &ast.NamedType{Pos: p.Pos, Name: p.Name, TypeArgs: b.buildTypeArgs(it.enter())}
		return b.unnamedParam(&it, ast.Param{Pos: p.Pos, Type: nt, Attrs: attrs})
	}
	var evParams ast.ParamList
	evParens := false
	if !it.done() && it.isNonTerminal() && it.symbol() == EventParams {
		// EventParams = lparen [ ParamList ] rparen .
		evParens = true
		inner := it.enter()
		open := inner.shift() // lparen
		if !inner.done() && inner.isNonTerminal() && inner.symbol() == ParamList {
			evParams = b.buildParamList(inner.enter(), open.Line)
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		p.Type = b.buildType(it.enter())
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
		it.skip() // assign
		if !it.done() && it.isNonTerminal() {
			p.Default = b.buildExpr(it.enter())
		}
	}
	if !event {
		return p
	}
	if p.Default != nil {
		b.errorf(p.Pos, "event %q takes no default value", p.Name)
	}
	if p.Type != nil {
		// The list a declaration used to shorten to its one type, which a
		// function's parameter list has no form for.
		b.errorf(p.Pos, "event %q declares its parameters as a function does: @%s(v %s)", p.Name, p.Name, FormatType(p.Type))
	}
	return ast.EventDecl{Pos: b.posFromToken(nameTok), Name: p.Name, Params: evParams, HasParens: evParens, Attrs: attrs}
}

// unnamedParam finishes a parameter that is a type and no name, which only a
// func literal's list admits.
func (b *builder) unnamedParam(it *nodeIter, p ast.Param) ast.Param {
	if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
		it.skip() // assign
		if !it.done() && it.isNonTerminal() {
			p.Default = b.buildExpr(it.enter())
		}
	}
	if !b.unnamedParams {
		b.errorf(p.Pos, "a parameter is named: write name %s", FormatType(p.Type))
	}
	return p
}

// --- Components ---

// buildComponentDecl builds the `component` declaration, which is either an
// ordinary component or -- when kw_var/kw_const follows the keyword -- a
// context declaration (`component var name [Type] = default`). The two share
// the kw_component prefix in the grammar and branch on the next token here.
func (b *builder) buildComponentDecl(it nodeIter) ast.Stmt {
	// ComponentDecl = kw_component ( ( kw_var | kw_const ) ident [ Type ] assign Expr
	//                              | ident [ dot ident ] [ NameBracket ] [ lparen [ ParamList ] rparen ] [ Type ] [ StmtBlock ] ) .
	pos := b.posFromToken(it.shift()) // kw_component
	if !it.done() && !it.isNonTerminal() && (it.tokenType() == KW_VAR || it.tokenType() == KW_CONST) {
		return b.buildContextDecl(&it, pos)
	}
	c := &ast.ComponentDecl{Pos: pos}
	c.Name = it.shift().Literal // ident
	// Optional .ident for qualified component decls (e.g. component sngl.vbox).
	if !it.done() && !it.isNonTerminal() && it.tokenType() == DOT {
		it.skip() // dot
		c.Name = c.Name + "." + it.shift().Literal
	}
	// After the (possibly qualified) name a bracket holds the type
	// parameters, the target the declaration overrides, or both.
	if !it.done() && it.isNonTerminal() && it.symbol() == NameBracket {
		c.TypeParams, c.Target = b.buildNameBracket(it.enter())
	}

	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		c.HasParens = true
		open := it.shift() // lparen
		if !it.done() && it.isNonTerminal() && it.symbol() == ParamList {
			c.Props = b.buildPropList(it.enter(), open.Line)
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
			it.skip() // rparen
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		c.ChildrenType = b.buildType(it.enter())
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
		c.Body = b.buildStmtBlock(it.enter())
	}
	return c
}

// buildContextDecl builds `component var|const name [Type] = default`. it is
// positioned at the kw_var/kw_const token; pos is the kw_component position.
func (b *builder) buildContextDecl(it *nodeIter, pos ast.Pos) *ast.ContextDecl {
	d := &ast.ContextDecl{Pos: pos}
	d.Const = it.tokenType() == KW_CONST
	it.shift() // kw_var | kw_const
	if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
		nameTok := it.shift()
		d.Name = nameTok.Literal
		d.NamePos = b.posFromToken(nameTok)
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == Type {
		d.Type = b.buildType(it.enter())
	}
	for !it.done() {
		if !it.isNonTerminal() && it.tokenType() == ASSIGN {
			it.skip() // assign
		} else if it.isNonTerminal() {
			d.Default = b.buildExpr(it.enter())
		} else {
			it.skip()
		}
	}
	return d
}

// claimInlineComment takes the comment written after code on line, if there is
// one that nothing else has claimed.
func (b *builder) claimInlineComment(line int) *ast.Comment {
	if b.claimed == nil {
		b.claimed = map[int]bool{}
	}
	for i, tok := range b.comments {
		if tok.Line > line {
			break
		}
		if tok.Line != line || b.claimed[i] || !b.isInlineComment(tok) {
			continue
		}
		b.claimed[i] = true
		return b.commentToStmt(tok)
	}
	return nil
}

// attachPropComments hands the props of a list written across lines the
// comments written among them. A list written on one line shares its line with
// whatever follows it, so a comment there is not the list's to take.
func (b *builder) attachPropComments(openLine int, pl *ast.PropList) {
	if !pl.IsMultiline || openLine == 0 {
		return
	}
	prev := openLine
	for i, p := range pl.Props {
		line := propPos(p).Line
		if line == 0 {
			continue
		}
		leading := b.claimComments(prev, line)
		trailing := b.claimInlineComment(line)
		prev = line
		if leading == nil && trailing == nil {
			continue
		}
		switch v := p.(type) {
		case ast.Param:
			v.Leading, v.Trailing = leading, trailing
			pl.Props[i] = v
		case ast.EventDecl:
			v.Leading, v.Trailing = leading, trailing
			pl.Props[i] = v
		}
	}
}

// attachParamComments is attachPropComments for a function's parameters.
func (b *builder) attachParamComments(openLine int, pl *ast.ParamList) {
	if !pl.IsMultiline || openLine == 0 {
		return
	}
	prev := openLine
	for i := range pl.Params {
		line := pl.Params[i].Pos.Line
		if line == 0 {
			continue
		}
		pl.Params[i].Leading = b.claimComments(prev, line)
		pl.Params[i].Trailing = b.claimInlineComment(line)
		prev = line
	}
}

// attachListComments hands the elements of a list written across lines, from
// its opening bracket's line to its closing one's, the comments written among
// them: on lines of their own between one element's end and the next one's
// start, after an element on the line it ends on (its comma's, ends), and
// after the last. A comment inside an element -- a lambda's body -- is the
// element's own.
func (b *builder) attachListComments(le *ast.ListExpr, ends []int, openLine, closeLine int) {
	n := len(le.Elements)
	le.ElemLeading = make([][]*ast.Comment, n)
	le.ElemTrailing = make([]*ast.Comment, n)
	prev := openLine
	for i, el := range le.Elements {
		if el == nil || el.ExprPos() == nil || el.ExprPos().Line == 0 {
			return
		}
		start := el.ExprPos().Line
		if start >= prev {
			le.ElemLeading[i] = b.claimComments(prev, start)
		}
		end := 0
		if i < len(ends) {
			end = ends[i]
		}
		if end == 0 {
			// No comma after the last: it ends where the bracket's line
			// begins, or on the bracket's line itself.
			end = max(start, closeLine-1)
		}
		// Elements sharing a line share its comment: the last one's.
		if i+1 >= n || le.Elements[i+1] == nil || le.Elements[i+1].ExprPos() == nil || le.Elements[i+1].ExprPos().Line > end {
			le.ElemTrailing[i] = b.claimInlineComment(end)
		}
		prev = end + 1
	}
	le.Tail = b.claimComments(prev, closeLine)
}

// propPos is the source position of a component prop, whichever form it takes.
func propPos(p ast.ParamOrEventDecl) ast.Pos {
	switch v := p.(type) {
	case ast.Param:
		return v.Pos
	case ast.EventDecl:
		return v.Pos
	}
	return ast.Pos{}
}

// --- Visual nodes + expression statements ---

func (b *builder) buildVisualOrStmt(it nodeIter) ast.Stmt {
	// VisualOrStmt = StatementPrimary { StmtPostfixOp } [ AssignOp Expr | bangbang ] .

	// Build the primary expression
	var base ast.Expr
	if !it.done() && it.isNonTerminal() && it.symbol() == StatementPrimary {
		base = b.buildStatementPrimary(it.enter())
	}
	if base == nil {
		return nil
	}

	// Apply postfix ops
	var lastBlock *ast.StmtBlock
	var args *ast.ArgList
	var elemID string
	for !it.done() && it.isNonTerminal() && it.symbol() == StmtPostfixOp {
		b.bodyIsLast(lastBlock)
		var id string
		base, lastBlock, args, id = b.applyStmtPostfixOp(it.enter(), base, lastBlock, args)
		if id != "" {
			elemID = id
		}
	}
	// A `name #id(...)` declaration threads its id here; land it on the
	// CallExpr so downstream (VisualNode decomposition, context decls,
	// element-ref calls) reads it from a single field.
	if elemID != "" {
		if call, ok := base.(*ast.CallExpr); ok {
			call.ID = elemID
		}
	}

	// Check for trailing assign or toggle
	if !it.done() {
		b.bodyIsLast(lastBlock)
		if it.isNonTerminal() && it.symbol() == AssignOp {
			op := b.buildAssignOp(it.enter())
			var val ast.Expr
			if !it.done() && it.isNonTerminal() {
				val = b.buildExpr(it.enter())
			}
			if target, ok := base.(ast.TargetExpr); ok && namesStorage(target) {
				return &ast.AssignStmt{
					Pos:    ast.Pos(*base.ExprPos()),
					Target: target,
					Op:     op,
					Value:  val,
				}
			}
			return b.notAssignable(base)
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == BANGBANG {
			it.skip()
			if target, ok := base.(ast.TargetExpr); ok && namesStorage(target) {
				return &ast.ToggleStmt{
					Pos:    ast.Pos(*base.ExprPos()),
					Target: target,
				}
			}
			return b.notAssignable(base)
		}
		if !it.done() && it.isNonTerminal() && it.symbol() == IncDecOp {
			inner := it.enter()
			isDec := false
			if !inner.done() {
				tok := inner.shift()
				if tok.Type == MINUS_MINUS {
					isDec = true
				}
			}
			if target, ok := base.(ast.TargetExpr); ok && namesStorage(target) {
				return &ast.IncDecStmt{
					Pos:    ast.Pos(*base.ExprPos()),
					Target: target,
					IsDec:  isDec,
				}
			}
			return b.notAssignable(base)
		}
	}

	// Visual node: has a block body or args
	if lastBlock != nil || args != nil {
		vn := &ast.VisualNode{
			Pos: ast.Pos(*base.ExprPos()),
		}
		// If base is a CallExpr, decompose: Target = Func, Args = call's args,
		// and carry the element-ref id (`name #id(...)`) onto the node.
		if call, ok := base.(*ast.CallExpr); ok {
			fn, typeArgs := splitTypeArgs(call.Func)
			if target, ok := fn.(ast.TargetExpr); ok && namesNode(target) {
				vn.Target, vn.TypeArgs = target, typeArgs
			} else {
				b.errorf(ast.Pos(*call.Func.ExprPos()), "a node names its component: write name(…) or pkg.name(…)")
			}
			vn.Args = call.Args
			vn.ID = call.ID
			vn.HasParens = true
		} else {
			fn, typeArgs := splitTypeArgs(base)
			if target, ok := fn.(ast.TargetExpr); ok && namesNode(target) {
				vn.Target, vn.TypeArgs = target, typeArgs
			} else {
				b.notAStatement(base)
			}
			if args != nil {
				vn.Args = *args
				vn.HasParens = true
			}
			vn.ID = elemID
		}
		if lastBlock != nil {
			vn.Block = *lastBlock
		}
		return vn
	}

	// Call statement
	if call, ok := base.(*ast.CallExpr); ok {
		return &ast.CallStmt{
			Pos:  ast.Pos(*base.ExprPos()),
			Call: call,
		}
	}

	// Bare expression as a visual node (e.g. `spacer #s`).
	vn := &ast.VisualNode{
		Pos: ast.Pos(*base.ExprPos()),
		ID:  elemID,
	}
	// A bracket on a bare name is a node's type arguments, `spacer[int]`, or
	// an index, `xs[0]`, which is no statement; only the checker knows what
	// the name is, so it is the one that says.
	fn, typeArgs := splitTypeArgs(base)
	if target, ok := fn.(ast.TargetExpr); ok && namesNode(target) {
		vn.Target, vn.TypeArgs = target, typeArgs
	} else {
		b.notAStatement(base)
	}
	return vn
}

// splitTypeArgs reads a node's name off a bracket after it, a bracket after a name: a
// node names its component, so a bracket there can only be the component's
// type arguments. Anything else is handed back whole.
func splitTypeArgs(e ast.Expr) (ast.Expr, []ast.Expr) {
	ix, ok := e.(*ast.IndexExpr)
	if !ok {
		return e, nil
	}
	if target, ok := ix.Operand.(ast.TargetExpr); ok && namesNode(target) {
		return ix.Operand, ix.Indices
	}
	return e, nil
}

// bodyIsLast refuses what follows a node's body, which the grammar admits and
// the statement built from it has nowhere to keep the body beside.
func (b *builder) bodyIsLast(body *ast.StmtBlock) {
	if body != nil {
		b.errorf(body.EndPos, "a node's body ends it: nothing follows on its line")
	}
}

func (b *builder) applyStmtPostfixOp(it nodeIter, base ast.Expr, lastBlock *ast.StmtBlock, lastArgs *ast.ArgList) (ast.Expr, *ast.StmtBlock, *ast.ArgList, string) {
	// StmtPostfixOp = dot ident | hash | lbracket Expr rbracket
	//               | lparen [ ArgList ] rparen | StmtBlock .
	// The last return value carries the element-reference id from a `hash`
	// postfix (`name #id`); the caller attaches it to the enclosing node.
	if it.done() {
		return base, lastBlock, lastArgs, ""
	}

	if it.isNonTerminal() {
		switch it.symbol() {
		case StmtBlock:
			block := b.buildStmtBlock(it.enter())
			return base, &block, lastArgs, ""
		case ArgList:
			args := b.buildArgList(it.enter(), 0)
			return base, lastBlock, &args, ""
		}
		it.skip()
		return base, lastBlock, lastArgs, ""
	}

	tok := it.token()
	switch tok.Type {
	case DOT:
		it.skip() // dot
		if !it.done() && !it.isNonTerminal() {
			next := it.token()
			switch next.Type {
			case IDENT:
				field := it.shift()
				return &ast.SelectExpr{
					Pos:     b.posFromToken(tok),
					Operand: base,
					Field:   field.Literal,
				}, nil, nil, ""
			}
		}
	case HASH:
		// `name #id` — an element-reference declaration. Leave base
		// unchanged and hand the id back to the caller, which lands it on
		// the CallExpr / VisualNode being built.
		ref := it.shift()
		if c := ref.Literal[0]; c >= '0' && c <= '9' {
			b.errorf(b.posFromToken(ref), "element reference #%s is not a name: it starts with a digit", ref.Literal)
		}
		return base, lastBlock, lastArgs, ref.Literal
	case LBRACKET:
		it.skip() // lbracket
		return &ast.IndexExpr{
			Pos:     b.posFromToken(tok),
			Operand: base,
			Indices: b.buildIndexList(&it),
		}, nil, nil, ""
	case LPAREN:
		it.skip() // lparen
		call := &ast.CallExpr{
			Pos:  ast.Pos(b.posFromToken(tok)),
			Func: base,
			Args: ast.ArgList{Pos: ast.Pos(b.posFromToken(tok))},
		}
		if !it.done() && it.isNonTerminal() && it.symbol() == ArgList {
			call.Args = b.buildArgList(it.enter(), tok.Line)
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
			it.skip() // rparen
		}
		if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
			block := b.buildStmtBlock(it.enter())
			return call, &block, nil, ""
		}
		return call, nil, nil, ""
	case LBRACE:
		// StmtBlock path
		if it.isNonTerminal() && it.symbol() == StmtBlock {
			block := b.buildStmtBlock(it.enter())
			return base, &block, lastArgs, ""
		}
	}
	if !it.done() {
		it.skip()
	}
	return base, lastBlock, lastArgs, ""
}

// buildStatementPrimary builds StatementPrimary and CondPrimary alike: the
// latter is the former minus the brace literal, so no alternative it can hold
// is one this does not already build.
func (b *builder) buildStatementPrimary(it nodeIter) ast.Expr {
	// StatementPrimary has the same alternatives as PrimaryExpr minus FuncLit/StructLitBody
	return b.buildPrimaryInner(it, false)
}

// --- StmtBlock ---

func (b *builder) buildStmtBlock(it nodeIter) ast.StmtBlock {
	// StmtBlock = lbrace { [ slashdash ] { MacroAttr } Stmt semi } rbrace .
	var block ast.StmtBlock
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LBRACE {
		tok := it.shift()
		block.Pos = ast.Pos(b.posFromToken(tok))
	}
	for !it.done() {
		if !it.isNonTerminal() {
			tok := it.token()
			if tok.Type == RBRACE {
				if tok.Line > block.Pos.Line {
					block.IsMultiline = true
				}
				block.EndPos = ast.Pos(b.posFromToken(tok))
				it.skip()
				continue
			}
			if tok.Type == SLASHDASH {
				it.skip() // slashdash
				// consume any MacroAttr non-terminals after slashdash
				for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
					it.skip()
				}
				if !it.done() && it.isNonTerminal() && it.symbol() == Stmt {
					inner := b.buildStmt(it.enter())
					block.Stmts = append(block.Stmts, &ast.DisabledDecl{
						Inner: inner,
					})
				}
				continue
			}
			if tok.Type == SEMICOLON {
				block.IsMultiline = true
			}
			it.skip() // semi
			continue
		}
		if it.symbol() == MacroAttr {
			// Collect consecutive MacroAttr non-terminals.
			var attrs []ast.MacroAttr
			for !it.done() && it.isNonTerminal() && it.symbol() == MacroAttr {
				attrs = append(attrs, b.buildMacroAttr(it.enter()))
			}
			if !it.done() && it.isNonTerminal() && it.symbol() == Stmt {
				if inner := b.buildStmt(it.enter()); inner != nil {
					block.Stmts = append(block.Stmts, b.attach(attrs, inner))
				}
			} else {
				b.errorf(attrs[0].Pos, "macro attribute has no following declaration")
			}
		} else if it.symbol() == Stmt {
			s := b.buildStmt(it.enter())
			if s != nil {
				block.Stmts = append(block.Stmts, s)
			}
		} else {
			it.skip()
		}
	}
	return block
}

// --- Control flow ---

func (b *builder) buildIfNode(it nodeIter) *ast.IfStmt {
	// IfNode = kw_if CondExpr StmtBlock [ kw_else ( IfNode | StmtBlock ) ] .
	pos := b.posFromToken(it.shift()) // kw_if
	stmt := &ast.IfStmt{Pos: pos}
	if !it.done() && it.isNonTerminal() && it.symbol() == CondExpr {
		stmt.Cond = b.buildCondExpr(it.enter())
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
		stmt.Body = b.buildStmtBlock(it.enter())
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == KW_ELSE {
		it.skip() // kw_else
		if !it.done() && it.isNonTerminal() {
			switch it.symbol() {
			case IfNode:
				// `else if`: desugar the chained IfNode into a nested IfStmt
				// wrapped in a synthetic block, reusing IfStmt.Else StmtBlock
				// so no new AST shape is needed downstream.
				nested := b.buildIfNode(it.enter())
				stmt.Else = ast.StmtBlock{Pos: nested.Pos, Stmts: []ast.Stmt{nested}}
			case StmtBlock:
				stmt.Else = b.buildStmtBlock(it.enter())
			}
		}
	}
	return stmt
}

func (b *builder) buildForNode(it nodeIter) *ast.ForStmt {
	// ForNode = kw_for ( kw_var [ amp ] ident [ comma [ amp ] ident ] assign CondExpr | [ CondExpr ] ) StmtBlock [ kw_else StmtBlock ] .
	//
	// `var` is what distinguishes a loop that declares its element from one
	// that declares nothing (`for seq.count(3) { }`), so its absence is the
	// whole of the second form: the CondExpr, when there is one, is the head.
	// Absent, Iter stays nil and the loop is `for { }` -- what the head
	// expression *is* (iterable, condition, or nothing) is the checker's call.
	pos := b.posFromToken(it.shift()) // kw_for
	stmt := &ast.ForStmt{Pos: pos}
	declares := !it.done() && !it.isNonTerminal() && it.tokenType() == KW_VAR
	if declares {
		it.skip() // kw_var
		if !it.done() && !it.isNonTerminal() && it.tokenType() == AMP {
			it.skip() // & — bind the element var as ref[T]
			stmt.KeyRef = true
		}
		stmt.Key = it.shift().Literal // ident
		if !it.done() && !it.isNonTerminal() && it.tokenType() == COMMA {
			it.skip() // comma
			if !it.done() && !it.isNonTerminal() && it.tokenType() == AMP {
				it.skip() // & on the second (element) var
				stmt.ValueRef = true
			}
			stmt.Value = it.shift().Literal
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
			it.skip() // assign
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == CondExpr {
		stmt.Iter = b.buildCondExpr(it.enter())
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
		stmt.Body = b.buildStmtBlock(it.enter())
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == KW_ELSE {
		it.skip() // kw_else
		if !it.done() && it.isNonTerminal() && it.symbol() == StmtBlock {
			stmt.Else = b.buildStmtBlock(it.enter())
		}
	}
	return stmt
}

func (b *builder) buildMatch(it nodeIter) ast.Match {
	// Match    = kw_match [ kw_var ident assign CondExpr | CondExpr ] lbrace [ semi ] [ MatchArm { semi [ MatchArm ] } ] rbrace .
	// MatchArm = ( kw_else | CondExpr { comma CondExpr } ) ( StmtBlock | fat_arrow Expr ) .
	m := ast.Match{Pos: b.posFromToken(it.shift())} // kw_match
	if !it.done() && !it.isNonTerminal() && it.tokenType() == KW_VAR {
		it.skip() // kw_var
		if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
			tok := it.shift()
			m.Bind, m.BindPos = tok.Literal, ast.Pos(b.posFromToken(tok))
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
			it.skip() // assign
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == CondExpr {
		m.Subject = b.buildCondExpr(it.enter())
	}
	prev := m.Pos.Line
	var arm *ast.MatchArm
	// endArm takes the comment written after the arm on the line it ends on,
	// which is the line of the separator or brace that follows it.
	endArm := func(line int) {
		if arm != nil {
			arm.Trailing = b.claimInlineComment(line)
			prev = line
			arm = nil
		}
	}
	for !it.done() {
		if it.isNonTerminal() {
			if it.symbol() != MatchArm {
				it.skip()
				continue
			}
			arm = b.buildMatchArm(it.enter())
			arm.Leading = b.claimComments(prev, arm.Pos.Line)
			m.Arms = append(m.Arms, arm)
			continue
		}
		tok := it.shift()
		switch tok.Type {
		case LBRACE:
			m.Head = b.claimInlineComment(tok.Line)
			prev = tok.Line
		case SEMICOLON:
			endArm(tok.Line)
		case RBRACE:
			endArm(tok.Line)
			m.Tail = b.claimComments(prev, tok.Line)
			m.EndPos = ast.Pos(b.posFromToken(tok))
		}
	}
	return m
}

func (b *builder) buildMatchArm(it nodeIter) *ast.MatchArm {
	arm := &ast.MatchArm{}
	for !it.done() {
		if !it.isNonTerminal() {
			tok := it.shift()
			switch tok.Type {
			case KW_ELSE:
				arm.Else = true
				arm.Pos = b.posFromToken(tok)
			case FAT_ARROW:
				if !it.done() && it.isNonTerminal() {
					arm.Value = b.buildExpr(it.enter())
				}
			}
			continue
		}
		switch it.symbol() {
		case CondExpr:
			p := b.buildCondExpr(it.enter())
			if p == nil {
				continue
			}
			if len(arm.Patterns) == 0 {
				arm.Pos = *p.ExprPos()
			}
			arm.Patterns = append(arm.Patterns, p)
		case StmtBlock:
			arm.Body = b.buildStmtBlock(it.enter())
		default:
			it.skip()
		}
	}
	return arm
}

// --- Expressions ---

func (b *builder) buildExpr(it nodeIter) ast.Expr {
	// Expr = TernaryExpr .
	if it.done() {
		return nil
	}
	if it.isNonTerminal() && it.symbol() == TernaryExpr {
		return b.buildTernaryExpr(it.enter())
	}
	return b.buildAnyExpr(&it)
}

// buildCondExpr builds an `if`'s, a `for`'s or a `match`'s head. CondExpr is
// TernaryExpr's shape rather than Expr's: built as an Expr, its first operand
// was the whole head and a `? … : …` after it was dropped.
func (b *builder) buildCondExpr(it nodeIter) ast.Expr {
	return b.buildTernaryExpr(it)
}

// buildExprNonTerminal builds an expression from the current non-terminal.
func (b *builder) buildExprNonTerminal(it *nodeIter) ast.Expr {
	if it.done() || !it.isNonTerminal() {
		return nil
	}
	sym := it.symbol()
	sub := it.enter()
	return b.buildExprBySymbol(sym, sub)
}

func (b *builder) buildExprBySymbol(sym Symbol, it nodeIter) ast.Expr {
	switch sym {
	case Expr:
		return b.buildExpr(it)
	case CondExpr:
		return b.buildCondExpr(it)
	case TernaryExpr:
		return b.buildTernaryExpr(it)
	case OrExpr, CondOrExpr:
		return b.buildBinaryChain(it, sym)
	case AndExpr, CondAndExpr:
		return b.buildBinaryChain(it, sym)
	case EqExpr, CondEqExpr:
		return b.buildBinaryChain(it, sym)
	case CmpExpr, CondCmpExpr:
		return b.buildBinaryChain(it, sym)
	case AddExpr, CondAddExpr:
		return b.buildBinaryChain(it, sym)
	case MulExpr, CondMulExpr:
		return b.buildBinaryChain(it, sym)
	case UnaryExpr, CondUnaryExpr:
		return b.buildUnaryExpr(it)
	case PostfixExpr, CondPostfixExpr:
		return b.buildPostfixExpr(it)
	case PrimaryExpr:
		return b.buildPrimaryExpr(it)
	case InterpStr:
		return b.buildInterpStr(it)
	case TripleInterp:
		return b.buildTripleInterp(it)
	case I18nInterpStr:
		return b.buildI18nInterpStr(it)
	case I18nTriple:
		return b.buildI18nTriple(it)
	case AnonStructLit:
		return b.buildAnonStructLit(it)
	case FuncLit:
		return b.buildFuncLit(it)
	case StructLitBody:
		// Shouldn't reach here standalone — handled in PrimaryExpr and PostfixOp
		return nil
	}
	return nil
}

// buildAnyExpr handles both terminal and non-terminal expressions at current position.
func (b *builder) buildAnyExpr(it *nodeIter) ast.Expr {
	if it.done() {
		return nil
	}
	if it.isNonTerminal() {
		return b.buildExprNonTerminal(it)
	}
	return b.buildTerminalExpr(it)
}

func (b *builder) buildTerminalExpr(it *nodeIter) ast.Expr {
	tok := it.shift()
	return b.tokenToExpr(tok)
}

func (b *builder) tokenToExpr(tok Token) ast.Expr {
	pos := b.posFromToken(tok)
	switch tok.Type {
	case INT:
		return &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralInt, Raw: tok.Literal}
	case FLOAT:
		return &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralFloat, Raw: tok.Literal}
	case STR_FULL:
		return &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralStringQuoted, Raw: tok.Literal}
	case TRIPLE_FULL:
		return &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralStringTrippleQuoted, Raw: tok.Literal}
	case I18N_STR_FULL:
		lit := &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralStringQuoted, Raw: tok.Literal}
		return &ast.I18nInterpExpr{Pos: ast.Pos(pos), Parts: []ast.Expr{lit}, Style: ast.StyleDouble}
	case I18N_TRIPLE_FULL:
		lit := &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralStringTrippleQuoted, Raw: tok.Literal}
		return &ast.I18nInterpExpr{Pos: ast.Pos(pos), Parts: []ast.Expr{lit}, Style: ast.StyleTriple}
	case RAW_STRING:
		return &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralStringBackticked, Raw: tok.Literal}
	case HASH:
		// `#…` in value position is a color literal; the checker validates the
		// hex shape and reports `invalid color literal` otherwise. (As a
		// postfix it is instead an element reference; see applyStmtPostfixOp.)
		return &ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralColor, Raw: "#" + tok.Literal}
	case UNIT_LITERAL:
		return &ast.UnitLiteral{
			Pos:         ast.Pos(pos),
			LiteralExpr: ast.LiteralExpr{Pos: ast.Pos(pos), Kind: ast.LiteralUnit, Raw: tok.Literal},
			Suffix:      extractUnitSuffix(tok.Literal),
		}
	case IDENT:
		// true, false and null are declarations in sngl:builtin, not names
		// the parser knows. Recognizing them here made them unshadowable and
		// put three names in the grammar that the language does not reserve.
		return &ast.IdentExpr{Pos: ast.Pos(pos), Name: tok.Literal}
	}
	return &ast.IdentExpr{Pos: ast.Pos(pos), Name: tok.Literal}
}

func (b *builder) buildTernaryExpr(it nodeIter) ast.Expr {
	// TernaryExpr = OrExpr [ question Expr colon Expr ] .
	// CondExpr    = CondOrExpr [ question Expr colon CondExpr ] .
	if it.done() {
		return nil
	}
	var base ast.Expr
	if it.isNonTerminal() {
		base = b.buildExprNonTerminal(&it)
	} else {
		base = b.buildTerminalExpr(&it)
	}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == QUESTION {
		it.skip() // question
		var then, els ast.Expr
		if !it.done() && it.isNonTerminal() {
			then = b.buildExpr(it.enter())
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == COLON {
			it.skip() // colon
		}
		// By its symbol: a head's is a CondExpr, which may be a ternary of
		// its own, and built as an Expr kept only the operand before its `?`.
		if !it.done() && it.isNonTerminal() {
			els = b.buildExprNonTerminal(&it)
		}
		return &ast.TernaryExpr{
			Pos:  ast.Pos(*base.ExprPos()),
			Cond: base,
			Then: then,
			Else: els,
		}
	}
	return base
}

func (b *builder) buildBinaryChain(it nodeIter, level Symbol) ast.Expr {
	// Pattern: SubExpr { OpSymbol SubExpr } .
	if it.done() {
		return nil
	}
	var left ast.Expr
	if it.isNonTerminal() {
		left = b.buildExprNonTerminal(&it)
	} else {
		left = b.buildTerminalExpr(&it)
	}

	for !it.done() {
		if !it.isNonTerminal() {
			// land/lor appear as bare terminals in OrExpr/AndExpr.
			tt := it.tokenType()
			if tt == AND || tt == OR {
				it.shift()
				op := tokenToBinaryOp(tt)
				var right ast.Expr
				if !it.done() && it.isNonTerminal() {
					right = b.buildExprNonTerminal(&it)
				}
				if right != nil {
					left = &ast.BinaryExpr{
						Pos:   ast.Pos(*left.ExprPos()),
						Op:    op,
						Left:  left,
						Right: right,
					}
				}
				continue
			}
			// Skip unexpected terminals.
			it.skip()
			continue
		}
		sym := it.symbol()
		// Check if this is an operator symbol
		if isOpSymbol(sym) {
			op := b.buildBinaryOp(it.enter())
			var right ast.Expr
			if !it.done() && it.isNonTerminal() {
				right = b.buildExprNonTerminal(&it)
			}
			if right != nil {
				left = &ast.BinaryExpr{
					Pos:   ast.Pos(*left.ExprPos()),
					Op:    op,
					Left:  left,
					Right: right,
				}
			}
		} else {
			// Sub-expression from inner level
			left = b.buildExprNonTerminal(&it)
		}
	}
	return left
}

func isOpSymbol(s Symbol) bool {
	switch s {
	case EqOp, CmpOp, AddOp, MulOp:
		return true
	}
	return false
}

func (b *builder) buildBinaryOp(it nodeIter) ast.BinaryOp {
	if it.done() {
		return ast.BinAdd
	}
	tok := it.shift()
	return tokenToBinaryOp(tok.Type)
}

func tokenToBinaryOp(t TokenType) ast.BinaryOp {
	switch t {
	case PLUS:
		return ast.BinAdd
	case MINUS:
		return ast.BinSub
	case STAR:
		return ast.BinMul
	case SLASH:
		return ast.BinDiv
	case PERCENT:
		return ast.BinMod
	case EQ:
		return ast.BinEq
	case NEQ:
		return ast.BinNeq
	case LT:
		return ast.BinLt
	case LTE:
		return ast.BinLte
	case GT:
		return ast.BinGt
	case GTE:
		return ast.BinGte
	case AND:
		return ast.BinAnd
	case OR:
		return ast.BinOr
	}
	return ast.BinAdd
}

func (b *builder) buildUnaryExpr(it nodeIter) ast.Expr {
	// UnaryExpr = PostfixExpr | bang UnaryExpr | minus UnaryExpr
	//           | amp UnaryExpr | star UnaryExpr | kw_const UnaryExpr .
	if it.done() {
		return nil
	}
	if it.isNonTerminal() {
		return b.buildExprNonTerminal(&it)
	}
	tok := it.token()
	switch tok.Type {
	case BANG:
		pos := b.posFromToken(it.shift())
		operand := b.buildAnyExpr(&it)
		return &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryNot, Operand: operand}
	case KW_CONST:
		pos := b.posFromToken(it.shift())
		operand := b.buildAnyExpr(&it)
		return &ast.ConstExpr{Pos: ast.Pos(pos), Operand: operand}
	case MINUS:
		pos := b.posFromToken(it.shift())
		operand := b.buildAnyExpr(&it)
		return &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryNeg, Operand: operand}
	case AMP:
		pos := b.posFromToken(it.shift())
		operand := b.buildAnyExpr(&it)
		return &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryAddr, Operand: operand}
	case STAR:
		pos := b.posFromToken(it.shift())
		operand := b.buildAnyExpr(&it)
		return &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryDeref, Operand: operand}
	}
	return b.buildTerminalExpr(&it)
}

func (b *builder) buildPostfixExpr(it nodeIter) ast.Expr {
	// PostfixExpr = PrimaryExpr { ExprPostfixOp } .
	// CondPostfixExpr = CondPrimary { CondPostfixOp } .
	if it.done() {
		return nil
	}
	var base ast.Expr
	if it.isNonTerminal() {
		switch it.symbol() {
		case PrimaryExpr:
			base = b.buildPrimaryExpr(it.enter())
		case StatementPrimary, CondPrimary:
			base = b.buildStatementPrimary(it.enter())
		default:
			base = b.buildAnyExpr(&it)
		}
	} else {
		base = b.buildAnyExpr(&it)
	}

	for !it.done() && it.isNonTerminal() && (it.symbol() == ExprPostfixOp || it.symbol() == CondPostfixOp) {
		base = b.buildExprPostfixOp(it.enter(), base)
	}
	return base
}

func (b *builder) buildExprPostfixOp(it nodeIter, base ast.Expr) ast.Expr {
	// ExprPostfixOp = dot ident [StructLitBody] | dot at ident | dot elem_ref
	//              | elem_ref | lbracket Expr rbracket | lparen [ArgList] rparen .
	if it.done() {
		return base
	}
	if it.isNonTerminal() {
		// Could be ArgList inside lparen..rparen
		sym := it.symbol()
		switch sym {
		case ArgList:
			call := &ast.CallExpr{Pos: ast.Pos(*base.ExprPos()), Func: base}
			call.Args = b.buildArgList(it.enter(), 0)
			return call
		case StructLitBody:
			// StructLitBody after dot ident — qualified struct lit
			// base should be a SelectExpr from the preceding dot ident
			if sel, ok := base.(*ast.SelectExpr); ok {
				s := &ast.StructExpr{
					Pos:     ast.Pos(*sel.Operand.ExprPos()),
					Package: identName(sel.Operand),
					Name:    sel.Field,
				}
				s.Fields = b.buildStructLitFields(it.enter(), &s.Multiline)
				return s
			}
			it.skip()
			return base
		}
		it.skip()
		return base
	}

	tok := it.token()
	switch tok.Type {
	case DOT:
		it.skip() // dot
		if it.done() {
			return base
		}
		if !it.isNonTerminal() {
			next := it.token()
			switch next.Type {
			case IDENT:
				field := it.shift()
				sel := &ast.SelectExpr{
					Pos:     b.posFromToken(tok),
					Operand: base,
					Field:   field.Literal,
				}
				// Check for StructLitBody after dot ident
				if !it.done() && it.isNonTerminal() && it.symbol() == StructLitBody {
					s := &ast.StructExpr{
						Pos:     ast.Pos(*base.ExprPos()),
						Package: identName(base),
						Name:    field.Literal,
					}
					s.Fields = b.buildStructLitFields(it.enter(), &s.Multiline)
					return s
				}
				return sel
			}
		}
	case LBRACKET:
		it.skip() // lbracket
		ix := &ast.IndexExpr{
			Pos:     b.posFromToken(tok),
			Operand: base,
			Indices: b.buildIndexList(&it),
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == RBRACKET {
			it.skip() // rbracket
		}
		// `Box[int]{v=1}` and `pkg.Box[int]{v=1}`: a struct literal of a
		// generic type, its arguments written after the name.
		if !it.done() && it.isNonTerminal() && it.symbol() == StructLitBody {
			if pkg, name, ok := structLitName(base); ok {
				s := &ast.StructExpr{Pos: ast.Pos(*base.ExprPos()), Package: pkg, Name: name, TypeArgs: ix.Indices}
				s.Fields = b.buildStructLitFields(it.enter(), &s.Multiline)
				return s
			}
			b.errorf(ast.Pos(*base.ExprPos()), "a struct literal names its type: write Name[…]{…} or pkg.Name[…]{…}")
			it.skip()
		}
		return ix
	case LPAREN:
		it.skip() // lparen
		call := &ast.CallExpr{Pos: ast.Pos(b.posFromToken(tok)), Func: base, Args: ast.ArgList{Pos: ast.Pos(b.posFromToken(tok))}}
		if !it.done() && it.isNonTerminal() && it.symbol() == ArgList {
			call.Args = b.buildArgList(it.enter(), tok.Line)
		}
		// rparen
		return call
	}
	it.skip()
	return base
}

// buildIndexList reads what a bracket holds, `IndexList`, leaving the closing
// bracket for the caller: each an expression or a type no expression spells,
// which is an ast.TypeExpr in the list.
func (b *builder) buildIndexList(it *nodeIter) []ast.Expr {
	if it.done() || !it.isNonTerminal() || it.symbol() != IndexList {
		return nil
	}
	lit := it.enter()
	var out []ast.Expr
	for !lit.done() {
		if lit.isNonTerminal() && lit.symbol() == IndexElem {
			// IndexElem = Expr | kw_component … | ellipsis Type | EnumDecl | UnitDecl .
			el := lit.enter()
			if !el.done() && el.isNonTerminal() && el.symbol() == Expr {
				out = append(out, b.buildExpr(el.enter()))
			} else if t := b.buildType(el); t != nil {
				out = append(out, t)
			}
			continue
		}
		lit.skip() // comma
	}
	return out
}

// structLitName is the type a struct literal written after an index names: a
// bare name or a name qualified by a package.
func structLitName(e ast.Expr) (pkg, name string, ok bool) {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return "", x.Name, true
	case *ast.SelectExpr:
		if id, isID := x.Operand.(*ast.IdentExpr); isID {
			return id.Name, x.Field, true
		}
	}
	return "", "", false
}

func (b *builder) buildPrimaryExpr(it nodeIter) ast.Expr {
	return b.buildPrimaryInner(it, true)
}

// buildPrimaryInner handles both PrimaryExpr and StatementPrimary.
// exprContext=true enables FuncLit and StructLitBody on ident.
func (b *builder) buildPrimaryInner(it nodeIter, exprContext bool) ast.Expr {
	if it.done() {
		return nil
	}

	if it.isNonTerminal() {
		sym := it.symbol()
		switch sym {
		case InterpStr:
			return b.buildInterpStr(it.enter())
		case TripleInterp:
			return b.buildTripleInterp(it.enter())
		case I18nInterpStr:
			return b.buildI18nInterpStr(it.enter())
		case I18nTriple:
			return b.buildI18nTriple(it.enter())
		case AnonStructLit:
			return b.buildAnonStructLit(it.enter())
		case Match:
			return &ast.MatchExpr{Match: b.buildMatch(it.enter())}
		case FuncLit:
			if exprContext {
				return b.buildFuncLit(it.enter())
			}
			it.skip()
			return nil
		case StructLitBody:
			// This shouldn't appear standalone in PrimaryExpr
			it.skip()
			return nil
		case ListBody:
			le := &ast.ListExpr{}
			le.Elements = b.buildListBody(it.enter(), &le.IsMultiline)
			return le
		case StructDecl:
			// `struct { … }{ … }`: the value of an inline anonymous type.
			// With no literal after it the declaration is the type itself,
			// which is what a type argument is, `Box[struct {}]`.
			anon := b.buildStructDecl(it.enter())
			if it.done() || !it.isNonTerminal() || it.symbol() != StructLitBody {
				return anon
			}
			x := &ast.StructExpr{Anon: anon}
			if anon != nil {
				x.Pos = anon.Pos
			}
			if !it.done() && it.isNonTerminal() && it.symbol() == StructLitBody {
				x.Fields = b.buildStructLitFields(it.enter(), &x.Multiline)
			}
			return x
		case ImportExpr:
			x := b.buildImportExpr(it.enter())
			if x == nil {
				return nil
			}
			if !it.done() && it.isNonTerminal() && it.symbol() == StructLitBody {
				x.Fields = b.buildStructLitFields(it.enter(), &x.Multiline)
			}
			return x
		}
		return b.buildExprBySymbol(sym, it.enter())
	}

	tok := it.token()
	switch tok.Type {
	case STAR:
		// `*x = 9`: a statement writing through a reference.
		pos := b.posFromToken(it.shift())
		var operand ast.Expr
		if !it.done() && it.isNonTerminal() && it.symbol() == StatementPrimary {
			operand = b.buildStatementPrimary(it.enter())
		}
		return &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryDeref, Operand: operand}
	case LPAREN:
		it.skip() // lparen
		var inner ast.Expr
		if !it.done() && it.isNonTerminal() {
			inner = b.buildExpr(it.enter())
		}
		if !it.done() {
			it.skip() // rparen
		}
		if inner == nil {
			return nil
		}
		return &ast.ParenExpr{Pos: ast.Pos(b.posFromToken(tok)), Inner: inner}
	case LBRACKET:
		open := it.shift() // lbracket
		le := &ast.ListExpr{Pos: ast.Pos(b.posFromToken(open))}
		var ends []int
		if !it.done() && it.isNonTerminal() && it.symbol() == ListBody {
			le.Elements, ends = b.buildListBodyEnds(it.enter(), &le.IsMultiline)
		}
		if !it.done() {
			// The brackets say whether the list was written across lines; a
			// trailing comma inserts no semicolon for the body to see.
			if !it.isNonTerminal() && it.token().Line > open.Line {
				le.IsMultiline = true
				b.attachListComments(le, ends, open.Line, it.token().Line)
			}
			it.skip() // rbracket
		}
		return le
	case IDENT:
		identTok := it.shift()
		// In expression context, ident may be followed by StructLitBody
		if exprContext && !it.done() && it.isNonTerminal() && it.symbol() == StructLitBody {
			s := &ast.StructExpr{
				Pos:  ast.Pos(b.posFromToken(identTok)),
				Name: identTok.Literal,
			}
			s.Fields = b.buildStructLitFields(it.enter(), &s.Multiline)
			return s
		}
		return b.tokenToExpr(identTok)
	default:
		return b.tokenToExpr(it.shift())
	}
}

// buildImportExpr builds import("scheme://path").Name, the declaration an
// encoded value names. Outside a native-value parse it is an error and no
// expression at all: a hand-written program must not be able to claim a
// foreign declaration the compiler would then trust.
func (b *builder) buildImportExpr(it nodeIter) *ast.StructExpr {
	// ImportExpr = kw_import lparen str_full rparen dot ident .
	pos := ast.Pos(b.posFromToken(it.shift())) // kw_import
	if !b.nativeMode {
		b.errorf(pos, "import is not an expression")
		return nil
	}
	it.skip() // lparen
	path := stripQuotes(it.shift().Literal)
	it.skip() // rparen
	it.skip() // dot
	return &ast.StructExpr{Pos: pos, Native: &ast.NativeRef{Path: path, Name: it.shift().Literal}}
}

// --- Composite literals ---

func (b *builder) buildStructLitFields(it nodeIter, multiline *bool) []ast.StructFieldLit {
	// StructLitBody = lbrace [ AnonField { (comma | semi) AnonField } ] rbrace .
	var fields []ast.StructFieldLit
	openLine := 0
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == AnonField {
			r := b.buildAnonField(it.enter())
			// A named struct's literal has fields, not keys: an entry an
			// anonymous literal would read as a map's -- `P{func test="a"}`
			// -- was kept as a field with no name and no value.
			if r.IsMap {
				b.errorf(r.MapEntry.Pos, "expected `name = value`: a struct literal's field is named by a bare name")
				continue
			}
			fields = append(fields, r.StructField)
		} else {
			switch tok := it.token(); tok.Type {
			case SEMICOLON:
				*multiline = true
			case LBRACE:
				openLine = tok.Line
			case RBRACE:
				// The braces say whether the literal was written across
				// lines; a trailing comma inserts no semicolon to see.
				if openLine > 0 && tok.Line > openLine {
					*multiline = true
				}
			}
			it.skip() // lbrace, rbrace, comma, semi
		}
	}
	return fields
}

// anonFieldResult holds the parsed result of one AnonField node.
// When IsMap is true, the MapEntry field is valid; otherwise StructField is valid.
// IsMap is set when the key is a non-identifier expression (forces MapLit at parse time).
type anonFieldResult struct {
	IsMap       bool
	StructField ast.StructFieldLit
	MapEntry    ast.MapEntry
}

func (b *builder) buildAnonStructLit(it nodeIter) ast.Expr {
	// AnonStructLit = lbrace [ AnonField { (comma | semi) AnonField } ] rbrace .
	var pos ast.Pos
	var items []anonFieldResult
	anyNonIdent, multiline := false, false
	openLine := 0
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == AnonField {
			r := b.buildAnonField(it.enter())
			items = append(items, r)
			if r.IsMap {
				anyNonIdent = true
				if !pos.IsSet() {
					pos = r.MapEntry.Pos
				}
			}
		} else {
			switch tok := it.token(); tok.Type {
			case LBRACE:
				openLine = tok.Line
				if !pos.IsSet() {
					pos = ast.Pos(b.posFromToken(tok))
				}
			case SEMICOLON:
				multiline = true
			case RBRACE:
				// The braces say whether the literal was written across
				// lines; a trailing comma inserts no semicolon to see.
				if openLine > 0 && tok.Line > openLine {
					multiline = true
				}
			}
			it.skip() // lbrace, rbrace, comma, semi
		}
	}
	if !anyNonIdent {
		s := &ast.StructExpr{Pos: pos, Multiline: multiline}
		for _, r := range items {
			s.Fields = append(s.Fields, r.StructField)
		}
		return s
	}
	// One key that is no bare name makes the literal a map, in which a bare
	// name is a key too.
	m := &ast.MapLit{Pos: pos, Multiline: multiline}
	for _, r := range items {
		switch f := r.StructField; {
		case r.IsMap:
			m.Entries = append(m.Entries, r.MapEntry)
		case f.Spread:
			at := pos
			if f.Value != nil {
				at = *f.Value.ExprPos()
			}
			b.errorf(at, "spread not supported in map literal")
		case f.Name != "":
			m.Entries = append(m.Entries, ast.MapEntry{Pos: f.NamePos, Key: &ast.IdentExpr{Pos: f.NamePos, Name: f.Name}, Value: f.Value})
		}
	}
	return m
}

func (b *builder) buildAnonField(it nodeIter) anonFieldResult {
	// AnonField = ellipsis Expr | Expr assign Expr .
	if it.done() {
		return anonFieldResult{}
	}
	if !it.isNonTerminal() && it.tokenType() == ELLIPSIS {
		it.skip() // ellipsis
		var val ast.Expr
		if !it.done() && it.isNonTerminal() {
			val = b.buildExpr(it.enter())
		}
		return anonFieldResult{StructField: ast.StructFieldLit{Spread: true, Value: val}}
	}
	// Expr [ assign Expr ]
	var key ast.Expr
	if !it.done() && it.isNonTerminal() {
		key = b.buildExpr(it.enter())
	}
	// Consume the assign token.
	shorthand := true
	if !it.done() && !it.isNonTerminal() {
		it.shift() // ASSIGN
		shorthand = false
	}
	var val ast.Expr
	if !it.done() && it.isNonTerminal() {
		val = b.buildExpr(it.enter())
	}
	if shorthand {
		// Property shorthand `{a, b}`. Only a name has one: a bare expression
		// is neither a field name nor a map entry, and letting it through
		// would re-cast the whole literal to a MapLit with a key and no value.
		ident, ok := key.(*ast.IdentExpr)
		if !ok {
			pos := ast.Pos{}
			if key != nil {
				pos = *key.ExprPos()
			}
			b.errorf(pos, "expected `name = value`; only a bare name is shorthand for `name = name`")
			return anonFieldResult{}
		}
		// The position is what ast.StructFieldLit.IsShorthand reads back.
		return anonFieldResult{StructField: ast.StructFieldLit{
			Name:    ident.Name,
			NamePos: ident.Pos,
			Value:   &ast.IdentExpr{Pos: ident.Pos, Name: ident.Name},
		}}
	}
	// If key is a bare ident → struct field; otherwise → map entry (MapLit).
	if ident, ok := key.(*ast.IdentExpr); ok {
		return anonFieldResult{StructField: ast.StructFieldLit{Name: ident.Name, NamePos: ident.Pos, Value: val}}
	}
	// Non-ident key: force MapLit.
	keyPos := ast.Pos{}
	if key != nil {
		keyPos = *key.ExprPos()
	}
	return anonFieldResult{IsMap: true, MapEntry: ast.MapEntry{Pos: keyPos, Key: key, Value: val}}
}

func (b *builder) buildListBody(it nodeIter, multiline *bool) []ast.Expr {
	elems, _ := b.buildListBodyEnds(it, multiline)
	return elems
}

// buildListBodyEnds is buildListBody, and the line of the comma after each
// element, which is the line it ends on, or 0 where none follows it.
func (b *builder) buildListBodyEnds(it nodeIter, multiline *bool) ([]ast.Expr, []int) {
	// ListBody = [ ListElem { comma ListElem } ] .
	var elems []ast.Expr
	var ends []int
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == ListElem {
			elems = append(elems, b.buildListElem(it.enter()))
			ends = append(ends, 0)
		} else {
			if !it.isNonTerminal() {
				switch it.tokenType() {
				case SEMICOLON:
					*multiline = true
				case COMMA:
					if n := len(ends); n > 0 && ends[n-1] == 0 {
						ends[n-1] = it.token().Line
					}
				}
			}
			it.skip() // comma or semi
		}
	}
	return elems, ends
}

func (b *builder) buildListElem(it nodeIter) ast.Expr {
	// ListElem = ellipsis Expr | Expr .
	if !it.done() && !it.isNonTerminal() && it.tokenType() == ELLIPSIS {
		pos := b.posFromToken(it.shift())
		var operand ast.Expr
		if !it.done() && it.isNonTerminal() {
			operand = b.buildExpr(it.enter())
		}
		return &ast.SpreadExpr{Pos: ast.Pos(pos), Operand: operand}
	}
	if !it.done() && it.isNonTerminal() {
		return b.buildExpr(it.enter())
	}
	return nil
}

// --- String interpolation ---

func (b *builder) buildInterpStr(it nodeIter) ast.Expr {
	// InterpStr = str_start InterpField { str_resume InterpField } str_end .
	var parts []ast.Expr
	pos := ast.Pos{}
	for !it.done() {
		if !it.isNonTerminal() {
			tok := it.shift()
			if !pos.IsSet() {
				pos = b.posFromToken(tok)
			}
			switch tok.Type {
			case STR_START, STR_RESUME, STR_END:
				if tok.Literal != "" {
					parts = append(parts, &ast.LiteralExpr{
						Pos:  ast.Pos(b.posFromToken(tok)),
						Kind: ast.LiteralStringQuoted,
						Raw:  tok.Literal,
					})
				}
			}
		} else {
			parts = append(parts, b.buildInterpField(it.enter()))
		}
	}
	return &ast.InterpolationExpr{Pos: pos, Parts: parts, Style: ast.StyleDouble}
}

func (b *builder) buildTripleInterp(it nodeIter) ast.Expr {
	// TripleInterp = triple_start InterpField { str_resume InterpField } triple_end .
	var parts []ast.Expr
	pos := ast.Pos{}
	for !it.done() {
		if !it.isNonTerminal() {
			tok := it.shift()
			if !pos.IsSet() {
				pos = b.posFromToken(tok)
			}
			switch tok.Type {
			case TRIPLE_START, STR_RESUME, TRIPLE_END:
				if tok.Literal != "" {
					parts = append(parts, &ast.LiteralExpr{
						Pos:  ast.Pos(b.posFromToken(tok)),
						Kind: ast.LiteralStringTrippleQuoted,
						Raw:  tok.Literal,
					})
				}
			}
		} else {
			parts = append(parts, b.buildInterpField(it.enter()))
		}
	}
	return &ast.InterpolationExpr{Pos: pos, Parts: parts, Style: ast.StyleTriple}
}

// buildInterpField builds one {...} field of an interpolated string: the bare
// value, or a FormatExpr when arguments follow it.
func (b *builder) buildInterpField(it nodeIter) ast.Expr {
	// InterpField = Expr [ comma ArgList ] .
	value := b.buildExpr(it.enter())
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == ArgList {
			return &ast.FormatExpr{Pos: *value.ExprPos(), Value: value, Args: b.buildArgList(it.enter(), 0)}
		}
		it.skip() // comma
	}
	return value
}

func (b *builder) buildI18nInterpStr(it nodeIter) ast.Expr {
	// I18nInterpStr = i18n_str_start I18nPlaceholder { i18n_str_resume I18nPlaceholder } i18n_str_end .
	var parts []ast.Expr
	pos := ast.Pos{}
	for !it.done() {
		if !it.isNonTerminal() {
			tok := it.shift()
			if !pos.IsSet() {
				pos = b.posFromToken(tok)
			}
			switch tok.Type {
			case I18N_STR_START, I18N_STR_RESUME, I18N_STR_END:
				if tok.Literal != "" {
					parts = append(parts, &ast.LiteralExpr{
						Pos:  ast.Pos(b.posFromToken(tok)),
						Kind: ast.LiteralStringQuoted,
						Raw:  tok.Literal,
					})
				}
			}
		} else if it.symbol() == I18nPlaceholder {
			parts = append(parts, b.buildI18nPlaceholder(it.enter()))
		} else {
			it.skip()
		}
	}
	return &ast.I18nInterpExpr{Pos: pos, Parts: parts, Style: ast.StyleDouble}
}

func (b *builder) buildI18nTriple(it nodeIter) ast.Expr {
	// I18nTriple = i18n_triple_start I18nPlaceholder { i18n_str_resume I18nPlaceholder } i18n_triple_end .
	var parts []ast.Expr
	pos := ast.Pos{}
	for !it.done() {
		if !it.isNonTerminal() {
			tok := it.shift()
			if !pos.IsSet() {
				pos = b.posFromToken(tok)
			}
			switch tok.Type {
			case I18N_TRIPLE_START, I18N_STR_RESUME, I18N_TRIPLE_END:
				if tok.Literal != "" {
					parts = append(parts, &ast.LiteralExpr{
						Pos:  ast.Pos(b.posFromToken(tok)),
						Kind: ast.LiteralStringTrippleQuoted,
						Raw:  tok.Literal,
					})
				}
			}
		} else if it.symbol() == I18nPlaceholder {
			parts = append(parts, b.buildI18nPlaceholder(it.enter()))
		} else {
			it.skip()
		}
	}
	return &ast.I18nInterpExpr{Pos: pos, Parts: parts, Style: ast.StyleTriple}
}

// claimComments takes the comments written between two lines for an expression
// that will carry them itself, and hides them from the statement-level pass.
func (b *builder) claimComments(fromLine, beforeLine int) []*ast.Comment {
	var out []*ast.Comment
	if b.claimed == nil {
		b.claimed = map[int]bool{}
	}
	for i, tok := range b.comments {
		if tok.Line >= beforeLine {
			break
		}
		if tok.Line < fromLine || b.claimed[i] {
			continue
		}
		b.claimed[i] = true
		out = append(out, b.commentToStmt(tok))
	}
	return out
}

func (b *builder) buildI18nPlaceholder(it nodeIter) ast.Expr {
	// I18nPlaceholder = Expr [ comma ident [ comma I18nThirdArg ] ] .
	ph := &ast.I18nPlaceholderExpr{}
	// First child: Expr non-terminal.
	if !it.done() && it.isNonTerminal() {
		ph.Value = b.buildExpr(it.enter())
		if ph.Value != nil {
			ph.Pos = *ph.Value.ExprPos()
		}
	}
	// Optional: comma ident [ comma I18nThirdArg ]
	for !it.done() {
		if it.isNonTerminal() {
			if it.symbol() == I18nThirdArg {
				b.buildI18nThirdArg(ph, it.enter())
			} else {
				it.skip()
			}
		} else {
			tok := it.shift()
			switch tok.Type {
			case IDENT:
				ph.Type = tok.Literal
			case COMMA:
				// separator, ignore
			}
		}
	}
	b.attachCaseComments(ph)
	return ph
}

// attachCaseComments hands each case the comments written above it and records
// whether the cases were written one per line.
func (b *builder) attachCaseComments(ph *ast.I18nPlaceholderExpr) {
	if len(ph.Cases) == 0 {
		return
	}
	lines := make([]int, len(ph.Cases))
	for i, c := range ph.Cases {
		lines[i] = c.Pos.Line
	}
	ph.Multiline = spansLines(ph.Pos.Line, lines)
	prev := ph.Pos.Line
	for i := range ph.Cases {
		ph.Cases[i].Leading = b.claimComments(prev, ph.Cases[i].Pos.Line)
		prev = ph.Cases[i].Pos.Line
	}
}

// buildI18nThirdArg populates ph.Style or ph.Cases from an I18nThirdArg node.
// I18nThirdArg = ident [ MsgBodyTail ] | assign int_lit MsgBody { MsgCase } .
// If the ident is followed by a MsgBodyTail, it is a Selector (first case).
// If the ident stands alone (no MsgBodyTail), it is a Style.
func (b *builder) buildI18nThirdArg(ph *ast.I18nPlaceholderExpr, it nodeIter) {
	// Peek at the first token to determine which alternative we're in.
	if it.done() {
		return
	}
	if it.isNonTerminal() {
		// Starts with a non-terminal — shouldn't happen per grammar, skip.
		it.skip()
		return
	}
	tok := it.shift()
	switch tok.Type {
	case IDENT:
		// Check if a MsgBodyTail follows (making this ident a Selector).
		if !it.done() && it.isNonTerminal() && it.symbol() == MsgBodyTail {
			// ident is a Selector — build as cases.
			// MsgBodyTail = MsgBody { MsgCase } .
			var c ast.I18nCase
			c.Pos = b.posFromToken(tok)
			c.Selector = tok.Literal
			tail := it.enter()
			for !tail.done() {
				if tail.isNonTerminal() {
					switch tail.symbol() {
					case MsgBody:
						b.buildMsgBodyInto(&c, tail.enter())
					case MsgCase:
						ph.Cases = append(ph.Cases, b.buildMsgCase(tail.enter()))
					default:
						tail.skip()
					}
				} else {
					tail.skip()
				}
			}
			ph.Cases = append([]ast.I18nCase{c}, ph.Cases...)
		} else {
			// Bare ident — it's a Style.
			ph.Style = tok.Literal
		}
	case ASSIGN:
		// assign int_lit MsgBody { MsgCase } — numeric selector first case.
		var c ast.I18nCase
		c.Pos = b.posFromToken(tok)
		if !it.done() && !it.isNonTerminal() {
			n := it.shift()
			c.Selector = "=" + n.Literal
		}
		for !it.done() {
			if it.isNonTerminal() {
				switch it.symbol() {
				case MsgBody:
					b.buildMsgBodyInto(&c, it.enter())
				case MsgCase:
					ph.Cases = append(ph.Cases, b.buildMsgCase(it.enter()))
				default:
					it.skip()
				}
			} else {
				it.skip()
			}
		}
		ph.Cases = append([]ast.I18nCase{c}, ph.Cases...)
	}
}

func (b *builder) buildMsgCase(it nodeIter) ast.I18nCase {
	// MsgCase = Selector MsgBody .
	// Selector = ident | eq int_lit .
	// MsgBody = i18n_case_full | i18n_case_start I18nPlaceholder { i18n_str_resume I18nPlaceholder } i18n_case_end .
	var c ast.I18nCase
	// Parse Selector non-terminal
	if !it.done() && it.isNonTerminal() && it.symbol() == Selector {
		sel := it.enter()
		if !sel.done() && !sel.isNonTerminal() {
			tok := sel.shift()
			c.Pos = b.posFromToken(tok)
			switch tok.Type {
			case IDENT:
				c.Selector = tok.Literal
			case ASSIGN:
				if !sel.done() && !sel.isNonTerminal() {
					n := sel.shift()
					c.Selector = "=" + n.Literal
				}
			}
		}
	}
	// Parse MsgBody: either wrapped non-terminal or inline tokens
	for !it.done() {
		if it.isNonTerminal() {
			sym := it.symbol()
			switch sym {
			case MsgBody:
				sub := it.enter()
				b.buildMsgBodyInto(&c, sub)
			case I18nPlaceholder:
				c.Body = append(c.Body, b.buildI18nPlaceholder(it.enter()))
			default:
				it.skip()
			}
		} else {
			tok := it.shift()
			switch tok.Type {
			case I18N_CASE_FULL, I18N_CASE_START, I18N_STR_RESUME, I18N_CASE_END:
				if tok.Literal != "" {
					c.Body = append(c.Body, &ast.LiteralExpr{
						Pos:  ast.Pos(b.posFromToken(tok)),
						Kind: ast.LiteralStringQuoted,
						Raw:  tok.Literal,
					})
				}
			}
		}
	}
	return c
}

// buildMsgBodyInto appends literal segments and nested placeholders from a MsgBody sub-iter into c.
func (b *builder) buildMsgBodyInto(c *ast.I18nCase, it nodeIter) {
	for !it.done() {
		if it.isNonTerminal() {
			if it.symbol() == I18nPlaceholder {
				c.Body = append(c.Body, b.buildI18nPlaceholder(it.enter()))
			} else {
				it.skip()
			}
		} else {
			tok := it.shift()
			switch tok.Type {
			case I18N_CASE_FULL, I18N_CASE_START, I18N_STR_RESUME, I18N_CASE_END:
				if tok.Literal != "" {
					c.Body = append(c.Body, &ast.LiteralExpr{
						Pos:  ast.Pos(b.posFromToken(tok)),
						Kind: ast.LiteralStringQuoted,
						Raw:  tok.Literal,
					})
				}
			}
		}
	}
}

// spansLines reports whether a bracketed list was written across lines: its
// first item below the opening bracket, or its items on lines of their own.
// The closing bracket is not the test — `button(text="x", @click { … })` puts
// it on a later line without breaking the argument list up.
func spansLines(openLine int, itemLines []int) bool {
	if len(itemLines) == 0 {
		return false
	}
	if openLine > 0 && itemLines[0] > openLine {
		return true
	}
	for _, line := range itemLines[1:] {
		if line != itemLines[0] {
			return true
		}
	}
	return false
}

// --- Argument lists ---

// buildArgList builds a call's arguments, and refuses a type written on one.
// The check is here rather than in the checker because the two sites share the
// production and only the builder is told which one it is reading.
func (b *builder) buildArgList(it nodeIter, openLine int) ast.ArgList {
	return b.buildArgs(it, openLine, true)
}

// buildArgs is buildArgList, for a mark's arguments when comments is false:
// placeAttrComments gives those theirs.
func (b *builder) buildArgs(it nodeIter, openLine int, comments bool) ast.ArgList {
	// ArgList = Arg { (comma | semi) Arg } .
	var al ast.ArgList
	var lines, commas []int
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == Arg {
			sub := it.enter()
			a := b.buildArg(sub)
			if a != nil {
				if !al.Pos.IsSet() {
					al.Pos = ast.Pos(argPos(a))
				}
				al.Args = append(al.Args, a)
				lines = append(lines, argPos(a).Line)
				commas = append(commas, 0)
			}
		} else {
			if !it.isNonTerminal() && it.tokenType() == SEMICOLON {
				al.IsMultiline = true
			}
			if !it.isNonTerminal() && len(commas) > 0 {
				commas[len(commas)-1] = it.token().Line
			}
			it.skip() // comma or semi
		}
	}
	al.IsMultiline = al.IsMultiline || spansLines(openLine, lines)
	if comments && al.IsMultiline && openLine > 0 {
		b.attachArgComments(&al, openLine, lines, commas)
	}
	return al
}

// attachArgComments hands each argument of a list written across lines the
// comments above it, from the line after the previous argument's comma, and
// the comment after its own comma when the next argument starts a line. What
// lies between an argument's start and its comma is inside it -- a handler's
// body -- and placeComments gives it to that.
func (b *builder) attachArgComments(al *ast.ArgList, openLine int, lines, commas []int) {
	al.Leading = make([][]*ast.Comment, len(al.Args))
	al.Trailing = make([]*ast.Comment, len(al.Args))
	from := openLine
	for i, line := range lines {
		if line == 0 {
			continue
		}
		al.Leading[i] = b.claimComments(from, line)
		comma := commas[i]
		if comma == 0 || i+1 < len(lines) && lines[i+1] == comma {
			continue
		}
		al.Trailing[i] = b.claimInlineComment(comma)
		from = comma
	}
}

func argPos(a ast.ArgOrEventHandler) ast.Pos {
	switch v := a.(type) {
	case ast.Arg:
		if v.Value != nil {
			return ast.Pos(*v.Value.ExprPos())
		}
	case ast.EventHandler:
		return ast.Pos(v.Pos)
	}
	return ast.Pos{}
}

func (b *builder) buildArg(it nodeIter) ast.ArgOrEventHandler {
	// Arg = colon ident [Type] [assign Expr]
	//     | ellipsis Expr
	//     | EventArg
	//     | ident IdentArgCont
	//     | bang UnaryExpr ArgExprCont
	//     | minus UnaryExpr ArgExprCont
	//     | NonIdentPrimary { StmtPostfixOp } ArgExprCont
	if it.done() {
		return nil
	}

	if it.isNonTerminal() && it.symbol() == EventArg {
		return b.buildAtHandler(it.enter())
	}

	if !it.isNonTerminal() {
		tok := it.token()
		switch tok.Type {
		case COLON:
			it.skip() // colon
			if it.done() {
				return nil
			}
			nameTok := it.shift()
			pos := ast.Pos(b.posFromToken(nameTok))
			var value ast.Expr = &ast.IdentExpr{Pos: pos, Name: nameTok.Literal}
			if !it.done() && it.isNonTerminal() && it.symbol() == Type {
				t := b.buildType(it.enter())
				b.errorf(*t.ExprPos(), "binding :%s takes no type: the prop it binds is typed where its component declares it", nameTok.Literal)
			}
			if !it.done() && !it.isNonTerminal() && it.tokenType() == ASSIGN {
				it.skip()
				if !it.done() && it.isNonTerminal() {
					value = b.buildExpr(it.enter())
				}
			}
			return ast.Arg{Name: ":" + nameTok.Literal, NamePos: pos, Value: value}
		case ELLIPSIS:
			it.skip() // ellipsis
			var val ast.Expr
			if !it.done() && it.isNonTerminal() {
				val = b.buildExpr(it.enter())
			}
			return ast.Arg{Value: &ast.SpreadExpr{Pos: b.posFromToken(tok), Operand: val}}
		case IDENT:
			identTok := it.shift()
			if !it.done() && it.isNonTerminal() && it.symbol() == IdentArgCont {
				return b.buildIdentArgCont(it.enter(), identTok)
			}
			return ast.Arg{Value: b.tokenToExpr(identTok)}
		case BANG:
			pos := b.posFromToken(it.shift())
			var operand ast.Expr
			if !it.done() && it.isNonTerminal() {
				operand = b.buildExprNonTerminal(&it)
			}
			base := &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryNot, Operand: operand}
			expr := b.applyArgExprCont(&it, base)
			return ast.Arg{Value: expr}
		case MINUS:
			pos := b.posFromToken(it.shift())
			var operand ast.Expr
			if !it.done() && it.isNonTerminal() {
				operand = b.buildExprNonTerminal(&it)
			}
			base := &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryNeg, Operand: operand}
			expr := b.applyArgExprCont(&it, base)
			return ast.Arg{Value: expr}
		case AMP:
			pos := b.posFromToken(it.shift())
			var operand ast.Expr
			if !it.done() && it.isNonTerminal() {
				operand = b.buildExprNonTerminal(&it)
			}
			base := &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryAddr, Operand: operand}
			expr := b.applyArgExprCont(&it, base)
			return ast.Arg{Value: expr}
		case STAR:
			pos := b.posFromToken(it.shift())
			var operand ast.Expr
			if !it.done() && it.isNonTerminal() {
				operand = b.buildExprNonTerminal(&it)
			}
			base := &ast.UnaryExpr{Pos: ast.Pos(pos), Op: ast.UnaryDeref, Operand: operand}
			expr := b.applyArgExprCont(&it, base)
			return ast.Arg{Value: expr}
		case KW_CONST:
			pos := b.posFromToken(it.shift())
			var operand ast.Expr
			if !it.done() && it.isNonTerminal() {
				operand = b.buildExprNonTerminal(&it)
			}
			base := &ast.ConstExpr{Pos: ast.Pos(pos), Operand: operand}
			expr := b.applyArgExprCont(&it, base)
			return ast.Arg{Value: expr}
		}
	}

	// FuncLit (lambda arg: `func(params) { ... }` or `func(params) => expr`).
	if it.isNonTerminal() && it.symbol() == FuncLit {
		lam := b.buildFuncLit(it.enter())
		return ast.Arg{Value: lam}
	}

	// NonIdentPrimary { StmtPostfixOp } ArgExprCont
	if it.isNonTerminal() && it.symbol() == NonIdentPrimary {
		base := b.buildNonIdentPrimary(it.enter())
		var lastBlock *ast.StmtBlock
		var lastArgs *ast.ArgList
		for !it.done() && it.isNonTerminal() && it.symbol() == StmtPostfixOp {
			base, lastBlock, lastArgs, _ = b.applyStmtPostfixOp(it.enter(), base, lastBlock, lastArgs)
		}
		expr := b.applyArgExprCont(&it, base)
		return ast.Arg{Value: expr}
	}

	it.skip()
	return nil
}

func (b *builder) buildIdentArgCont(it nodeIter, identTok Token) ast.ArgOrEventHandler {
	// IdentArgCont = assign Expr
	//             | StructLitBody { ExprPostfixOp } ArgExprCont
	//             | Type
	//             | { ExprPostfixOp } ArgExprCont
	if it.done() {
		return ast.Arg{Value: b.tokenToExpr(identTok)}
	}

	// Check first element
	if !it.isNonTerminal() && it.tokenType() == ASSIGN {
		// Named arg: ident = Expr
		it.skip() // assign
		var val ast.Expr
		if !it.done() && it.isNonTerminal() {
			val = b.buildExpr(it.enter())
		}
		return ast.Arg{Name: identTok.Literal, NamePos: ast.Pos(b.posFromToken(identTok)), Value: val}
	}

	// Build the expression starting with the ident
	base := b.tokenToExpr(identTok)

	// StructLitBody path
	if !it.done() && it.isNonTerminal() && it.symbol() == StructLitBody {
		s := &ast.StructExpr{
			Pos:  ast.Pos(b.posFromToken(identTok)),
			Name: identTok.Literal,
		}
		s.Fields = b.buildStructLitFields(it.enter(), &s.Multiline)
		base = s
	}

	// ExprPostfixOp chain
	for !it.done() && it.isNonTerminal() && it.symbol() == ExprPostfixOp {
		base = b.buildExprPostfixOp(it.enter(), base)
	}

	// ArgExprCont
	base = b.applyArgExprCont(&it, base)

	return ast.Arg{Value: base}
}

func (b *builder) applyArgExprCont(it *nodeIter, base ast.Expr) ast.Expr {
	if it.done() {
		return base
	}
	if it.isNonTerminal() && it.symbol() == ArgExprCont {
		return b.buildArgExprCont(it.enter(), base)
	}
	return base
}

func (b *builder) buildArgExprCont(it nodeIter, base ast.Expr) ast.Expr {
	// ArgExprCont = { MulOp UnaryExpr } { AddOp MulExpr } { CmpOp AddExpr }
	//              { EqOp CmpExpr } { land EqExpr } { lor AndExpr }
	//              [ question Expr colon Expr ] .
	expr := base
	for !it.done() {
		if it.isNonTerminal() {
			sym := it.symbol()
			if isOpSymbol(sym) {
				op := b.buildBinaryOp(it.enter())
				var right ast.Expr
				if !it.done() && it.isNonTerminal() {
					right = b.buildExprNonTerminal(&it)
				}
				if right != nil {
					expr = &ast.BinaryExpr{
						Pos:   ast.Pos(*expr.ExprPos()),
						Op:    op,
						Left:  expr,
						Right: right,
					}
				}
			} else {
				// Some sub-expression
				right := b.buildExprNonTerminal(&it)
				if right != nil {
					expr = right
				}
			}
		} else {
			tok := it.token()
			switch tok.Type {
			case AND:
				it.skip()
				var right ast.Expr
				if !it.done() && it.isNonTerminal() {
					right = b.buildExprNonTerminal(&it)
				}
				if right != nil {
					expr = &ast.BinaryExpr{Pos: ast.Pos(*expr.ExprPos()), Op: ast.BinAnd, Left: expr, Right: right}
				}
			case OR:
				it.skip()
				var right ast.Expr
				if !it.done() && it.isNonTerminal() {
					right = b.buildExprNonTerminal(&it)
				}
				if right != nil {
					expr = &ast.BinaryExpr{Pos: ast.Pos(*expr.ExprPos()), Op: ast.BinOr, Left: expr, Right: right}
				}
			case QUESTION:
				it.skip()
				var then, els ast.Expr
				if !it.done() && it.isNonTerminal() {
					then = b.buildExpr(it.enter())
				}
				if !it.done() && !it.isNonTerminal() && it.tokenType() == COLON {
					it.skip()
				}
				if !it.done() && it.isNonTerminal() {
					els = b.buildExpr(it.enter())
				}
				expr = &ast.TernaryExpr{Pos: ast.Pos(*expr.ExprPos()), Cond: expr, Then: then, Else: els}
			default:
				it.skip()
			}
		}
	}
	return expr
}

func (b *builder) buildNonIdentPrimary(it nodeIter) ast.Expr {
	// NonIdentPrimary = same as PrimaryExpr except no ident.
	// Historically this also excluded FuncLit, but `t.test("...", func(t, c) {...})`
	// parses the lambda arg through here, so we need FuncLit in-scope.
	return b.buildPrimaryInner(it, true)
}

// --- Types ---

func (b *builder) buildType(it nodeIter) ast.TypeExpr {
	// Type = ident [ dot ident [ TypeArgs ] | TypeArgs ]
	//      | kw_func [ lparen [ FuncTypeParamList ] rparen ] [ Type ]
	//      | kw_component [ lparen [ FuncTypeParamList ] rparen ] [ Type ]
	//      | ellipsis Type | StructDecl | EnumDecl | UnitDecl .
	if it.done() {
		return nil
	}
	if it.isNonTerminal() {
		switch it.symbol() {
		case StructDecl:
			return b.buildStructDecl(it.enter())
		case EnumDecl:
			return b.buildEnumDecl(it.enter())
		case UnitDecl:
			return b.buildUnitDecl(it.enter())
		}
		it.skip()
		return nil
	}
	tok := it.token()
	switch tok.Type {
	case KW_COMPONENT:
		ct := &ast.ComponentType{Pos: b.posFromToken(it.shift())}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
			ct.HasParens = true
			it.skip() // lparen
			if !it.done() && it.isNonTerminal() && it.symbol() == FuncTypeParamList {
				ct.Params = b.buildFuncTypeParamList(it.enter())
			}
			if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
				it.skip() // rparen
			}
		}
		if !it.done() && it.isNonTerminal() && it.symbol() == Type {
			ct.Tree = b.buildType(it.enter())
		}
		return ct
	case ELLIPSIS:
		v := &ast.VariadicType{Pos: b.posFromToken(it.shift())}
		if !it.done() && it.isNonTerminal() && it.symbol() == Type {
			v.Elem = b.buildType(it.enter())
		}
		return v
	case IDENT:
		nameTok := it.shift()
		nt := &ast.NamedType{Pos: b.posFromToken(nameTok), Name: nameTok.Literal}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == DOT {
			it.skip() // dot
			nt.Package = nt.Name
			nt.Name = it.shift().Literal
		}
		// `list[int]` and `family.one[shape]` are both spellable, so the
		// qualified branch above falls through rather than returning.
		if !it.done() && it.isNonTerminal() && it.symbol() == TypeArgs {
			nt.TypeArgs = b.buildTypeArgs(it.enter())
		}
		return nt
	case KW_FUNC:
		pos := b.posFromToken(it.shift()) // kw_func
		ft := &ast.FuncType{Pos: pos}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
			it.skip() // lparen
			if !it.done() && it.isNonTerminal() && it.symbol() == FuncTypeParamList {
				ft.Params = b.buildFuncTypeParamList(it.enter())
			}
			if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
				it.skip() // rparen
			}
		}
		if !it.done() && it.isNonTerminal() && it.symbol() == Type {
			ft.Return = b.buildType(it.enter())
		}
		return ft
	}
	it.skip()
	return nil
}

// buildTypeArgs reads a type's arguments, `[int]` or `[K, V]`.
func (b *builder) buildTypeArgs(it nodeIter) []ast.TypeExpr {
	// TypeArgs = lbracket TypeList rbracket .
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == TypeList {
			return b.buildTypeList(it.enter())
		}
		it.skip() // lbracket
	}
	return nil
}

func (b *builder) buildTypeList(it nodeIter) []ast.TypeExpr {
	// TypeList = Type { comma Type } .
	var types []ast.TypeExpr
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == Type {
			types = append(types, b.buildType(it.enter()))
		} else {
			it.skip() // comma
		}
	}
	return types
}

func (b *builder) buildFuncTypeParamList(it nodeIter) []ast.FuncTypeParam {
	// FuncTypeParamList = FuncTypeParam { comma FuncTypeParam } .
	var params []ast.FuncTypeParam
	for !it.done() {
		if it.isNonTerminal() && it.symbol() == FuncTypeParam {
			params = append(params, b.buildFuncTypeParam(it.enter()))
		} else {
			it.skip() // comma
		}
	}
	return params
}

func (b *builder) buildFuncTypeParam(it nodeIter) ast.FuncTypeParam {
	// FuncTypeParam =
	//   ident [ dot ident [ TypeArgs ] | TypeArgs | Type ]
	// | kw_func [ lparen [ FuncTypeParamList ] rparen ] [ Type ]
	// | kw_component [ lparen [ FuncTypeParamList ] rparen ] [ Type ]
	// | ellipsis Type | StructDecl | EnumDecl | UnitDecl .
	//
	// The parse tree is flat: tokens and nonterminals are direct children.
	if it.done() {
		return ast.FuncTypeParam{}
	}

	// Non-ident leading: anonymous compound type (kw_func/kw_struct/kw_enum/kw_unit).
	if it.isNonTerminal() {
		return ast.FuncTypeParam{Type: b.buildType(it)}
	}

	tok := it.tokenType()
	if tok != IDENT {
		// kw_func and friends (when not wrapped in a nonterminal)
		return ast.FuncTypeParam{Type: b.buildType(it)}
	}

	// Leading ident — shift it, then inspect what follows.
	identTok := it.shift()
	identName := identTok.Literal
	identPos := b.posFromToken(identTok)

	if it.done() {
		// Bare ident → anonymous simple type.
		return ast.FuncTypeParam{Type: &ast.NamedType{Pos: identPos, Name: identName}}
	}

	if it.isNonTerminal() {
		if it.symbol() == TypeArgs {
			nt := &ast.NamedType{Pos: identPos, Name: identName, TypeArgs: b.buildTypeArgs(it.enter())}
			return ast.FuncTypeParam{Type: nt}
		}
		// Type nonterminal → leading ident is the param name.
		typ := b.buildType(it.enter())
		return ast.FuncTypeParam{Name: identName, Type: typ}
	}

	// Terminal follows: dot, or something unexpected.
	switch it.tokenType() {
	case DOT:
		it.skip() // dot
		qualName := ""
		if !it.done() && !it.isNonTerminal() && it.tokenType() == IDENT {
			qualName = it.shift().Literal
		}
		nt := &ast.NamedType{Pos: identPos, Package: identName, Name: qualName}
		if !it.done() && it.isNonTerminal() && it.symbol() == TypeArgs {
			nt.TypeArgs = b.buildTypeArgs(it.enter())
		}
		return ast.FuncTypeParam{Type: nt}
	default:
		// Unexpected — treat ident as anonymous type.
		return ast.FuncTypeParam{Type: &ast.NamedType{Pos: identPos, Name: identName}}
	}
}

// --- Lambda ---

func (b *builder) buildFuncLit(it nodeIter) ast.Expr {
	// FuncLit = kw_func [ lparen [ ParamList ] rparen ] FuncBodyTail .
	pos := b.posFromToken(it.shift()) // kw_func
	lam := &ast.LambdaExpr{Pos: ast.Pos(pos)}
	if !it.done() && !it.isNonTerminal() && it.tokenType() == LPAREN {
		open := it.shift() // lparen
		if !it.done() && it.isNonTerminal() && it.symbol() == ParamList {
			outer := b.unnamedParams
			b.unnamedParams = true
			lam.Params = b.buildParamList(it.enter(), open.Line)
			b.unnamedParams = outer
		}
		if !it.done() && !it.isNonTerminal() && it.tokenType() == RPAREN {
			it.skip() // rparen
		}
	}
	if !it.done() && it.isNonTerminal() && it.symbol() == FuncBodyTail {
		sub := it.enter()
		if !sub.done() && !sub.isNonTerminal() && sub.tokenType() == FAT_ARROW {
			sub.skip() // fat_arrow
			if !sub.done() && sub.isNonTerminal() {
				lam.Body = b.buildExpr(sub.enter())
			}
		} else {
			if !sub.done() && sub.isNonTerminal() && sub.symbol() == Type {
				lam.ReturnType = b.buildType(sub.enter())
			}
			if !sub.done() && sub.isNonTerminal() && sub.symbol() == StmtBlock {
				lam.Block = b.buildStmtBlock(sub.enter())
			}
		}
	}
	// No body: a func type written where an expression goes, which is what
	// a type argument is, `apply[func(int) bool](fs)`.
	if lam.Body == nil && !lam.Block.IsDefined() {
		return b.funcTypeOf(lam)
	}
	for _, p := range lam.Params.Params {
		if p.Name == "" {
			b.errorf(p.Pos, "a func literal's parameter is named: write name %s", FormatType(p.Type))
		}
	}
	return lam
}

// funcTypeOf is a func literal with no body read as the func type it spells.
// A parameter written as a bare name is a type there, as it is in any func
// type, and one written as a name and a type keeps the name.
func (b *builder) funcTypeOf(lam *ast.LambdaExpr) *ast.FuncType {
	ft := &ast.FuncType{Pos: lam.Pos, Return: lam.ReturnType}
	for _, p := range lam.Params.Params {
		if p.Default != nil {
			b.errorf(p.Pos, "a func type's parameter takes no default")
		}
		switch {
		case p.Name != "" && p.Type == nil:
			ft.Params = append(ft.Params, ast.FuncTypeParam{Type: &ast.NamedType{Pos: p.Pos, Name: p.Name}})
		default:
			ft.Params = append(ft.Params, ast.FuncTypeParam{Name: p.Name, Type: p.Type})
		}
	}
	return ft
}

// --- AssignOp ---

func (b *builder) buildAssignOp(it nodeIter) ast.AssignOp {
	if it.done() {
		return ast.AssignSet
	}
	tok := it.shift()
	switch tok.Type {
	case ASSIGN:
		return ast.AssignSet
	case PLUS_ASSIGN:
		return ast.AssignAdd
	case MINUS_ASSIGN:
		return ast.AssignSub
	case STAR_ASSIGN:
		return ast.AssignMul
	case SLASH_ASSIGN:
		return ast.AssignDiv
	case PERCENT_ASSIGN:
		return ast.AssignMod
	}
	return ast.AssignSet
}

// --- Helpers ---

func identName(e ast.Expr) string {
	if id, ok := e.(*ast.IdentExpr); ok {
		return id.Name
	}
	return ""
}

func stripQuotes(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		return s[1 : len(s)-1]
	}
	return s
}

func extractUnitSuffix(raw string) string {
	// Unit literals are like "5px", "1.5em", "100ms"
	// Extract the non-numeric suffix
	i := 0
	for i < len(raw) && (raw[i] >= '0' && raw[i] <= '9' || raw[i] == '.' || raw[i] == '-' || raw[i] == '_') {
		i++
	}
	return raw[i:]
}

var _ = strings.Contains // keep import

// notAStatement reports a value written where a statement is expected. SNGL
// has no expression statements: such a value would be computed and dropped,
// which in a view is text that silently never renders.
func (b *builder) notAStatement(e ast.Expr) {
	b.errorf(ast.Pos(*e.ExprPos()), "a value is not a statement: show it with a node, such as ui.text(value=…), or use it in one")
}

// notAssignable reports an assignment, toggle or increment of something that
// names no storage, and stands in for the statement.
func (b *builder) notAssignable(e ast.Expr) ast.Stmt {
	pos := ast.Pos(*e.ExprPos())
	b.errorf(pos, "only a name, a field or an element can be assigned to")
	return &ast.VisualNode{Pos: pos}
}

// namesNode reports whether e can name a node's component: a name, qualified
// by package or namespace as deep as it likes. Anything else is a value, as
// `"a".length` and `xs[0]` are, though both parse as targets.
func namesNode(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.IdentExpr:
		return true
	case *ast.SelectExpr:
		return namesNode(e.Operand)
	}
	return false
}

// namesStorage reports whether e reaches storage through a name: a write to a
// field or element of a literal or a call's result is a write to nothing.
func namesStorage(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.IdentExpr:
		return true
	case *ast.SelectExpr:
		return namesStorage(e.Operand)
	case *ast.IndexExpr:
		return namesStorage(e.Operand)
	case *ast.UnaryExpr:
		return namesStorage(e.Operand)
	}
	return false
}
