package build

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/internal/plugin"
	"duckfam.us/sngl/ir"
)

// A family is generated rather than rendered when a target overrides the
// family itself: `component block[go.language] { gen.emit(…) }`. Its members
// then never reach a code generator. The build walks each place the program
// renders the family -- a bodyless host whose rest slot takes it, written at
// the root of a file -- into data, hands that to the family's emitter, and
// removes the host from the package before anything else sees it.
//
// The walk and the emitter are separate on purpose. What crosses between them
// is emittedNode: which member, where it was written, and its props'
// build-time values. Today's only emitter evaluates the gen.node templates the
// member overrides declare; one that runs another process takes the same tree
// and never needs the IR.

// emittedNode is one member of an emitted family, as the walk found it.
type emittedNode struct {
	comp *ir.Component
	at   ast.Pos
	// props holds every prop the member declares: the value written at the
	// call site, else the declared default, else nil.
	props    map[*ir.Prop]any
	children []emittedNode
}

// emittedHost is one place the program renders a family that emits.
type emittedHost struct {
	host    *ir.NodeInst
	family  *ir.Component
	emit    *ir.NodeInst // the family override's gen.emit
	members []emittedNode
}

// emitFamilies runs the emitters this target's overrides select, and returns
// the files they write. Every host it answers is removed from the body it was
// written in, or replaced there by what generates it.
//
// A host is read wherever a root member may stand: at the root of a file,
// under an `if` there, and in the body of a component whose family is `root`
// -- which the inliner later splices into the package body like any other.
// Under an `if` a code-mode host is rewritten in place, so the effects its
// family's gen.emit is made of sit under the same `if` and passEffect mounts
// and unmounts them with it. A template-mode host writes its file once, at
// build time, so the `if` has to be decidable then.
func emitFamilies(pkg *ir.Package, t Target, o Options) (map[string][]byte, error) {
	e := &familyEmission{pkg: pkg, t: t, reached: map[*ir.Component]bool{nil: true}, runner: &plugin.Runner{Trust: o.Trust, Root: o.Dir}}
	pkg.Body = e.stmts(pkg.Body, nil, nil)
	for _, comp := range reachedComponents(pkg) {
		e.reached[comp] = true
	}
	for _, comp := range pkg.Components {
		// A host stands where a root member does: in a component declared
		// `root`, or in a surface component beside its windows.
		if comp == nil || comp.IsFamily() {
			continue
		}
		if f := comp.Family.In(pkg); ir.IsRootFamily(f) || ir.IsSurfaceFamily(f) {
			comp.Stmts = e.stmts(comp.Stmts, comp, nil)
		}
	}
	if err := refuseNestedHosts(pkg); err != nil {
		e.errs = append(e.errs, err)
	}
	return e.files, errors.Join(e.errs...)
}

type familyEmission struct {
	// reached is the root components the package body renders, and nil for
	// the body itself: a template-mode host writes its file at build time, so
	// one in a component nobody renders writes nothing.
	reached map[*ir.Component]bool
	pkg     *ir.Package
	t       Target
	env     *interp.Env
	files   map[string][]byte
	errs    []error
	// runner runs a family's @generate handler.
	runner *plugin.Runner
}

