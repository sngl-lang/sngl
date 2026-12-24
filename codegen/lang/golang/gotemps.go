package golang

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ast/astutil"
)

// fnLocals is what a function's statements are settled against: the type each
// local is written with and how often it is declared, the names it uses, those
// read for more than being assigned themselves, and the locals it may change
// after declaring them.
type fnLocals struct {
	types               map[string]ast.Expr
	declared            map[string]int
	used, read, written map[string]bool
	importCmp           func() bool
}

func localsOf(fn *ast.FuncDecl, importCmp func() bool) *fnLocals {
	types, declared := localTypes(fn)
	l := &fnLocals{types: types, declared: declared, used: map[string]bool{}, read: map[string]bool{}, written: map[string]bool{}, importCmp: importCmp}
	unread := map[ast.Expr]bool{}
	write := func(e ast.Expr) {
		if id := rootOf(e); id != nil {
			l.written[id.Name] = true
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Ident:
			l.used[n.Name] = true
			if !unread[n] {
				l.read[n.Name] = true
			}
		case *ast.AssignStmt:
			for _, e := range n.Lhs {
				unread[e] = true
			}
			if selfAssigned(n) != "" {
				unread[n.Rhs[0]] = true
			}
			if n.Tok != token.DEFINE {
				for _, e := range n.Lhs {
					write(e)
				}
			}
		case *ast.IncDecStmt:
			write(n.X)
		case *ast.RangeStmt:
			write(n.Key)
			write(n.Value)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				write(n.X)
			}
		case *ast.CallExpr:
			if m, ok := n.Fun.(*ast.SelectorExpr); ok {
				write(m.X)
			}
		}
		return true
	})
	return l
}

// rootOf is the local e is or reads a part of.
func rootOf(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		case *ast.StarExpr:
			e = x.X
		default:
			return nil
		}
	}
}

// isFixed reports whether e reads the same wherever in the function it stands:
// a constant, or a part of a value the function holds and never changes.
func (l *fnLocals) isFixed(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit:
		return true
	case *ast.Ident:
		return l.types[e.Name] != nil && l.declared[e.Name] == 1 && !l.written[e.Name]
	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok || !l.isFixed(x) {
			return false
		}
		_, ptr := l.types[x.Name].(*ast.StarExpr)
		return !ptr
	}
	return false
}

// localTypes is the type each name fn declares is written with, for those every
// declaration of the name in fn writes alike, and how many there are.
func localTypes(fn *ast.FuncDecl) (types map[string]ast.Expr, declared map[string]int) {
	types, declared = map[string]ast.Expr{}, map[string]int{}
	declare := func(name string, typ ast.Expr) {
		if have, seen := types[name]; seen && (have == nil || typ == nil || !sameType(have, typ)) {
			typ = nil
		}
		types[name] = typ
		declared[name]++
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field:
			for _, id := range n.Names {
				declare(id.Name, n.Type)
			}
		case *ast.ValueSpec:
			for _, id := range n.Names {
				declare(id.Name, n.Type)
			}
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, e := range n.Lhs {
					if id, ok := e.(*ast.Ident); ok {
						declare(id.Name, nil)
					}
				}
			}
		case *ast.RangeStmt:
			for _, e := range []ast.Expr{n.Key, n.Value} {
				if id, ok := e.(*ast.Ident); ok && n.Tok == token.DEFINE {
					declare(id.Name, nil)
				}
			}
		}
		return true
	})
	return types, declared
}

