package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"duckfam.us/sngl"
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/parser"
)

// decls is what a name lookup needs of the sources around the one being
// rewritten: each component's two-way props, and the component each `#id`
// names.
type decls struct {
	twoWay map[string]map[string]bool
	ids    map[string]string
	// events is how many parameters each component's events pass.
	events map[string]map[string]int
}

func newDecls() *decls {
	return &decls{twoWay: map[string]map[string]bool{}, ids: map[string]string{}, events: map[string]map[string]int{}}
}

// library is what lib/ declares, by a component's bare name.
var library = newDecls()

func loadLibrary(root string) {
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".sngl") {
			if data, err := os.ReadFile(path); err == nil {
				library.add(string(data))
			}
		}
		return nil
	})
}

func (d *decls) add(src string) {
	d.addEvents(src)
	src = declareEvents("", src)
	toks, _ := parser.Tokenize(src)
	marks := colonMarks(src, toks)
	doc, err := sngl.Parse("", strings.NewReader(blank(src, marks)))
	if err != nil {
		return
	}
	lines := lineStarts(src)
	visit(reflect.ValueOf(doc), func(n any) {
		switch x := n.(type) {
		case *ast.ComponentDecl:
			if x.Target != nil {
				return
			}
			for _, p := range x.Props.Props {
				if isTwoWay(p, src, lines, marks) {
					if d.twoWay[x.Name] == nil {
						d.twoWay[x.Name] = map[string]bool{}
					}
					d.twoWay[x.Name][p.Name] = true
				}
			}
		case *ast.VisualNode:
			if x.ID != "" {
				d.ids[x.ID] = base(x.TargetName())
			}
		case *ast.CallStmt:
			if x.Call != nil && x.Call.ID != "" {
				d.ids[x.Call.ID] = base(calleeName(x.Call.Func))
			}
		}
	})
}

func calleeName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return x.Name
	case *ast.SelectExpr:
		return x.Field
	case *ast.IndexExpr:
		return calleeName(x.Operand)
	}
	return ""
}

func base(name string) string { return name[strings.LastIndexByte(name, '.')+1:] }

func isTwoWay(p ast.Param, src string, lines []int, marks map[int]int) bool {
	if t, ok := p.Type.(*ast.NamedType); ok && t.Package == "" && t.Name == "ref" {
		return true
	}
	_, marked := marks[posOffset(src, lines, p.Pos)]
	return marked
}

// visit calls f on every node pointer under v.
func visit(v reflect.Value, f func(any)) {
	switch v.Kind() {
	case reflect.Interface:
		if !v.IsNil() {
			visit(v.Elem(), f)
		}
	case reflect.Pointer:
		if v.IsNil() {
			return
		}
		f(v.Interface())
		visit(v.Elem(), f)
	case reflect.Struct:
		for _, field := range v.Fields() {
			visit(field, f)
		}
	case reflect.Slice:
		for i := range v.Len() {
			visit(v.Index(i), f)
		}
	}
}

// colonMarks is each `:` that marks a two-way prop or a binding: the offset
// of the name after it, to its own.
func colonMarks(src string, toks []parser.Token) map[int]int {
	lines := lineStarts(src)
	marks := map[int]int{}
	var open []parser.TokenType
	prev, closed := parser.TokenType(0), parser.TokenType(0)
	for i, t := range toks {
		switch t.Type {
		case parser.LINE_COMMENT, parser.BLOCK_COMMENT, parser.SEMICOLON:
			continue
		case parser.LPAREN, parser.LBRACE, parser.LBRACKET, parser.ATTR_OPEN:
			open = append(open, t.Type)
		case parser.RPAREN, parser.RBRACE, parser.RBRACKET:
			if len(open) > 0 {
				closed = open[len(open)-1]
				open = open[:len(open)-1]
			}
		}
		before := prev
		prev = t.Type
		if t.Type != parser.COLON || len(open) == 0 || open[len(open)-1] != parser.LPAREN || i+1 >= len(toks) || toks[i+1].Type != parser.IDENT {
			continue
		}
		if before == parser.LPAREN || before == parser.COMMA || before == parser.RBRACKET && closed == parser.ATTR_OPEN {
			marks[offset(src, lines, toks[i+1])] = offset(src, lines, t)
		}
	}
	return marks
}

