package parser

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"duckfam.us/sngl/ast"
)

// Format formats a parsed document back to source.
func Format(doc *ast.Document) string {
	var buf bytes.Buffer
	f := newFormatter(&buf)
	f.formatDocument(doc)
	return alignTrailingComments(buf.String(), f.trailing)
}

// FormatTo writes the formatted document to w.
func FormatTo(doc *ast.Document, w io.Writer) (int, error) {
	var buf bytes.Buffer
	f := newFormatter(&buf)
	f.formatDocument(doc)
	return io.WriteString(w, alignTrailingComments(buf.String(), f.trailing))
}

// FormatTypeParams formats a parameter list as it is written, constraints and
// defaults included. Empty when there are none, so it appends to a name unconditionally.
func FormatTypeParams(ps []ast.TypeParam) string {
	if len(ps) == 0 {
		return ""
	}
	var buf bytes.Buffer
	f := newFormatter(&buf)
	f.writeTypeParams(ps)
	return buf.String()
}

// FormatExpr formats a single expression.
func FormatExpr(e ast.Expr) string {
	var buf bytes.Buffer
	f := newFormatter(&buf)
	f.writeExpr(e)
	return buf.String()
}

// FormatType formats a single type expression.
func FormatType(te ast.TypeExpr) string {
	if te == nil {
		return ""
	}
	var buf bytes.Buffer
	f := newFormatter(&buf)
	f.writeType(te)
	return buf.String()
}

// FormatEventSignature formats what follows an event's name in its
// declaration, for documentation and hover: the parameter list, as
// `(index int, label string)` for `@pick(index int, label string)`, and
// nothing for a bare `@tick`.
func FormatEventSignature(e ast.EventDecl) string {
	var buf bytes.Buffer
	f := newFormatter(&buf)
	f.writePropOrEvent(ast.EventDecl{Params: e.Params, HasParens: e.HasParens}, false)
	return strings.TrimSpace(strings.TrimPrefix(buf.String(), "@"))
}

// --- formatter ---

const indentStr = "    " // 4 spaces

type formatter struct {
	buf          *bytes.Buffer
	indent       int
	atLineStart  bool
	pendingBlank bool
	// doc is the document being formatted, read for the blank lines its
	// source had. Nil when a fragment is formatted on its own.
	doc *ast.Document
	// attrTrailer is a comment written after a declaration's mark, held while
	// the declaration is formatted so writeAttrs can put it back on that line.
	attrTrailer *ast.Comment
	// line counts the newlines written so far, and lineStart is where the
	// current line begins in buf. Together they place a trailing comment for
	// the alignment pass, which runs once every width is known.
	line      int
	lineStart int
	trailing  []trailingMark
	// spread holds the keys of what writeIf dropped.
	spread map[any]bool
}

func newFormatter(buf *bytes.Buffer) *formatter {
	return &formatter{
		buf:         buf,
		atLineStart: true,
		spread:      map[any]bool{},
	}
}

func (f *formatter) write(s string) {
	if f.atLineStart && s != "" && s != "\n" {
		f.writeIndent()
		f.atLineStart = false
	}
	f.buf.WriteString(s)
	// A string can span lines.
	if n := strings.Count(s, "\n"); n > 0 {
		f.line += n
		f.lineStart = f.buf.Len() - (len(s) - 1 - strings.LastIndexByte(s, '\n'))
	}
}

func (f *formatter) writef(format string, args ...any) {
	f.write(fmt.Sprintf(format, args...))
}

func (f *formatter) writeIndent() {
	for range f.indent {
		f.buf.WriteString(indentStr)
	}
}

func (f *formatter) newline() {
	f.buf.WriteByte('\n')
	f.atLineStart = true
	f.pendingBlank = false
	f.line++
	f.lineStart = f.buf.Len()
}

func (f *formatter) blankLine() {
	if f.pendingBlank {
		return
	}
	f.buf.WriteByte('\n')
	f.pendingBlank = true
	f.line++
	f.lineStart = f.buf.Len()
}

// trailingMark records where a comment was written after code on its line.
type trailingMark struct {
	line int // 0-based line index in the output
	col  int // bytes of code before the comment
}

// writeTrailing writes a comment after the code on the current line, and notes
// where it landed so the alignment pass can line it up with its neighbors.
func (f *formatter) writeTrailing(c *ast.Comment) {
	if c == nil {
		return
	}
	f.trailing = append(f.trailing, trailingMark{line: f.line, col: f.buf.Len() - f.lineStart})
	f.write(" ")
	f.writeComment(c)
}

// alignTrailingComments lines up the comments on a run of consecutive lines,
// the way they are written by hand: one space past the longest line in the
// run. A run of one gets a single space, having nothing to line up with.
func alignTrailingComments(out string, marks []trailingMark) string {
	if len(marks) == 0 {
		return out
	}
	lines := strings.Split(out, "\n")
	pad := make(map[int]int, len(marks))
	for i := 0; i < len(marks); {
		j := i + 1
		for j < len(marks) && marks[j].line == marks[j-1].line+1 {
			j++
		}
		width := 0
		for _, m := range marks[i:j] {
			if m.col > width {
				width = m.col
			}
		}
		for _, m := range marks[i:j] {
			pad[m.line] = width - m.col
		}
		i = j
	}
	for _, m := range marks {
		n := pad[m.line]
		if n <= 0 || m.line >= len(lines) || m.col > len(lines[m.line]) {
			continue
		}
		line := lines[m.line]
		lines[m.line] = line[:m.col] + strings.Repeat(" ", n) + line[m.col:]
	}
	return strings.Join(lines, "\n")
}

// --- operator string tables ---

var binOpStr = [...]string{
	ast.BinAdd: "+",
	ast.BinSub: "-",
	ast.BinMul: "*",
	ast.BinDiv: "/",
	ast.BinMod: "%",
	ast.BinEq:  "==",
	ast.BinNeq: "!=",
	ast.BinLt:  "<",
	ast.BinLte: "<=",
	ast.BinGt:  ">",
	ast.BinGte: ">=",
	ast.BinAnd: "&&",
	ast.BinOr:  "||",
}

var unaryOpStr = [...]string{
	ast.UnaryNot:   "!",
	ast.UnaryNeg:   "-",
	ast.UnaryAddr:  "&",
	ast.UnaryDeref: "*",
}

var assignOpStr = [...]string{
	ast.AssignSet: "=",
	ast.AssignAdd: "+=",
	ast.AssignSub: "-=",
	ast.AssignMul: "*=",
	ast.AssignDiv: "/=",
	ast.AssignMod: "%=",
}

// --- document ---

func (f *formatter) formatDocument(doc *ast.Document) {
	f.doc = doc
	f.formatStmtSeq(doc.Stmts)
}

