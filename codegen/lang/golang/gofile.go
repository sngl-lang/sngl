package golang

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"slices"

	"golang.org/x/tools/go/ast/astutil"
)

// formatFile is src as gofmt writes it, less what an expression rendered on
// its own had to say and its surroundings make redundant: parentheses, the
// element type of a composite literal, a block holding only an else's if, a
// blank assignment of a local the rest of the block reads.
func formatFile(src []byte) ([]byte, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	needsCmp := false
	simplify(fset.File(f.FileStart), f, func() bool {
		needsCmp = needsCmp || !namesCmp(f)
		return needsCmp
	})
	if needsCmp {
		astutil.AddImport(fset, f, "cmp")
	}
	ast.SortImports(fset, f)
	var out bytes.Buffer
	cfg := printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 8}
	if err := cfg.Fprint(&out, fset, f); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// namesCmp reports whether f gives the word cmp a meaning of its own.
func namesCmp(f *ast.File) bool {
	if slices.ContainsFunc(f.Imports, func(i *ast.ImportSpec) bool { return i.Path.Value == `"cmp"` && i.Name == nil }) {
		return false
	}
	return mentions(f, "cmp") > 0
}

func simplify(file *token.File, f *ast.File, importCmp func() bool) {
	var headers []ast.Node
	var locals *fnLocals
	pre := func(c *astutil.Cursor) bool {
		if fn, ok := c.Node().(*ast.FuncDecl); ok {
			locals = localsOf(fn, importCmp)
		}
		if opensHeader(c) {
			headers = append(headers, c.Node())
		} else if _, ok := c.Node().(*ast.BlockStmt); ok {
			headers = append(headers, nil)
		}
		return true
	}
	post := func(c *astutil.Cursor) bool {
		switch n := c.Node().(type) {
		case *ast.ParenExpr:
			inHeader := len(headers) > 0 && headers[len(headers)-1] != nil
			if redundantParens(c, n.X) && !(inHeader && holdsCompositeLit(n.X)) {
				c.Replace(n.X)
			}
		case *ast.CompositeLit:
			elideElementTypes(n)
		case *ast.CallExpr:
			if e := settleCalled(n); e != nil {
				c.Replace(e)
			}
		case *ast.BlockStmt:
			n.List = dropSilencers(file, c.Parent(), n)
			settleChosen(file, n, resultsOf(c.Parent()), locals)
		case *ast.IfStmt:
			settleHasKey(n)
			locals.dropSelfArm(file, n)
			if block, ok := n.Else.(*ast.BlockStmt); ok && len(block.List) == 1 {
				if chained, ok := block.List[0].(*ast.IfStmt); ok {
					joinLines(file, chained.End()-1, block.Rbrace)
					n.Else = chained
				}
			}
		}
		if _, ok := c.Node().(*ast.BlockStmt); ok || opensHeader(c) {
			headers = headers[:len(headers)-1]
		}
		return true
	}
	astutil.Apply(f, pre, post)
}

// joinLines makes one line of those between from and to, which the printer would
// otherwise keep apart when nothing is left between them.
func joinLines(file *token.File, from, to token.Pos) {
	for line := file.Line(from); line < file.Line(to); {
		file.MergeLine(line)
	}
}

// opensHeader reports whether the node is what an if, for or switch says ahead
// of its block, where a composite literal's brace would be read as the block's.
func opensHeader(c *astutil.Cursor) bool {
	if c.Node() == nil {
		return false
	}
	switch c.Parent().(type) {
	case *ast.IfStmt:
		return c.Name() == "Init" || c.Name() == "Cond"
	case *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt:
		return c.Name() != "Body"
	}
	return false
}

// dropSilencers is block's statements less each `_ = x` of an x that Go would
// not call unused: a parameter, or a local the rest of the block reads. A
// loop's variable nothing reads is left unnamed instead.
func dropSilencers(file *token.File, owner ast.Node, block *ast.BlockStmt) []ast.Stmt {
	var kept []ast.Stmt
	end := block.Lbrace
	for _, s := range block.List {
		if name, ok := silenced(s); ok && (isParam(owner, name) || readInScope(owner, block.List, name) || unnamed(owner, block.List, name)) {
			joinLines(file, end, s.End())
			continue
		}
		kept = append(kept, s)
		end = s.End()
	}
	return kept
}

