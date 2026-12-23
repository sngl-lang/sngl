package lower

import (
	"iter"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passPropBindings transforms each `prop=&x` of a node into @event+handler pairs
// so downstream codegen sees an ordinary handler.
//
// Always enabled; runs after PlatformExtensionBody so stdlib component bodies
// are already populated, and before NoToggle so Toggle stmts in component
// bodies can be rewritten to Emit nodes before they're further desugared.
var passPropBindings = pass{
	name:    "PropBindings",
	enabled: func(Features) bool { return true },
	apply:   lowerAllPropBindings,
}

var passInstancePlaces = pass{
	name:    "InstancePlaces",
	enabled: func(Features) bool { return true },
	apply: func(pkg *ir.Package, _ Features, opts Options) error {
		if pkg == nil {
			return nil
		}
		for _, c := range pkg.Components {
			for p := range reported(c) {
				at := reportPlaces
				// Kotlin's generator reports a write of a bridge record's field
				// (rebuildStructPath).
				if opts.Language == "kotlin" && goRecord(pkg, p.Type) {
					at = reportPlacesReadAfter
				}
				prop := rewritePropMutationsToEmit(pkg, c, p.Name, p.Type, at)
				if opts.Language == "kotlin" && prop.readAfterWrite(c) {
					if pkg.HeldProps == nil {
						pkg.HeldProps = map[*ir.Param]bool{}
					}
					pkg.HeldProps[p.Sym] = true
				}
			}
		}
		holdForwarded(pkg)
		return nil
	},
}

// reported ranges over c's props a call site binds, once each is the plain
// prop of what it holds.
func reported(c *ir.Component) iter.Seq[*ir.Prop] {
	return func(yield func(*ir.Prop) bool) {
		for p := range c.ValueProps() {
			if c.Reports(p.Name) != nil && !yield(p) {
				return
			}
		}
	}
}

// holdForwarded holds each two-way prop a call site binds to a held one, whose
// live value is read through it.
func holdForwarded(pkg *ir.Package) {
	for grown := len(pkg.HeldProps) > 0; grown; {
		grown = false
		for _, c := range pkg.Components {
			_ = ir.Walk(c.Stmts, func(n ir.Node) error {
				inst, ok := n.(*ir.NodeInst)
				if !ok || inst.Component.In(pkg) == nil {
					return nil
				}
				for a := range inst.ValueProps() {
					p := inst.Component.In(pkg).PropNamed(a.Name)
					if p == nil || !pkg.HeldProps[p.Sym] {
						continue
					}
					for own := range reported(c) {
						if !pkg.HeldProps[own.Sym] && (propRef{pkg: pkg, name: own.Name, sym: own.Sym}).is(placeRoot(a.Value)) {
							pkg.HeldProps[own.Sym], grown = true, true
						}
					}
				}
				return nil
			})
		}
	}
}

func goRecord(pkg *ir.Package, t *ir.Type) bool {
	if t == nil || t.Kind != ir.TypeStruct {
		return false
	}
	sd, ok := t.Decl.In(pkg).(*ir.StructDef)
	return ok && sd.Foreign.Name != "" && sd.Foreign.Scheme == "" && !sd.Foreign.Marked
}

func lowerAllPropBindings(pkg *ir.Package, caps Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	walkPackage(pkg, walkFuncs{
		stmts: func(stmts []ir.Stmt) []ir.Stmt { return rewritePropBindingStmts(pkg, stmts) },
	})
	// A library component's body is no body of the package's, and a binding
	// written there -- an override handing its own two-way prop on to the
	// primitive it renders, `Toplevel(visible=visible)` -- is spliced into
	// the program with the rest of that body, after this pass. So each one
	// the program renders is lowered here too, and the bodies those render.
	// Idempotent, as it has to be for a declaration every build shares:
	// lowering a binding clears it.
	own := make(map[*ir.Component]bool, len(pkg.Components))
	for _, c := range pkg.Components {
		own[c] = true
	}
	seen := map[*ir.Component]bool{}
	var visit func(root any)
	visit = func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			inst, ok := n.(*ir.NodeInst)
			if !ok || inst.Component.In(pkg) == nil || own[inst.Component.In(pkg)] || seen[inst.Component.In(pkg)] {
				return nil
			}
			c := inst.Component.In(pkg)
			seen[c] = true
			if len(c.Stmts) == 0 {
				return nil
			}
			c.Stmts = rewritePropBindingStmts(pkg, c.Stmts)
			visit(c.Stmts)
			return nil
		})
	}
	visit(pkg)
	// Every binding is a handler now, so what each prop is from here on is the
	// value it holds, whether or not a call site bound it.
	for c := range seen {
		holdValues(c)
	}
	for _, c := range pkg.Components {
		holdValues(c)
	}
	if caps.Lambda {
		return nil
	}
	// passLambda lifts a lambda out of the component before
	// passInstancePlaces looks for the places it writes.
	for _, c := range pkg.Components {
		for p := range reported(c) {
			rewritePropMutationsToEmit(pkg, c, p.Name, p.Type, reportLambdaPlaces)
		}
	}
	return nil
}

