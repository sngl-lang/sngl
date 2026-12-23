package lower

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passInlinePure substitutes pure-component calls with their inlined
// bodies. Pure = no Vars, no Funcs, no Timers.
//
// Two modes share the substitution engine:
//   - Optimization (always-on): inlines user-defined pure components.
//   - Strict: inlines platform-stdlib wrappers
//     and errors if any platform-stdlib component is impure.
//
// Runs between passToggle and passReactivity. Must run BEFORE
// passReactivity because passReactivity eagerly invokes the declarative
// lowering for renderSlot bodies — once a NodeInst has been flattened
// into LocalVar(CreateNode("<tag>")) + Assigns + CallStmts, this pass
// can no longer recognize the wrapper call and substitute its body.
// Runs after passToggle/passLambda/etc. so the wrapper body the pass
// sees has already had high-level shapes (toggles, ternaries) lowered.
var passInlinePure = pass{
	name:    "InlinePure",
	enabled: func(c Features) bool { return true }, // always on (strict path gated internally)
	apply:   lowerInlinePure,
}

func lowerInlinePure(pkg *ir.Package, caps Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	st := &inlinePureState{
		pkg:        pkg,
		names:      namesOrOwn(opts.names),
		splices:    opts.splices,
		platform:   opts.Platform,
		inFlight:   map[*ir.Component]bool{},
		stack:      nil,
		owned:      soleInstances(pkg, caps, opts),
		reached:    ir.ReachedHandles(pkg),
		nullTested: ir.NullTestedIDs(pkg),
		tested:     testedComponentSet(pkg, opts),

		copyInstances: caps.CopyInstances,
	}
	for _, comp := range pkg.Components {
		st.hoist, st.hoistFuncs, st.hoistMethods = &comp.Vars, &comp.Funcs, true
		body, err := st.inlineStmts(comp.Stmts)
		if err != nil {
			return err
		}
		comp.Stmts = body
		// passReactivity synthesizes __renderSlotN Funcs whose bodies still
		// contain NodeInsts referencing stdlib wrapper components; inline
		// those too so the platform translator only ever sees native tags.
		for _, fn := range comp.Funcs {
			if fn == nil {
				continue
			}
			fnBody, err := st.inlineStmts(fn.Block)
			if err != nil {
				return err
			}
			fn.Block = fnBody
		}
	}
	// The package's own body, and then the windows: both hoist into the
	// package, a window being a rendering root that owns nothing.
	st.hoist, st.hoistFuncs, st.hoistMethods = &pkg.Vars, &pkg.Funcs, false
	body, err := st.inlineStmts(pkg.Body)
	if err != nil {
		return err
	}
	pkg.Body = body
	pruneHeld(pkg)
	return nil
}

type inlinePureState struct {
	pkg *ir.Package
	// splices is where a splice a test may reach into is recorded, for
	// passNoInlineComponents to repoint the test's selects through.
	splices *[]splice
	// platform is the target being lowered for, empty for a platform-agnostic
	// caller (LSP, format), which leaves every library component abstract.
	platform string
	inFlight map[*ir.Component]bool
	stack    []*ir.Component // active inline chain, for cycle-error messages
	// hoist is where a substituted callee's vars land: the owner whose body is
	// being walked. A var hoisted onto a component that is itself a runtime
	// instance becomes a local of that instance's factory, which is what makes
	// one per instance.
	hoist *[]*ir.Var
	// hoistFuncs is where a substituted callee's triggers land, the copy of
	// each this call site makes (Func.Trigger): the owner's methods, or the
	// package's functions for a root, which hoistMethods says.
	hoistFuncs   *[]*ir.Func
	hoistMethods bool
	// names names each substitution's copy of the callee's state, and a
	// spliced body's renamed parameters. Shared with passNoInlineComponents
	// through Options: the two substitute into one emitted namespace and a
	// counter each made them collide.
	names renamer
	// reached is each node handle a test reaches through, whose instance is
	// left to passNoInlineComponents: it records what its splice made of the
	// instance's members, which is what such a read is pointed at.
	reached map[*ir.Var]bool
	// nullTested is each `#id` a test null-tests. An instance whose body
	// renders its first node under an `if` or a `for` has no node to take the
	// call site's `#id`, so it is left to passNoInlineComponents, which records
	// the instance it splices (ir.InstancesOf) or builds it at run time.
	nullTested map[string]bool
	// tested is each component a test is handed in a build of the whole
	// program, whose instance is left to passNoInlineComponents for the same
	// reason: the test reaches it where the program renders it.
	tested map[*ir.Component]bool
	// loopDepth counts the `for`s the walk is inside. A call site under one
	// holds many copies of the body and a substitution makes one, so a callee
	// with state of its own may not be substituted there -- it stays a runtime
	// instance and the platform gives each row its own record.
	loopDepth int
	// copyInstances is Features.CopyInstances: under a `for`, a program's
	// component is left to passNoInlineComponents, which builds it per copy.
	copyInstances bool
	// owned is each program component one node instantiates, whose body that
	// node's splice may take rather than copy, and spliced counts the spliced
	// bodies the walk is inside: a node there may be one of several copies.
	owned   map[*ir.Component]bool
	spliced int
}

// soleInstances is each component the package declares that exactly one node
// instantiates and no test takes. Taking its body empties the declaration, so
// it is answered only where passNoInlineComponents runs next and drops what
// nothing instantiates, which it does not for a package with no body and no
// root: every component there is an entry point and is kept.
func soleInstances(pkg *ir.Package, caps Features, opts Options) map[*ir.Component]bool {
	if caps.InlineComponents || opts.StopAfter == "InlinePure" || (len(pkg.Body) == 0 && rootComponent(pkg, opts) == nil) {
		return nil
	}
	uses := map[*ir.Component]int{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch n := n.(type) {
		case *ir.NodeInst:
			if n.Component.In(pkg) != nil {
				uses[n.Component.In(pkg)]++
			}
		case *ir.Ident:
			if c, ok := n.Sym.In(pkg).(*ir.Component); ok {
				uses[c]++
			}
		}
		return nil
	})
	tested := map[*ir.Component]bool{}
	for _, fn := range pkg.Funcs {
		if fn == nil || !fn.IsTest {
			continue
		}
		for _, p := range fn.Params {
			if p.Type == nil {
				continue
			}
			if c, ok := p.Type.Decl.In(pkg).(*ir.Component); ok {
				tested[c] = true
			}
		}
	}
	out := map[*ir.Component]bool{}
	for _, c := range pkg.Components {
		if uses[c] == 1 && !tested[c] && c.Name != opts.RootComponent && c.PkgPath() == "" {
			out[c] = true
		}
	}
	return out
}

// takesBody reports whether the splice being made may take comp's body: comp
// is one node's alone, and that node is not inside a spliced body, which
// could have been copied before it was walked.
func (st *inlinePureState) takesBody(comp *ir.Component) bool {
	return st.spliced == 0 && st.owned[comp] && !ir.RuntimeInstance(st.pkg, comp)
}

// viewReadVars is every var of comp's that its rendered tree reads.
//
// A `var` is what makes a component impure to substitute, and the reason is
// about the *rendered* tree: a var a node prop, a view condition or an
// interpolation reads needs an updater when it changes and a setter when a
// reconcile pushes it, and a substituted body has neither. A var only a
// handler writes and only another handler reads needs neither -- html's
// `timer` override holds the setInterval handle in one, and nothing renders it.
//
// Conservative in the direction rendersNothing is: an expression not
// classified here counts as a read, so an unfamiliar body costs a substitution
// rather than a wrong one. A component with funcs is not asked at all, since
// isPure disqualifies on those already.
func viewReadVars(pkg *ir.Package, comp *ir.Component) map[*ir.Var]bool {
	out := map[*ir.Var]bool{}
	if comp == nil {
		return out
	}
	own := make(map[*ir.Var]bool, len(comp.Vars))
	for _, v := range comp.Vars {
		own[v] = true
	}
	read := func(root any) {
		_ = ir.WalkExprs(root, func(e ir.Expr) error {
			if id, ok := e.(*ir.Ident); ok {
				if v, ok := id.Sym.In(pkg).(*ir.Var); ok && own[v] {
					out[v] = true
				}
			}
			return nil
		})
	}
	var visit func(stmts []ir.Stmt)
	visit = func(stmts []ir.Stmt) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ir.NodeInst:
				// The props and bindings are the rendered reads. Handlers are
				// deliberately not walked: that is the whole distinction.
				for _, a := range n.Props {
					read(a.Value)
				}
				for _, b := range n.Bindings {
					read(b.Target)
				}
				visit(n.Children)
				for _, name := range ir.SlotNames(n.Slots) {
					if sc := n.Slots[name]; sc != nil {
						visit(sc.Body)
					}
				}
			case *ir.If:
				read(n.Cond)
				visit(n.Body)
				visit(n.Else)
			case *ir.Match:
				read(n.Subject)
				for _, arm := range n.Arms {
					for _, p := range arm.Patterns {
						read(p)
					}
					visit(arm.Body)
				}
			case *ir.For:
				read(n.Iter)
				visit(n.Body)
				visit(n.Else)
			case *ir.SlotInst:
				visit(n.Children)
				for _, name := range ir.SlotNames(n.Slots) {
					visit(n.Slots[name].Body)
				}
			case *ir.ErrorBoundary:
				visit(n.Children)
			case *ir.ContextProvider:
				visit(n.Children)
			default:
				// Anything else in a view body is not classified, so every
				// var it mentions counts -- handlers included, since this
				// walk cannot tell which part of it is rendered.
				read(s)
			}
		}
	}
	visit(comp.Stmts)
	return out
}

// isPure reports whether a component carries no state of its own, which is
// what makes substituting its body for a call to it sound. nil → false.
//
// An empty body is pure: it declares nothing, so nothing about substituting it
// can go wrong. Whether there is anything worth substituting is a separate
// question, and the caller's — for a primitive nothing is expected, for a
// library component it means the target implemented nothing, and for a user
// component it means the node renders nothing.
//
// "No state" is not the same as "no var". A var nothing in the rendered tree
// reads (viewReadVars) is hoisted onto the caller and renamed per call site,
// exactly as passNoInlineComponents does it -- what a substitution cannot
// supply is an updater and a setter, and such a var needs neither. That is what
// lets html declare `timer` as an `effect` holding the setInterval handle.
func (st *inlinePureState) isPure(c *ir.Component) bool {
	if c == nil {
		return false
	}
	if ownMethods(c) > 0 {
		return false
	}
	// A lifetime is state as a var is: spliced under a `for`, every copy's
	// effect shares one key and one handle.
	if st.loopDepth > 0 && holdsLifetime(st.pkg, c.Stmts) {
		return false
	}
	// A library component's state the body would splice is the body's
	// (splicesLibraryState), and an owned var is a lifetime wherever it
	// stands: initialized where the owner is built, gtk4's picture was loaded
	// for a branch not yet shown, reading what the branch guards.
	if splicesLibraryState(st.pkg, c.Stmts) || slices.ContainsFunc(c.Vars, func(v *ir.Var) bool { return ir.Owned(v.Type) }) {
		return false
	}
	if len(c.Vars) == 0 {
		return true
	}
	// A var is allowed only for this build's platform override, and only
	// where the position holds one copy of the body.
	//
	// The override is the case that needs it: every platform-package
	// component must inline or the build fails, so an override that holds
	// state has nowhere else to go -- html's `timer` keeps the setInterval
	// handle in one. A *user* component with unrendered state is left alone
	// deliberately: it becomes a runtime instance today, its platform gives
	// each one a record, and turning that into a substitution would change
	// how every component with a private counter compiles for the sake of a
	// stdlib override.
	//
	// Under a `for` neither is substituted, because the position holds a copy
	// of the body per element and a substitution makes one. Two gauges with a
	// private hit counter shared it, which is what the fyne instance-canvas
	// fixture says.
	if !st.overriddenHere(c) || st.loopDepth > 0 {
		return false
	}
	return len(viewReadVars(st.pkg, c)) == 0
}

