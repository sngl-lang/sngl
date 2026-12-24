package lower

import (
	"slices"
	"sync"

	"duckfam.us/sngl/ir"
)

// SpliceCalledLambdas writes a statement that calls the lambda it holds as the
// lambda's own statements: `func() { stop() }()` is `stop()`, and one that says
// nothing is no statement. Inlining a component leaves these where it hands
// one of its callbacks a function literal.
func SpliceCalledLambdas(pkg *ir.Package) {
	params := sync.OnceValue(func() map[string]bool { return paramNames(pkg) })
	ir.RewriteBlocks(pkg, func(stmts []ir.Stmt) []ir.Stmt {
		for i := 0; i < len(stmts); i++ {
			body, ok := CalledBody(stmts[i])
			if !ok || declaresNamed(body, func(name string) bool {
				return params()[name] || namedIn(stmts[:i], name) || namedIn(stmts[i+1:], name)
			}) {
				continue
			}
			stmts = slices.Concat(stmts[:i], body, stmts[i+1:])
			i--
		}
		return stmts
	})
}

// paramNames is the name of every parameter a function of pkg takes.
func paramNames(pkg *ir.Package) map[string]bool {
	params := map[string]bool{}
	eachFuncList(pkg, func(fns *[]*ir.Func) {
		for _, f := range *fns {
			for _, p := range f.Params {
				params[p.Name] = true
			}
		}
	})
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if l, ok := n.(*ir.Lambda); ok && l.Func != nil {
			for _, p := range l.Func.Params {
				params[p.Name] = true
			}
		}
		return nil
	})
	return params
}

func callsLambda(s ir.Stmt) bool {
	cs, ok := s.(*ir.CallStmt)
	if !ok || cs.Call == nil {
		return false
	}
	_, ok = cs.Call.Callee.(*ir.Lambda)
	return ok
}

// CalledBody is what s runs, where s calls a lambda that takes nothing and
// whose returns can be written as the branches they skip.
func CalledBody(s ir.Stmt) ([]ir.Stmt, bool) {
	cs, ok := s.(*ir.CallStmt)
	if !ok || cs.Call == nil {
		return nil, false
	}
	c := cs.Call
	l, ok := c.Callee.(*ir.Lambda)
	if !ok || l.Func == nil || c.Detached || c.ErrorHandler != nil || c.ResolvedHandler != nil ||
		len(l.Func.Params) > 0 || len(c.Args) > 0 || !returnsNothing(l.Func) {
		return nil, false
	}
	return WithoutReturns(l.Func.Block)
}

// WithoutReturns is stmts with `if c { return }; rest` written `if !c { rest }`,
// and false where a return is anywhere else but the end.
func WithoutReturns(stmts []ir.Stmt) ([]ir.Stmt, bool) {
	for i, s := range stmts {
		if r, ok := s.(*ir.Return); ok {
			return stmts[:i], r.Value == nil
		}
		if !returns([]ir.Stmt{s}) {
			continue
		}
		guard, ok := s.(*ir.If)
		if !ok || guard.Guarded() || len(guard.Else) > 0 || len(guard.Body) != 1 {
			return nil, false
		}
		if r, ok := guard.Body[0].(*ir.Return); !ok || r.Value != nil {
			return nil, false
		}
		rest, ok := WithoutReturns(stmts[i+1:])
		if !ok {
			return nil, false
		}
		out := slices.Clone(stmts[:i])
		if len(rest) == 0 && !ir.HasEffects(guard.Cond) {
			return out, true
		}
		return append(out, &ir.If{Cond: notExpr(guard.Cond), Body: rest}), true
	}
	return stmts, true
}

func declaresNamed(stmts []ir.Stmt, taken func(string) bool) bool {
	return slices.ContainsFunc(stmts, func(s ir.Stmt) bool {
		lv, ok := s.(*ir.LocalVar)
		return ok && taken(lv.Name)
	})
}

func namedIn(stmts []ir.Stmt, name string) bool {
	return usedIn(stmts, name) || declaresNamed(stmts, func(n string) bool { return n == name })
}