// settleChosen writes the value an if chooses where it goes, in place of a
// local that carries it there:
//
//	var t int
//	if a { t = b } else { t = c }
//	return t
//
// results is what the function whose body stmts is returns, nil for any other
// block's.
func settleChosen(file *token.File, block *ast.BlockStmt, results *ast.FieldList, fn *fnLocals) {
	for i := 0; i < len(block.List); i++ {
		name, typ, ok := zeroVar(block.List[i])
		if !ok || i+1 >= len(block.List) {
			continue
		}
		choice := block.List[i+1]
		if _, ok := choice.(*ast.AssignStmt); ok {
			settleFirst(file, block, i, name, typ)
			continue
		}
		var tails []tail
		if !chosen(choice, name.Name, &tails) || mentions(choice, name.Name) != len(tails) {
			continue
		}
		if first := fn.firstSet(choice, typ); first != nil {
			if fn.settleFirstSet(file, block, i, name.Name, first) {
				i--
			}
			continue
		}
		if i+2 < len(block.List) && !slices.ContainsFunc(block.List[i+3:], func(s ast.Stmt) bool { return mentions(s, name.Name) > 0 }) {
			use := block.List[i+2]
			switch to := carried(use, name.Name); {
			case to == nil:
			case to.define != nil && mentions(choice, to.define.Name) == 0:
				name.Name = to.define.Name
				for _, t := range tails {
					t.assign.Lhs[0].(*ast.Ident).Name = to.define.Name
				}
				dropStmt(file, block, i+2)
			case to.assign != nil && keepsType(tails, typ, fn.types[exprName(to.assign)]):
				for _, t := range tails {
					t.assign.Lhs[0] = at(to.assign, t.assign.Pos())
				}
				fn.dropSelfArms(file, choice)
				dropStmt(file, block, i+2)
				dropStmt(file, block, i)
				i--
				continue
			case to.returns && results != nil && len(results.List) == 1 && keepsType(tails, typ, results.List[0].Type):
				for _, t := range tails {
					(*t.block)[len(*t.block)-1] = &ast.ReturnStmt{Return: t.assign.Pos(), Results: t.assign.Rhs}
				}
				dropStmt(file, block, i+2)
				dropStmt(file, block, i)
				unnestElse(file, block, i)
				i--
				continue
			}
		}
		dropZeroArm(file, choice, typ)
		fn.nameByField(block.List[i:], name.Name)
	}
}

// nameByField calls a temp the lowering made after the field that is all it is
// for, where the function has no other use of the word.
func (l *fnLocals) nameByField(stmts []ast.Stmt, name string) {
	if !strings.HasPrefix(name, chosenTemp) {
		return
	}
	field, reads := "", 0
	for _, s := range stmts[2:] {
		reads += mentions(s, name)
		ast.Inspect(s, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok && isNamed(kv.Value, name) {
				if key, ok := kv.Key.(*ast.Ident); ok {
					field = strings.ToLower(key.Name[:1]) + key.Name[1:]
				}
			}
			return true
		})
	}
	if field == "" || reads != 1 || l.used[field] || token.IsKeyword(field) || types.Universe.Lookup(field) != nil {
		return
	}
	l.used[field] = true
	for _, s := range stmts {
		rename(s, name, &ast.Ident{Name: field})
	}
}

// chosenTemp begins the name of a local the lowering holds a ternary's value
// in (internal/lower/ternary.go).
const chosenTemp = "__lt"

func rename(n ast.Node, name string, to *ast.Ident) {
	ast.Inspect(n, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			id.Name = to.Name
		}
		return true
	})
}