// constSubstitutable reports whether c says it is const and nothing about the
// position keeps a substitution from being sound. A const component's render
// reads only its props -- the checker holds it to that -- so it inlines the
// way a stateless one does, and isPure stays the opportunistic path for a
// component that says nothing.
//
// Two things a substitution still cannot supply. A func is a method on the
// instance, and nothing hoists one. And a var only handlers touch is hoisted
// onto the caller once per call site, which under a `for` is one cell for
// every copy -- so there the component stays a runtime instance, which gives
// each copy its own.
func (st *inlinePureState) constSubstitutable(c *ir.Component) bool {
	if c == nil || !c.Const || ownMethods(c) > 0 {
		return false
	}
	return len(c.Vars) == 0 || st.loopDepth == 0
}

// overriddenHere reports whether c carries a platform extension body for the
// platform being lowered for. The same question inline_components.go asks as
// inlinable once asked; with no platform nothing is specialized.
func (st *inlinePureState) overriddenHere(c *ir.Component) bool {
	if st.platform == "" || c == nil || c.PlatformOverrides == nil {
		return false
	}
	_, ok := c.PlatformOverrides[st.platform]
	return ok
}

// inlineStmts walks a stmt slice, recursing into nested control-flow
// bodies and NodeInst children/handlers, and inlines eligible
// NodeInst → component calls in place.
func (st *inlinePureState) inlineStmts(stmts []ir.Stmt) ([]ir.Stmt, error) {
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		replaced, err := st.inlineStmt(s)
		if err != nil {
			return nil, err
		}
		out = append(out, replaced...)
	}
	return out, nil
}

// inlineStmt processes one stmt. Returns the slice of replacement stmts
// (may be one or many).
func (st *inlinePureState) inlineStmt(s ir.Stmt) ([]ir.Stmt, error) {
	switch n := s.(type) {
	case *ir.NodeInst:
		return st.inlineNodeInst(n)
	case *ir.If:
		// A substitution can leave a branch on a literal: a const override's
		// `if clickable` where the call site wrote nothing. Only the branch
		// taken is kept, since passReactivity would otherwise give the other
		// one render slots, and codegen, dropping the branch, kept the calls
		// re-rendering them into nodes it never built.
		if taken, ok := decidedBranch(n); ok {
			return st.inlineStmts(taken)
		}
		body, err := st.inlineStmts(n.Body)
		if err != nil {
			return nil, err
		}
		els, err := st.inlineStmts(n.Else)
		if err != nil {
			return nil, err
		}
		n.Body = body
		n.Else = els
		return []ir.Stmt{n}, nil
	case *ir.Match:
		for _, arm := range n.Arms {
			body, err := st.inlineStmts(arm.Body)
			if err != nil {
				return nil, err
			}
			arm.Body = body
		}
		return []ir.Stmt{n}, nil
	case *ir.For:
		st.loopDepth++
		body, err := st.inlineStmts(n.Body)
		if err != nil {
			st.loopDepth--
			return nil, err
		}
		els, err := st.inlineStmts(n.Else)
		st.loopDepth--
		if err != nil {
			return nil, err
		}
		n.Body = body
		n.Else = els
		return []ir.Stmt{n}, nil
	case *ir.SlotInst:
		ch, err := st.inlineStmts(n.Children)
		if err != nil {
			return nil, err
		}
		n.Children = ch
		for _, name := range ir.SlotNames(n.Slots) {
			body, err := st.inlineStmts(n.Slots[name].Body)
			if err != nil {
				return nil, err
			}
			n.Slots[name].Body = body
		}
		return []ir.Stmt{n}, nil
	case *ir.ErrorBoundary:
		ch, err := st.inlineStmts(n.Children)
		if err != nil {
			return nil, err
		}
		n.Children = ch
		return []ir.Stmt{n}, nil
	case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Emit, *ir.Toggle, *ir.ContextProvider,
		*ir.Break, *ir.Continue:
		// Leaf/imperative stmts — no NodeInsts to inline.
		return []ir.Stmt{s}, nil
	default:
		panic(fmt.Sprintf("inlineStmt: unhandled %T", n))
	}
}

// inlineNodeInst decides whether to inline n. If yes, runs the
// substitution engine and returns the substituted stmts. If no,
// recurses into n's children/handlers and returns n unchanged.
func (st *inlinePureState) inlineNodeInst(n *ir.NodeInst) ([]ir.Stmt, error) {
	// Recurse first so nested calls inline bottom-up.
	children, err := st.inlineStmts(n.Children)
	if err != nil {
		return nil, err
	}
	n.Children = children
	// A named slot's content is a body like any other, and this walk used to
	// reach every body but that one. Missed, the content arrived at
	// passReactivity still spelled as the wrapper the caller wrote -- a
	// platform override, which has a real body -- so a reactive `if` around the
	// insertion classified it as an instance to reconcile and demanded a setter
	// no platform primitive has. Sorted, for the reason ir.Walk gives over the
	// same map: a pass that numbers what it finds must find it in one order
	// twice.
	for _, name := range ir.SlotNames(n.Slots) {
		sc := n.Slots[name]
		if sc == nil {
			continue
		}
		body, err := st.inlineStmts(sc.Body)
		if err != nil {
			return nil, err
		}
		sc.Body = body
	}
	for _, h := range n.Handlers {
		if h.Func == nil {
			continue
		}
		body, err := st.inlineStmts(h.Func.Block)
		if err != nil {
			return nil, err
		}
		h.Func.Block = body
	}

	comp := n.Component.In(st.pkg)
	if comp == nil {
		return []ir.Stmt{n}, nil
	}

	// A primitive is what every wrapper lowers *to* and has no body by design:
	// #[intrinsic] for a platform widget, #[builtin] for a node kind the
	// checker dispatches, a wildcard for a raw element, a slot hosting a tree.
	if isPrimitiveComponent(comp) {
		return []ir.Stmt{n}, nil
	}

	pure := st.isPure(comp) || st.constSubstitutable(comp)
	if pure && st.copyInstances && st.loopDepth > 0 && copiable(st.pkg, comp) {
		pure = false
	}
	// Strict is what const promised: a target's component that did not say
	// const is a body like a program's, inlined where it is pure and kept
	// where it holds state.
	platformOwn := isPlatformStdlibComponent(st.pkg, comp)
	strictApplies := comp.Const && platformOwn
	// A wrapper passImplicitState put around a node is reached by the
	// node's handle, which it carries as Wraps.
	reached := n.Handle != nil && st.reached[n.Handle] || n.Wraps != nil && st.reached[n.Wraps]
	if pure && comp.PkgPath() == "" && (reached || ir.ReadsLiveLater(comp, n.Props) || n.Handle != nil && st.nullTested[n.ID] && !ir.NodeIDRendersWithBody(comp.Stmts) || st.tested[comp]) {
		pure = false
	}
	if strictApplies && !pure {
		return nil, fmt.Errorf("platform stdlib wrapper %q must be pure (declares %s) at %s", comp.Name, impurityReason(st.pkg, comp), compPos(comp))
	}

	// Renders nothing *and* holds nothing: a component with state or a function
	// is not empty even with no visual body, and dropping it takes that state
	// with it. canInline asks the same questions (inline_components.go), and
	// asking only about Body here is how a timer-only component vanished from
	// every platform with no diagnostic -- a timer is a node in the body now,
	// so Body is what answers for one. Not comp.Bodyless either: `{}` holds
	// nothing too, and a bodyless declaration a target overrode holds the
	// override's body by now.
	if len(comp.Stmts) == 0 && len(comp.Vars) == 0 && len(comp.Funcs) == 0 {
		// A user component declaring nothing at all renders nothing, so the
		// node goes rather than reaching a codegen that has to guess what an
		// empty component means — each platform guessed differently, and two
		// grew a local workaround for it. A library component with no body is
		// one the target implemented nothing for; that is a diagnostic waiting
		// on the last platform to state its implementations declaratively, so
		// for now it is left alone. Only when lowering for a target: with none,
		// every library component is still abstract.
		switch {
		case comp.LibraryProps != nil:
			// It only names a library, which the build has noted by now
			// (ir.NoteReachedMarks): it renders nothing by declaration.
			return nil, nil
		case comp.ManifestTag != "":
			// A manifest declaration, noted the same way: what it says is the
			// manifest's, and it renders nothing.
			return nil, nil
		case platformOwn:
			// A platform package's own component reaches here only unmarked:
			// isPrimitiveComponent returned above for every marked one. So it
			// is a primitive missing its mark, and nothing downstream can tell
			// that from a wrapper that implements nothing.
			return nil, fmt.Errorf("platform stdlib wrapper %q has no body to inline; mark it #[intrinsic] if it is a platform primitive (at %s)", comp.Name, compPos(comp))
		case st.platform != "" && comp.PkgPath() == "":
			return nil, nil
		}
		return []ir.Stmt{n}, nil
	}

	// No body means nothing to substitute, whatever the state says. The branch
	// above answered the component that declares nothing at all; this is the
	// one that holds a var and renders nothing, which passNoInlineComponents
	// keeps so the state survives. Reached only since a var the rendered tree
	// does not read stopped making a component impure.
	if len(comp.Stmts) == 0 {
		return []ir.Stmt{n}, nil
	}

	if !pure && !strictApplies {
		return []ir.Stmt{n}, nil
	}

	// Recursive pure components (self-call directly or transitively) can't
	// be inlined to a finite body. In strict mode that's fatal; in
	// optimization mode the user's recursion is legitimate, leave as-is.
	if st.inFlight[comp] || ir.ComponentSelfRefs(comp) {
		if strictApplies {
			return nil, fmt.Errorf("inline cycle: %s at %s", st.cycleChain(comp), posOf(n.AST))
		}
		return []ir.Stmt{n}, nil
	}
	st.inFlight[comp] = true
	st.stack = append(st.stack, comp)
	defer func() {
		delete(st.inFlight, comp)
		st.stack = st.stack[:len(st.stack)-1]
	}()

	// Substitute.
	body, err := st.substitute(comp, n)
	if err != nil {
		return nil, err
	}
	// Recurse on substituted body (the wrapper's body may itself contain
	// pure-component calls that need inlining).
	st.spliced++
	defer func() { st.spliced-- }()
	return st.inlineStmts(body)
}

// cycleChain renders the active inline stack joined with " → ", appending
// the offending re-entry component to close the loop. Example: "Foo → Bar → Foo".
func (st *inlinePureState) cycleChain(reentry *ir.Component) string {
	parts := make([]string, 0, len(st.stack)+1)
	for _, c := range st.stack {
		parts = append(parts, c.Name)
	}
	parts = append(parts, reentry.Name)
	return strings.Join(parts, " → ")
}

// posOf extracts a printable *ast.Pos from an ast.Stmt, or "<unknown>" if
// the stmt is nil or has no position.
func posOf(s ast.Stmt) string {
	if s == nil {
		return "<unknown>"
	}
	if p := s.StmtPos(); p != nil && p.IsValid() {
		return p.String()
	}
	return "<unknown>"
}

