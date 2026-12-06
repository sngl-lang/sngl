package lower

import (
	"slices"
	"testing"

	"duckfam.us/sngl/ir"
)

func TestFindRecursiveCycles(t *testing.T) {
	// A → B → A (mutual), C → C (self), D → E (acyclic).
	a := &ir.Component{Name: "A"}
	b := &ir.Component{Name: "B"}
	c := &ir.Component{Name: "C"}
	d := &ir.Component{Name: "D"}
	e := &ir.Component{Name: "E"}

	a.Stmts = []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(b)}}
	b.Stmts = []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(a)}}
	c.Stmts = []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(c)}}
	d.Stmts = []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(e)}}
	e.Stmts = []ir.Stmt{}

	pkg := &ir.Package{Components: []*ir.Component{a, b, c, d, e}}
	got := findRecursiveCycles(pkg, Options{})
	want := map[*ir.Component]bool{a: true, b: true, c: true}
	for k := range want {
		if !got[k] {
			t.Errorf("missing %s from cycles", k.Name)
		}
	}
	for k := range got {
		if !want[k] {
			t.Errorf("unexpected cycle node %s", k.Name)
		}
	}
}

func TestFindRecursiveCyclesThroughIfBranch(t *testing.T) {
	tv := &ir.Component{Name: "TreeView"}
	tv.Stmts = []ir.Stmt{
		&ir.If{Body: []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(tv)}}},
	}
	pkg := &ir.Package{Components: []*ir.Component{tv}}
	got := findRecursiveCycles(pkg, Options{})
	if !got[tv] {
		t.Errorf("TreeView self-recursion should be detected")
	}
}

// TestFindRecursiveCyclesThroughNamedSlot pins the cycle set rather than the
// build, because the failure it guards is not a wrong answer: an undetected
// cycle is judged inlinable and passNoInlineComponents unrolls it until the
// process is killed, so a test that generated the program would wedge the run
// instead of failing it.
func TestFindRecursiveCyclesThroughNamedSlot(t *testing.T) {
	panel := &ir.Component{Name: "panel"}
	endless := &ir.Component{Name: "endless"}
	// panel() { slot header { endless() } } -- the recursion is in the slot
	// content the call site supplies, which is `endless`'s own body.
	endless.Stmts = []ir.Stmt{&ir.NodeInst{
		Component: ir.RefTo(panel),
		Slots: map[string]*ir.SlotContent{
			"header": {Body: []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(endless)}}},
		},
	}}
	panel.Stmts = []ir.Stmt{&ir.SlotInst{Name: "header"}}

	pkg := &ir.Package{Components: []*ir.Component{panel, endless}}
	got := findRecursiveCycles(pkg, Options{})
	if !got[endless] {
		t.Error("endless recurses through its own named slot content and is not in the cycle set")
	}
	if got[panel] {
		t.Error("panel hosts the recursion but does not take part in it")
	}
}

// TestUniqueNodeIDsReachesEveryBody names the bodies the hand-written descent
// this rename used to run did not reach. An id it cannot see keeps its name,
// and two nodes answering to one `#inc` is the ambiguity the rename exists to
// remove.
func TestUniqueNodeIDsReachesEveryBody(t *testing.T) {
	inst := func() *ir.NodeInst { return &ir.NodeInst{Name: "text", ID: "inc"} }
	first, inProvider, inLambda := inst(), inst(), inst()
	main := &ir.Component{Name: "main", Stmts: []ir.Stmt{
		first,
		&ir.ContextProvider{Children: []ir.Stmt{inProvider}},
		&ir.LocalVar{Init: &ir.Lambda{Func: &ir.Func{Block: []ir.Stmt{inLambda}}}},
	}}
	uniqueNodeIDs(&ir.Package{Components: []*ir.Component{main}})

	if first.ID != "inc" {
		t.Errorf("the first occurrence keeps the name, got %q", first.ID)
	}
	for _, n := range []*ir.NodeInst{inProvider, inLambda} {
		if n.ID == "inc" {
			t.Error("a later occurrence of #inc kept the name")
		}
	}
	if inProvider.ID == inLambda.ID {
		t.Errorf("both later occurrences got the same id %q", inProvider.ID)
	}
}

func TestInlineComponents_SkipsReactiveForBody(t *testing.T) {
	items := &ir.Var{
		Name: "items",
		Type: &ir.Type{Kind: ir.TypeList, Elems: []*ir.Type{ir.TypInt}},
	}
	card := &ir.Component{Name: "card"}

	// Handler that mutates `items` — makes items "reactive".
	mutatingHandler := &ir.NodeInst{
		Handlers: []ir.EventHandler{
			{
				Name: "click",
				Func: &ir.Func{Block: []ir.Stmt{
					&ir.Assign{
						Target: &ir.Ident{Name: "items", Sym: ir.SymRef(items)},
						Value:  &ir.ListLit{},
					},
				}},
			},
		},
	}

	nodeInst := &ir.NodeInst{Component: ir.RefTo(card)}
	forStmt := &ir.For{
		Key:  "x",
		Iter: &ir.Ident{Name: "items", Sym: ir.SymRef(items)},
		Body: []ir.Stmt{nodeInst},
	}

	main := &ir.Component{
		Name:  "main",
		Vars:  []*ir.Var{items},
		Stmts: []ir.Stmt{forStmt, mutatingHandler},
	}

	pkg := &ir.Package{Components: []*ir.Component{card, main}}

	if err := lowerInlineComponents(pkg, without("inlineComponents"), Options{}); err != nil {
		t.Fatal(err)
	}

	// card should be retained.
	found := slices.Contains(pkg.Components, card)
	if !found {
		t.Errorf("card component should be retained when used inside reactive For body")
	}

	// The NodeInst inside the for body should still exist.
	if len(forStmt.Body) != 1 {
		t.Fatalf("for body length: got %d, want 1", len(forStmt.Body))
	}
	got, ok := forStmt.Body[0].(*ir.NodeInst)
	if !ok {
		t.Fatalf("for body[0]: got %T, want *ir.NodeInst", forStmt.Body[0])
	}
	if got.Component.In(pkg) != card {
		t.Errorf("for body NodeInst.Component: got %v, want card", got.Component.In(pkg))
	}
}

func TestInlineComponents_SkipsRecursiveComponent(t *testing.T) {
	// component tree { tree(...) } — self-recursive.
	tree := &ir.Component{Name: "tree"}
	tree.Stmts = []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(tree)}}

	main := &ir.Component{
		Name:  "main",
		Stmts: []ir.Stmt{&ir.NodeInst{Component: ir.RefTo(tree)}},
	}

	pkg := &ir.Package{Components: []*ir.Component{tree, main}}

	if err := lowerInlineComponents(pkg, without("inlineComponents"), Options{}); err != nil {
		t.Fatal(err)
	}

	// tree should be retained as a real component.
	found := slices.Contains(pkg.Components, tree)
	if !found {
		t.Errorf("recursive tree component should be retained")
	}

	// The NodeInst in main.Body should still target tree.
	if len(main.Stmts) != 1 {
		t.Fatalf("main.Body length: got %d, want 1", len(main.Stmts))
	}
	got, ok := main.Stmts[0].(*ir.NodeInst)
	if !ok {
		t.Fatalf("main.Body[0]: got %T, want *ir.NodeInst", main.Stmts[0])
	}
	if got.Component.In(pkg) != tree {
		t.Errorf("main.Body NodeInst.Component: got %v, want tree", got.Component.In(pkg))
	}
}