// holdValues makes each two-way prop of c the plain prop of what it holds.
func holdValues(c *ir.Component) {
	for p := range c.ValueProps() {
		if p.TwoWay() {
			p.Type = p.Holds()
			if p.Sym != nil {
				p.Sym.TwoWay = false
			}
		}
	}
}

// rewritePropBindingStmts lowers every node in a view that binds a prop,
// wherever it stands in the view: a slot's population and a boundary's
// fallback are content the program wrote as much as a node's children are.
// Handlers are walked by walkPackage.
func rewritePropBindingStmts(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok && n.HasBindings() {
			lowerPropBindings(pkg, n)
		}
		return true
	})
	return stmts
}

// lowerPropBindings transforms every binding on inst into an event +
// handler pairs. For `count=&steps`:
//  1. Adds an event `count func(v T)` to the child component (idempotent).
//  2. Rewrites count+=1 / count=x / count!! in the component body/funcs to
//     a raise of it, `count(newVal)`. A platform override reports what
//     its control holds the same way, by writing the prop in the handler of
//     the host event that reported it -- `@change(e) { checked =
//     e.currentTarget.checked }` -- so nothing here guesses which event that
//     is. A primitive's own two-way prop is its platform's to write back.
//  3. Synthesizes a handler of `count` on inst that writes the
//     event arg back to the binding target.
//  4. Leaves the argument the plain read of the place.
func lowerPropBindings(pkg *ir.Package, inst *ir.NodeInst) {
	comp := inst.Component.In(pkg)
	// Each stays a binding until its handler is written: lowering comp's body
	// in step 2 reaches this node again where it is a recursion of comp, and
	// has to write the handler there, for the write in it to become an emit.
	for i, a := range slices.Clone(inst.Props) {
		target, name := a.Bound(), a.Name
		if target == nil {
			continue
		}
		read := func() { inst.Props[i].Value = target }
		if comp == nil {
			read()
			continue
		}
		prop := findBidiProp(comp, name)
		if prop == nil {
			read()
			continue
		}

		// 1. Add the reporting event to the component (idempotent).
		if !hasBindingEvent(comp, name) {
			report := ir.NewEvent(name, []*ir.Param{{Name: name, Type: prop.Holds()}})
			report.Report = true
			comp.Props = append(comp.Props, report)
			// 2. Rewrite prop assignments/toggles → emit in component. A body
			// handing the prop on to what it renders -- an override's
			// `Toplevel(visible=visible)` -- writes it through that binding,
			// which is lowered first so the write it becomes is one of these:
			// left for later, it was a second report of the prop beside the
			// emit, and the node carried the handler twice.
			comp.Stmts = rewritePropBindingStmts(pkg, comp.Stmts)
			rewritePropMutationsToEmit(pkg, comp, name, prop.Holds(), leavePlaces)
		}

		// 3. Synthesize handler on this NodeInst -- unless step 2 already
		// did: a component binding its own two-way prop to a recursion of
		// itself lowers this node from inside its own body, and the handler
		// that lowering wrote has since become the emit that reports it.
		read()
		if writesBack(inst, name) {
			continue
		}
		paramName := "__" + name
		// The handler is the call site's, so its parameter has the type the
		// site binds: `T` erased to `any` on a copy built at run time.
		pt := prop.Holds()
		if tb := ir.ComponentBindings(inst); tb != nil {
			pt = pt.Substitute(tb)
		}
		param := &ir.Param{Name: paramName, Type: pt}
		inst.Props = append(inst.Props, ir.Handle(name, &ir.Func{
			Params: []*ir.Param{param},
			Block: []ir.Stmt{&ir.Assign{
				Target: deepCloneExpr(target),
				Op:     ast.AssignSet,
				// Sym must point to param so passInlinePure's
				// bindEventParams can substitute the call-site arg.
				Value: &ir.Ident{Name: paramName, Type: pt, Sym: ir.SymRef(param)},
			}},
			Synthesized: true,
			Lowered:     ir.FuncLowering{WriteBack: true},
		}))
	}
}

