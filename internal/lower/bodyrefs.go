package lower

import "duckfam.us/sngl/ir"

// bodyRefs is what each function's body names and calls, a lambda's in it
// included, each once: the edges a pass follows to learn what a call reads
// through everything the callee calls in turn. A view asks that of every
// call in it, and each question walked every body on the way.
//
// It is one pass's, and says what a body held when it was first asked about.
// The passes keeping one add statements to bodies while they do -- a settle,
// an updater's call -- and none that reads state the body did not.
type bodyRefs struct {
	pkg  *ir.Package
	refs map[*ir.Func]funcRefs
}

type funcRefs struct {
	syms  []ir.Symbol
	calls []*ir.Func
}

func (b *bodyRefs) of(fn *ir.Func) funcRefs {
	r, ok := b.refs[fn]
	if !ok {
		r = refsIn(b.pkg, fn)
		if b.refs == nil {
			b.refs = map[*ir.Func]funcRefs{}
		}
		b.refs[fn] = r
	}
	return r
}

func refsIn(pkg *ir.Package, fn *ir.Func) funcRefs {
	var r funcRefs
	syms, calls := map[ir.Symbol]bool{}, map[*ir.Func]bool{}
	_ = ir.WalkExprs(fn.Block, func(e ir.Expr) error {
		switch x := e.(type) {
		case *ir.Ident:
			if s := x.Sym.In(pkg); s != nil && !syms[s] {
				syms[s] = true
				r.syms = append(r.syms, s)
			}
		case *ir.Call:
			if f := x.Func.In(pkg); f != nil && !calls[f] {
				calls[f] = true
				r.calls = append(r.calls, f)
			}
		}
		return nil
	})
	return r
}
