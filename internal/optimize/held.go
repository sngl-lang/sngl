package optimize

import (
	"maps"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// settleUnheld answers null for each read of a value C holds
// (sngl:language/c's `held`) whose type nothing the program reaches ever hands
// C, and settles the tests that decides. A C function taking the type is the
// only way one is held, so without one there is none to read back.
//
// What reaches such a function is asked with every type taken as unheld and
// each branch that settles left unwalked, and again with the types that walk
// found held until it finds no more: the function filling in a tab's page is
// itself behind a test for tabs, and would keep itself alive.
func settleUnheld(pkg *ir.Package, documents bool) (settled []*ir.Func) {
	h := &heldTypes{pkg: pkg, held: map[*ast.StructDef]bool{}, stored: newStored()}
	h.outside = h.facts(nil)
	var used map[ir.Symbol]bool
	for {
		h.bodies = map[*ir.Func]*bodyFacts{}
		h.reads, h.stored.grew = false, false
		used, _ = collectUsedSymbols(pkg, documents, h)
		if !h.reads {
			return nil
		}
		known := len(h.held)
		for sym := range used {
			if fn, ok := sym.(*ir.Func); ok {
				h.hold(fn)
			}
		}
		h.noteLoose(used)
		if len(h.held) == known && !h.stored.grew {
			break
		}
	}
	for _, fn := range pkg.Funcs {
		if used[fn] && !fn.Frozen && h.settle(fn) {
			settled = append(settled, fn)
		}
	}
	return settled
}

// heldTypes is which of the types C could hold a value of it may hold.
type heldTypes struct {
	pkg    *ir.Package
	held   map[*ast.StructDef]bool
	bodies map[*ir.Func]*bodyFacts
	// reads is whether the last walk met a read of a held value or of a field
	// of a platform's own struct at all.
	reads  bool
	stored *stored
	// outside reads what stands in no function, where no local is known.
	outside *bodyFacts
}

// noteLoose records what the package stores outside its functions.
func (h *heldTypes) noteLoose(used map[ir.Symbol]bool) {
	b := h.outside
	note := func(root any) {
		_ = ir.Walk(root, func(n ir.Node) error {
			if _, call := n.(*ir.Call); !call {
				h.note(b, n)
			}
			return nil
		})
	}
	note(h.pkg.Body)
	for sym := range used {
		switch s := sym.(type) {
		case *ir.Var:
			note(s.Init)
		case *ir.StructDef:
			for _, f := range s.Fields {
				note(f.Default)
			}
		case *ir.Context:
			note(s.Default)
		case *ir.Func:
			for _, p := range s.Params {
				note(p.Default)
			}
		case *ir.Component:
			for p := range s.ValueProps() {
				note(p.Default)
			}
			for _, v := range s.Vars {
				note(v.Init)
			}
			note(s.Stmts)
		}
	}
}

// structOf is the declaration t names, which every copy of a struct shares.
func (h *heldTypes) structOf(t *ir.Type) *ast.StructDef {
	if t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		t = t.Elems[0]
	}
	if t == nil {
		return nil
	}
	sd, ok := t.Decl.In(h.pkg).(*ir.StructDef)
	if !ok || sd == nil {
		return nil
	}
	return sd.AST
}

func (h *heldTypes) hold(fn *ir.Func) {
	for _, p := range fn.Params {
		if p.CAlias.IsCHeld() {
			if sd := h.structOf(p.Type); sd != nil {
				h.held[sd] = true
			}
		}
	}
}

// unheld reports whether fn reads back a value nothing hands C.
func (h *heldTypes) unheld(fn *ir.Func) bool {
	if fn == nil || !fn.ReturnCAlias.IsCHeld() || fn.Return == nil || fn.Return.Kind != ir.TypeOption {
		return false
	}
	h.reads = true
	sd := h.structOf(fn.Return)
	return sd != nil && !h.held[sd]
}

