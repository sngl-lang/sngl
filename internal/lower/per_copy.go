package lower

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// perCopyCells gives each var of a component spliced under loops one cell per
// copy of those loops, for a target that keeps no state of an instance's own
// (Features.InstanceState). Hoisted as it is, a var is one cell every copy
// writes: two rows of a list share one counter.
//
// The var becomes a map from the copy's key to its value -- the loops'
// identities or indices, joined -- and every use in the body goes through it: a read is
// `cell.get(key, init)`, so a copy nothing has written yet reads the value the
// var was declared with, and a write goes through a temporary it is stored back
// from, which covers an assignment, a toggle and a mutating method alike. The
// initializer is read where the copy is, so one naming a prop reads that copy's
// argument. A func of the component's that touches a cell is handed the key as
// a trailing parameter.
//
// Keyed by the copy's identity (CopyIdentity), so a list the program reorders
// keeps each cell with its element; by position where the loop has none.
func perCopyCells(pkg *ir.Package, at string, body []ir.Stmt, vars []*ir.Var, funcs []*ir.Func, loops []*ir.For, rec *loopRecorders) ([]ir.Stmt, error) {
	cells := map[*ir.Var]ir.Expr{}
	for _, v := range vars {
		init := v.Init
		if init == nil {
			init = ir.ZeroExpr(v.Type)
		}
		cells[v] = init
	}
	for _, v := range vars {
		v.Type = ir.MapOf(ir.TypString, v.Type)
		v.Init = &ir.MapLitIR{Type: v.Type}
	}

	through := nodeMethods(rec.pkg, body)
	keyed := cellFuncs(rec.pkg, funcs, cells, through)
	temps := new(int)
	for fn, param := range keyed {
		if through[fn] != nil {
			continue
		}
		fn.Params = append(fn.Params, param)
		fn.Block = rewriteCells(rec.pkg, fn.Block, cells, keyed, temps, func() ir.Expr { return paramIdent(param) })
	}
	restore, err := keyEffectsByCopy(pkg, at, body, cells, keyed, temps, loops, rec)
	if err != nil {
		return nil, err
	}
	body = rec.insert(body)
	body = rewriteCells(rec.pkg, body, cells, keyed, temps, func() ir.Expr { return CopyIdentity(loops) })
	restore()
	rec.inits = map[*ir.Var]ir.Expr{}
	for _, v := range vars {
		rec.inits[v] = rewriteCellExpr(rec.pkg, deepCloneExpr(cells[v]), cells, keyed, temps, func() ir.Expr { return CopyIdentity(loops) })
	}
	passLoopVars(rec.pkg, body, funcs, loops)
	seen := map[string]bool{}
	uniqueCellTemps(rec.pkg, body, seen)
	for _, fn := range funcs {
		uniqueCellTemps(rec.pkg, fn.Block, seen)
	}
	return body, nil
}

// uniqueCellTemps gives each cell write's temporary a name of its own. A
// write of an enclosing component's cell reaches a body spliced inside it
// through a two-way binding, as a copy of the write already rewritten --
// async.query's `pending = true` and `pending = false`, writing the cell of
// the wrapper holding its unbound props -- so two copies declared one name,
// which the fold splicing each `if true` into its list made one scope.
func uniqueCellTemps(pkg *ir.Package, stmts []ir.Stmt, seen map[string]bool) {
	_ = ir.Walk(stmts, func(nd ir.Node) error {
		w, ok := nd.(*ir.If)
		if !ok || len(w.Body) == 0 {
			return nil
		}
		lit, ok := w.Cond.(*ir.Literal)
		if !ok || lit.Value != "true" {
			return nil
		}
		lv, ok := w.Body[0].(*ir.LocalVar)
		if !ok || lv.Sym == nil || !lv.Sym.Synthesized || !strings.HasPrefix(lv.Name, "__cell") {
			return nil
		}
		if !seen[lv.Name] {
			seen[lv.Name] = true
			return nil
		}
		name := lv.Name
		for k := 2; seen[name]; k++ {
			name = fmt.Sprintf("%s_%d", lv.Name, k)
		}
		seen[name] = true
		old := lv.Sym
		fresh := &ir.Var{Name: name, Type: old.Type, Synthesized: true}
		lv.Name, lv.Sym = name, fresh
		_ = ir.Rewrite(w.Body[1:], func(n ir.Node) (ir.Node, error) {
			if id, ok := n.(*ir.Ident); ok && id.Sym.In(pkg) == ir.Symbol(old) {
				return &ir.Ident{Name: name, Type: id.Type, Sym: ir.SymRef(fresh), Synthesized: true}, nil
			}
			return n, nil
		})
		return nil
	})
}

