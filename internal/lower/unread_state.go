package lower

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passUnreadState removes what an instance of a library component keeps and
// nobody asks for: a method nothing calls, a var nothing reads with the stores
// to it, and the prop a cell started from. The component is written for every
// use it could be put to, and one use asks for a few of them -- an
// async.query's `refresh`, and its `value` where the call site takes the answer
// from `@load`. A var left with no store holds what it started as, and is that.
// What a program declared is left as the program wrote it.
//
// After the inliners, which are what point a read through a node's `#id` at the
// copy it means, and before the passes that write a setter, a key or a settle
// for each thing kept.
var passUnreadState = pass{
	name:    "UnreadState",
	enabled: func(Features) bool { return true },
	apply:   lowerUnreadState,
}

func lowerUnreadState(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	reached := reachedThroughNodes(pkg)
	for {
		changed := dropUncalledMethods(pkg, reached)
		for _, vars := range keptState(pkg) {
			if dropUnreadVars(pkg, vars, reached) {
				changed = true
			}
			if settleUnwrittenVars(pkg, vars, reached) {
				changed = true
			}
		}
		if dropUnreadStarts(pkg) {
			changed = true
		}
		if !changed {
			return nil
		}
	}
}

// keptState is each list an instance's state is spliced onto: a component's,
// and the package's for one the program's root renders.
func keptState(pkg *ir.Package) []*[]*ir.Var {
	lists := []*[]*ir.Var{&pkg.Vars}
	for _, c := range pkg.Components {
		if c.HostClass == nil {
			lists = append(lists, &c.Vars)
		}
	}
	return lists
}

// reachedThroughNodes is the name of every member read off a component's
// instance, which a test does and no Ident says.
func reachedThroughNodes(pkg *ir.Package) map[string]bool {
	names := map[string]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if sel, ok := n.(*ir.Select); ok {
			if t := sel.Operand.ExprType(); t != nil && (t.Kind == ir.TypeComponent || t.Kind == ir.TypeInstance) {
				names[sel.Field] = true
			}
		}
		return nil
	})
	return names
}

func dropUncalledMethods(pkg *ir.Package, reached map[string]bool) bool {
	var candidates []*ir.Func
	lists := [][]*ir.Func{pkg.Funcs}
	for _, c := range pkg.Components {
		if c.HostClass == nil {
			lists = append(lists, c.Funcs)
		}
	}
	for _, funcs := range lists {
		for _, f := range funcs {
			if f.Lowered.Library && f.KtOverride == "" && f.Trigger == "" && f.Foreign.Name == "" && f.Intrinsic == "" && f.Lowered.Node == "" && !ir.IsRelease(f) && !reached[writtenName(f.Name)] {
				candidates = append(candidates, f)
			}
		}
	}
	return len(candidates) > 0 && dropUncalled(pkg, candidates)
}

// writtenName is the name a splice's copy was made of.
func writtenName(name string) string {
	written, _, _ := strings.Cut(name, "__inst")
	return written
}

func dropUnreadVars(pkg *ir.Package, vars *[]*ir.Var, reached map[string]bool) bool {
	uses := map[ir.Symbol]*varUses{}
	for _, v := range *vars {
		if !v.Library && !v.Cell || v.IsConst || v.NodeHandle || v.Provided || v.SelfOf != nil || v.Foreign.Name != "" ||
			reached[writtenName(v.Name)] || ir.Owned(v.Type) || v.Init == nil || !silent(pkg, v.Init) {
			continue
		}
		uses[v] = &varUses{}
	}
	if len(uses) == 0 {
		return false
	}
	countUses(pkg, uses)
	changed := false
	*vars = slices.DeleteFunc(slices.Clone(*vars), func(v *ir.Var) bool {
		u := uses[v]
		if u == nil || u.names != u.stores {
			return false
		}
		if u.stores > 0 {
			dropStoresIn(pkg, v)
		}
		changed = true
		return true
	})
	return changed
}

// settleUnwrittenVars puts the literal a library component's var starts as where
// the var is read, for one nothing stores to, refers to or calls a method on.
func settleUnwrittenVars(pkg *ir.Package, vars *[]*ir.Var, reached map[string]bool) bool {
	starts := map[ir.Symbol]*ir.Literal{}
	for _, v := range *vars {
		lit, ok := v.Init.(*ir.Literal)
		if ok && !v.IsConst && !v.Provided && !v.Cell && v.SelfOf == nil && v.Library &&
			!reached[writtenName(v.Name)] && lit.Type.Equal(v.Type) {
			starts[v] = lit
		}
	}
	keep := func(e ir.Expr) {
		if id, ok := e.(*ir.Ident); ok {
			delete(starts, id.Sym.In(pkg))
		}
	}
	if len(starts) == 0 {
		return false
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Assign:
			keep(x.Target)
		case *ir.Unary:
			if x.Op == ast.UnaryAddr {
				keep(x.Operand)
			}
		case *ir.Call:
			keep(x.Receiver)
			if x.ReceiverArg && len(x.Args) > 0 {
				keep(x.Args[0].Value)
			}
		case *ir.NodeInst:
			keep(x.Ref)
		}
		return nil
	})
	if len(starts) == 0 {
		return false
	}
	_ = ir.RewriteExprs(pkg, func(e ir.Expr) (ir.Expr, error) {
		if id, ok := e.(*ir.Ident); ok {
			if lit := starts[id.Sym.In(pkg)]; lit != nil {
				return ir.CloneExprSharingDecls(lit), nil
			}
		}
		return e, nil
	})
	*vars = slices.DeleteFunc(slices.Clone(*vars), func(v *ir.Var) bool { return starts[v] != nil })
	return true
}