// compPos returns a printable position for a component's declaration.
func compPos(c *ir.Component) string {
	if c == nil || c.AST == nil {
		return "<unknown>"
	}
	if p := c.AST.StmtPos(); p != nil && p.IsValid() {
		return p.String()
	}
	return "<unknown>"
}

// impurityReason returns a short string describing why comp is impure.
// Caller has already established len(Vars|Funcs|Timers) > 0.
func impurityReason(pkg *ir.Package, comp *ir.Component) string {
	var parts []string
	for _, v := range comp.Vars {
		if viewReadVars(pkg, comp)[v] {
			parts = append(parts, fmt.Sprintf("var %q, which the rendered tree reads", v.Name))
			break
		}
	}
	if len(comp.Funcs) > 0 {
		parts = append(parts, fmt.Sprintf("func %q", comp.Funcs[0].Name))
	}
	if len(parts) == 0 {
		// Unreachable: the caller asks only when isPure said no, and isPure
		// says no only for one of the two above.
		return "state"
	}
	return strings.Join(parts, ", ")
}

// isPrimitiveComponent reports whether a component is something a codegen
// renders directly rather than a wrapper to be composed away. Each marker says
// so in its own vocabulary, and none of them implies a body.
func isPrimitiveComponent(comp *ir.Component) bool {
	if comp == nil {
		return false
	}
	// A tree kind is deliberately not on this list. Belonging to a segmented
	// tree says which family a declaration joins, not that a codegen renders
	// it: a shape composed out of other shapes is a wrapper like any other,
	// and the canvas emitter draws whatever reaches it, composed away or not.
	//
	// Hosting a family used to be on this list, and only passCanvas wanted it
	// there: that pass looked for the node the shapes hang off, so a canvas
	// whose override had been composed away was an `html.canvas` with shape
	// children and no draw function. Nothing lifts them out now, so hosting a
	// family is the ordinary thing it reads as -- `richText` hosts the inline
	// family the way `vbox` hosts widgets -- and a platform may implement such
	// a component in its own package like any other.
	return comp.Primitive() || comp.Builtin != ""
}

// isPlatformStdlibComponent reports whether comp came from one of the
// package's sngl:platform/… imports.
func isPlatformStdlibComponent(pkg *ir.Package, comp *ir.Component) bool {
	// An intrinsic is the primitive the wrappers lower *to* — a raw element,
	// a declared native widget — not a wrapper over one. It has no body to
	// inline, so the strict check would read it as an impure wrapper and fail
	// the build. A wildcard component is one by construction.
	if comp.Primitive() {
		return false
	}
	for _, imp := range pkg.Imports {
		if !strings.HasPrefix(imp.Path, "sngl:platform/") {
			continue
		}
		if imp.Pkg == nil {
			continue
		}
		if slices.Contains(imp.Pkg.Components, comp) {
			return true
		}
	}
	return false
}

// substitute applies the three substitutions (params, slot, events) to
// the wrapper's body, returning a fresh stmt slice ready to splice into
// the caller's position.
func (st *inlinePureState) substitute(comp *ir.Component, callsite *ir.NodeInst) ([]ir.Stmt, error) {
	if len(comp.Stmts) == 0 {
		return nil, fmt.Errorf("component %q has no body to inline", comp.Name)
	}

	// Build param-binding map. Bind every prop as PropValue answers it, so
	// the body never keeps a bare param identifier.
	//
	// shapeBody in shape_draw.go answers the same question the same way,
	// and the two have to agree because a shape reaches whichever of them
	// composes it away. A struct's zero is its fields' own defaults, which is
	// how a body reading `style.fontSize` off a prop the call site left out
	// gets 16 rather than nothing.
	bindings := map[string]ir.Expr{}
	for _, p := range comp.Props {
		if val := callsite.PropValue(p); val != nil {
			bindings[p.Name] = val
		}
	}

	var emitted map[string]struct{}
	if len(callsite.Handlers) > 0 {
		emitted = emittedHandlerNames(comp.Stmts)
	}
	provided := providedContextVars(st.pkg, comp, callsite.Props)
	typeArgs := spliceTypeArgs(st.pkg, comp, callsite)
	var own []ir.Stmt
	symRenames := map[ir.Symbol]ir.Symbol{}
	if st.takesBody(comp) {
		own, comp.Stmts = ir.InstantiateStmts(comp.Stmts, typeArgs), nil
	} else {
		own = splicedBody(comp, typeArgs)
		freshNodeHandles(own, symRenames)
	}
	own = bindLoopIdentities(st.pkg, own)
	body := own
	triggers := st.copyTriggers(comp, typeArgs, symRenames)

	// Hoist the callee's own vars onto the owner being walked, one copy per
	// call site. isPure let them through because nothing rendered reads them,
	// so they need no updater and no setter -- but they still need somewhere
	// to live that outlasts the handler that writes them.
	if len(comp.Vars) > len(provided) {
		if st.hoist == nil {
			return nil, fmt.Errorf("component %q declares state and there is no owner to hoist it onto at %s", comp.Name, compPos(comp))
		}
		renames := map[ir.Symbol]string{}
		start := len(*st.hoist)
		for _, v := range comp.Vars {
			if _, ok := provided[v]; ok {
				continue
			}
			clone := cloneHoistedVar(v, st.names.next(v.Name, "inst"), typeArgs)
			renames[v] = clone.Name
			symRenames[v] = clone
			*st.hoist = append(*st.hoist, clone)
		}
		for i := start; i < len(*st.hoist); i++ {
			if (*st.hoist)[i].Init == nil {
				continue
			}
			// The props too, not just the renames: an init may name a prop
			// (`var handle = interval`), and after substitution the param it
			// named does not exist.
			// Before the props: an argument may carry the caller's own
			// `.empty`, which asks about the caller's slot.
			(*st.hoist)[i].Init = answerSlotEmptyIn((*st.hoist)[i].Init, callsite)
			(*st.hoist)[i].Init = substituteParamsExpr(st.pkg, (*st.hoist)[i].Init, bindings)
			(*st.hoist)[i].Init = substituteVarsExpr(st.pkg, (*st.hoist)[i].Init, provided)
			(*st.hoist)[i].Init = renameInExpr(st.pkg, (*st.hoist)[i].Init, renames, symRenames)
			substituteEventsInInit(st.pkg, (*st.hoist)[i], callsite.Handlers)
		}
		body = renameIdents(st.pkg, body, renames, nil)
		for _, fn := range triggers {
			fn.Block = renameIdents(st.pkg, fn.Block, renames, nil)
		}
	}
	for _, fn := range triggers {
		fn.Block = renameIdents(st.pkg, fn.Block, nil, symRenames)
		fn.Block = substituteParams(st.pkg, fn.Block, unshadowed(fn, bindings))
		fn.Block = substituteVars(st.pkg, fn.Block, provided)
		fn.Block = substituteEventsInFunc(st.pkg, fn, callsite.Handlers)
	}
	body = renameIdents(st.pkg, body, nil, symRenames)

	// The call site's handlers and slot content are spliced into the body's own
	// handlers below, so a parameter of the body's sharing a name they read
	// would shadow it wherever a target spells both by name.
	body = freshenShadowingParams(st.pkg, body, callsiteNames(st.pkg, callsite), st.names)

	pressRecords := NameRecordPresses(st.pkg, body, callsite)

	// Apply param substitution (Ident-with-Param-Sym matching by name).
	body = dropEmptyLoops(st.pkg, substituteParams(st.pkg, body, bindings))
	// A provided context value is the caller's expression, so it goes in
	// after the props: substituted first, a `style` it read became this
	// component's `style`.
	body = substituteVars(st.pkg, body, provided)

	// Apply event-invocation substitution: replace any *ir.Emit whose
	// Name matches a user-provided event handler with the handler body.
	// Before the slots are spliced, since an emit in the content the call
	// site supplied is the caller's own and names none of these events.
	NamePresses(st.pkg, body, callsite)()
	pressRecords()
	body = substituteEvents(st.pkg, body, callsite.Handlers)

	// Apply slot substitution: replace each *ir.SlotInst with what the call
	// site supplied for it -- its ordinary children for the anonymous slot,
	// the matching `slot name { ... }` block for a named one.
	body = spliceSlots(st.pkg, body, callsite)
	body = calleeReadsInContent(st.pkg, body, calleeProps(comp, bindings), nil, symRenames)

	// ID preservation: transfer callsite.ID to the first top-level
	// NodeInst of the substituted body.
	//
	// The handle travels with it. It is the id's other half -- the binding
	// every read of the id resolves to -- and leaving it behind severed the
	// two for every node whose component inlines, which is every stdlib
	// component on every platform with an override. uniqueNodeIDs then had a
	// nil Handle to key on, so its refusal of a read that cannot say which
	// copy it meant never fired for one, and a rename had nothing to repoint
	// the reads through.
	var before map[string]*ir.Var
	// A library component's splice is recorded where it brings a trigger a
	// test calls, which the test's call is pointed at.
	if callsite.ID != "" && st.splices != nil && (comp.PkgPath() == "" || len(triggers) > 0) {
		before = bodyNodes(body)
	}
	if callsite.ID != "" {
		also := make([]any, len(triggers))
		for i, fn := range triggers {
			also[i] = fn
		}
		if was, ok := ir.AttachNodeIDFrom(body, callsite.ID, callsite.Handle, also...); ok && was != "" && was != callsite.ID {
			followTestNodeID(st.pkg, was, callsite.ID)
		}
	}
	if before != nil {
		*st.splices = append(*st.splices, pureSplice(comp, callsite.Handle, symRenames, before, body))
	}
	// Where the program wrote it travels to the same node, for a platform's
	// diagnostic about the primitive it became.
	ir.AttachNodeSite(body, callsite)

	// Event-handler transfer (platform-independent rule): any pure wrapper
	// that declares its events purely as metadata — rather than emitting
	// them via an explicit @name() — gets its call-site handlers carried
	// onto the first inlined node. For example the bubbletea
	// `Styled(events=[Event{...}])` primitive describes activation as data;
	// an html wrapper might do the same. Those wrappers never match in
	// substituteEvents, so the user's call-site handlers (@click, @change,
	// ...) would otherwise be lost. Carry any call-site handler not already
	// consumed by an emit onto the first top-level primitive NodeInst of the
	// body so platform codegen can find it. Handlers already wired through an
	// explicit @name() emit in the body have been substituted in place above
	// and are skipped here to avoid double-emission.
	if len(callsite.Handlers) > 0 {
		var pending []ir.EventHandler
		for _, h := range callsite.Handlers {
			if _, ok := emitted[h.Name]; ok {
				continue
			}
			pending = append(pending, h)
		}
		if len(pending) > 0 {
			for _, s := range body {
				if ni, ok := s.(*ir.NodeInst); ok {
					ni.Handlers = append(ni.Handlers, pending...)
					break
				}
			}
		}
	}

	return body, nil
}

// emittedHandlerNames returns the set of event names the component body emits.
// Handlers with these names are wired through substituteEvents and must not
// also be transferred onto the root node. Every emit, wherever the body
// writes it: one in a population of a node's slot -- a table's `sort`, from
// the heading it draws in its list's header -- was missed by a walk of its
// own, and the call site's handler landed on the root, a scroll that
// declares no such event.
func emittedHandlerNames(stmts []ir.Stmt) map[string]struct{} {
	out := map[string]struct{}{}
	_ = ir.Walk(stmts, func(n ir.Node) error {
		if e, ok := n.(*ir.Emit); ok {
			out[e.Name] = struct{}{}
		}
		return nil
	})
	return out
}

