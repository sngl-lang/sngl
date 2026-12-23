package lower

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// SettleTemps removes the temps the lowering held values in and the fold
// after it left without a use: one nothing reads, whose value does nothing to
// evaluate, one that only names another local neither is written again, and one
// whose only read is the whole of what the next statement stores or passes. A
// struct of names is read as those names, and a function called in one place is
// moved there, for SpliceCalledLambdas to write out.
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
			switch src := localRead(pkg, lv.Init); {
			case !usedIn(rest, lv.Name) && ir.Discardable(lv.Init):
				rest = withoutBlankReads(rest, lv.Name)
			case src != nil && fixed[src.Sym.In(pkg)] && !stored[src.Name] && !stored[lv.Name] &&
				lv.Type.Equal(lv.Init.ExprType()) && !rebinds(pkg, rest, src):
				rest = renameReads(withoutBlankReads(rest, lv.Name), lv.Name, lv.Init)
			case !stored[lv.Name] && movesIntoNext(rest, lv):
				rest = slices.Clone(rest)
				rest[0] = withRead(rest[0], lv.Name, lv.Init)
			case !stored[lv.Name] && readsFieldwise(pkg, rest, lv, fixed, stored):
				rest = withoutBlankReads(rest, lv.Name)
				renameFields(rest, lv.Name, lv.Init.(*ir.StructLit))
				stmts = append(stmts[:i:i], rest...)
				i = -1
				continue
			case !stored[lv.Name] && calledOnce(rest, lv):
				rest = renameReads(withoutBlankReads(rest, lv.Name), lv.Name, lv.Init)
			default:
				continue
			}
			stmts = append(stmts[:i:i], rest...)
			i--
		}
		return stmts
	})
}

// readsFieldwise reports whether lv holds a struct built of names nothing
// writes and rest reads only its fields, so each read can name what the field
// was built from.
func readsFieldwise(pkg *ir.Package, rest []ir.Stmt, lv *ir.LocalVar, fixed map[ir.Symbol]bool, stored map[string]bool) bool {
	lit, ok := lv.Init.(*ir.StructLit)
	if !ok || ir.CopiedStruct(pkg, lv.Type) == nil {
		return false
	}
	for _, f := range lit.Fields {
		id, ok := f.Value.(*ir.Ident)
		if f.Spread || !ok || !fixed[id.Sym.In(pkg)] || stored[id.Name] || rebinds(pkg, rest, id) {
			return false
		}
	}
	reads, fields := 0, 0
	_ = ir.Walk(rest, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if x.Name == lv.Name {
				reads++
			}
		case *ir.Select:
			if id, ok := x.Operand.(*ir.Ident); ok && id.Name == lv.Name && x.Type.Equal(fieldType(lit, x.Field)) {
				fields++
			}
		}
		return nil
	})
	return reads == fields
}

func fieldType(lit *ir.StructLit, name string) *ir.Type {
	if v := lit.Field(name); v != nil {
		return v.ExprType()
	}
	return nil
}

func renameFields(stmts []ir.Stmt, name string, lit *ir.StructLit) {
	_ = ir.Rewrite(stmts, func(n ir.Node) (ir.Node, error) {
		if sel, ok := n.(*ir.Select); ok {
			if id, ok := sel.Operand.(*ir.Ident); ok && id.Name == name {
				return deepCloneExpr(lit.Field(sel.Field)), nil
			}
		}
		return n, nil
	})
}

// calledOnce reports whether lv holds a function that takes and answers
// nothing, rest does nothing with it but call it in one statement, and each
// name the function reads means the same there.
func calledOnce(rest []ir.Stmt, lv *ir.LocalVar) bool {
	l, ok := lv.Init.(*ir.Lambda)
	if !ok || l.Func == nil || len(l.Func.Params) > 0 || !returnsNothing(l.Func) {
		return false
	}
	named := map[string]bool{}
	_ = ir.Walk(l.Func.Block, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			named[id.Name] = true
		}
		return nil
	})
	reads, calls, hidden := 0, 0, false
	_ = ir.Walk(rest, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if x.Name == lv.Name {
				reads++
			}
		case *ir.CallStmt:
			if id, ok := x.Call.Callee.(*ir.Ident); ok && id.Name == lv.Name {
				calls++
			}
		case *ir.LocalVar:
			hidden = hidden || named[x.Name]
		case *ir.For:
			hidden = hidden || named[x.Key] || named[x.Value]
		case *ir.Lambda:
			for _, p := range x.Func.Params {
				hidden = hidden || named[p.Name]
			}
		}
		return nil
	})
	return reads == 1 && calls == 1 && !hidden
}

