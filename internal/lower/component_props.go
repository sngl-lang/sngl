package lower

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passComponentProps gives a component that survives inlining a settable prop.
//
// A prop is a parameter, and a parameter cannot be assigned. That was never a
// problem while every instance was inlined: the inliner substitutes a prop's
// expression into the body, so a reactive prop crossing the boundary becomes an
// ordinary leaf updater in the caller and has worked all along. An instance
// that cannot be inlined -- one under a dynamic `for`, or in a recursive cycle
// -- keeps its parameters, and nothing can write them, so the prop reached
// nothing at all.
//
// Promoting each prop to a var of the component is the whole of the fix, and
// deliberately the whole of this pass. passReactivity then treats it as the
// reactive cell it now is: the setter's assignment gets that prop's leaf
// updaters spliced in after it by the ordinary injection, and a prop feeding a
// condition inside the body gets a slot re-fire by the same route. Neither is
// written here, and neither is a rebuild of the instance -- which would throw
// away the subtree whose state the instance was retained to keep.
//
// The exception is a #[construct] prop, which gets the cell and no setter: the
// render rebuilds the instance for it instead (componentAbsorbs asks after the
// setter, and reuseOrCreate destroys and rebuilds when there is none). The cell
// is still needed, because "read while the instance is built" is not the same
// as "read from the constructor" -- a `@mount` handler, or the position an
// effect is written at, is a *method* of the record, and a parameter is not in
// scope there. Skipped entirely, `time.timer`'s two came out of the effect
// lowering as bare `interval`/`enabled` on every target that schedules with an
// effect (testdata/timer_in_loop.txtar).
var passComponentProps = pass{
	name:    "ComponentProps",
	enabled: hasInstanceRuntime,
	apply:   lowerComponentProps,
}

func lowerComponentProps(pkg *ir.Package, _ Features, opts Options) error {
	if pkg == nil {
		return nil
	}
	// The root has no caller, so nothing sets its props: it is the entry
	// point, and what it declares as props is bound once by the host.
	root := rootComponent(pkg, opts)
	for _, c := range pkg.Components {
		// RuntimeInstance is the mark the inliner leaves on a declaration it
		// met an instantiation of that it could not flatten, and a cell is
		// only ever reached through such an instance's setter. A declaration
		// without the mark is still on the list -- a recursive component is
		// its own caller, so it survives even when every call site of it
		// unrolled at build time -- and promoting its props there is not
		// merely wasted: the cells make passReactivity treat the component's
		// own control flow as a render slot, and the page ends up carrying a
		// slot renderer that reads cells only a factory declares, for a
		// factory no backend emits.
		if c == root || !ir.RuntimeInstance(pkg, c) {
			continue
		}
		setters := promoteProps(pkg, c)
		settleOnSet(pkg, c, setters, pkg.Mounts, pkg.PropReports)
	}
	return nil
}

// passAsyncProps types a func-typed prop of a component built at run time as
// a function that waits wherever a call site hands it one.
//
// Such a component calls the prop through itself, and the checker's points-to
// binds no library component's prop, so nothing colored that call:
// `async.query(fetch=…)` written straight into a component built at run time
// fetched on the drawing thread on fyne and gtk4, and on html read the Promise
// its fetch returned as the answer. A splice substitutes the function itself,
// which is colored, and so did an adapter's query, which splices into the
// adapter; on android a fetch handed `::fetchBook` was no suspend function.
// Before passEffect, which colors the mount that makes the call. Every
// target: android builds such a component as a composable of its own.
var passAsyncProps = pass{
	name:    "AsyncProps",
	enabled: func(Features) bool { return true },
	apply: func(pkg *ir.Package, _ Features, opts Options) error {
		if pkg == nil {
			return nil
		}
		root := rootComponent(pkg, opts)
		for _, c := range pkg.Components {
			if c != root && ir.RuntimeInstance(pkg, c) {
				colorAsyncProps(pkg, c, asyncProps(pkg, c))
			}
		}
		return nil
	},
}

// asyncProps is the props of c some call site hands a function that waits.
func asyncProps(pkg *ir.Package, c *ir.Component) map[string]bool {
	waits := map[string]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		ni, ok := n.(*ir.NodeInst)
		if !ok || ni.Component.In(pkg) != c {
			return nil
		}
		for a := range ni.ValueProps() {
			if a.Name != "" && handsAsync(pkg, a.Value) {
				waits[a.Name] = true
			}
		}
		return nil
	})
	return waits
}