// substituteParams walks stmts replacing every *ir.Ident whose Sym is a
// *ir.Param matched by name in bindings with a clone of the bound
// argument expression.
//
// A field read off a param bound to a struct literal is that field's value:
// copied whole, the literal stood where only one field was read, and a
// ternary in another of its fields was hoisted by NoTernary into a temp
// nothing read (`grow=growOf(style.flex)` beside a `fontWeight=on ? …`).
//
// A parameter of a function written inside stmts -- a lambda's, a handler's
// -- is that function's, whatever it is called: `xs.map(func(n int) => n +
// 1)` in a body whose prop is `n` read the call site's `n`.
func substituteParams(pkg *ir.Package, stmts []ir.Stmt, bindings map[string]ir.Expr) []ir.Stmt {
	if len(bindings) == 0 {
		return stmts
	}
	inner := innerParams(stmts)
	prop := func(id *ir.Ident) bool {
		p, isParam := id.Sym.In(pkg).(*ir.Param)
		return isParam && !inner[p]
	}
	w := newExprWalker(func(e ir.Expr) ir.Expr {
		if sel, ok := e.(*ir.Select); ok {
			if id, ok := sel.Operand.(*ir.Ident); ok {
				if prop(id) {
					if lit, ok := bindings[id.Name].(*ir.StructLit); ok {
						if v := literalFieldRead(pkg, lit, sel.Field); v != nil {
							return deepCloneExpr(v)
						}
					}
				}
			}
		}
		id, ok := e.(*ir.Ident)
		if !ok || !prop(id) {
			return e
		}
		if bound, ok := bindings[id.Name]; ok {
			return deepCloneExpr(bound)
		}
		return e
	})
	return w.stmts(stmts)
}

// innerParams is each parameter of a function written under stmts.
func innerParams(stmts []ir.Stmt) map[*ir.Param]bool {
	out := map[*ir.Param]bool{}
	add := func(fn *ir.Func) {
		if fn != nil {
			for _, p := range fn.Params {
				out[p] = true
			}
		}
	}
	_ = ir.Walk(stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			add(x.Func)
		case *ir.NodeInst:
			for _, h := range x.Handlers {
				add(h.Func)
			}
		case *ir.ErrorBoundary:
			if x.Handler != nil {
				add(x.Handler.Func)
			}
		}
		return nil
	})
	return out
}

// literalFieldRead is what lit holds in field name (ir.StructLit.Field),
// where reading it alone drops nothing with an effect: no spread, and no call
// but a pure one in the fields not read.
func literalFieldRead(pkg *ir.Package, lit *ir.StructLit, name string) ir.Expr {
	if lit.Def.In(pkg) == nil {
		return nil
	}
	for _, f := range lit.Fields {
		if f.Spread {
			return nil
		}
		if f.Name == name {
			continue
		}
		impure := false
		_ = ir.WalkExprs(f.Value, func(x ir.Expr) error {
			if c, ok := x.(*ir.Call); ok && (c.Func.In(pkg) == nil || c.Func.In(pkg).Purity != ir.PurityPure) {
				impure = true
				return ir.SkipAll
			}
			return nil
		})
		if impure {
			return nil
		}
	}
	return lit.Field(name)
}

// substituteSlots replaces every *ir.SlotInst with what the call site supplied.
// The inliner binds a scoped slot's arguments by parameter name, since the body
// it splices has been deep-cloned away from the *ir.Param the populator wrote.
func substituteSlots(pkg *ir.Package, stmts []ir.Stmt, callsite *ir.NodeInst) []ir.Stmt {
	return substituteSlotsCloning(pkg, stmts, callsite, deepCloneStmts)
}

// spliceSlots is substituteSlots for a call site the splice replaces: content
// the body inserts once is moved there rather than copied, since nothing holds
// the call site afterwards.
func spliceSlots(pkg *ir.Package, stmts []ir.Stmt, callsite *ir.NodeInst) []ir.Stmt {
	movable := movableContent(stmts, callsite)
	return substituteSlotsCloning(pkg, stmts, callsite, func(body []ir.Stmt) []ir.Stmt {
		if len(body) > 0 && movable[body[0]] {
			delete(movable, body[0])
			return body
		}
		return deepCloneStmts(body)
	})
}

// movableContent is the first statement of each body callsite supplies that
// stmts inserts exactly once, keyed so the splicer's Clone recognizes it. An
// insertion whose fallback or populations hold another insertion is spliced
// once per use of those, so with one anywhere nothing moves.
func movableContent(stmts []ir.Stmt, callsite *ir.NodeInst) map[ir.Stmt]bool {
	uses := map[ir.Stmt]int{}
	nested := false
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		si, ok := s.(*ir.SlotInst)
		if !ok {
			return true
		}
		if si.Entry == nil {
			if body, _, supplied := ir.SlotBody(si, callsite); supplied && len(body) > 0 {
				uses[body[0]]++
			}
		}
		for _, b := range ir.ViewBlocks(si) {
			ir.WalkView(*b, func(s ir.Stmt) bool {
				_, isSlot := s.(*ir.SlotInst)
				nested = nested || isSlot
				return !nested
			})
		}
		return false
	})
	if nested {
		return nil
	}
	movable := map[ir.Stmt]bool{}
	for first, n := range uses {
		if n == 1 {
			movable[first] = true
		}
	}
	return movable
}

// answerSlotEmptyIn answers the `.empty` a var hoisted out of callsite's body
// asks in its initializer, as substituteSlots does those in the body.
func answerSlotEmptyIn(e ir.Expr, callsite *ir.NodeInst) ir.Expr {
	return ir.SlotSplicer{Clone: deepCloneStmts}.AnswerEmptyIn(e, callsite)
}

func substituteSlotsCloning(pkg *ir.Package, stmts []ir.Stmt, callsite *ir.NodeInst, clone func([]ir.Stmt) []ir.Stmt) []ir.Stmt {
	sp := ir.SlotSplicer{
		Clone: clone,
		Bind: func(body []ir.Stmt, sc *ir.SlotContent, si *ir.SlotInst) []ir.Stmt {
			bindings := make(map[string]ir.Expr, len(sc.Params))
			for i, p := range sc.Params {
				if i < len(si.Args) {
					bindings[p.Name] = si.Args[i]
				}
			}
			return substituteParams(pkg, body, bindings)
		},
	}
	return sp.Substitute(stmts, callsite)
}

// substituteEvents replaces every *ir.Emit whose Name matches a
// user-provided event handler with the handler's body.
func substituteEvents(pkg *ir.Package, stmts []ir.Stmt, handlers []ir.EventHandler) []ir.Stmt {
	return substituteEventsIn(pkg, stmts, handlers, nil)
}

// substituteEventsInFunc is substituteEvents over a function's body. The
// function is the scope its emits are raised in, whose locals and parameters
// a temp is named apart from, but no handler's: a parameter a handler names
// and the emit passes nothing for is not one this function can take.
func substituteEventsInFunc(pkg *ir.Package, fn *ir.Func, handlers []ir.EventHandler) []ir.Stmt {
	return substituteEventsUnder(pkg, fn.Block, handlers, nil, nil, fn)
}

func substituteEventsInInit(pkg *ir.Package, v *ir.Var, handlers []ir.EventHandler) {
	for _, f := range lambdaBodiesIn(&ir.LocalVar{Init: v.Init}) {
		f.Block = substituteEventsInFunc(pkg, f, handlers)
	}
}

// SubstituteEvents is substituteEvents for the optimizer, which splices a
// component's body into its caller as the inliners do and so has to answer
// the body's emits the same way: each is the call site's handler for that
// event, or nothing where the call site handled none.
func SubstituteEvents(pkg *ir.Package, stmts []ir.Stmt, handlers []ir.EventHandler) []ir.Stmt {
	return substituteEvents(pkg, stmts, handlers)
}

// substituteEventsIn carries the event parameter of the handler whose body is
// being walked. A user handler that declared a parameter the wrapper passes no
// argument for is naming that same event, so its references are bound to the
// enclosing parameter rather than left pointing at a parameter that is about
// to be inlined away.
func substituteEventsIn(pkg *ir.Package, stmts []ir.Stmt, handlers []ir.EventHandler, enclosing *ir.Func) []ir.Stmt {
	return substituteEventsUnder(pkg, stmts, handlers, enclosing, nil, enclosing)
}

// substituteEventsUnder is substituteEventsIn carrying the override's own
// event handler whose body is being walked, so a substitution made beneath it
// can record which program-written event it serves. That pairing exists only
// here: after this pass the override's `click()` emit is gone, replaced by the
// program's block, and the handler is left named for the host widget's event.
func substituteEventsUnder(pkg *ir.Package, stmts []ir.Stmt, handlers []ir.EventHandler, enclosing *ir.Func, under *ir.EventHandler, scope *ir.Func) []ir.Stmt {
	byName := map[string]*ir.EventHandler{}
	for i := range handlers {
		h := &handlers[i]
		byName[h.Name] = h
	}
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		if emit, isEmit := s.(*ir.Emit); isEmit {
			h, ok := byName[emit.Name]
			// A binding's write-back is emitted ahead of the event it rides on,
			// and is not an event a test can name. Asked of the handler's own
			// mark rather than of Synthesized: the implicit-state wrapper's
			// forwarding @change is synthesized too, and is the event.
			if under != nil && !slices.Contains(under.ComponentEvents, emit.Name) && !(ok && h != nil && h.WriteBack) {
				under.ComponentEvents = append(under.ComponentEvents, emit.Name)
			}
			if ok && h != nil && h.Func != nil {
				site := declaredNames(stmts, out)
				if scope != nil {
					maps.Copy(site, declaredNames(scope.Block))
				}
				block := freshenHeld(pkg, deepCloneStmts(h.Func.Block), site)
				taken := declaredNames(stmts, out, block)
				if scope != nil {
					// An inner block's temp would shadow an outer one's, and
					// one named like the raising function's parameter would
					// shadow it in its own initializer (`__visible :=
					// __visible`).
					maps.Copy(taken, declaredNames(scope.Block))
					for _, p := range scope.Params {
						taken[p.Name] = true
					}
				}
				// Nor may it take a name the arguments read.
				for _, a := range emit.Args {
					_ = ir.Walk(a.Value, func(n ir.Node) error {
						if id, ok := n.(*ir.Ident); ok {
							taken[id.Name] = true
						}
						return nil
					})
				}
				out = append(out, bindEventParams(pkg, block, h.Func.Params, emit.Args, enclosing, scope, taken)...)
				continue
			}
			// No matching handler — the caller never subscribed to this
			// event, so the emit goes nowhere. Drop it rather than leaving a
			// dangling `emit(...)` for codegen to choke on.
			continue
		}
		switch n := s.(type) {
		case *ir.If, *ir.For, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				*b = substituteEventsUnder(pkg, *b, handlers, enclosing, under, scope)
			}
		case *ir.NodeInst:
			n.Children = substituteEventsUnder(pkg, n.Children, handlers, enclosing, under, scope)
			substituteEventsInPopulations(pkg, n.Slots, handlers, enclosing, under, scope)
			for i := range n.Handlers {
				h := &n.Handlers[i]
				if h.Func == nil {
					continue
				}
				// This handler is the override's subscription to its host
				// widget's event; anything substituted inside it is the
				// program's, so it is what `under` names.
				h.Func.Block = substituteEventsUnder(pkg, h.Func.Block, handlers, h.Func, h, h.Func)
			}
		case *ir.SlotInst:
			n.Children = substituteEventsUnder(pkg, n.Children, handlers, enclosing, under, scope)
			substituteEventsInPopulations(pkg, n.Slots, handlers, enclosing, under, scope)
		case *ir.ErrorBoundary:
			n.Children = substituteEventsUnder(pkg, n.Children, handlers, enclosing, under, scope)
			n.Failed = substituteEventsUnder(pkg, n.Failed, handlers, enclosing, under, scope)
			// The boundary's own handler is the override's code as much as its
			// children are: a window's `boundary(@error(e) { error(e) })`
			// forwards to the window's @error, and the caller's handler for it
			// is what runs -- or nothing, where the caller wrote none.
			if h := n.Handler; h != nil && h.Func != nil {
				h.Func.Block = substituteEventsUnder(pkg, h.Func.Block, handlers, h.Func, under, h.Func)
			}
		case *ir.ContextProvider:
			n.Children = substituteEventsUnder(pkg, n.Children, handlers, enclosing, under, scope)
		case *ir.Assign, *ir.LocalVar, *ir.Return, *ir.CallStmt, *ir.Toggle,
			*ir.Break, *ir.Continue:
			// No child statement list of their own; the lambda walk below is
			// what reaches an emit written inside one of their expressions.
		case *ir.Emit:
			// Emit already handled at top of loop; reaching here means
			// no matching handler — pass-through.
		default:
			panic(fmt.Sprintf("substituteEvents: unhandled %T", n))
		}
		// A lambda is a body too, and every statement can carry one in its
		// expressions -- `h = setInterval(func() { tick() }, d)` is an Assign,
		// which the switch above treats as a leaf. A lambda is also the
		// enclosing scope of its own block: a parameter a user handler names
		// but the emit passes no argument for is the one this lambda receives.
		for _, f := range lambdaBodiesIn(s) {
			f.Block = substituteEventsUnder(pkg, f.Block, handlers, f, under, f)
		}
		out = append(out, s)
	}
	return out
}

