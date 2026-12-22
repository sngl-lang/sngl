package lower

import (
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passPropBindings transforms NodeInst.Bindings into @event+handler pairs
// so downstream codegen sees normal EventHandler IR.
//
// Always enabled; runs after PlatformExtensionBody so stdlib component bodies
// are already populated, and before NoToggle so Toggle stmts in component
// bodies can be rewritten to Emit nodes before they're further desugared.
var passPropBindings = pass{
	name:    "PropBindings",
	enabled: func(Features) bool { return true },
	apply:   lowerAllPropBindings,
}

// passInstancePlaces reports a write inside a two-way prop -- `tags.push(x)`,
// `tags[0] = x` -- from a component built at run time. Spliced, the prop is
// the caller's state and the write lands in it; built, it is a cell of the
// instance's own, or on android a parameter Kotlin will not write, and the
// caller heard nothing.
var passInstancePlaces = pass{
	name:    "InstancePlaces",
	enabled: func(Features) bool { return true },
	apply: func(pkg *ir.Package, _ Features, opts Options) error {
		if pkg == nil {
			return nil
		}
		for _, c := range pkg.Components {
			for _, p := range c.Props {
				if !p.Bidirectional || !hasBindingEvent(c, p.Name) {
					continue
				}
				at := reportPlaces
				// Kotlin's generator rebuilds a data class to write a field
				// of one, and reports a prop's (rebuildStructPath).
				if opts.Language == "kotlin" && p.Type != nil && p.Type.Kind == ir.TypeStruct {
					at = reportPlacesReadAfter
				}
				rewritePropMutationsToEmit(pkg, c, p.Name, p.Type, at)
			}
		}
		return nil
	},
}

func lowerAllPropBindings(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	walkPackage(pkg, walkFuncs{
		stmts: func(stmts []ir.Stmt) []ir.Stmt { return rewritePropBindingStmts(pkg, stmts) },
	})
	// A library component's body is no body of the package's, and a binding
	// written there -- an override handing its own two-way prop on to the
	// primitive it renders, `Toplevel(:visible=visible)` -- is spliced into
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
	return nil
}

// rewritePropBindingStmts lowers every node in a view that carries Bindings,
// wherever it stands in the view: a slot's population and a boundary's
// fallback are content the program wrote as much as a node's children are.
// Handlers are walked by walkPackage.
func rewritePropBindingStmts(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok && len(n.Bindings) > 0 {
			lowerPropBindings(pkg, n)
		}
		return true
	})
	return stmts
}

// lowerPropBindings transforms all PropBindings on inst into EventDecl +
// EventHandler pairs. For each PropBinding{PropName:"count", Target:steps}:
//  1. Adds EventDecl{Name:"count", Params:[prop.Type]} to the child component (idempotent).
//  2. Rewrites count+=1 / count=x / count!! in the component body/funcs to
//     ir.Emit{Name:"count", Args:[newVal]}. A platform override reports what
//     its control holds the same way, by writing the prop in the handler of
//     the host event that reported it -- `@change(e) { checked =
//     e.currentTarget.checked }` -- so nothing here guesses which event that
//     is. A primitive's own two-way prop is its platform's to write back.
//  3. Synthesizes an EventHandler{Name:"count"} on inst that writes the
//     event arg back to the binding target.
//  4. Clears inst.Bindings.
func lowerPropBindings(pkg *ir.Package, inst *ir.NodeInst) {
	comp := inst.Component.In(pkg)
	if comp == nil {
		inst.Bindings = nil
		return
	}

	for _, b := range inst.Bindings {
		prop := findBidiProp(comp, b.PropName)
		if prop == nil {
			continue
		}

		// 1. Add synthetic EventDecl to component (idempotent).
		if !hasBindingEvent(comp, b.PropName) {
			comp.Events = append(comp.Events, &ir.EventDecl{
				Name:   b.PropName,
				Params: []*ir.Param{{Name: b.PropName, Type: prop.Type}},
			})
			// 2. Rewrite prop assignments/toggles → emit in component. A body
			// handing the prop on to what it renders -- an override's
			// `Toplevel(:visible=visible)` -- writes it through that binding,
			// which is lowered first so the write it becomes is one of these:
			// left for later, it was a second report of the prop beside the
			// emit, and the node carried the handler twice.
			comp.Stmts = rewritePropBindingStmts(pkg, comp.Stmts)
			rewritePropMutationsToEmit(pkg, comp, b.PropName, prop.Type, leavePlaces)
		}

		// 3. Synthesize handler on this NodeInst -- unless step 2 already
		// did: a component binding its own two-way prop to a recursion of
		// itself lowers this node from inside its own body, and the handler
		// that lowering wrote has since become the emit that reports it.
		if slices.ContainsFunc(inst.Handlers, func(h ir.EventHandler) bool { return h.WriteBack && h.Name == b.PropName }) {
			continue
		}
		paramName := "__" + b.PropName
		// The handler is the call site's, so its parameter has the type the
		// site binds: `T` erased to `any` on a copy built at run time.
		pt := prop.Type
		if tb := ir.ComponentBindings(inst); tb != nil {
			pt = pt.Substitute(tb)
		}
		param := &ir.Param{Name: paramName, Type: pt}
		inst.Handlers = append(inst.Handlers, ir.EventHandler{
			Name:      b.PropName,
			WriteBack: true,
			Func: &ir.Func{
				Params: []*ir.Param{param},
				Block: []ir.Stmt{&ir.Assign{
					Target: b.Target,
					Op:     ast.AssignSet,
					// Sym must point to param so passInlinePure's
					// bindEventParams can substitute the call-site arg.
					Value: &ir.Ident{Name: paramName, Type: pt, Sym: ir.SymRef(param)},
				}},
				Synthesized: true,
			},
		})
	}

	inst.Bindings = nil
}

