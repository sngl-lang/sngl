package testutil

import (
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

// Roots is what a platform harness builds a checked fixture from: the
// program, where the package body renders something, and otherwise each
// component the fixture declares, built as a test build roots it -- with no
// call site, each prop holding its default or its type's zero.
//
// A package with no body has no root, and the generators then emit every
// component as an entry nothing renders, which no build does: a component
// binding a two-way prop of a generic one reached Go with its T unbound. A
// component another one renders is not a root either: it is built where that
// one renders it, as a program builds it -- `framed`, a wrapper rendering a
// page, means nothing outside the stack it is written in. Nor is a generic
// one, since nothing would bind its type parameters.
func Roots(pkg *ir.Package) []string {
	if len(pkg.Body) > 0 {
		return []string{""}
	}
	rendered := map[*ir.Component]bool{}
	for _, c := range pkg.Components {
		_ = ir.Walk(c, func(n ir.Node) error {
			if x, ok := n.(*ir.NodeInst); ok && x.Component.In(pkg) != c {
				rendered[x.Component.In(pkg)] = true
			}
			return nil
		})
	}
	var roots []string
	for _, c := range pkg.Components {
		if rendered[c] || c.PkgPath() != "" || len(c.TypeParams) > 0 || c.Primitive() || c.Builtin != ir.BuiltinNone {
			continue
		}
		roots = append(roots, c.Name)
	}
	if len(roots) == 0 {
		return []string{""}
	}
	return roots
}

// RootAt has pkg, a build (ir.BuildOf), render root, one of Roots, and
// answers the options telling the generator so; nil options, and pkg as it
// stands, for the program.
func RootAt(pkg *ir.Package, root string) (*ir.Package, *ir.StructLit) {
	if root == "" {
		return pkg, nil
	}
	build.IsolateRootComponent(pkg, root)
	opts := &ir.StructLit{}
	codegen.SetOptionField(opts, "rootComponent", root)
	return pkg, opts
}