// substituteEventsInPopulations reaches the populations a body writes for a
// node's or an insertion's slots. They are that body's own code, and the
// events run before the slots are spliced, so no later walk meets them.
func substituteEventsInPopulations(pkg *ir.Package, slots map[string]*ir.SlotContent, handlers []ir.EventHandler, enclosing *ir.Func, under *ir.EventHandler, scope *ir.Func) {
	for _, sc := range slots {
		if sc != nil {
			sc.Body = substituteEventsUnder(pkg, sc.Body, handlers, enclosing, under, scope)
		}
	}
}

// bindEventParams rebinds references to a user event handler's declared
// params inside `stmts` to the arg expressions the wrapper passed. A param
// the wrapper passed no arg for (the common `@input { @input() }` shape in
// platform .sngl wrappers) keeps referring to itself, and the backend maps
// it to its own event variable by declaration.
func bindEventParams(pkg *ir.Package, stmts []ir.Stmt, params []*ir.Param, args []ir.CallArg, enclosing, scope *ir.Func, taken map[string]bool) []ir.Stmt {
	if len(params) == 0 {
		return stmts
	}
	sealed := sealedScalars(pkg, scope)
	// Keyed by the declaration, not its name: a lambda in the handler may
	// take a parameter of the same name -- `xs.filter(func(e int) => e > 1)`
	// in an `@input(e)` -- and that one is the lambda's.
	type field struct {
		p    *ir.Param
		name string
	}
	bindings := map[*ir.Param]ir.Expr{}
	// A wrapper that has the value but no event carries it as the argument:
	// a platform callback reporting a change it is passed nothing for
	// (Compose's RadioButton onClick, whose value is the option the override
	// looped to) can only name the value. The payloads this applies to hold
	// exactly that one field, so a read of it is the argument itself.
	payloadValues := map[field]ir.Expr{}
	var held []heldField
	for i, p := range params {
		if p == nil || p.Name == "" {
			continue
		}
		if i < len(args) {
			// An argument is a value, evaluated once where the event is
			// raised. The handler is spliced there, and substituting the
			// expression for the parameter read it again at every read --
			// after the handler's own writes (`items[0] = x` and then
			// `got = at`, with `at` bound to `items[i].n`), once per read
			// for an argument that does something (`pick(bump())`), and as
			// the place a write to the parameter stores to (`at = 5` wrote
			// `items[0].n`). So anything but literals and constants
			// (ir.ReadsAlike) is held in a temp declared where the event is
			// raised, and the parameter is that temp, read or written. No
			// reasoning about which reads come before which writes: every
			// target orders a statement's operands its own way, and each such
			// carve-out was a hole.
			v := args[i].Value
			hold := func(base string, v ir.Expr, t *ir.Type) *ir.Ident {
				if t == nil {
					t = v.ExprType()
				}
				sym := &ir.Var{Name: heldName(base, taken), Type: t, Synthesized: true}
				held = append(held, heldField{decl: &ir.LocalVar{Name: sym.Name, Type: t, Init: v, Sym: sym}, ref: sym})
				return &ir.Ident{Name: sym.Name, Type: t, Sym: ir.SymRef(sym)}
			}
			// Named apart from the `__e`s and `__v`s the targets write for
			// themselves (html catches into `__e`).
			base := heldPrefix + strings.TrimPrefix(p.Name, "__")
			lit, isLit := v.(*ir.StructLit)
			// A payload the wrapper builds in place is read field by field,
			// so no target has to declare the struct to take one apart; each
			// field is held as an argument is. One with a spread or an
			// unnamed field is held whole, and so is one the handler writes.
			if isLit && (writesParam(pkg, stmts, p.Name) || slices.ContainsFunc(lit.Fields, func(f ir.FieldInit) bool { return f.Spread || f.Name == "" || f.Value == nil })) {
				isLit = false
			}
			switch {
			case isLit:
				fields := slices.Clone(lit.Fields)
				for fi, f := range fields {
					fv := f.Value
					if !payloadFieldStable(pkg, fv) && !ir.ReadsAlikeBut(fv, sealed) {
						fv = hold(base+"_"+f.Name, fv, nil)
					}
					fields[fi].Value = fv
					payloadValues[field{p, f.Name}] = fv
				}
				whole := *lit
				whole.Fields = fields
				bindings[p] = &whole
			case !ir.ReadsAlikeBut(v, sealed) || writesParam(pkg, stmts, p.Name):
				bindings[p] = hold(base, v, p.Type)
			default:
				bindings[p] = v
			}
			if f, ok := soleFieldGiven(pkg, p.Type, v); ok {
				payloadValues[field{p, f}] = bindings[p]
			}
			continue
		}
		// No matching arg — the wrapper invoked @event() with fewer args
		// than the user handler declared. The parameter names the event the
		// enclosing handler receives, so it becomes that handler's parameter:
		// the wrapper is the one the platform installs, and a reference has
		// to name something the surviving handler declares.
		// By position, as the handler bound it: the enclosing handler's
		// parameter at the same index, or this one appended when it has
		// none there yet.
		target := p
		if enclosing != nil {
			if i < len(enclosing.Params) {
				target = enclosing.Params[i]
			} else if i == len(enclosing.Params) {
				enclosing.Params = append(enclosing.Params, p)
			}
		}
		bindings[p] = &ir.Ident{Name: target.Name, Type: target.Type, Sym: ir.SymRef(target)}
	}
	if len(bindings) == 0 {
		return stmts
	}
	walker := newExprWalker(func(e ir.Expr) ir.Expr {
		if sel, ok := e.(*ir.Select); ok && len(payloadValues) > 0 {
			if id, ok := sel.Operand.(*ir.Ident); ok {
				if p, isParam := id.Sym.In(pkg).(*ir.Param); isParam {
					if v, ok := payloadValues[field{p, sel.Field}]; ok {
						return deepCloneExpr(v)
					}
				}
			}
		}
		id, ok := e.(*ir.Ident)
		if !ok {
			return e
		}
		p, isParam := id.Sym.In(pkg).(*ir.Param)
		if !isParam {
			return e
		}
		if bound, ok := bindings[p]; ok {
			return deepCloneExpr(bound)
		}
		return e
	})
	out := walker.stmts(stmts)
	reads, writes := tempUses(pkg, out)
	var pre []ir.Stmt
	for _, h := range held {
		if reads[h.ref] {
			pre = append(pre, h.decl)
			continue
		}
		pre = append(pre, unreadHeld(h.decl, writes[h.ref])...)
	}
	return append(pre, out...)
}

// sealedScalars is each parameter and local of the function raising an event
// that holds one value from its declaration on: of a scalar type, so no
// reference reaches its contents, and stored to nowhere in the function but
// its own declaration -- a lambda's body included, in any order, and nor is it
// taken by reference. An argument reading only those and constants reads the
// same at the emit and at every later read, whatever the target's operand
// order and whenever a closure runs, so it is substituted rather than held --
// a write-back's `name = v`.
//
// "The spliced handler cannot name it" is not enough: a closure the raising
// function made can write the local when the handler calls it
// (`hook = func() { k = 99 }; pick(k)` with `@pick(at) { hook(); got = at }`),
// and a closure the handler keeps reads its parameter after the raising
// function wrote the local (`pick(k); k = 99` with
// `@pick(at) { later = func() => at }`).
func sealedScalars(pkg *ir.Package, enclosing *ir.Func) map[ir.Symbol]bool {
	if enclosing == nil {
		return nil
	}
	out := map[ir.Symbol]bool{}
	scalar := func(t *ir.Type) bool {
		if t == nil {
			return false
		}
		switch t.Kind {
		case ir.TypeBool, ir.TypeInt, ir.TypeFloat, ir.TypeString, ir.TypeUnit:
			return true
		case ir.TypeEnum:
			return ir.PayloadEnum(pkg, t) == nil
		}
		return false
	}
	for _, p := range enclosing.Params {
		if p != nil && scalar(p.Type) {
			out[p] = true
		}
	}
	stored := map[ir.Symbol]bool{}
	store := func(target ir.Expr) {
		if id, ok := rootIdent(target).(*ir.Ident); ok && !id.Sym.IsNil() {
			stored[id.Sym.In(pkg)] = true
		}
	}
	_ = ir.Walk(enclosing.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil && scalar(x.Type) {
				out[x.Sym] = true
			}
		case *ir.Assign:
			store(x.Target)
		case *ir.Toggle:
			store(x.Target)
		case *ir.Unary:
			if x.Op == ast.UnaryAddr {
				store(x.Operand)
			}
		}
		return nil
	})
	for sym := range stored {
		delete(out, sym)
	}
	return out
}

// unreadHeld is what a held argument nothing reads becomes. One that does
// something is still evaluated, once, and a parameter the handler only writes
// still needs the temp it writes: a bare call is a statement of its own, and
// anything else is declared and read back into itself, since Go refuses a
// local nothing reads. A pure one is dropped.
func unreadHeld(decl *ir.LocalVar, written bool) []ir.Stmt {
	if !written && !ir.HasEffects(decl.Init) {
		return nil
	}
	if c, ok := decl.Init.(*ir.Call); ok && !written {
		return []ir.Stmt{&ir.CallStmt{Call: c}}
	}
	ref := &ir.Ident{Name: decl.Sym.Name, Type: decl.Sym.Type, Sym: ir.SymRef(decl.Sym)}
	return []ir.Stmt{decl, &ir.Assign{Target: ref, Value: deepCloneExpr(ref)}}
}