// readInScope reports whether name is a local of the block of stmts -- one of
// its own, or the loop's whose body it is -- that they read.
func readInScope(owner ast.Node, stmts []ast.Stmt, name string) bool {
	if loopVar(owner, name) != nil {
		return reads(stmts, name)
	}
	i := slices.IndexFunc(stmts, func(s ast.Stmt) bool { return bindsHere(s, name) })
	return i >= 0 && reads(stmts[i+1:], name)
}

// unnamed blanks owner's variable name, where owner is a loop nothing in whose
// body names it otherwise.
func unnamed(owner ast.Node, stmts []ast.Stmt, name string) bool {
	id := loopVar(owner, name)
	if id == nil {
		return false
	}
	for _, s := range stmts {
		if other, ok := silenced(s); ok && other == name {
			continue
		}
		named := false
		ast.Inspect(s, func(n ast.Node) bool {
			x, ok := n.(*ast.Ident)
			named = named || ok && x.Name == name
			return !named
		})
		if named {
			return false
		}
	}
	loop := owner.(*ast.RangeStmt)
	switch {
	case loop.Value == nil:
		loop.Key, loop.Tok = nil, token.ILLEGAL
	case loop.Value == ast.Expr(id):
		loop.Value = nil
		if isNamed(loop.Key, "_") {
			loop.Key, loop.Tok = nil, token.ILLEGAL
		}
	default:
		id.Name = "_"
	}
	return true
}

func loopVar(owner ast.Node, name string) *ast.Ident {
	loop, ok := owner.(*ast.RangeStmt)
	if !ok || loop.Tok != token.DEFINE {
		return nil
	}
	for _, e := range []ast.Expr{loop.Key, loop.Value} {
		if isNamed(e, name) {
			return e.(*ast.Ident)
		}
	}
	return nil
}

func silenced(s ast.Stmt) (string, bool) {
	assign, ok := s.(*ast.AssignStmt)
	if !ok || assign.Tok != token.ASSIGN || len(assign.Lhs) != 1 || len(assign.Rhs) != 1 || !isNamed(assign.Lhs[0], "_") {
		return "", false
	}
	id, ok := assign.Rhs[0].(*ast.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}

func isNamed(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

func funcType(owner ast.Node) *ast.FuncType {
	switch fn := owner.(type) {
	case *ast.FuncDecl:
		return fn.Type
	case *ast.FuncLit:
		return fn.Type
	}
	return nil
}

func resultsOf(owner ast.Node) *ast.FieldList {
	if typ := funcType(owner); typ != nil {
		return typ.Results
	}
	return nil
}

func isParam(owner ast.Node, name string) bool {
	typ := funcType(owner)
	return typ != nil && slices.ContainsFunc(typ.Params.List, func(f *ast.Field) bool {
		return slices.ContainsFunc(f.Names, func(id *ast.Ident) bool { return id.Name == name })
	})
}

func bindsHere(s ast.Stmt, name string) bool {
	switch s := s.(type) {
	case *ast.AssignStmt:
		return s.Tok == token.DEFINE && slices.ContainsFunc(s.Lhs, func(e ast.Expr) bool { return isNamed(e, name) })
	case *ast.DeclStmt:
		decl, ok := s.Decl.(*ast.GenDecl)
		return ok && slices.ContainsFunc(decl.Specs, func(spec ast.Spec) bool {
			v, ok := spec.(*ast.ValueSpec)
			return ok && slices.ContainsFunc(v.Names, func(id *ast.Ident) bool { return id.Name == name })
		})
	}
	return false
}

// reads reports whether stmts read the local name. It answers no where one of
// them declares the name again, since which of the two is read is then a
// question of scope.
func reads(stmts []ast.Stmt, name string) bool {
	found, shadowed := false, false
	unread := map[*ast.Ident]bool{}
	skip := func(exprs ...ast.Expr) {
		for _, e := range exprs {
			if id, ok := e.(*ast.Ident); ok {
				unread[id] = true
			}
		}
	}
	for _, s := range stmts {
		if other, ok := silenced(s); ok && other == name {
			continue
		}
		ast.Inspect(s, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				shadowed = shadowed || bindsHere(n, name)
				skip(n.Lhs...)
			case *ast.DeclStmt:
				shadowed = shadowed || bindsHere(n, name)
			case *ast.RangeStmt:
				shadowed = shadowed || isNamed(n.Key, name) || isNamed(n.Value, name)
				skip(n.Key, n.Value)
			case *ast.Field:
				shadowed = shadowed || slices.ContainsFunc(n.Names, func(id *ast.Ident) bool { return id.Name == name })
			case *ast.IncDecStmt:
				skip(n.X)
			case *ast.KeyValueExpr:
				skip(n.Key)
			case *ast.SelectorExpr:
				skip(n.Sel)
			case *ast.Ident:
				found = found || n.Name == name && !unread[n]
			}
			return !shadowed
		})
	}
	return found && !shadowed
}

