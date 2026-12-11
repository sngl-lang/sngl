package ir

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The scoped walks are the plain ones with the binders turned on, so the
// lockstep holds of them too: WalkScoped and a no-op RewriteScoped visit the
// same nodes in the same order, each under a scope binding the same contexts
// to equal values, and with no slot table to synthesize values from, they
// visit exactly what Walk does.

// scopeTrace is one visit: the node, and what its scope binds, rendered.
type scopeTrace struct {
	node  Node
	scope string
}

// describeScope renders what s binds, nearest first, each value by its key.
func describeScope(s DynScope) string {
	var b strings.Builder
	for _, ctx := range s.Bound() {
		fmt.Fprintf(&b, "%p=%s;", ctx, s.Key([]*Context{ctx}))
	}
	return b.String()
}

func traceScoped(root any, s DynScope, rewrite bool, ctl func(int, Node) error) []scopeTrace {
	var out []scopeTrace
	visit := func(n Node, s DynScope) error {
		out = append(out, scopeTrace{n, describeScope(s)})
		return ctl(len(out)-1, n)
	}
	if rewrite {
		_ = RewriteScoped(root, s, func(n Node, s DynScope) (Node, error) { return n, visit(n, s) })
	} else {
		_ = WalkScoped(root, s, visit)
	}
	return out
}

func assertScopedLockstep(t *testing.T, label string, root any, s DynScope, synthesizes bool) {
	t.Helper()
	for _, c := range lockstepControls {
		walked := traceScoped(root, s, false, c.ctl)
		rewritten := traceScoped(root, s, true, c.ctl)
		if len(walked) != len(rewritten) {
			t.Errorf("%s/%s: WalkScoped made %d visits, RewriteScoped %d", label, c.name, len(walked), len(rewritten))
			continue
		}
		for i := range walked {
			w, r := walked[i], rewritten[i]
			// A slot binder's value is the table's in WalkScoped and a copy in
			// RewriteScoped, so a synthesized node is compared by kind.
			same := w.node == r.node || (synthesizes && fmt.Sprintf("%T", w.node) == fmt.Sprintf("%T", r.node))
			if !same || w.scope != r.scope {
				t.Errorf("%s/%s: visit %d: WalkScoped %T under %q, RewriteScoped %T under %q", label, c.name, i, w.node, w.scope, r.node, r.scope)
				break
			}
		}
		if synthesizes {
			continue
		}
		var plain []Node
		_ = Walk(root, func(n Node) error {
			plain = append(plain, n)
			return c.ctl(len(plain)-1, n)
		})
		nodes := make([]Node, len(walked))
		for i, v := range walked {
			nodes[i] = v.node
		}
		if i, ok := firstDivergence(nodes, plain); !ok {
			t.Errorf("%s/%s: WalkScoped and Walk diverge at visit %d", label, c.name, i)
		}
	}
}

func TestWalkScopedMatchesRewriteScoped(t *testing.T) {
	for name, pkg := range map[string]*Package{
		"marked":    markedPackage(),
		"bodied":    bodiedPackage(),
		"everyKind": everyKindPackage(),
	} {
		assertScopedLockstep(t, name, pkg, DynScope{}, false)
		assertScopedLockstep(t, name+"/root", pkg, RootDynScope(pkg), false)
	}
	pkg, _ := bindersPackage()
	assertScopedLockstep(t, "binders", pkg, RootDynScope(pkg), true)
}

// bindersPackage exercises each binder: a provider over an instance of a
// component that wraps its rest slot in a provider of its own, and a test
// overriding a context over the statements after it. reads names the read
// at each point, by what it is expected to answer.
func bindersPackage() (*Package, map[string]*ContextRead) {
	depth := &Context{Name: "depth", Default: &Literal{Type: TypInt, Value: "0"}}
	tone := &Context{Name: "tone", Default: &Literal{Type: TypString, Value: "a"}}
	reads := map[string]*ContextRead{
		"tone=b depth=5": {Ref: RefTo(tone)},
		"depth=5":        {Ref: RefTo(depth)},
		"depth=0":        {Ref: RefTo(depth)},
		"tone=a":         {Ref: RefTo(tone)},
		"tone=t":         {Ref: RefTo(tone)},
		"tone=t later":   {Ref: RefTo(tone)},
	}
	list := &Component{Name: "list", Stmts: []Stmt{
		&ContextProvider{Ref: RefTo(tone), Value: &Literal{Type: TypString, Value: "b"}, Children: []Stmt{
			&SlotInst{Rest: true},
		}},
	}}
	setContext := &Func{Name: "setContext", Intrinsic: TestSetContextID}
	test := &Func{Name: "testIt", IsTest: true, Block: []Stmt{
		&Return{Value: reads["tone=a"]},
		&If{Body: []Stmt{
			&CallStmt{Call: &Call{Func: RefTo(setContext), Args: []CallArg{
				{Value: &ContextRead{Ref: RefTo(tone)}},
				{Value: &Literal{Type: TypString, Value: "t"}},
			}}},
			&Return{Value: reads["tone=t"]},
		}},
		// The override holds after the block it was written in, as a test
		// runs: the interpreter sets it for the rest of the test.
		&Return{Value: reads["tone=t later"]},
	}}
	pkg := &Package{
		Contexts:   []*Context{depth, tone},
		Components: []*Component{list},
		Funcs:      []*Func{test},
		Body: []Stmt{
			&Return{Value: reads["depth=0"]},
			&ContextProvider{Ref: RefTo(depth), Value: &Literal{Type: TypInt, Value: "5"}, Children: []Stmt{
				&NodeInst{Component: RefTo(list), Children: []Stmt{
					&Return{Value: reads["tone=b depth=5"]},
				}},
				&Return{Value: reads["depth=5"]},
			}},
		},
	}
	return pkg, reads
}

