package lower

import (
	"maps"
	"slices"
	"strings"

	"duckfam.us/sngl/ir"
)

// DropEmptyFuncs removes each void function of the lowering or the library that came to
// say nothing, and the calls to it. A settle hook is called in every program,
// and most programs give it no body (settlesByHook); one whose body is a
// single settle is called as that settle. A handler its node's own protocol
// attaches is not attached where it came to say nothing.
func DropEmptyFuncs(pkg *ir.Package) (dropped bool) {
	unwrapHooks(pkg)
	detachEmpty(pkg)
	for {
		empty := map[*ir.Func]bool{}
		eachFuncList(pkg, func(fns *[]*ir.Func) {
			for _, f := range *fns {
				if saysNothing(f) {
					empty[f] = true
				}
			}
		})
		if len(empty) == 0 {
			return dropped
		}
		ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
			dead := func(s ir.Stmt) bool {
				call, ok := s.(*ir.CallStmt)
				return ok && callsNothing(pkg, call.Call, empty)
			}
			if !slices.ContainsFunc(stmts, dead) {
				return stmts
			}
			dropped = true
			return slices.DeleteFunc(slices.Clone(stmts), dead)
		})
		if !dropUncalled(pkg, slices.Collect(maps.Keys(empty))) {
			return dropped
		}
	}
}

func detachEmpty(pkg *ir.Package) {
	some := false
	eachFuncList(pkg, func(fns *[]*ir.Func) { some = some || slices.ContainsFunc(*fns, emptyBody) })
	if !some {
		return
	}
	var empty []*ir.Func
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		attachesNothing := func(s ir.Stmt) bool {
			call, ok := s.(*ir.CallStmt)
			if !ok || len(call.Call.Args) != 4 {
				return false
			}
			op := call.Call.Func.In(pkg)
			if op == nil || op.Intrinsic != ir.NodeOpAttachHandler {
				return false
			}
			id, ok := call.Call.Args[2].Value.(*ir.Ident)
			if !ok {
				return false
			}
			fn, ok := id.Sym.In(pkg).(*ir.Func)
			if !ok || !emptyBody(fn) {
				return false
			}
			empty = append(empty, fn)
			return true
		}
		if !slices.ContainsFunc(stmts, attachesNothing) {
			return stmts
		}
		return slices.DeleteFunc(slices.Clone(stmts), attachesNothing)
	})
	dropUncalled(pkg, empty)
}

func unwrapHooks(pkg *ir.Package) {
	settles := map[*ir.Func]*ir.Call{}
	eachFuncList(pkg, func(fns *[]*ir.Func) {
		for _, f := range *fns {
			if !f.Synthesized || !strings.HasPrefix(f.Name, settleHookPrefix) || len(f.Block) != 1 {
				continue
			}
			s, ok := f.Block[0].(*ir.CallStmt)
			if !ok {
				continue
			}
			if call := s.Call; len(call.Args) == 0 && call.ErrorHandler == nil {
				settles[f] = call
			}
		}
	})
	if len(settles) == 0 {
		return
	}
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		for i, s := range stmts {
			stmt, ok := s.(*ir.CallStmt)
			if !ok || stmt.Call.ErrorHandler != nil {
				continue
			}
			if settle := settles[stmt.Call.Func.In(pkg)]; settle != nil {
				direct := *stmt
				direct.Call = deepCloneExpr(settle).(*ir.Call)
				stmts = slices.Clone(stmts)
				stmts[i] = &direct
			}
		}
		return stmts
	})
	dropUncalled(pkg, slices.Collect(maps.Keys(settles)))
}

// dropUncalled removes each of fns nothing names any longer, and reports
// whether there was one.
func dropUncalled(pkg *ir.Package, fns []*ir.Func) bool {
	if len(fns) == 0 {
		return false
	}
	uncalled := map[*ir.Func]bool{}
	for _, f := range fns {
		uncalled[f] = true
	}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch x := n.(type) {
		case *ir.Ident:
			if f, ok := x.Sym.In(pkg).(*ir.Func); ok {
				delete(uncalled, f)
			}
		case *ir.Call:
			delete(uncalled, x.Func.In(pkg))
		}
		return nil
	})
	if len(uncalled) == 0 {
		return false
	}
	eachFuncList(pkg, func(fns *[]*ir.Func) {
		*fns = slices.DeleteFunc(slices.Clone(*fns), func(f *ir.Func) bool { return uncalled[f] })
	})
	return true
}

func eachFuncList(pkg *ir.Package, visit func(*[]*ir.Func)) {
	visit(&pkg.Funcs)
	for _, c := range pkg.Components {
		visit(&c.Funcs)
	}
}

func saysNothing(f *ir.Func) bool {
	return (f.Synthesized || strings.HasPrefix(f.PkgPath(), "sngl:")) && !f.IsTest && f.Receiver == nil && f.Intrinsic == "" && f.Foreign.Name == "" && !ir.IsRelease(f) && (f.Return == nil || f.Return.Equal(ir.TypVoid)) && emptyBody(f)
}

func emptyBody(f *ir.Func) bool {
	return !slices.ContainsFunc(f.Block, func(s ir.Stmt) bool {
		r, ok := s.(*ir.Return)
		return !ok || r.Value != nil
	})
}

func callsNothing(pkg *ir.Package, call *ir.Call, empty map[*ir.Func]bool) bool {
	return empty[call.Func.In(pkg)] && call.ErrorHandler == nil &&
		!slices.ContainsFunc(call.Args, func(a ir.CallArg) bool { return ir.HasEffects(a.Value) })
}