// varUses counts the places that name a var, and those that only store to it.
type varUses struct{ names, stores int }

// countUses counts a two-way prop's write-back as a read as well as a store:
// bubbletea reads the var to set the widget from, off that handler alone.
func countUses(pkg *ir.Package, uses map[ir.Symbol]*varUses) {
	bound := map[*ir.Assign]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.NodeInst:
			for h := range x.Handlers() {
				if !h.Func().Lowered.WriteBack {
					continue
				}
				_ = ir.Walk(h.Func().Block, func(n ir.Node) error {
					if a, ok := n.(*ir.Assign); ok {
						bound[a] = true
					}
					return nil
				})
			}
		case *ir.Ident:
			if u := uses[x.Sym.In(pkg)]; u != nil {
				u.names++
			}
		case *ir.Assign:
			sym := storedState(pkg, x)
			if sym == nil || bound[x] {
				return nil
			}
			if u := uses[sym]; u != nil && !readsSym(pkg, []ir.Stmt{&ir.Return{Value: x.Value}}, sym) {
				if _, ok := effectsOf(pkg, x.Value); ok {
					u.stores++
				}
			}
		}
		return nil
	})
}

// storedState is what a stores to, whole or one entry of: a component spliced
// under a loop keeps each var as a map by its copy (perCopyCells), written an
// entry at a time. Nil for a store through anything more.
func storedState(pkg *ir.Package, a *ir.Assign) ir.Symbol {
	target := a.Target
	if at, ok := target.(*ir.Index); ok {
		id, ok := at.Operand.(*ir.Ident)
		if !ok || id.Type.Kind != ir.TypeMap || !silent(pkg, at.Idx) {
			return nil
		}
		v, ok := id.Sym.In(pkg).(*ir.Var)
		if !ok || readsSym(pkg, []ir.Stmt{&ir.Return{Value: at.Idx}}, v) {
			return nil
		}
		return v
	}
	if id, ok := target.(*ir.Ident); ok {
		return id.Sym.In(pkg)
	}
	return nil
}

func dropStoresIn(pkg *ir.Package, sym ir.Symbol) {
	ir.RewriteBlocks(pkg, func(block []ir.Stmt) []ir.Stmt {
		if !slices.ContainsFunc(block, func(s ir.Stmt) bool {
			switch x := s.(type) {
			case *ir.Assign:
				return storedState(pkg, x) == sym
			case *ir.If:
				return testsNothing(x)
			}
			return false
		}) {
			return block
		}
		out := block[:0:0]
		for _, s := range block {
			switch x := s.(type) {
			case *ir.Assign:
				if storedState(pkg, x) == sym {
					kept, _ := effectsOf(pkg, x.Value)
					out = append(out, kept...)
					continue
				}
			case *ir.If:
				if testsNothing(x) {
					if kept, ok := effectsOf(pkg, x.Cond); ok {
						out = append(out, kept...)
						continue
					}
				}
			}
			out = append(out, s)
		}
		return out
	})
}

func testsNothing(x *ir.If) bool {
	return len(x.Body) == 0 && len(x.Else) == 0 && !x.Guarded()
}

// dropUnreadStarts removes each prop a cell passImplicitState wrote started
// from, once the cell is gone, and what its call sites gave it.
func dropUnreadStarts(pkg *ir.Package) bool {
	starts := map[ir.Symbol]*varUses{}
	for _, c := range pkg.Components {
		for _, p := range c.Props {
			if strings.HasPrefix(p.Name, cellStartProp("")) && p.Sym != nil {
				starts[p.Sym] = &varUses{}
			}
		}
	}
	if len(starts) == 0 {
		return false
	}
	countUses(pkg, starts)
	unread := map[*ir.Component]map[string]bool{}
	for _, c := range pkg.Components {
		for _, p := range c.Props {
			if u := starts[p.Sym]; p.Sym != nil && u != nil && u.names == 0 {
				if unread[c] == nil {
					unread[c] = map[string]bool{}
				}
				unread[c][p.Name] = true
			}
		}
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok {
			for _, a := range inst.Props {
				if names := unread[inst.Component.In(pkg)]; names[a.Name] && !silent(pkg, a.Value) {
					delete(names, a.Name)
				}
			}
		}
		return nil
	})
	changed := false
	for c, names := range unread {
		if len(names) == 0 {
			continue
		}
		changed = true
		c.Props = slices.DeleteFunc(slices.Clone(c.Props), func(p *ir.Prop) bool { return names[p.Name] })
	}
	if !changed {
		return false
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if inst, ok := n.(*ir.NodeInst); ok {
			if names := unread[inst.Component.In(pkg)]; len(names) > 0 {
				inst.Props = slices.DeleteFunc(slices.Clone(inst.Props), func(a ir.Arg) bool { return names[a.Name] })
			}
		}
		return nil
	})
	return true
}