// formatStmtSeq writes a run of statements one per line, keeping a single
// blank line wherever the source left one or more. Two statements the source
// wrote apart stay apart, in a block as at the top level. A comment that
// trailed a statement is written back on that statement's line.
func (f *formatter) formatStmtSeq(stmts []ast.Stmt) {
	prevLine := 0
	for i := 0; i < len(stmts); i++ {
		s := stmts[i]
		pos := s.StmtPos()

		// Two statements the source wrote on one line are not separated by
		// the blank line above that line — only the first of them is.
		if i > 0 && pos != nil && pos.Line > prevLine && f.doc != nil && f.doc.BlankBefore(pos.Line) {
			f.blankLine()
		}
		if pos != nil {
			prevLine = pos.Line
		}

		c, hasTrailer := trailingComment(stmts, i)
		if hasTrailer {
			i++
			// A comment on a mark's line belongs to the mark, not to the
			// declaration below it — `#[go.async] // ERROR(check) …` names the
			// line the diagnostic lands on.
			if markLine(s) == c.Pos.Line {
				f.attrTrailer = c
				c = nil
			}
		}
		f.formatStmt(s)
		f.writeTrailing(c)
		f.newline()
	}
}

// markLine is the line a statement's last mark *closes* on, or 0 when it
// carries none.
func markLine(s ast.Stmt) int {
	a, ok := s.(ast.Attributed)
	if !ok {
		return 0
	}
	attrs := a.MacroAttrs()
	if len(attrs) == 0 {
		return 0
	}
	return attrs[len(attrs)-1].EndPos.Line
}

// markTrailer is the trailing comment c written after a struct or enum body
// item, or nil where c was written on the item's mark's line: that one is
// held for the mark, as a declaration's is, since a diagnostic about the mark
// lands there.
func (f *formatter) markTrailer(item any, c *ast.Comment) *ast.Comment {
	if s, ok := item.(ast.Stmt); ok && markLine(s) == c.Pos.Line {
		f.attrTrailer = c
		return nil
	}
	return c
}

// trailingComment returns the comment written after stmts[i] on its line.
func trailingComment(stmts []ast.Stmt, i int) (*ast.Comment, bool) {
	if i+1 >= len(stmts) {
		return nil, false
	}
	c, ok := stmts[i+1].(*ast.Comment)
	if !ok || !c.Inline {
		return nil, false
	}
	return c, true
}

// --- top-level and block statements ---

func (f *formatter) formatStmt(s ast.Stmt) {
	if a, ok := s.(ast.Attributed); ok {
		f.writeAttrs(a.MacroAttrs())
	}
	switch x := s.(type) {
	case *ast.Import:
		f.writeImport(x)
	case *ast.StructDef:
		f.writeStructDef(x)
	case *ast.EnumDef:
		f.writeEnumDef(x)
	case *ast.UnitDef:
		f.writeUnitDef(x)
	case *ast.ConstDecl:
		f.writeConstDecl(x)
	case *ast.VarDecl:
		f.writeVarDecl(x)
	case *ast.FuncDef:
		f.writeFuncDef(x)
	case *ast.ComponentDecl:
		f.writeComponentDecl(x)
	case *ast.ContextDecl:
		f.writeContextDecl(x)
	case *ast.VisualNode:
		f.writeVisualNode(x)
	case *ast.IfStmt:
		f.writeIfStmt(x)
	case *ast.ForStmt:
		f.writeForStmt(x)
	case *ast.MatchStmt:
		f.writeMatch(&x.Match)
	case *ast.AssignStmt:
		f.writeAssignStmt(x)
	case *ast.ToggleStmt:
		f.writeToggleStmt(x)
	case *ast.IncDecStmt:
		f.writeIncDecStmt(x)
	case *ast.VarStmt:
		f.writeVarStmt(x)
	case *ast.ReturnStmt:
		f.writeReturnStmt(x)
	case *ast.BreakStmt:
		f.write("break")
	case *ast.ContinueStmt:
		f.write("continue")
	case *ast.CallStmt:
		f.writeCallStmt(x)
	case *ast.Comment:
		f.writeComment(x)
	case *ast.DisabledDecl:
		f.writeDisabledDecl(x)
	}
}

// --- imports ---

func (f *formatter) writeImport(imp *ast.Import) {
	f.write("import ")
	// The alias slot already holds either an identifier or the dot.
	if imp.Alias != "" {
		f.write(imp.Alias + " ")
	}
	// A path holds its string's text as written, escapes and all.
	f.write(`"` + imp.Path + `"`)
	if imp.Replace != "" {
		f.write(` => "` + imp.Replace + `"`)
	}
}

// --- struct ---

func (f *formatter) writeStructDef(s *ast.StructDef) {
	f.write("struct ")
	if s.Name != "" {
		f.write(s.Name)
		f.writeTypeParams(s.TypeParams)
		f.write(" ")
	}
	if s.Alias != nil {
		f.write("= ")
		f.writeType(s.Alias)
		return
	}
	if len(s.Body) == 0 {
		f.write("{}")
		return
	}
	// Struct fields require semicolons (ASI newlines), so always multiline.
	f.write("{")
	body := takeHeaderComment(f, s.Body)
	f.newline()
	f.indent++
	widths := f.fieldWidths(body)
	for i := 0; i < len(body); i++ {
		f.blankBeforeBodyItem(i, bodyItemLine(body[i]))
		if f.writeBodyComment(body[i]) {
			continue
		}
		item, width := body[i], widths[i]
		var trailer *ast.Comment
		if i+1 < len(body) {
			if c, ok := body[i+1].(*ast.Comment); ok && c.Inline {
				trailer = f.markTrailer(item, c)
				i++
			}
		}
		f.writeStructBodyItemPadded(item, width)
		f.writeTrailing(trailer)
		f.newline()
	}
	f.indent--
	f.write("}")
}

// leadLine is the first line an item occupies, comments and marks included:
// the blank line an author left sits above those, not above the declaration.
func leadLine(line int, leading []*ast.Comment, attrs []ast.MacroAttr) int {
	if len(leading) > 0 && leading[0].Pos.Line > 0 {
		return leading[0].Pos.Line
	}
	if len(attrs) > 0 && attrs[0].Pos.Line > 0 {
		return attrs[0].Pos.Line
	}
	return line
}

// propLeadLine is leadLine for a component prop, whichever form it takes.
func propLeadLine(p ast.ParamOrEventDecl) int {
	switch v := p.(type) {
	case ast.Param:
		return leadLine(v.Pos.Line, v.Leading, v.Attrs)
	case ast.EventDecl:
		return leadLine(v.Pos.Line, v.Leading, v.Attrs)
	}
	return 0
}

// blankBeforeBodyItem keeps the blank line the source left above a struct or
// enum body item — the grouping in a long field list is the author's.
func (f *formatter) blankBeforeBodyItem(i, line int) {
	if i > 0 && line > 0 && f.doc != nil && f.doc.BlankBefore(line) {
		f.blankLine()
	}
}

// takeHeaderComment writes a comment sitting on the opening brace's line as a
// trailer on the brace and returns the body without it. It trails the brace,
// not the first item inside, which is where a body loop would otherwise put it.
func takeHeaderComment[T any](f *formatter, body []T) []T {
	if len(body) > 0 {
		if c, ok := any(body[0]).(*ast.Comment); ok && c.Inline {
			f.writeTrailing(c)
			return body[1:]
		}
	}
	return body
}