// heldPrefix names the temps bindEventParams holds arguments in.
const heldPrefix = "__held_"

// passPruneHeld runs pruneHeld once more after the passes that may still drop
// a read of a held argument: one copied into a branch the build folds away,
// or into a handler a later pass rewrites.
var passPruneHeld = pass{
	name:    "PruneHeld",
	enabled: func(Features) bool { return true },
	apply: func(pkg *ir.Package, _ Features, _ Options) error {
		pruneHeld(pkg)
		return nil
	},
}

// pruneHeld settles each held argument a later splice stopped reading. A
// handler forwarding its parameter (`@error(e) { error(e) }`) holds it and
// raises the temp; when that raise is in turn spliced with a handler that
// ignores its parameter, the temp is read by nothing, and Go refuses it.
//
// It looks in the rest of the temp's own block only, which assumes no pass
// between InlinePure and PruneHeld moves part of a handler's block into
// another function; none does today (passInstanceEvents moves whole handler
// bodies, passReactivity inserts calls).
//
// Uses are found by name in what follows the declaration in its block, not by
// symbol: a body spliced at several call sites shares one symbol between its
// copies, and one copy's read would keep every copy's declaration. A held
// name is unique where it is declared (heldName), so a name in the rest of
// the block is this temp's.
func pruneHeld(root any) {
	ir.RewriteBlocks(root, func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		changed := false
		for i, s := range stmts {
			lv, ok := s.(*ir.LocalVar)
			if !ok || lv.Sym == nil || !lv.Sym.Synthesized || !strings.HasPrefix(lv.Name, heldPrefix) {
				out = append(out, s)
				continue
			}
			read, written := nameUses(stmts[i+1:], lv.Name)
			if read {
				out = append(out, s)
				continue
			}
			out = append(out, unreadHeld(lv, written)...)
			changed = true
		}
		if !changed {
			return stmts
		}
		return out
	})
}

// nameUses reports whether stmts read the local name, and whether they store
// to it with a plain `=`.
func nameUses(stmts []ir.Stmt, name string) (read, written bool) {
	stores := map[*ir.Ident]bool{}
	_ = ir.Walk(stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok && id.Name == name && x.Op == ast.AssignSet {
				stores[id] = true
				written = true
			}
		case *ir.Ident:
			if x.Name == name && !stores[x] {
				read = true
			}
		}
		return nil
	})
	return read, written
}

