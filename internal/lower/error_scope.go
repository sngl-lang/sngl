package lower

import (
	"duckfam.us/sngl/ir"
)

// passErrorScope resolves a raise the checker left native -- one that reached
// no boundary in the component it was written in -- against the tree the
// instance is spliced into. Each splice is its own clone, so one declaration
// under two boundaries answers to both. A handler may be a lambda in Props by
// now (android's override substitution); only native calls are touched, and a
// lambda the program wrote never has one.
//
// A component built at run time is not spliced and its body is shared by every
// instance, so an instance of one under a handler, whose body lets a raise out,
// is refused rather than emitted with the raise going nowhere.
//
// Always on: where a raise lands is not a target's choice.
var passErrorScope = pass{
	name:    "ErrorScope",
	enabled: func(Features) bool { return true },
	apply:   lowerErrorScope,
}

func lowerErrorScope(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	st := &errorScopeState{pkg: pkg, escapes: map[*ir.Component]bool{}}
	st.stmts(pkg.Body, nil)
	for _, c := range pkg.Components {
		st.stmts(c.Stmts, nil)
	}
	return st.err
}

type errorScopeState struct {
	// pkg is the package the pass runs over, which references are read under.
	pkg *ir.Package

	escapes map[*ir.Component]bool
	err     error
}

func (st *errorScopeState) stmts(stmts []ir.Stmt, scope []*ir.EventHandler) {
	for _, s := range stmts {
		resolveRenderEscapes(s, scope)
		switch n := s.(type) {
		case *ir.ErrorBoundary:
			inner := scope
			if n.Handler != nil {
				resolveHandlerEscapes(n.Handler, scope)
				inner = append([]*ir.EventHandler{n.Handler}, scope...)
			}
			st.stmts(n.Children, inner)
			st.stmts(n.Failed, inner)
		case *ir.NodeInst:
			for i := range n.Handlers {
				resolveHandlerEscapes(&n.Handlers[i], scope)
			}
			for _, p := range n.Props {
				resolveEscapes(p.Value, scope)
			}
			inner := scope
			if len(inner) > 0 && n.Component.In(st.pkg) != nil && ir.RuntimeInstance(st.pkg, n.Component.In(st.pkg)) && st.componentEscapes(n.Component.In(st.pkg)) && st.err == nil {
				st.err = ir.Decline("", "%s: a raise in %s cannot reach the @error around this instance: %s is built at run time here, so its body is shared by every instance and answers only to the boundaries it writes itself", ir.StmtPos(n), n.Component.In(st.pkg).Name, n.Component.In(st.pkg).Name)
			}
			st.stmts(n.Children, inner)
			for _, name := range ir.SlotNames(n.Slots) {
				if sc := n.Slots[name]; sc != nil {
					st.stmts(sc.Body, inner)
				}
			}
		case *ir.If, *ir.For, *ir.Match:
			for _, b := range ir.TransparentBlocks(n) {
				st.stmts(*b, scope)
			}
		case *ir.ContextProvider:
			st.stmts(n.Children, scope)
		case *ir.SlotInst:
			st.stmts(n.Children, scope)
		case *ir.CallStmt:
			if n.Call != nil {
				resolveEscapes(n.Call, scope)
			}
		}
	}
}

func resolveHandlerEscapes(h *ir.EventHandler, scope []*ir.EventHandler) {
	if h != nil && h.Func != nil {
		resolveEscapes(h.Func, scope)
	}
}

// resolveEscapes points every raise under root that the checker left native
// at the nearest handler in scope.
func resolveEscapes(root any, scope []*ir.EventHandler) {
	if len(scope) == 0 || root == nil {
		return
	}
	_ = ir.Walk(root, func(n ir.Node) error {
		if x, ok := n.(*ir.Call); ok && x.ErrorMode == ir.ErrorPropagateNative {
			x.ErrorMode = ir.ErrorInvokeAndTerminate
			x.ResolvedHandler = scope[0]
		}
		return nil
	})
}

// resolveRenderEscapes points every render's raise in s's own expressions --
// a prop's value, a loop's list, a condition -- that its component's checker
// pass found no boundary for at the nearest handler in scope. A lambda among
// them is a handler, which resolveEscapes answers. One a component built at
// run time renders answers nothing here, its body being shared; it is left
// native rather than refused, as it was before render raises were caught.
func resolveRenderEscapes(s ir.Stmt, scope []*ir.EventHandler) {
	if len(scope) == 0 {
		return
	}
	ir.RenderCalls(s, func(c *ir.Call) {
		if c.ErrorMode == ir.ErrorRender && c.ResolvedHandler == nil {
			c.ResolvedHandler = scope[0]
		}
	})
}

// componentEscapes reports whether a raise in a handler c renders, directly or
// through the components it instantiates, reaches no handler inside c.
func (st *errorScopeState) componentEscapes(c *ir.Component) bool {
	if v, ok := st.escapes[c]; ok {
		return v
	}
	st.escapes[c] = false
	found := false
	_ = ir.Walk(c.Stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			if x.Component.In(st.pkg) != nil && x.Component.In(st.pkg) != c && st.componentEscapes(x.Component.In(st.pkg)) {
				found = true
				return ir.SkipAll
			}
		case *ir.Call:
			if x.ErrorMode == ir.ErrorPropagateNative {
				found = true
				return ir.SkipAll
			}
		}
		return nil
	})
	st.escapes[c] = found
	return found
}
