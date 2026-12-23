package html

// IR-native helpers used by the per-element renderers. Bridging layer
// between the IR codegen pipeline and the AST-oriented expression
// translator; per-element helpers access props/children/handlers through
// these instead of ast.VisualNode accessors.

import (
	"maps"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// nodeProps builds a name → ir.Expr map from a NodeInst's Props.
func nodeProps(pkg *ir.Package, n *ir.NodeInst) map[string]ir.Expr {
	if n == nil {
		return nil
	}
	out := make(map[string]ir.Expr, len(n.Props))
	for p := range n.ValueProps() {
		if p.Name == "" {
			continue
		}
		if p.Name == ir.CopyProp {
			out[copyAttr] = p.Value
			continue
		}
		if id, ok := codegen.InstanceRootID(p.Name); ok {
			out[instanceRootAttr(id)] = p.Value
			continue
		}
		out[p.Name] = p.Value
	}
	// An attribute nobody declared was collected under its wildcard prop's
	// name; an element's attributes are the names that were written, so the
	// map is unpacked back into them here — where html turns props
	// into names.
	maps.Copy(out, codegen.WildcardProps(pkg, n))
	delete(out, attrsProp)
	return out
}

// rawElementTag reports the tag the element's tag prop names — the prop the
// #[wildcard] mark binds a matched name into, which every `html.div` sets and
// which a call site writing a tag no identifier can spell (a hyphenated custom
// element) replaces. Only a literal is one: a computed tag would have to be
// resolved at runtime, and nothing downstream can do that.
func rawElementTag(pkg *ir.Package, n *ir.NodeInst) (string, bool) {
	expr := codegen.NodeProp(pkg, n, tagProp)
	if expr == nil {
		return "", false
	}
	s, ok := codegen.IRLiteralString(expr)
	if !ok || s == "" {
		return "", false
	}
	return s, true
}

// nodePos extracts the source position of a NodeInst (for preview mode).
func nodePos(n *ir.NodeInst) ast.Pos {
	if n == nil {
		return ast.Pos{}
	}
	switch s := n.AST.(type) {
	case *ast.VisualNode:
		return s.Pos
	case *ast.CallStmt:
		return s.Pos
	}
	return ast.Pos{}
}

// nodeIsReactive reports whether a NodeInst depends on runtime state
// (any prop expression is non-literal, any handler is registered, or an
// explicit reactive marker is set).
func (g *htmlGen) nodeIsReactive(n *ir.NodeInst) bool {
	if n == nil {
		return false
	}
	for p := range n.ValueProps() {
		if codegen.IRIsReactive(p.Value) {
			return true
		}
	}
	if n.HasHandlers() {
		return true
	}
	return n.ID != "" && g.shared.readHandles(g.pkg)[n.ID]
}

// readHandles is the name of each node handle the package reads as a value,
// `el.click()`: the element it names is one a script holds.
func (s *windowShared) readHandles(pkg *ir.Package) map[string]bool {
	if s.handlesRead == nil {
		s.handlesRead = map[string]bool{}
		_ = ir.Walk(pkg, func(n ir.Node) error {
			if id, ok := n.(*ir.Ident); ok {
				if v, ok := id.Sym.In(pkg).(*ir.Var); ok && v.NodeHandle {
					s.handlesRead[id.Name] = true
				}
			}
			return nil
		})
	}
	return s.handlesRead
}

// exprLiteralAnyIR extracts a literal Go value from an IR expression.
// Thin alias kept for call-site brevity; delegates to codegen.IRLiteralAny.
func exprLiteralAnyIR(e ir.Expr) any {
	return codegen.IRLiteralAny(e)
}

// measurementAttr is a measurement literal as the attribute it is written as:
// the pixels it comes to, an em being ir.CanvasEmPx of them -- a canvas's
// `width=400px` is `width="400"` and `2em` is `"32"` -- which is what the
// client writes of it too (setAttr). Its digits alone made `2em` two pixels.
func measurementAttr(e ir.Expr) (string, bool) {
	lit, ok := e.(*ir.Literal)
	if !ok || lit.Suffix == "" {
		return "", false
	}
	px, ok := ir.MeasurementPx(lit, ir.CanvasEmPx)
	if !ok {
		return "", false
	}
	return ir.FormatUnitMagnitude(px), true
}

// copyAttr is the attribute a copy of a node a test indexes carries its key in
// (ir.CopyProp), beside the data-sngl-id naming the node.
const copyAttr = "data-sngl-copy"

// instanceRootAttr is the attribute a root element of a spliced instance a
// test null-tests carries (ir.InstanceRootProp), holding the instance's copy
// key. An attribute per instance, since one element may be a root of several
// nested ones and carry a copy key of its own besides.
func instanceRootAttr(id string) string { return "data-sngl-root-" + id }
