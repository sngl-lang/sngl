package lower

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passPlacement is for a platform whose every node operation is a protocol
// function (#[gen.wants(placement)]): win32. passDeclarative leaves each
// node operation an intrinsic carrying the protocol call it stands for, and
// a platform with a generator of its own -- gtk4, fyne -- places the node
// through it in Go, once per language. This writes each as the call it
// carries instead, so what is left is a program of functions, structs and
// calls every language writes alike, and the platform's generator writes
// only its entry:
//
//   - a node made, `var x Button = CreateNode(tag, made)`, is `var x = made`;
//   - a child appended, removed or put before another, and a handler
//     connected, is the call its protocol makes of them, a connect's handler
//     parameter bound to the handler -- and a handler the program did not
//     write, which lowering attaches in its place, connects nothing;
//   - a prop written is its set's call;
//   - a node attached to or taken from the application is the platform's
//     attach or detach;
//   - and every type the program writes as one of the platform's nodes is
//     the platform's handle, the return type of its #[gen.protocol(handle)].
//
// What it does not place yet -- a component built at run time -- is refused
// by name.
var passPlacement = pass{
	name:    "Placement",
	enabled: func(f Features) bool { return f.Placement },
	apply:   lowerPlacement,
}

func lowerPlacement(pkg *ir.Package, feats Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	plat := feats.platform
	handle := plat.Op(ir.ProtocolHandle)
	if handle == nil {
		return fmt.Errorf("a platform asking for placement declares the type its nodes are held as: #[gen.protocol(handle)]")
	}
	// A generic component renders into whatever family its caller's slot
	// hosts, and one whose call site binds nothing of it -- a timer, which
	// takes no children, built at run time in a loop -- holds its root as
	// the parameter, which no language writes. Every node is the handle
	// here, so the parameter is.
	for _, c := range pkg.Components {
		if fp := c.FamilyParam; fp != nil && fp.Kind == ir.TypeTypeParam {
			bound := map[string]*ir.Type{fp.ParamName: handle.Return}
			ir.RewriteTypes(c, func(t *ir.Type) *ir.Type { return t.Substitute(bound) })
		}
	}
	p := &placement{plat: plat, records: collectRecords(pkg, plat), pkg: pkg, language: feats.language, platform: opts.Platform, places: ir.InstancePlacesRead(pkg), mounts: newHeldMounts()}
	// Read off the node operations, which the rewrite below makes calls.
	if root := pkg.RootDecl(); root != nil {
		p.rootTops, p.rootType = bodyTops(pkg, root)
	}
	ir.RewriteBlocks(pkg, p.block)
	// A catch's handler is walked where it is owned, but the one posted back
	// from a goroutine (errorCatch's postedHandler) is a function of its own
	// that only the catch holds: its writes of a node were left unplaced.
	seen := map[*ir.Func]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if f, ok := n.(*ir.If); ok && f.Catch != nil && !seen[f.Catch] {
			seen[f.Catch] = true
			ir.RewriteBlocks(f.Catch, p.block)
		}
		return nil
	})
	if p.err != nil {
		return p.err
	}
	p.buildRecords(pkg)
	if p.err != nil {
		return p.err
	}
	p.placeRoot(pkg)
	if p.err != nil {
		return p.err
	}
	liftRoot(pkg)
	p.mounts.wrap(pkg)
	p.clearCopies(pkg)
	p.hoistNodes(pkg)
	// Neither makes a closure or lets go of one.
	closures := closureFuncs(pkg, pkg)
	p.hoistShared(pkg, closures)
	renameShadowedLoopVars(pkg, closures)
	// A build emitting no tests leaves them as they were checked, as every
	// pass reaching into a test does: a snapshot's program reads no test.
	if opts.Tests {
		p.placeTests(pkg)
	}
	if p.err != nil {
		return p.err
	}
	repointPromoted(pkg, promotedFuncs(pkg))
	// The application is the platform's attach, and no value: nothing holds
	// it once each attach is a call.
	app := ir.Published().ApplicationType()
	kept := pkg.Vars[:0]
	for _, v := range pkg.Vars {
		if v.Type == nil || app == nil || !v.Type.Equal(app) {
			kept = append(kept, v)
		}
	}
	pkg.Vars = kept
	// The application handed on as a value -- a render slot at the package's
	// root, rendering a window under an `if` -- is no node: it is null, which
	// a box's append and remove take as the application, attaching and
	// detaching what they are handed (gtk4's SNGL_APP).
	//
	// A conversion to a node was the protocol's own view of a node as one;
	// every node is the handle now. The application is no node, so a
	// conversion of it stands, over the null.
	if err := ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) {
		if ir.IsAppParent(e) {
			return &ir.Literal{Type: ir.TypNull, Value: "null"}, nil
		}
		if c, ok := e.(*ir.Conversion); ok && !ir.IsAppParent(c.Operand) && isPlacedNode(pkg, c.Type) && isPlacedNode(pkg, c.Operand.ExprType()) {
			return c.Operand, nil
		}
		return e, nil
	}); err != nil {
		return err
	}
	var retype func(t *ir.Type) *ir.Type
	retype = func(t *ir.Type) *ir.Type {
		if r := p.recordOf(t); r != nil {
			return r.typ
		}
		if isPlacedNode(pkg, t) {
			return handle.Return
		}
		return t.MapChildren(retype)
	}
	ir.RewriteTypes(pkg, retype)
	return nil
}