// writesBack reports whether inst already handles the report of its prop name
// with the write-back lowerPropBindings gives it.
func writesBack(inst *ir.NodeInst, name string) bool {
	for h := range inst.Handlers() {
		if h.Name == name && h.Func().Lowered.WriteBack {
			return true
		}
	}
	return false
}

type placeWrites int

const (
	leavePlaces placeWrites = iota
	reportLambdaPlaces
	reportPlaces
	reportPlacesReadAfter
)

// rewritePropMutationsToEmit rewrites every Assign/Toggle targeting propName
// in comp.Body and comp.Funcs to emit the corresponding event instead.
func rewritePropMutationsToEmit(pkg *ir.Package, comp *ir.Component, propName string, propType *ir.Type, at placeWrites) propRef {
	prop := propRef{pkg: pkg, name: propName}
	if p := comp.PropNamed(propName); p != nil {
		prop.sym = p.Sym
	}
	report := comp.EventNamed(propName).Sym
	prop.callees(comp)
	n := 0
	_ = ir.Walk(comp, func(nd ir.Node) error {
		if lv, ok := nd.(*ir.LocalVar); ok && strings.Contains(lv.Name, "_"+propName+wroteMark) {
			n++
		}
		return nil
	})
	var walk func([]ir.Stmt) []ir.Stmt
	walk = func(stmts []ir.Stmt) []ir.Stmt {
		out := make([]ir.Stmt, 0, len(stmts))
		// What this block wrote last, which stands in for the prop in the
		// statements after it that cannot write the prop themselves.
		var wrote *ir.Var
		for i, s := range stmts {
			if wrote != nil && prop.writtenUnder(s) {
				wrote = nil
			}
			if wrote != nil {
				readWritten(s, prop, wrote)
			}
			if tmp, emit, ok := propMutation(s, comp.Name, prop, propType, report, wrote, &n); ok {
				if readsProp(stmts[i+1:], prop) {
					out = append(out, tmp, emit)
					wrote = tmp.Sym
				} else {
					emit.Call.Args[0].Value = tmp.Init
					out = append(out, emit)
					wrote = nil
				}
				continue
			}
			if at == reportPlaces || wrote != nil || at == reportPlacesReadAfter && readsProp(stmts[i+1:], prop) {
				if tmp, stmts, ok := propPlaceMutation(s, comp.Name, prop, propType, report, wrote, &n); ok {
					out = append(out, stmts...)
					wrote = tmp
					continue
				}
			}
			for _, f := range lambdaBodiesIn(s) {
				outer := at
				if at == reportLambdaPlaces {
					at = reportPlaces
				}
				f.Block = walk(f.Block)
				at = outer
			}
			out = append(out, rewriteStmtPropMutation(s, walk))
			if prop.writtenByCaller(s) {
				wrote = nil
			}
		}
		return out
	}
	comp.Stmts = walk(comp.Stmts)
	for _, fn := range comp.Funcs {
		fn.Block = walk(fn.Block)
	}
	if at == reportLambdaPlaces {
		at = reportPlaces
	}
	for _, v := range comp.Vars {
		for _, f := range lambdaBodiesIn(&ir.LocalVar{Init: v.Init}) {
			f.Block = walk(f.Block)
		}
	}
	return prop
}

