package checker

import (
	"fmt"
	"maps"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

func markUntracked(m *mark) error {
	switch d := m.sym.(type) {
	case *ir.Var:
		if d.IsConst {
			break
		}
		d.Untracked = true
		return nil
	case *ir.Func:
		if d.Const {
			return fmt.Errorf("#[untracked] cannot mark a const func, which writes nothing")
		}
		d.Untracked = true
		return nil
	case *ir.Prop:
		return fmt.Errorf("#[untracked] cannot mark prop %q; a prop is its caller's, so mark the var the caller keeps", d.Name)
	}
	return fmt.Errorf("#[untracked] cannot mark %s; only a var and a function write or are written", ast.DeclFormName(m.decl))
}

var blockVarMarks = map[markKey]bool{{"macro", "untracked"}: true, {"language/go", "export"}: true}

func (c *checker) applyLocalMarks(decl *ast.VarDecl, v *ir.Var) {
	defer c.enterProgramDecl(v)()
	for _, attr := range decl.MacroAttrs() {
		c.applyMark(attr, decl, v, blockVarMarks, "a var declared in a block")
	}
	if v.Untracked {
		c.untrackedLocals = append(c.untrackedLocals, v)
	}
}

func (c *checker) refuseUntrackedLocals(pkg *ir.Package) {
	if len(c.untrackedLocals) == 0 {
		return
	}
	state := stateVars(pkg, nil)
	for _, comp := range pkg.Components {
		maps.Copy(state, stateVars(pkg, comp))
	}
	for _, v := range c.untrackedLocals {
		if _, ok := state[v]; !ok {
			c.error(varDeclPos(v.AST), "#[untracked] cannot mark %q, a local of a function, which nothing tracks", v.Name)
		}
	}
	c.untrackedLocals = nil
}

func hasEffect(fn *ir.Func) bool {
	return fn.Purity >= ir.PurityMutates || fn.WritesUntracked
}

func mayWrite(fn *ir.Func, v *ir.Var) bool {
	if v.Untracked && fn.WritesUntracked {
		return true
	}
	return fn.Purity >= ir.PurityMutates
}

func (c *checker) checkUntrackedInViews(pkg *ir.Package) {
	view := func(stmts []ir.Stmt) {
		_ = ir.Walk(stmts, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.NodeInst:
				for p := range x.ValueProps() {
					if p.Bound() == nil {
						continue
					}
					if v := ir.RootVar(pkg, p.Bound()); v != nil && v.Untracked {
						c.error(ir.StmtPos(x), "cannot bind %s to %q: it is #[macro.untracked], so nothing redraws what is bound to it", p.Name, v.Name)
					}
				}
				if comp := x.Component.In(pkg); comp == nil || comp.Builtin != ir.BuiltinEffect {
					return nil
				}
				for p := range x.ValueProps() {
					if p.Name != ir.EffectOn {
						continue
					}
					if v := ir.UntrackedRead(pkg, p.Value); v != nil {
						c.error(ir.StmtPos(x), "an effect's `on` reads %q, which is #[macro.untracked], so writing it would not rekey the effect", v.Name)
					}
				}
			case *ir.For:
				if !x.RefElem {
					return nil
				}
				if v := ir.RootVar(pkg, x.Iter); v != nil && v.Untracked {
					c.error(ir.StmtPos(x), "a loop in a view cannot bind its element with & over %q: it is #[macro.untracked], so nothing redraws what the loop writes", v.Name)
				}
			case *ir.Lambda:
				return ir.SkipDir
			}
			return nil
		})
	}
	for _, o := range ir.Owners(pkg) {
		view(o.Stmts())
	}
}