// writeBodyComment writes a struct or enum body item that is a comment on a
// line of its own, and reports whether it did. A trailing one is written by
// the loop that just wrote the item it trails.
func (f *formatter) writeBodyComment(item any) bool {
	c, ok := item.(*ast.Comment)
	if !ok || c.Inline {
		return false
	}
	f.writeComment(c)
	f.newline()
	return true
}

// fieldWidths is columnWidths for a struct body: a field's head is its names,
// and a method or a blank line ends a run.
func (f *formatter) fieldWidths(body []ast.StructBodyItem) []int {
	out := make([]int, len(body))
	start := 0
	flush := func(end int) {
		w := 0
		for _, item := range body[start:end] {
			if fd, ok := item.(*ast.StructField); ok && fd.Type != nil {
				w = max(w, len(strings.Join(fd.Names, ", ")))
			}
		}
		for i := start; i < end; i++ {
			if fd, ok := body[i].(*ast.StructField); ok && fd.Type != nil {
				out[i] = w
			}
		}
		start = end
	}
	for i := range body {
		if _, isFunc := body[i].(*ast.FuncDef); isFunc {
			flush(i)
			start = i + 1
			continue
		}
		if i > start {
			if line := bodyItemLine(body[i]); line > 0 && f.doc != nil && f.doc.BlankBefore(line) {
				flush(i)
			}
		}
	}
	flush(len(body))
	return out
}

func (f *formatter) writeStructBodyItemPadded(item ast.StructBodyItem, width int) {
	if a, ok := item.(ast.Attributed); ok {
		f.writeAttrs(a.MacroAttrs())
	}
	switch it := item.(type) {
	case *ast.StructField:
		names := strings.Join(it.Names, ", ")
		f.write(names)
		if it.Type != nil {
			f.write(strings.Repeat(" ", max(1, width-len(names)+1)))
			f.writeType(it.Type)
		}
		if it.Default != nil {
			f.write(" = ")
			f.writeExpr(it.Default)
		}
	case *ast.FuncDef:
		f.writeFuncDef(it)
	}
}

// --- enum ---

func (f *formatter) writeEnumDef(e *ast.EnumDef) {
	f.write("enum")
	if e.Name != "" {
		f.write(" " + e.Name)
	}
	f.writeTypeParams(e.TypeParams)
	f.write(" ")
	if e.Alias != nil {
		f.write("= ")
		f.writeType(e.Alias)
		return
	}
	f.write("{")
	body := e.Body
	if e.IsMultiline || enumNeedsLines(body) {
		body = takeHeaderComment(f, body)
		widths := f.memberWidths(body)
		f.newline()
		f.indent++
		for i := 0; i < len(body); i++ {
			f.blankBeforeBodyItem(i, bodyItemLine(body[i]))
			if f.writeBodyComment(body[i]) {
				continue
			}
			item, width := body[i], widths[i]
			head, last := memberList(body, i)
			i = last
			var trailer *ast.Comment
			if i+1 < len(body) {
				if c, ok := body[i+1].(*ast.Comment); ok && c.Inline {
					trailer = f.markTrailer(item, c)
					i++
				}
			}
			if a, ok := item.(ast.Attributed); ok {
				f.writeAttrs(a.MacroAttrs())
			}
			switch it := item.(type) {
			case *ast.EnumMember:
				f.writeEnumMember(head, body[last].(*ast.EnumMember), width)
			case *ast.FuncDef:
				f.writeFuncDef(it)
			}
			f.writeTrailing(trailer)
			f.newline()
		}
		f.indent--
		f.write("}")
		return
	}
	// Single-line form: members only (no funcs by construction).
	if len(body) == 0 {
		f.write("}")
		return
	}
	f.write(" ")
	for i := 0; i < len(body); i++ {
		if i > 0 {
			f.write(", ")
		}
		head, last := memberList(body, i)
		i = last
		f.writeEnumMember(head, body[last].(*ast.EnumMember), 0)
	}
	f.write(" }")
}

// enumNeedsLines reports whether a body cannot be written on one line: a
// method and a mark each take their own, and an atom listed with a member
// carrying a payload would take its type.
func enumNeedsLines(body []ast.EnumBodyItem) bool {
	atom, payload := false, false
	for _, item := range body {
		m, ok := item.(*ast.EnumMember)
		if !ok || len(m.Attrs) > 0 {
			return true
		}
		atom = atom || m.Payload == nil
		payload = payload || m.Payload != nil
	}
	return atom && payload
}

// memberList is the names written before the type the member at i shares,
// `a, b` of `a, b int`, and the index of the last. A comment or a mark among
// them ends the list, and the type is written again after it.
func memberList(body []ast.EnumBodyItem, i int) (head string, last int) {
	m, ok := body[i].(*ast.EnumMember)
	if !ok {
		return "", i
	}
	head = m.Name
	for m.SharesPayload && i+1 < len(body) {
		next, ok := body[i+1].(*ast.EnumMember)
		if !ok || len(next.Attrs) > 0 {
			break
		}
		head += ", " + next.Name
		m = next
		i++
	}
	return head, i
}

// writeEnumMember writes the names head and what m, the last of them, holds,
// the payload's type aligned at width as a struct field's is.
func (f *formatter) writeEnumMember(head string, m *ast.EnumMember, width int) {
	f.write(head)
	if m.Payload != nil {
		f.write(strings.Repeat(" ", max(1, width-len(head)+1)))
		f.writeType(m.Payload)
	}
	if m.Value != nil {
		f.write(" = ")
		f.writeExpr(m.Value)
	}
}

// memberWidths is fieldWidths for an enum body: a run of members carrying a
// payload aligns their types, and a member with none, a method or a blank
// line ends the run.
func (f *formatter) memberWidths(body []ast.EnumBodyItem) []int {
	out := make([]int, len(body))
	start := 0
	flush := func(end int) {
		w := 0
		for i := start; i < end; i++ {
			if m, ok := body[i].(*ast.EnumMember); ok && m.Payload != nil {
				head, last := memberList(body, i)
				w = max(w, len(head))
				i = last
			}
		}
		for i := start; i < end; i++ {
			if m, ok := body[i].(*ast.EnumMember); ok && m.Payload != nil {
				out[i] = w
			}
		}
		start = end
	}
	for i := range body {
		if m, ok := body[i].(*ast.EnumMember); !ok || m.Payload == nil {
			if _, isComment := body[i].(*ast.Comment); !isComment {
				flush(i)
				start = i + 1
				continue
			}
		}
		if i > start {
			if line := bodyItemLine(body[i]); line > 0 && f.doc != nil && f.doc.BlankBefore(line) {
				flush(i)
			}
		}
	}
	flush(len(body))
	return out
}

// --- unit ---