// keyEffectsByCopy routes the cells an effect's handlers touch through the
// copy's key, which the handlers are handed rather than read: passEffect runs
// them from the settle, outside the loops the key is built from. So the
// effect is keyed `on` the copy's key -- which the settle evaluates where the
// copy is, and hands each handler -- and each handler reads its cells through
// the parameter that receives it. An effect keyed `on` something already --
// async.query's, in a card per row -- is keyed on the pair, `{copy, on}`,
// and its handlers read each half off what they are handed: a change of
// either is a change of key, as it was of the one.
//
// The handlers are rewritten here and held out of the body's rewrite, which
// would otherwise route the cells it already routed a second time; restore
// puts them back.
func keyEffectsByCopy(pkg *ir.Package, at string, body []ir.Stmt, cells map[*ir.Var]ir.Expr, keyed map[*ir.Func]*ir.Param, temps *int, loops []*ir.For, rec *loopRecorders) (restore func(), err error) {
	var held []func()
	restore = func() {
		for _, f := range held {
			f()
		}
	}
	_ = ir.WalkStmts(body, func(s ir.Stmt) error {
		n, ok := s.(*ir.NodeInst)
		if !ok || !isEffectNode(pkg, n) || n.Enter || !handlersTouchCells(rec.pkg, n, cells, keyed) && !handlersReadLoops(rec.pkg, n, loops) {
			return nil
		}
		// Keyed by the copy already, by the splice of a component inside this
		// one -- async.query inside the wrapper holding its unbound props --
		// whose loops are these: each handler reads the key it was handed
		// into its local, which routes these cells too.
		if keyedByCopy(n) {
			for h := range n.Handlers() {
				fn := h.Func()
				if fn == nil {
					continue
				}
				local := copyKeyLocal(fn)
				block := rewriteCells(rec.pkg, fn.Block, cells, keyed, temps, func() ir.Expr { return CopyIdentity(loops) })
				keyOf := func() ir.Expr {
					return &ir.Ident{Name: local.Name, Type: local.Type, Sym: ir.SymRef(local), Synthesized: true}
				}
				block = keyPartsFrom(rec.pkg, block, loops, keyOf)
				block = rec.bind(n, h.Name, block, loops, keyOf)
				fn.Block = nil
				held = append(held, func() { fn.Block = block })
			}
			return nil
		}
		on := effectKeyExpr(n)
		if on == nil {
			for h := range n.Handlers() {
				if len(h.Func().Params) > 0 {
					err = fmt.Errorf("%s: an effect in a component built once per copy of a loop reads that component's state, and its @%s takes a parameter with no `on` to fill it; drop the parameter", at, h.Name)
					return ir.SkipAll
				}
			}
		}
		keyType := ir.TypString
		key := ir.Expr(CopyIdentity(loops))
		if on != nil {
			pair := &ir.StructDef{Anon: true, Fields: []*ir.StructField{
				{Name: "copy", Type: ir.TypString},
				{Name: ir.EffectOn, Type: on.ExprType()},
			}}
			keyType = pair.SymType()
			key = &ir.StructLit{Type: keyType, Def: ir.RefTo(pair), Fields: []ir.FieldInit{
				{Name: "copy", Value: key},
				{Name: ir.EffectOn, Value: on},
			}}
			n.Props = slices.DeleteFunc(n.Props, func(a ir.Arg) bool { return !a.Event && a.Name == ir.EffectOn })
			if len(n.TypeArgs) > 0 {
				n.TypeArgs = slices.Clone(n.TypeArgs)
				n.TypeArgs[0] = keyType
			}
		}
		n.Props = append(n.Props, ir.Arg{Name: ir.EffectOn, Value: key})
		for h := range n.Handlers() {
			param := &ir.Param{Name: "__copy", Type: keyType}
			// The halves are read into locals where the handler starts: the
			// key is what the settle hands it now, and a mount that waits
			// writes its cells after the wait, when a later copy's mount may
			// have been handed another -- a local is what that tail captures.
			var entry []ir.Stmt
			local := func(name string, t *ir.Type, init ir.Expr) func() ir.Expr {
				v := &ir.Var{Name: name, Type: t, Synthesized: true}
				entry = append(entry, &ir.LocalVar{Name: name, Type: t, Init: init, Sym: v})
				return func() ir.Expr { return &ir.Ident{Name: name, Type: t, Sym: ir.SymRef(v), Synthesized: true} }
			}
			var copyInit ir.Expr = paramIdent(param)
			if on != nil {
				copyInit = &ir.Select{Type: ir.TypString, Operand: paramIdent(param), Field: "copy"}
			}
			copyOf := local(copyKeyName, ir.TypString, copyInit)
			var was *ir.Param
			var onOf func() ir.Expr
			if on != nil {
				if len(h.Func().Params) > 0 {
					was = h.Func().Params[0]
					onOf = local(was.Name, was.Type, &ir.Select{Type: was.Type, Operand: paramIdent(param), Field: ir.EffectOn})
				}
			}
			h.Func().Params = []*ir.Param{param}
			block := rewriteCells(rec.pkg, h.Func().Block, cells, keyed, temps, func() ir.Expr { return CopyIdentity(loops) })
			block = keyPartsFrom(rec.pkg, block, loops, copyOf)
			block = rec.bind(n, h.Name, block, loops, copyOf)
			if was != nil {
				block = newExprWalker(func(e ir.Expr) ir.Expr {
					if id, ok := e.(*ir.Ident); ok && id.Sym.In(rec.pkg) == ir.Symbol(was) {
						return onOf()
					}
					return e
				}).stmts(block)
			}
			block = append(entry, block...)
			fn := h.Func()
			fn.Block = nil
			held = append(held, func() { fn.Block = block })
		}
		return nil
	})
	if err != nil {
		restore()
	}
	return restore, err
}

// copyPairOn is the `on` half of a key keyEffectsByCopy paired with the copy,
// or nil for any other key. Where that half steps into the loop the copy is
// made by, `rows[i].n`, the copy half adds nothing a write could change, so
// the write reaches the copy through the cell the `on` half names: read as
// one opaque struct, a write to one row ran every row's @update.
func copyPairOn(pkg *ir.Package, key ir.Expr) ir.Expr {
	lit, ok := key.(*ir.StructLit)
	if !ok || lit.Def.In(pkg) == nil || !lit.Def.In(pkg).Anon || len(lit.Fields) != 2 || lit.Fields[0].Name != "copy" || lit.Fields[1].Name != ir.EffectOn {
		return nil
	}
	return lit.Fields[1].Value
}

// copyKeyName is the local an effect's handler reads its copy's key into
// where it starts (keyEffectsByCopy).
const copyKeyName = "__copyKey"

// copyKeyLocal is the local fn reads its copy's key into, nil for a handler
// no splice keyed by its copy.
func copyKeyLocal(fn *ir.Func) *ir.Var {
	for _, st := range fn.Block {
		if lv, ok := st.(*ir.LocalVar); ok && lv.Name == copyKeyName && lv.Sym != nil && lv.Sym.Synthesized {
			return lv.Sym
		}
	}
	return nil
}

// dropUnreadCopyKeys runs once splicing is done, since an enclosing
// component's splice reads the key a handler does not.
func dropUnreadCopyKeys(pkg *ir.Package, stmts []ir.Stmt) {
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		n, ok := s.(*ir.NodeInst)
		if !ok || !isEffectNode(pkg, n) || !keyedByCopy(n) {
			return nil
		}
		for h := range n.Handlers() {
			block := h.Func().Block
			for i := 0; i < len(block); {
				lv, ok := block[i].(*ir.LocalVar)
				if !ok || lv.Sym == nil || !lv.Sym.Synthesized {
					break
				}
				if readsSym(pkg, block[i+1:], lv.Sym) || !ir.Reevaluable(lv.Init) {
					i++
					continue
				}
				block = slices.Delete(slices.Clone(block), i, i+1)
			}
			h.Func().Block = block
		}
		return nil
	})
}

// keyedByCopy reports whether a splice already keyed n's handlers by the copy.
func keyedByCopy(n *ir.NodeInst) bool {
	for h := range n.Handlers() {
		if copyKeyLocal(h.Func()) != nil {
			return true
		}
	}
	return false
}

