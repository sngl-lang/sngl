package lower

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ir"
)

// A generic component built at run time is copied per instantiation on a
// target that does not emit a generic component (Features.GenericComponents),
// as passMonomorphize copies a function and monomorphizeStructs a struct:
// `show[int]` renders `show__int`, a declaration of its own whose props,
// events, slots, state, methods and body hold the types its call site bound.
// Emitted once with T erased, a `list[T]` prop was `[]any` on Go, which the
// call site's `[]int` is not, and `struct { v T }` had no spelling at all.
//
// The copy is made at the election, where the inliner decides an
// instantiation is built at run time, because that is the one place that
// knows: a spliced instantiation is already copied at its types by the
// splice, and a pass of its own ahead of this one would have to ask every
// question the election asks to find the same nodes. Everything after it
// reads the copy as an ordinary component: passInstanceSlots copies it again
// per content, a test reaching into it is refused as into any runtime
// instance, and android declares a composable per copy.

type componentInstance struct {
	args []*ir.Type
	comp *ir.Component
}

// instantiateRuntime points n, an instantiation elected to be built at run
// time, at its component's copy for the types it binds, making the copy the
// first time it is asked for. A component whose call site leaves a type
// parameter unbound -- a node in a body still generic -- keeps the original.
//
// A target emitting one generic component copies one all the same where a
// codec call reaches a type parameter, since the codec reads the type, and
// where it compares two values of one it binds to a type the target's own
// equality does not compare (ir.ComparesParam).
func (st *inlineCompState) instantiateRuntime(n *ir.NodeInst) error {
	c := n.Component.In(st.pkg)
	if c == nil || len(c.TypeParams) == 0 || st.genericComponents && len(st.codecs.GenericCodecs(c)) == 0 && !st.comparesBound(n, c) {
		return nil
	}
	inst, err := st.componentInstance(n)
	if err != nil || inst == nil {
		return err
	}
	if n.Handle != nil {
		n.Handle.Type = retypeComponent(st.pkg, n.Handle.Type, c, inst)
	}
	n.Component = ir.RefTo(inst)
	n.Name = inst.Name
	n.TypeArgs, n.WrittenTypeArgs = nil, nil
	return nil
}

func (st *inlineCompState) comparesBound(n *ir.NodeInst, c *ir.Component) bool {
	for _, t := range ir.ComponentBindings(n) {
		if t != nil && !t.HasTypeParam() && !ir.ComparesErased(st.pkg, t) {
			return st.compares.Reaches(c)
		}
	}
	return false
}