// hoistNodes makes each node the package body makes a package var: a
// handler, a render slot and an effect each read one, and a language writes
// the package body as a function of its own, whose locals they would not
// reach. A node is an element ref, addressed by its name, which the
// inliners left unique, so each ref of the name is the var's. So is a
// component the body builds at run time, which a handler updates: a test's
// splice of a recursive component makes the copy past its depth there.
func (p *placement) hoistNodes(pkg *ir.Package) {
	hoisted := map[string]*ir.Var{}
	// locals is the var each hoisted local's own symbol now is: an
	// instance's, which a handler updating it reads by that symbol.
	locals := map[*ir.Var]*ir.Var{}
	// Not a record's functions, whose nodes are its own, of whatever name:
	// a recursive component's copy past a test's depth is the package's
	// `next`, and each record's render makes a `next` of its own. A name a
	// record's local has too is the var's under a name of its own, which a
	// language reading a node by its name tells from the record's.
	inRecord := map[*ir.Func]bool{}
	recordLocals := map[string]bool{}
	for _, r := range p.records {
		for _, fn := range r.funcs() {
			inRecord[fn] = true
			_ = ir.Walk(fn.Block, func(n ir.Node) error {
				if lv, ok := n.(*ir.LocalVar); ok {
					recordLocals[lv.Name] = true
				}
				return nil
			})
		}
	}
	bodyLocals(pkg.Body, func(stmts []ir.Stmt, i int, lv *ir.LocalVar) {
		if !isPlacedNode(pkg, lv.Type) && p.recordOf(lv.Type) == nil {
			return
		}
		name := lv.Name
		if recordLocals[name] {
			name += "__body"
		}
		v := &ir.Var{Name: name, Type: lv.Type, Synthesized: true}
		hoisted[lv.Name] = v
		if name != lv.Name {
			if p.renamed == nil {
				p.renamed = map[string]*ir.Var{}
			}
			p.renamed[lv.Name] = v
		}
		if lv.Sym != nil {
			locals[lv.Sym] = v
		}
		pkg.Vars = append(pkg.Vars, v)
		stmts[i] = &ir.Assign{Target: &ir.Ident{Name: name, Type: lv.Type, Sym: ir.SymRef(v), IsElementRef: true, Synthesized: true}, Op: ast.AssignSet, Value: lv.Init}
	})
	if len(hoisted) == 0 {
		return
	}
	// A ref is the handle passDeclarative made, which no symbol names, or
	// the `#id` the program wrote, whose binding is a NodeHandle var.
	bind := func(n ir.Node) (ir.Node, error) {
		id, ok := n.(*ir.Ident)
		if !ok {
			return n, nil
		}
		v := hoisted[id.Name]
		if v == nil {
			return n, nil
		}
		switch sym := id.Sym.In(pkg).(type) {
		case nil:
			id.Sym, id.Name = ir.SymRef(v), v.Name
		case *ir.Var:
			if sym != nil && (sym.NodeHandle || locals[sym] == v) {
				id.Sym, id.Name = ir.SymRef(v), v.Name
			}
		}
		return n, nil
	}
	_ = ir.Rewrite(pkg.Body, bind)
	for _, fn := range pkg.Funcs {
		if !inRecord[fn] {
			_ = ir.Rewrite(fn, bind)
			continue
		}
		// A record's own nodes are fields by now, so a ref left here with no
		// local is the page's.
		own := map[string]bool{}
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if lv, ok := n.(*ir.LocalVar); ok {
				own[lv.Name] = true
			}
			return nil
		})
		_ = ir.Rewrite(fn, func(n ir.Node) (ir.Node, error) {
			if id, ok := n.(*ir.Ident); ok && own[id.Name] {
				return n, nil
			}
			return bind(n)
		})
	}
	// A closure's function is a reference the walk does not follow, and a
	// lambda lifted out of a component the inliner spliced away is in no
	// list of the package's.
	for _, fn := range closureFuncs(pkg, pkg) {
		if !inRecord[fn] {
			_ = ir.Rewrite(fn, bind)
		}
	}
}