// firstSet is the cmp.Or that s, which gives a local of type typ one of
// several values, amounts to: each of them where it is set, or the next.
func (l *fnLocals) firstSet(s ast.Stmt, typ ast.Expr) *ast.CallExpr {
	if !isOrdered(typ) {
		return nil
	}
	var args []ast.Expr
	for {
		c, ok := s.(*ast.IfStmt)
		if !ok || c.Init != nil {
			return nil
		}
		test, ok := c.Cond.(*ast.BinaryExpr)
		then := onlyValue(c.Body)
		if !ok || then == nil || !isZero(test.Y, typ) || exprName(test.X) == "" {
			return nil
		}
		if test.Op == token.EQL {
			e, ok := c.Else.(*ast.BlockStmt)
			if !ok || onlyValue(e) == nil || exprName(onlyValue(e)) != exprName(test.X) || !isPlain(then) {
				return nil
			}
			args = append(args, test.X, then)
			break
		}
		if test.Op != token.NEQ || exprName(then) != exprName(test.X) {
			return nil
		}
		args = append(args, test.X)
		if e, ok := c.Else.(*ast.IfStmt); ok {
			s = e
			continue
		}
		last := onlyValue(c.Else.(*ast.BlockStmt))
		if or, ok := last.(*ast.CallExpr); ok && exprName(or.Fun) == "cmp.Or" && !slices.ContainsFunc(or.Args, func(e ast.Expr) bool { return !isPlain(e) }) {
			args = append(args, or.Args...)
			break
		}
		if last == nil || !isPlain(last) {
			return nil
		}
		args = append(args, last)
		break
	}
	if isZero(args[len(args)-1], typ) || !l.importCmp() {
		return nil
	}
	pos := s.Pos()
	for i, e := range args {
		args[i] = at(e, pos)
	}
	return &ast.CallExpr{Fun: &ast.SelectorExpr{X: &ast.Ident{NamePos: pos, Name: "cmp"}, Sel: &ast.Ident{NamePos: pos, Name: "Or"}}, Lparen: pos, Args: args, Rparen: pos}
}

// isOrdered reports whether typ is a pointer, a string or a number, which
// cmp.Or takes.
func isOrdered(typ ast.Expr) bool {
	switch t := typ.(type) {
	case *ast.StarExpr:
		return true
	case *ast.Ident:
		basic, ok := types.Universe.Lookup(t.Name).(*types.TypeName)
		if !ok {
			return false
		}
		b, ok := basic.Type().(*types.Basic)
		return ok && b.Info()&types.IsOrdered != 0
	}
	return false
}

// isPlain reports whether evaluating e does nothing and cannot fail.
func isPlain(e ast.Expr) bool {
	_, lit := e.(*ast.BasicLit)
	return lit || exprName(e) != ""
}

func isPath(e ast.Expr) bool {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		return isPath(sel.X)
	}
	_, ok := e.(*ast.Ident)
	return ok
}

func onlyValue(b *ast.BlockStmt) ast.Expr {
	if len(b.List) != 1 {
		return nil
	}
	a, ok := b.List[0].(*ast.AssignStmt)
	if !ok {
		return nil
	}
	return a.Rhs[0]
}

// settleFirstSet writes first in the place of the local name that the
// statements at i and after it give the same value, and reports whether
// nothing is left of them.
func (l *fnLocals) settleFirstSet(file *token.File, block *ast.BlockStmt, i int, name string, first *ast.CallExpr) bool {
	reads := 0
	for _, s := range block.List[i+2:] {
		reads += mentions(s, name)
	}
	next := readsFirst(block.List[i+2:], name)
	fixed := strings.HasPrefix(name, chosenTemp) && !slices.ContainsFunc(first.Args, func(e ast.Expr) bool { return !l.isFixed(e) })
	if reads != 1 || !next && !fixed {
		joinLines(file, first.Pos(), block.List[i+1].End())
		block.List[i+1] = &ast.AssignStmt{
			Lhs: []ast.Expr{&ast.Ident{NamePos: first.Pos(), Name: name}}, TokPos: first.Pos(), Tok: token.DEFINE, Rhs: []ast.Expr{first},
		}
		dropStmt(file, block, i)
		return false
	}
	for _, s := range block.List[i+2:] {
		astutil.Apply(s, func(c *astutil.Cursor) bool {
			if id, ok := c.Node().(*ast.Ident); ok && id.Name == name && c.Name() != "Sel" {
				c.Replace(atPos(first, id.NamePos))
				return false
			}
			return true
		}, nil)
	}
	dropStmt(file, block, i+1)
	dropStmt(file, block, i)
	return true
}