// stmts answers every host in one statement list. owner is the root
// component the list belongs to, or nil for the package body; conds is the
// chain of `if` conditions above it, each negated for an `else`.
func (e *familyEmission) stmts(stmts []ir.Stmt, owner *ir.Component, conds []condFrame) []ir.Stmt {
	kept := stmts[:0:0]
	for _, st := range stmts {
		switch n := st.(type) {
		case *ir.If:
			n.Body = e.stmts(n.Body, owner, append(conds[:len(conds):len(conds)], condFrame{cond: n.Cond}))
			n.Else = e.stmts(n.Else, owner, append(conds[:len(conds):len(conds)], condFrame{cond: n.Cond, neg: true}))
			kept = append(kept, st)
			continue
		case *ir.Match:
			for i, arm := range n.Arms {
				arm.Body = e.stmts(arm.Body, owner, append(conds[:len(conds):len(conds)], condFrame{cond: n.Taken(i)}))
			}
			kept = append(kept, st)
			continue
		case *ir.NodeInst:
			if family := emittedFamilyOf(e.pkg, n); family != nil {
				if repl, ok := e.host(n, family, owner, conds); ok && repl != nil {
					kept = append(kept, repl)
				}
				continue
			}
		case *ir.ErrorBoundary:
			// What a boundary holds is rendered where it stands; its
			// fallback only once a raise reaches it, which no build decides.
			n.Children = e.stmts(n.Children, owner, conds)
			n.Failed = e.stmts(n.Failed, owner, append(conds[:len(conds):len(conds)], condFrame{runtime: true}))
		case *ir.ContextProvider:
			n.Children = e.stmts(n.Children, owner, conds)
		}
		kept = append(kept, st)
	}
	return kept
}

// condFrame is one `if` above a host, or something else only the running
// program decides (runtime) -- a boundary's fallback.
type condFrame struct {
	cond    ir.Expr
	neg     bool
	runtime bool
}

// host answers one host: the statement standing in its place, if any, and
// whether it was answered (an error is recorded and the host dropped).
func (e *familyEmission) host(ni *ir.NodeInst, family *ir.Component, owner *ir.Component, conds []condFrame) (ir.Stmt, bool) {
	emit, err := familyEmitter(e.pkg, ni, family, e.t)
	if err != nil {
		e.errs = append(e.errs, err)
		return nil, false
	}
	generate := generateHandler(emit)
	if generate != nil && codeMode(emit) {
		e.errs = append(e.errs, posErr(nodePos(emit), "gen.emit is generated as code or by its @generate handler, and this one gives both a render and a handler"))
		return nil, false
	}
	if codeMode(emit) {
		inst, err := emitCode(e.pkg, owner, ni, family, emit, e.t)
		if err != nil {
			e.errs = append(e.errs, err)
			return nil, false
		}
		return inst, true
	}
	if !e.reached[owner] {
		return nil, true
	}
	if e.env == nil {
		e.env = interp.BuildProgramEnv(e.pkg, nil)
	}
	// A file is written once, at build time, so whether it is written has to
	// be known then.
	for _, c := range conds {
		if c.runtime {
			e.errs = append(e.errs, posErr(nodePos(ni), "%s writes its file at build time, and a boundary's fallback is rendered only once a raise reaches it", ni.Component.In(e.pkg).Name))
			return nil, false
		}
		v, err := buildValue(e.env, c.cond, nodePos(ni))
		if err != nil {
			e.errs = append(e.errs, posErr(nodePos(ni), "%s writes its file at build time, so the `if` it is written under has to be decided then, and it reads state the program changes as it runs", ni.Component.In(e.pkg).Name))
			return nil, false
		}
		if b, _ := v.(bool); b == c.neg {
			return nil, true
		}
	}
	h, err := walkHost(e.pkg, e.env, ni, family, emit, e.t)
	if err != nil {
		e.errs = append(e.errs, err)
		return nil, false
	}
	written := map[string][]byte{}
	if generate != nil {
		written, err = e.runGenerate(h, generate)
	} else {
		var name string
		var data []byte
		name, data, err = runTemplates(e.pkg, e.env, h, e.t)
		written[name] = data
	}
	if err != nil {
		e.errs = append(e.errs, err)
		return nil, false
	}
	if e.files == nil {
		e.files = map[string][]byte{}
	}
	for name, data := range written {
		if _, dup := e.files[name]; dup {
			e.errs = append(e.errs, posErr(nodePos(ni), "%s writes %s, which another %s in this program already writes", ni.Component.In(e.pkg).Name, name, ni.Component.In(e.pkg).Name))
			return nil, false
		}
		e.files[name] = data
	}
	return nil, true
}

// generateHandler is the gen.emit's @generate handler, when it handles one.
func generateHandler(emit *ir.NodeInst) *ir.EventHandler {
	for i := range emit.Handlers {
		if emit.Handlers[i].Name == ir.GenEmitGenerate {
			return &emit.Handlers[i]
		}
	}
	return nil
}