// renameShadowedLoopVars renames a loop's variable that a node its body makes
// shares a name with: `for var cell = row { ui.text #cell(value=cell) }`,
// whose node is a local of the name, which a language declares in the loop's
// scope, so the read of the variable after it read the node.
func renameShadowedLoopVars(pkg *ir.Package, closures []*ir.Func) {
	renameIn := func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			loop, ok := n.(*ir.For)
			if !ok {
				return nil
			}
			nodes := map[string]bool{}
			_ = ir.Walk(loop.Body, func(m ir.Node) error {
				if lv, ok := m.(*ir.LocalVar); ok && isPlacedNode(pkg, lv.Type) {
					nodes[lv.Name] = true
				}
				return nil
			})
			for _, sym := range []*ir.LoopVar{loop.KeySym, loop.ValueSym} {
				if sym == nil || !nodes[sym.Name] {
					continue
				}
				old := sym.Name
				sym.Name = old + "__it"
				if loop.Key == old {
					loop.Key = sym.Name
				}
				if loop.Value == old {
					loop.Value = sym.Name
				}
				_ = ir.Rewrite(loop.Body, func(m ir.Node) (ir.Node, error) {
					if id, ok := m.(*ir.Ident); ok && id.Sym.In(pkg) == ir.Symbol(sym) {
						cp := *id
						cp.Name = sym.Name
						return &cp, nil
					}
					return m, nil
				})
				for _, fn := range closures {
					_ = ir.Rewrite(fn, func(m ir.Node) (ir.Node, error) {
						if id, ok := m.(*ir.Ident); ok && id.Sym.In(pkg) == ir.Symbol(sym) {
							cp := *id
							cp.Name = sym.Name
							return &cp, nil
						}
						return m, nil
					})
				}
			}
			return nil
		})
	}
	renameIn(pkg)
	for _, fn := range closures {
		renameIn(fn)
	}
}

// bodyLocals calls f with each local a body declares where the body's own
// are: its statements, and a boundary's children, since a boundary is where
// a raise is caught, which a language writes as a block, and no scope of the
// program's. A node made under one was that block's local, so a handler
// writing `#single` there, as a package's or a record's, named nothing the C
// it was written in declared (cmd/sngl/testdata/render_raise_reaches_its_boundary_runs.txt).
//
// So is an `if`'s branch, or a match's arm, which the body runs once: a
// reactive one is a render slot by now. A test's splice of a recursive
// component makes the copy past its depth under the `if` the component
// wrote (cmd/sngl/testdata/test_reach_review2_runs.txt, twoway.sngl).
func bodyLocals(stmts []ir.Stmt, f func(stmts []ir.Stmt, i int, lv *ir.LocalVar)) {
	for i, s := range stmts {
		switch x := s.(type) {
		case *ir.ErrorBoundary:
			bodyLocals(x.Children, f)
		case *ir.If:
			bodyLocals(x.Body, f)
			bodyLocals(x.Else, f)
		case *ir.Match:
			for _, arm := range x.Arms {
				bodyLocals(arm.Body, f)
			}
		case *ir.LocalVar:
			f(stmts, i, x)
		}
	}
}

