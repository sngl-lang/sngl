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

func lowerAllPropBindings(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	walkPackage(pkg, walkFuncs{
		stmts: rewritePropBindingStmts,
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
			if !ok || inst.Component == nil || own[inst.Component] || seen[inst.Component] {
				return nil
			}
			c := inst.Component
			seen[c] = true
			if len(c.Stmts) == 0 {
				return nil
			}
			c.Stmts = rewritePropBindingStmts(c.Stmts)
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
func rewritePropBindingStmts(stmts []ir.Stmt) []ir.Stmt {
	ir.WalkView(stmts, func(s ir.Stmt) bool {
		if n, ok := s.(*ir.NodeInst); ok && len(n.Bindings) > 0 {
			lowerPropBindings(n)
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
func lowerPropBindings(inst *ir.NodeInst) {
	comp := inst.Component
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
			comp.Stmts = rewritePropBindingStmts(comp.Stmts)
			rewritePropMutationsToEmit(comp, b.PropName, prop.Type)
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
					Value: &ir.Ident{Name: paramName, Type: pt, Sym: param},
				}},
				Synthesized: true,
			},
		})
	}

	inst.Bindings = nil
}

// bodyHasEmitFor reports whether stmts (recursively) contain an ir.Emit
// with the given name. Used to detect whether rewritePropMutationsToEmit
// actually inserted any emits for the prop.
func bodyHasEmitFor(stmts []ir.Stmt, name string) bool {
	has := func(f *ir.Func) bool { return f != nil && bodyHasEmitFor(f.Block, name) }
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.Emit:
			if n.Name == name {
				return true
			}
		case *ir.NodeInst:
			for _, h := range n.Handlers {
				if has(h.Func) {
					return true
				}
			}
			if slices.ContainsFunc(propLambdas(n), has) {
				return true
			}
		case *ir.ErrorBoundary:
			if n.Handler != nil && has(n.Handler.Func) {
				return true
			}
		}
		for _, b := range ir.ViewBlocks(s) {
			if bodyHasEmitFor(*b, name) {
				return true
			}
		}
	}
	return false
}

// rewritePropMutationsToEmit rewrites every Assign/Toggle targeting propName
// in comp.Body and comp.Funcs to emit the corresponding event instead.
func rewritePropMutationsToEmit(comp *ir.Component, propName string, propType *ir.Type) {
	prop := propRef{name: propName}
	for _, p := range comp.Props {
		if p.Name == propName {
			prop.sym = p.Sym
		}
	}
	n := 0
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
			out = append(out, rewriteStmtPropMutation(s, prop, propType, walk))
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
		cur = &ir.Ident{Name: wrote.Name, Type: propType, Sym: wrote, Synthesized: true}
	}
	// Named for the component as well as the prop: a component forwarding
	// its own `:pending` to a query reports it from the handler the query's
	// report is spliced into, and two `__pending_wrote0`s met in one scope.
	tmp := &ir.Var{Name: "__" + compName + "_" + prop.name + wroteMark + strconv.Itoa(*n), Type: propType, Synthesized: true}
	*n++
	return &ir.LocalVar{Name: tmp.Name, Type: propType, Init: newVal(cur), Sym: tmp},
		&ir.Emit{Name: prop.name, Args: []ir.CallArg{{Value: &ir.Ident{Name: tmp.Name, Type: propType, Sym: tmp, Synthesized: true}}}},
		true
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
			id.Name, id.Sym = wrote.Name, wrote
		}
		return nil
	})
}

// propRef is a prop as a block reads it: by its symbol, or by name where a
// lowering wrote the read with none. A parameter of a lambda in the block
// is a symbol of its own, whatever it is called.
type propRef struct {
	name string
	sym  *ir.Param
}

func (p propRef) is(e ir.Expr) bool {
	id, ok := e.(*ir.Ident)
	if !ok || id.Name != p.name {
		return false
	}
	if id.Sym == nil {
		return true
	}
	return p.sym != nil && id.Sym == ir.Symbol(p.sym)
}

// rewriteStmtPropMutation converts Assign/Toggle targeting propName nested in
// s into an Emit, recursing into nested blocks.
func rewriteStmtPropMutation(s ir.Stmt, prop propRef, propType *ir.Type, walk func([]ir.Stmt) []ir.Stmt) ir.Stmt {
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
		Op:    assignOpToBinOp(op),
		Left:  target,
		Right: value,
		Type:  typ,
	}
}

func assignOpToBinOp(op ast.AssignOp) ast.BinaryOp {
	switch op {
	case ast.AssignAdd:
		return ast.BinAdd
	case ast.AssignSub:
		return ast.BinSub
	case ast.AssignMul:
		return ast.BinMul
	case ast.AssignDiv:
		return ast.BinDiv
	case ast.AssignMod:
		return ast.BinMod
	default:
		return ast.BinAdd
	}
}

// findBidiProp finds a bidirectional prop by name on comp.
func findBidiProp(comp *ir.Component, name string) *ir.Prop {
	for _, p := range comp.Props {
		if p.Name == name && p.Bidirectional {
			return p
		}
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
		ir.RewriteBlocks(pkg, foldWrites)
		return nil
	},
}

func foldWrites(stmts []ir.Stmt) []ir.Stmt {
	for i := 0; i+1 < len(stmts); i++ {
		lv, ok := stmts[i].(*ir.LocalVar)
		if !ok || lv.Sym == nil || lv.Init == nil || !heldWrite(lv) {
			continue
		}
		as, ok := stmts[i+1].(*ir.Assign)
		if !ok || as.Op != ast.AssignSet {
			continue
		}
		if id, ok := as.Value.(*ir.Ident); !ok || id.Sym != lv.Sym || readsOf(stmts[i+1:], lv.Sym) != 1 {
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
func readsOf(stmts []ir.Stmt, sym ir.Symbol) int {
	n := 0
	_ = ir.WalkExprs(stmts, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok && id.Sym == sym {
			n++
		}
		return nil
	})
	return n
}
