package lower

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passHeardEvents answers each `events.heard` no splice did, in a component
// built at run time: its one body serves every instantiation, so the event is
// heard where any of them hears it. One with none, the root of a library or
// of a test, is instantiated by code this build does not see.
//
// Always on: an unanswered one has no spelling on any target.
var passHeardEvents = pass{
	name:    "HeardEvents",
	enabled: func(Features) bool { return true },
	apply:   lowerHeardEvents,
}

func lowerHeardEvents(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	asks := slices.ContainsFunc(pkg.Components, func(c *ir.Component) bool {
		found := false
		_ = ir.WalkExprs(c, func(e ir.Expr) error {
			found = found || ir.HeardEvent(e) != nil
			return nil
		})
		return found
	})
	if !asks {
		return nil
	}
	type event struct {
		of   *ir.Component
		name string
	}
	type site struct {
		inst *ir.NodeInst
		in   *ir.Component
	}
	sites := map[*ir.Component][]site{}
	within := map[*ir.NodeInst]*ir.Component{}
	for _, c := range pkg.Components {
		_ = ir.Walk(c, func(n ir.Node) error {
			if inst, ok := n.(*ir.NodeInst); ok {
				within[inst] = c
			}
			return nil
		})
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok {
			c := inst.Component.In(pkg)
			sites[c] = append(sites[c], site{inst, within[inst]})
		}
		return nil
	})
	answering := map[event]bool{}
	var heard func(ev event) bool
	heard = func(ev event) bool {
		// What a recursion only passes on to itself is nobody's answer.
		if answering[ev] {
			return false
		}
		answering[ev] = true
		defer delete(answering, ev)
		insts := sites[ev.of]
		return len(insts) == 0 || slices.ContainsFunc(insts, func(s site) bool {
			asked, always := hearers(pkg, s.inst.Handler(ev.name))
			return always || slices.ContainsFunc(asked, func(id *ir.Ident) bool { return heard(event{s.in, id.Name}) })
		})
	}
	for _, c := range pkg.Components {
		err := ir.RewriteExprs(c, func(e ir.Expr) (ir.Expr, error) {
			if ev := ir.HeardEvent(e); ev != nil {
				return boolLit(heard(event{c, ev.Name})), nil
			}
			return e, nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// answerHeard writes in root, a body spliced at site, the answer to each
// `events.heard` it asks of its own events.
func answerHeard(pkg *ir.Package, root any, site *ir.NodeInst) {
	_ = ir.RewriteExprs(root, func(e ir.Expr) (ir.Expr, error) {
		event := ir.HeardEvent(e)
		if event == nil {
			return e, nil
		}
		asked, always := hearers(pkg, site.Handler(event.Name))
		if always || len(asked) == 0 {
			return boolLit(always), nil
		}
		call := e.(*ir.Call)
		var answer ir.Expr
		for _, id := range asked {
			ask := *call
			ask.Args = []ir.CallArg{call.Args[0]}
			ask.Args[0].Value = &ir.Ident{Name: id.Name, Type: id.Type, Sym: id.Sym}
			if answer == nil {
				answer = &ask
			} else {
				answer = &ir.Binary{Type: ir.TypBool, Op: ast.BinOr, Left: answer, Right: &ask}
			}
		}
		return answer, nil
	})
}

// hearers is the events a handler does nothing but raise, any of which being
// heard is what makes it do something; always says it does something besides.
func hearers(pkg *ir.Package, h *ir.Func) (asked []*ir.Ident, always bool) {
	if h == nil {
		return nil, false
	}
	for _, s := range h.Block {
		event, call := ir.Raised(s)
		if event == nil || slices.ContainsFunc(call.Args, func(a ir.CallArg) bool { return !Droppable(pkg, a.Value) }) {
			return nil, true
		}
		asked = append(asked, call.Callee.(*ir.Ident))
	}
	return asked, false
}

func boolLit(b bool) *ir.Literal {
	return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(b)}
}
