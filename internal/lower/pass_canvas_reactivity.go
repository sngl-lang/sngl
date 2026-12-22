package lower

import (
	"duckfam.us/sngl/ir"
)

var passCanvasReactivity = pass{
	name:    "CanvasReactivity",
	enabled: func(c Features) bool { return c.ReactiveCanvas },
	apply:   lowerCanvasReactivity,
}

func lowerCanvasReactivity(pkg *ir.Package, _ Features, _ Options) error {
	// Not gated on pkg.UsesDrawShapes(): passShapeDraw runs first and leaves
	// no shape in the tree, so the gate answers no for every canvas there is.
	// collectCanvases finds nothing in a program with no drawing anyway.
	if pkg == nil {
		return nil
	}
	// A package-level var is state a body may write like any other, and
	// passReactivity already patches the widgets that read one. Leaving it out
	// here meant a canvas drawn from one had an empty dep set, so it was not
	// collected at all and nothing redrew it -- not a timer, and not a button
	// either.
	pkgVars := mutableVars(pkg.Vars)
	for _, comp := range pkg.Components {
		stateVars := mergeVarSets(pkgVars, mutableVars(comp.Vars))
		injectCanvasRedraws(pkg, comp.Stmts, comp.Vars, stateVars, &comp.Funcs)
	}
	injectCanvasRedraws(pkg, pkg.Body, nil, pkgVars, &pkg.Funcs)
	return nil
}

// mutableVars is the set of vars a body may write: every declared one that is
// not a const, nor untracked, a write of which redraws nothing.
func mutableVars(vars []*ir.Var) map[*ir.Var]bool {
	out := make(map[*ir.Var]bool, len(vars))
	for _, v := range vars {
		if !v.IsConst && !v.Untracked {
			out[v] = true
		}
	}
	return out
}

// mergeVarSets returns the union of two var sets, sharing neither.
func mergeVarSets(a, b map[*ir.Var]bool) map[*ir.Var]bool {
	out := make(map[*ir.Var]bool, len(a)+len(b))
	for v := range a {
		out[v] = true
	}
	for v := range b {
		out[v] = true
	}
	return out
}

// injectCanvasRedraws walks the visual tree rooted at stmts, finds canvas
// NodeInsts (CanvasDraw != nil), and for each one appends a CanvasRedrawStmt
// to every handler that mutates a var the draw func reads.
func injectCanvasRedraws(pkg *ir.Package, stmts []ir.Stmt, vars []*ir.Var, stateVars map[*ir.Var]bool, funcs *[]*ir.Func) {
	var canvases []canvasEntry
	collectCanvases(pkg, stmts, stateVars, &canvases)
	// A canvas under a branch or a loop is in its render slot's function by
	// now, flattened there by passReactivity, and a write anywhere in the
	// owner changes what it draws as much as one a plain child's does. Only
	// one painted through its protocol is redrawn from there: its redraw is
	// a read of the node, which placement holds where every function reaches
	// it, where html's names a local of the slot's render.
	if funcs != nil {
		for _, fn := range *funcs {
			if fn != nil {
				collectCanvases(pkg, fn.Block, stateVars, &canvases)
			}
		}
	}

	if len(canvases) == 0 {
		return
	}

	// Handlers on NodeInsts in the visual tree (e.g. button @click).
	injectIntoNodeHandlers(pkg, stmts, stateVars, canvases)

	// The owner's own funcs, which by now include the bodies passEffect
	// synthesized. An effect's `@mount` and a timer's `@tick` are not node
	// handlers and reach none of the walks above, so a canvas driven by one
	// was redrawn by nobody -- the state advanced and the drawing held still.
	if funcs != nil {
		injectIntoFuncs(pkg, *funcs, stateVars, canvases)
	}
}

type canvasEntry struct {
	canvas *ir.NodeInst
	deps   map[*ir.Var]bool
}