// keyPartsFrom reads each loop index a copy key is built from out of param,
// which holds the whole key (CopyIdentity): `string(__copy0)` is its first part.
// That covers every key a splice wrote into the handlers, an enclosing
// component's included -- a handler its call site wrote reads that
// component's cells by the loops around it, which are the outer of these.
// An index read any other way is the program's, and passEffect says where.
func keyPartsFrom(pkg *ir.Package, block []ir.Stmt, loops []*ir.For, key func() ir.Expr) []ir.Stmt {
	part := map[*ir.LoopVar]int{}
	for k, fs := range loops {
		part[loopIndex(fs, k)] = k
	}
	_ = ir.Rewrite(block, func(nd ir.Node) (ir.Node, error) {
		c, ok := nd.(*ir.Conversion)
		if !ok || c.Type.Kind != ir.TypeString {
			return nd, nil
		}
		id, ok := c.Operand.(*ir.Ident)
		if !ok {
			return nd, nil
		}
		lv, ok := id.Sym.In(pkg).(*ir.LoopVar)
		if !ok {
			return nd, nil
		}
		k, ok := part[lv]
		if !ok {
			return nd, nil
		}
		return partOfCopyKey(key(), loops, k), nil
	})
	return block
}

// partOfCopyKey is loop k's part of key, the CopyIdentity of loops.
func partOfCopyKey(key ir.Expr, loops []*ir.For, k int) ir.Expr {
	if len(loops) == 1 {
		return key
	}
	sep := "/"
	if Keyed(loops) {
		sep = IdentitySep
	}
	parts := ir.ListOf(ir.TypString)
	return &ir.Index{Type: ir.TypString, Operand: &ir.Call{
		Type: parts,
		Func: ir.RefTo(ir.IntrinsicMethod("split", "string.split", ir.TypString, parts)),
		Args: []ir.CallArg{{Value: key}, {Value: stringLit(sep)}},
	}, Idx: intLiteralLit(k)}
}

// loopRecorders remembers, for each copy, what an effect's @unmount reads
// through the loop variables -- a prop bound to one was substituted into it
// as that read: `logger(name = row)` under `for var row` reads `row`, and
// under `for var &row` the `rows[i].name` passRefLoop made of `row.name`. The
// handler runs from the settle, outside the loops, and the list there no
// longer holds a copy that left it: the @unmount of a removed row read "", or
// an index out of range, where an instance reads the value it was last
// handed.
//
// So each such effect is preceded by a recorder: an effect keyed on the copy
// and those values together, whose @mount stores them in a cell keyed by the
// copy. A change of value rekeys the recorder alone, and the @unmount reads
// what it stored, the last values the copy was rendered with. A write through
// a loop variable -- a two-way prop bound to `rows[i].count` -- still lands in
// the list, at the index the recorder kept.
type loopRecorders struct {
	effect *ir.Component
	pkg    *ir.Package
	name   func(string) string
	// before is each effect's recorder, inserted ahead of it.
	before map[*ir.NodeInst]*ir.NodeInst
	held   map[*ir.NodeInst]*loopRecord
	// vars are the cells the recorders write, for the owner to declare.
	vars []*ir.Var
	// inits is what each cell perCopyCells made starts at, read where a copy is.
	inits map[*ir.Var]ir.Expr
}

type loopRecord struct {
	cell  *ir.Var
	key   *ir.Type
	reads []string
}

// bind binds what block, n's handler for event, reads through a loop
// variable for the copy key names. Every handler but @unmount runs while the
// copy is in the list -- an @update runs before the bracket rekeys, so a
// recorder would hand it the value from before the write -- and reads it
// there (loopVarsFrom); an @unmount reads what n's recorder stored.
func (rec *loopRecorders) bind(n *ir.NodeInst, event string, block []ir.Stmt, loops []*ir.For, key func() ir.Expr) []ir.Stmt {
	if event != ir.EffectUnmount {
		return loopVarsFrom(rec.pkg, block, loops, key)
	}
	if len(loopVarsRead(rec.pkg, block, loops)) == 0 {
		return block
	}
	r := rec.record(n, loops)
	locals := map[string]*ir.Var{}
	var binds []ir.Stmt
	block = replaceCopyReads(rec.pkg, block, loops, func(k string, e ir.Expr) ir.Expr {
		v := locals[k]
		if v == nil {
			i := slices.Index(r.reads, k)
			t := e.ExprType()
			v = &ir.Var{Name: fmt.Sprintf("__copied%d", i), Type: t, Synthesized: true}
			stored := cellGet(r.cell, ir.ZeroExpr(r.key), key())
			binds = append(binds, &ir.LocalVar{Name: v.Name, Type: t, Sym: v, Init: &ir.Select{Type: t, Operand: stored, Field: fmt.Sprintf("v%d", i)}})
			locals[k] = v
		}
		return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true}
	})
	at := 0
	for i, st := range block {
		if lv, ok := st.(*ir.LocalVar); ok && lv.Name == copyKeyName {
			at = i + 1
		}
	}
	return slices.Concat(block[:at], binds, block[at:])
}