// bodyFacts is what a function's live statements come to, read in the order
// they run.
type bodyFacts struct {
	h  *heldTypes
	fn *ir.Func
	// own is the function's own locals, which nothing it calls can write.
	own map[ir.Symbol]bool
	// locals is what each local is known to hold where the walk stands, and
	// unsteady the ones something other than the statements before it writes.
	locals   map[ir.Symbol]fact
	unsteady map[ir.Symbol]int
	visit    func(ir.Node) error
	// settled is what each expression came to that a literal can stand for.
	settled map[ir.Expr]fact
	// result is what every return answers, and returned whether one was met.
	result   fact
	returned bool
	// quiet is whether running the body does nothing but answer.
	quiet bool
	done  bool
}

func (h *heldTypes) facts(fn *ir.Func) *bodyFacts {
	return &bodyFacts{h: h, fn: fn, own: map[ir.Symbol]bool{}, locals: map[ir.Symbol]fact{}, quiet: true}
}

func (h *heldTypes) body(fn *ir.Func) *bodyFacts {
	if b := h.bodies[fn]; b != nil {
		return b
	}
	b := h.facts(fn)
	h.bodies[fn] = b
	b.read()
	return b
}

// live hands visit each node of fn's statements that can run.
func (h *heldTypes) live(fn *ir.Func, visit func(ir.Node) error) {
	b := h.facts(fn)
	b.visit = visit
	b.read()
}

func (b *bodyFacts) read() {
	for _, p := range b.fn.Params {
		b.set(p, b.h.param(b.fn, p))
		if p.Type != nil && p.Type.Kind != ir.TypeRef && zeroFact(p.Type) != factNone && !p.Ambient {
			b.own[p] = true
		}
	}
	_ = ir.Walk(b.fn.Block, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Lambda:
			b.unsettle(b.writes(x.Func.Block), 1)
		case *ir.Unary:
			if x.Op == ast.UnaryAddr {
				b.unsettle(b.names(x.Operand), 1)
			}
		case *ir.Call:
			if x.ReceiverArg && len(x.Args) > 0 {
				b.unsettle(b.names(x.Args[0].Value), 1)
			}
		}
		return nil
	})
	if !b.stmts(b.fn.Block) {
		b.result = factNone
	}
	b.done = true
}

func (b *bodyFacts) unsettle(syms []ir.Symbol, by int) {
	if len(syms) > 0 && b.unsteady == nil {
		b.unsteady = map[ir.Symbol]int{}
	}
	for _, sym := range syms {
		b.unsteady[sym] += by
	}
}

func (b *bodyFacts) names(e ir.Expr) []ir.Symbol {
	var out []ir.Symbol
	_ = ir.WalkExprs(e, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok {
			out = append(out, id.Sym.In(b.h.pkg))
		}
		return nil
	})
	return out
}

// writes is every name a statement under root assigns.
func (b *bodyFacts) writes(root any) []ir.Symbol {
	var out []ir.Symbol
	_ = ir.Walk(root, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Assign:
			out = append(out, b.names(x.Target)...)
		case *ir.Toggle:
			out = append(out, b.names(x.Target)...)
		}
		return nil
	})
	return out
}

// stmts reads a block, and reports whether control never passes its end.
func (b *bodyFacts) stmts(stmts []ir.Stmt) (ends bool) {
	for _, s := range stmts {
		if b.stmt(s) {
			return true
		}
	}
	return false
}

func (b *bodyFacts) stmt(s ir.Stmt) (ends bool) {
	switch n := s.(type) {
	case *ir.If:
		if n.Guarded() {
			break
		}
		cond := b.known(n.Cond)
		b.walk(n.Cond)
		switch cond {
		case factTrue:
			return b.stmts(n.Body)
		case factFalse:
			return b.stmts(n.Else)
		}
		before := maps.Clone(b.locals)
		body := b.stmts(n.Body)
		after := b.locals
		b.locals = before
		other := b.stmts(n.Else)
		switch {
		case other:
			b.locals = after
		case !body:
			for sym, f := range b.locals {
				b.set(sym, f.or(after[sym]))
			}
		}
		return body && other
	case *ir.Return:
		b.walk(n)
		return true
	case *ir.LocalVar:
		b.walk(n)
		if n.Sym != nil {
			b.own[n.Sym] = true
			b.set(n.Sym, b.known(n.Init))
		}
		return false
	case *ir.Assign:
		b.walk(n)
		id, whole := n.Target.(*ir.Ident)
		if whole && n.Op == ast.AssignSet {
			sym := id.Sym.In(b.h.pkg)
			if b.own[sym] {
				b.set(sym, b.known(n.Value))
			} else {
				b.quiet = false
				delete(b.locals, sym)
			}
			return false
		}
	}
	b.quiet = false
	writes := b.writes(s)
	b.unsettle(writes, 1)
	b.walk(s)
	b.unsettle(writes, -1)
	for _, sym := range writes {
		delete(b.locals, sym)
	}
	return false
}