func blank(src string, marks map[int]int) string {
	b := []byte(src)
	for _, at := range marks {
		b[at] = ' '
	}
	return string(b)
}

func posOffset(src string, lines []int, p ast.Pos) int {
	if p.Line < 1 || p.Line > len(lines) {
		return -1
	}
	return offset(src, lines, parser.Token{Line: p.Line, Column: p.Column})
}

// twoWay rewrites `:name`: a declaration to a `ref[T]`, a binding to `&` or
// to the reference itself, and a read of a two-way prop to `*name`.
type twoWay struct {
	path, src string
	lines     []int
	toks      []parser.Token
	marks     map[int]int
	decls     *decls
	edits     []edit
	seen      map[int]bool
	scopes    []map[string]binding
}

// binding is what a name means: a two-way prop, a handle to a component, or
// neither.
type binding struct {
	ref  bool
	comp string
}

func twoWayEdits(path, src string, toks []parser.Token, around *decls) []edit {
	r := &twoWay{path: path, src: src, lines: lineStarts(src), toks: toks, decls: around, seen: map[int]bool{}}
	r.marks = colonMarks(src, toks)
	doc, err := sngl.Parse(path, strings.NewReader(blank(src, r.marks)))
	if err != nil {
		if len(r.marks) > 0 {
			fmt.Fprintf(os.Stderr, "%s: does not parse, and holds %d `:name`: %v\n", path, len(r.marks), err)
		}
		return nil
	}
	r.push()
	for _, s := range doc.Stmts {
		r.stmt(s)
	}
	for name, at := range r.marks {
		if !r.seen[name] {
			fmt.Fprintf(os.Stderr, "%s:%d: a `:name` was not reached\n", path, 1+strings.Count(src[:at], "\n"))
		}
	}
	return r.edits
}

func (r *twoWay) push()                         { r.scopes = append(r.scopes, map[string]binding{}) }
func (r *twoWay) pop()                          { r.scopes = r.scopes[:len(r.scopes)-1] }
func (r *twoWay) bind(name string, b binding)   { r.scopes[len(r.scopes)-1][name] = b }
func (r *twoWay) edit(at, end int, text string) { r.edits = append(r.edits, edit{at, end, text}) }

func (r *twoWay) lookup(name string) binding {
	for _, v := range slices.Backward(r.scopes) {
		if b, ok := v[name]; ok {
			return b
		}
	}
	return binding{}
}

func (r *twoWay) propsOf(comp string) map[string]bool {
	if p, ok := r.decls.twoWay[comp]; ok {
		return p
	}
	return library.twoWay[comp]
}

func (r *twoWay) block(b *ast.StmtBlock) {
	r.push()
	for _, s := range b.Stmts {
		r.stmt(s)
	}
	r.pop()
}

func (r *twoWay) component(x *ast.ComponentDecl) {
	r.push()
	defer r.pop()
	known := map[string]bool{}
	if x.Target != nil {
		known = r.propsOf(base(x.Name))
	}
	self := base(x.Name)
	if x.Target == nil && r.decls.twoWay[self] == nil {
		self = ""
	}
	r.bind("this", binding{comp: self})
	for _, pd := range x.Props.Props {
		at := posOffset(r.src, r.lines, pd.Pos)
		colon, marked := r.marks[at]
		if marked {
			r.seen[at] = true
			r.edit(colon, colon+1, "")
			if x.Target == nil {
				r.declared(at, pd)
			}
		}
		if pd.Default != nil {
			r.expr(pd.Default, false)
		}
		if x.Target != nil {
			r.bind(pd.Name, binding{ref: known[pd.Name] || marked})
		} else {
			r.bind(pd.Name, binding{ref: isTwoWay(pd, r.src, r.lines, r.marks)})
		}
	}
	visit(reflect.ValueOf(&x.Body), func(n any) {
		switch n := n.(type) {
		case *ast.VisualNode:
			if n.ID != "" {
				r.bind(n.ID, binding{comp: base(n.TargetName())})
			}
		case *ast.CallStmt:
			if n.Call != nil && n.Call.ID != "" {
				r.bind(n.Call.ID, binding{comp: base(calleeName(n.Call.Func))})
			}
		}
	})
	for _, s := range x.Body.Stmts {
		if v, ok := s.(*ast.VarDecl); ok {
			for _, sp := range v.Specs {
				for _, n := range sp.Names {
					r.bind(n, binding{})
				}
			}
		}
	}
	for _, s := range x.Body.Stmts {
		r.stmt(s)
	}
}

