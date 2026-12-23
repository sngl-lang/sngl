package lower

import (
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// SettleTemps removes the temps the lowering held values in and the fold
// after it left without a use: one nothing reads, whose value does nothing to
// evaluate, and one that only names another local neither is written again.
//
// It runs after the build's second optimize, since a temp loses its last read
// when the lambda it was handed to is folded away.
func SettleTemps(pkg *ir.Package) {
	defer dropReleasedOnly(pkg)
	if !holdsAny(pkg) {
		return
	}
	fixed := fixedLocals(pkg)
	stored := storedNames(pkg, fixed)
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		for i := 0; i < len(stmts); i++ {
			lv, ok := stmts[i].(*ir.LocalVar)
			if !ok || !holdsArgument(lv) || lv.Init == nil {
				continue
			}
			rest := stmts[i+1:]
			switch src, isLocal := lv.Init.(*ir.Ident); {
			case !usedIn(rest, lv.Name) && !ir.HasEffects(lv.Init):
				rest = withoutBlankReads(rest, lv.Name)
			case isLocal && fixed[src.Sym.In(pkg)] && !stored[src.Name] && !stored[lv.Name] &&
				lv.Type.Equal(src.Type) && !rebinds(pkg, rest, src):
				rest = renameReads(withoutBlankReads(rest, lv.Name), lv.Name, src)
			default:
				continue
			}
			stmts = append(stmts[:i:i], rest...)
			i--
		}
		return stmts
	})
}

func holdsAny(pkg *ir.Package) bool {
	found := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if lv, ok := n.(*ir.LocalVar); ok && holdsArgument(lv) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

func holdsArgument(lv *ir.LocalVar) bool {
	return lv.Sym != nil && lv.Sym.Synthesized &&
		(strings.HasPrefix(lv.Name, heldPrefix) || strings.HasPrefix(lv.Name, asyncArgPrefix))
}

// fixedLocals is each local, loop variable and function parameter of pkg. A
// component's props are parameters too, and are its state rather than locals.
func fixedLocals(pkg *ir.Package) map[ir.Symbol]bool {
	out := map[ir.Symbol]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			if x.Sym != nil {
				out[x.Sym] = true
			}
		case *ir.For:
			if !x.RefElem {
				out[x.KeySym], out[x.ValueSym] = true, true
			}
		case *ir.Lambda:
			for _, p := range x.Func.Params {
				out[p] = true
			}
		}
		return nil
	})
	delete(out, (*ir.LoopVar)(nil))
	delete(out, nil)
	for _, c := range pkg.Components {
		for _, p := range c.Props {
			delete(out, p.Sym)
		}
	}
	return out
}

// storedNames is the name of each of locals pkg writes, wherever it is
// written: copies of a spliced body share their symbols, so the names are what
// is asked.
func storedNames(pkg *ir.Package, locals map[ir.Symbol]bool) map[string]bool {
	out := map[string]bool{}
	store := func(target ir.Expr) {
		for {
			conv, ok := rootIdent(target).(*ir.Conversion)
			if !ok {
				break
			}
			target = conv.Operand
		}
		if id, ok := rootIdent(target).(*ir.Ident); ok && (id.Sym.IsNil() || locals[id.Sym.In(pkg)]) {
			out[id.Name] = true
		}
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Assign:
			store(x.Target)
		case *ir.Toggle:
			store(x.Target)
		case *ir.Unary:
			if x.Op == ast.UnaryAddr {
				store(x.Operand)
			}
		case *ir.Call:
			if len(x.Args) > 0 && mutatesReceiver(x.Func.In(pkg)) {
				store(x.Args[0].Value)
			}
		}
		return nil
	})
	return out
}

func blankRead(s ir.Stmt, name string) bool {
	set, ok := s.(*ir.Assign)
	if !ok || set.Op != ast.AssignSet {
		return false
	}
	target, ok := set.Target.(*ir.Ident)
	value, isIdent := set.Value.(*ir.Ident)
	return ok && isIdent && target.Name == "_" && value.Name == name
}

func usedIn(stmts []ir.Stmt, name string) bool {
	for _, s := range stmts {
		if blankRead(s, name) {
			continue
		}
		if read, written := nameUses([]ir.Stmt{s}, name); read || written {
			return true
		}
	}
	return false
}

func withoutBlankReads(stmts []ir.Stmt, name string) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range stmts {
		if !blankRead(s, name) {
			out = append(out, s)
		}
	}
	return out
}

// rebinds reports whether anything in stmts declares another local of src's
// name, which a read moved under it would name instead.
func rebinds(pkg *ir.Package, stmts []ir.Stmt, src *ir.Ident) bool {
	found := false
	_ = ir.Walk(stmts, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.LocalVar:
			found = found || x.Name == src.Name
		case *ir.For:
			found = found || x.Key == src.Name || x.Value == src.Name
		case *ir.Lambda:
			for _, p := range x.Func.Params {
				found = found || p.Name == src.Name
			}
		case *ir.Ident:
			found = found || x.Name == src.Name && x.Sym.In(pkg) != src.Sym.In(pkg)
		}
		if found {
			return ir.SkipAll
		}
		return nil
	})
	return found
}

func renameReads(stmts []ir.Stmt, name string, src *ir.Ident) []ir.Stmt {
	_ = ir.Rewrite(stmts, func(n ir.Node) (ir.Node, error) {
		if id, ok := n.(*ir.Ident); ok && id.Name == name {
			cp := *id
			cp.Name, cp.Sym = src.Name, src.Sym
			return &cp, nil
		}
		return n, nil
	})
	return stmts
}