// propMutation is the report an Assign or Toggle of propName becomes: the new
// value, read from what the block wrote last where it wrote one, held in a
// local, and the emit of it.
func propMutation(s ir.Stmt, compName string, prop propRef, propType *ir.Type, report *ir.Param, wrote *ir.Var, n *int) (*ir.LocalVar, *ir.CallStmt, bool) {
	var target ir.Expr
	var newVal func(cur ir.Expr) ir.Expr
	switch x := s.(type) {
	case *ir.Assign:
		if !prop.is(x.Target) {
			return nil, nil, false
		}
		target = x.Target
		newVal = func(cur ir.Expr) ir.Expr { return computeAssignNewVal(cur, x.Op, x.Value, propType) }
	case *ir.Toggle:
		if !prop.is(x.Target) {
			return nil, nil, false
		}
		target = x.Target
		newVal = func(cur ir.Expr) ir.Expr { return &ir.Unary{Op: ast.UnaryNot, Operand: cur, Type: propType} }
	default:
		return nil, nil, false
	}
	cur := target
	if wrote != nil {
		cur = &ir.Ident{Name: wrote.Name, Type: propType, Sym: ir.SymRef(wrote), Synthesized: true}
	}
	// Named for the component as well as the prop: a component forwarding
	// its own `pending` to a query reports it from the handler the query's
	// report is spliced into, and two `__pending_wrote0`s met in one scope.
	tmp := &ir.Var{Name: "__" + compName + "_" + prop.name + wroteMark + strconv.Itoa(*n), Type: propType, Synthesized: true}
	*n++
	return &ir.LocalVar{Name: tmp.Name, Type: propType, Init: newVal(cur), Sym: tmp},
		ir.Raise(report, ir.CallArg{Value: &ir.Ident{Name: tmp.Name, Type: propType, Sym: ir.SymRef(tmp), Synthesized: true}}),
		true
}

func propPlaceMutation(s ir.Stmt, compName string, prop propRef, propType *ir.Type, report *ir.Param, wrote *ir.Var, n *int) (*ir.Var, []ir.Stmt, bool) {
	place := placeWritten(s)
	if cs, ok := s.(*ir.CallStmt); ok {
		place = mutatingCallReceiver(prop.pkg, cs.Call)
	}
	root := placeRoot(place)
	if place == nil || !prop.is(root) && (wrote == nil || !isVarRef(prop.pkg, root, wrote)) {
		return nil, nil, false
	}
	var cur ir.Expr = &ir.Ident{Name: prop.name, Type: propType, Sym: ir.SymRef(prop.sym)}
	if wrote != nil {
		cur = varRef(wrote)
	}
	tmp := &ir.Var{Name: "__" + compName + "_" + prop.name + wroteMark + strconv.Itoa(*n), Type: propType, Synthesized: true}
	*n++
	_ = ir.Rewrite(s, func(nd ir.Node) (ir.Node, error) {
		if id, ok := nd.(*ir.Ident); ok && (prop.is(id) || wrote != nil && isVarRef(prop.pkg, id, wrote)) {
			return varRef(tmp), nil
		}
		return nd, nil
	})
	return tmp, []ir.Stmt{
		&ir.LocalVar{Name: tmp.Name, Type: propType, Init: ir.ValueCopy(cur), Sym: tmp},
		s,
		ir.Raise(report, ir.CallArg{Value: varRef(tmp)}),
	}, true
}

func placeRoot(place ir.Expr) ir.Expr {
	for {
		switch x := place.(type) {
		case *ir.Select:
			place = x.Operand
		case *ir.Index:
			place = x.Operand
		default:
			return place
		}
	}
}