// hoistShared makes each node a function makes that another function reads
// a package var, as hoistNodes does the package body's: an effect's mount
// reads the node the render slot it is written in made. The var holds the
// node made last. A closure is left as it is, since it captured the node it
// reads -- its copy's, in a loop -- and a record's functions are, since a
// record holds what its own functions make.
func (p *placement) hoistShared(pkg *ir.Package, closures []*ir.Func) {
	inRecord := map[*ir.Func]bool{}
	for _, r := range p.records {
		for _, fn := range r.funcs() {
			inRecord[fn] = true
		}
	}
	var funcs []*ir.Func
	for _, fn := range pkg.Funcs {
		if !inRecord[fn] && !fn.IsTest {
			funcs = append(funcs, fn)
		}
	}
	// A closure lifted out of a component the inliner spliced away is in no
	// list of the package's, and reads a node by its name as a function
	// does: a handler's redraw of a canvas a render slot makes.
	for _, fn := range closures {
		if !inRecord[fn] && !fn.IsTest && !slices.Contains(funcs, fn) {
			funcs = append(funcs, fn)
		}
	}
	// The local each name is, the function making it, nil for the package
	// body, and the statements it is made in.
	type local struct {
		lv    *ir.LocalVar
		fn    *ir.Func
		stmts *[]ir.Stmt
	}
	made := map[string]local{}
	for _, fn := range funcs {
		// A library helper's locals are its own, whatever they are called:
		// gtk4's _newText makes its label as `t`, which a program's `#t`
		// read through the instance found instead of its own node.
		if fn.PkgPath() != "" {
			continue
		}
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if lv, ok := n.(*ir.LocalVar); ok && isPlacedNode(pkg, lv.Type) && made[lv.Name].lv == nil && packageVar(pkg, lv.Name) == nil {
				made[lv.Name] = local{lv, fn, &fn.Block}
			}
			return nil
		})
	}
	// The package body's nodes hoistNodes left are a loop's: a `for` the
	// body runs once, over a list nothing changes -- `ui.tabs`' over its
	// tabs -- whose copy's spliced select its effects and its handler read.
	_ = ir.Walk(pkg.Body, func(n ir.Node) error {
		if lv, ok := n.(*ir.LocalVar); ok && isPlacedNode(pkg, lv.Type) && made[lv.Name].lv == nil && packageVar(pkg, lv.Name) == nil {
			made[lv.Name] = local{lv, nil, &pkg.Body}
		}
		return nil
	})
	// apart reports whether id, which fn reads, is a ref of a local made
	// elsewhere.
	apart := func(fn *ir.Func, id *ir.Ident) bool {
		l := made[id.Name]
		return l.lv != nil && l.fn != fn && refersNode(pkg, id, l.lv)
	}
	shared := map[string]*ir.Var{}
	for _, fn := range funcs {
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if id, ok := n.(*ir.Ident); ok && apart(fn, id) {
				shared[id.Name] = nil
			}
			return nil
		})
	}
	for _, name := range slices.Sorted(maps.Keys(shared)) {
		l := made[name]
		v := &ir.Var{Name: name, Type: l.lv.Type, Synthesized: true}
		shared[name] = v
		if p.shared == nil {
			p.shared = map[string]bool{}
		}
		p.shared[name] = true
		pkg.Vars = append(pkg.Vars, v)
		holdAfter(pkg, l.stmts, l.lv, &ir.Ident{Name: name, Type: l.lv.Type, Sym: ir.SymRef(v), IsElementRef: true, Synthesized: true})
	}
	if len(shared) == 0 {
		return
	}
	for _, fn := range funcs {
		_ = ir.Rewrite(fn.Block, func(n ir.Node) (ir.Node, error) {
			if id, ok := n.(*ir.Ident); ok && shared[id.Name] != nil && apart(fn, id) {
				cp := *id
				cp.Sym = ir.SymRef(shared[id.Name])
				return &cp, nil
			}
			return n, nil
		})
	}
}

// refersNode reports whether id is a ref of the node local lv: its symbol,
// none, as a ref passDeclarative made names a node, or the `#id` the program
// wrote, whose binding is a NodeHandle var.
func refersNode(pkg *ir.Package, id *ir.Ident, lv *ir.LocalVar) bool {
	if id.Name != lv.Name {
		return false
	}
	switch sym := id.Sym.In(pkg).(type) {
	case nil:
		return true
	case *ir.Var:
		return sym == lv.Sym || sym.NodeHandle
	}
	return false
}

// holdAfter sets target to the node local lv as stmts make it, where a
// function apart from stmts reads it: the node made last. The local stays,
// which stmts and what they close over read: a loop's copy its own. It is
// given a symbol, so a language reading the name tells it from target: Go
// wrote the var's `m.extras = m.extras` and the local nothing read.
func holdAfter(pkg *ir.Package, stmts *[]ir.Stmt, lv *ir.LocalVar, target ir.Expr) {
	if lv.Sym == nil {
		lv.Sym = &ir.Var{Name: lv.Name, Type: lv.Type, Synthesized: true}
	}
	// And each read of it in stmts, which a language naming the local apart
	// from the var -- C's `pic__r0` -- names alike: the `#id`'s too, which a
	// closure's state captures (win32's C named `topPick`).
	_ = ir.Rewrite(*stmts, func(n ir.Node) (ir.Node, error) {
		if id, ok := n.(*ir.Ident); ok && refersNode(pkg, id, lv) {
			id.Sym = ir.SymRef(lv.Sym)
		}
		return n, nil
	})
	*stmts = ir.RewriteBlocks(*stmts, func(list []ir.Stmt) []ir.Stmt {
		out := list[:0:0]
		for _, s := range list {
			out = append(out, s)
			if s == ir.Stmt(lv) {
				local := &ir.Ident{Name: lv.Name, Type: lv.Type, Sym: ir.SymRef(lv.Sym), IsElementRef: true, Synthesized: true}
				out = append(out, &ir.Assign{Target: target, Op: ast.AssignSet, Value: local})
			}
		}
		return out
	})
}

