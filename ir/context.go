package ir

import "duckfam.us/sngl/ast"

// Context represents a top-level context declaration, `component var name =
// default` (runtime) or `component const name = default` (compile-time).
// Default is the checked default-value expression; Typ is its inferred type.
// The lowering pass NoContext threads its value through every reachable
// component as a hidden parameter.
type Context struct {
	AST *ast.ContextDecl
	DeclInfo
	Typ *Type
	// Const is `component const`: a compile-time context, whose reads fold.
	Const bool `json:",omitempty"`
	// TypeArgs holds the type the declaration wrote explicitly, when it wrote
	// one -- `component var who option[User] = null`. Empty when the default's
	// type is enough; convert prints an annotation only when it is set, and
	// TypeArgs[0] is Typ.
	TypeArgs []*Type `json:",omitempty"`
	Default  Expr
	// Stdlib marks a context declared by the standard library rather than by
	// the package's own source. Convert omits these: an importer gets them
	// back from the import, and emitting them would redeclare the name.
	Stdlib bool
}

func (c *Context) SymName() string { return c.Name }
func (c *Context) SymType() *Type  { return c.Typ }

// ContextProvider is the IR form of `name(value) { children }` inside a
// window or component body. The lowering pass NoContext rewrites it into
// hidden-prop assignments on every component call reachable inside Children.
type ContextProvider struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen   bool `json:"-"`
	AST      *ast.VisualNode
	Ref      Ref[*Context]
	Value    Expr
	Children []Stmt
}

func (p *ContextProvider) stmtNode() {}

// ContextRead is the IR form of a bare reference to a context name in
// expression position. Lowering rewrites these to reads of the synthesized
// hidden parameter `__ctx_<Name>`.
type ContextRead struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.IdentExpr
	Ref    Ref[*Context]
	Typ    *Type
}

func (r *ContextRead) exprNode()       {}
func (r *ContextRead) ExprType() *Type { return r.Typ }

var (
	_ Symbol = (*Context)(nil)
	_ Stmt   = (*ContextProvider)(nil)
	_ Expr   = (*ContextRead)(nil)
)