// record is n's recorder: it stores every read through a loop variable n's
// @unmount makes.
func (rec *loopRecorders) record(n *ir.NodeInst, loops []*ir.For) *loopRecord {
	if r := rec.held[n]; r != nil {
		return r
	}
	def := &ir.StructDef{Anon: true, Fields: []*ir.StructField{{Name: "copy", Type: ir.TypString}}}
	inits := []ir.FieldInit{{Name: "copy", Value: CopyIdentity(loops)}}
	r := &loopRecord{}
	for h := range n.Handlers() {
		if h.Name != ir.EffectUnmount {
			continue
		}
		replaceCopyReads(rec.pkg, deepCloneStmts(h.Func().Block), loops, func(k string, e ir.Expr) ir.Expr {
			if !slices.Contains(r.reads, k) {
				name := fmt.Sprintf("v%d", len(r.reads))
				r.reads = append(r.reads, k)
				def.Fields = append(def.Fields, &ir.StructField{Name: name, Type: e.ExprType()})
				inits = append(inits, ir.FieldInit{Name: name, Value: deepCloneExpr(e)})
			}
			return e
		})
	}
	r.key = def.SymType()
	cellType := ir.MapOf(ir.TypString, r.key)
	r.cell = &ir.Var{Name: rec.name("__copied"), Type: cellType, Init: &ir.MapLitIR{Type: cellType}, Synthesized: true}
	param := &ir.Param{Name: "__rendered", Type: r.key}
	recorder := &ir.NodeInst{Name: n.Name, Component: ir.RefTo(rec.effect), Props: []ir.Arg{
		{Name: ir.EffectOn, Value: &ir.StructLit{Type: r.key, Def: ir.RefTo(def), Fields: inits}},
		ir.Handle(ir.EffectMount, &ir.Func{Pkg: rec.pkg, Params: []*ir.Param{param}, Block: []ir.Stmt{
			&ir.Assign{
				Target: &ir.Index{Type: r.key, Operand: cellIdent(r.cell), Idx: &ir.Select{Type: ir.TypString, Operand: paramIdent(param), Field: "copy"}},
				Op:     ast.AssignSet,
				Value:  paramIdent(param),
			},
		}})}}
	if rec.held == nil {
		rec.held, rec.before = map[*ir.NodeInst]*loopRecord{}, map[*ir.NodeInst]*ir.NodeInst{}
	}
	rec.held[n], rec.before[n] = r, recorder
	rec.vars = append(rec.vars, r.cell)
	return r
}

// insert puts each recorder ahead of the effect it records for.
func (rec *loopRecorders) insert(body []ir.Stmt) []ir.Stmt {
	if len(rec.before) == 0 {
		return body
	}
	return ir.RewriteBlocks(body, func(stmts []ir.Stmt) []ir.Stmt {
		var out []ir.Stmt
		for _, s := range stmts {
			if n, ok := s.(*ir.NodeInst); ok && rec.before[n] != nil {
				out = append(out, rec.before[n])
				delete(rec.before, n)
			}
			out = append(out, s)
		}
		return out
	})
}

// replaceCopyReads hands with each widest read in block that goes through a
// variable of loops -- a chain of fields and indices from a var or a loop
// variable, with a loop variable somewhere in it -- and puts what with
// returns in its place. A write's target stays a place: only the reads it
// indexes by are handed over.
func replaceCopyReads(pkg *ir.Package, block []ir.Stmt, loops []*ir.For, with func(key string, e ir.Expr) ir.Expr) []ir.Stmt {
	vars := map[*ir.LoopVar]bool{}
	for _, fs := range loops {
		for _, lv := range []*ir.LoopVar{fs.KeySym, fs.ValueSym} {
			if lv != nil {
				vars[lv] = true
			}
		}
	}
	var path func(ir.Expr) (string, bool, bool)
	path = func(e ir.Expr) (key string, ok, viaLoop bool) {
		switch x := e.(type) {
		case *ir.Ident:
			switch sym := x.Sym.In(pkg).(type) {
			case *ir.LoopVar:
				return "id(" + identityOf(sym) + ")", true, vars[sym]
			case *ir.Var:
				return "id(" + identityOf(sym) + ")", true, false
			}
		case *ir.Literal:
			return "lit(" + x.Value + ")", true, false
		case *ir.Select:
			k, ok, via := path(x.Operand)
			return k + "." + x.Field, ok, via
		case *ir.Index:
			k, ok, via := path(x.Operand)
			ik, iok, ivia := path(x.Idx)
			return k + "[" + ik + "]", ok && iok, via || ivia
		}
		return "", false, false
	}
	visit := func(nd ir.Node) (ir.Node, error) {
		if e, ok := nd.(ir.Expr); ok {
			if k, ok, via := path(e); ok && via {
				return with(k, e), ir.SkipDir
			}
		}
		return nd, nil
	}
	reads := func(e ir.Expr) ir.Expr {
		if e == nil {
			return nil
		}
		holder := []ir.Stmt{&ir.Return{Value: e}}
		_ = ir.Rewrite(holder, visit)
		return holder[0].(*ir.Return).Value
	}
	var place func(ir.Expr) ir.Expr
	place = func(e ir.Expr) ir.Expr {
		switch x := e.(type) {
		case *ir.Select:
			x.Operand = place(x.Operand)
		case *ir.Index:
			x.Operand = place(x.Operand)
			x.Idx = reads(x.Idx)
		}
		return e
	}
	_ = ir.Rewrite(block, func(nd ir.Node) (ir.Node, error) {
		switch x := nd.(type) {
		case *ir.Assign:
			x.Target, x.Value = place(x.Target), reads(x.Value)
			return x, ir.SkipDir
		case *ir.Toggle:
			x.Target = place(x.Target)
			return x, ir.SkipDir
		case *ir.CallStmt:
			if x.Call != nil && len(x.Call.Args) > 0 && mutatesReceiver(x.Call.Func.In(pkg)) {
				x.Call.Args[0].Value = place(x.Call.Args[0].Value)
				for i := range x.Call.Args[1:] {
					x.Call.Args[i+1].Value = reads(x.Call.Args[i+1].Value)
				}
				return x, ir.SkipDir
			}
		}
		return visit(nd)
	})
	return block
}

// loopVarsRead is each variable of loops block reads, in the loops' order.
func loopVarsRead(pkg *ir.Package, block []ir.Stmt, loops []*ir.For) []*ir.LoopVar {
	seen := map[*ir.LoopVar]bool{}
	_ = ir.Walk(block, func(nd ir.Node) error {
		if id, ok := nd.(*ir.Ident); ok {
			if lv, ok := id.Sym.In(pkg).(*ir.LoopVar); ok {
				seen[lv] = true
			}
		}
		return nil
	})
	var out []*ir.LoopVar
	for _, fs := range loops {
		for _, lv := range []*ir.LoopVar{fs.KeySym, fs.ValueSym} {
			if lv != nil && seen[lv] && !slices.Contains(out, lv) {
				out = append(out, lv)
			}
		}
	}
	return out
}