func isVarRef(pkg *ir.Package, e ir.Expr, v *ir.Var) bool {
	id, ok := e.(*ir.Ident)
	return ok && id.Sym.In(pkg) == ir.Symbol(v)
}

// readsProp reports whether stmts read prop.
func readsProp(stmts []ir.Stmt, prop propRef) bool {
	found := false
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if prop.is(e) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// readWritten points s's reads of prop at wrote, the value the block wrote
// it last. A write's target is no read, and a lambda's may run after a later
// write.
func readWritten(s ir.Stmt, prop propRef, wrote *ir.Var) {
	targets := map[ir.Expr]bool{}
	_ = ir.Walk(s, func(n ir.Node) error {
		if t := placeWritten(n); t != nil {
			targets[t] = true
		}
		return nil
	})
	_ = ir.Walk(s, func(n ir.Node) error {
		if _, ok := n.(*ir.Lambda); ok {
			return ir.SkipDir
		}
		if id, ok := n.(*ir.Ident); ok && prop.is(id) && !targets[id] {
			id.Name, id.Sym = wrote.Name, ir.SymRef(wrote)
		}
		return nil
	})
}

// propRef is a prop as a block reads it: by its symbol, or by name where a
// lowering wrote the read with none. A parameter of a lambda in the block
// is a symbol of its own, whatever it is called.
type propRef struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg  *ir.Package
	name string
	sym  *ir.Param
	// siblings are the component's other two-way props, any of which may be
	// bound to the same place.
	siblings []propRef
	// writers and readers include what a func does through one it calls.
	writers, readers map[*ir.Func]bool
	// valueWrites and valueReads say a call of a func value may.
	valueWrites, valueReads bool
}

func (p propRef) is(e ir.Expr) bool {
	id, ok := e.(*ir.Ident)
	if !ok || id.Name != p.name {
		return false
	}
	if id.Sym.In(p.pkg) == nil {
		return true
	}
	return p.sym != nil && id.Sym.In(p.pkg) == ir.Symbol(p.sym)
}

func (p *propRef) callees(comp *ir.Component) {
	p.writers, p.readers = map[*ir.Func]bool{}, map[*ir.Func]bool{}
	for o := range comp.ValueProps() {
		if (o.TwoWay() || comp.Reports(o.Name) != nil) && o.Name != p.name {
			p.siblings = append(p.siblings, propRef{pkg: p.pkg, name: o.Name, sym: o.Sym})
		}
	}
	for grown := true; grown; {
		grown = false
		mark := func(done *bool, does bool) {
			if does && !*done {
				*done, grown = true, true
			}
		}
		for _, fn := range comp.Funcs {
			writes, reads := p.does(fn.Block)
			if writes && !p.writers[fn] {
				p.writers[fn], grown = true, true
			}
			if reads && !p.readers[fn] {
				p.readers[fn], grown = true, true
			}
		}
		_ = ir.Walk(comp, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Lambda:
				if x.Func != nil {
					writes, reads := p.does(x.Func.Block)
					mark(&p.valueWrites, writes)
					mark(&p.valueReads, reads)
				}
			case *ir.Ident:
				if fn, ok := x.Sym.In(p.pkg).(*ir.Func); ok {
					mark(&p.valueWrites, p.writers[fn])
					mark(&p.valueReads, p.readers[fn])
				}
			}
			return nil
		})
	}
}

func (p propRef) does(root any) (writes, reads bool) {
	_ = ir.Walk(root, func(n ir.Node) error {
		writes, reads = writes || p.writes(n), reads || p.reads(n)
		return nil
	})
	return writes, reads
}

func (p propRef) written(n ir.Node) bool {
	place := placeWritten(n)
	if e := eventCalled(p.pkg, n); e != nil {
		return e.Name == p.name
	}
	if x, ok := n.(*ir.Call); ok {
		place = mutatingCallReceiver(p.pkg, x)
	}
	return place != nil && p.is(placeRoot(place))
}