func (f *formatter) writeUnitDef(u *ast.UnitDef) {
	f.write("unit ")
	if u.Name != "" {
		f.write(u.Name)
		f.write(" ")
	}
	if u.Alias != nil {
		f.write("= ")
		f.writeType(u.Alias)
		return
	}
	f.write("{")
	if u.IsMultiline {
		body := takeHeaderComment(f, u.Body)
		f.newline()
		f.indent++
		for i := 0; i < len(body); i++ {
			f.blankBeforeBodyItem(i, bodyItemLine(body[i]))
			if f.writeBodyComment(body[i]) {
				continue
			}
			s, ok := body[i].(*ast.UnitSuffix)
			if !ok {
				continue
			}
			f.write(s.Name)
			if s.Factor != nil {
				f.write(" = ")
				f.writeExpr(s.Factor)
			}
			if i+1 < len(body) {
				if c, ok := body[i+1].(*ast.Comment); ok && c.Inline {
					f.writeTrailing(c)
					i++
				}
			}
			f.newline()
		}
		f.indent--
		f.write("}")
	} else if len(u.Suffixes()) == 0 {
		f.write("}")
	} else {
		f.write(" ")
		for i, s := range u.Suffixes() {
			if i > 0 {
				f.write(", ")
			}
			f.write(s.Name)
			if s.Factor != nil {
				f.write(" = ")
				f.writeExpr(s.Factor)
			}
		}
		f.write(" }")
	}
}

// --- const ---

func (f *formatter) writeConstDecl(c *ast.ConstDecl) {
	if c.IsGrouped {
		f.write("const (")
		f.newline()
		f.indent++
		for i, spec := range c.Specs {
			f.blankBeforeBodyItem(i, leadLine(spec.Pos.Line, spec.Leading, nil))
			f.writeLeadingComments(spec.Leading)
			f.writeVarSpec(spec)
			f.writeTrailing(spec.Trailing)
			f.newline()
		}
		f.writeLeadingComments(c.Tail)
		f.indent--
		f.write(")")
	} else {
		f.write("const ")
		for i, spec := range c.Specs {
			if i > 0 {
				f.write(", ")
			}
			f.writeVarSpec(spec)
		}
	}
}

// --- var ---

func (f *formatter) writeVarDecl(v *ast.VarDecl) {
	if v.IsGrouped {
		f.write("var (")
		f.newline()
		f.indent++
		for i, spec := range v.Specs {
			f.blankBeforeBodyItem(i, leadLine(spec.Pos.Line, spec.Leading, nil))
			f.writeLeadingComments(spec.Leading)
			f.writeVarSpec(spec)
			f.writeTrailing(spec.Trailing)
			f.newline()
		}
		f.writeLeadingComments(v.Tail)
		f.indent--
		f.write(")")
	} else {
		f.write("var ")
		for i, spec := range v.Specs {
			if i > 0 {
				f.write(", ")
			}
			f.writeVarSpec(spec)
		}
	}
}

func (f *formatter) writeVarSpec(spec ast.VarSpec) {
	for i, name := range spec.Names {
		if i > 0 {
			f.write(", ")
		}
		f.write(name)
	}
	if spec.Type != nil {
		f.write(" ")
		f.writeType(spec.Type)
	}
	if spec.Default != nil {
		f.write(" = ")
		f.writeExpr(spec.Default)
	}
	for _, h := range spec.Handlers {
		f.write(" ")
		f.writeEventHandler(h)
	}
}

// --- func ---

func (f *formatter) writeTypeParams(ps []ast.TypeParam) {
	if len(ps) == 0 {
		return
	}
	f.write("[")
	for i, p := range ps {
		if i > 0 {
			f.write(", ")
		}
		f.write(p.Name)
		if p.Constraint != nil {
			f.write(" ")
			f.writeType(p.Constraint)
		}
		if p.Default != nil {
			f.write(" = ")
			f.writeType(p.Default)
		}
	}
	f.write("]")
}

func (f *formatter) writeFuncDef(fn *ast.FuncDef) {
	if fn.Const {
		f.write("const ")
	}
	f.write("func ")
	if len(fn.RecvTypeParams) > 0 {
		// recv[T].method form: Name is "recv.method", split at the method's
		// dot and insert type params; a receiver may be qualified, ui.select.
		dot := strings.LastIndexByte(fn.Name, '.')
		f.write(fn.Name[:dot])
		f.writeTypeParams(fn.RecvTypeParams)
		f.write(fn.Name[dot:]) // ".method"
	} else {
		f.write(fn.Name)
	}
	f.writeTypeParams(fn.TypeParams)
	f.writeTargetIndex(fn.Target)
	f.write("(")
	f.writeParams(fn.Params)
	f.write(")")
	if fn.Body != nil {
		// Expression form: func name(params) => expr
		f.write(" => ")
		f.writeExpr(fn.Body)
	} else {
		// Block form: func name(params) ReturnType { stmts }
		if fn.ReturnType != nil {
			f.write(" ")
			f.writeType(fn.ReturnType)
		}
		// A declaration with no block is a signature — an #[intrinsic] id, a
		// #[foreign] correspondence, or a per-target override supplies the
		// answer. Printing `{}` here would write the fabricated body the form
		// exists to avoid, and would turn every such declaration back into one
		// the checker now rejects.
		if fn.Block.IsDefined() {
			f.write(" ")
			f.writeBlock(&fn.Block)
		}
	}
}

// --- component ---

// writeTargetIndex writes the `[target]` index naming what a declaration
// overrides. Nothing when the declaration overrides nothing.
func (f *formatter) writeTargetIndex(target ast.Expr) {
	if target == nil {
		return
	}
	f.write("[")
	f.writeExpr(target)
	f.write("]")
}

func (f *formatter) writeComponentDecl(c *ast.ComponentDecl) {
	if c.Const {
		f.write("const ")
	}
	f.write("component ")
	f.write(c.Name)
	f.writeTypeParams(c.TypeParams)
	f.writeTargetIndex(c.Target)
	// An empty prop list is written when the source wrote one: `component X()`
	// and `component X` are the same declaration, and the parens are the
	// author's.
	if len(c.Props.Props) > 0 || c.HasParens {
		f.write("(")
		f.writeProps(c.Props)
		f.write(")")
	}
	if c.ChildrenType != nil {
		f.write(" ")
		f.writeType(c.ChildrenType)
	}
	// No block at all is a signature, and printing `{}` for it would rewrite
	// the declaration into one that renders nothing.
	if c.Body.IsDefined() {
		f.write(" ")
		f.writeBlock(&c.Body)
	}
}

// writeContextDecl prints `component var name [Type] = default` (or `component
// const …`), the form that declares a context.
func (f *formatter) writeContextDecl(d *ast.ContextDecl) {
	if d.Const {
		f.write("component const ")
	} else {
		f.write("component var ")
	}
	f.write(d.Name)
	if d.Type != nil {
		f.write(" ")
		f.writeType(d.Type)
	}
	if d.Default != nil {
		f.write(" = ")
		f.writeExpr(d.Default)
	}
}

// --- visual node ---

func (f *formatter) writeVisualNode(vn *ast.VisualNode) {
	f.writeExpr(vn.Target)
	f.writeIndices(vn.TypeArgs)
	if vn.ID != "" {
		f.write(" #")
		f.write(vn.ID)
	}
	if len(vn.Args.Args) > 0 || vn.HasParens {
		f.write("(")
		f.writeArgs(vn.Args)
		f.write(")")
	}
	if vn.Block.IsDefined() {
		f.write(" ")
		f.writeBlock(&vn.Block)
	}
}

// --- control flow ---

