package ir

import "slices"

// ReachedMarks are the facts the declarations a program reaches carry for a
// build to act on, read before anything folds or inlines: a component the
// lowering inlines into its caller, and a func the optimizer folds a call of
// away, leave no node naming them, and what they said the app needs went
// with them. A fact collected at emit time alone was true only of a native,
// which nothing inlines.
type ReachedMarks struct {
	// Dependencies are the #[android.dependency] coordinates.
	Dependencies []string `json:",omitempty"`
}

// NoteReachedMarks records on pkg what the declarations its body reaches
// carry, following each call into the func it calls and each node into the
// component it instantiates. It adds to what is there, so a later phase may
// note again.
func NoteReachedMarks(pkg *Package) {
	seen := map[Symbol]bool{}
	var visit func(n Node) error
	note := func(info *DeclInfo) {
		for _, d := range info.Dependencies {
			if !slices.Contains(pkg.Reached.Dependencies, d) {
				pkg.Reached.Dependencies = append(pkg.Reached.Dependencies, d)
			}
		}
	}
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(pkg); fn != nil && !seen[fn] {
				seen[fn] = true
				note(&fn.DeclInfo)
				return Walk(fn.Block, visit)
			}
		case *NodeInst:
			if c := x.Component.In(pkg); c != nil && !seen[c] {
				seen[c] = true
				note(&c.DeclInfo)
				return Walk(c.Stmts, visit)
			}
		}
		return nil
	}
	_ = Walk(pkg.Body, visit)
	if root := pkg.RootDecl(); root != nil {
		_ = Walk(root.Stmts, visit)
	}
	for _, v := range pkg.Vars {
		_ = Walk(v.Init, visit)
	}
}