// handsAsync reports whether e is a function that waits when it is called.
func handsAsync(pkg *ir.Package, e ir.Expr) bool {
	switch x := e.(type) {
	case *ir.Ident:
		if f, ok := x.Sym.In(pkg).(*ir.Func); ok && f.IsAsync {
			return true
		}
	case *ir.Lambda:
		if waitsWhenCalled(x.Func) {
			return true
		}
	case *ir.Closure:
		if waitsWhenCalled(x.Func.In(pkg)) {
			return true
		}
	}
	t := e.ExprType()
	return t != nil && t.Sig != nil && t.Sig.Color == ir.ColorAsync
}

// waitsWhenCalled reports whether a function literal's body waits: its flag,
// where the checker set one, or a call in it that does.
func waitsWhenCalled(f *ir.Func) bool {
	return f != nil && (f.IsAsync || ir.BlockHasAsyncCall(f.Block))
}

// colorAsyncProps types each prop in waits and every read of it as a function
// that waits, which is what passAsyncOffload and JavaScript's await read off a
// call through a value (ir.CallsAsyncValue). The cell passComponentProps
// promotes it to takes the prop's type.
func colorAsyncProps(pkg *ir.Package, c *ir.Component, waits map[string]bool) {
	if len(waits) == 0 {
		return
	}
	colored := map[ir.Symbol]*ir.Type{}
	for p := range c.ValueProps() {
		if p == nil || p.Sym == nil || !waits[p.Name] || p.Type == nil || p.Type.Sig == nil {
			continue
		}
		t := *p.Type
		sig := *p.Type.Sig
		sig.Color = ir.ColorAsync
		t.Sig = &sig
		p.Type = &t
		p.Sym.Type = &t
		colored[ir.Symbol(p.Sym)] = &t
	}
	_ = ir.Walk(c, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			if t := colored[id.Sym.In(pkg)]; t != nil {
				id.Type = t
			}
		}
		return nil
	})
}

// settleOnSet has a prop's setter settle the brackets whose keys read it, and
// report a write to the effects reporting one: passEffect settles and marks
// after every write to a var a key reads, and ran while the prop was still a
// parameter nothing could write. A prop's value is the only sign it was
// written, as on the interpreter, so a setter handed what the prop already
// holds reports nothing where the two compare.
func settleOnSet(pkg *ir.Package, c *ir.Component, setters, mounts []*ir.Func, reports map[*ir.Param][]ir.PropReport) {
	var settles []*ir.Func
	for _, f := range c.Funcs {
		if slices.Contains(mounts, f) {
			settles = append(settles, f)
		}
	}
	for _, setter := range setters {
		at := slices.IndexFunc(setter.Block, func(s ir.Stmt) bool { _, ok := s.(*ir.Assign); return ok })
		if at < 0 {
			continue
		}
		assign := setter.Block[at].(*ir.Assign)
		id, ok := assign.Target.(*ir.Ident)
		if !ok {
			continue
		}
		cell, ok := id.Sym.In(pkg).(*ir.Var)
		if !ok {
			continue
		}
		var called []*ir.Func
		for _, settle := range settles {
			if readsThroughCalls(pkg, settle.Block, cell) {
				setter.Block = append(setter.Block, callOf(settle))
				called = append(called, settle)
			}
		}
		init, _ := cell.Init.(*ir.Ident)
		param, _ := init.Sym.In(pkg).(*ir.Param)
		if len(reports[param]) == 0 {
			continue
		}
		var marks []ir.Stmt
		for _, r := range reports[param] {
			marks = append(marks, &ir.Assign{Target: &ir.Ident{Name: r.Dirty.Name, Type: r.Dirty.Type, Sym: ir.SymRef(r.Dirty)}, Op: ast.AssignSet, Value: &ir.Literal{Type: ir.TypBool, Value: "true"}})
			if !slices.Contains(called, r.Settle) {
				setter.Block = append(setter.Block, callOf(r.Settle))
				called = append(called, r.Settle)
			}
		}
		if at > 0 {
			setter.Block = slices.Insert(setter.Block, at, marks...)
			continue
		}
		if ir.RebuildIncomparable(cell.Type) == "" {
			marks = []ir.Stmt{&ir.If{
				Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinNeq, Left: ir.CloneExprSharingDecls(assign.Target), Right: ir.CloneExprSharingDecls(assign.Value)},
				Body: marks,
			}}
		}
		setter.Block = append(marks, setter.Block...)
	}
}