// writesParam reports whether the handler block stmts assigns its parameter
// name, or a field or element of it.
func writesParam(pkg *ir.Package, stmts []ir.Stmt, name string) bool {
	found := false
	_ = ir.Walk(stmts, func(n ir.Node) error {
		var target ir.Expr
		switch x := n.(type) {
		case *ir.Assign:
			target = x.Target
		case *ir.Toggle:
			target = x.Target
		default:
			return nil
		}
		if id, ok := rootIdent(target).(*ir.Ident); ok && id.Name == name {
			if _, isParam := id.Sym.In(pkg).(*ir.Param); isParam {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	return found
}

// rootIdent is the name a place is a field or element of, or the place.
func rootIdent(e ir.Expr) ir.Expr {
	for {
		switch x := e.(type) {
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		default:
			return e
		}
	}
}

// tempUses is each variable stmts reads, and each it only stores to: the
// target of a plain `=` is a store, everything else a read.
func tempUses(pkg *ir.Package, root any) (reads, writes map[*ir.Var]bool) {
	reads, writes = map[*ir.Var]bool{}, map[*ir.Var]bool{}
	stores := map[*ir.Ident]bool{}
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Assign:
			if id, ok := x.Target.(*ir.Ident); ok && x.Op == ast.AssignSet {
				stores[id] = true
				if v, ok := id.Sym.In(pkg).(*ir.Var); ok {
					writes[v] = true
				}
			}
		case *ir.Ident:
			if v, ok := x.Sym.In(pkg).(*ir.Var); ok && !stores[x] {
				reads[v] = true
			}
		}
		return nil
	})
	return reads, writes
}

// declaredNames is every name a local declares in the blocks given: what a
// temp bindEventParams declares beside them must not be called.
func declaredNames(blocks ...[]ir.Stmt) map[string]bool {
	out := map[string]bool{}
	for _, b := range blocks {
		_ = ir.Walk(b, func(n ir.Node) error {
			if lv, ok := n.(*ir.LocalVar); ok {
				out[lv.Name] = true
			}
			return nil
		})
	}
	return out
}

// heldName is base, or base with the first number that makes it a name taken
// does not hold, which it then holds: two raises in one block each hold their
// argument.
func heldName(base string, taken map[string]bool) string {
	name := base
	for i := 1; taken[name]; i++ {
		name = base + strconv.Itoa(i)
	}
	if taken != nil {
		taken[name] = true
	}
	return name
}

// freshenHeld renames each held temp a handler's block already declares, from
// a raise spliced into it earlier, whose name the site it is spliced into
// declares too: a query's `@load` writing its own `value` and a handler
// writing its component's `value` each held one `__held_value`, and Go
// refused the second `:=` (`cmd/sngl/testdata/query_option_answer_runs.txt`).
func freshenHeld(pkg *ir.Package, block []ir.Stmt, site map[string]bool) []ir.Stmt {
	taken := maps.Clone(site)
	maps.Copy(taken, declaredNames(block))
	renames := map[ir.Symbol]string{}
	symRenames := map[ir.Symbol]ir.Symbol{}
	_ = ir.Walk(block, func(n ir.Node) error {
		lv, ok := n.(*ir.LocalVar)
		if !ok || lv.Sym == nil || !lv.Sym.Synthesized || !strings.HasPrefix(lv.Name, heldPrefix) || !site[lv.Name] {
			return nil
		}
		fresh := cloneVarShallow(lv.Sym)
		fresh.Name = heldName(lv.Name, taken)
		renames[lv.Sym] = fresh.Name
		symRenames[lv.Sym] = fresh
		lv.Name, lv.Sym = fresh.Name, fresh
		return nil
	})
	if len(renames) == 0 {
		return block
	}
	return renameIdents(pkg, block, renames, symRenames)
}

// heldField is an argument or a payload field evaluated once into a temp,
// declared only if the handler reads it.
type heldField struct {
	decl *ir.LocalVar
	ref  *ir.Var
}

// payloadFieldStable reports whether a payload field reads the same wherever
// the handler reads it: what ir.ReadsAlike says is, or the temp injectBind
// already held it in. A source payload cannot name a synthesized var, so the
// only one to reach here is that temp.
func payloadFieldStable(pkg *ir.Package, e ir.Expr) bool {
	if id, ok := e.(*ir.Ident); ok {
		if sym, ok := id.Sym.In(pkg).(*ir.Var); ok && sym.Synthesized {
			return true
		}
	}
	return ir.ReadsAlike(e)
}

// soleFieldGiven reports the one field of the event payload p declares, when
// arg is that field's value rather than the payload. A payload of one field
// and a value of that field's type are the same information, and a wrapper
// with no event to pass has only the second — so the handler's read of the
// field resolves to it. Anything else (a payload passed as itself, a payload
// of more than one field) is left to the ordinary parameter binding.
func soleFieldGiven(pkg *ir.Package, payload *ir.Type, arg ir.Expr) (string, bool) {
	if payload == nil || payload.Kind != ir.TypeStruct || arg == nil {
		return "", false
	}
	sd, ok := payload.Decl.In(pkg).(*ir.StructDef)
	if !ok || len(sd.Fields) != 1 {
		return "", false
	}
	at := arg.ExprType()
	if at == nil || at.Kind == ir.TypeStruct {
		return "", false
	}
	return sd.Fields[0].Name, true
}

// propLambdas are the lambdas a node's arguments carry. A prop declared with a
// func type takes one, and its body is code written in the component the call
// site belongs to — so a walk over that component's statements has to reach it
// or the body is invisible to every rewrite the walk performs.
func propLambdas(n *ir.NodeInst) []*ir.Func {
	var out []*ir.Func
	for _, p := range n.Props {
		if lam, ok := p.Value.(*ir.Lambda); ok && lam.Func != nil {
			out = append(out, lam.Func)
		}
	}
	return out
}

// lambdaBodiesIn reports the lambdas one statement holds in its own
// expressions -- a prop's value, a call's argument, an assignment's right-hand
// side -- and stops at the first nested statement, so it never enters a body
// the caller's own descent is about to walk.
//
// Outermost only, for the same reason: a lambda written inside another is
// reached by recursing through the outer one's block, and visiting it here as
// well would substitute into it twice.
func lambdaBodiesIn(s ir.Stmt) []*ir.Func {
	var out []*ir.Func
	root := true
	_ = ir.Walk(s, func(n ir.Node) error {
		if root {
			root = false
			return nil
		}
		if _, isStmt := n.(ir.Stmt); isStmt {
			return ir.SkipDir
		}
		if lam, ok := n.(*ir.Lambda); ok {
			if lam.Func != nil {
				out = append(out, lam.Func)
			}
			return ir.SkipDir
		}
		return nil
	})
	return out
}

// deepCloneStmts produces a deep copy of stmts so substitution mutations
// don't leak across multiple call sites of the same component.
func deepCloneStmts(stmts []ir.Stmt) []ir.Stmt {
	out := make([]ir.Stmt, len(stmts))
	for i, s := range stmts {
		out[i] = deepCloneStmt(s)
	}
	return out
}

func deepCloneStmt(s ir.Stmt) ir.Stmt {
	switch n := s.(type) {
	case *ir.NodeInst:
		clone := *n
		clone.Children = deepCloneStmts(n.Children)
		clone.Slots = deepCloneSlots(n.Slots)
		clone.Handlers = make([]ir.EventHandler, len(n.Handlers))
		for i, h := range n.Handlers {
			hc := h
			if h.Func != nil {
				fc := *h.Func
				fc.Block = deepCloneStmts(h.Func.Block)
				hc.Func = &fc
			}
			clone.Handlers[i] = hc
		}
		clone.Props = make([]ir.Arg, len(n.Props))
		for i, p := range n.Props {
			pc := p
			pc.Value = deepCloneExpr(p.Value)
			clone.Props[i] = pc
		}
		// A binding's target is renamed with the rest of the copy, so a copy
		// sharing it renamed every other copy's too: two instances of one
		// body bound one `:value=fruit`, and the second named a var the
		// first had renamed away.
		if n.Bindings != nil {
			clone.Bindings = make([]ir.PropBinding, len(n.Bindings))
			for i, b := range n.Bindings {
				b.Target = deepCloneExpr(b.Target)
				clone.Bindings[i] = b
			}
		}
		clone.Key = deepCloneExpr(n.Key)
		clone.Ref = deepCloneExpr(n.Ref)
		return &clone
	case *ir.If:
		clone := *n
		clone.Cond = deepCloneExpr(n.Cond)
		clone.Body = deepCloneStmts(n.Body)
		clone.Else = deepCloneStmts(n.Else)
		return &clone
	case *ir.Match:
		clone := *n
		clone.MatchArms = deepCloneMatchArms(n.MatchArms, func(a *ir.MatchArm) { a.Body = deepCloneStmts(a.Body) })
		return &clone
	case *ir.For:
		clone := *n
		clone.Iter = deepCloneExpr(n.Iter)
		clone.Body = deepCloneStmts(n.Body)
		clone.Else = deepCloneStmts(n.Else)
		return &clone
	case *ir.SlotInst:
		clone := *n
		clone.Args = make([]ir.Expr, len(n.Args))
		for i, a := range n.Args {
			clone.Args[i] = deepCloneExpr(a)
		}
		clone.Children = deepCloneStmts(n.Children)
		clone.Slots = deepCloneSlots(n.Slots)
		return &clone
	case *ir.Emit:
		clone := *n
		clone.Args = append([]ir.CallArg{}, n.Args...)
		for i := range clone.Args {
			clone.Args[i].Value = deepCloneExpr(clone.Args[i].Value)
		}
		return &clone
	case *ir.Assign:
		clone := *n
		clone.Target = deepCloneExpr(n.Target)
		clone.Value = deepCloneExpr(n.Value)
		return &clone
	case *ir.CallStmt:
		clone := *n
		if n.Call != nil {
			cc, ok := deepCloneExpr(n.Call).(*ir.Call)
			if ok {
				clone.Call = cc
			}
		}
		return &clone
	case *ir.LocalVar:
		clone := *n
		clone.Init = deepCloneExpr(n.Init)
		return &clone
	case *ir.Return:
		clone := *n
		clone.Value = deepCloneExpr(n.Value)
		return &clone
	case *ir.Toggle:
		clone := *n
		clone.Target = deepCloneExpr(n.Target)
		return &clone
	case *ir.ErrorBoundary:
		clone := *n
		clone.Children = deepCloneStmts(n.Children)
		clone.Failed = deepCloneStmts(n.Failed)
		// The handler is the boundary's own code, rewritten per clone like its
		// children -- a window's `boundary(@error(e) { error(e) })` forwards to
		// the @error its call site wrote. Shared, every window rendered the
		// first one's.
		if h := n.Handler; h != nil {
			hc := *h
			if h.Func != nil {
				fc := *h.Func
				fc.Block = deepCloneStmts(h.Func.Block)
				hc.Func = &fc
			}
			clone.Handler = &hc
			ir.RepointHandler(clone.Children, h, &hc)
			ir.RepointHandler(clone.Failed, h, &hc)
		}
		return &clone
	case *ir.ContextProvider:
		clone := *n
		clone.Value = deepCloneExpr(n.Value)
		clone.Children = deepCloneStmts(n.Children)
		return &clone
	case *ir.Break:
		clone := *n
		return &clone
	case *ir.Continue:
		clone := *n
		return &clone
	}
	panic(fmt.Sprintf("deepCloneStmt: unhandled %T", s))
}

// deepCloneMatchArms copies a match's subject and arms, each arm's patterns
// copied and what it does handed to own to copy.
func deepCloneMatchArms(m ir.MatchArms, own func(*ir.MatchArm)) ir.MatchArms {
	out := m
	out.Subject = deepCloneExpr(m.Subject)
	out.Arms = make([]*ir.MatchArm, len(m.Arms))
	for i, arm := range m.Arms {
		a := *arm
		a.Patterns = make([]ir.Expr, len(arm.Patterns))
		for j, p := range arm.Patterns {
			a.Patterns[j] = deepCloneExpr(p)
		}
		own(&a)
		out.Arms[i] = &a
	}
	return out
}

// deepCloneExpr is the expression analog of deepCloneStmt.
func deepCloneExpr(e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	switch n := e.(type) {
	case *ir.Ident:
		clone := *n
		return &clone
	case *ir.Literal:
		if ir.SharedLiteral(n) {
			return n
		}
		clone := *n
		return &clone
	case *ir.Binary:
		clone := *n
		clone.Left = deepCloneExpr(n.Left)
		clone.Right = deepCloneExpr(n.Right)
		return &clone
	case *ir.Unary:
		clone := *n
		clone.Operand = deepCloneExpr(n.Operand)
		return &clone
	case *ir.Ternary:
		clone := *n
		clone.Cond = deepCloneExpr(n.Cond)
		clone.Then = deepCloneExpr(n.Then)
		clone.Else = deepCloneExpr(n.Else)
		return &clone
	case *ir.MatchExpr:
		clone := *n
		clone.MatchArms = deepCloneMatchArms(n.MatchArms, func(a *ir.MatchArm) { a.Value = deepCloneExpr(a.Value) })
		return &clone
	case *ir.Select:
		clone := *n
		clone.Operand = deepCloneExpr(n.Operand)
		return &clone
	case *ir.Index:
		clone := *n
		clone.Operand = deepCloneExpr(n.Operand)
		clone.Idx = deepCloneExpr(n.Idx)
		return &clone
	case *ir.Call:
		clone := *n
		clone.Receiver = deepCloneExpr(n.Receiver)
		clone.Callee = deepCloneExpr(n.Callee)
		clone.Args = append([]ir.CallArg{}, n.Args...)
		for i := range clone.Args {
			clone.Args[i].Value = deepCloneExpr(clone.Args[i].Value)
		}
		return &clone
	case *ir.Conversion:
		clone := *n
		clone.Operand = deepCloneExpr(n.Operand)
		return &clone
	case *ir.CConvert:
		clone := *n
		clone.Operand = deepCloneExpr(n.Operand)
		return &clone
	case *ir.StructLit:
		clone := *n
		clone.Fields = append([]ir.FieldInit{}, n.Fields...)
		for i := range clone.Fields {
			clone.Fields[i].Value = deepCloneExpr(clone.Fields[i].Value)
		}
		return &clone
	case *ir.ListLit:
		clone := *n
		clone.Elems = append([]ir.Expr{}, n.Elems...)
		for i := range clone.Elems {
			clone.Elems[i] = deepCloneExpr(clone.Elems[i])
		}
		return &clone
	case *ir.MapLitIR:
		clone := *n
		clone.Entries = append([]ir.MapEntry{}, n.Entries...)
		for i := range clone.Entries {
			clone.Entries[i].Key = deepCloneExpr(clone.Entries[i].Key)
			clone.Entries[i].Value = deepCloneExpr(clone.Entries[i].Value)
		}
		return &clone
	case *ir.Spread:
		clone := *n
		clone.Operand = deepCloneExpr(n.Operand)
		return &clone
	case *ir.ContextRead:
		clone := *n
		return &clone
	case *ir.SlotEmpty:
		clone := *n
		return &clone
	case *ir.Lambda:
		clone := *n
		if n.Func != nil {
			fc := *n.Func
			fc.Block = deepCloneStmts(n.Func.Block)
			clone.Func = &fc
		}
		return &clone
	case *ir.Closure:
		clone := *n
		if n.State != nil {
			s := deepCloneExpr(n.State).(*ir.StructLit)
			clone.State = s
		}
		return &clone
	}
	panic(fmt.Sprintf("deepCloneExpr: unhandled %T", e))
}

// exprWalker applies a transform to every expression reachable from a
// statement tree. Used for parameter and context substitution.
//
// It is ir.Rewrite with one rule of its own: an expression the transform
// replaces is not descended into. What is substituted in is already-checked
// code from another scope -- a bound argument, a hidden state read -- and
// walking it would apply the same substitution to names that were never the
// callee's to bind.
//
// It used to be a second copy of the traversal, and drifted from the first in
// both directions: it reached NodeInst.Slots, which the context pass's copy
// did not, and it stopped at ErrorBoundary.Handler, which nothing did.
type exprWalker struct {
	transform func(ir.Expr) ir.Expr
}

func newExprWalker(transform func(ir.Expr) ir.Expr) *exprWalker {
	return &exprWalker{transform: transform}
}

func (w *exprWalker) visit(n ir.Node) (ir.Node, error) {
	e, isExpr := n.(ir.Expr)
	if !isExpr {
		return n, nil
	}
	if out := w.transform(e); out != e {
		return out, ir.SkipDir
	}
	return n, nil
}

// expr transforms e and its subexpressions, returning the replacement. A bare
// expression is its own root, and ir.Rewrite cannot write a replacement back
// into a root it was handed by value -- so the root is transformed here and
// the walk only descends.
func (w *exprWalker) expr(e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	if out := w.transform(e); out != e {
		return out
	}
	root := true
	_ = ir.Rewrite(e, func(n ir.Node) (ir.Node, error) {
		if root {
			root = false // already transformed above; do not run it twice
			return n, nil
		}
		return w.visit(n)
	})
	return e
}

func (w *exprWalker) stmts(stmts []ir.Stmt) []ir.Stmt {
	_ = ir.Rewrite(stmts, w.visit)
	return stmts
}

// deepCloneSlots copies each population. Shallow-copying the map would alias
// each SlotContent across call sites, so the first instance's renames would
// land on all of them.
func deepCloneSlots(slots map[string]*ir.SlotContent) map[string]*ir.SlotContent {
	if slots == nil {
		return nil
	}
	out := make(map[string]*ir.SlotContent, len(slots))
	for name, sc := range slots {
		out[name] = &ir.SlotContent{
			Params: slices.Clone(sc.Params),
			Body:   deepCloneStmts(sc.Body),
		}
	}
	return out
}

// callsiteNames is every name the code a call site wrote reads from outside
// it: its handlers' bodies and the content it hands the component's slots,
// which are spliced into the component's body where its own names are in
// scope. A name the code declares for itself -- a handler's parameter, a
// lambda's, a population's, a local -- is its own and shadows nothing, but
// for a handler's locals, which an emit's arguments are substituted beside.
func callsiteNames(pkg *ir.Package, callsite *ir.NodeInst) map[string]bool {
	var roots []any
	own := map[ir.Symbol]bool{}
	for _, h := range callsite.Handlers {
		if h.Func != nil {
			for _, p := range h.Func.Params {
				own[p] = true
			}
			roots = append(roots, h.Func.Block)
		}
	}
	roots = append(roots, callsite.Children)
	for _, a := range callsite.Props {
		if a.Value != nil {
			roots = append(roots, a.Value)
		}
	}
	for _, name := range ir.SlotNames(callsite.Slots) {
		if sc := callsite.Slots[name]; sc != nil {
			for _, p := range sc.Params {
				own[p] = true
			}
			roots = append(roots, sc.Body)
		}
	}
	for _, root := range roots {
		_ = ir.Walk(root, func(n ir.Node) error {
			switch v := n.(type) {
			case *ir.Lambda:
				if v.Func != nil {
					for _, p := range v.Func.Params {
						own[p] = true
					}
				}
			case *ir.LocalVar:
				if v.Sym != nil {
					own[v.Sym] = true
				}
			case *ir.NodeInst:
				for _, h := range v.Handlers {
					if h.Func != nil {
						for _, p := range h.Func.Params {
							own[p] = true
						}
					}
				}
			}
			return nil
		})
	}
	names := map[string]bool{}
	for _, root := range roots {
		_ = ir.WalkExprs(root, func(e ir.Expr) error {
			if id, ok := e.(*ir.Ident); ok && !own[id.Sym.In(pkg)] {
				names[id.Name] = true
			}
			return nil
		})
	}
	// A local a handler declares is its own, but the handler's block is
	// spliced where the body's emit stood, and the emit's arguments -- a
	// body's parameter among them -- are substituted into it: a window's
	// `@key(k) { key(k) }` given `@key(name) { var k = keyFor(name) }` read
	// `var k = keyFor(k)`.
	for _, h := range callsite.Handlers {
		if h.Func == nil {
			continue
		}
		_ = ir.Walk(h.Func.Block, func(n ir.Node) error {
			if v, ok := n.(*ir.LocalVar); ok {
				names[v.Name] = true
			}
			return nil
		})
	}
	return names
}

// freshenShadowingParams renames each parameter of a handler or lambda in
// body, and each local it declares, whose name is in taken, and repoints its
// reads. A platform override's
// `onCheckedChange = func(on) { checked = on; change(on) }` has the call
// site's `@change { on = !on }` spliced in for `change(on)`: left alone, the
// two `on`s are one name in every target that spells a local bare -- a
// Kotlin lambda parameter captured the component's `var on` -- and the
// body's is the one renamed, since the call site's is the program's. A local
// is the same collision: `async.query`'s `match var got = r` beside a
// `:value=got` the call site bound wrote `got = got` on html, fyne and gtk4
// once the query was spliced into a component they build at run time
// (`cmd/sngl/testdata/spliced_local_shadows_runs.txt`).
func freshenShadowingParams(pkg *ir.Package, body []ir.Stmt, taken map[string]bool, names renamer) []ir.Stmt {
	renames := map[ir.Symbol]string{}
	symRenames := map[ir.Symbol]ir.Symbol{}
	_ = ir.Walk(body, func(n ir.Node) error {
		switch v := n.(type) {
		case *ir.NodeInst:
			for i := range v.Handlers {
				freshenParams(v.Handlers[i].Func, taken, names, renames, symRenames)
			}
		case *ir.Lambda:
			freshenParams(v.Func, taken, names, renames, symRenames)
		case *ir.LocalVar:
			if v.Sym == nil || !taken[v.Name] {
				break
			}
			fresh := cloneVarShallow(v.Sym)
			fresh.Name = names.next(v.Name, "l")
			renames[v.Sym] = fresh.Name
			symRenames[v.Sym] = fresh
			v.Name, v.Sym = fresh.Name, fresh
		}
		return nil
	})
	return renameIdents(pkg, body, renames, symRenames)
}

// freshenParams renames each of fn's parameters whose name is in taken,
// recording the rename for renameIdents.
func freshenParams(fn *ir.Func, taken map[string]bool, names renamer, renames map[ir.Symbol]string, symRenames map[ir.Symbol]ir.Symbol) {
	if fn == nil {
		return
	}
	var params []*ir.Param
	for i, p := range fn.Params {
		if p == nil || p.Receiver || !taken[p.Name] {
			continue
		}
		if params == nil {
			params = append([]*ir.Param{}, fn.Params...)
		}
		q := *p
		q.Name = names.next(p.Name, "p")
		params[i] = &q
		renames[p] = q.Name
		symRenames[p] = &q
	}
	if params != nil {
		fn.Params = params
	}
}

// freshenMethodParams is freshenShadowingParams for a method a splice hoists
// onto its owner, its own parameters included. A trigger keeps its
// parameters, which name the event's.
func freshenMethodParams(pkg *ir.Package, fn *ir.Func, taken map[string]bool, names renamer) {
	if fn.Trigger == "" {
		renames := map[ir.Symbol]string{}
		symRenames := map[ir.Symbol]ir.Symbol{}
		freshenParams(fn, taken, names, renames, symRenames)
		fn.Block = renameIdents(pkg, fn.Block, renames, symRenames)
	}
	fn.Block = freshenShadowingParams(pkg, fn.Block, taken, names)
}

// freshNodeHandles gives each node in a spliced copy of a body a handle of its
// own, recorded in renames for the reads of it. Shared, two splices of one
// override held one `#cal`, and its own effect's read of it could not say
// which copy it meant (uniqueNodeIDs). The handle a wrapper of passImplicitState
// carries for the node it moved (Wraps) is one too: shared, two splices of a
// component calling `ask.refresh()` on its query held one `#ask`, and the call
// could not say which copy's refresh it meant.
func freshNodeHandles(body []ir.Stmt, renames map[ir.Symbol]ir.Symbol) {
	fresh := func(h *ir.Var) *ir.Var {
		f, ok := renames[h].(*ir.Var)
		if !ok {
			f = cloneVarShallow(h)
			renames[h] = f
		}
		return f
	}
	_ = ir.Walk(body, func(node ir.Node) error {
		n, ok := node.(*ir.NodeInst)
		if !ok {
			return nil
		}
		if n.Handle != nil {
			n.Handle = fresh(n.Handle)
		}
		if n.Wraps != nil {
			n.Wraps = fresh(n.Wraps)
		}
		return nil
	})
}

// decidedBranch is the branch an `if` on a bool literal takes, where that
// branch can stand in the `if`'s place: one declaring no local of its own,
// which would then share the enclosing block's scope, and an `if` that is
// neither a catch block nor the root of a spliced instance.
func decidedBranch(n *ir.If) ([]ir.Stmt, bool) {
	lit, ok := n.Cond.(*ir.Literal)
	if !ok || lit.Type != ir.TypBool || n.Guarded() || n.FromTernary || len(n.Instances) > 0 {
		return nil, false
	}
	taken := n.Else
	if lit.Value == "true" {
		taken = n.Body
	}
	for _, s := range taken {
		if _, ok := s.(*ir.LocalVar); ok {
			return nil, false
		}
	}
	return taken, true
}

// dropEmptyLoops replaces each `for` over an empty list literal with its
// `else`, and reads the length of a list literal as its count: a slot the call
// site left unpopulated is the empty list, and one it populated a literal of
// the records it wrote. A body walking it -- a window's menu -- otherwise kept
// a loop over nothing in every program that writes none, and a body asking
// whether it holds any -- the bar a window draws for its menu -- asked a
// question of state the records' handlers write, which reactivity cannot
// answer without the handler holding itself.
func dropEmptyLoops(pkg *ir.Package, body []ir.Stmt) []ir.Stmt {
	_ = ir.RewriteExprs(body, func(e ir.Expr) (ir.Expr, error) {
		c, ok := e.(*ir.Call)
		if !ok || c.Func.In(pkg) == nil || c.Func.In(pkg).Intrinsic != "list.length" || len(c.Args) != 1 {
			return e, nil
		}
		l, ok := c.Args[0].Value.(*ir.ListLit)
		if !ok || slices.ContainsFunc(l.Elems, func(x ir.Expr) bool { _, spread := x.(*ir.Spread); return spread }) {
			return e, nil
		}
		return &ir.Literal{Type: ir.TypInt, Value: strconv.Itoa(len(l.Elems))}, nil
	})
	return ir.RewriteBlocks(body, func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		for _, s := range stmts {
			switch x := s.(type) {
			case *ir.For:
				if l, ok := x.Iter.(*ir.ListLit); ok && len(l.Elems) == 0 {
					out = append(out, x.Else...)
					continue
				}
			case *ir.If:
				// What the window's bar is drawn under, `canGoBack || n > 0`,
				// is settled here where the call site wrote literals, as
				// reactivity reads it, rather than by the fold after: an
				// element it built for a branch the fold then dropped was
				// numbered and updated all the same.
				if b, ok := literalCondition(x.Cond); ok && x.Catch == nil && x.Finally == nil {
					if b {
						out = append(out, x.Body...)
					} else {
						out = append(out, x.Else...)
					}
					continue
				}
			}
			out = append(out, s)
		}
		return out
	})
}