func (st *inlineCompState) componentInstance(n *ir.NodeInst) (*ir.Component, error) {
	c := n.Component.In(st.pkg)
	b := ir.ComponentBindings(n)
	var args []*ir.Type
	var key []string
	for _, tp := range c.TypeParams {
		t := b[tp.Name]
		if t == nil {
			// Nothing binds a family parameter at a call site with no
			// children (`kept[T, F]`), and nothing in the body reads it. A
			// built-in's body is the host's, and is not copied.
			if c.FamilyParam != nil && c.FamilyParam.ParamName == tp.Name && c.Builtin == ir.BuiltinNone {
				continue
			}
			return nil, nil
		}
		args = append(args, t)
		key = append(key, typeKey(t))
	}
	if len(args) == 0 {
		return nil, nil
	}
	for _, in := range st.compInsts[c] {
		if slices.EqualFunc(in.args, args, (*ir.Type).Equal) {
			return in.comp, nil
		}
	}
	if len(st.compInsts[c]) >= maxInstances {
		return nil, fmt.Errorf("%s: %q instantiates itself at a type it was not rendered at, or is rendered at more than %d types; this target writes a copy of a generic component per instantiation, and a recursion reaching a deeper type at every level needs one per level -- render it at the type it was given", nodePos(n), c.Name, maxInstances)
	}
	inst := ir.InstantiateComponent(c, b)
	inst.Stmts = bindLoopIdentities(st.pkg, inst.Stmts)
	retypeThis(st.pkg, inst, c)
	inst.Name = freshName(st.declNames(), c.Name+"__"+strings.Join(key, "_"))
	st.compInsts[c] = append(st.compInsts[c], componentInstance{args, inst})
	at := slices.Index(st.pkg.Components, c)
	st.pkg.Components = slices.Insert(st.pkg.Components, at+len(st.compInsts[c]), inst)
	st.onList[inst] = true
	// The copy's state and methods are what the original's were: as reactive,
	// and holding what the points-to analysis said of them.
	for i, v := range c.Vars {
		if st.reactive[v] {
			st.reactive[inst.Vars[i]] = true
		}
		carryPointsTo(st.pkg, ir.SlotVarKey(v), ir.SlotVarKey(inst.Vars[i]))
	}
	for i, f := range c.Funcs {
		carryPointsTo(st.pkg, ir.SlotReturnKey(f), ir.SlotReturnKey(inst.Funcs[i]))
	}
	if st.cycles[c] {
		// A recursion is never walked by the inliner, so the copy's own
		// renders of the cycle are pointed at their copies here.
		st.cycles[inst] = true
		st.keep[inst] = true
		ir.MarkRuntimeInstance(st.pkg, inst)
		var err error
		_ = ir.Walk(inst, func(nd ir.Node) error {
			if x, ok := nd.(*ir.NodeInst); ok && err == nil && st.cycles[x.Component.In(st.pkg)] {
				err = st.instantiateRuntime(x)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return inst, nil
}

// declNames is every name the package declares at its top level, which a
// copy's name must not take.
func (st *inlineCompState) declNames() map[string]bool {
	if st.taken == nil {
		st.taken = map[string]bool{}
		for _, c := range st.pkg.Components {
			st.taken[c.Name] = true
		}
		for _, f := range st.pkg.Funcs {
			st.taken[f.Name] = true
		}
		for _, sd := range st.pkg.Structs {
			st.taken[sd.Name] = true
		}
		for _, e := range st.pkg.Enums {
			st.taken[e.Name] = true
		}
	}
	return st.taken
}

// retypeComponent is t with every component type naming from naming to
// instead: a handle's type, under whatever list or option its count gave it.
func retypeComponent(pkg *ir.Package, t *ir.Type, from, to *ir.Component) *ir.Type {
	if t == nil {
		return nil
	}
	if t.Kind == ir.TypeComponent && t.Decl.In(pkg) == ir.Symbol(from) {
		cp := *t
		cp.Decl = ir.SymRef(to)
		cp.Elems = nil
		return &cp
	}
	return t.MapChildren(func(c *ir.Type) *ir.Type { return retypeComponent(pkg, c, from, to) })
}

// retypeThis makes a method of inst, a copy of c, take the copy as its
// `this`, and a call handing a method the component hand it the copy: the
// clone shares c's declaration where the body names it, which a target
// typing the receiver by its record reads as another component.
func retypeThis(pkg *ir.Package, inst, c *ir.Component) {
	for _, f := range inst.Funcs {
		for _, p := range append([]*ir.Param{f.RecvParam}, f.Params...) {
			if p != nil {
				p.Type = retypeComponent(pkg, p.Type, c, inst)
			}
		}
	}
	_ = ir.Walk(inst, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok && id.Sym.In(pkg) == ir.Symbol(c) {
			id.Sym = ir.SymRef(inst)
			id.Type = retypeComponent(pkg, id.Type, c, inst)
		}
		return nil
	})
}

// markCycleRuntime marks each member of a recursion cycle that c renders, and
// each one those render in turn, as built at run time. The inliner never walks
// a cycle's bodies, so an instantiation inside one never reaches the election
// that sets the mark: in `card` rendering `main` rendering `card`, only the
// member something outside the cycle renders was marked, and the other got no
// setters while its sites inside the cycle were built as instances
// (testdata/pipeline/html_mutual_recursion_prop.txtar).
func (st *inlineCompState) markCycleRuntime(c *ir.Component) {
	_ = ir.Walk(c, func(nd ir.Node) error {
		x, ok := nd.(*ir.NodeInst)
		if !ok || x.Component.In(st.pkg) == nil || !st.cycles[x.Component.In(st.pkg)] || ir.RuntimeInstance(st.pkg, x.Component.In(st.pkg)) {
			return nil
		}
		ir.MarkRuntimeInstance(st.pkg, x.Component.In(st.pkg))
		st.keep[x.Component.In(st.pkg)] = true
		st.markCycleRuntime(x.Component.In(st.pkg))
		return nil
	})
}
