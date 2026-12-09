package lower

import (
	"testing"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// createNodeLV builds the LocalVar shape passDeclarative emits for a
// flattened widget node: `var __nN component = lower.CreateNode("tag")`.
func createNodeLV(id, tag string) *ir.LocalVar {
	return &ir.LocalVar{
		Name: id,
		Type: &ir.Type{Kind: ir.TypeComponent},
		Init: &ir.Call{
			Type: &ir.Type{Kind: ir.TypeComponent},
			Func: ir.RefTo(&ir.Func{Name: "CreateNode"}),
			Args: []ir.CallArg{{Value: &ir.Literal{Type: ir.TypString, Value: tag}}},
		},
	}
}

// elemRef builds a synthesized element-ref ident (`#__nN`) of the kind
// passDeclarative emits in AppendChild / PropAssign / returns.
func elemRef(id string) *ir.Ident {
	return &ir.Ident{Name: id, Type: &ir.Type{Kind: ir.TypeComponent}, IsElementRef: true, Synthesized: true}
}

// appendChildStmt mirrors the lower.AppendChild(parent, child) CallStmt
// passDeclarative emits.
func appendChildStmt(parent, child string) *ir.CallStmt {
	return &ir.CallStmt{Call: &ir.Call{
		Type: ir.TypVoid,
		Func: ir.RefTo(&ir.Func{Name: "AppendChild"}),
		Args: []ir.CallArg{
			{Value: elemRef(parent)},
			{Value: elemRef(child)},
		},
	}}
}

// TestNodeEscape_RecursiveComponentRefsAreLocal verifies the escape pass
// marks a recursive component render method's internal widget refs as
// LOCAL (they are created and used only within that component body), while
// a main-tree ref touched by a reactive updater func stays ESCAPING (a
// Model field). This is the core invariant that prevents the gtk4 recursion
// self-append hang: each recursion frame must get its own locals.
func TestNodeEscape_RecursiveComponentRefsAreLocal(t *testing.T) {
	// Recursive component body: creates __n2 (vbox) and __n3 (text),
	// appends __n3 to __n2 — all internal temps, none referenced elsewhere.
	tree := &ir.Component{Name: "TreeView"}
	tree.Stmts = []ir.Stmt{
		createNodeLV("__n2", "vbox"),
		createNodeLV("__n3", "text"),
		appendChildStmt("__n2", "__n3"),
	}

	// Main body: creates __n0 (vbox) and __n1 (text). __n1 is mutated by a
	// reactive updater func below, so it must escape to a Model field.
	main := &ir.Component{Name: "main"}
	main.Stmts = []ir.Stmt{
		createNodeLV("__n0", "vbox"),
		createNodeLV("__n1", "text"),
		appendChildStmt("__n0", "__n1"),
	}
	// A reactive updater func (a separate scope) that references __n1 — the
	// updater patches the text node's prop when state changes.
	updater := &ir.Func{
		Name:        "__update0",
		Synthesized: true,
		Block: []ir.Stmt{
			&ir.Assign{
				Target: &ir.Select{Operand: elemRef("__n1"), Field: "value", Type: ir.TypString},
				Op:     ast.AssignSet,
				Value:  &ir.Literal{Type: ir.TypString, Value: "x"},
			},
		},
	}
	main.Funcs = []*ir.Func{updater}

	pkg := &ir.Package{Components: []*ir.Component{tree, main}}

	caps := without("declarative")
	if err := lowerNodeEscape(pkg, caps, Options{}); err != nil {
		t.Fatalf("node escape: %v", err)
	}

	// Recursive component: both internal refs must be LOCAL.
	if !tree.LocalRefs["__n2"] {
		t.Errorf("expected __n2 to be a local ref in TreeView; got LocalRefs=%v", tree.LocalRefs)
	}
	if !tree.LocalRefs["__n3"] {
		t.Errorf("expected __n3 to be a local ref in TreeView; got LocalRefs=%v", tree.LocalRefs)
	}

	// Main body: __n0 is created+used only in main.Body → local.
	if !main.LocalRefs["__n0"] {
		t.Errorf("expected __n0 to be a local ref in main; got LocalRefs=%v", main.LocalRefs)
	}
	// __n1 is referenced by the updater func (another scope) → ESCAPES,
	// must NOT be marked local.
	if main.LocalRefs["__n1"] {
		t.Errorf("expected __n1 to ESCAPE (referenced by updater func), but it was marked local; LocalRefs=%v", main.LocalRefs)
	}
}

// A function reading its own parameter reads no node, whatever the two are
// named.
func TestNodeEscape_AParameterIsNoNodeOfItsName(t *testing.T) {
	main := &ir.Component{Name: "main"}
	main.Stmts = []ir.Stmt{
		createNodeLV("__n0", "vbox"),
		&ir.LocalVar{Name: "a", Init: &ir.Call{Func: ir.RefTo(&ir.Func{Intrinsic: ir.NodeOpCreateComponent})}},
		appendChildStmt("__n0", "a"),
	}
	param := &ir.Param{Name: "a", Type: ir.TypString}
	align := &ir.Func{
		Name:   "textAlignOf",
		Params: []*ir.Param{param},
		Block:  []ir.Stmt{&ir.Return{Value: &ir.Ident{Name: "a", Sym: ir.SymRef(param), Type: ir.TypString}}},
	}
	pkg := &ir.Package{Components: []*ir.Component{main}, Funcs: []*ir.Func{align}}
	if err := lowerNodeEscape(pkg, without("declarative"), Options{}); err != nil {
		t.Fatalf("node escape: %v", err)
	}
	if !main.LocalRefs["a"] {
		t.Errorf("#a escaped through a parameter of its name; LocalRefs=%v", main.LocalRefs)
	}
}