func (f *formatter) writeIfStmt(s *ast.IfStmt) {
	f.write("if ")
	f.writeExpr(s.Cond)
	f.write(" ")
	f.writeBlock(&s.Body)
	if s.Else.IsDefined() {
		// An else block that is exactly one IfStmt is an `else if` chain;
		// print it as such rather than `else { if ... }`.
		if len(s.Else.Stmts) == 1 {
			if elseIf, ok := s.Else.Stmts[0].(*ast.IfStmt); ok {
				f.write(" else ")
				f.writeIfStmt(elseIf)
				return
			}
		}
		f.write(" else ")
		f.writeBlock(&s.Else)
	}
}

func (f *formatter) writeForStmt(s *ast.ForStmt) {
	f.write("for ")
	if s.Key != "" {
		f.write("var ")
		if s.KeyRef {
			f.write("&")
		}
		f.write(s.Key)
		if s.Value != "" {
			f.write(", ")
			if s.ValueRef {
				f.write("&")
			}
			f.write(s.Value)
		}
		f.write(" = ")
	}
	// `for { }` has no head to write, and the space already written is the
	// one that separates the keyword from the block.
	if s.Iter != nil {
		f.writeExpr(s.Iter)
		f.write(" ")
	}
	f.writeBlock(&s.Body)
	if s.Else.IsDefined() {
		f.write(" else ")
		f.writeBlock(&s.Else)
	}
}

// writeMatch writes a match, statement or expression. One written on a line
// with no comments stays on it; otherwise each arm takes a line of its own.
func (f *formatter) writeMatch(m *ast.Match) {
	f.write("match ")
	if m.Bind != "" {
		f.write("var " + m.Bind + " = ")
	}
	if m.Subject != nil {
		f.writeExpr(m.Subject)
		f.write(" ")
	}
	f.write("{")
	if len(m.Arms) == 0 && len(m.Tail) == 0 {
		f.write("}")
		return
	}
	oneLine := m.EndPos.Line == m.Pos.Line && len(m.Tail) == 0 && m.Head == nil
	for _, arm := range m.Arms {
		oneLine = oneLine && len(arm.Leading) == 0 && arm.Trailing == nil
	}
	if oneLine && f.writeOnOneLine(m, func() {
		f.write(" ")
		for i, arm := range m.Arms {
			if i > 0 {
				f.write("; ")
			}
			f.writeMatchArm(arm)
		}
		f.write(" }")
	}) {
		return
	}
	f.writeTrailing(m.Head)
	f.newline()
	f.indent++
	lines := make([]int, len(m.Arms))
	for i, arm := range m.Arms {
		lines[i] = leadLine(arm.Pos.Line, arm.Leading, nil)
	}
	for i, arm := range m.Arms {
		if f.blankBeforeListItem(lines, i) {
			f.blankLine()
		}
		f.writeLeadingComments(arm.Leading)
		f.writeMatchArm(arm)
		f.writeTrailing(arm.Trailing)
		f.newline()
	}
	f.writeLeadingComments(m.Tail)
	f.indent--
	f.write("}")
}

func (f *formatter) writeMatchArm(arm *ast.MatchArm) {
	if arm.Else {
		f.write("else")
	}
	for i, p := range arm.Patterns {
		if i > 0 {
			f.write(", ")
		}
		f.writeExpr(p)
	}
	if arm.IsBlock() {
		f.write(" ")
		f.writeBlock(&arm.Body)
		return
	}
	f.write(" => ")
	f.writeExpr(arm.Value)
}

// --- block statements ---

func (f *formatter) writeAssignStmt(s *ast.AssignStmt) {
	f.writeExpr(s.Target)
	f.write(" ")
	f.write(assignOpStr[s.Op])
	f.write(" ")
	f.writeExpr(s.Value)
}

func (f *formatter) writeToggleStmt(s *ast.ToggleStmt) {
	f.writeExpr(s.Target)
	f.write("!!")
}

func (f *formatter) writeIncDecStmt(s *ast.IncDecStmt) {
	f.writeExpr(s.Target)
	if s.IsDec {
		f.write("--")
	} else {
		f.write("++")
	}
}

func (f *formatter) writeVarStmt(s *ast.VarStmt) {
	f.write("var ")
	f.write(s.Name)
	if s.Type != nil {
		f.write(" ")
		f.writeType(s.Type)
	}
	if s.Init != nil {
		f.write(" = ")
		f.writeExpr(s.Init)
	}
}

func (f *formatter) writeReturnStmt(s *ast.ReturnStmt) {
	f.write("return")
	if s.Value != nil {
		f.write(" ")
		f.writeExpr(s.Value)
	}
}

// --- block ---

func (f *formatter) writeBlock(block *ast.StmtBlock) {
	f.write("{")
	stmts := block.Stmts
	switch {
	case !block.IsMultiline && len(stmts) == 0:
	case !block.IsMultiline && len(stmts) == 1 && f.writeOnOneLine(&stmts[0], func() {
		f.write(" ")
		f.formatStmt(stmts[0])
		f.write(" ")
	}):
	default:
		stmts = takeHeaderComment(f, stmts)
		f.newline()
		f.indent++
		f.formatStmtSeq(stmts)
		f.indent--
	}
	f.write("}")
}

// writeOnOneLine runs write and keeps what it wrote if that took one line, as
// a mark or a grouped const does not. The caller writes its form across lines
// otherwise, since that is what a reader of the first form's output sees.
func (f *formatter) writeOnOneLine(key any, write func()) bool {
	return f.writeIf(key, func() bool {
		line := f.line
		write()
		return f.line == line
	})
}

// writeIf runs write and drops what it wrote if write reports false. The answer
// is kept under key, or nested blocks would each double the work.
func (f *formatter) writeIf(key any, write func() bool) bool {
	if f.spread[key] {
		return false
	}
	before, written := *f, f.buf.Len()
	if write() {
		return true
	}
	*f = before
	f.buf.Truncate(written)
	f.spread[key] = true
	return false
}

// --- args ---

func (f *formatter) writeArgs(args ast.ArgList) {
	if len(args.Args) == 0 {
		return
	}
	// Only the last argument may span lines: one after it would start on a
	// later line, which is how a list written across lines reads.
	if args.IsMultiline || !f.writeIf(&args.Args[0], func() bool {
		line, fits := f.line, true
		for i, a := range args.Args {
			if i > 0 {
				f.write(", ")
			}
			fits = fits && f.line == line
			f.writeArgOrHandler(a)
		}
		return fits
	}) {
		f.newline()
		f.indent++
		for i, a := range args.Args {
			if i < len(args.Leading) {
				f.writeLeadingComments(args.Leading[i])
			}
			f.writeArgOrHandlerSpaced(a, true)
			f.write(",")
			if i < len(args.Trailing) && args.Trailing[i] != nil {
				f.writeTrailing(args.Trailing[i])
			}
			f.newline()
		}
		f.indent--
	}
}

func (f *formatter) writeArgOrHandler(a ast.ArgOrEventHandler) {
	f.writeArgOrHandlerSpaced(a, false)
}