// readsFirst reports whether stmts evaluate name before anything that could
// change what it was chosen from.
func readsFirst(stmts []ast.Stmt, name string) bool {
	for _, s := range stmts {
		if _, _, ok := zeroVar(s); ok {
			continue
		}
		if carried(s, name) != nil {
			return true
		}
		e, ok := s.(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := e.X.(*ast.CallExpr)
		return ok && mentions(call, name) > 0 && isPath(call.Fun) && !slices.ContainsFunc(call.Args, func(e ast.Expr) bool { return !isPlain(e) })
	}
	return false
}

func atPos(call *ast.CallExpr, pos token.Pos) *ast.CallExpr {
	args := make([]ast.Expr, len(call.Args))
	for i, e := range call.Args {
		args[i] = at(e, pos)
	}
	return &ast.CallExpr{Fun: at(call.Fun, pos), Lparen: pos, Args: args, Rparen: pos}
}

func zeroVar(s ast.Stmt) (*ast.Ident, ast.Expr, bool) {
	d, ok := s.(*ast.DeclStmt)
	if !ok {
		return nil, nil, false
	}
	g, ok := d.Decl.(*ast.GenDecl)
	if !ok || g.Tok != token.VAR || len(g.Specs) != 1 {
		return nil, nil, false
	}
	v := g.Specs[0].(*ast.ValueSpec)
	if len(v.Names) != 1 || len(v.Values) != 0 {
		return nil, nil, false
	}
	return v.Names[0], v.Type, true
}

// tail is the assignment a branch ends in, last of block.
type tail struct {
	block  *[]ast.Stmt
	assign *ast.AssignStmt
}

// chosen collects the assignment to name each branch of s ends in, and
// reports whether every branch has one.
func chosen(s ast.Stmt, name string, tails *[]tail) bool {
	arm := func(b *[]ast.Stmt) bool {
		if len(*b) == 0 {
			return false
		}
		last, ok := (*b)[len(*b)-1].(*ast.AssignStmt)
		if !ok {
			return chosen((*b)[len(*b)-1], name, tails)
		}
		if last.Tok != token.ASSIGN || len(last.Lhs) != 1 || len(last.Rhs) != 1 || !isNamed(last.Lhs[0], name) {
			return false
		}
		*tails = append(*tails, tail{b, last})
		return true
	}
	switch s := s.(type) {
	case *ast.IfStmt:
		return s.Else != nil && arm(&s.Body.List) && chosen(s.Else, name, tails)
	case *ast.BlockStmt:
		return arm(&s.List)
	case *ast.SwitchStmt:
		hasDefault := false
		for _, c := range s.Body.List {
			c := c.(*ast.CaseClause)
			hasDefault = hasDefault || c.List == nil
			if !arm(&c.Body) {
				return false
			}
		}
		return hasDefault
	}
	return false
}

// mentions counts the identifiers in n spelled name that may be the local's.
func mentions(n ast.Node, name string) int {
	count := 0
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			count += mentions(n.X, name)
			return false
		case *ast.Ident:
			if n.Name == name {
				count++
			}
		}
		return true
	})
	return count
}

// carrier is where a statement that does nothing else puts a local's value.
type carrier struct {
	define  *ast.Ident
	assign  ast.Expr
	returns bool
}

func carried(s ast.Stmt, name string) *carrier {
	switch s := s.(type) {
	case *ast.ReturnStmt:
		if len(s.Results) == 1 && isNamed(s.Results[0], name) {
			return &carrier{returns: true}
		}
	case *ast.AssignStmt:
		if len(s.Lhs) != 1 || len(s.Rhs) != 1 || !isNamed(s.Rhs[0], name) || isNamed(s.Lhs[0], "_") {
			return nil
		}
		if s.Tok == token.DEFINE {
			return &carrier{define: s.Lhs[0].(*ast.Ident)}
		}
		if s.Tok == token.ASSIGN && exprName(s.Lhs[0]) != "" {
			return &carrier{assign: s.Lhs[0]}
		}
	}
	return nil
}