// eventCalled is the event n raises, as a statement or the call it holds.
func eventCalled(pkg *ir.Package, n ir.Node) *ir.Param {
	if cs, ok := n.(*ir.CallStmt); ok {
		n = cs.Call
	}
	c, ok := n.(*ir.Call)
	if !ok || c == nil {
		return nil
	}
	id, ok := c.Callee.(*ir.Ident)
	if !ok {
		return nil
	}
	if e, ok := id.Sym.In(pkg).(*ir.Param); ok && e.Event {
		return e
	}
	return nil
}

// writtenByCaller reports whether n hands control to the caller, or writes a
// place the caller may have bound the prop to as well.
func (p propRef) writtenByCaller(n ir.Node) bool {
	if e := eventCalled(p.pkg, n); e != nil {
		return e.Name != p.name
	}
	if cs, ok := n.(*ir.CallStmt); ok {
		n = cs.Call
	}
	return slices.ContainsFunc(p.siblings, func(o propRef) bool { return o.written(n) })
}

func (p propRef) writes(n ir.Node) bool {
	switch x := n.(type) {
	case *ir.Call:
		if eventCalled(p.pkg, x) != nil {
			break
		}
		if fn := x.Func.In(p.pkg); fn != nil {
			if p.writers[fn] || fn.Intrinsic == "" && fn.Purity == ir.PurityMutates && !fn.OnComponent() {
				return true
			}
		} else if x.Callee != nil && (p.valueWrites || x.Type == nil || x.Type.Kind == ir.TypeVoid) {
			return true
		}
	case *ir.Ident:
		if fn, ok := x.Sym.In(p.pkg).(*ir.Func); ok && p.writers[fn] {
			return true
		}
	}
	return p.written(n) || p.writtenByCaller(n)
}

func (p propRef) reads(n ir.Node) bool {
	switch x := n.(type) {
	case *ir.Call:
		return p.readers[x.Func.In(p.pkg)] || x.Callee != nil && p.valueReads && eventCalled(p.pkg, x) == nil
	case *ir.Ident:
		fn, ok := x.Sym.In(p.pkg).(*ir.Func)
		return p.is(x) || ok && p.readers[fn]
	}
	return false
}