// runGenerate hands the walked members to the family's @generate handler,
// each as the value its gen.node gives and the members it holds. The handler
// runs as the package the family's override is written in.
func (e *familyEmission) runGenerate(h *emittedHost, handler *ir.EventHandler) (map[string][]byte, error) {
	members, err := e.memberValues(h, h.members)
	if err != nil {
		return nil, err
	}
	body, _ := override(h.family, e.t)
	return e.runner.Emit(plugin.Emit{
		Handler: handler,
		Pkg:     body.Pkg,
		Program: e.pkg,
		Key:     []string{e.t.Platform, e.t.Lang, h.family.Name},
		Members: members,
	})
}

// memberValues evaluates each member's gen.node value with its props bound.
func (e *familyEmission) memberValues(h *emittedHost, nodes []emittedNode) ([]plugin.Member, error) {
	out := make([]plugin.Member, 0, len(nodes))
	for _, n := range nodes {
		body, ok := override(n.comp, e.t)
		node := soleGenNode(e.pkg, body.Body, ir.BuiltinGenNode)
		if !ok || node == nil {
			return nil, posErr(n.at, "the %s family emits for %s, and %s says nothing about what it writes: give it an override whose body is a gen.node",
				h.family.Name, describe(e.t), n.comp.Name)
		}
		for p, v := range n.props {
			e.env.Set(p.Sym, v)
		}
		v, err := nodeArg(e.env, node, ir.GenNodeValue)
		if err != nil {
			return nil, err
		}
		children, err := e.memberValues(h, n.children)
		if err != nil {
			return nil, err
		}
		out = append(out, plugin.Member{Value: v, Children: children})
	}
	return out, nil
}

// emittedFamilyOf is the family that generates this node, when it is a host
// of one.
func emittedFamilyOf(pkg *ir.Package, ni *ir.NodeInst) *ir.Component {
	if ni == nil {
		return nil
	}
	return ir.EmittedFamily(pkg, ni.Component.In(pkg))
}

// refuseNestedHosts reports a host the walk does not reach: under a `for`, or
// in a component that is not a root member. Left in place it would reach a
// code generator as a bodyless node it has no way to render.
//
// A `for` is refused rather than read because each copy of the host would be
// a family emitter of its own, and the members function the build writes for
// one is a package function that cannot see the loop's variables.
func refuseNestedHosts(pkg *ir.Package) error {
	var errs []error
	for _, owner := range ir.Owners(pkg) {
		ir.Walk(owner.Stmts(), func(n ir.Node) error { //nolint:errcheck // the visit never fails
			if ni, ok := n.(*ir.NodeInst); ok && emittedFamilyOf(pkg, ni) != nil {
				errs = append(errs, posErr(nodePos(ni), "%s is generated by its family's emitter, which reads it where a root member stands -- at the root of a file, under an `if` there, or in a component whose family is root -- and not under a `for`", ni.Component.In(pkg).Name))
			}
			return nil
		})
	}
	return errors.Join(errs...)
}

// override is the body t renders comp with: the platform's override, else the
// language's, which is the order ir.SpecializeForTarget picks in.
func override(comp *ir.Component, t Target) (ir.Override, bool) {
	return ir.ComponentOverride(comp, t.Platform, t.Lang)
}

// soleGenNode is the one statement of an emitter override body, when it is a
// node of the given kind.
func soleGenNode(pkg *ir.Package, b ir.Body, kind ir.BuiltinKind) *ir.NodeInst {
	if len(b.Stmts) != 1 {
		return nil
	}
	ni, ok := b.Stmts[0].(*ir.NodeInst)
	if !ok || ni.Component.In(pkg) == nil || ni.Component.In(pkg).Builtin != kind {
		return nil
	}
	return ni
}