// collectCanvases walks stmts recursively and appends each canvas NodeInst
// with its reactive dep set to out.
func collectCanvases(pkg *ir.Package, stmts []ir.Stmt, stateVars map[*ir.Var]bool, out *[]canvasEntry) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if ir.IsShapeContainer(n) {
				deps := canvasStateVars(pkg, n, stateVars)
				if len(deps) > 0 {
					*out = append(*out, canvasEntry{canvas: n, deps: deps})
				}
				continue
			}
			collectCanvases(pkg, n.Children, stateVars, out)
		// A canvas is as likely to be one arm of a target test or an entry in
		// a list as it is to be a plain child.
		case *ir.If, *ir.For, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				collectCanvases(pkg, *b, stateVars, out)
			}
		// And under a wrapper, which every window's content is: each
		// override puts it in the boundary its @error is.
		case *ir.ErrorBoundary:
			collectCanvases(pkg, n.Children, stateVars, out)
			collectCanvases(pkg, n.Failed, stateVars, out)
		case *ir.ContextProvider:
			collectCanvases(pkg, n.Children, stateVars, out)
		case *ir.LocalVar:
			if paintsThrough(pkg, n.CanvasNode) {
				if deps := canvasStateVars(pkg, n.CanvasNode, stateVars); len(deps) > 0 {
					*out = append(*out, canvasEntry{canvas: n.CanvasNode, deps: deps})
				}
			}
		}
	}
}

// canvasStateVars is the state a drawing reads, so a write to any of it is a
// write the canvas has to be repainted for.
//
// Read off the shape tree rather than off a draw function, there being no draw
// function until codegen builds one. It reaches a composed shape's declaration
// body as well as the call site's own props: a shape a program declares may
// read the component's state directly, and a walk of the call sites alone sees
// only what was passed in.
func canvasStateVars(pkg *ir.Package, canvas *ir.NodeInst, stateVars map[*ir.Var]bool) map[*ir.Var]bool {
	out := make(map[*ir.Var]bool)
	seen := map[*ir.Component]bool{}
	var walk func(stmts []ir.Stmt)
	walk = func(stmts []ir.Stmt) {
		for _, s := range stmts {
			switch n := s.(type) {
			case *ir.NodeInst:
				for _, p := range n.Props {
					gatherStateVarRefs(pkg, p.Value, stateVars, out)
				}
				for _, h := range n.Handlers {
					if h.Func != nil {
						walk(h.Func.Block)
					}
				}
				// Once per declaration: a shape drawn twenty times reads the
				// same names, and a shape that renders itself would not stop.
				if n.Component.In(pkg) != nil && len(n.Component.In(pkg).Stmts) > 0 && !seen[n.Component.In(pkg)] {
					seen[n.Component.In(pkg)] = true
					walk(n.Component.In(pkg).Stmts)
				}
				walk(n.Children)
			case *ir.CallStmt:
				if n.Call == nil {
					continue
				}
				for _, arg := range n.Call.Args {
					gatherStateVarRefs(pkg, arg.Value, stateVars, out)
				}
			case *ir.If:
				gatherStateVarRefs(pkg, n.Cond, stateVars, out)
				walk(n.Body)
				walk(n.Else)
			case *ir.Match:
				gatherStateVarRefs(pkg, n.Subject, stateVars, out)
				for _, arm := range n.Arms {
					for _, p := range arm.Patterns {
						gatherStateVarRefs(pkg, p, stateVars, out)
					}
					walk(arm.Body)
				}
			case *ir.For:
				gatherStateVarRefs(pkg, n.Iter, stateVars, out)
				walk(n.Body)
				walk(n.Else)
			case *ir.ErrorBoundary:
				walk(n.Children)
			}
		}
	}
	walk(canvas.Children)
	// A canvas painted through its protocol holds its drawing as a handler.
	for _, h := range canvas.Handlers {
		if h.Func != nil && h.Func.Lowered.Paints {
			walk(h.Func.Block)
		}
	}
	return out
}