// writeArgOrHandlerSpaced writes one argument. An argument on a line of its
// own names its parameter as a field of a struct literal written across lines
// does, `name = value`, and one in a list on one line keeps `name=value`.
func (f *formatter) writeArgOrHandlerSpaced(a ast.ArgOrEventHandler, spaced bool) {
	switch v := a.(type) {
	case ast.Arg:
		if v.Name != "" {
			f.write(v.Name)
			if spaced {
				f.write(" = ")
			} else {
				f.write("=")
			}
		}
		f.writeExpr(v.Value)
	case ast.EventHandler:
		f.writeEventHandler(v)
	}
}

func (f *formatter) writeEventHandler(h ast.EventHandler) {
	f.write("@")
	f.write(h.Name)
	if len(h.Params.Params) > 0 {
		f.write("(")
		f.writeParams(h.Params)
		f.write(")")
	}
	f.write(" ")
	f.writeBlock(&h.Body)
}

// --- params ---

func (f *formatter) writeParams(pl ast.ParamList) {
	if pl.IsMultiline {
		f.newline()
		f.indent++
		heads := make([]string, len(pl.Params))
		lines := make([]int, len(pl.Params))
		for i, p := range pl.Params {
			heads[i] = alignedHead(p)
			lines[i] = leadLine(p.Pos.Line, p.Leading, p.Attrs)
		}
		widths := f.columnWidths(heads, lines)
		for i, p := range pl.Params {
			if f.blankBeforeListItem(lines, i) {
				f.blankLine()
			}
			f.writeParamPadded(p, true, widths[i])
			f.write(",")
			f.writeTrailing(p.Trailing)
			f.newline()
		}
		f.indent--
	} else {
		for i, p := range pl.Params {
			if i > 0 {
				f.write(", ")
			}
			f.writeParam(p, false)
		}
	}
}

func (f *formatter) writeParam(p ast.Param, multiline bool) {
	f.writeParamPadded(p, multiline, 0)
}

// writeParamPadded writes a parameter with its name padded to width, which is
// how a list written across lines lines its types up in a column.
func (f *formatter) writeParamPadded(p ast.Param, multiline bool, width int) {
	f.writeLeadingComments(p.Leading)
	f.writeParamAttrs(p.Attrs, p.Pos, multiline)
	head := paramHead(p)
	f.write(head)
	if p.Type != nil {
		f.write(strings.Repeat(" ", max(1, width-len(head)+1)))
		f.writeType(p.Type)
	}
	if p.Default != nil {
		f.write(" = ")
		f.writeExpr(p.Default)
	}
}

// --- props (component params) ---

// propComment is the comment written after a component prop on its line.
func propComment(p ast.ParamOrEventDecl) *ast.Comment {
	switch v := p.(type) {
	case ast.Param:
		return v.Trailing
	case ast.EventDecl:
		return v.Trailing
	}
	return nil
}

// marksInline reports whether any of a declaration's marks is written on the
// declaration's own line, which writeParamAttrs decides for a list written
// across lines.
func marksInline(attrs []ast.MacroAttr, declPos ast.Pos) bool {
	for _, a := range attrs {
		if a.Pos.IsSet() && declPos.IsSet() && a.Pos.Line >= declPos.Line {
			return true
		}
	}
	return false
}

// alignedHead is paramHead for an item of a list written across lines, or
// empty for one whose head does not start the line -- a mark written before
// it on its line -- since padding it would line nothing up.
func alignedHead(p ast.Param) string {
	if p.Type == nil || marksInline(p.Attrs, p.Pos) {
		return ""
	}
	return paramHead(p)
}

// paramHead is what a parameter writes before its type: the binding colon, a
// `const`, and the name.
func paramHead(p ast.Param) string {
	head := p.Name
	if p.Const {
		head = "const " + head
	}
	if p.Bidirectional {
		head = ":" + head
	}
	return head
}

// propHead is paramHead for a component prop. It is empty for an event, whose
// parameters follow its name in parens and so take no part in lining types up.
func propHead(p ast.ParamOrEventDecl) string {
	if v, ok := p.(ast.Param); ok {
		return alignedHead(v)
	}
	return ""
}

// columnWidths is, for each item of a list written across lines, the width its
// head is padded to so the types after the heads line up: the widest head in
// its run, a run being the items between two blank lines, as gofmt lines up a
// struct's fields. An item with no head is 0 and is written as it is.
func (f *formatter) columnWidths(heads []string, lines []int) []int {
	out := make([]int, len(heads))
	start := 0
	flush := func(end int) {
		w := 0
		for _, h := range heads[start:end] {
			w = max(w, len(h))
		}
		for i := start; i < end; i++ {
			if heads[i] != "" {
				out[i] = w
			}
		}
		start = end
	}
	for i := 1; i < len(heads); i++ {
		if f.blankBeforeListItem(lines, i) {
			flush(i)
		}
	}
	flush(len(heads))
	return out
}

// blankBeforeListItem reports whether the source left a blank line between
// item i of a list and the one before it, lines being where each starts. An
// item on its predecessor's line has none: the blank above that line is above
// the list -- the one before a declaration whose parameters begin on its own
// line -- and read as one, the list was split and its run of types ended.
func (f *formatter) blankBeforeListItem(lines []int, i int) bool {
	return i > 0 && lines[i] > lines[i-1] && f.doc != nil && f.doc.BlankBefore(lines[i])
}

// writeLeadingComments writes comments above whatever follows, one per line.
func (f *formatter) writeLeadingComments(comments []*ast.Comment) {
	for _, c := range comments {
		f.writeComment(c)
		f.newline()
	}
}

func (f *formatter) writeProps(pl ast.PropList) {
	if pl.IsMultiline {
		f.newline()
		f.indent++
		heads := make([]string, len(pl.Props))
		lines := make([]int, len(pl.Props))
		for i, p := range pl.Props {
			heads[i] = propHead(p)
			lines[i] = propLeadLine(p)
		}
		widths := f.columnWidths(heads, lines)
		for i, p := range pl.Props {
			if f.blankBeforeListItem(lines, i) {
				f.blankLine()
			}
			f.writePropOrEventPadded(p, true, widths[i])
			f.write(",")
			f.writeTrailing(propComment(p))
			f.newline()
		}
		f.indent--
	} else {
		for i, p := range pl.Props {
			if i > 0 {
				f.write(", ")
			}
			f.writePropOrEvent(p, false)
		}
	}
}

func (f *formatter) writePropOrEvent(p ast.ParamOrEventDecl, multiline bool) {
	f.writePropOrEventPadded(p, multiline, 0)
}

func (f *formatter) writePropOrEventPadded(p ast.ParamOrEventDecl, multiline bool, width int) {
	switch v := p.(type) {
	case ast.Param:
		f.writeParamPadded(v, multiline, width)
	case ast.EventDecl:
		f.writeLeadingComments(v.Leading)
		f.writeParamAttrs(v.Attrs, v.Pos, multiline)
		f.write("@")
		f.write(v.Name)
		if !v.HasParens && len(v.Params.Params) == 0 {
			return
		}
		f.write("(")
		f.writeParams(v.Params)
		f.write(")")
	}
}