func holdsCompositeLit(e ast.Expr) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if _, ok := n.(*ast.CompositeLit); ok {
			found = true
		}
		return !found
	})
	return found
}

// redundantParens reports whether inner means the same where c's parentheses
// stand. A position that can hold a type answers no unless inner is an operand
// on its own.
func redundantParens(c *astutil.Cursor, inner ast.Expr) bool {
	if isOperand(inner) {
		return true
	}
	switch p := c.Parent().(type) {
	case *ast.ParenExpr, *ast.ReturnStmt, *ast.IncDecStmt, *ast.SendStmt, *ast.KeyValueExpr, *ast.CaseClause, *ast.IfStmt, *ast.SwitchStmt:
		return true
	case *ast.AssignStmt:
		return c.Name() == "Rhs"
	case *ast.ValueSpec:
		return c.Name() == "Values"
	case *ast.CallExpr:
		return c.Name() == "Args"
	case *ast.CompositeLit:
		return c.Name() == "Elts"
	case *ast.IndexExpr:
		return c.Name() == "Index"
	case *ast.SliceExpr:
		return c.Name() != "X"
	case *ast.ForStmt:
		return c.Name() == "Cond"
	case *ast.RangeStmt:
		return c.Name() == "X"
	case *ast.BinaryExpr:
		b, ok := inner.(*ast.BinaryExpr)
		if !ok {
			_, unary := inner.(*ast.UnaryExpr)
			return !unary || c.Name() == "X"
		}
		if c.Name() == "X" {
			return b.Op.Precedence() >= p.Op.Precedence()
		}
		return b.Op.Precedence() > p.Op.Precedence()
	}
	return false
}

func isOperand(e ast.Expr) bool {
	switch e.(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.CallExpr, *ast.IndexExpr, *ast.SliceExpr, *ast.TypeAssertExpr, *ast.CompositeLit, *ast.ParenExpr:
		return true
	}
	return false
}

// elideElementTypes drops from lit's elements the type lit's own already gives
// them, as gofmt -s does.
func elideElementTypes(lit *ast.CompositeLit) {
	var key, elem ast.Expr
	switch t := lit.Type.(type) {
	case *ast.ArrayType:
		elem = t.Elt
	case *ast.MapType:
		key, elem = t.Key, t.Value
	default:
		return
	}
	for i, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if key != nil {
				kv.Key = elided(kv.Key, key)
			}
			kv.Value = elided(kv.Value, elem)
			continue
		}
		lit.Elts[i] = elided(e, elem)
	}
}

func elided(e, typ ast.Expr) ast.Expr {
	if ptr, ok := typ.(*ast.StarExpr); ok {
		if addr, ok := e.(*ast.UnaryExpr); ok && addr.Op == token.AND {
			if lit, ok := addr.X.(*ast.CompositeLit); ok && lit.Type != nil && sameType(lit.Type, ptr.X) {
				lit.Type = nil
				return lit
			}
		}
		return e
	}
	if lit, ok := e.(*ast.CompositeLit); ok && lit.Type != nil && sameType(lit.Type, typ) {
		lit.Type = nil
	}
	return e
}

func sameType(a, b ast.Expr) bool {
	switch a := a.(type) {
	case *ast.Ident:
		b, ok := b.(*ast.Ident)
		return ok && a.Name == b.Name
	case *ast.SelectorExpr:
		b, ok := b.(*ast.SelectorExpr)
		return ok && a.Sel.Name == b.Sel.Name && sameType(a.X, b.X)
	case *ast.StarExpr:
		b, ok := b.(*ast.StarExpr)
		return ok && sameType(a.X, b.X)
	case *ast.ArrayType:
		b, ok := b.(*ast.ArrayType)
		return ok && a.Len == nil && b.Len == nil && sameType(a.Elt, b.Elt)
	case *ast.MapType:
		b, ok := b.(*ast.MapType)
		return ok && sameType(a.Key, b.Key) && sameType(a.Value, b.Value)
	case *ast.IndexExpr:
		b, ok := b.(*ast.IndexExpr)
		return ok && sameType(a.X, b.X) && sameType(a.Index, b.Index)
	case *ast.IndexListExpr:
		b, ok := b.(*ast.IndexListExpr)
		return ok && sameType(a.X, b.X) && slices.EqualFunc(a.Indices, b.Indices, sameType)
	}
	return false
}