func (b *bodyFacts) set(sym ir.Symbol, f fact) {
	delete(b.locals, sym)
	if f != factNone {
		b.locals[sym] = f
	}
}

// walk reads what a statement or an expression runs, the operands and the
// branches a known test never comes to left out.
func (b *bodyFacts) walk(root any) {
	if root == nil {
		return
	}
	_ = ir.Walk(root, func(n ir.Node) error {
		if e, ok := n.(ir.Expr); ok && b.settled != nil {
			b.settle(e)
		}
		b.h.note(b, n)
		if b.visit != nil {
			if err := b.visit(n); err != nil {
				return err
			}
		}
		only := func(e ir.Expr) error {
			b.walk(e)
			return ir.SkipDir
		}
		switch x := n.(type) {
		case *ir.Assign:
			b.keep(x.Target)
		case *ir.Toggle:
			b.keep(x.Target)
		case *ir.If:
			if !x.Guarded() {
				b.stmt(x)
				return ir.SkipDir
			}
		case *ir.LocalVar:
			if n != root {
				b.stmt(x)
				return ir.SkipDir
			}
		case *ir.Return:
			// A call of itself answers what the other returns do.
			if c, ok := x.Value.(*ir.Call); ok && c.Func.In(b.h.pkg) == b.fn && c.ErrorMode == ir.ErrorNone {
				return nil
			}
			f := b.known(x.Value)
			if b.returned {
				f = f.or(b.result)
			}
			b.result, b.returned = f, true
		case *ir.Lambda:
			// Its body runs later, when a local the function writes may
			// hold something else, and answers for itself.
			outer := *b
			b.fn = x.Func
			b.locals = map[ir.Symbol]fact{}
			b.walk(x.Func.Block)
			b.fn, b.locals, b.result, b.returned, b.quiet = outer.fn, outer.locals, outer.result, outer.returned, outer.quiet
			return ir.SkipDir
		case *ir.Binary:
			left := b.known(x.Left)
			if x.Op == ast.BinAnd && left == factFalse || x.Op == ast.BinOr && left == factTrue {
				return only(x.Left)
			}
		case *ir.Ternary:
			switch b.known(x.Cond) {
			case factTrue:
				b.walk(x.Cond)
				return only(x.Then)
			case factFalse:
				b.walk(x.Cond)
				return only(x.Else)
			}
		case *ir.Call:
			if !b.h.quietCall(x) {
				b.quiet = false
			}
		}
		return nil
	})
}

// quietCall reports whether a call does nothing but answer.
func (h *heldTypes) quietCall(c *ir.Call) bool {
	fn := c.Func.In(h.pkg)
	if fn == nil || c.ErrorMode != ir.ErrorNone {
		return false
	}
	// A function calling a native is pure to the checker, which asks what it
	// does to the program's state and not to the host's.
	if fn.Purity == ir.PurityPure || fn.Purity == ir.PurityReadonly && !h.written(fn) || fn.ReturnCAlias.IsCHeld() {
		return true
	}
	if !h.written(fn) {
		return false
	}
	b := h.body(fn)
	return b.done && b.quiet
}

func (h *heldTypes) written(fn *ir.Func) bool {
	return fn.Intrinsic == "" && fn.Foreign.Path == "" && len(fn.Block) > 0 && hasWrittenBody(fn)
}