// writeFuncTypeParams writes a func type's parameter list, which an event
// declaration shares: a name where one was written, then the type.
func (f *formatter) writeFuncTypeParams(params []ast.FuncTypeParam) {
	for i, p := range params {
		if i > 0 {
			f.write(", ")
		}
		if p.Name != "" {
			f.write(p.Name)
			f.write(" ")
		}
		f.writeType(p.Type)
	}
}

// --- expressions ---

func (f *formatter) writeExpr(e ast.Expr) {
	if e == nil {
		return
	}
	// A type a bracket holds, `func(int) bool`, `struct {}`: nothing else
	// puts one where an expression goes.
	if t, ok := e.(ast.TypeExpr); ok {
		f.writeType(t)
		return
	}
	switch x := e.(type) {
	case *ast.LiteralExpr:
		f.writeLiteral(x)
	case *ast.UnitLiteral:
		// x.Raw already includes the suffix (parser stores "1rem" in Raw).
		f.write(x.Raw)
	case *ast.IdentExpr:
		f.write(x.Name)
	case *ast.BinaryExpr:
		f.writeExpr(x.Left)
		f.write(" ")
		f.write(binOpStr[x.Op])
		f.write(" ")
		f.writeExpr(x.Right)
	case *ast.UnaryExpr:
		f.write(unaryOpStr[x.Op])
		f.writeExpr(x.Operand)
	case *ast.MatchExpr:
		f.writeMatch(&x.Match)
	case *ast.TernaryExpr:
		f.writeExpr(x.Cond)
		f.write(" ? ")
		f.writeExpr(x.Then)
		f.write(" : ")
		f.writeExpr(x.Else)
	case *ast.SelectExpr:
		f.writeSelectExpr(x)
	case *ast.IndexExpr:
		f.writeExpr(x.Operand)
		f.writeIndices(x.Indices)
	case *ast.CallExpr:
		f.writeExpr(x.Func)
		if x.ID != "" {
			// Element-reference declaration: `name #id(...)`.
			f.write(" #")
			f.write(x.ID)
		}
		f.write("(")
		f.writeArgs(x.Args)
		f.write(")")
	case *ast.StructExpr:
		f.writeStructExpr(x)
	case *ast.MapLit:
		f.writeMapLit(x)
	case *ast.ListExpr:
		f.writeListExpr(x)
	case *ast.SpreadExpr:
		f.write("...")
		f.writeExpr(x.Operand)
	case *ast.InterpolationExpr:
		f.writeInterpolation(x)
	case *ast.I18nInterpExpr:
		f.writeI18nInterp(x)
	case *ast.I18nPlaceholderExpr:
		f.writeI18nPlaceholder(x)
	case *ast.FormatExpr:
		// A string holds its fields on the line it is written on.
		args := x.Args
		args.IsMultiline = false
		f.writeExpr(x.Value)
		f.write(", ")
		f.writeArgs(args)
	case *ast.LambdaExpr:
		f.writeLambda(x)
	case *ast.ParenExpr:
		f.write("(")
		f.writeExpr(x.Inner)
		f.write(")")
	case *ast.ConstExpr:
		f.write("const ")
		f.writeExpr(x.Operand)
	}
}

func (f *formatter) writeLiteral(lit *ast.LiteralExpr) {
	switch lit.Kind {
	case ast.LiteralStringQuoted:
		f.write(`"`)
		f.write(lit.Raw)
		f.write(`"`)
	case ast.LiteralStringBackticked:
		f.write("`")
		f.write(lit.Raw)
		f.write("`")
	case ast.LiteralStringTrippleQuoted:
		f.write(`"""`)
		f.write(lit.Raw)
		f.write(`"""`)
	default:
		f.write(lit.Raw)
	}
}

// writeCallStmt emits a statement-level call. The `name #id(...)`
// element-reference form is handled by the generic CallExpr writer
// (which emits the `#id` from CallExpr.ID).
func (f *formatter) writeCallStmt(s *ast.CallStmt) {
	f.writeExpr(s.Call)
}

func (f *formatter) writeSelectExpr(x *ast.SelectExpr) {
	f.writeExpr(x.Operand)
	f.write(".")
	f.write(x.Field)
}

func (f *formatter) writeStructExpr(x *ast.StructExpr) {
	if x.Package != "" {
		f.write(x.Package)
		f.write(".")
	}
	if x.Name != "" {
		f.write(x.Name)
	}
	f.writeIndices(x.TypeArgs)
	if x.Anon != nil {
		f.writeStructDef(x.Anon)
	}
	f.write("{")
	if x.Multiline && len(x.Fields) > 0 {
		f.newline()
		f.indent++
		for _, field := range x.Fields {
			f.writeStructFieldLit(field, true)
			f.write(",")
			f.newline()
		}
		f.indent--
		f.write("}")
	} else {
		for i, field := range x.Fields {
			if i > 0 {
				f.write(", ")
			}
			f.writeStructFieldLit(field, false)
		}
		f.write("}")
	}
}

// writeStructFieldLit writes one field of a struct literal. A literal written
// on one line is nearly always an argument, where the surrounding list already
// spells `name=value`; spacing the `=` there would put both spellings a few
// characters apart on one line. Written across lines each field stands alone,
// and reads as the assignment it is.
func (f *formatter) writeStructFieldLit(field ast.StructFieldLit, multiline bool) {
	if field.Spread {
		f.write("...")
		f.writeExpr(field.Value)
		return
	}
	f.write(field.Name)
	if field.IsShorthand() {
		return
	}
	f.write(fieldAssign(multiline))
	f.writeExpr(field.Value)
}

// fieldAssign is the `=` of a struct or map literal field, spaced or not.
func fieldAssign(multiline bool) string {
	if multiline {
		return " = "
	}
	return "="
}

func (f *formatter) writeMapLit(x *ast.MapLit) {
	f.write("{")
	if x.Multiline {
		f.newline()
		f.indent++
		for _, e := range x.Entries {
			f.writeExpr(e.Key)
			f.write(fieldAssign(true))
			f.writeExpr(e.Value)
			f.write(",")
			f.newline()
		}
		f.indent--
		f.write("}")
		return
	}
	for i, e := range x.Entries {
		if i > 0 {
			f.write(", ")
		}
		f.writeExpr(e.Key)
		f.write(fieldAssign(false))
		f.writeExpr(e.Value)
	}
	f.write("}")
}

func (f *formatter) writeListExpr(x *ast.ListExpr) {
	f.write("[")
	if x.IsMultiline {
		f.newline()
		f.indent++
		for i, el := range x.Elements {
			if i < len(x.ElemLeading) {
				f.writeLeadingComments(x.ElemLeading[i])
			}
			f.writeExpr(el)
			f.write(",")
			if i < len(x.ElemTrailing) {
				f.writeTrailing(x.ElemTrailing[i])
			}
			f.newline()
		}
		f.writeLeadingComments(x.Tail)
		f.indent--
		f.write("]")
	} else {
		for i, el := range x.Elements {
			if i > 0 {
				f.write(", ")
			}
			f.writeExpr(el)
		}
		f.write("]")
	}
}