// movesIntoNext reports whether the first of rest is the only reader of lv and
// evaluates it before anything else it does, so the value can stand where the
// read is.
func movesIntoNext(rest []ir.Stmt, lv *ir.LocalVar) bool {
	if len(rest) == 0 || usedIn(rest[1:], lv.Name) || slices.ContainsFunc(rest[1:], func(s ir.Stmt) bool { return blankRead(s, lv.Name) }) {
		return false
	}
	isRead := func(e ir.Expr) bool {
		id, ok := e.(*ir.Ident)
		return ok && id.Name == lv.Name && lv.Type.Equal(id.Type)
	}
	switch next := rest[0].(type) {
	case *ir.LocalVar:
		return next.Init != nil && isRead(next.Init) && next.Name != lv.Name
	case *ir.Assign:
		return next.Op == ast.AssignSet && isRead(next.Value) && plainPlace(next.Target)
	case *ir.CallStmt:
		c := next.Call
		if ir.HasEffects(lv.Init) || c.Receiver != nil && !plainPlace(c.Receiver) {
			return false
		}
		reads := 0
		for _, a := range c.Args {
			switch {
			case isRead(a.Value):
				reads++
			case !ir.ReadsAlike(a.Value):
				return false
			}
		}
		return reads == 1
	}
	return false
}

// plainPlace reports whether e is a name or a field of one, which evaluates
// nothing.
func plainPlace(e ir.Expr) bool {
	for {
		switch x := e.(type) {
		case *ir.Ident:
			return x.Name != "_"
		case *ir.Select:
			e = x.Operand
		default:
			return false
		}
	}
}

func withRead(s ir.Stmt, name string, value ir.Expr) ir.Stmt {
	is := func(e ir.Expr) bool {
		id, ok := e.(*ir.Ident)
		return ok && id.Name == name
	}
	switch x := s.(type) {
	case *ir.LocalVar:
		cp := *x
		cp.Init = value
		return &cp
	case *ir.Assign:
		cp := *x
		cp.Value = value
		return &cp
	case *ir.CallStmt:
		cp, call := *x, *x.Call
		call.Args = slices.Clone(call.Args)
		for i, a := range call.Args {
			if is(a.Value) {
				call.Args[i].Value = value
			}
		}
		cp.Call = &call
		return &cp
	}
	return s
}

// localRead is the name e reads, or a scalar field of the struct it holds.
func localRead(pkg *ir.Package, e ir.Expr) *ir.Ident {
	if id, ok := e.(*ir.Ident); ok {
		return id
	}
	if ir.HoldsValue(e.ExprType()) {
		return nil
	}
	for {
		sel, ok := e.(*ir.Select)
		if !ok {
			id, _ := e.(*ir.Ident)
			return id
		}
		if ir.CopiedStruct(pkg, sel.Operand.ExprType()) == nil {
			return nil
		}
		e = sel.Operand
	}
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
		case *ir.NodeInst:
			for h := range x.Handlers() {
				for _, p := range h.Func().Params {
					out[p] = true
				}
			}
		}
		return nil
	})
	eachFuncList(pkg, func(fns *[]*ir.Func) {
		for _, fn := range *fns {
			for _, p := range fn.Params {
				out[p] = true
			}
		}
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

func renameReads(stmts []ir.Stmt, name string, src ir.Expr) []ir.Stmt {
	_ = ir.Rewrite(stmts, func(n ir.Node) (ir.Node, error) {
		if id, ok := n.(*ir.Ident); ok && id.Name == name {
			return deepCloneExpr(src), nil
		}
		return n, nil
	})
	return stmts
}