// closureFuncs is the function of each closure reachable from root, and of
// each closure those reach.
func closureFuncs(pkg *ir.Package, root any) []*ir.Func {
	var out []*ir.Func
	seen := map[*ir.Func]bool{}
	var walk func(any)
	walk = func(r any) {
		_ = ir.Walk(r, func(n ir.Node) error {
			if cl, ok := n.(*ir.Closure); ok && cl.Func.In(pkg) != nil && !seen[cl.Func.In(pkg)] {
				seen[cl.Func.In(pkg)] = true
				out = append(out, cl.Func.In(pkg))
				walk(cl.Func.In(pkg))
			}
			return nil
		})
	}
	walk(root)
	return out
}

type placement struct {
	plat *ir.NodeProtocol
	// places is every ir.InstancePlaceName the package reads (ir.InstancePlacesRead):
	// an instance put into its component's contents has the contents bound
	// under it, for a rebuild to put a new instance back into.
	places map[string]bool
	// language is the build's (Features.language), which protocolSplice
	// marshals for.
	language string
	// platform is the build's, which a node it cannot make is named for.
	platform string
	// fires is where a test fires each event the program handles, by
	// "<id>.<event>" as the test names it (recordFire).
	fires map[string]fireAt
	// held is the package var holding each node a test reads that a
	// function other than the package body makes, by its id (holdRead).
	held map[string]*ir.Var
	// renamed is the vars hoistNodes gave a name beside the node's own.
	renamed map[string]*ir.Var
	// shared is the nodes a function makes that hoistShared made package
	// vars of, since another function reads them, by name.
	shared map[string]bool
	// records are the components the program builds at run time, as
	// placement writes them (placerecords.go).
	records map[*ir.Component]*record
	mounts  *heldMounts
	// copies is the package's map from each copy's key to the node, for
	// each node loops render that a test reaches one copy of (copyWrite).
	copies map[string]*ir.Var
	// rootTops are the nodes the body of the component the build is rooted
	// at makes and puts nowhere, and rootType the type they are held as.
	rootTops []string
	rootType *ir.Type
	pkg      *ir.Package
	err      error
}

func (p *placement) fail(format string, args ...any) {
	if p.err == nil {
		p.err = fmt.Errorf(format, args...)
	}
}

// isPlacedNode reports whether t is a node of the platform's: one of its
// #[intrinsic] components, a family of them, `ui.node`, or a member of one --
// a node ref an override wrote, which a closure capturing it is typed as
// `ui.input`, the override it was written in. Nothing else is left typed as
// a component once the inliners ran, a component built at run time being
// refused here; a build target's family is no tree's.
func isPlacedNode(pkg *ir.Package, t *ir.Type) bool {
	if t == nil || t.Kind != ir.TypeComponent {
		return false
	}
	c, _ := t.Decl.In(pkg).(*ir.Component)
	switch {
	case c == nil:
		return false
	case c.Intrinsic != "":
		return true
	case c.IsFamily():
		return !ir.IsBuildTargetFamily(c)
	}
	return c.Family.In(pkg) != nil && c.Family.In(pkg).IsFamily() && !ir.IsBuildTargetFamily(c.Family.In(pkg))
}

// nodeOp is the node operation call is, or "".
func nodeOp(pkg *ir.Package, call *ir.Call) string {
	if call == nil || call.Func.In(pkg) == nil {
		return ""
	}
	switch op := call.Func.In(pkg).Intrinsic; op {
	case ir.NodeOpCreateNode, ir.NodeOpAppendChild, ir.NodeOpRemoveChild, ir.NodeOpInsertBefore, ir.NodeOpSlotAnchor,
		ir.NodeOpAttachHandler, ir.NodeOpDetachHandler,
		ir.NodeOpCreateComponent, ir.NodeOpComponentRoot, ir.NodeOpUpdateComponent, ir.NodeOpDestroyComponent:
		return op
	}
	return ""
}

func (p *placement) block(stmts []ir.Stmt) []ir.Stmt {
	out := stmts[:0:0]
	for _, s := range stmts {
		out = append(out, p.stmt(s)...)
	}
	return out
}