// declared wraps the type written after the name at in a ref, and writes the
// zero an unbound prop used to start from.
func (r *twoWay) declared(at int, pd ast.Param) {
	i := 0
	for i < len(r.toks) && offset(r.src, r.lines, r.toks[i]) != at {
		i++
	}
	start, end, depth := -1, -1, 0
scan:
	for _, t := range r.toks[i+1:] {
		switch t.Type {
		case parser.LPAREN, parser.LBRACE, parser.LBRACKET:
			depth++
		case parser.ASSIGN, parser.COMMA, parser.SEMICOLON, parser.LINE_COMMENT, parser.BLOCK_COMMENT:
			if depth == 0 {
				break scan
			}
		case parser.RPAREN, parser.RBRACE, parser.RBRACKET:
			if depth == 0 {
				break scan
			}
			depth--
		}
		o := offset(r.src, r.lines, t)
		if start < 0 {
			start = o
		}
		end = o + len(t.Literal)
	}
	if start < 0 {
		typ := literalType(pd.Default)
		if typ == "" {
			fmt.Fprintf(os.Stderr, "%s:%d: :%s declares no type\n", r.path, pd.Pos.Line, pd.Name)
			return
		}
		r.edit(at+len(pd.Name), at+len(pd.Name), " ref["+typ+"]")
		return
	}
	r.edit(start, start, "ref[")
	zero := ""
	if pd.Default == nil {
		if nt, ok := pd.Type.(*ast.NamedType); ok && nt.Package == "" {
			switch nt.Name {
			case "string":
				zero = ` = ""`
			case "bool":
				zero = " = false"
			case "int", "float":
				zero = " = 0"
			case "option":
				zero = " = null"
			case "list":
				zero = " = []"
			}
		}
		if zero == "" {
			fmt.Fprintf(os.Stderr, "%s:%d: %s has no default and is required now\n", r.path, pd.Pos.Line, pd.Name)
		}
	}
	r.edit(end, end, "]"+zero)
}

func literalType(e ast.Expr) string {
	l, ok := e.(*ast.LiteralExpr)
	if !ok {
		return ""
	}
	switch l.Kind {
	case ast.LiteralInt:
		return "int"
	case ast.LiteralFloat:
		return "float"
	case ast.LiteralBool:
		return "bool"
	case ast.LiteralStringQuoted, ast.LiteralStringBackticked, ast.LiteralStringTrippleQuoted:
		return "string"
	}
	return ""
}

func (r *twoWay) params(ps []ast.Param) {
	for _, p := range ps {
		if p.Default != nil {
			r.expr(p.Default, false)
		}
		b := binding{}
		if t, ok := p.Type.(*ast.NamedType); ok && r.propsOf(t.Name) != nil {
			b.comp = t.Name
		}
		r.bind(p.Name, b)
	}
}

func (r *twoWay) function(x *ast.FuncDef) {
	r.push()
	defer r.pop()
	if recv, _, ok := ast.SplitMethodName(x.Name); ok && r.propsOf(base(recv)) != nil {
		r.bind("this", binding{comp: base(recv)})
		if x.Target != nil { // an override's body reads the component's props
			for name := range r.propsOf(base(recv)) {
				r.bind(name, binding{ref: true})
			}
		}
	}
	r.params(x.Params.Params)
	if x.Body != nil {
		r.expr(x.Body, false)
	}
	r.block(&x.Block)
}

func (r *twoWay) specs(specs []ast.VarSpec) {
	for i := range specs {
		if specs[i].Default != nil {
			r.expr(specs[i].Default, false)
		}
		for _, h := range specs[i].Handlers {
			r.handler(h)
		}
	}
}

func (r *twoWay) handler(h ast.EventHandler) {
	r.push()
	r.params(h.Params.Params)
	r.block(&h.Body)
	r.pop()
}