// exprName is e as written, where e is a local or a field of one.
func exprName(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		if x, ok := e.X.(*ast.Ident); ok {
			return x.Name + "." + e.Sel.Name
		}
	}
	return ""
}

func at(e ast.Expr, pos token.Pos) ast.Expr {
	switch e := e.(type) {
	case *ast.BasicLit:
		return &ast.BasicLit{ValuePos: pos, Kind: e.Kind, Value: e.Value}
	case *ast.Ident:
		return &ast.Ident{NamePos: pos, Name: e.Name}
	case *ast.SelectorExpr:
		return &ast.SelectorExpr{X: at(e.X, pos), Sel: &ast.Ident{NamePos: pos, Name: e.Sel.Name}}
	}
	return e
}

// keepsType reports whether the values tails assign to a local of type typ
// reach a place of type to the same without it. An unknown to may be an
// interface, which would hold an untyped constant as its default type and a
// nil as no type at all.
func keepsType(tails []tail, typ, to ast.Expr) bool {
	if to != nil && sameType(typ, to) {
		return true
	}
	return !slices.ContainsFunc(tails, func(t tail) bool { return !hasOwnType(t.assign.Rhs[0], typ) })
}

func hasOwnType(e, typ ast.Expr) bool {
	switch e := e.(type) {
	case *ast.CompositeLit:
		return true
	case *ast.UnaryExpr:
		return e.Op == token.AND
	}
	basic, ok := typ.(*ast.Ident)
	if !ok {
		return false
	}
	switch basic.Name {
	case "string", "bool":
		return true
	case "int":
		return !holdsOtherNumber(e)
	}
	return false
}

func holdsOtherNumber(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		found = found || ok && (lit.Kind == token.FLOAT || lit.Kind == token.CHAR || lit.Kind == token.IMAG)
		return !found
	})
	return found
}