// loopVarsFrom binds each loop variable block reads -- a loop's index or its
// element -- to the copy key names, where the handler starts: the handler
// runs from the settle, outside the loops, and a call site's `@load(got) {
// seen[w] = got }` under `for var w` named a w nothing there binds, which
// passEffect refused. The element is found by walking the loop's iterable to
// the index the key holds; an inner loop's iterable reads the outer loops'
// variables as this binds them. Bound after the local the key is read into,
// so a mount that waits reads the copy it was handed.
func loopVarsFrom(pkg *ir.Package, block []ir.Stmt, loops []*ir.For, key func() ir.Expr) []ir.Stmt {
	read := map[*ir.LoopVar]bool{}
	_ = ir.Walk(block, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			if lv, ok := id.Sym.In(pkg).(*ir.LoopVar); ok {
				read[lv] = true
			}
		}
		return nil
	})
	deepest := -1
	for k, fs := range loops {
		if read[fs.KeySym] || fs.ValueSym != nil && read[fs.ValueSym] {
			deepest = k
		}
	}
	if deepest < 0 {
		return block
	}
	// What the inner loops' iterables read is read too: they are walked here.
	for _, fs := range loops[1 : deepest+1] {
		_ = ir.Walk(fs.Iter, func(n ir.Node) error {
			if id, ok := n.(*ir.Ident); ok {
				if lv, ok := id.Sym.In(pkg).(*ir.LoopVar); ok {
					read[lv] = true
				}
			}
			return nil
		})
	}
	renames := map[ir.Symbol]string{}
	symRenames := map[ir.Symbol]ir.Symbol{}
	var binds []ir.Stmt
	for k, fs := range loops[:deepest+1] {
		part := partOfCopyKey(key(), loops, k)
		scan := &ir.For{
			Key:      fmt.Sprintf("__copyAt%d", k),
			KeySym:   &ir.LoopVar{Name: fmt.Sprintf("__copyAt%d", k), Type: fs.KeySym.Type},
			Iter:     renameInExpr(pkg, deepCloneExpr(fs.Iter), renames, symRenames),
			ElemType: fs.ElemType,
			AST:      fs.AST,
		}
		var found []ir.Stmt
		bind := func(lv *ir.LoopVar, from *ir.LoopVar) {
			v := &ir.Var{Name: fmt.Sprintf("%s__at%d", lv.Name, k), Type: lv.Type, Synthesized: true}
			binds = append(binds, &ir.LocalVar{Name: v.Name, Type: v.Type, Sym: v, Init: ir.ZeroExpr(v.Type)})
			found = append(found, &ir.Assign{Target: &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true}, Op: ast.AssignSet, Value: &ir.Ident{Name: from.Name, Type: from.Type, Sym: ir.SymRef(from), Synthesized: true}})
			renames[ir.Symbol(lv)] = v.Name
			symRenames[ir.Symbol(lv)] = v
		}
		if read[fs.KeySym] {
			bind(fs.KeySym, scan.KeySym)
		}
		scan.Value = "_"
		if fs.ValueSym != nil && (read[fs.ValueSym] || fs.Identity != nil) {
			scan.Value = fmt.Sprintf("__copyElemAt%d", k)
			scan.ValueSym = &ir.LoopVar{Name: scan.Value, Type: fs.ValueSym.Type}
			if read[fs.ValueSym] {
				bind(fs.ValueSym, scan.ValueSym)
			}
		}
		// The copy is found by what it is known by: its identity, read off the
		// scan's own variables, or its index.
		var at ir.Expr = &ir.Conversion{Type: ir.TypString, Operand: &ir.Ident{Name: scan.Key, Type: scan.KeySym.Type, Sym: ir.SymRef(scan.KeySym), Synthesized: true}}
		if fs.Identity != nil {
			own := map[ir.Symbol]string{fs.KeySym: scan.KeySym.Name}
			ownSyms := map[ir.Symbol]ir.Symbol{fs.KeySym: scan.KeySym}
			if fs.ValueSym != nil {
				own[fs.ValueSym], ownSyms[fs.ValueSym] = scan.ValueSym.Name, scan.ValueSym
			}
			at = renameInExpr(pkg, renameInExpr(pkg, deepCloneExpr(fs.Identity), own, ownSyms), renames, symRenames)
		}
		scan.Body = []ir.Stmt{&ir.If{
			Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinEq, Left: at, Right: part},
			Body: found,
		}}
		scan.IterKind = ir.DeriveIterKind(scan)
		binds = append(binds, scan)
	}
	block = renameIdents(pkg, block, renames, symRenames)
	// After the local the key is read into, where a splice put one.
	at := 0
	for i, st := range block {
		if lv, ok := st.(*ir.LocalVar); ok && lv.Name == copyKeyName {
			at = i + 1
		}
	}
	return slices.Concat(block[:at], binds, block[at:])
}

// handlersTouchCells reports whether any of n's handlers reads or writes a
// cell, directly or through a func handed the key.
func handlersTouchCells(pkg *ir.Package, n *ir.NodeInst, cells map[*ir.Var]ir.Expr, keyed map[*ir.Func]*ir.Param) bool {
	touches := false
	for h := range n.Handlers() {
		_ = ir.Walk(h.Func().Block, func(nd ir.Node) error {
			switch x := nd.(type) {
			case *ir.Ident:
				if v, ok := x.Sym.In(pkg).(*ir.Var); ok && cells[v] != nil {
					touches = true
				}
			case *ir.Call:
				if keyed[x.Func.In(pkg)] != nil {
					touches = true
				}
			}
			if touches {
				return ir.SkipAll
			}
			return nil
		})
	}
	return touches
}

// handlersReadLoops reports whether any of n's handlers reads a variable of
// loops: a prop bound to one, `kept(name = row.id)` under `for var row`, is
// substituted into the handler as that variable, which the settle running it
// does not bind.
func handlersReadLoops(pkg *ir.Package, n *ir.NodeInst, loops []*ir.For) bool {
	for h := range n.Handlers() {
		if len(loopVarsRead(pkg, h.Func().Block, loops)) > 0 {
			return true
		}
	}
	return false
}

