package lower

import (
	"testing"

	"duckfam.us/sngl/ir"
)

// A recursive component (tree → tree) is left in place by
// passNoInlineComponents because it sits in a cycle. passDeclarative then
// lowers the NodeInst into a CreateComponent + (handled by caller)
// AppendChild instead of CreateNode("tree").
func TestDeclarative_RecursiveComponentEmitsCreateComponent(t *testing.T) {
	tree := &ir.Component{Name: "tree"}
	tree.Stmts = []ir.Stmt{&ir.NodeInst{Name: "tree", Component: ir.RefTo(tree)}}
	main := &ir.Component{
		Name:  "main",
		Stmts: []ir.Stmt{&ir.NodeInst{Name: "tree", Component: ir.RefTo(tree)}},
	}

	pkg := &ir.Package{Components: []*ir.Component{tree, main}}

	if err := lowerInlineComponents(pkg, without("inlineComponents"), Options{}); err != nil {
		t.Fatalf("inline: %v", err)
	}
	if err := lowerDeclarative(pkg, without("declarative"), Options{}); err != nil {
		t.Fatalf("declarative: %v", err)
	}

	if !blockContainsCreateComponent(pkg, main.Stmts) {
		t.Errorf("expected CreateComponent in main.Body for static recursive NodeInst; got %#v", main.Stmts)
	}
}

// blockContainsCreateComponent reports whether stmts contains a
// `var _ = lower.CreateComponent(...)` LocalVar at any depth a slot or
// component body would surface — used by both declarative + reactivity
// tests.
func blockContainsCreateComponent(pkg *ir.Package, stmts []ir.Stmt) bool {
	for _, s := range stmts {
		lv, ok := s.(*ir.LocalVar)
		if !ok {
			continue
		}
		call, ok := lv.Init.(*ir.Call)
		if !ok {
			continue
		}
		if call.Func.In(pkg) != nil && call.Func.In(pkg).Name == "CreateComponent" {
			return true
		}
	}
	return false
}
