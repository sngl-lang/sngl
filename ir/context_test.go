package ir

import (
	"testing"

	"duckfam.us/sngl/ast"
)

func TestContextDeclSymName(t *testing.T) {
	c := &Context{Name: "theme"}
	if got := c.SymName(); got != "theme" {
		t.Errorf("SymName = %q, want %q", got, "theme")
	}
}

func TestContextDeclSymType(t *testing.T) {
	typ := &Type{}
	c := &Context{Typ: typ}
	if got := c.SymType(); got != typ {
		t.Errorf("SymType pointer mismatch")
	}
}

func TestConvertContextDecl(t *testing.T) {
	pkg := &Package{Contexts: []*Context{
		{
			Name:    "theme",
			Typ:     &Type{Kind: TypeString},
			Default: &Literal{Type: &Type{Kind: TypeString}, Value: "light"},
		},
	}}
	doc := Convert(pkg)
	var cd *ast.ContextDecl
	for _, s := range doc.Stmts {
		if c, ok := s.(*ast.ContextDecl); ok {
			cd = c
			break
		}
	}
	if cd == nil {
		t.Fatalf("Convert did not emit a ContextDecl for the context decl")
	}
	if cd.Const {
		t.Errorf("Const = true, want a runtime (var) context")
	}
	if cd.Name != "theme" {
		t.Errorf("Name = %q, want \"theme\"", cd.Name)
	}
	if cd.Default == nil {
		t.Errorf("Default is nil, want the \"light\" literal")
	}
}

func TestConvertContextProvider(t *testing.T) {
	ctx := &Context{Name: "theme", Typ: &Type{Kind: TypeString}}
	prov := &ContextProvider{
		Ref:   RefTo(ctx),
		Value: &Literal{Type: &Type{Kind: TypeString}, Value: "dark"},
	}
	s := (&converter{}).convertStmt(prov)
	vn, ok := s.(*ast.VisualNode)
	if !ok {
		t.Fatalf("convertStmt(provider) = %T, want *ast.VisualNode", s)
	}
	ident, ok := vn.Target.(*ast.IdentExpr)
	if !ok || ident.Name != "theme" {
		t.Errorf("Target wrong: %T %+v", vn.Target, ident)
	}
}

func TestConvertContextRead(t *testing.T) {
	ctx := &Context{Name: "theme", Typ: &Type{Kind: TypeString}}
	r := &ContextRead{Ref: RefTo(ctx), Typ: ctx.Typ}
	e := (&converter{}).convertExpr(r)
	ident, ok := e.(*ast.IdentExpr)
	if !ok || ident.Name != "theme" {
		t.Fatalf("convertExpr(read) = %T %+v, want IdentExpr{Name:theme}", e, ident)
	}
}
