package checker

import (
	"maps"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// reportBodyComponentCollisions reports a body-local component whose emitted
// name another declaration of this package would also emit. Asked of the
// recursion cycles only, since those are the components passNoInlineComponents
// leaves standing. Interim, removed by #198.
func (c *checker) reportBodyComponentCollisions(pkg *ir.Package) {
	if pkg == nil || len(c.bodyComps) == 0 {
		return
	}
	surviving := recursiveComponents(pkg)
	byName := map[string][]*ir.Component{}
	for _, comp := range pkg.Components {
		if surviving[comp] {
			byName[comp.Name] = append(byName[comp.Name], comp)
		}
	}
	// One report per colliding name, at whichever declaration came second.
	reported := map[string]bool{}
	for _, comp := range c.bodyComps {
		if !surviving[comp] || reported[comp.Name] {
			continue
		}
		for _, other := range byName[comp.Name] {
			if other == comp {
				continue
			}
			later, earlier := comp, other
			if comparePos(compDeclPos(other), compDeclPos(comp)) > 0 {
				later, earlier = other, comp
			}
			reported[comp.Name] = true
			c.error(compDeclPos(later), "%q is declared twice in this package and both declarations recurse, so neither is inlined away and the two would emit one host component; a body-local component is not yet renamed per body (see #198) (other declaration at %s)", comp.Name, compDeclPos(earlier))
			break
		}
	}
}

// reportBodyComponentCapture reports a body-local component that captures its
// owner's state and recurses: nothing splices a cycle, so its surviving render
// would name a var only an instance of the owner has. Same shape as
// reportBodyComponentCollisions -- a codegen limitation, not a language rule.
func (c *checker) reportBodyComponentCapture(pkg *ir.Package) {
	if pkg == nil || len(c.bodyComps) == 0 {
		return
	}
	surviving := recursiveComponents(pkg)
	owners := ir.BodyOwners(pkg)
	for _, comp := range c.bodyComps {
		if !surviving[comp] || !ir.CapturesEnclosingState(comp, owners) {
			continue
		}
		c.error(compDeclPos(comp), "%q recurses and reads the state of the body it is declared in, so it is not inlined away and the capture has no instance to read from; give it a prop instead", comp.Name)
	}
}

// comparePos orders two positions by file, then line, then column.
func comparePos(a, b ast.Pos) int {
	if a.File != b.File {
		return strings.Compare(a.File, b.File)
	}
	if a.Line != b.Line {
		return a.Line - b.Line
	}
	return a.Column - b.Column
}

// recursiveComponents is every component of pkg that reaches itself through
// the components it instantiates -- the ones a backend emits by name.
func recursiveComponents(pkg *ir.Package) map[*ir.Component]bool {
	edges := componentEdges(pkg)
	out := map[*ir.Component]bool{}
	for _, comp := range pkg.Components {
		if reachable(edges, edges[comp])[comp] {
			out[comp] = true
		}
	}
	return out
}

// componentEdges is, for each component of pkg, the components of pkg its
// body instantiates.
func componentEdges(pkg *ir.Package) map[*ir.Component]map[*ir.Component]bool {
	own := make(map[*ir.Component]bool, len(pkg.Components))
	for _, comp := range pkg.Components {
		own[comp] = true
	}
	// ir.Walk does not descend a NodeInst's Component -- that is a reference
	// edge, not ownership -- so one walk per component gives the direct edges.
	edges := make(map[*ir.Component]map[*ir.Component]bool, len(pkg.Components))
	for _, comp := range pkg.Components {
		out := map[*ir.Component]bool{}
		_ = ir.Walk(comp, func(n ir.Node) error {
			if ni, ok := n.(*ir.NodeInst); ok && ni.Component.In(pkg) != nil && own[ni.Component.In(pkg)] {
				out[ni.Component.In(pkg)] = true
			}
			return nil
		})
		edges[comp] = out
	}
	return edges
}

// reachable is from and every component reached from it.
func reachable(edges map[*ir.Component]map[*ir.Component]bool, from map[*ir.Component]bool) map[*ir.Component]bool {
	seen := map[*ir.Component]bool{}
	stack := slices.Collect(maps.Keys(from))
	for len(stack) > 0 {
		next := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[next] {
			continue
		}
		seen[next] = true
		stack = append(stack, slices.Collect(maps.Keys(edges[next]))...)
	}
	return seen
}

// reportRecursiveShapes reports a shape that draws itself, at the first
// instantiation in its body that leads back to it: shape_draw expands a
// drawing into its paint calls and has no depth to stop at.
func (c *checker) reportRecursiveShapes(pkg *ir.Package) {
	if pkg == nil {
		return
	}
	edges := componentEdges(pkg)
	for _, comp := range pkg.Components {
		if comp.Family.In(pkg) == nil || !ir.IsShapeFamily(comp.Family.In(pkg)) {
			continue
		}
		_ = ir.Walk(comp, func(n ir.Node) error {
			ni, ok := n.(*ir.NodeInst)
			if ok && ni.Component.In(pkg) != nil && reachable(edges, map[*ir.Component]bool{ni.Component.In(pkg): true})[comp] {
				c.error(ir.NodePos(ni), "shape %s draws itself: a drawing is the calls that paint it, so there is no depth to stop at", comp.Name)
				return ir.SkipAll
			}
			return nil
		})
	}
}
