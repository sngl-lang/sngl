package lower

import (
	"fmt"
	"slices"

	"duckfam.us/sngl/ir"
)

// slotRender is one slot's render function and what it is where nothing
// renders the slot a second time: the statements that find what an earlier
// render left, keyed by the statement, with what stands in their place.
//
// Which it is is known only once every update has been injected, and the body
// is lowered long before that, so it is written as one that runs again and
// settled afterwards (settleSlotRenders).
type slotRender struct {
	fn    *ir.Func
	owner reactivityOwner
	// loop runs the render, inside its guard.
	loop *ir.For
	// once writes what a statement of the body becomes, nil for nothing. It
	// is asked when the slot settles, of a body updates have been injected
	// into.
	once map[ir.Stmt]func() []ir.Stmt
	// again is the vars only a further render reads.
	again []*ir.Var
	// refired says an update calls the function.
	refired bool
}

// unlessOnce leaves stmts out of a slot rendered once.
func (r *slotRender) unlessOnce(stmts ...ir.Stmt) []ir.Stmt {
	for _, s := range stmts {
		r.once[s] = nil
	}
	return stmts
}

// settleSlotRenders rewrites the render of each slot no update re-fires as the
// one render it has: the nodes made and appended where they are written, with
// no list of them kept, no instance looked up and no guard against a render
// asking for itself.
func (st *reactivityState) settleSlotRenders() {
	if !slices.ContainsFunc(st.renders, func(r *slotRender) bool { return !r.refired }) {
		return
	}
	calls := st.slotRenderCalls()
	for _, r := range st.renders {
		if r.refired || calls[r.fn] != 1 {
			continue
		}
		r.fn.Block = r.settled(r.loop.Body)
		ir.RewriteBlocks(r.fn, r.settled)
		if len(r.once) > 0 {
			panic(fmt.Sprintf("lower: %s settled as rendered once with %d statements unfound", r.fn.Name, len(r.once)))
		}
		dropped := func(v *ir.Var) bool { return slices.Contains(r.again, v) }
		switch o := r.owner.(type) {
		case compOwner:
			o.c.Vars = slices.DeleteFunc(o.c.Vars, dropped)
			st.anchors[o.c] = slices.DeleteFunc(st.anchors[o.c], dropped)
		case pkgOwner:
			o.pkg.Vars = slices.DeleteFunc(o.pkg.Vars, dropped)
		}
	}
}

// slotRenderCalls counts the calls of each render function, one in a loop or
// in another slot's render counting as many.
func (st *reactivityState) slotRenderCalls() map[*ir.Func]int {
	calls := map[*ir.Func]int{}
	var count func(root any, looped bool)
	count = func(root any, looped bool) {
		ir.Walk(root, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.For:
				if !looped {
					count(x, true)
					return ir.SkipDir
				}
			case *ir.Call:
				if fn := x.Func.In(st.pkg); fn != nil && fn.Lowered.SlotRender {
					calls[fn]++
					if looped {
						calls[fn]++
					}
				}
			}
			return nil
		})
	}
	count(st.pkg, false)
	for _, r := range st.renders {
		count(r.fn, false)
	}
	return calls
}

func (r *slotRender) settled(stmts []ir.Stmt) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range stmts {
		repl, ok := r.once[s]
		if !ok {
			out = append(out, s)
			continue
		}
		delete(r.once, s)
		if repl != nil {
			out = append(out, repl()...)
		}
	}
	return out
}
