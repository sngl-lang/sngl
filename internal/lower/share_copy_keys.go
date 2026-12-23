package lower

import (
	"fmt"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// ShareCopyKeys computes a copy's key (CopyIdentity) once in each loop body a
// pass wrote, where every cell, path and list of the copy is indexed by it.
func ShareCopyKeys(pkg *ir.Package) {
	eachFuncList(pkg, func(fns *[]*ir.Func) {
		for _, fn := range *fns {
			if fn.Synthesized {
				n := 0
				shareCopyKeys(pkg, fn.Block, map[ir.Symbol]bool{}, &n)
			}
		}
	})
}

// shareCopyKeys handles the loops of stmts, the innermost first; around holds
// what the loops around stmts bind, true for the records __identifiedN built.
func shareCopyKeys(pkg *ir.Package, stmts []ir.Stmt, around map[ir.Symbol]bool, n *int) {
	_ = ir.Walk(stmts, func(node ir.Node) error {
		switch node.(type) {
		case *ir.Lambda, *ir.NodeInst:
			return ir.SkipDir
		}
		loop, ok := node.(*ir.For)
		if !ok {
			return nil
		}
		bound := map[ir.Symbol]bool{}
		for v, records := range around {
			bound[v] = records
		}
		own := map[ir.Symbol]bool{}
		for _, v := range []*ir.LoopVar{loop.KeySym, loop.ValueSym} {
			if v != nil {
				bound[v] = identified(pkg, loop)
				own[v] = true
			}
		}
		shareCopyKeys(pkg, loop.Body, bound, n)
		shareCopyKeys(pkg, loop.Else, around, n)
		for shareCopyKey(pkg, loop, bound, own, n) {
		}
		return ir.SkipDir
	})
}

func shareCopyKey(pkg *ir.Package, loop *ir.For, bound, own map[ir.Symbol]bool, n *int) bool {
	uses := map[string]int{}
	repeated := ""
	eachCopyKey(pkg, loop.Body, bound, own, func(key string, e ir.Expr) ir.Expr {
		if uses[key]++; uses[key] == 2 && repeated == "" {
			repeated = key
		}
		return e
	})
	if repeated == "" {
		return false
	}
	*n++
	v := &ir.Var{Name: "__copyKey" + strconv.Itoa(*n), Type: ir.TypString, Synthesized: true}
	placed := false
	loop.Body = ir.RewriteBlocks(loop.Body, func(block []ir.Stmt) []ir.Stmt {
		if placed {
			return block
		}
		first, count := -1, 0
		var init ir.Expr
		for i, s := range block {
			eachCopyKey(pkg, []ir.Stmt{s}, bound, own, func(key string, e ir.Expr) ir.Expr {
				if key == repeated {
					if count++; first < 0 {
						first, init = i, e
					}
				}
				return e
			})
		}
		if count < uses[repeated] {
			return block
		}
		placed = true
		eachCopyKey(pkg, block, bound, own, func(key string, e ir.Expr) ir.Expr {
			if key == repeated {
				return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true}
			}
			return e
		})
		out := append(block[:first:first], &ir.LocalVar{Name: v.Name, Type: v.Type, Sym: v, Init: init})
		return append(out, block[first:]...)
	})
	return true
}

// eachCopyKey replaces each widest copy key under stmts naming one of own with
// what visit makes of it. A closure's is left: C has lifted it by now.
func eachCopyKey(pkg *ir.Package, stmts []ir.Stmt, bound, own map[ir.Symbol]bool, visit func(string, ir.Expr) ir.Expr) {
	_ = ir.Rewrite(stmts, func(node ir.Node) (ir.Node, error) {
		switch node.(type) {
		case *ir.Lambda, *ir.NodeInst:
			return node, ir.SkipDir
		}
		e, ok := node.(ir.Expr)
		if !ok {
			return node, nil
		}
		names := false
		key, ok := copyKeyText(pkg, e, bound, own, &names)
		if !ok || !names {
			return node, nil
		}
		return visit(key, e), ir.SkipDir
	})
}

// copyKeyText spells e as a copy key's parts, and reports whether it is one:
// the indices and the records' identities of loops in bound, joined. names is
// set where a part is one of own's.
func copyKeyText(pkg *ir.Package, e ir.Expr, bound, own map[ir.Symbol]bool, names *bool) (string, bool) {
	switch x := e.(type) {
	case *ir.Conversion:
		id, ok := x.Operand.(*ir.Ident)
		if !ok || !x.Type.Equal(ir.TypString) || !id.Type.Equal(ir.TypInt) {
			return "", false
		}
		sym := id.Sym.In(pkg)
		_, ok = bound[sym]
		*names = *names || own[sym]
		return fmt.Sprintf("%p", sym), ok
	case *ir.Binary:
		if x.Op != ast.BinAdd || !x.Type.Equal(ir.TypString) {
			return "", false
		}
		left, lok := copyKeyPart(pkg, x.Left, bound, own, names)
		right, rok := copyKeyPart(pkg, x.Right, bound, own, names)
		return "(" + left + "+" + right + ")", lok && rok
	}
	return "", false
}

func copyKeyPart(pkg *ir.Package, e ir.Expr, bound, own map[ir.Symbol]bool, names *bool) (string, bool) {
	switch x := e.(type) {
	case *ir.Literal:
		return strconv.Quote(x.Value), x.Type.Equal(ir.TypString)
	case *ir.Select:
		id, ok := x.Operand.(*ir.Ident)
		if !ok || x.Field != "id" {
			return "", false
		}
		sym := id.Sym.In(pkg)
		*names = *names || own[sym]
		return fmt.Sprintf("%p.id", sym), bound[sym]
	}
	return copyKeyText(pkg, e, bound, own, names)
}