func (p *placement) stmt(s ir.Stmt) []ir.Stmt {
	switch n := s.(type) {
	case *ir.LocalVar:
		call, _ := n.Init.(*ir.Call)
		switch nodeOp(p.pkg, call) {
		case "":
			return []ir.Stmt{s}
		case ir.NodeOpCreateComponent, ir.NodeOpComponentRoot:
			placed, _ := p.instanceOp(call)
			cp := *n
			cp.Init = placed
			out := []ir.Stmt{&cp}
			// A copy's root is read with the copy's key where a test
			// reaches one copy: the instance goes in the package's map
			// from each copy's key, as a node a loop renders does.
			if id, ok := call.Args[0].Value.(*ir.Ident); ok && nodeOp(p.pkg, call) == ir.NodeOpComponentRoot && len(call.Args) > 1 {
				out = append(out, p.copyWrite(id, call.Args[1].Value))
			}
			return out
		case ir.NodeOpCreateNode:
			if len(call.Args) != 2 {
				// A node the platform has nothing to make, named as the
				// program wrote it, as every platform names one.
				tag, _ := call.Args[0].Value.(*ir.Literal)
				comp, _ := n.Type.Decl.In(p.pkg).(*ir.Component)
				if p.err == nil {
					p.err = ir.UnimplementedNode(comp, n.NodeAST, litValue(tag), p.platform)
				}
				return nil
			}
			cp := *n
			cp.Init = call.Args[1].Value
			return []ir.Stmt{&cp}
		default:
			p.fail("a component built at run time (%s) is not placed yet", call.Func.In(p.pkg).Intrinsic)
			return nil
		}
	case *ir.CallStmt:
		return p.call(s, n.Call)
	case *ir.Assign:
		sel, ok := n.Target.(*ir.Select)
		if !ok {
			return []ir.Stmt{s}
		}
		id, ok := sel.Operand.(*ir.Ident)
		if !ok || !id.IsElementRef || !isPlacedNode(p.pkg, id.Type) {
			return []ir.Stmt{s}
		}
		if sel.Field == ir.CopyProp {
			return []ir.Stmt{p.copyWrite(id, n.Value)}
		}
		if inst, ok := strings.CutPrefix(sel.Field, ir.InstanceRootPrefix); ok {
			return []ir.Stmt{p.copyWriteAs(inst, id, n.Value)}
		}
		// spliceSets put the prop's set in as the value written.
		comp, _ := id.Type.Decl.In(p.pkg).(*ir.Component)
		if set, ok := n.Value.(*ir.Call); ok && comp.Protocol.Setter(sel.Field) != nil {
			return []ir.Stmt{&ir.CallStmt{Call: set}}
		}
		p.fail("%s.%s is written, and %s declares no #[gen.protocol(set)] for it", id.Name, sel.Field, comp.Name)
		return nil
	}
	return []ir.Stmt{s}
}

