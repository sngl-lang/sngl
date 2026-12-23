package lower

import (
	"strings"
	"testing"

	"duckfam.us/sngl/ir"
)

// blockingHandlerPkg is one handler: a state write, a blocking call whose
// answer is assigned, and a state write after it.
func blockingHandlerPkg() (*ir.Package, *ir.Func) {
	fetch := &ir.Func{Name: "fetch", IsAsync: true, Return: ir.TypString}
	busy := &ir.Var{Name: "busy", Type: ir.TypBool}
	out := &ir.Var{Name: "out", Type: ir.TypString}
	handler := &ir.Func{
		Name:   "click",
		Return: ir.TypVoid,
		Block: []ir.Stmt{
			&ir.Assign{Target: &ir.Ident{Name: "busy", Sym: ir.SymRef(busy), Type: ir.TypBool}, Value: &ir.Literal{Type: ir.TypBool, Value: "true"}},
			&ir.Assign{
				Target: &ir.Ident{Name: "out", Sym: ir.SymRef(out), Type: ir.TypString},
				Value:  &ir.Call{Func: ir.RefTo(fetch), Type: ir.TypString},
			},
			&ir.Assign{Target: &ir.Ident{Name: "busy", Sym: ir.SymRef(busy), Type: ir.TypBool}, Value: &ir.Literal{Type: ir.TypBool, Value: "false"}},
		},
	}
	pkg := &ir.Package{
		Funcs:          []*ir.Func{fetch, handler},
		Vars:           []*ir.Var{busy, out},
		LiftedCaptures: map[*ir.Func]map[ir.Symbol]string{},
		AddressedVars:  map[*ir.Var]bool{},
	}
	return pkg, handler
}

// The split is three regions, and which region a statement lands in is the
// whole claim: what ran before the blocking call keeps running on the thread
// that draws, the call itself does not, and what depends on its answer waits
// for it.
func TestABlockingCallSplitsTheBodyInThree(t *testing.T) {
	pkg, handler := blockingHandlerPkg()
	caps := withAsyncPost("asyncCalls")
	if err := applyAsyncOffload(pkg, caps, Options{Platform: "fyne"}); err != nil {
		t.Fatalf("lower: %v", err)
	}

	if len(handler.Block) != 2 {
		t.Fatalf("handler has %d statements, want the write that stayed put and the spawn", len(handler.Block))
	}
	if _, ok := handler.Block[0].(*ir.Assign); !ok {
		t.Errorf("first statement is %T; the write before the blocking call must stay where it was written", handler.Block[0])
	}
	spawn := intrinsicClosure(pkg, t, handler.Block[1], AsyncStartIntrinsic)

	// Inside the goroutine: the call bound to a temp, then the post.
	if len(spawn) != 2 {
		t.Fatalf("the goroutine holds %d statements, want the bound call and the post", len(spawn))
	}
	tmp, ok := spawn[0].(*ir.LocalVar)
	if !ok {
		t.Fatalf("the goroutine's first statement is %T, want the blocking call bound to a local", spawn[0])
	}
	if !(&offloadState{pkg: pkg}).exprWaits(tmp.Init) {
		t.Error("the local the goroutine binds is not the blocking call")
	}
	post := intrinsicClosure(pkg, t, spawn[1], AsyncDoIntrinsic)

	// Back on the drawing thread: the answer written to state, then the write
	// that followed it.
	if len(post) != 2 {
		t.Fatalf("the posted closure holds %d statements, want the answer and the write after it", len(post))
	}
	assign, ok := post[0].(*ir.Assign)
	if !ok {
		t.Fatalf("the posted closure starts with %T, want the assignment of the answer", post[0])
	}
	if id, ok := assign.Value.(*ir.Ident); !ok || id.Name != tmp.Name {
		t.Errorf("the assignment reads %v, want the local the goroutine bound", assign.Value)
	}
}