// writtenUnder leaves out the write s itself is.
func (p propRef) writtenUnder(s ir.Stmt) bool {
	if ir.StmtHasAsyncCall(s) {
		return true
	}
	own, _ := s.(*ir.CallStmt)
	found := false
	_ = ir.Walk(s, func(n ir.Node) error {
		if n == ir.Node(s) || own != nil && n == ir.Node(own.Call) && (p.written(n) || eventCalled(p.pkg, n) != nil) {
			return nil
		}
		if p.writes(n) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

func (p propRef) readAfterWrite(comp *ir.Component) bool {
	found := false
	both := func(n ir.Node) bool {
		writes, reads := p.does(n)
		return reads && writes
	}
	body := func(stmts []ir.Stmt) {
		// A write reads what it is made from first, so it counts from the
		// next statement on, and a call's from the call.
		wrote, writing := false, false
		_ = ir.Walk(stmts, func(n ir.Node) error {
			if _, ok := n.(ir.Stmt); ok {
				wrote = wrote || writing
			}
			switch x := n.(type) {
			case *ir.Lambda, *ir.For:
				found = found || both(x)
			case *ir.Call:
				wrote = wrote || len(p.writers) > 0 && ir.ExprHasAsyncCall(x)
			}
			found = found || wrote && p.reads(n)
			writing = writing || p.writes(n)
			if _, ok := n.(*ir.Call); ok && !p.written(n) {
				wrote = wrote || p.writes(n)
			}
			return nil
		})
	}
	for _, fn := range comp.Funcs {
		body(fn.Block)
	}
	_ = ir.Walk(comp.Stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			for h := range x.Handlers() {
				body(h.Func().Block)
			}
		case *ir.ErrorBoundary:
			if x.Handler != nil {
				body(x.Handler.Block)
			}
		case *ir.Lambda:
			if x.Func != nil {
				body(x.Func.Block)
			}
		}
		return nil
	})
	return found
}

// rewriteStmtPropMutation converts Assign/Toggle targeting propName nested in
// s into an Emit, recursing into nested blocks but no lambda.
func rewriteStmtPropMutation(s ir.Stmt, walk func([]ir.Stmt) []ir.Stmt) ir.Stmt {
	// Every block of the view (ir.ViewBlocks), a population of a node's slot
	// among them: a table writes its `selected` from the row its list's
	// population draws, which a switch over the statement kinds here did not
	// descend into, so the write stayed a write of a prop and the call
	// site's handler landed on the body's root.
	for _, b := range ir.ViewBlocks(s) {
		*b = walk(*b)
	}
	switch x := s.(type) {
	case *ir.NodeInst:
		// A nested node's handlers, which are no block of the view.
		for h := range x.Handlers() {
			h.Func().Block = walk(h.Func().Block)
		}
	case *ir.ErrorBoundary:
		if x.Handler != nil {
			x.Handler.Block = walk(x.Handler.Block)
		}
	}
	return s
}

// computeAssignNewVal converts an assignment op + value into the new-value
// expression for the Emit payload.
func computeAssignNewVal(target ir.Expr, op ast.AssignOp, value ir.Expr, typ *ir.Type) ir.Expr {
	if op == ast.AssignSet {
		return value
	}
	return &ir.Binary{
		Op:    op.Binary(),
		Left:  target,
		Right: value,
		Type:  typ,
	}
}

// findBidiProp finds a bidirectional prop by name on comp.
func findBidiProp(comp *ir.Component, name string) *ir.Prop {
	if p := comp.PropNamed(name); p.TwoWay() {
		return p
	}
	return nil
}

// hasBindingEvent reports whether comp already has an event named name
// (to keep the operation idempotent when a component is used at multiple
// binding sites).
func hasBindingEvent(comp *ir.Component, name string) bool {
	return comp.EventNamed(name) != nil
}

// wroteMark is in the name of every local propMutation and relayWrites hold
// a write in.
const wroteMark = "_wrote"

// passFoldWrites puts back what propMutation held in a local where only the
// write reads it: the read after it was an emit of an event nobody handles,
// which inlining dropped, or the component was spliced where it stands, and
// its write a write of the caller's var. html's input reported `value` and
// then `input(value)`, and every bound field read
// `let __input_value_wrote0 = e.currentTarget.value; state.name =
// __input_value_wrote0`.
var passFoldWrites = pass{
	name:    "FoldWrites",
	enabled: func(Features) bool { return true },
	apply: func(pkg *ir.Package, _ Features, _ Options) error {
		ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt { return foldWrites(pkg, stmts) })
		return nil
	},
}

func foldWrites(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	for i := 0; i+1 < len(stmts); i++ {
		lv, ok := stmts[i].(*ir.LocalVar)
		if !ok || lv.Sym == nil || lv.Init == nil || !heldWrite(lv) {
			continue
		}
		as, ok := stmts[i+1].(*ir.Assign)
		if !ok || as.Op != ast.AssignSet {
			continue
		}
		if id, ok := as.Value.(*ir.Ident); !ok || id.Sym.In(pkg) != lv.Sym || readsOf(pkg, stmts[i+1:], lv.Sym) != 1 {
			continue
		}
		as.Value = lv.Init
		stmts = slices.Delete(stmts, i, i+1)
		i--
	}
	return stmts
}

// heldWrite reports whether lv holds a write a lowering made: a local the
// compiler declared, carrying wroteMark. A program's own local is never one,
// whatever it is called.
func heldWrite(lv *ir.LocalVar) bool {
	return lv.Sym.Synthesized && strings.Contains(lv.Name, wroteMark)
}

// readsOf counts the reads of sym in stmts.
func readsOf(pkg *ir.Package, stmts []ir.Stmt, sym ir.Symbol) int {
	n := 0
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok && id.Sym.In(pkg) == sym {
			n++
		}
		return nil
	})
	return n
}