// settleFirst joins a local's declaration to the assignment after it, where
// the assigned value's own type is the declared one.
func settleFirst(file *token.File, block *ast.BlockStmt, i int, name *ast.Ident, typ ast.Expr) {
	assign, ok := block.List[i+1].(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || !isNamed(assign.Lhs[0], name.Name) {
		return
	}
	if mentions(assign.Rhs[0], name.Name) > 0 || !hasOwnType(assign.Rhs[0], typ) {
		return
	}
	switch v := assign.Rhs[0].(type) {
	case *ast.CompositeLit:
		if v.Type == nil || !sameType(v.Type, typ) {
			return
		}
	case *ast.UnaryExpr:
		if v.Op != token.AND {
			break
		}
		ptr, ok := typ.(*ast.StarExpr)
		lit, isLit := v.X.(*ast.CompositeLit)
		if !ok || !isLit || lit.Type == nil || !sameType(lit.Type, ptr.X) {
			return
		}
	}
	assign.Tok = token.DEFINE
	dropStmt(file, block, i)
}

// dropStmt takes the statement at i out of block, and the line it was on.
func dropStmt(file *token.File, block *ast.BlockStmt, i int) {
	from := block.Lbrace
	if i > 0 {
		from = block.List[i-1].End()
	}
	joinLines(file, from, block.List[i].End())
	block.List = slices.Delete(block.List, i, i+1)
}

// unnestElse puts what follows each branch of the if at i that returns after
// the if, not in its else.
func unnestElse(file *token.File, block *ast.BlockStmt, i int) {
	for {
		s, ok := block.List[i].(*ast.IfStmt)
		if !ok || s.Else == nil || !returns(s.Body) {
			return
		}
		switch e := s.Else.(type) {
		case *ast.IfStmt:
			s.Else = nil
			block.List = slices.Insert(block.List, i+1, ast.Stmt(e))
			i++
		case *ast.BlockStmt:
			if slices.ContainsFunc(e.List, declaresLocal) {
				return
			}
			s.Else = nil
			joinLines(file, e.List[len(e.List)-1].End(), e.Rbrace)
			block.List = slices.Insert(block.List, i+1, e.List...)
			return
		}
	}
}

func returns(b *ast.BlockStmt) bool {
	if len(b.List) == 0 {
		return false
	}
	switch last := b.List[len(b.List)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.IfStmt:
		e, ok := last.Else.(*ast.BlockStmt)
		return ok && returns(last.Body) && returns(e)
	}
	return false
}

func declaresLocal(s ast.Stmt) bool {
	if a, ok := s.(*ast.AssignStmt); ok {
		return a.Tok == token.DEFINE
	}
	_, ok := s.(*ast.DeclStmt)
	return ok
}

// dropZeroArm drops the branch of s that only gives a local of type typ the
// zero value it was declared with.
func dropZeroArm(file *token.File, s ast.Stmt, typ ast.Expr) {
	if c, ok := s.(*ast.SwitchStmt); ok {
		last := len(c.Body.List) - 1
		if d := c.Body.List[last].(*ast.CaseClause); d.List == nil && zeroes(d.Body, typ) && last > 0 {
			joinLines(file, c.Body.List[last-1].End(), d.End())
			c.Body.List = c.Body.List[:last]
		}
		return
	}
	c, ok := s.(*ast.IfStmt)
	if !ok {
		return
	}
	e, ok := c.Else.(*ast.BlockStmt)
	switch {
	case !ok:
		dropZeroArm(file, c.Else, typ)
	case zeroes(e.List, typ):
		joinLines(file, c.Body.Rbrace, e.Rbrace)
		c.Else = nil
	case zeroes(c.Body.List, typ):
		if not := negated(c.Cond); not != nil {
			joinLines(file, c.Body.Lbrace, e.Lbrace)
			c.Cond, c.Body, c.Else = not, e, nil
		}
	}
}

func zeroes(stmts []ast.Stmt, typ ast.Expr) bool {
	if len(stmts) != 1 {
		return false
	}
	a, ok := stmts[0].(*ast.AssignStmt)
	return ok && a.Tok == token.ASSIGN && len(a.Rhs) == 1 && isZero(a.Rhs[0], typ)
}

func isZero(e, typ ast.Expr) bool {
	if _, ok := typ.(*ast.InterfaceType); ok || isNamed(typ, "any") {
		return false
	}
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name == "nil" || v.Name == "false"
	case *ast.BasicLit:
		return v.Value == `""` || v.Value == "0" || v.Value == "0.0"
	case *ast.CompositeLit:
		return len(v.Elts) == 0 && v.Type != nil && sameType(v.Type, typ) && isStruct(typ)
	}
	return false
}

// isStruct reports whether typ is known here to be a struct, whose literal of
// no elements is its zero value where a slice's or a map's is not.
func isStruct(typ ast.Expr) bool {
	sel, ok := typ.(*ast.SelectorExpr)
	return ok && exprName(sel) == "color.NRGBA"
}

// selfAssigned is the local s gives the value it has, or "".
func selfAssigned(s ast.Stmt) string {
	a, ok := s.(*ast.AssignStmt)
	if !ok || a.Tok != token.ASSIGN || len(a.Lhs) != 1 || len(a.Rhs) != 1 {
		return ""
	}
	to, ok := a.Lhs[0].(*ast.Ident)
	if !ok || !isNamed(a.Rhs[0], to.Name) {
		return ""
	}
	return to.Name
}

func (l *fnLocals) dropSelfArms(file *token.File, s ast.Stmt) {
	if c, ok := s.(*ast.IfStmt); ok {
		l.dropSelfArms(file, c.Else)
		l.dropSelfArm(file, c)
	}
}

