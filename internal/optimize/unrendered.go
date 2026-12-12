package optimize

import "duckfam.us/sngl/ir"

// unrenderedNodes are the calls and names in the components a build renders
// nowhere once folding is done, which the lowering drops with their bodies:
// one no node or name reaches from the build's body, its root component or
// a declaration outside every component -- a branch the target's host folded
// away held its only node -- and a class component (ir.HostClass) whose
// class is another language's, which the lowering drops where it is
// rendered, as a service draws nothing (an activity, and one the program
// reads, it declines). Nil where every component is its own entry point: a
// build with no body and no root, which the lowering keeps whole.
//
// Asked only of a build with a call to decline, so what it walks costs a
// program that has none nothing.
func unrenderedNodes(pkg *ir.Package, language string) map[ir.Node]bool {
	root := pkg.RootDecl()
	if root == nil && len(pkg.Body) == 0 {
		return nil
	}
	named := func(n ir.Node) *ir.Component {
		switch x := n.(type) {
		case *ir.NodeInst:
			return x.Component.In(pkg)
		case *ir.Ident:
			c, _ := x.Sym.In(pkg).(*ir.Component)
			return c
		}
		return nil
	}
	// What each component names, and how often each is named outside every
	// component: the whole package's count less each component's own.
	outside := map[*ir.Component]int{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c := named(n); c != nil {
			outside[c]++
		}
		return nil
	})
	names := map[*ir.Component][]*ir.Component{}
	for _, c := range pkg.Components {
		if c == nil {
			continue
		}
		_ = ir.Walk(c, func(n ir.Node) error {
			if nc := named(n); nc != nil {
				names[c] = append(names[c], nc)
				outside[nc]--
			}
			return nil
		})
	}
	rendered := map[*ir.Component]bool{}
	var queue []*ir.Component
	render := func(c *ir.Component) {
		if c == nil || rendered[c] || foreignClass(pkg, c, language) {
			return
		}
		rendered[c] = true
		queue = append(queue, c)
	}
	render(root)
	for _, c := range pkg.Components {
		if outside[c] > 0 {
			render(c)
		}
	}
	for len(queue) > 0 {
		c := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, nc := range names[c] {
			render(nc)
		}
	}
	var out map[ir.Node]bool
	for _, c := range pkg.Components {
		if c == nil || rendered[c] {
			continue
		}
		if out == nil {
			out = map[ir.Node]bool{}
		}
		_ = ir.Walk(c, func(n ir.Node) error {
			switch n.(type) {
			case *ir.Call, *ir.Ident:
				out[n] = true
			}
			return nil
		})
	}
	return out
}

// foreignClass reports whether c is a class component whose class is in
// another language than language, by its base's declaration: a class of
// another target, which this build has no host to make.
func foreignClass(pkg *ir.Package, c *ir.Component, language string) bool {
	hc := c.HostClass
	if hc == nil || hc.Base == nil || language == "" {
		return false
	}
	sd, _ := hc.Base.Decl.In(pkg).(*ir.StructDef)
	return sd != nil && sd.Foreign.Scheme != "" && sd.Foreign.Scheme != language
}