func (p *placement) call(s ir.Stmt, call *ir.Call) []ir.Stmt {
	op := nodeOp(p.pkg, call)
	if op == "" {
		return []ir.Stmt{s}
	}
	arg := func(i int) ir.Expr { return call.Args[i].Value }
	switch op {
	case ir.NodeOpAppendChild, ir.NodeOpRemoveChild:
		if ir.IsAppParent(arg(0)) {
			pop := ir.ProtocolAttach
			if op == ir.NodeOpRemoveChild {
				pop = ir.ProtocolDetach
			}
			return p.platformCall(pop, arg(1))
		}
		if len(call.Args) == 3 {
			return through(arg(2))
		}
		if isNoWidget(p.pkg, arg(1)) {
			return nil
		}
		pop := ir.ProtocolAppend
		if op == ir.NodeOpRemoveChild {
			pop = ir.ProtocolRemove
		}
		fn := p.rootContainerOp(arg(0), pop)
		// What a slot renders into a container of one child is taken out of
		// the box it was put in (insertBefore).
		if comp, _ := arg(0).ExprType().Decl.In(p.pkg).(*ir.Component); fn == nil && op == ir.NodeOpRemoveChild && comp != nil && comp.Intrinsic != "" && comp.Protocol.Op(ir.ProtocolInsertBefore) == nil {
			fn = p.contentsOp(ir.ProtocolRemove)
		}
		if fn != nil {
			put, err := protocolSplice(p.pkg, fn, []ir.Expr{arg(0), arg(1)}, p.language)
			if err != nil {
				p.fail("%v", err)
				return nil
			}
			return through(put)
		}
		p.fail("%s takes no child: it declares no #[gen.protocol(append)]", componentName(p.pkg, arg(0).ExprType()))
		return nil
	case ir.NodeOpInsertBefore:
		return p.insertBefore(arg(0), arg(1), arg(2))
	case ir.NodeOpSlotAnchor:
		// The anchor's var is written with what the platform hands back: the
		// one it holds while the parent still does, or a new one.
		target, ok := arg(1).(*ir.Ident)
		anchor := p.plat.Op(ir.ProtocolAnchor)
		if !ok || anchor == nil {
			p.fail("a render slot's anchor kept where the platform declares no #[gen.protocol(anchor)]")
			return nil
		}
		kept, err := protocolSplice(p.pkg, anchor, []ir.Expr{arg(0), ir.CloneExprSharingDecls(target)}, p.language)
		if err != nil {
			p.fail("%v", err)
			return nil
		}
		return []ir.Stmt{&ir.Assign{Target: target, Op: ast.AssignSet, Value: kept}}
	case ir.NodeOpAttachHandler:
		handler := arg(2)
		if unwrittenHandler(p.pkg, handler) {
			// Nothing to connect, the program's `@click {}` included, which
			// a test can still trigger: it fires the control, which runs
			// nothing.
			if event, ok := arg(1).(*ir.Literal); ok && len(call.Args) == 4 {
				p.recordFire(arg(0), event.Value, handler)
			}
			return nil
		}
		if len(call.Args) != 4 {
			event, _ := arg(1).(*ir.Literal)
			// An event the node does not declare is a spliced component's,
			// which its own body raises (passDeclarative's connected).
			if !declaresEvent(p.pkg, arg(0).ExprType(), litValue(event)) {
				return nil
			}
			p.fail("@%s of %s is handled, and it declares no #[gen.protocol(on)] for it", litValue(event), componentName(p.pkg, arg(0).ExprType()))
			return nil
		}
		// The connect's handler parameter is the one its splice left
		// unbound.
		connect, err := ir.RewriteExpr(ir.CloneExprSharingDecls(arg(3)), func(n ir.Node) (ir.Node, error) {
			if id, ok := n.(*ir.Ident); ok {
				if param, ok := id.Sym.In(p.pkg).(*ir.Param); ok {
					return handedTheNode(ir.CloneExprSharingDecls(handler), param.Type, arg(0)), ir.SkipDir
				}
			}
			return n, nil
		})
		if err != nil {
			p.fail("%v", err)
			return nil
		}
		if event, ok := arg(1).(*ir.Literal); ok {
			p.recordFire(arg(0), event.Value, handler)
		}
		return through(connect)
	case ir.NodeOpCreateComponent, ir.NodeOpUpdateComponent, ir.NodeOpDestroyComponent:
		placed, _ := p.instanceOp(call)
		if c, ok := placed.(*ir.Call); ok {
			return []ir.Stmt{&ir.CallStmt{Call: c}}
		}
		return nil
	default:
		p.fail("a component built at run time (%s) is not placed yet", op)
		return nil
	}
}

// declaresEvent reports whether t, a node's type, is a component declaring
// the event name.
func declaresEvent(pkg *ir.Package, t *ir.Type, name string) bool {
	if t == nil {
		return true
	}
	comp, ok := t.Decl.In(pkg).(*ir.Component)
	if !ok {
		return true
	}
	return comp.EventNamed(name) != nil
}

// handedTheNode is handler as a connect taking want hands it: where want
// takes nothing and the handler takes the widget it fired on, as a GTK
// signal's does (`@toggled(b)`), a function taking nothing that calls the
// handler with node, the widget it is connected to.
func handedTheNode(handler ir.Expr, want *ir.Type, node ir.Expr) ir.Expr {
	ht := handler.ExprType()
	if want == nil || want.Kind != ir.TypeFunc || want.Sig == nil || len(want.Sig.Params) != 0 ||
		ht == nil || ht.Kind != ir.TypeFunc || ht.Sig == nil || len(ht.Sig.Params) == 0 {
		return handler
	}
	call := &ir.Call{Type: ht.Sig.Return, Callee: handler}
	for range ht.Sig.Params {
		call.Args = append(call.Args, ir.CallArg{Value: ir.CloneExprSharingDecls(node)})
	}
	return &ir.Lambda{Type: want, Func: &ir.Func{Block: []ir.Stmt{&ir.CallStmt{Call: call}}}}
}

// through is the protocol call a node operation carried, as a statement:
// protocolSplice answers a call or a return's value, and an operation's is
// the call it makes.
func through(e ir.Expr) []ir.Stmt {
	c, _ := e.(*ir.Call)
	return []ir.Stmt{&ir.CallStmt{Call: c}}
}