// A target with no way back to its own thread has nowhere to put the answer,
// and the honest answer is a positioned refusal. Emitting the call where it
// stands would freeze the interface and report nothing.
func TestABlockingCallIsRefusedWithNowhereToPostIt(t *testing.T) {
	pkg, _ := blockingHandlerPkg()
	err := applyAsyncOffload(pkg, without("asyncCalls"), Options{Platform: "bubbletea"})
	if err == nil {
		t.Fatal("a blocking call was accepted by a platform that cannot post back to its own thread")
	}
	if !strings.Contains(err.Error(), "bubbletea") {
		t.Errorf("the refusal does not name the platform that has to change: %v", err)
	}
}

// intrinsicClosure asserts s is a call to id with one closure argument, and
// returns that closure's body.
func intrinsicClosure(pkg *ir.Package, t *testing.T, s ir.Stmt, id string) []ir.Stmt {
	t.Helper()
	cs, ok := s.(*ir.CallStmt)
	if !ok || cs.Call == nil || cs.Call.Func.In(pkg) == nil || cs.Call.Func.In(pkg).Intrinsic != id {
		t.Fatalf("statement is %T, want a call to %s", s, id)
	}
	if len(cs.Call.Args) != 1 {
		t.Fatalf("%s takes %d arguments, want the one closure", id, len(cs.Call.Args))
	}
	lam, ok := cs.Call.Args[0].Value.(*ir.Lambda)
	if !ok || lam.Func == nil {
		t.Fatalf("%s was handed %T, want a closure", id, cs.Call.Args[0].Value)
	}
	return lam.Func.Block
}

// A statement between two blocking calls waits for the first and runs before
// the second, on the drawing thread; so the second is split off the closure
// the first posts back.
func TestAStatementBetweenTwoBlockingCallsRunsBetweenThem(t *testing.T) {
	pkg, h := blockingHandlerPkg()
	h.Block = []ir.Stmt{h.Block[1], h.Block[0], ir.CloneStmtsSharingDecls(h.Block[1:2])[0]}
	if err := applyAsyncOffload(pkg, withAsyncPost("asyncCalls"), Options{Platform: "fyne"}); err != nil {
		t.Fatal(err)
	}
	first := intrinsicClosure(pkg, t, h.Block[0], AsyncStartIntrinsic)
	back := intrinsicClosure(pkg, t, first[len(first)-1], AsyncDoIntrinsic)
	if len(back) != 3 {
		t.Fatalf("the first answer posts back %d statements, want its write, the one between and the second call's goroutine", len(back))
	}
	intrinsicClosure(pkg, t, back[2], AsyncStartIntrinsic)
}

// Whether a branch's blocking call happens is decided on the drawing thread,
// and what follows the branch runs once whichever way it went.
func TestABlockingCallInABranchHoldsWhatFollowsIt(t *testing.T) {
	pkg, h := blockingHandlerPkg()
	h.Block = []ir.Stmt{
		&ir.If{Cond: &ir.Literal{Type: ir.TypBool, Value: "true"}, Body: []ir.Stmt{h.Block[1]}},
		h.Block[2],
	}
	if err := applyAsyncOffload(pkg, withAsyncPost("asyncCalls"), Options{Platform: "fyne"}); err != nil {
		t.Fatal(err)
	}
	if len(h.Block) != 2 {
		t.Fatalf("the handler holds %d statements, want what follows bound once and the branch", len(h.Block))
	}
	branch, ok := h.Block[1].(*ir.If)
	if !ok || len(branch.Else) != 1 {
		t.Fatalf("the branch not taken does not run what follows it: %#v", h.Block[1])
	}
	intrinsicClosure(pkg, t, branch.Body[0], AsyncStartIntrinsic)
}

func TestABlockingCallInALoopRunsTheLoopWhole(t *testing.T) {
	pkg, h := blockingHandlerPkg()
	h.Block = []ir.Stmt{&ir.For{Body: []ir.Stmt{h.Block[1]}}}
	if err := applyAsyncOffload(pkg, withAsyncPost("asyncCalls"), Options{Platform: "fyne"}); err != nil {
		t.Fatal(err)
	}
	work := intrinsicClosure(pkg, t, h.Block[0], AsyncStartIntrinsic)
	loop, ok := work[0].(*ir.For)
	if !ok || len(work) != 1 {
		t.Fatalf("the goroutine runs %#v, want the loop alone", work)
	}
	intrinsicClosure(pkg, t, loop.Body[len(loop.Body)-1], AsyncRunIntrinsic)
}
