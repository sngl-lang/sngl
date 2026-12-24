package lower

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
	settle := func(s ir.Symbol, name, plain string, owner *ir.Component, set func(string)) bool {
		if plain == name || plain == "" || strings.HasPrefix(plain, "__") ||
			names.taken[plain] || names.unbound[name] || names.hidden(s, plain) ||
			names.used[s] != used {
			return false
		}
		names.taken[plain] = true
		r.syms[s] = plain
		r.member(owner, name, plain)
		set(plain)
		return true
	}
	variable := func(v *ir.Var, owner *ir.Component) {
		if v.Builtin == "" && v.Foreign.Name == "" {
			settle(v, v.Name, copySuffix.ReplaceAllString(v.Name, ""), owner, func(n string) { v.Name = n })
		}
	}
	expand := settleTypes(pkg, names)
	generic := genericCopies(pkg)
	function := func(fn *ir.Func, owner *ir.Component) {
		if hostOwned(fn) || fn.IsTest || owner == nil && fn.IsMethod() || r.syms[fn] != "" {
			return
		}
		set := func(n string) { fn.Name = n }
		plain := copySuffix.ReplaceAllString(fn.Name, "")
		orig := fn.Lowered.InstanceOf
		switch {
		case orig == nil:
			settle(fn, fn.Name, plain, owner, set)
		case generic[orig] != 1 || !settle(fn, fn.Name, orig.Name, owner, set):
			settle(fn, fn.Name, oneWordFunc(expand(plain)), owner, set)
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
	settleNodeIDs(pkg, names)
}

// everyName is each name the build spells anywhere or reserves.
func everyName(pkg *ir.Package, f Features, opts Options) map[string]bool {
	names := spelledNames(pkg)
	for _, n := range reservedFor(pkg, f, opts) {
		names.taken[n] = true
	}
	for _, fn := range names.funcs {
		maps.Copy(names.taken, fn.names)
	}
	return names.taken
}

// genericCopies counts what the build holds of each generic func: its copies,
// and itself.
func genericCopies(pkg *ir.Package) map[*ir.Func]int {
	out := map[*ir.Func]int{}
	count := func(fns []*ir.Func) {
		for _, fn := range fns {
			out[fn]++
			if orig := fn.Lowered.InstanceOf; orig != nil {
				out[orig]++
			}
		}
	}
	count(pkg.Funcs)
	for _, comp := range pkg.Components {
		count(comp.Funcs)
	}
	return out
}

var loweredName = regexp.MustCompile(`^(__(?:set)?)n(\d+)(_.*)?$`)

// settleNodeIDs names each node the program gave no `#id` after the component
// it is of (`text1`), and what the lowering named after the node with it
// (`__n0_click_handler`).
//
// Such a name is held as a string in more places than a declaration's, and no
// program can spell one, so every name in the build is rewritten by what it
// says.
func settleNodeIDs(pkg *ir.Package, names *spelled) {
	if len(pkg.LoweredIDs) == 0 {
		return
	}
	used := map[string]bool{}
	var spelled []*string
	var keyed []map[string]bool
	nodeNames(pkg, func(s *string) {
		if !strings.HasPrefix(*s, "__") {
			return
		}
		if m := loweredName.FindStringSubmatch(*s); m != nil {
			used["__n"+m[2]] = true
			spelled = append(spelled, s)
		}
	}, func(refs map[string]bool) { keyed = append(keyed, refs) })
	// A name made from an id is told from a program's by its head
	// (ir.Package.LoweredID).
	taken := map[string]bool{}
	take := func(ns map[string]bool) {
		for n := range ns {
			head, _, _ := strings.Cut(n, "_")
			taken[head] = true
		}
	}
	take(names.taken)
	for _, f := range names.funcs {
		take(f.names)
	}
	number := func(id string) int {
		n, _ := strconv.Atoi(strings.TrimPrefix(id, "__n"))
		return n
	}
	ids := slices.SortedFunc(maps.Keys(pkg.LoweredIDs), func(a, b string) int { return number(a) - number(b) })
	last := map[string]int{}
	fresh := map[string]string{}
	settled := map[string]string{}
	for _, id := range ids {
		if !used[id] {
			continue
		}
		kind := pkg.LoweredIDs[id]
		kind = strings.TrimLeft(kind[strings.LastIndexByte(kind, '.')+1:], "_")
		if kind == "" {
			kind = "node"
		}
		first, size := utf8.DecodeRuneInString(kind)
		kind = strings.ReplaceAll(string(unicode.ToLower(first))+kind[size:], "_", "")
		name := kind
		for name == kind || taken[name] {
			last[kind]++
			name = kind + strconv.Itoa(last[kind])
		}
		taken[name] = true
		fresh[id], settled[name] = name, kind
	}
	maps.Copy(pkg.LoweredIDs, settled)
	rename := func(s string) string {
		m := loweredName.FindStringSubmatch(s)
		if m == nil {
			return s
		}
		name := fresh["__n"+m[2]]
		switch {
		case name == "":
			return s
		case m[1] == "__set":
			first, size := utf8.DecodeRuneInString(name)
			return "__set" + string(unicode.ToUpper(first)) + name[size:] + m[3]
		}
		return name + m[3]
	}
	for _, s := range spelled {
		*s = rename(*s)
	}
	for _, refs := range keyed {
		for old, v := range maps.Clone(refs) {
			if n := rename(old); n != old {
				delete(refs, old)
				refs[n] = v
			}
		}
	}
	for _, caps := range pkg.LiftedCaptures {
		for s, name := range caps {
			caps[s] = rename(name)
		}
	}
}

// nodeNames hands name each place outside a map that pkg holds a name in, and
// refs each set of them.
func nodeNames(pkg *ir.Package, name func(*string), refs func(map[string]bool)) {
	params := func(ps []*ir.Param) {
		for _, p := range ps {
			name(&p.Name)
		}
	}
	function := func(f *ir.Func) {
		if f == nil || hostOwned(f) {
			return
		}
		name(&f.Name)
		name(&f.Lowered.Node)
		refs(f.Lowered.LocalRefs)
		params(f.Params)
	}
	variable := func(v *ir.Var) {
		if v != nil {
			name(&v.Name)
		}
	}
	node := func(n *ir.NodeInst) {
		if n != nil {
			name(&n.ID)
			variable(n.Handle)
		}
	}
	// A closure's func need not be one of the package's own.
	followed := map[*ir.Func]bool{}
	var held orphans
	var visit func(n ir.Node) (ir.Node, error)
	visit = func(n ir.Node) (ir.Node, error) {
		held.note(n)
		switch x := n.(type) {
		case *ir.Closure:
			if f := x.Func.In(pkg); f != nil && !followed[f] && !hostOwned(f) {
				followed[f] = true
				function(f)
				return n, ir.Rewrite(f, visit)
			}
		case *ir.Ident:
			name(&x.Name)
		case *ir.Select:
			name(&x.Field)
		case *ir.StructLit:
			for i := range x.Fields {
				name(&x.Fields[i].Name)
			}
		case *ir.LocalVar:
			name(&x.Name)
			variable(x.Sym)
			node(x.CanvasNode)
		case *ir.CanvasRedrawStmt:
			node(x.Canvas)
		case *ir.Lambda:
			function(x.Func)
		case *ir.Call:
			if x.ErrorHandler != nil {
				function(x.ErrorHandler)
			}
		case *ir.ErrorBoundary:
			if x.Handler != nil {
				function(x.Handler)
			}
		case *ir.NodeInst:
			node(x)
			for h := range x.Handlers() {
				function(h.Func())
			}
		}
		return n, nil
	}
	_ = ir.Rewrite(pkg, visit)
	held.each(func(h *ir.Func) {
		function(h)
		_ = ir.Rewrite(h, visit)
	})
	for _, v := range pkg.Vars {
		variable(v)
	}
	for _, f := range pkg.Funcs {
		function(f)
	}
	for _, sd := range pkg.Structs {
		for _, f := range sd.Fields {
			name(&f.Name)
		}
	}
	for inst := range pkg.RuntimeInstances {
		refs(inst.LocalRefs)
	}
	for _, comp := range pkg.Components {
		refs(comp.LocalRefs)
		for _, v := range comp.Vars {
			variable(v)
		}
		for _, f := range comp.Funcs {
			function(f)
		}
	}
	for _, caps := range pkg.LiftedCaptures {
		for _, s := range caps {
			name(&s)
		}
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
		maps.Copy(out.taken, memberNames(comp))
		vars(comp.Vars)
		funcs(comp.Funcs)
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
	var caught map[*ir.Func]bool
	var visit func(ir.Node) error
	visit = func(n ir.Node) error {
		if h := aliasedHandler(n); h != nil && !caught[h] {
			caught[h] = true
			bound(h)
			_ = ir.Walk(h, visit)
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
			for h := range x.Handlers() {
				bound(h.Func())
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
				bound(x.ErrorHandler)
			}
		case *ir.ErrorBoundary:
			if x.Handler != nil {
				bound(x.Handler)
			}
		}
		return nil
	}
	names, uses, caught = out.taken, map[ir.Symbol]bool{}, map[*ir.Func]bool{}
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
		names, uses, caught = map[string]bool{}, map[ir.Symbol]bool{}, map[*ir.Func]bool{}
		bound(f)
		_ = ir.Walk(f, visit)
		out.funcs = append(out.funcs, funcSpelled{names: names, uses: uses})
	}
	return out
}

// memberNames is comp's name and those of what it declares.
func memberNames(comp *ir.Component) map[string]bool {
	out := map[string]bool{comp.Name: true}
	for _, v := range comp.Vars {
		out[v.Name] = true
	}
	for _, f := range comp.Funcs {
		out[f.Name] = true
	}
	for _, p := range comp.Props {
		out[p.Name] = true
	}
	for _, s := range comp.Slots {
		out[s.Name] = true
	}
	return out
}
