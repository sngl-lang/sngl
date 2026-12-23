package codegen

import (
	"maps"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// PresenceMethod is the check a target generates beside its trigger invokers
// for each `#id` a test null-tests: whether the node is rendered now. The
// invokers are named `<id><Event>`, and this is named to sit beside them.
func PresenceMethod(id string) string { return id + "Present" }

// PresenceAtMethod is PresenceMethod for one copy of a node loops rendered,
// `c.row[1] == null`: whether the copy with the key it is handed
// (ir.CopyKey) is rendered now.
func PresenceAtMethod(id string) string { return InvokerAt(PresenceMethod(id)) }

// RefNullTest is ir.NullTestedRef, naming the instance variable and the id.
func RefNullTest(e ir.Expr) (recv, id string, path []ir.Expr, present, ok bool) {
	sel, path, present, ok := ir.NullTestedRef(e)
	if !ok {
		return "", "", nil, false, false
	}
	return sel.Operand.(*ir.Ident).Name, sel.Field, path, present, true
}

// NullTestedRefs is every `#id` a test in pkg null-tests, which is what a
// target generates a presence check for, and keyed those of them it
// null-tests one copy of, which get the PresenceAtMethod check.
func NullTestedRefs(pkg *ir.Package) (ids, keyed map[string]bool) {
	ids, keyed = map[string]bool{}, map[string]bool{}
	fns, _, _ := CollectTestFuncs(pkg)
	for _, fn := range fns {
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			if e, ok := n.(ir.Expr); ok {
				if _, id, path, _, ok := RefNullTest(e); ok {
					if len(path) > 0 {
						keyed[id] = true
					} else {
						ids[id] = true
					}
				}
			}
			return nil
		})
	}
	return ids, keyed
}

// LowerRefNullTests is a test body with each null test of a ref replaced by a
// read of the presence check, negated for `== null`, or by its answer for a
// node rendered once, for a target whose check is a method on the instance a
// test holds -- a call handed the copy's key for one copy. methodFields gains
// the checks, so the read is spelled as the call it is. The body is copied:
// the test's own IR is shared by every target built from the package.
func LowerRefNullTests(stmts []ir.Stmt, methodFields map[string]bool) ([]ir.Stmt, map[string]bool) {
	fields := maps.Clone(methodFields)
	if fields == nil {
		fields = map[string]bool{}
	}
	out := ir.CloneStmtsSharingDecls(stmts)
	_ = ir.RewriteExprs(out, func(e ir.Expr) (ir.Expr, error) {
		if present, ok := ir.RenderedNullTest(e); ok {
			return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(present)}, nil
		}
		sel, path, present, ok := ir.NullTestedRef(e)
		if !ok {
			return e, nil
		}
		var check ir.Expr
		if len(path) == 0 {
			name := PresenceMethod(sel.Field)
			fields[name] = true
			check = &ir.Select{Type: ir.TypBool, Operand: sel.Operand, Field: name}
		} else {
			check = &ir.Call{
				Type:     ir.TypBool,
				Receiver: sel.Operand,
				Func:     ir.RefTo(&ir.Func{Name: PresenceAtMethod(sel.Field), Return: ir.TypBool}),
				Args:     []ir.CallArg{{Value: ir.CopyKey(path)}},
			}
		}
		if !present {
			check = &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: check}
		}
		return check, nil
	})
	return out, fields
}

// KeyedInstanceIDs is every `#id` naming an instance built at run time that
// is handed the key of the copy it stands in (ir.Component.KeyedCopy): the
// ids whose keyed presence check asks after an instance's root as well as a
// node's key. pkg is lowered, so an instance is either still a node or the
// ComponentRoot binding its root, which carries the key as a second argument.
func KeyedInstanceIDs(pkg *ir.Package) map[string]bool {
	out := map[string]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			if x.ID != "" && x.Component.In(pkg) != nil && x.Component.In(pkg).KeyedCopy {
				out[x.ID] = true
			}
		case *ir.Call:
			if isLowerIntrinsic(pkg, x, ir.NodeOpComponentRoot) && len(x.Args) == 2 {
				if id := IdentBareName(x.Args[0].Value); id != "" {
					out[id] = true
				}
			}
		}
		return nil
	})
	return out
}

// InstanceRootIDs is every `#id` of a spliced instance whose root nodes carry
// ir.InstanceRootProp in root, a lowered package or component: still on a
// node, or the write of it the node became.
func InstanceRootIDs(root any) map[string]bool {
	out := map[string]bool{}
	if p, ok := root.(*ir.Package); ok && p == nil {
		return out
	}
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			for p := range x.ValueProps() {
				if id, ok := InstanceRootID(p.Name); ok {
					out[id] = true
				}
			}
		case *ir.Assign:
			if sel, ok := x.Target.(*ir.Select); ok {
				if id, ok := InstanceRootID(sel.Field); ok {
					out[id] = true
				}
			}
		}
		return nil
	})
	return out
}

// InstanceRootID is the id prop is the ir.InstanceRootProp of.
func InstanceRootID(prop string) (string, bool) {
	return strings.CutPrefix(prop, ir.InstanceRootPrefix)
}

// RendersNowhere reports whether nothing in pkg but its tests names the `#id`
// a test null-tests: the build folded away every node that carried it -- a
// branch on a constant, a context's provided value -- so the node is never
// rendered and a presence check answers false.
func RendersNowhere(pkg *ir.Package, id string) bool {
	if pkg == nil {
		return false
	}
	named := false
	visit := func(n ir.Node) error {
		if named {
			return ir.SkipAll
		}
		switch x := n.(type) {
		case *ir.NodeInst:
			named = x.ID == id
		case *ir.Ident:
			named = x.Name == id
		case *ir.Select:
			named = x.Field == id
		}
		return nil
	}
	for _, c := range pkg.Components {
		_ = ir.Walk(c, visit)
	}
	_ = ir.Walk(pkg.Body, visit)
	for _, fn := range pkg.Funcs {
		if !fn.IsTest {
			_ = ir.Walk(fn, visit)
		}
	}
	return !named
}
