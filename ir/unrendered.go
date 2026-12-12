package ir

// UnrenderedNodes are the nodes, calls and names in the components a build
// renders nowhere once folding is done, which the lowering drops with their
// bodies:
// one no node or name reaches from the build's body, its root component or
// a declaration outside every component -- a branch the target's host folded
// away held its only node -- and a class component (HostClass) whose
// class is another language's, which the lowering drops where it is
// rendered, as a service draws nothing (an activity, and one the program
// reads, it declines). Nil where every component is its own entry point: a
// build with no body and no root, which the lowering keeps whole.
//
// A pass declining what a build cannot render or call asks it only once it
// has found something to decline, so a program with nothing costs nothing
// more (optimize's declineUnrunnableNative, lower's passForeignPrimitive).
func UnrenderedNodes(pkg *Package, language string) map[Node]bool {
	root := pkg.RootDecl()
	if root == nil && len(pkg.Body) == 0 {
		return nil
	}
	named := func(n Node) *Component {
		switch x := n.(type) {
		case *NodeInst:
			return x.Component.In(pkg)
		case *Ident:
			c, _ := x.Sym.In(pkg).(*Component)
			return c
		}
		return nil
	}
	// What each component names, and how often each is named outside every
	// component: the whole package's count less each component's own.
	outside := map[*Component]int{}
	_ = Walk(pkg, func(n Node) error {
		if c := named(n); c != nil {
			outside[c]++
		}
		return nil
	})
	names := map[*Component][]*Component{}
	for _, c := range pkg.Components {
		if c == nil {
			continue
		}
		_ = Walk(c, func(n Node) error {
			if nc := named(n); nc != nil {
				names[c] = append(names[c], nc)
				outside[nc]--
			}
			return nil
		})
	}
	rendered := map[*Component]bool{}
	var queue []*Component
	render := func(c *Component) {
		if c == nil || rendered[c] || ForeignHostClass(pkg, c.HostClass, language) {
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
	var out map[Node]bool
	for _, c := range pkg.Components {
		if c == nil || rendered[c] {
			continue
		}
		if out == nil {
			out = map[Node]bool{}
		}
		_ = Walk(c, func(n Node) error {
			switch n.(type) {
			case *Call, *Ident, *NodeInst:
				out[n] = true
			}
			return nil
		})
	}
	return out
}

// HostClassLanguage is the language hc's class is written in: the one its
// base, a native struct, is declared for; "" where that is no native struct.
func HostClassLanguage(pkg *Package, hc *HostClass) string {
	if hc == nil || hc.Base == nil {
		return ""
	}
	sd, _ := hc.Base.Decl.In(pkg).(*StructDef)
	if sd == nil {
		return ""
	}
	return sd.Foreign.Scheme
}

// ForeignHostClass reports whether hc's class is in another language than
// language, by its base's declaration: a class of another target, which a
// build in language has no host to make. A build for no language asks
// nothing of it. The inlining drops or declines one where it is rendered,
// and UnrenderedNodes counts it rendered nowhere, by this one answer.
func ForeignHostClass(pkg *Package, hc *HostClass, language string) bool {
	lang := HostClassLanguage(pkg, hc)
	return language != "" && lang != "" && lang != language
}