// dropSelfArm drops the arm of an if that leaves a local as it is.
func (l *fnLocals) dropSelfArm(file *token.File, s *ast.IfStmt) {
	leaves := func(b *ast.BlockStmt) bool {
		return len(b.List) == 1 && l != nil && l.read[selfAssigned(b.List[0])]
	}
	e, ok := s.Else.(*ast.BlockStmt)
	switch {
	case !ok:
	case leaves(e):
		joinLines(file, s.Body.Rbrace, e.Rbrace)
		s.Else = nil
	case leaves(s.Body):
		not := negated(s.Cond)
		if not == nil {
			not = &ast.UnaryExpr{OpPos: s.Cond.Pos(), Op: token.NOT, X: &ast.ParenExpr{Lparen: s.Cond.Pos(), X: s.Cond, Rparen: s.Cond.End()}}
		}
		joinLines(file, s.Body.Lbrace, e.Lbrace)
		s.Cond, s.Body, s.Else = not, e, nil
	}
}

func negated(e ast.Expr) ast.Expr {
	switch e := e.(type) {
	case *ast.BinaryExpr:
		switch e.Op {
		case token.EQL:
			e.Op = token.NEQ
			return e
		case token.NEQ:
			e.Op = token.EQL
			return e
		}
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			if p, ok := e.X.(*ast.ParenExpr); ok {
				return p.X
			}
			return e.X
		}
	case *ast.Ident, *ast.CallExpr, *ast.SelectorExpr, *ast.IndexExpr:
		return &ast.UnaryExpr{OpPos: e.Pos(), Op: token.NOT, X: e}
	}
	return nil
}

// settleHasKey asks an if's map lookup in its header, in place of a function
// literal called for the answer. Only the operand evaluated first may move.
func settleHasKey(s *ast.IfStmt) {
	if s.Init != nil {
		return
	}
	slot := &s.Cond
	for {
		if b, ok := (*slot).(*ast.BinaryExpr); ok && (b.Op == token.LAND || b.Op == token.LOR) {
			slot = &b.X
			continue
		}
		if u, ok := (*slot).(*ast.UnaryExpr); ok && u.Op == token.NOT {
			slot = &u.X
			continue
		}
		if p, ok := (*slot).(*ast.ParenExpr); ok {
			slot = &p.X
			continue
		}
		break
	}
	call, ok := (*slot).(*ast.CallExpr)
	if !ok || len(call.Args) != 0 {
		return
	}
	fn, ok := call.Fun.(*ast.FuncLit)
	if !ok || len(fn.Body.List) != 2 {
		return
	}
	lookup, ok := fn.Body.List[0].(*ast.AssignStmt)
	if !ok || len(lookup.Lhs) != 2 || !isNamed(lookup.Lhs[0], "_") || !isNamed(lookup.Lhs[1], hasKeyVar) {
		return
	}
	if ret, ok := fn.Body.List[1].(*ast.ReturnStmt); !ok || len(ret.Results) != 1 || !isNamed(ret.Results[0], hasKeyVar) {
		return
	}
	if holdsCompositeLit(lookup.Rhs[0]) {
		return
	}
	has := hasKeyVar
	if mentions(s, "ok") == 0 {
		has = "ok"
	}
	pos := call.Pos()
	s.Init = &ast.AssignStmt{
		Lhs:    []ast.Expr{&ast.Ident{NamePos: pos, Name: "_"}, &ast.Ident{NamePos: pos, Name: has}},
		TokPos: pos, Tok: token.DEFINE, Rhs: lookup.Rhs,
	}
	*slot = &ast.Ident{NamePos: call.End(), Name: has}
}

const hasKeyVar = "__ok"