// placeWrites is what rewritePropMutationsToEmit does with a write inside the
// prop: leaves it, reports it, or reports it where the block reads the prop
// after it.
type placeWrites int

const (
	leavePlaces placeWrites = iota
	reportPlaces
	reportPlacesReadAfter
)

// rewritePropMutationsToEmit rewrites every Assign/Toggle targeting propName
// in comp.Body and comp.Funcs to emit the corresponding event instead.
func rewritePropMutationsToEmit(pkg *ir.Package, comp *ir.Component, propName string, propType *ir.Type, at placeWrites) {
	prop := propRef{pkg: pkg, name: propName}
	for _, p := range comp.Props {
		if p.Name == propName {
			prop.sym = p.Sym
		}
	}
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
		// What the body wrote last, which a read after it in this block
		// reads: the write is a report the caller answers in its own time,
		// and a component built at run time on android, whose caller writes
		// the prop back at its next recomposition, read in `value = x;
		// change(value)` the value it held before.
		// Held in a local only where something after it reads it, since a
		// handler's local is declared again wherever the handler is spliced.
		var wrote *ir.Var
		for i, s := range stmts {
			if wrote != nil {
				readWritten(s, prop, wrote)
			}
			if tmp, emit, ok := propMutation(s, comp.Name, prop, propType, wrote, &n); ok {
				if readsProp(stmts[i+1:], prop) {
					out = append(out, tmp, emit)
					wrote = tmp.Sym
				} else {
					emit.Args[0].Value = tmp.Init
					out = append(out, emit)
					wrote = nil
				}
				continue
			}
			// A write inside what the block wrote last is a write of a local,
			// so it reports here; inside the prop itself it is left a place,
			// which a spliced body writes the caller's own state through and
			// passInstancePlaces reports for the rest.
			if at == reportPlaces || wrote != nil || at == reportPlacesReadAfter && readsProp(stmts[i+1:], prop) {
				if tmp, report, ok := propPlaceMutation(s, comp.Name, prop, propType, wrote, &n); ok {
					out = append(out, report...)
					wrote = tmp
					continue
				}
			}
			out = append(out, rewriteStmtPropMutation(s, walk))
		}
		return out
	}
	comp.Stmts = walk(comp.Stmts)
	for _, fn := range comp.Funcs {
		fn.Block = walk(fn.Block)
	}
	// Walk timer handler blocks.
}

// propMutation is the report an Assign or Toggle of propName becomes: the new
// value, read from what the block wrote last where it wrote one, held in a
// local, and the emit of it.
func propMutation(s ir.Stmt, compName string, prop propRef, propType *ir.Type, wrote *ir.Var, n *int) (*ir.LocalVar, *ir.Emit, bool) {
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
	// its own `:pending` to a query reports it from the handler the query's
	// report is spliced into, and two `__pending_wrote0`s met in one scope.
	tmp := &ir.Var{Name: "__" + compName + "_" + prop.name + wroteMark + strconv.Itoa(*n), Type: propType, Synthesized: true}
	*n++
	return &ir.LocalVar{Name: tmp.Name, Type: propType, Init: newVal(cur), Sym: tmp},
		&ir.Emit{Name: prop.name, Args: []ir.CallArg{{Value: &ir.Ident{Name: tmp.Name, Type: propType, Sym: ir.SymRef(tmp), Synthesized: true}}}},
		true
}

// propPlaceMutation is the report a write inside propName becomes --
// `tags.push(x)`, `tags[0] = x`, `item.done = true`: a copy of the value,
// written, and the emit of it.
func propPlaceMutation(s ir.Stmt, compName string, prop propRef, propType *ir.Type, wrote *ir.Var, n *int) (*ir.Var, []ir.Stmt, bool) {
	place := placeWritten(s)
	if cs, ok := s.(*ir.CallStmt); ok {
		place = mutatingCallReceiver(prop.pkg, cs.Call)
	}
	root := place
	for {
		if sel, ok := root.(*ir.Select); ok {
			root = sel.Operand
		} else if ix, ok := root.(*ir.Index); ok {
			root = ix.Operand
		} else {
			break
		}
	}
	// readWritten has left a write's own root the prop, whatever wrote it last.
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
		&ir.Emit{Name: prop.name, Args: []ir.CallArg{{Value: varRef(tmp)}}},
	}, true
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
// it last. A write's target is no read.
func readWritten(s ir.Stmt, prop propRef, wrote *ir.Var) {
	targets := map[ir.Expr]bool{}
	_ = ir.Walk(s, func(n ir.Node) error {
		if t := placeWritten(n); t != nil {
			targets[t] = true
		}
		return nil
	})
	_ = ir.Walk(s, func(n ir.Node) error {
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

// rewriteStmtPropMutation converts Assign/Toggle targeting propName nested in
// s into an Emit, recursing into nested blocks.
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
		for j := range x.Handlers {
			if x.Handlers[j].Func != nil {
				x.Handlers[j].Func.Block = walk(x.Handlers[j].Func.Block)
			}
		}
		for _, f := range propLambdas(x) {
			f.Block = walk(f.Block)
		}
	case *ir.ErrorBoundary:
		if x.Handler != nil && x.Handler.Func != nil {
			x.Handler.Func.Block = walk(x.Handler.Func.Block)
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
	if p := comp.PropNamed(name); p != nil && p.Bidirectional {
		return p
	}
	return nil
}

// hasBindingEvent reports whether comp already has an event named name
// (to keep the operation idempotent when a component is used at multiple
// binding sites).
func hasBindingEvent(comp *ir.Component, name string) bool {
	for _, e := range comp.Events {
		if e.Name == name {
			return true
		}
	}
	return false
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