// platformCall is the platform's op with node as its operand.
func (p *placement) platformCall(op ir.ProtocolOp, node ir.Expr) []ir.Stmt {
	fn := p.plat.Op(op)
	if fn == nil {
		p.fail("a node is %sed at the program's root, and the platform declares no #[gen.protocol(%s)]", op, op)
		return nil
	}
	spliced, err := protocolSplice(p.pkg, fn, []ir.Expr{node}, p.language)
	if err != nil {
		p.fail("%v", err)
		return nil
	}
	return through(spliced)
}

// insertBefore puts child into parent ahead of ref, a node or null for the
// end, through the parent's insertBefore -- or its append, at the end.
func (p *placement) insertBefore(parent, child, ref ir.Expr) []ir.Stmt {
	comp, _ := parent.ExprType().Decl.In(p.pkg).(*ir.Component)
	var insert, appendFn *ir.Func
	if comp != nil {
		insert, appendFn = comp.Protocol.Op(ir.ProtocolInsertBefore), comp.Protocol.Op(ir.ProtocolAppend)
	}
	if insert == nil && appendFn == nil {
		insert, appendFn = p.rootContainerOp(parent, ir.ProtocolInsertBefore), p.rootContainerOp(parent, ir.ProtocolAppend)
	}
	// A container holding one child -- a frame, a scroll -- renders a slot
	// into a box of the contents protocol's, which its ops make the
	// container's child the first time.
	if insert == nil && comp != nil && comp.Intrinsic != "" {
		insert, appendFn = p.contentsOp(ir.ProtocolInsertBefore), p.contentsOp(ir.ProtocolAppend)
	}
	if insert == nil || appendFn == nil {
		p.fail("%s places a child a render slot renders, and declares no #[gen.protocol(insertBefore)] and append to", componentName(p.pkg, parent.ExprType()))
		return nil
	}
	appended, err := protocolSplice(p.pkg, appendFn, []ir.Expr{parent, child}, p.language)
	if err != nil {
		p.fail("%v", err)
		return nil
	}
	rt := ref.ExprType()
	if rt == nil || rt.Kind != ir.TypeOption {
		inserted, err := protocolSplice(p.pkg, insert, []ir.Expr{parent, child, ref}, p.language)
		if err != nil {
			p.fail("%v", err)
			return nil
		}
		return through(inserted)
	}
	before := &ir.Conversion{Type: rt.Elems[0], Operand: ir.CloneExprSharingDecls(ref)}
	inserted, err := protocolSplice(p.pkg, insert, []ir.Expr{ir.CloneExprSharingDecls(parent), ir.CloneExprSharingDecls(child), before}, p.language)
	if err != nil {
		p.fail("%v", err)
		return nil
	}
	return []ir.Stmt{&ir.If{
		Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinEq, Left: ref, Right: &ir.Literal{Type: ir.TypNull}},
		Body: through(appended),
		Else: through(inserted),
	}}
}

// rootContainerOp is op of the container #[gen.protocol(contents)] makes,
// where parent is typed only as a node: a slot rendering at its component's
// top renders into that container (intoContents). Nil otherwise.
func (p *placement) rootContainerOp(parent ir.Expr, op ir.ProtocolOp) *ir.Func {
	if comp, _ := parent.ExprType().Decl.In(p.pkg).(*ir.Component); comp != nil && comp.Intrinsic != "" {
		return nil
	}
	contents := p.plat.Op(ir.ProtocolContents)
	if contents == nil {
		return nil
	}
	box, _ := contents.Return.Decl.In(p.pkg).(*ir.Component)
	return box.Protocol.Op(op)
}

// contentsOp is op of the container #[gen.protocol(contents)] makes, or nil.
func (p *placement) contentsOp(op ir.ProtocolOp) *ir.Func {
	contents := p.plat.Op(ir.ProtocolContents)
	if contents == nil {
		return nil
	}
	box, _ := contents.Return.Decl.In(p.pkg).(*ir.Component)
	return box.Protocol.Op(op)
}

// unwrittenHandler reports whether h is a handler the program did not
// write: the bodyless function lowering attaches in its place.
func unwrittenHandler(pkg *ir.Package, h ir.Expr) bool {
	id, ok := h.(*ir.Ident)
	if !ok {
		return false
	}
	fn, ok := id.Sym.In(pkg).(*ir.Func)
	return ok && len(fn.Block) == 0 && fn.Foreign.Name == "" && fn.Intrinsic == ""
}

func componentName(pkg *ir.Package, t *ir.Type) string {
	if t != nil {
		if c, ok := t.Decl.In(pkg).(*ir.Component); ok {
			return c.Name
		}
	}
	return "the node"
}

func litValue(l *ir.Literal) string {
	if l == nil {
		return "a node"
	}
	return l.Value
}
