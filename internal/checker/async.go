package checker

import "duckfam.us/sngl/ir"

// analyzeAsyncWithPointsTo extends color propagation to cover funcvar call
// sites: if a slot pointed to by a Callee contains any async candidate, the
// enclosing function is colored async. Runs after analyzePointsTo populates
// pkg.PointsTo. The pass is a fixed-point loop so that chains of callers are
// handled correctly.
func (c *checker) analyzeAsyncWithPointsTo() {
	pkg := c.pkg
	if pkg == nil || pkg.PointsTo == nil {
		return
	}
	// Lambdas too, for the reason analyzeAsync lists them: coloring stops at
	// a closure -- constructing one is not calling it -- so the arrow holding
	// the awaiting call is the only thing left to color, and nothing colors
	// what it was not given.
	funcs := allFuncsAndLambdas(pkg)
	for {
		changed := false
		for _, fn := range funcs {
			if fn.IsAsync {
				continue
			}
			if ir.BlockHasFuncvarAsyncCall(fn.Block, pkg.PointsTo) {
				fn.IsAsync = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
}

// analyzeAsync propagates IsAsync over the call graph by fixed-point.
//
// Sources: native-imported funcs whose declared signature returned a
// Promise<T> (the importer set IsAsync at decl time).
//
// Propagation: any SNGL function whose body transitively calls an
// IsAsync function becomes IsAsync itself. Mirrors the CanError pass,
// but without handler-scoping — async is purely a transitive property.
// Lambdas are visited too, but only in their own right: allFuncsAndLambdas
// lists each one's Func, so it gets IsAsync and codegen emits the `async`
// keyword on the lambda expression itself. The function that *holds* the
// lambda does not -- constructing a closure is not calling it, which is why
// ExprHasAsyncCall stops at a Lambda rather than reading through to its body.
func (c *checker) analyzeAsync() {
	pkg := c.pkg
	if pkg == nil {
		return
	}
	funcs := allFuncsAndLambdas(pkg)
	for {
		changed := false
		for _, fn := range funcs {
			if fn.IsAsync {
				continue
			}
			if ir.BlockHasAsyncCall(fn.Block) {
				fn.IsAsync = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
}

// allFuncsAndLambdas extends allFuncs with the *ir.Func backing every
// *ir.Lambda in the package, one written in a handler or a prop included.
func allFuncsAndLambdas(pkg *ir.Package) []*ir.Func {
	funcs := allFuncs(pkg)
	seen := make(map[*ir.Func]bool, len(funcs))
	for _, fn := range funcs {
		seen[fn] = true
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && l.Func != nil && !seen[l.Func] {
			seen[l.Func] = true
			funcs = append(funcs, l.Func)
		}
		return nil
	})
	return funcs
}