// gatherStateVarRefs walks an expression and adds any Ident that resolves to
// a known state var to out.
func gatherStateVarRefs(pkg *ir.Package, e ir.Expr, stateVars map[*ir.Var]bool, out map[*ir.Var]bool) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ir.Ident:
		if v, ok := x.Sym.In(pkg).(*ir.Var); ok && stateVars[v] {
			out[v] = true
		}
	case *ir.Binary:
		gatherStateVarRefs(pkg, x.Left, stateVars, out)
		gatherStateVarRefs(pkg, x.Right, stateVars, out)
	case *ir.Unary:
		gatherStateVarRefs(pkg, x.Operand, stateVars, out)
	case *ir.Ternary:
		gatherStateVarRefs(pkg, x.Cond, stateVars, out)
		gatherStateVarRefs(pkg, x.Then, stateVars, out)
		gatherStateVarRefs(pkg, x.Else, stateVars, out)
	case *ir.MatchExpr:
		gatherStateVarRefs(pkg, x.Subject, stateVars, out)
		for _, arm := range x.Arms {
			for _, p := range arm.Patterns {
				gatherStateVarRefs(pkg, p, stateVars, out)
			}
			gatherStateVarRefs(pkg, arm.Value, stateVars, out)
		}
	case *ir.Conversion:
		gatherStateVarRefs(pkg, x.Operand, stateVars, out)
	case *ir.CConvert:
		gatherStateVarRefs(pkg, x.Operand, stateVars, out)
	case *ir.Select:
		gatherStateVarRefs(pkg, x.Operand, stateVars, out)
	case *ir.Index:
		gatherStateVarRefs(pkg, x.Operand, stateVars, out)
		gatherStateVarRefs(pkg, x.Idx, stateVars, out)
	case *ir.Call:
		if x.Receiver != nil {
			gatherStateVarRefs(pkg, x.Receiver, stateVars, out)
		}
		for _, a := range x.Args {
			gatherStateVarRefs(pkg, a.Value, stateVars, out)
		}
		// Follow computed func reads transitively (e.g. circleStyle() that
		// reads a state var indirectly).
		if x.Func.In(pkg) != nil {
			for _, v := range x.Func.In(pkg).Reads {
				if stateVars[v] {
					out[v] = true
				}
			}
		}
	case *ir.StructLit:
		for _, f := range x.Fields {
			gatherStateVarRefs(pkg, f.Value, stateVars, out)
		}
	case *ir.ListLit:
		for _, el := range x.Elems {
			gatherStateVarRefs(pkg, el, stateVars, out)
		}
	case *ir.Spread:
		gatherStateVarRefs(pkg, x.Operand, stateVars, out)
	}
}

// handlerMutatedVars returns the state vars written by a handler func.
// Uses Func.Writes when set (checker-populated); otherwise walks the block.
func handlerMutatedVars(pkg *ir.Package, fn *ir.Func, stateVars map[*ir.Var]bool) map[*ir.Var]bool {
	out := make(map[*ir.Var]bool)
	if len(fn.Writes) > 0 {
		for _, v := range fn.Writes {
			if stateVars[v] {
				out[v] = true
			}
		}
		return out
	}
	gatherBlockMutations(pkg, fn.Block, stateVars, out)
	return out
}

// gatherBlockMutations walks a statement list for direct Assign/Toggle writes
// to state vars.
func gatherBlockMutations(pkg *ir.Package, stmts []ir.Stmt, stateVars map[*ir.Var]bool, out map[*ir.Var]bool) {
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.Assign:
			if id, ok := n.Target.(*ir.Ident); ok {
				if v, ok2 := id.Sym.In(pkg).(*ir.Var); ok2 && stateVars[v] {
					out[v] = true
				}
			}
		case *ir.Toggle:
			if id, ok := n.Target.(*ir.Ident); ok {
				if v, ok2 := id.Sym.In(pkg).(*ir.Var); ok2 && stateVars[v] {
					out[v] = true
				}
			}
		case *ir.CallStmt:
			// A handler that calls an action writes whatever the action
			// writes. Handler funcs are synthesized during lowering, after the
			// checker filled in Writes, so theirs is empty and the write has
			// to be read off the callee -- `@click { press(k) }` mutates
			// everything `press` does.
			if n.Call != nil && n.Call.Func.In(pkg) != nil {
				for _, v := range n.Call.Func.In(pkg).Writes {
					if stateVars[v] {
						out[v] = true
					}
				}
			}
		case *ir.If, *ir.For, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				gatherBlockMutations(pkg, *b, stateVars, out)
			}
		}
	}
}