// familyEmitter is the gen.emit the family's override for t is.
func familyEmitter(pkg *ir.Package, host *ir.NodeInst, family *ir.Component, t Target) (*ir.NodeInst, error) {
	body, ok := override(family, t)
	if !ok {
		return nil, &ir.TargetDeclined{Target: t.Platform, Msg: posErr(nodePos(host), "%s is generated by the %s family's emitter, which has no override for %s",
			host.Component.In(pkg).Name, family.Name, describe(t)).Error()}
	}
	emit := soleGenNode(pkg, body.Body, ir.BuiltinGenEmit)
	if emit == nil {
		return nil, posErr(family.AST.Pos, "the %s family's override for %s is a gen.emit and nothing else", family.Name, describe(t))
	}
	return emit, nil
}

func walkHost(pkg *ir.Package, env *interp.Env, host *ir.NodeInst, family *ir.Component, emit *ir.NodeInst, t Target) (*emittedHost, error) {
	if len(host.Slots) > 0 {
		return nil, posErr(nodePos(host), "%s's members are written as its children", host.Component.In(env.Pkg).Name)
	}
	w := &walker{pkg: pkg, env: env, t: t}
	members, err := w.walkMembers(host.Children)
	if err != nil {
		return nil, err
	}
	return &emittedHost{host: host, family: family, emit: emit, members: members}, nil
}

// walker reads a host's content at build time. slots holds the children each
// composed member it is inside was written with, innermost last, which is what
// an insertion of that member's rest slot walks.
type walker struct {
	// pkg is the package being built, which references are read under.
	pkg *ir.Package

	env   *interp.Env
	t     Target
	slots [][]ir.Stmt
}

// walkMembers reads a block of an emitted family's content. The members are
// what the file is written from; an `if` and a `for` are how they got there,
// and are decided here rather than written out.
func (w *walker) walkMembers(stmts []ir.Stmt) ([]emittedNode, error) {
	var out []emittedNode
	for _, st := range stmts {
		var (
			nodes []emittedNode
			err   error
		)
		switch s := st.(type) {
		case *ir.NodeInst:
			nodes, err = w.walkMember(s)
		case *ir.If:
			var v any
			if v, err = buildValue(w.env, s.Cond, stmtAt(s.AST)); err == nil {
				branch := s.Else
				if b, _ := v.(bool); b {
					branch = s.Body
				}
				nodes, err = w.walkMembers(branch)
			}
		case *ir.Match:
			// Decided as the chain it means.
			nodes, err = w.walkMembers(s.Chain())
		case *ir.For:
			nodes, err = w.walkFor(s)
		case *ir.SlotInst:
			nodes, err = w.walkSlot(s)
		default:
			err = posErr(stmtAt(stmtAST(st)), "an emitted family's content is its members, and the ifs and fors around them")
		}
		if err != nil {
			return nil, err
		}
		out = append(out, nodes...)
	}
	return out, nil
}

// walkSlot reads a composed member's insertion of its rest slot: the children
// that member was written with, walked outside the member they were handed to.
func (w *walker) walkSlot(s *ir.SlotInst) ([]emittedNode, error) {
	if !s.Rest || len(w.slots) == 0 {
		return nil, posErr(stmtAt(s.AST), "an emitted family's member inserts the children it was written with, and nothing else")
	}
	top := w.slots[len(w.slots)-1]
	w.slots = w.slots[:len(w.slots)-1]
	defer func() { w.slots = append(w.slots, top) }()
	if len(top) == 0 {
		return w.walkMembers(s.Children)
	}
	return w.walkMembers(top)
}

func (w *walker) walkFor(s *ir.For) ([]emittedNode, error) {
	at := stmtAt(s.AST)
	if s.Iter == nil || s.KeySym == nil {
		return nil, posErr(at, "an emitted family's loop walks a list")
	}
	v, err := buildValue(w.env, s.Iter, at)
	if err != nil {
		return nil, err
	}
	elems, ok := v.([]any)
	if !ok {
		return nil, posErr(at, "an emitted family's loop walks a list, and this is a %T", v)
	}
	if len(elems) == 0 {
		return w.walkMembers(s.Else)
	}
	var out []emittedNode
	for i, e := range elems {
		if s.ValueSym != nil {
			w.env.Set(s.KeySym, i)
			w.env.Set(s.ValueSym, e)
		} else {
			w.env.Set(s.KeySym, e)
		}
		nodes, err := w.walkMembers(s.Body)
		if err != nil {
			return nil, err
		}
		out = append(out, nodes...)
	}
	return out, nil
}