// literalCondition is the value of a condition its literals settle,
// `false || 0 > 0` or `canGoBack || 2 > 0`, where they do.
func literalCondition(e ir.Expr) (bool, bool) {
	switch x := e.(type) {
	case *ir.Literal:
		if x.Type != nil && x.Type.Kind == ir.TypeBool {
			return x.Value == "true", true
		}
	case *ir.Unary:
		if v, ok := literalCondition(x.Operand); ok && x.Op == ast.UnaryNot {
			return !v, true
		}
	case *ir.Binary:
		switch x.Op {
		case ast.BinOr, ast.BinAnd:
			// A literal side that decides it decides it whatever the other
			// says: `canGoBack || true`.
			l, lok := literalCondition(x.Left)
			r, rok := literalCondition(x.Right)
			decides := x.Op == ast.BinOr
			if lok && l == decides || rok && r == decides {
				return decides, true
			}
			if !lok || !rok {
				return false, false
			}
			if x.Op == ast.BinOr {
				return l || r, true
			}
			return l && r, true
		case ast.BinGt, ast.BinLt, ast.BinGte, ast.BinLte, ast.BinEq, ast.BinNeq:
			l, lok := literalInt(x.Left)
			r, rok := literalInt(x.Right)
			if !lok || !rok {
				return false, false
			}
			switch x.Op {
			case ast.BinGt:
				return l > r, true
			case ast.BinLt:
				return l < r, true
			case ast.BinGte:
				return l >= r, true
			case ast.BinLte:
				return l <= r, true
			case ast.BinEq:
				return l == r, true
			}
			return l != r, true
		}
	}
	return false, false
}

func literalInt(e ir.Expr) (int, bool) {
	lit, ok := e.(*ir.Literal)
	if !ok || lit.Type == nil || lit.Type.Kind != ir.TypeInt {
		return 0, false
	}
	n, err := strconv.Atoi(lit.Value)
	return n, err == nil
}

// ownMethods is how many of c's funcs are its own methods rather than
// overrides of its events (Func.Trigger), which a splice copies onto its
// owner (copyTriggers) and so leave c as substitutable as it was.
func ownMethods(c *ir.Component) int {
	n := 0
	for _, fn := range c.Funcs {
		if fn.Trigger == "" {
			n++
		}
	}
	return n
}

// copyTriggers copies each trigger of comp onto the owner being walked, one
// per call site as its vars are, and records the copy in symRenames so a
// test's call of the trigger is pointed at it. The splice substitutes into
// the copies as it does into the body.
func (st *inlinePureState) copyTriggers(comp *ir.Component, typeArgs map[string]*ir.Type, symRenames map[ir.Symbol]ir.Symbol) []*ir.Func {
	if st.hoistFuncs == nil {
		return nil
	}
	var out []*ir.Func
	for _, f := range comp.Funcs {
		if f.Trigger == "" {
			continue
		}
		clone := spliceCopy(f, typeArgs)
		clone.Name = st.names.next(f.Name, "inst")
		clone.Lowered.CopyOf = f
		if !st.hoistMethods {
			dropReceiver(clone)
		}
		symRenames[f] = clone
		*st.hoistFuncs = append(*st.hoistFuncs, clone)
		out = append(out, clone)
	}
	return out
}

// spliceCopy is a component method's copy for one splice, at the type
// arguments the call site bound. The method's own parameters stay; the
// component's the call bound are bound, and left on the copy the
// monomorphizer took it for a generic nothing called at bound types and kept
// its generic callees erased.
func spliceCopy(f *ir.Func, typeArgs map[string]*ir.Type) *ir.Func {
	if typeArgs == nil {
		clone := cloneFuncShallow(f)
		clone.Block = deepCloneStmts(f.Block)
		return clone
	}
	clone := ir.InstantiateFunc(f, typeArgs)
	clone.TypeParams = f.TypeParams
	clone.RecvTypeParams = slices.DeleteFunc(slices.Clone(f.RecvTypeParams), func(tp ir.TypeParam) bool {
		_, bound := typeArgs[tp.Name]
		return bound
	})
	return clone
}

// unshadowed is bindings without the props fn's parameters shadow: a
// method's parameter of a prop's name is the method's, as select's trigger
// takes the `value` it is to choose.
func unshadowed(fn *ir.Func, bindings map[string]ir.Expr) map[string]ir.Expr {
	var out map[string]ir.Expr
	for _, p := range fn.Params {
		if _, ok := bindings[p.Name]; ok && !p.Receiver {
			if out == nil {
				out = maps.Clone(bindings)
			}
			delete(out, p.Name)
		}
	}
	if out == nil {
		return bindings
	}
	return out
}