// injectIntoNodeHandlers walks the visual tree and injects CanvasRedrawStmt
// into event handlers on NodeInsts (a button's @click, a canvas's own) and into a
// boundary's own @error -- a window's included, which every window override
// wraps its content in -- since a write there changes what a canvas draws as
// much as a click does.
func injectIntoNodeHandlers(pkg *ir.Package, stmts []ir.Stmt, stateVars map[*ir.Var]bool, canvases []canvasEntry) {
	inject := func(fn *ir.Func) {
		if fn == nil {
			return
		}
		mutated := handlerMutatedVars(pkg, fn, stateVars)
		for _, e := range canvases {
			if varsOverlap(mutated, e.deps) {
				fn.Block = append(fn.Block, &ir.CanvasRedrawStmt{Canvas: e.canvas})
			}
		}
	}
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			for i := range n.Handlers {
				inject(n.Handlers[i].Func)
			}
			// A canvas's own @click writes what it draws as often as a
			// button does; its children are the drawing, and hold no
			// handler.
			if ir.IsShapeContainer(n) {
				continue
			}
		case *ir.ErrorBoundary:
			if n.Handler != nil {
				inject(n.Handler.Func)
			}
		}
		for _, b := range ir.ViewBlocks(s) {
			injectIntoNodeHandlers(pkg, *b, stateVars, canvases)
		}
	}
}

func varsOverlap(a, b map[*ir.Var]bool) bool {
	for v := range a {
		if b[v] {
			return true
		}
	}
	return false
}

// injectIntoFuncs appends a redraw to each of an owner's funcs that writes a
// var a canvas draws from, and to each lambda body inside one.
//
// The lambda half is where a timer lands: a tick reaches the emitter as the
// closure handed to the host scheduler, so the write is a statement of the
// lambda and not of the func holding it.
//
// `Writes` is the gate, and it governs the func and its lambdas together.
// gatherBlockMutations credits a call to its callee's Writes, so a handler
// calling `bump()` already redraws for whatever bump writes -- and the checker's
// effect walk descends into a lambda, so bump's Writes covers a lambda written
// inside it too. Injecting into either as well rasterizes the surface more than
// once per click, the extra times against half-applied state.
//
// What has no Writes is what the checker never saw: the bodies lowering
// synthesized, which is an effect's mount and the tick closure inside it. Those
// are exactly the ones nothing credits to a caller, so they get one of their
// own -- which is why the gate is asked once, per owner func, rather than twice
// with different answers.
func injectIntoFuncs(pkg *ir.Package, funcs []*ir.Func, stateVars map[*ir.Var]bool, canvases []canvasEntry) {
	for _, fn := range funcs {
		if fn == nil || len(fn.Writes) > 0 {
			continue
		}
		redrawIfWrites(pkg, &fn.Block, stateVars, canvases)
		for _, l := range lambdaFuncsIn(fn.Block) {
			redrawIfWrites(pkg, &l.Block, stateVars, canvases)
		}
	}
}

// redrawIfWrites appends one redraw per canvas whose draw reads a var block
// writes.
func redrawIfWrites(pkg *ir.Package, block *[]ir.Stmt, stateVars map[*ir.Var]bool, canvases []canvasEntry) {
	mutated := map[*ir.Var]bool{}
	gatherBlockMutations(pkg, *block, stateVars, mutated)
	for _, e := range canvases {
		if varsOverlap(mutated, e.deps) {
			*block = append(*block, &ir.CanvasRedrawStmt{Canvas: e.canvas})
		}
	}
}

// lambdaFuncsIn returns every lambda body inside block, at any depth. Flat
// rather than recursive on purpose: a nested pair is then visited once each by
// the caller instead of once per level of nesting.
func lambdaFuncsIn(block []ir.Stmt) []*ir.Func {
	var out []*ir.Func
	_ = ir.Walk(block, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && l.Func != nil {
			out = append(out, l.Func)
		}
		return nil
	})
	return out
}