// passLoopVars hands each func the loop variables it reads as parameters.
// The funcs are hoisted to the owner, outside the loops, while a prop the
// instance was given -- `row(label = it)` -- was substituted into them as the
// loop variable it names, which is in scope only where the copy is.
func passLoopVars(pkg *ir.Package, body []ir.Stmt, funcs []*ir.Func, loops []*ir.For) {
	loopVars := map[*ir.LoopVar]bool{}
	for _, fs := range loops {
		for _, lv := range []*ir.LoopVar{fs.KeySym, fs.ValueSym} {
			if lv != nil {
				loopVars[lv] = true
			}
		}
	}
	if len(loopVars) == 0 {
		return
	}
	reads := map[*ir.Func][]*ir.LoopVar{}
	has := func(fn *ir.Func, lv *ir.LoopVar) bool { return slices.Contains(reads[fn], lv) }
	for changed := true; changed; {
		changed = false
		for _, fn := range funcs {
			if fn == nil {
				continue
			}
			_ = ir.Walk(fn.Block, func(nd ir.Node) error {
				var need []*ir.LoopVar
				switch x := nd.(type) {
				case *ir.Ident:
					if lv, ok := x.Sym.In(pkg).(*ir.LoopVar); ok && loopVars[lv] {
						need = []*ir.LoopVar{lv}
					}
					if f, ok := x.Sym.In(pkg).(*ir.Func); ok {
						need = reads[f]
					}
				case *ir.Call:
					need = reads[x.Func.In(pkg)]
				}
				for _, lv := range need {
					if !has(fn, lv) {
						reads[fn] = append(reads[fn], lv)
						changed = true
					}
				}
				return nil
			})
		}
	}
	params := map[*ir.Func]map[*ir.LoopVar]*ir.Param{}
	arity := map[*ir.Func]int{}
	for fn, lvs := range reads {
		arity[fn] = len(fn.Params)
		params[fn] = map[*ir.LoopVar]*ir.Param{}
		for _, lv := range lvs {
			p := &ir.Param{Name: lv.Name, Type: lv.Type}
			fn.Params = append(fn.Params, p)
			params[fn][lv] = p
		}
	}
	// Inside a func a loop variable is its parameter; in the body it is itself.
	route := func(stmts []ir.Stmt, own map[*ir.LoopVar]*ir.Param) {
		arg := func(lv *ir.LoopVar) ir.Expr {
			if p := own[lv]; p != nil {
				return paramIdent(p)
			}
			return &ir.Ident{Name: lv.Name, Type: lv.Type, Sym: ir.SymRef(lv)}
		}
		_ = ir.Rewrite(stmts, func(nd ir.Node) (ir.Node, error) {
			switch x := nd.(type) {
			case *ir.Ident:
				if lv, ok := x.Sym.In(pkg).(*ir.LoopVar); ok && own[lv] != nil {
					return paramIdent(own[lv]), nil
				}
				// A func taken as a value is bound to the loop variables
				// where it is taken, as a call passes them where it is made.
				if f, ok := x.Sym.In(pkg).(*ir.Func); ok && len(reads[f]) > 0 {
					return loopBoundValue(x, f, arity[f], reads[f], arg), ir.SkipDir
				}
			case *ir.Call:
				for _, lv := range reads[x.Func.In(pkg)] {
					x.Args = append(x.Args, ir.CallArg{Value: arg(lv)})
				}
			}
			return nd, nil
		})
	}
	for _, fn := range funcs {
		if fn != nil {
			route(fn.Block, params[fn])
		}
	}
	route(body, nil)
}

// loopBoundValue is a lambda standing for fn taken as a value: it takes fn's
// own arity parameters and passes them on, followed by the loop variables fn
// was given (passLoopVars).
func loopBoundValue(id *ir.Ident, fn *ir.Func, arity int, lvs []*ir.LoopVar, arg func(*ir.LoopVar) ir.Expr) ir.Expr {
	wrapper := &ir.Func{Return: fn.Return, Purity: fn.Purity, CanError: fn.CanError, IsAsync: fn.IsAsync}
	call := &ir.Call{Type: fn.Return, Func: ir.RefTo(fn)}
	for _, p := range fn.Params[:arity] {
		if p.Receiver {
			continue
		}
		np := &ir.Param{Name: p.Name, Type: p.Type}
		wrapper.Params = append(wrapper.Params, np)
		call.Args = append(call.Args, ir.CallArg{Value: paramIdent(np)})
	}
	for _, lv := range lvs {
		call.Args = append(call.Args, ir.CallArg{Value: arg(lv)})
	}
	if fn.Return == nil || fn.Return.Kind == ir.TypeVoid {
		wrapper.Block = []ir.Stmt{&ir.CallStmt{Call: call}}
	} else {
		wrapper.Block = []ir.Stmt{&ir.Return{Value: call}}
	}
	return &ir.Lambda{Type: id.Type, Func: wrapper}
}

// nodeMethods is the methods of each node body renders, which a call through
// the node's `#id` names until repointHandleCalls points it at the copy the
// splice of the node made. That copy is spliced under the same loops, so its
// cells are keyed by the same copy, and a call of it is handed the key as a
// call of a keyed func is; one whose copy keys nothing drops it there. Without
// the key, an openapi adapter's `refresh` under a `for` called its query's
// with an argument short on bubbletea. A wrapper passImplicitState put in a
// node's place renders the node, so its methods are the node's.
func nodeMethods(pkg *ir.Package, body []ir.Stmt) map[*ir.Func]*ir.Param {
	out := map[*ir.Func]*ir.Param{}
	_ = ir.Walk(body, func(nd ir.Node) error {
		n, ok := nd.(*ir.NodeInst)
		if !ok || n.Component.In(pkg) == nil {
			return nil
		}
		if inner := wrappedNode(pkg, n); inner != nil {
			n = inner
		}
		if n.Handle != nil && n.Component.In(pkg) != nil {
			for _, f := range n.Component.In(pkg).Funcs {
				out[f] = &ir.Param{Name: "__copy", Type: ir.TypString}
			}
		}
		return nil
	})
	return out
}

// cellFuncs is the funcs that read or write a cell, directly or through one
// another, each with the parameter its key arrives in. Seeded with through,
// the methods of nodes the body renders (nodeMethods), whose callers are keyed
// as a cell's are.
func cellFuncs(pkg *ir.Package, funcs []*ir.Func, cells map[*ir.Var]ir.Expr, through map[*ir.Func]*ir.Param) map[*ir.Func]*ir.Param {
	out := maps.Clone(through)
	for changed := true; changed; {
		changed = false
		for _, fn := range funcs {
			if fn == nil || out[fn] != nil {
				continue
			}
			touches := false
			_ = ir.Walk(fn.Block, func(nd ir.Node) error {
				switch x := nd.(type) {
				case *ir.Ident:
					if v, ok := x.Sym.In(pkg).(*ir.Var); ok && cells[v] != nil {
						touches = true
					}
				case *ir.Call:
					if out[x.Func.In(pkg)] != nil {
						touches = true
					}
				}
				return nil
			})
			if touches {
				out[fn] = &ir.Param{Name: "__copy", Type: ir.TypString}
				changed = true
			}
		}
	}
	return out
}