// TestScopedWalkBinders pins what each binder binds, as the walk hands it to
// the callback, read by Value as a pass reads it.
func TestScopedWalkBinders(t *testing.T) {
	pkg, reads := bindersPackage()
	at := map[*ContextRead]string{}
	_ = WalkScoped(pkg, RootDynScope(pkg), func(n Node, s DynScope) error {
		if r, ok := n.(*ContextRead); ok {
			var parts []string
			for _, ctx := range pkg.Contexts {
				if s.Binds(ctx) {
					v, _ := s.Value(ctx)
					parts = append(parts, fmt.Sprintf("%s=%v", ctx.Name, v.(*Literal).Value))
				}
			}
			at[r] = strings.Join(parts, " ")
		}
		return nil
	})
	want := map[string]string{
		"tone=b depth=5": "depth=5 tone=b",
		"depth=5":        "depth=5",
		"depth=0":        "",
		"tone=a":         "",
		"tone=t":         "tone=t",
		"tone=t later":   "tone=t",
	}
	for name, r := range reads {
		if got, ok := at[r]; !ok || got != want[name] {
			t.Errorf("read %q: scope binds %q, want %q (visited %v)", name, got, want[name], ok)
		}
	}
	// The default answers where nothing binds.
	if v, _ := RootDynScope(pkg).Value(pkg.Contexts[1]); v.(*Literal).Value != "a" {
		t.Errorf("unbound tone reads %v, want its default", v)
	}
}

// TestDynScopeKey pins that the key is structural: equal values written apart
// share one, and a read inside a value keys by what it answers.
func TestDynScopeKey(t *testing.T) {
	mode := &Context{Name: "mode", Default: &Literal{Type: TypInt, Value: "0"}}
	other := &Context{Name: "other", Default: &Literal{Type: TypInt, Value: "1"}}
	plus := func(l Expr) Expr {
		return &Binary{Left: l, Right: &Literal{Type: TypInt, Value: "1"}}
	}
	a := DynScope{}.Bind(mode, plus(&Literal{Type: TypInt, Value: "1"}))
	b := DynScope{}.Bind(other, &Literal{Type: TypInt, Value: "1"}).Bind(mode, plus(&ContextRead{Ref: RefTo(other)}))
	c := DynScope{}.Bind(mode, plus(&Literal{Type: TypInt, Value: "2"}))
	ctxs := []*Context{mode}
	if a.Key(ctxs) != b.Key(ctxs) {
		t.Errorf("1+1 and other+1 under other=1 key apart: %q, %q", a.Key(ctxs), b.Key(ctxs))
	}
	if a.Key(ctxs) == c.Key(ctxs) {
		t.Errorf("1+1 and 2+1 share key %q", a.Key(ctxs))
	}
	if got := slices.Collect(slices.Values(b.Bound())); len(got) != 2 || got[0] != mode {
		t.Errorf("Bound() = %v, want mode then other", got)
	}
}

// A node may render a component the package does not list: a builtin its
// target overrides is composed through a copy of its declaration. What such
// a component wraps its slot in still stands over the content written into
// it, wherever the node is -- the package's own body, where a root is. The
// table was built for the listed components alone, so android's `ui.app`
// content read `android.host`'s default under the activity providing it.
func TestSlotTableCoversAnUnlistedComponent(t *testing.T) {
	ctx := &Context{Name: "tone", Default: &Literal{Type: TypString, Value: "plain"}}
	wrap := &Component{Name: "wrap"}
	wrap.Stmts = []Stmt{&ContextProvider{
		Ref:      RefTo(ctx),
		Value:    &Literal{Type: TypString, Value: "loud"},
		Children: []Stmt{&SlotInst{Rest: true}},
	}}
	read := &ContextRead{Ref: RefTo(ctx)}
	leaf := &NodeInst{Name: "leaf", Props: []Arg{{Name: "value", Value: read}}}
	root := &NodeInst{Name: "wrap", Component: RefTo(wrap), Children: []Stmt{leaf}}
	// wrap is rendered and not listed.
	pkg := &Package{Contexts: []*Context{ctx}, Body: []Stmt{root}}

	bound := false
	err := WalkScoped(pkg.Body, RootDynScope(pkg), func(n Node, s DynScope) error {
		if n == Node(read) {
			v, _, ok := s.Lookup(ctx)
			lit, _ := v.(*Literal)
			bound = ok && lit != nil && lit.Value == "loud"
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bound {
		t.Error("content written into an unlisted component's slot is not under the provider the component wraps its slot in")
	}
}