func (b *bodyFacts) known(e ir.Expr) fact {
	if e == nil {
		return factNone
	}
	if ir.IsNullLiteral(e) {
		return factNull
	}
	switch x := e.(type) {
	case *ir.Literal:
		return literalFact(x)
	case *ir.Ident:
		sym := x.Sym.In(b.h.pkg)
		if c, ok := sym.(*ir.Var); ok && c.IsConst && !c.Option {
			return b.known(c.Init)
		}
		if b.unsteady[sym] == 0 {
			return b.locals[sym]
		}
	case *ir.Conversion:
		if x.Type != nil && x.Type.Kind == ir.TypeOption && !lower.PutsValueInOption(x) {
			return b.known(x.Operand)
		}
		return b.known(x.Operand).converted(x.Type)
	case *ir.Unary:
		switch x.Op {
		case ast.UnaryNot:
			return b.known(x.Operand).not()
		case ast.UnaryNeg:
			return b.known(x.Operand).negated()
		}
	case *ir.Select:
		if x.Ref == ir.RefNone && x.Operand != nil {
			return b.h.field(x.Operand.ExprType(), x.Field)
		}
	case *ir.Ternary:
		switch b.known(x.Cond) {
		case factTrue:
			return b.known(x.Then)
		case factFalse:
			return b.known(x.Else)
		}
		return b.known(x.Then).or(b.known(x.Else))
	case *ir.Binary:
		left := b.known(x.Left)
		switch {
		case x.Op == ast.BinAnd && left == factFalse, x.Op == ast.BinOr && left == factTrue:
			return left
		}
		right := b.known(x.Right)
		switch x.Op {
		case ast.BinAnd:
			if right == factFalse || left == factTrue {
				return right
			}
		case ast.BinOr:
			if right == factTrue || left == factFalse {
				return right
			}
		case ast.BinAdd, ast.BinSub, ast.BinMul:
			return left.computed(x.Op, right)
		default:
			return left.compared(x.Op, right)
		}
	case *ir.Call:
		fn := x.Func.In(b.h.pkg)
		if b.h.unheld(fn) {
			return factNull
		}
		if fn != nil && x.ErrorMode == ir.ErrorNone && b.h.written(fn) {
			b.h.called(b, x)
			if body := b.h.body(fn); body.done {
				return body.result
			}
		}
	}
	return factNone
}

// settle writes what is known of fn's values where they stand, which the fold
// that follows takes the branches out by.
func (h *heldTypes) settle(fn *ir.Func) (wrote bool) {
	b := h.facts(fn)
	b.settled = map[ir.Expr]fact{}
	b.read()
	_ = ir.Rewrite(fn, func(n ir.Node) (ir.Node, error) {
		e, ok := n.(ir.Expr)
		if !ok {
			return n, nil
		}
		switch f := b.settled[e]; f {
		case factNone:
			return n, nil
		case factNull:
			wrote = true
			null := &ir.Literal{Type: ir.TypNull, Value: "null"}
			return &ir.Conversion{Type: e.ExprType(), Operand: null}, ir.SkipDir
		default:
			wrote = true
			return &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(f == factTrue)}, nil
		}
	})
	return wrote
}

// settle records what e comes to where a literal can stand for it: where
// evaluating it does nothing else, and each time the walk meets it alike.
func (b *bodyFacts) settle(e ir.Expr) {
	if _, lit := e.(*ir.Literal); lit || ir.IsNullLiteral(e) {
		return
	}
	f := b.known(e)
	if f != factNull && f != factTrue && f != factFalse {
		f = factNone
	}
	if _, call := e.(*ir.Call); f == factNull && !call || !b.droppable(e) {
		f = factNone
	}
	if was, met := b.settled[e]; met && was != f {
		f = factNone
	}
	b.settled[e] = f
}

// keep leaves the name a statement writes as it stands: it is no read of what
// the name holds.
func (b *bodyFacts) keep(target ir.Expr) {
	if b.settled != nil {
		b.settled[target] = factNone
	}
}

func (b *bodyFacts) droppable(e ir.Expr) bool {
	ok := true
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		if c, isCall := x.(*ir.Call); isCall && !b.h.quietCall(c) {
			ok = false
			return ir.SkipAll
		}
		return nil
	})
	return ok
}
