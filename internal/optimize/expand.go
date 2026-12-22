package optimize

import (
	"slices"

	"duckfam.us/sngl/ir"
)

// maxStaticUnroll bounds an unroll on a target that has no alternative to
// one. A static artifact holds the iterations themselves -- a node per
// element, written into the output -- so a loop with a large constant count
// is a page nobody wanted: `for seq.count(200000)` produced 3.4 MB of markup
// and 200000 spans, where a target that runs the loop writes a `for` and a
// kilobyte.
//
// It is a diagnostic rather than a silent truncation, and rather than a
// runtime loop, because there is nowhere to run one: the author's options are
// a smaller count or a target that runs it, and only they can pick.
// The bound is per loop, so nested loops multiply and each is reported where
// it stands.
const maxStaticUnroll = 10000

// expandForStmt tries to expand a for-loop over a const iterable.
// Returns nil if the iterable can't be evaluated. A successful expansion to
// zero items returns the loop's else body — which is what a loop that ran no
// iterations leaves behind, and is empty for the loops that have no else, so
// it is still distinct from "couldn't evaluate" and the caller still drops
// the for-loop rather than leaving it for codegen to choke on.
func expandForStmt(fs *ir.For, ctx *evalCtx) []ir.Stmt {
	items, ok := loopItems(fs, ctx)
	if !ok {
		return nil
	}

	// Nothing to iterate is the else case, and unrolling is the only thing
	// that will ever run it here: the loop is about to be replaced by its
	// expansion, and passForElse and passViewForElse -- which state the else
	// for a target that keeps the loop -- have already run. Dropping the whole
	// statement lost the else outright, so a const-empty loop rendered neither
	// its body nor its empty case.
	if len(items) == 0 {
		// Non-nil even when there is no else, since nil is how this function
		// says it could not evaluate the iterable. Returning the folded else
		// alone left an else-less empty loop looking unevaluable, so it stayed
		// in the tree and rendered its body once with its variable bound to
		// nothing -- an empty row per list that happened to be empty.
		if expanded := foldStmts(ctx.ownCopy(fs.Else), ctx); expanded != nil {
			return expanded
		}
		return []ir.Stmt{}
	}

	keyVar, valueVar := loopVars(ctx.pkg, fs)
	result := make([]ir.Stmt, 0, len(items))
	for i, item := range items {
		childCtx := bindLoopVars(fs, ctx, keyVar, valueVar, i, item)
		// foldStmts so nested const-iterable fors and const-cond ifs unroll
		// and inline too.
		result = append(result, foldStmts(childCtx.ownCopy(fs.Body), childCtx)...)
		ctx.fileAssets = childCtx.fileAssets
		if ctx.err == nil {
			ctx.err = childCtx.err
		}
	}
	return result
}

// loopVars is the symbols a loop binds. The checker records them on the loop;
// a loop built without them is searched for, which misses a variable read only
// in a handler.
func loopVars(pkg *ir.Package, fs *ir.For) (key, value *ir.LoopVar) {
	key, value = fs.KeySym, fs.ValueSym
	if key == nil {
		key = findLoopVar(pkg, fs, fs.Key)
	}
	if value == nil {
		value = findLoopVar(pkg, fs, fs.Value)
	}
	return key, value
}

// findLoopVar searches the for-loop's body for a LoopVar with the given name.
// The checker creates LoopVar symbols and references them from Ident nodes
// inside the for body.
func findLoopVar(pkg *ir.Package, fs *ir.For, name string) *ir.LoopVar {
	if name == "" {
		return nil
	}
	var found *ir.LoopVar
	_ = ir.WalkExprs(fs.Body, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok {
			if lv, ok := id.Sym.In(pkg).(*ir.LoopVar); ok && lv.Name == name {
				found = lv
			}
		}
		return nil
	})
	return found
}

// keepsLoop reports whether a loop has to stay one: a handler's or a func's,
// whose body declares a local, which each copy would declare again in the
// scope around the loop, or leaves the loop early.
func keepsLoop(fs *ir.For) bool {
	return !drawsNodes(fs.Body) && hasStmt(fs.Body, func(s ir.Stmt) bool {
		switch s.(type) {
		case *ir.LocalVar, *ir.Break, *ir.Continue:
			return true
		}
		return false
	})
}

// spliced is branch, the arm a constant condition took, ready to stand in the
// block it was nested in, after out and among block. An arm declaring a name
// that block declares too keeps a scope of its own.
func spliced(out, block, branch []ir.Stmt) []ir.Stmt {
	clash := false
	for _, s := range branch {
		lv, ok := s.(*ir.LocalVar)
		if !ok {
			continue
		}
		declares := func(o ir.Stmt) bool {
			other, ok := o.(*ir.LocalVar)
			return ok && other != lv && other.Name == lv.Name
		}
		clash = clash || slices.ContainsFunc(out, declares) || slices.ContainsFunc(block, declares)
	}
	if !clash || drawsNodes(branch) {
		return branch
	}
	return []ir.Stmt{&ir.If{Cond: &ir.Literal{Type: ir.TypBool, Value: "true"}, Body: branch}}
}

func drawsNodes(stmts []ir.Stmt) bool {
	return hasStmt(stmts, func(s ir.Stmt) bool {
		switch s.(type) {
		case *ir.NodeInst, *ir.SlotInst, *ir.ContextProvider, *ir.ErrorBoundary:
			return true
		}
		return false
	})
}

func hasStmt(stmts []ir.Stmt, is func(ir.Stmt) bool) bool {
	found := false
	_ = ir.WalkStmts(stmts, func(s ir.Stmt) error {
		if is(s) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}