func (r *twoWay) stmt(s ast.Stmt) {
	switch x := s.(type) {
	case *ast.ComponentDecl:
		r.component(x)
	case *ast.FuncDef:
		r.function(x)
	case *ast.StructDef:
		for _, f := range x.Funcs() {
			r.function(f)
		}
	case *ast.EnumDef:
		for _, f := range x.Funcs() {
			r.function(f)
		}
	case *ast.VarDecl:
		r.specs(x.Specs)
	case *ast.ConstDecl:
		r.specs(x.Specs)
	case *ast.ContextDecl:
		if x.Default != nil {
			r.expr(x.Default, false)
		}
	case *ast.VisualNode:
		r.args(x.Args)
		r.block(&x.Block)
	case *ast.CallStmt:
		r.expr(x.Call, false)
	case *ast.AssignStmt:
		r.expr(x.Target, false)
		r.expr(x.Value, false)
	case *ast.ToggleStmt:
		r.expr(x.Target, false)
	case *ast.IncDecStmt:
		r.expr(x.Target, false)
	case *ast.VarStmt:
		if x.Init != nil {
			r.expr(x.Init, false)
		}
		r.bind(x.Name, binding{})
	case *ast.ReturnStmt:
		if x.Value != nil {
			r.expr(x.Value, false)
		}
	case *ast.IfStmt:
		r.expr(x.Cond, false)
		r.block(&x.Body)
		r.block(&x.Else)
	case *ast.ForStmt:
		if x.Iter != nil {
			r.expr(x.Iter, false)
		}
		r.push()
		r.bind(x.Key, binding{})
		r.bind(x.Value, binding{})
		r.block(&x.Body)
		r.pop()
		r.block(&x.Else)
	case *ast.MatchStmt:
		r.match(&x.Match)
	}
}

func (r *twoWay) match(m *ast.Match) {
	if m.Subject != nil {
		r.expr(m.Subject, false)
	}
	r.push()
	if m.Bind != "" {
		r.bind(m.Bind, binding{})
	}
	for _, a := range m.Arms {
		for _, p := range a.Patterns {
			r.expr(p, false)
		}
		if a.Value != nil {
			r.expr(a.Value, false)
		}
		r.block(&a.Body)
	}
	r.pop()
}

func (r *twoWay) args(l ast.ArgList) {
	for _, a := range l.Args {
		switch x := a.(type) {
		case ast.EventHandler:
			r.handler(x)
		case ast.Arg:
			r.arg(x)
		}
	}
}

func (r *twoWay) arg(x ast.Arg) {
	if x.Value == nil {
		return
	}
	if x.Name == "" {
		if id, ok := x.Value.(*ast.IdentExpr); ok {
			at := posOffset(r.src, r.lines, id.Pos)
			if colon, marked := r.marks[at]; marked {
				r.seen[at] = true
				amp := "&"
				if r.lookup(id.Name).ref {
					amp = ""
				}
				r.edit(colon, colon+1, "")
				r.edit(at+len(id.Name), at+len(id.Name), "="+amp+id.Name)
				return
			}
		}
		r.expr(x.Value, false)
		return
	}
	at := posOffset(r.src, r.lines, x.NamePos)
	colon, marked := r.marks[at]
	if !marked {
		r.expr(x.Value, false)
		return
	}
	r.seen[at] = true
	r.edit(colon, colon+1, "")
	if u, ok := x.Value.(*ast.UnaryExpr); ok && u.Op == ast.UnaryDeref {
		star := posOffset(r.src, r.lines, u.Pos)
		r.edit(star, star+1, "")
		r.expr(u.Operand, true)
		return
	}
	if !r.isRef(x.Value) {
		start := posOffset(r.src, r.lines, leftmost(x.Value))
		r.edit(start, start, "&")
	}
	r.expr(x.Value, true)
}

// isRef reports whether e names a two-way prop, here or through a handle.
func (r *twoWay) isRef(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return r.lookup(x.Name).ref
	case *ast.SelectExpr:
		return r.propsOf(r.handle(x.Operand))[x.Field]
	}
	return false
}

// handle is the component e is an instance of, or empty.
func (r *twoWay) handle(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return r.lookup(x.Name).comp
	case *ast.IndexExpr:
		return r.handle(x.Operand)
	case *ast.SelectExpr:
		if r.handle(x.Operand) != "" || r.isHandlePath(x.Operand) {
			return r.decls.ids[x.Field]
		}
	}
	return ""
}

// isHandlePath reports whether e starts at a parameter: a test's instance of
// a component with no two-way prop of its own, `c.box.checked`.
func (r *twoWay) isHandlePath(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return !r.lookup(x.Name).ref
	case *ast.IndexExpr:
		return r.isHandlePath(x.Operand)
	case *ast.SelectExpr:
		return r.isHandlePath(x.Operand)
	}
	return false
}