// readsThroughCalls reports whether stmts, or a func they call, read v.
func readsThroughCalls(pkg *ir.Package, stmts []ir.Stmt, v *ir.Var) bool {
	seen := map[*ir.Func]bool{}
	var reads func(root any) bool
	reads = func(root any) bool {
		found := false
		_ = ir.Walk(root, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Ident:
				if x.Sym.In(pkg) == ir.Symbol(v) {
					found = true
				}
			case *ir.Call:
				if f := x.Func.In(pkg); f != nil && !seen[f] {
					seen[f] = true
					found = found || reads(f.Block)
				}
			}
			if found {
				return ir.SkipAll
			}
			return nil
		})
		return found
	}
	return reads(stmts)
}

// contextProps turns each hidden context var of c into a prop defaulting to
// the context's default. Run on a component built at run time, which nothing
// splices a provider's value into.
//
// passContext threads that value to an instance as an argument named for the
// var, and as a var the instance never took it: html's factory declared it
// from the default, so every instance read the default under any provider;
// one reading state was refused for want of a setter; and bubbletea, whose
// render function takes an instance's props as parameters, read a Model field
// that does not exist. As a prop it is a parameter on bubbletea and, through
// promoteProps, a cell with a setter on the instance runtimes.
func contextProps(pkg *ir.Package, c *ir.Component) {
	renames := map[ir.Symbol]string{}
	symRenames := map[ir.Symbol]ir.Symbol{}
	kept := c.Vars[:0]
	for _, v := range c.Vars {
		if !v.Synthesized || !strings.HasPrefix(v.Name, "__ctx_") {
			kept = append(kept, v)
			continue
		}
		param := &ir.Param{Name: v.Name, Type: v.Type}
		c.Props = append(c.Props, &ir.Prop{Name: v.Name, Type: v.Type, Default: v.Init, Sym: param})
		renames[v] = param.Name
		symRenames[v] = param
	}
	c.Vars = kept
	if len(renames) == 0 {
		return
	}
	c.Stmts = renameIdents(pkg, c.Stmts, renames, symRenames)
	for _, f := range c.Funcs {
		f.Block = renameIdents(pkg, f.Block, renames, symRenames)
	}
	for _, v := range c.Vars {
		v.Init = renameInExpr(pkg, v.Init, renames, symRenames)
	}
}

// promoteProps turns each of c's props into a var initialized from the
// parameter, rewrites the body to read the var, and gives each one a setter.
func promoteProps(pkg *ir.Package, c *ir.Component) []*ir.Func {
	if c == nil || !c.HasValueProps() {
		return nil
	}
	symRenames := make(map[ir.Symbol]ir.Symbol, len(c.Props))
	renames := make(map[ir.Symbol]string, len(c.Props))
	vars := make([]*ir.Var, 0, len(c.Props))
	setters := make([]*ir.Func, 0, len(c.Props))

	for p := range c.ValueProps() {
		if p == nil || p.Sym == nil {
			continue
		}
		v := &ir.Var{
			Name: PropCell(p.Name),
			Type: p.Holds(),
			// The parameter still carries the value in: promoting the prop
			// gives it somewhere writable to live, not a second way to arrive.
			Init:        &ir.Ident{Name: p.Name, Type: p.Holds(), Sym: ir.SymRef(p.Sym)},
			Synthesized: true,
		}
		vars = append(vars, v)
		symRenames[ir.Symbol(p.Sym)] = v
		renames[ir.Symbol(p.Sym)] = v.Name
		// No setter for a #[construct] prop: its absence is what
		// componentAbsorbs reads to say the instance cannot take a new value
		// and has to be rebuilt. Nor for a const one, whose value never
		// changes after the instance is built.
		if !p.Construct && !p.Const {
			setters = append(setters, propSetter(pkg, p, v))
		}
	}
	if len(vars) == 0 {
		return nil
	}

	// Every read of the parameter becomes a read of the var -- except the
	// initializers just built, which are the one place the parameter is still
	// meant to be read.
	c.Stmts = renameIdents(pkg, c.Stmts, renames, symRenames)
	for _, f := range c.Funcs {
		f.Block = renameIdents(pkg, f.Block, renames, symRenames)
	}
	for _, v := range c.Vars {
		v.Init = renameInExpr(pkg, v.Init, renames, symRenames)
	}

	// Ahead of the component's own vars, because a var initializer may read a
	// prop and every backend initializes a record's cells in this order. A
	// promoted prop reads only its parameter, so nothing of the component's
	// can precede it.
	c.Vars = append(vars, c.Vars...)
	c.Funcs = append(c.Funcs, setters...)
	return setters
}