// walkMember reads one member. A member the target says what it writes for --
// an override whose body is a gen.node -- is a node of the emitted tree. One
// with a body of its own composes, as any component does: its body is read
// with its props bound, and what it holds takes its place. A bodyless one with
// neither has nothing to write, which is refused rather than left out.
func (w *walker) walkMember(ni *ir.NodeInst) ([]emittedNode, error) {
	at := nodePos(ni)
	comp := ni.Component.In(w.pkg)
	if len(ni.Handlers) > 0 || len(ni.Slots) > 0 {
		return nil, posErr(at, "%s is written into a file at build time, which has nothing to handle an event or fill a slot", comp.Name)
	}
	props := map[*ir.Prop]any{}
	for p := range comp.ValueProps() {
		var (
			v   any
			err error
		)
		switch arg := argNamed(ni.Props, p.Name); {
		case arg != nil:
			v, err = buildValue(w.env, arg, at)
		case p.Default != nil:
			v, err = buildValue(w.env, p.Default, at)
		}
		if err != nil {
			return nil, err
		}
		props[p] = v
	}
	body, ok := override(comp, w.t)
	if ok && soleGenNode(w.pkg, body.Body, ir.BuiltinGenNode) != nil {
		children, err := w.walkMembers(ni.Children)
		if err != nil {
			return nil, err
		}
		return []emittedNode{{comp: comp, at: at, props: props, children: children}}, nil
	}
	if comp.Bodyless {
		return nil, posErr(at, "the %s family emits for %s, and %s says nothing about what it writes: give it an override whose body is a gen.node, or a body of its own",
			comp.Family.In(w.pkg).Name, describe(w.t), comp.Name)
	}
	for p, v := range props {
		w.env.Set(p.Sym, v)
	}
	w.slots = append(w.slots, ni.Children)
	defer func() { w.slots = w.slots[:len(w.slots)-1] }()
	return w.walkMembers(comp.Stmts)
}

func argNamed(args []ir.Arg, name string) ir.Expr {
	for _, a := range args {
		if a.Name == name {
			return a.Value
		}
	}
	return nil
}

// buildValue evaluates e at build time. What it may read is what the build
// knows: constants, the loop variables the walk binds, and the props of the
// member being written. A read of state is refused rather than evaluated,
// since the value it has before the program runs is not what it will have.
func buildValue(env *interp.Env, e ir.Expr, at ast.Pos) (any, error) {
	if a := interp.IRASTOf(e); a != nil {
		if p := a.ExprPos(); p != nil && p.IsSet() {
			at = *p
		}
	}
	var state *ir.Ident
	ir.Walk(e, func(n ir.Node) error { //nolint:errcheck // the visit never fails
		if id, ok := n.(*ir.Ident); ok && state == nil {
			if v, ok := id.Sym.In(env.Pkg).(*ir.Var); ok && !v.IsConst {
				state = id
			}
		}
		return nil
	})
	if state != nil {
		if state.AST != nil && state.AST.Pos.IsSet() {
			at = state.AST.Pos
		}
		return nil, posErr(at, "an emitted family is written at build time, and %s is state the program changes as it runs", state.Name)
	}
	v, err := env.Eval(e)
	if err != nil {
		return nil, posErr(at, "%v", err)
	}
	return v, nil
}

