package lower

import (
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// EventNulls hands each component that asks whether an event of its own is
// null the answer, as a bool prop its call sites set. An event is answered by
// substitution, so it is no value a body can compare, and what it was given is
// known only where the component is instantiated: `false` where a handler is
// written, and where a function is given by name, whether that function is
// null. That may be one of the caller's own events, which asks the caller's
// callers in turn, round after round until none is left to ask.
//
// It runs before anything inlines, as DataFamilies does, so a spliced body and
// an instance built at run time are handed the answer alike.
func EventNulls(pkg *ir.Package, reach *ir.Reached) error {
	if pkg == nil {
		return nil
	}
	var comps []*ir.Component
	seen := map[*ir.Package]bool{}
	var visit func(p *ir.Package)
	visit = func(p *ir.Package) {
		if p == nil || seen[p] {
			return
		}
		seen[p] = true
		for _, c := range p.Components {
			if c != nil && (p == pkg || reach.Has(c)) {
				comps = append(comps, c)
			}
		}
		for _, imp := range p.Imports {
			visit(imp.Pkg)
		}
	}
	visit(pkg)

	answers := map[*ir.Component]map[string]*ir.Param{}
	for {
		fresh := map[*ir.Component][]string{}
		for _, c := range comps {
			err := ir.RewriteExprs(c, func(e ir.Expr) (ir.Expr, error) {
				event, present, ok := ir.NullTestedEvent(e)
				if !ok {
					return e, nil
				}
				sym := answers[c][event.Name]
				if sym == nil {
					sym = &ir.Param{Name: "__null_" + event.Name, Type: ir.TypBool}
					if answers[c] == nil {
						answers[c] = map[string]*ir.Param{}
					}
					answers[c][event.Name] = sym
					fresh[c] = append(fresh[c], event.Name)
					c.Props = append(c.Props, &ir.Prop{Name: sym.Name, Type: ir.TypBool, Default: boolLit(true), DefaultWritten: true, Sym: sym})
				}
				var out ir.Expr = &ir.Ident{Name: sym.Name, Type: ir.TypBool, Sym: ir.SymRef(sym)}
				if present {
					out = &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: out}
				}
				return out, nil
			})
			if err != nil {
				return err
			}
		}
		if len(fresh) == 0 {
			return nil
		}
		answer := func(n ir.Node) error {
			inst, ok := n.(*ir.NodeInst)
			if !ok {
				return nil
			}
			for _, name := range fresh[inst.Component.In(pkg)] {
				h := inst.HandlerArg(name)
				if h == nil {
					continue
				}
				var null ir.Expr = boolLit(false)
				if fn := h.Named(); fn != nil {
					null = &ir.Binary{Type: ir.TypBool, Op: ast.BinEq, Left: ir.CloneExprSharingDecls(fn), Right: &ir.Literal{Type: ir.TypNull, Value: "null"}}
				}
				inst.Props = append(inst.Props, ir.Arg{Name: answers[inst.Component.In(pkg)][name].Name, Value: null})
			}
			return nil
		}
		if err := ir.Walk(pkg, answer); err != nil {
			return err
		}
		for _, c := range comps {
			if c.PkgPath() == pkg.Path {
				continue
			}
			if err := ir.Walk(c, answer); err != nil {
				return err
			}
		}
	}
}

func boolLit(b bool) *ir.Literal {
	return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(b)}
}