func (f *formatter) writeInterpolation(x *ast.InterpolationExpr) {
	switch x.Style {
	case ast.StyleTriple:
		f.write(`"""`)
	case ast.StyleRaw:
		f.write("`")
	default:
		f.write(`"`)
	}
	for _, part := range x.Parts {
		if lit, ok := x.Text(part); ok {
			f.write(lit.Raw)
		} else {
			f.write("{")
			f.writeExpr(part)
			f.write("}")
		}
	}
	switch x.Style {
	case ast.StyleTriple:
		f.write(`"""`)
	case ast.StyleRaw:
		f.write("`")
	default:
		f.write(`"`)
	}
}

func (f *formatter) writeI18nInterp(x *ast.I18nInterpExpr) {
	f.write("$")
	switch x.Style {
	case ast.StyleTriple:
		f.write(`"""`)
	default:
		f.write(`"`)
	}
	for _, part := range x.Parts {
		if lit, ok := part.(*ast.LiteralExpr); ok {
			f.write(lit.Raw)
		} else {
			f.write("{")
			f.writeExpr(part)
			f.write("}")
		}
	}
	switch x.Style {
	case ast.StyleTriple:
		f.write(`"""`)
	default:
		f.write(`"`)
	}
}

func (f *formatter) writeI18nPlaceholder(x *ast.I18nPlaceholderExpr) {
	f.writeExpr(x.Value)
	if x.Type != "" {
		f.write(", ")
		f.write(x.Type)
	}
	if x.Style != "" {
		f.write(", ")
		f.write(x.Style)
	}
	if len(x.Cases) > 0 {
		writeCase := func(c ast.I18nCase) {
			f.write(c.Selector)
			f.write("{")
			for _, p := range c.Body {
				if lit, ok := p.(*ast.LiteralExpr); ok {
					f.write(lit.Raw)
				} else {
					f.write("{")
					f.writeExpr(p)
					f.write("}")
				}
			}
			f.write("}")
		}
		if x.Multiline {
			// The closing brace is the caller's, and lands back at this
			// indent once the cases are done.
			f.write(",")
			f.indent++
			for _, c := range x.Cases {
				for _, cm := range c.Leading {
					f.newline()
					f.writeComment(cm)
				}
				f.newline()
				writeCase(c)
			}
			f.indent--
			f.newline()
			return
		}
		f.write(", ")
		for i, c := range x.Cases {
			if i > 0 {
				f.write(" ")
			}
			writeCase(c)
		}
	}
}

func (f *formatter) writeLambda(x *ast.LambdaExpr) {
	f.write("func(")
	f.writeParams(x.Params)
	f.write(")")
	if x.Body != nil {
		f.write(" => ")
		f.writeExpr(x.Body)
	} else {
		if x.ReturnType != nil {
			f.write(" ")
			f.writeType(x.ReturnType)
		}
		f.write(" ")
		f.writeBlock(&x.Block)
	}
}

// --- type expressions ---

func (f *formatter) writeType(te ast.TypeExpr) {
	if te == nil {
		return
	}
	switch t := te.(type) {
	case *ast.NamedType:
		if t.Package != "" {
			f.write(t.Package)
			f.write(".")
		}
		f.write(t.Name)
		if len(t.TypeArgs) > 0 {
			f.write("[")
			for i, arg := range t.TypeArgs {
				if i > 0 {
					f.write(", ")
				}
				f.writeType(arg)
			}
			f.write("]")
		}
	case *ast.FuncType:
		f.write("func(")
		f.writeFuncTypeParams(t.Params)
		f.write(")")
		if t.Return != nil {
			f.write(" ")
			f.writeType(t.Return)
		}
	case *ast.ComponentType:
		f.write("component")
		if len(t.Params) > 0 || t.HasParens {
			f.write("(")
			for i, p := range t.Params {
				if i > 0 {
					f.write(", ")
				}
				if p.Name != "" {
					f.write(p.Name)
					f.write(" ")
				}
				f.writeType(p.Type)
			}
			f.write(")")
		}
		if t.Tree != nil {
			f.write(" ")
			f.writeType(t.Tree)
		}
	case *ast.VariadicType:
		f.write("...")
		f.writeType(t.Elem)
	case *ast.StructDef:
		f.writeStructDef(t)
	case *ast.EnumDef:
		f.writeEnumDef(t)
	case *ast.UnitDef:
		f.writeUnitDef(t)
	}
}

// --- comments ---

func (f *formatter) writeComment(c *ast.Comment) {
	f.write(c.Text)
}

// --- disabled ---

func (f *formatter) writeDisabledDecl(d *ast.DisabledDecl) {
	f.write("/- ")
	f.formatStmt(d.Inner)
}

// --- attr ---

func (f *formatter) writeAttrs(attrs []ast.MacroAttr) {
	for i, attr := range attrs {
		for _, c := range attr.Leading {
			f.writeComment(c)
			f.newline()
		}
		f.writeAttr(attr)
		switch {
		case attr.Trailing != nil:
			f.writeTrailing(attr.Trailing)
		case i == len(attrs)-1 && f.attrTrailer != nil:
			f.writeTrailing(f.attrTrailer)
			f.attrTrailer = nil
		}
		f.newline()
	}
}

func (f *formatter) writeAttr(attr ast.MacroAttr) {
	f.write("#[")
	if attr.Alias != "" {
		f.write(attr.Alias)
		f.write(".")
	}
	f.write(attr.Name)
	if len(attr.Args) > 0 {
		f.write("(")
		if attr.IsMultiline {
			f.newline()
			f.indent++
			for i, arg := range attr.Args {
				f.writeArgOrHandlerSpaced(arg, true)
				f.write(",")
				if i < len(attr.ArgTrailing) && attr.ArgTrailing[i] != nil {
					f.writeTrailing(attr.ArgTrailing[i])
				}
				f.newline()
			}
			f.indent--
		} else {
			for i, arg := range attr.Args {
				if i > 0 {
					f.write(", ")
				}
				f.writeArgOrHandler(arg)
			}
		}
		f.write(")")
	}
	f.write("]")
}

// writeParamAttrs places a parameter's marks where the source put them: on
// their own line above the parameter, or inline ahead of it. A multiline list
// is not the question — `#[wildcard(...)] data map[string, string]` reads as
// one parameter whichever way the list is written.
func (f *formatter) writeParamAttrs(attrs []ast.MacroAttr, declPos ast.Pos, multiline bool) {
	for _, attr := range attrs {
		f.writeAttr(attr)
		ownLine := multiline
		if attr.Pos.IsSet() && declPos.IsSet() {
			// A synthesized declaration has no source to follow; one that was
			// written says where its marks go.
			ownLine = attr.Pos.Line < declPos.Line
		}
		if ownLine {
			f.newline()
		} else {
			f.write(" ")
		}
	}
}

// writeIndices writes a bracket's contents: an index, or a list of type
// arguments. Nothing when there are none.
func (f *formatter) writeIndices(xs []ast.Expr) {
	if len(xs) == 0 {
		return
	}
	f.write("[")
	for i, x := range xs {
		if i > 0 {
			f.write(", ")
		}
		f.writeExpr(x)
	}
	f.write("]")
}
