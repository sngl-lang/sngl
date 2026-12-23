package golang

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
)

// shakeDecls is src, a file's declarations without its package clause, less
// each one no root reaches. A name is what reaches a declaration, whatever it
// resolves to, and a type reached keeps each of its methods something reached
// names.
func shakeDecls(src []byte, roots ...string) ([]byte, error) {
	const clause = "package p\n"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", append([]byte(clause), src...), parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}

	// A selector's own name reaches a method, never a declaration of the file:
	// `http.Request` is not its Request.
	named, selected := map[string]bool{}, map[string]bool{}
	var name func(n ast.Node)
	name = func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				selected[n.Sel.Name] = true
				name(n.X)
				return false
			case *ast.Ident:
				named[n.Name] = true
			}
			return true
		})
	}
	for _, r := range roots {
		named[r] = true
	}
	reached := make([]bool, len(f.Decls))
	for again := true; again; {
		again = false
		for i, d := range f.Decls {
			fn, _ := d.(*ast.FuncDecl)
			method := fn != nil && fn.Recv != nil
			if reached[i] || !slices.ContainsFunc(declares(d), func(n string) bool { return named[n] || method && selected[n] }) {
				continue
			}
			if method && !named[receiverType(fn)] {
				continue
			}
			reached[i], again = true, true
			name(d)
		}
	}

	file := fset.File(f.FileStart)
	var out bytes.Buffer
	from := 0
	for i := range f.Decls {
		to := len(src)
		if i+1 < len(f.Decls) {
			to = file.Offset(startOf(f.Decls[i+1])) - len(clause)
		}
		if reached[i] {
			out.Write(src[from:to])
		}
		from = to
	}
	return out.Bytes(), nil
}

func declares(d ast.Decl) []string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		return []string{d.Name.Name}
	case *ast.GenDecl:
		var out []string
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				out = append(out, s.Name.Name)
			case *ast.ValueSpec:
				for _, n := range s.Names {
					out = append(out, n.Name)
				}
			}
		}
		return out
	}
	return nil
}

func receiverType(fn *ast.FuncDecl) string {
	t := fn.Recv.List[0].Type
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}
	if ix, ok := t.(*ast.IndexExpr); ok {
		t = ix.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func startOf(d ast.Decl) token.Pos {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Doc != nil {
			return d.Doc.Pos()
		}
	case *ast.GenDecl:
		if d.Doc != nil {
			return d.Doc.Pos()
		}
	}
	return d.Pos()
}