func leftmost(e ast.Expr) ast.Pos {
	switch x := e.(type) {
	case *ast.SelectExpr:
		return leftmost(x.Operand)
	case *ast.IndexExpr:
		return leftmost(x.Operand)
	case *ast.CallExpr:
		return leftmost(x.Func)
	}
	return *e.ExprPos()
}

// expr rewrites the reads in e. through says the reference itself is what is
// wanted: a field is read off it, a string is written of it, or it is handed
// on.
func (r *twoWay) expr(e ast.Expr, through bool) {
	if e == nil || reflect.ValueOf(e).IsNil() {
		return
	}
	if !through && r.isRef(e) {
		at := posOffset(r.src, r.lines, leftmost(e))
		name := e
		for {
			s, ok := name.(*ast.SelectExpr)
			if !ok {
				break
			}
			name = s.Operand
		}
		if id, ok := name.(*ast.IdentExpr); ok && (at < 0 || !strings.HasPrefix(r.src[at:], id.Name)) {
			fmt.Fprintf(os.Stderr, "%s:%d: lost the position of %s\n", r.path, id.Pos.Line, id.Name)
			return
		}
		r.edit(at, at, "*")
	}
	switch x := e.(type) {
	case *ast.SelectExpr:
		r.expr(x.Operand, true)
	case *ast.IndexExpr:
		if r.isRef(x.Operand) {
			at := posOffset(r.src, r.lines, leftmost(x.Operand))
			end := at + len(spelling(x.Operand))
			r.edit(at, at, "(*")
			r.edit(end, end, ")")
			r.expr(x.Operand, true)
		} else {
			r.expr(x.Operand, false)
		}
		for _, i := range x.Indices {
			r.expr(i, false)
		}
	case *ast.CallExpr:
		if _, ok := x.Func.(*ast.IdentExpr); !ok {
			r.expr(x.Func, true)
		}
		r.args(x.Args)
	case *ast.BinaryExpr:
		r.expr(x.Left, false)
		r.expr(x.Right, false)
	case *ast.UnaryExpr:
		if x.Op == ast.UnaryAddr && r.isRef(x.Operand) {
			at := posOffset(r.src, r.lines, x.Pos)
			r.edit(at, at+1, "")
		}
		r.expr(x.Operand, x.Op == ast.UnaryAddr || x.Op == ast.UnaryDeref)
	case *ast.TernaryExpr:
		r.expr(x.Cond, false)
		r.expr(x.Then, false)
		r.expr(x.Else, false)
	case *ast.ParenExpr:
		r.expr(x.Inner, false)
	case *ast.ConstExpr:
		r.expr(x.Operand, false)
	case *ast.SpreadExpr:
		r.expr(x.Operand, false)
	case *ast.StructExpr:
		for _, f := range x.Fields {
			if f.IsShorthand() && r.isRef(f.Value) {
				at := posOffset(r.src, r.lines, f.NamePos) + len(f.Name)
				r.edit(at, at, "=*"+f.Name)
				continue
			}
			r.expr(f.Value, false)
		}
	case *ast.ListExpr:
		for _, el := range x.Elements {
			r.expr(el, false)
		}
	case *ast.MapLit:
		for _, en := range x.Entries {
			r.expr(en.Key, false)
			r.expr(en.Value, false)
		}
	case *ast.InterpolationExpr:
		for _, p := range x.Parts {
			r.expr(p, true)
		}
	case *ast.I18nInterpExpr:
		for _, p := range x.Parts {
			r.expr(p, true)
		}
	case *ast.I18nPlaceholderExpr:
		r.expr(x.Value, x.Type == "")
		for _, c := range x.Cases {
			for _, b := range c.Body {
				r.expr(b, true)
			}
		}
	case *ast.FormatExpr:
		r.expr(x.Value, true)
		r.args(x.Args)
	case *ast.LambdaExpr:
		r.push()
		r.params(x.Params.Params)
		if x.Body != nil {
			r.expr(x.Body, false)
		}
		r.block(&x.Block)
		r.pop()
	case *ast.MatchExpr:
		r.match(&x.Match)
	}
}

func spelling(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.IdentExpr:
		return x.Name
	case *ast.SelectExpr:
		return spelling(x.Operand) + "." + x.Field
	}
	return ""
}