func paramIdent(p *ir.Param) ir.Expr {
	return &ir.Ident{Name: p.Name, Type: p.Type, Sym: ir.SymRef(p), Synthesized: true}
}

// CopyKey is the key of the copy the enclosing loops are on: each loop's index,
// outermost first. A loop that binds only its element is given an index, the
// way the focus lowering gives one a key, so a copy's position does not depend
// on its elements being distinct.
func CopyKey(loops []*ir.For) ir.Expr {
	indices := make([]ir.Expr, len(loops))
	for i, fs := range loops {
		idx := loopIndex(fs, i)
		indices[i] = &ir.Ident{Name: idx.Name, Type: idx.Type, Sym: ir.SymRef(idx), Synthesized: true}
	}
	return ir.CopyKey(indices)
}

// IdentitySep joins the parts of a CopyIdentity: a loop's identity is a
// string the program wrote, which may hold the "/" a CopyKey is joined by.
const IdentitySep = "\x1f"

// CopyIdentity is the key of the copy the enclosing loops are on as its state
// and its lifetimes know it: each loop's Identity, or its index where it has
// none, joined by IdentitySep. It is CopyKey where no loop has an identity. A
// test's path is CopyKey's, the copy's position, whatever the loops say.
func CopyIdentity(loops []*ir.For) ir.Expr {
	if !Keyed(loops) {
		return CopyKey(loops)
	}
	var key ir.Expr
	for i, fs := range loops {
		part := identityPart(fs, i)
		if key == nil {
			key = part
			continue
		}
		key = &ir.Binary{Type: ir.TypString, Op: ast.BinAdd, Left: &ir.Binary{Type: ir.TypString, Op: ast.BinAdd, Left: key, Right: stringLit(IdentitySep)}, Right: part}
	}
	return key
}

// Keyed reports whether any of loops tells its copies apart by an identity
// rather than by position.
func Keyed(loops []*ir.For) bool {
	return slices.ContainsFunc(loops, func(fs *ir.For) bool { return fs.Identity != nil })
}

// identityPart is one loop's part of a CopyIdentity: its identity, or its
// index as a string.
func identityPart(fs *ir.For, depth int) ir.Expr {
	if fs.Identity != nil {
		return deepCloneExpr(fs.Identity)
	}
	idx := loopIndex(fs, depth)
	return &ir.Conversion{Type: ir.TypString, Operand: &ir.Ident{Name: idx.Name, Type: idx.Type, Sym: ir.SymRef(idx), Synthesized: true}}
}

// loopIndex is the loop's index variable, rewriting a single-variable loop
// into the two-variable form -- index in Key, element in Value -- that every
// consumer downstream already reads Key off.
func loopIndex(fs *ir.For, depth int) *ir.LoopVar {
	if fs.Value == "" {
		// A list the checker wrapped as a sequence -- a counted one folded to
		// its elements -- is walked as the list, which hands out an index; a
		// pull sequence would be given a counter beside the loop, which a
		// view that unrolls the loop cannot read.
		if conv, ok := fs.Iter.(*ir.Conversion); ok && conv.Type != nil && conv.Type.Kind == ir.TypeIter {
			if t := conv.Operand.ExprType(); t != nil && t.Kind == ir.TypeList {
				fs.Iter = conv.Operand
			}
		}
		fs.Value, fs.ValueSym = fs.Key, fs.KeySym
		// A loop binding nothing is given an element of its own: a counted
		// loop counts on its element, and `_` is no counter.
		if fs.Value == "" || fs.Value == "_" {
			fs.Value = fmt.Sprintf("__copyElem%d", depth)
			fs.ValueSym = &ir.LoopVar{Name: fs.Value, Type: fs.ElemType}
		}
		fs.Key = fmt.Sprintf("__copy%d", depth)
		fs.KeySym = &ir.LoopVar{Name: fs.Key, Type: ir.TypInt}
		// passIterKind classified the single-variable loop; a head written
		// from the old kind binds the element to the index's name.
		fs.Counted = ir.CountedSeq(fs)
		fs.IterKind = ir.DeriveIterKind(fs)
	}
	if fs.Key == "_" {
		fs.Key, fs.KeySym = fmt.Sprintf("__copy%d", depth), nil
	}
	if fs.KeySym == nil {
		fs.KeySym = &ir.LoopVar{Name: fs.Key, Type: ir.TypInt}
	}
	return fs.KeySym
}

func stringLit(s string) *ir.Literal {
	return &ir.Literal{Type: ir.TypString, Value: s}
}

// rewriteCells routes every use of a cell in stmts through its map.
func rewriteCells(pkg *ir.Package, stmts []ir.Stmt, cells map[*ir.Var]ir.Expr, keyed map[*ir.Func]*ir.Param, temps *int, key func() ir.Expr) []ir.Stmt {
	var visit func(ir.Node) (ir.Node, error)
	rewrite := func(stmts []ir.Stmt) []ir.Stmt {
		_ = ir.Rewrite(stmts, visit)
		return stmts
	}
	visit = func(nd ir.Node) (ir.Node, error) {
		switch x := nd.(type) {
		case *ir.Ident:
			if v, ok := x.Sym.In(pkg).(*ir.Var); ok && cells[v] != nil {
				return cellGet(v, rewriteCellExpr(pkg, deepCloneExpr(cells[v]), cells, keyed, temps, key), key()), ir.SkipDir
			}
		case *ir.Call:
			if p := keyed[x.Func.In(pkg)]; p != nil {
				x.Args = append(x.Args, ir.CallArg{Value: key()})
			}
		case ir.Stmt:
			v := writtenCell(pkg, x, cells)
			if v == nil {
				return nd, nil
			}
			if set, ok := x.(*ir.Assign); ok && set.Op == ast.AssignSet {
				// A cell that starts at something else says so where it is
				// written: a platform reads what a copy shows off its write-back.
				zero, known := ir.ZeroKnown(cells[v])
				if _, whole := set.Target.(*ir.Ident); whole && zero && known {
					set.Target = &ir.Index{Type: v.Type.Elems[1], Operand: cellIdent(v), Idx: key()}
					set.Value = rewriteCellExpr(pkg, set.Value, cells, keyed, temps, key)
					return set, ir.SkipDir
				}
			}
			// The statement against a temporary holding the copy's value, then
			// stored back: the three reach the fold after lowering as an `if
			// true`, which it splices into the list the write was in -- so each
			// temporary needs a name of its own there.
			*temps++
			tmp := &ir.Var{Name: fmt.Sprintf("__cell%d_%s", *temps, v.Name), Type: v.Type.Elems[1], Synthesized: true}
			retargetCell(pkg, x, v, tmp)
			inner := rewrite([]ir.Stmt{x})
			block := []ir.Stmt{
				&ir.LocalVar{Name: tmp.Name, Type: tmp.Type, Init: cellGet(v, rewriteCellExpr(pkg, deepCloneExpr(cells[v]), cells, keyed, temps, key), key()), Sym: tmp},
			}
			block = append(block, inner...)
			block = append(block, &ir.Assign{
				Target: &ir.Index{Type: tmp.Type, Operand: cellIdent(v), Idx: key()},
				Op:     ast.AssignSet,
				Value:  &ir.Ident{Name: tmp.Name, Type: tmp.Type, Sym: ir.SymRef(tmp), Synthesized: true},
			})
			return &ir.If{Cond: &ir.Literal{Type: ir.TypBool, Value: "true"}, Body: block}, ir.SkipDir
		}
		return nd, nil
	}
	return rewrite(stmts)
}