// settlePerItem writes the function literal a mapping or filtering loop calls on
// each element (list.map and list.filter in intrinsics.go) as the loop's own
// body, the element named as the literal's parameter is.
func settlePerItem(file *token.File, loop *ast.RangeStmt) {
	item, ok := loop.Value.(*ast.Ident)
	if !ok || item.Name != "__item" || len(loop.Body.List) != 1 {
		return
	}
	switch s := loop.Body.List[0].(type) {
	case *ast.AssignStmt:
		fn, param := calledOnItem(s.Rhs[0])
		if fn == nil || !assignReturns(fn.Body, s.Lhs[0]) {
			return
		}
		body := fn.Body.List
		joinLines(file, loop.Body.Lbrace, body[0].Pos())
		joinLines(file, body[len(body)-1].End(), loop.Body.Rbrace)
		loop.Body.List = body
		item.Name = param
	case *ast.IfStmt:
		fn, param := calledOnItem(s.Cond)
		if fn == nil {
			return
		}
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return
		}
		joinLines(file, loop.Body.Lbrace, ret.Results[0].Pos())
		joinLines(file, ret.Results[0].End(), s.Body.Lbrace)
		s.Cond = ret.Results[0]
		rename(s.Body, item.Name, &ast.Ident{Name: param})
		item.Name = param
	}
	if mentions(loop.Body, item.Name) == 0 {
		loop.Value = nil
	}
}

// calledOnItem is the function literal e calls on a loop's element, and the
// name it gives it.
func calledOnItem(e ast.Expr) (*ast.FuncLit, string) {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 || !isNamed(call.Args[0], "__item") {
		return nil, ""
	}
	fn, ok := call.Fun.(*ast.FuncLit)
	if !ok || len(fn.Body.List) == 0 || len(fn.Type.Params.List) != 1 || len(fn.Type.Params.List[0].Names) != 1 {
		return nil, ""
	}
	return fn, fn.Type.Params.List[0].Names[0].Name
}

// assignReturns makes each return in block an assignment to to, going on to the
// next element where more follows, and reports false, leaving block as it was,
// where one is inside a loop of its own.
func assignReturns(block *ast.BlockStmt, to ast.Expr) bool {
	nested := false
	ast.Inspect(block, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt:
			nested = nested || returnsIn(n.Body)
		case *ast.RangeStmt:
			nested = nested || returnsIn(n.Body)
		}
		return true
	})
	if nested {
		return false
	}
	var settle func(list []ast.Stmt, last bool) []ast.Stmt
	settle = func(list []ast.Stmt, last bool) []ast.Stmt {
		var out []ast.Stmt
		for i, s := range list {
			ends := last && i == len(list)-1
			switch s := s.(type) {
			case *ast.ReturnStmt:
				out = append(out, &ast.AssignStmt{Lhs: []ast.Expr{&ast.IndexExpr{
					X:     at(to.(*ast.IndexExpr).X, s.Pos()),
					Index: at(to.(*ast.IndexExpr).Index, s.Pos()),
				}}, TokPos: s.Pos(), Tok: token.ASSIGN, Rhs: s.Results})
				if !ends {
					out = append(out, &ast.BranchStmt{TokPos: s.End(), Tok: token.CONTINUE})
				}
				continue
			case *ast.IfStmt:
				for branch := s; branch != nil; {
					branch.Body.List = settle(branch.Body.List, ends)
					next, _ := branch.Else.(*ast.IfStmt)
					if tail, ok := branch.Else.(*ast.BlockStmt); ok {
						tail.List = settle(tail.List, ends)
					}
					branch = next
				}
			case *ast.BlockStmt:
				s.List = settle(s.List, ends)
			case *ast.SwitchStmt:
				for _, c := range s.Body.List {
					c.(*ast.CaseClause).Body = settle(c.(*ast.CaseClause).Body, ends)
				}
			case *ast.TypeSwitchStmt:
				for _, c := range s.Body.List {
					c.(*ast.CaseClause).Body = settle(c.(*ast.CaseClause).Body, ends)
				}
			}
			out = append(out, s)
		}
		return out
	}
	block.List = settle(block.List, true)
	return true
}

func returnsIn(block *ast.BlockStmt) bool {
	found := false
	ast.Inspect(block, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			found = true
		}
		return !found
	})
	return found
}
