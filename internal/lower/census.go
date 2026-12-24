package lower

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/ir"
)

// construct is a set of the things a pass may have nothing to do without.
type construct uint32

const (
	// holdsMatch is a match, as a statement or an expression.
	holdsMatch construct = 1 << iota
	// holdsHeld is a local bindEventParams made to hold an argument, and
	// holdsWrote one holding a write (heldWrite). No program writes either.
	holdsHeld
	holdsWrote
	// holdsRedraw is a canvas redraw.
	holdsRedraw
	// holdsWait is a function that waits, a function value of a type that
	// may, or a call of an async intrinsic other than start, which waits for
	// nothing by itself: holdsStart.
	holdsWait
	holdsStart
	// holdsScheduler is a call of a program's scheduler (ownCallbacks).
	holdsScheduler
	// holdsIndexed is a loop with two variables over a pull sequence, and
	// holdsForElse one with an else.
	holdsIndexed
	holdsForElse
	// holdsCaught is a call whose raise a handler of the program's answers,
	// and holdsRenderCall one made where a view renders.
	holdsCaught
	holdsRenderCall
)

// census is which constructs a package holds, counted in one walk for every
// pass that seeks one, and only while it is known to be true.
//
// A pass changes the IR in place and tells nobody, so the default is that a
// pass which ran leaves no census behind it and the next to ask counts again.
// One that says pass.keeps leaves it standing but for the constructs it says
// it adds, and TestCensusHoldsAcrossPasses counts again after each of those.
type census struct {
	held  construct
	known bool
}

// has reports whether pkg holds any of the constructs want names.
func (c *census) has(pkg *ir.Package, want construct) bool {
	if !c.known {
		c.held, c.known = countConstructs(pkg), true
	}
	return c.held&want != 0
}

// after notes that p ran over pkg.
func (c *census) after(pkg *ir.Package, p pass) error {
	if !p.keeps {
		c.known = false
		return nil
	}
	c.held |= p.adds
	if CheckCensus && c.known {
		if extra := countConstructs(pkg) &^ c.held; extra != 0 {
			return fmt.Errorf("lower: pass %s says it adds nothing beyond %b, and added construct %b: say so in its adds, or drop its keeps", p.name, p.adds, extra)
		}
	}
	return nil
}

// CheckCensus counts again after each pass that says it keeps the census, and
// fails the build where the pass added what it did not say. For a test.
var CheckCensus bool

// countConstructs walks what the passes walk: the package, and the function
// of each closure in it, which a walk does not follow.
func countConstructs(pkg *ir.Package) construct {
	var held construct
	if pkg == nil {
		return 0
	}
	if pkg.PointsTo != nil {
		for _, color := range pkg.PointsTo.SlotColor {
			if color == ir.ColorAsync {
				held |= holdsWait
			}
		}
	}
	fn := func(f *ir.Func) {
		if f == nil {
			return
		}
		if f.IsAsync {
			held |= holdsWait
		}
		switch {
		case f.Intrinsic == AsyncStartIntrinsic:
			held |= holdsStart
		case strings.HasPrefix(f.Intrinsic, "async."):
			held |= holdsWait
		}
	}
	waits := func(t *ir.Type) {
		if ir.WaitedFor(t) {
			held |= holdsWait
		}
	}
	seen := map[*ir.Func]bool{}
	var roots []*ir.Func
	visit := func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Match, *ir.MatchExpr:
			held |= holdsMatch
		case *ir.CanvasRedrawStmt:
			held |= holdsRedraw
		case *ir.For:
			if x.Value != "" && x.Iter != nil {
				if t := x.Iter.ExprType(); t != nil && t.Kind == ir.TypeIter {
					held |= holdsIndexed
				}
			}
			if len(x.Else) > 0 {
				held |= holdsForElse
			}
		case *ir.LocalVar:
			if x.Sym != nil && x.Sym.Synthesized {
				if strings.HasPrefix(x.Name, heldPrefix) {
					held |= holdsHeld
				}
				if heldWrite(x) {
					held |= holdsWrote
				}
			}
		case *ir.Call:
			f := x.Func.In(pkg)
			fn(f)
			if ir.CallsAsyncValue(x) {
				held |= holdsWait
			}
			if ownScheduler(f) {
				held |= holdsScheduler
			}
			switch x.ErrorMode {
			case ir.ErrorPerCall, ir.ErrorInvokeAndTerminate:
				held |= holdsCaught
			case ir.ErrorRender:
				held |= holdsRenderCall
			}
		case *ir.Ident:
			waits(x.Type)
			if f, ok := x.Sym.In(pkg).(*ir.Func); ok {
				fn(f)
			}
		case *ir.Lambda:
			waits(x.Type)
			fn(x.Func)
		case *ir.NodeInst:
			for h := range x.Handlers() {
				fn(h.Func())
			}
		case *ir.Closure:
			waits(x.Type)
			if f := x.Func.In(pkg); f != nil && !seen[f] {
				seen[f] = true
				fn(f)
				roots = append(roots, f)
			}
		}
		return nil
	}
	for _, o := range ir.Owners(pkg) {
		for _, f := range o.Funcs {
			fn(f)
		}
	}
	for _, f := range pkg.Funcs {
		fn(f)
	}
	_ = ir.Walk(pkg, visit)
	for len(roots) > 0 {
		f := roots[0]
		roots = roots[1:]
		_ = ir.Walk(f, visit)
	}
	return held
}