// runTemplates is the emitter every family has today: the family override's
// gen.emit brackets what each member's gen.node writes, in the order the walk
// reached them, with a member's props bound where its templates are read.
func runTemplates(pkg *ir.Package, env *interp.Env, h *emittedHost, t Target) (string, []byte, error) {
	file, err := templateArg(env, h.emit, ir.GenEmitFile)
	if err != nil {
		return "", nil, err
	}
	if file == "" || path.IsAbs(file) || strings.HasPrefix(path.Clean(file), "..") {
		return "", nil, posErr(nodePos(h.emit), "gen.emit's file is a path inside the output directory, and %q is not", file)
	}
	var b strings.Builder
	open, err := templateArg(env, h.emit, ir.GenEmitOpen)
	if err != nil {
		return "", nil, err
	}
	b.WriteString(open)
	var write func(nodes []emittedNode) error
	write = func(nodes []emittedNode) error {
		for _, n := range nodes {
			body, ok := override(n.comp, t)
			node := soleGenNode(pkg, body.Body, ir.BuiltinGenNode)
			if !ok || node == nil {
				return posErr(n.at, "the %s family emits for %s, and %s says nothing about what it writes: give it an override whose body is a gen.node",
					h.family.Name, describe(t), n.comp.Name)
			}
			for p, v := range n.props {
				env.Set(p.Sym, v)
			}
			s, err := templateArg(env, node, ir.GenNodeOpen)
			if err != nil {
				return err
			}
			b.WriteString(s)
			if err := write(n.children); err != nil {
				return err
			}
			for p, v := range n.props {
				env.Set(p.Sym, v)
			}
			if s, err = templateArg(env, node, ir.GenNodeClose); err != nil {
				return err
			}
			b.WriteString(s)
		}
		return nil
	}
	if err := write(h.members); err != nil {
		return "", nil, err
	}
	closeText, err := templateArg(env, h.emit, ir.GenEmitClose)
	if err != nil {
		return "", nil, err
	}
	b.WriteString(closeText)
	return path.Clean(file), []byte(b.String()), nil
}

// templateArg evaluates one of a gen node's string props, or its default.
func templateArg(env *interp.Env, ni *ir.NodeInst, name string) (string, error) {
	v, err := nodeArg(env, ni, name)
	s, _ := v.(string)
	return s, err
}

// nodeArg evaluates one of a gen node's props, or its default.
func nodeArg(env *interp.Env, ni *ir.NodeInst, name string) (any, error) {
	e := argNamed(ni.Props, name)
	if e == nil {
		for p := range ni.Component.In(env.Pkg).ValueProps() {
			if p.Name == name && p.Default != nil {
				e = p.Default
			}
		}
	}
	if e == nil {
		return nil, nil
	}
	v, err := env.Eval(e)
	if err != nil {
		return nil, posErr(nodePos(ni), "%s: %v", name, err)
	}
	return v, nil
}

func describe(t Target) string {
	return "platform " + t.Platform + " with language " + t.Lang
}

func nodePos(ni *ir.NodeInst) ast.Pos { return stmtAt(ni.AST) }

func stmtAST(st ir.Stmt) ast.Stmt {
	switch s := st.(type) {
	case *ir.NodeInst:
		return s.AST
	case *ir.If:
		return s.AST
	case *ir.For:
		return s.AST
	case *ir.Match:
		return s.AST
	}
	return nil
}

func stmtAt(s ast.Stmt) ast.Pos {
	if s == nil {
		return ast.Pos{}
	}
	if p := s.StmtPos(); p != nil {
		return *p
	}
	return ast.Pos{}
}

func posErr(at ast.Pos, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if !at.IsSet() {
		return errors.New(msg)
	}
	return fmt.Errorf("%s:%d:%d: %s", at.File, at.Line, at.Column, msg)
}

// reachedComponents is every component the package body renders, directly or
// through the bodies of the components it renders.
func reachedComponents(pkg *ir.Package) []*ir.Component {
	var out []*ir.Component
	seen := map[*ir.Component]bool{}
	var scan func([]ir.Stmt)
	scan = func(stmts []ir.Stmt) {
		_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
			if n, ok := s.(*ir.NodeInst); ok && n.Component.In(pkg) != nil && !seen[n.Component.In(pkg)] {
				seen[n.Component.In(pkg)] = true
				out = append(out, n.Component.In(pkg))
				scan(n.Component.In(pkg).Stmts)
			}
			return nil
		})
	}
	scan(pkg.Body)
	return out
}