// propSetter is the function UpdateComponent reaches for one prop: it writes
// the cell, and passReactivity appends whatever reads that cell.
//
// A value equal to the cell's returns before the write, so nothing reading
// the prop updates: a render hands every instance it holds each prop again,
// and the Pokédex's 237 move rows each re-rendered for every move's answer
// that arrived, though one row at most had changed.
func propSetter(pkg *ir.Package, p *ir.Prop, v *ir.Var) *ir.Func {
	param := &ir.Param{Name: "__v", Type: p.Holds()}
	cell := func() *ir.Ident { return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true} }
	arg := func() *ir.Ident { return &ir.Ident{Name: param.Name, Type: param.Type, Sym: ir.SymRef(param)} }
	var block []ir.Stmt
	if comparedByValue(pkg, p.Holds(), map[*ir.StructDef]bool{}) {
		block = append(block, &ir.If{
			Cond: &ir.Binary{Op: ast.BinEq, Left: cell(), Right: arg(), Type: ir.TypBool},
			Body: []ir.Stmt{&ir.Return{}},
		})
	}
	block = append(block, &ir.Assign{Target: cell(), Op: ast.AssignSet, Value: arg()})
	return &ir.Func{
		Name:   ir.ComponentSetter(p.Name),
		Params: []*ir.Param{param},
		Return: ir.TypVoid,
		Purity: ir.PurityMutates,
		Block:  block,
	}
}

// setterGuard is the return propSetter put first in fn, or nil: the value
// it compares is fn's last parameter, a record's setter taking the record
// before it, and what follows the return may since have become its else.
func setterGuard(pkg *ir.Package, fn *ir.Func) *ir.If {
	if len(fn.Block) == 0 {
		return nil
	}
	guard, ok := fn.Block[0].(*ir.If)
	if !ok || len(guard.Body) != 1 {
		return nil
	}
	if ret, ok := guard.Body[0].(*ir.Return); !ok || ret.Value != nil {
		return nil
	}
	eq, ok := guard.Cond.(*ir.Binary)
	if !ok || eq.Op != ast.BinEq {
		return nil
	}
	arg, ok := eq.Right.(*ir.Ident)
	if !ok || len(fn.Params) == 0 || arg.Sym.In(pkg) != ir.Symbol(fn.Params[len(fn.Params)-1]) {
		return nil
	}
	return guard
}

// comparedByValue reports whether every target's == between two values of t
// is SNGL's: a scalar, a string, an enum without payloads, a single-base unit,
// and an option or a program's struct of those. A map, a function, a handle
// and a host's value are left to be written whatever they hold, and so is a
// list: with lists compared, the Pokédex's gtk4 Go tests left its forms
// unrendered and its evolution rows removed a freed widget, which no smaller
// program has yet reproduced.
func comparedByValue(pkg *ir.Package, t *ir.Type, seen map[*ir.StructDef]bool) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case ir.TypeBool, ir.TypeInt, ir.TypeFloat, ir.TypeString:
		return true
	case ir.TypeEnum:
		return ir.PayloadEnum(pkg, t) == nil
	case ir.TypeUnit:
		ud := ir.UnitDeclOf(pkg, t)
		return ud != nil && ud.IsSingleBase()
	case ir.TypeOption:
		return len(t.Elems) == 1 && comparedByValue(pkg, t.Elems[0], seen)
	case ir.TypeStruct:
		def := ir.CopiedStruct(pkg, t)
		if def == nil || len(def.TypeParams) > 0 || ir.IsBuilder(t) {
			return false
		}
		if seen[def] {
			return true
		}
		seen[def] = true
		for _, f := range def.Fields {
			if f == nil || !comparedByValue(pkg, f.Type, seen) {
				return false
			}
		}
		return true
	}
	return false
}

// PropCell is the cell a prop is promoted to. Prefixed rather than shadowing
// the parameter, because the parameter is still what carries the value in and
// one name for both would make the initializer read itself.
func PropCell(prop string) string { return "__prop_" + prop }
