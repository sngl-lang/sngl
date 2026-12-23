package lower

import (
	"regexp"
	"slices"
	"strings"

	"duckfam.us/sngl/ir"
)

var copySuffix = regexp.MustCompile(`(__(inst|r)\d+)+$`)

// SettleNames gives a var or func the lowering named as a copy
// (`visible__inst0`) the name it was written under, where nothing left in the
// build spells that and the target does not reserve it. The first copy takes
// it and any other keeps its suffix.
//
// It runs after the build's second optimize, since a copy is named before
// anything knows whether another will be made or what the fold leaves.
func SettleNames(pkg *ir.Package, f Features, opts Options) {
	r := &reservedRenamer{
		pkg:     pkg,
		syms:    map[ir.Symbol]string{},
		members: map[*ir.Component]map[string]string{},
	}
	names := spelledNames(pkg)
	for _, n := range reservedFor(pkg, f, opts) {
		names.taken[n] = true
	}
	var used bool
	settle := func(s ir.Symbol, name string, owner *ir.Component, set func(string)) {
		plain := copySuffix.ReplaceAllString(name, "")
		if plain == name || plain == "" || strings.HasPrefix(plain, "__") ||
			names.taken[plain] || names.unbound[name] || names.hidden(s, plain) ||
			names.used[s] != used {
			return
		}
		names.taken[plain] = true
		r.syms[s] = plain
		r.member(owner, name, plain)
		set(plain)
	}
	variable := func(v *ir.Var, owner *ir.Component) {
		if v.Builtin == "" && v.Foreign.Name == "" {
			settle(v, v.Name, owner, func(n string) { v.Name = n })
		}
	}
	function := func(fn *ir.Func, owner *ir.Component) {
		if !hostOwned(fn) && !fn.IsTest && (owner != nil || !fn.IsMethod()) {
			settle(fn, fn.Name, owner, func(n string) { fn.Name = n })
		}
	}
	// A copy nothing names is one a target may leave out, so it is given what
	// the others left.
	for _, used = range []bool{true, false} {
		for _, v := range pkg.Consts {
			variable(v, nil)
		}
		for _, v := range pkg.Vars {
			variable(v, nil)
		}
		for _, fn := range pkg.Funcs {
			function(fn, nil)
		}
		for _, comp := range pkg.Components {
			for _, v := range comp.Vars {
				variable(v, comp)
			}
			for _, fn := range comp.Funcs {
				function(fn, comp)
			}
		}
	}
	if len(r.syms) > 0 {
		r.rewrite(pkg)
	}
}

// spelled is what the names of a build are given out against.
type spelled struct {
	// taken is each name pkg declares or a component's body spells.
	taken map[string]bool
	// unbound is each name an identifier holds without being bound to a
	// declaration, which a rename of one would leave behind.
	unbound map[string]bool
	// used is each declaration something names.
	used  map[ir.Symbol]bool
	funcs []funcSpelled
}

// funcSpelled is what one of the package's own funcs spells, which a
// declaration is only kept apart from where the func names it.
type funcSpelled struct {
	names map[string]bool
	uses  map[ir.Symbol]bool
}

// hidden reports whether a func that names s also binds plain.
func (n *spelled) hidden(s ir.Symbol, plain string) bool {
	return slices.ContainsFunc(n.funcs, func(f funcSpelled) bool { return f.uses[s] && f.names[plain] })
}

func spelledNames(pkg *ir.Package) *spelled {
	out := &spelled{taken: map[string]bool{"": true}, unbound: map[string]bool{}, used: map[ir.Symbol]bool{}}
	declared := map[ir.Symbol]bool{}
	vars := func(vs []*ir.Var) {
		for _, v := range vs {
			out.taken[v.Name], declared[v] = true, true
		}
	}
	funcs := func(fs []*ir.Func) {
		for _, f := range fs {
			out.taken[f.Name], declared[f] = true, true
		}
	}
	vars(pkg.Consts)
	vars(pkg.Vars)
	funcs(pkg.Funcs)
	for _, sd := range pkg.Structs {
		out.taken[sd.Name] = true
	}
	for _, ed := range pkg.Enums {
		out.taken[ed.Name] = true
	}
	for _, ud := range pkg.Units {
		out.taken[ud.Name] = true
	}
	for _, comp := range pkg.Components {
		out.taken[comp.Name] = true
		vars(comp.Vars)
		funcs(comp.Funcs)
		for _, p := range comp.Props {
			out.taken[p.Name] = true
		}
		for _, ev := range comp.Events {
			out.taken[ev.Name] = true
		}
		for _, s := range comp.Slots {
			out.taken[s.Name] = true
		}
	}

	var names map[string]bool
	var uses map[ir.Symbol]bool
	params := func(ps []*ir.Param) {
		for _, p := range ps {
			names[p.Name] = true
		}
	}
	bound := func(f *ir.Func) {
		if f != nil {
			params(f.Params)
		}
	}
	var caught map[*ir.EventHandler]bool
	var visit func(ir.Node) error
	visit = func(n ir.Node) error {
		if h := aliasedHandler(n); h != nil && !caught[h] {
			caught[h] = true
			bound(h.Func)
			_ = ir.Walk(h.Func, visit)
		}
		switch x := n.(type) {
		case *ir.Ident:
			names[x.Name] = true
			s := x.Sym.In(pkg)
			uses[s], out.used[s] = true, true
			if !declared[s] {
				out.unbound[x.Name] = true
			}
		case *ir.LocalVar:
			names[x.Name] = true
		case *ir.For:
			names[x.Key], names[x.Value] = true, true
		case *ir.NodeInst:
			names[x.ID] = true
			for i := range x.Handlers {
				bound(x.Handlers[i].Func)
			}
			for _, sc := range x.Slots {
				if sc != nil {
					params(sc.Params)
				}
			}
		case *ir.Lambda:
			bound(x.Func)
		case *ir.Call:
			if f := x.Func.In(pkg); f != nil {
				uses[f], out.used[f] = true, true
			}
			if x.ErrorHandler != nil {
				bound(x.ErrorHandler.Func)
			}
		case *ir.ErrorBoundary:
			if x.Handler != nil {
				bound(x.Handler.Func)
			}
		}
		return nil
	}
	names, uses, caught = out.taken, map[ir.Symbol]bool{}, map[*ir.EventHandler]bool{}
	_ = ir.Walk(pkg.Body, visit)
	for _, v := range append(append([]*ir.Var{}, pkg.Consts...), pkg.Vars...) {
		_ = ir.Walk(v.Init, visit)
	}
	for _, comp := range pkg.Components {
		for _, f := range comp.Funcs {
			bound(f)
		}
		_ = ir.Walk(comp, visit)
	}
	for _, f := range pkg.Funcs {
		names, uses, caught = map[string]bool{}, map[ir.Symbol]bool{}, map[*ir.EventHandler]bool{}
		bound(f)
		_ = ir.Walk(f, visit)
		out.funcs = append(out.funcs, funcSpelled{names: names, uses: uses})
	}
	return out
}