// rewriteCellExpr is rewriteCells for a lone expression: an initializer, which
// may read another of the component's vars and is read where its copy is.
func rewriteCellExpr(pkg *ir.Package, e ir.Expr, cells map[*ir.Var]ir.Expr, keyed map[*ir.Func]*ir.Param, temps *int, key func() ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	holder := []ir.Stmt{&ir.Return{Value: e}}
	holder = rewriteCells(pkg, holder, cells, keyed, temps, key)
	return holder[0].(*ir.Return).Value
}

func cellIdent(v *ir.Var) *ir.Ident {
	return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v)}
}

func cellGet(v *ir.Var, init, key ir.Expr) ir.Expr {
	elem := v.Type.Elems[1]
	return &ir.Call{
		Type: elem,
		Func: ir.RefTo(ir.IntrinsicMethod("get", "map.get", v.Type, elem)),
		Args: []ir.CallArg{{Value: cellIdent(v)}, {Value: key}, {Value: init}},
	}
}

// writtenCell is the cell a statement writes, if it writes one: the root of an
// assignment's or a toggle's target, or the receiver of a method that mutates
// it.
func writtenCell(pkg *ir.Package, s ir.Stmt, cells map[*ir.Var]ir.Expr) *ir.Var {
	var target ir.Expr
	switch n := s.(type) {
	case *ir.Assign:
		target = n.Target
	case *ir.Toggle:
		target = n.Target
	case *ir.CallStmt:
		if n.Call != nil && len(n.Call.Args) > 0 && mutatesReceiver(n.Call.Func.In(pkg)) {
			target = n.Call.Args[0].Value
		}
	}
	if v, ok := exprRoot(pkg, target).(*ir.Var); ok && cells[v] != nil {
		return v
	}
	return nil
}

func mutatesReceiver(fn *ir.Func) bool {
	if fn == nil {
		return false
	}
	if fn.Intrinsic != "" {
		def, ok := ir.IntrinsicByName(fn.Intrinsic)
		return ok && def.MutatesReceiver
	}
	return fn.IsMethod() && fn.Purity == ir.PurityMutates
}

// exprRoot is the symbol an lvalue is rooted at: `x`, `x.f` and `x[i]` all
// write x.
func exprRoot(pkg *ir.Package, e ir.Expr) ir.Symbol {
	for {
		switch x := e.(type) {
		case *ir.Ident:
			return x.Sym.In(pkg)
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			e = x.Operand
		case *ir.Conversion:
			// A narrowed option is the place it narrows.
			e = x.Operand
		default:
			return nil
		}
	}
}

// retargetCell points the root of the write s makes at tmp instead of v.
func retargetCell(pkg *ir.Package, s ir.Stmt, v *ir.Var, tmp *ir.Var) {
	var slot *ir.Expr
	switch n := s.(type) {
	case *ir.Assign:
		slot = &n.Target
	case *ir.Toggle:
		slot = &n.Target
	case *ir.CallStmt:
		slot = &n.Call.Args[0].Value
	}
	for slot != nil {
		switch x := (*slot).(type) {
		case *ir.Ident:
			if x.Sym.In(pkg) == v {
				*slot = &ir.Ident{Name: tmp.Name, Type: tmp.Type, Sym: ir.SymRef(tmp), Synthesized: true}
			}
			return
		case *ir.Select:
			slot = &x.Operand
		case *ir.Index:
			slot = &x.Operand
		default:
			return
		}
	}
}

// holdsLifetime reports whether stmts place a timer or an effect: something a
// render function, which is what a component built at run time is without
// InstanceState, has nowhere to keep.
func holdsLifetime(pkg *ir.Package, stmts []ir.Stmt) bool {
	return places(stmts, func(n *ir.NodeInst) bool { return ir.IsTimerPrimitive(n.Component.In(pkg)) || isEffectNode(pkg, n) })
}

// splicesLibraryState reports whether stmts instantiate a library component
// with state of its own -- a var, a lifetime, an owned derived value -- which
// a splice of stmts splices with them: gtk4's `remote` in the wrapper
// passImplicitState writes for it under a `for`, whose picture every copy
// would otherwise share.
func splicesLibraryState(pkg *ir.Package, stmts []ir.Stmt) bool {
	seen := map[*ir.Component]bool{}
	var holds func(stmts []ir.Stmt) bool
	holds = func(stmts []ir.Stmt) bool {
		return places(stmts, func(n *ir.NodeInst) bool {
			c := n.Component.In(pkg)
			if c == nil || c.PkgPath() == "" || seen[c] {
				return false
			}
			seen[c] = true
			return len(c.Vars) > 0 || derivesOwned(c) || holdsLifetime(pkg, c.Stmts) || holds(c.Stmts)
		})
	}
	return holds(stmts)
}

// placesTimer reports whether stmts place a timer primitive.
func placesTimer(pkg *ir.Package, stmts []ir.Stmt) bool {
	return places(stmts, func(n *ir.NodeInst) bool { return ir.IsTimerPrimitive(n.Component.In(pkg)) })
}

func places(stmts []ir.Stmt, match func(*ir.NodeInst) bool) bool {
	found := false
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		n, ok := s.(*ir.NodeInst)
		switch {
		case !ok:
		case match(n):
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}
