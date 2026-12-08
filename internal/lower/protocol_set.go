package lower

import (
	"fmt"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// spliceSets makes each write of a prop whose component declares its
// #[gen.protocol(set)] the call that set makes: the write's value becomes the
// set's body with the node and the value bound, so a string it hands the host
// is a temp ReleaseTemps binds and frees around the write. Every write, not
// only the view's first: an updater and a handler write a node's prop too,
// and both were made before this pass. A write one block shares with
// another is spliced once.
func spliceSets(pkg *ir.Package, caps Features) error {
	var err error
	done := map[*ir.Assign]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		a, ok := n.(*ir.Assign)
		if !ok || a.Op != ast.AssignSet || done[a] {
			return nil
		}
		done[a] = true
		sel, ok := a.Target.(*ir.Select)
		if !ok {
			return nil
		}
		node, ok := sel.Operand.(*ir.Ident)
		if !ok || !node.IsElementRef || node.Type == nil {
			return nil
		}
		comp, _ := node.Type.Decl.In(pkg).(*ir.Component)
		if comp == nil {
			return nil
		}
		fn := comp.Protocol.Setter(sel.Field)
		if fn == nil {
			return nil
		}
		value, e := setCall(pkg, fn, node, a.Value, caps)
		if e != nil {
			err = fmt.Errorf("%s.%s: %w", comp.Name, sel.Field, e)
			return ir.SkipAll
		}
		a.Value = value
		return nil
	})
	return err
}

func setCall(pkg *ir.Package, fn *ir.Func, node ir.Expr, value ir.Expr, caps Features) (ir.Expr, error) {
	call, err := protocolSplice(pkg, fn, []ir.Expr{node, value}, caps.language)
	if err != nil {
		return nil, err
	}
	if call, err = foldSplice(pkg, call, fn); err != nil {
		return nil, err
	}
	// passTernary ran before the op existed, and there is no statement list
	// to hoist into here: a value the set computes from a bool is a call in
	// place.
	if !caps.Ternary {
		call = (&ternState{pkg: pkg}).immediateTernaries(call)
	}
	return call, nil
}

// foldSplice takes, in a spliced body, the arm of each match and the branch
// of each ternary a literal head selects. A match in a set maps a word the
// program writes to the host's value for it, and passMatch ran before the op
// existed, so its subject must be a literal one of its arms names: its `else`
// is there because a match over a string must have one, and is never taken.
// A value no arm names, or no literal at all, is one the check let through,
// so the target declines it.
func foldSplice(pkg *ir.Package, e ir.Expr, fn *ir.Func) (ir.Expr, error) {
	var err error
	fold := func(n ir.Node) (ir.Node, error) {
		switch x := n.(type) {
		case *ir.MatchExpr:
			key, ok := foldKey(pkg, x.Subject)
			if !ok {
				err = ir.Decline("", "%s folds its match where the prop is written, and only a literal value folds", fn.Name)
				return n, ir.SkipAll
			}
			for _, arm := range x.Arms {
				for _, p := range arm.Patterns {
					if pk, ok := foldKey(pkg, p); ok && pk == key {
						return arm.Value, nil
					}
				}
			}
			err = ir.Decline("", "%s is none of the values %s names", key, fn.Name)
			return n, ir.SkipAll
		case *ir.Ternary:
			if b, ok := literalBool(pkg, x.Cond); ok {
				if b {
					return x.Then, nil
				}
				return x.Else, nil
			}
		}
		return n, nil
	}
	holder := &ir.Return{Value: e}
	_ = ir.Rewrite(holder, fold)
	return holder.Value, err
}

// foldKey is what a match in a set compares e by, and false where e is no
// value a match folds: a literal by its text, and an enum's member -- a gir:
// enumeration's -- by its position, through a const that holds either. By
// position, because passEnum may already have made the value written the
// integer its position is, while the arms, the frozen library's, are still
// members.
func foldKey(pkg *ir.Package, e ir.Expr) (string, bool) {
	switch x := e.(type) {
	case *ir.Literal:
		return x.Value, true
	case *ir.Ident:
		if x.Member != "" && x.Type != nil {
			if ed, ok := x.Type.Decl.In(pkg).(*ir.EnumDef); ok {
				if i := ed.MemberIndex(x.Member); i >= 0 {
					return strconv.Itoa(i), true
				}
			}
		}
		if v, ok := x.Sym.In(pkg).(*ir.Var); ok && v.IsConst && v.Init != nil {
			return foldKey(pkg, v.Init)
		}
	}
	return "", false
}

// literalBool is the value of a bool literal, or of `true` or `false`, which
// are declared as the comparison of two literals.
func literalBool(pkg *ir.Package, e ir.Expr) (bool, bool) {
	switch x := e.(type) {
	case *ir.Literal:
		if x.Type != nil && x.Type.Kind == ir.TypeBool {
			b, err := strconv.ParseBool(x.Value)
			return b, err == nil
		}
	case *ir.Ident:
		if v, ok := x.Sym.In(pkg).(*ir.Var); ok && v.IsConst && v.Init != nil {
			return literalBool(pkg, v.Init)
		}
	case *ir.Binary:
		l, lok := x.Left.(*ir.Literal)
		r, rok := x.Right.(*ir.Literal)
		if lok && rok && x.Op == ast.BinEq {
			return l.Value == r.Value, true
		}
	}
	return false, false
}
