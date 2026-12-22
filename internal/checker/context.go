package checker

import (
	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
	"fmt"
)

// buildContextProvider checks `name(value) { children }` where name resolves
// to an *ir.Context and returns an *ir.ContextProvider.
func (c *checker) buildContextProvider(vn *ast.VisualNode, ctx *ir.Context) *ir.ContextProvider {
	args := vn.Args.Args
	if len(args) != 1 {
		c.error(vn.Pos, "context provider %q requires exactly one value argument", ctx.Name)
		return &ir.ContextProvider{AST: vn, Ref: ir.RefTo(ctx)}
	}
	a, isArg := args[0].(ast.Arg)
	if !isArg || a.Name != "" {
		c.error(vn.Pos, "context provider %q argument must be positional", ctx.Name)
		return &ir.ContextProvider{AST: vn, Ref: ir.RefTo(ctx)}
	}
	val := c.checkExprAs(a.Value, ctx.Typ, slot{mismatch: func(want, got string) string {
		return fmt.Sprintf("context %q: value type %v is not assignable to context type %v", ctx.Name, got, want)
	}})
	// A compile-time context specializes its subtree on the value, so the value
	// must be known at build time (registerRootContextDecl says the same of the
	// default).
	if ctx.Const && val != nil && !ir.IsConst(val) {
		at := vn.Pos
		if p := a.Value.ExprPos(); p != nil {
			at = *p
		}
		c.error(at, "a compile-time context's provider value must be constant: component const %s is set to a non-constant here", ctx.Name)
	}
	children := c.checkBlockIR(&vn.Block)
	return &ir.ContextProvider{AST: vn, Ref: ir.RefTo(ctx), Value: val, Children: children}
}

// registerRootContextDecl registers a `component var name = default` (or
// `component const …`) declaration as an *ir.Context. The default is an
// initializer expression evaluated once where the context's root or provider
// is set up — the same semantics as a var initializer, so it need not be a
// compile-time constant (sngl:i18n's `locale` defaults to the runtime
// `i18n.defaultLocale()`). Stdlib marks the ones a program did not write.
func (c *checker) registerRootContextDecl(d *ast.ContextDecl) {
	name := d.Name
	ctx := &ir.Context{AST: d, Name: name, Pkg: c.declPkg(), Stdlib: c.inLibSource(), Const: d.Const}
	if name == "" {
		c.error(d.Pos, "a context declaration needs a name: component var name = default")
	} else if _, exists := c.scope.LookupLocal(name); exists {
		c.error(d.Pos, "duplicate declaration of %q", name)
	}
	if d.Default == nil {
		c.error(d.Pos, "a context needs a default value: component var %s = default", name)
		c.declPkg().Contexts = append(c.declPkg().Contexts, ctx)
		return
	}
	// Declared before its own default is checked, which lets a rule that
	// matches a context by symbol see it. Bound after, `component var depth =
	// depth` was an `undefined` naming the context being declared on its own
	// line -- and where an outer `depth` existed it quietly read that one;
	// reportSelfReferentialDefault reports the self-read.
	if name != "" {
		c.declare(d.Pos, ctx)
	}
	// A context a test starts otherwise is found by its mark (ir.TestAnswers).
	c.applyMarks(d, ctx)
	// Checked once every declaration is registered and marked, with the
	// package's other initializers. A type written between the name and `=`
	// states the type a default alone says too little about (`component var who
	// option[User] = null`); the default is held to it.
	c.deferInit(d.Pos, func() {
		var stated *ir.Type
		if d.Type != nil {
			if stated = c.resolveType(d.Type); stated != nil {
				ctx.TypeArgs = []*ir.Type{stated}
			}
		}
		var def ir.Expr
		if stated != nil {
			def = c.checkExprAs(d.Default, stated, slot{mismatch: func(want, got string) string {
				return fmt.Sprintf("context %q: default %v is not assignable to context type %v", name, got, want)
			}})
		} else {
			def = c.checkExpr(d.Default)
		}
		c.reportSelfReferentialDefault(d.Pos, ctx, def)
		// A compile-time context's reads fold to its value, so that value is
		// known at build time: the default, and every provider's value
		// (buildContextProvider), must be a constant expression.
		if d.Const && def != nil && !ir.IsConst(def) {
			at := d.Pos
			if p := d.Default.ExprPos(); p != nil {
				at = *p
			}
			c.error(at, "a compile-time context's default must be constant: component const %s = <const value>", name)
		}
		ctx.Default = def
		switch {
		case stated != nil:
			ctx.Typ = stated
		case def != nil:
			at := d.Pos
			if p := d.Default.ExprPos(); p != nil {
				at = *p
			}
			ctx.Typ = c.inferredType(def.ExprType(), at)
		}
	})
	// A context is program-global whichever tier declared it: the one sngl:i18n
	// declares reaches the program's own codegen, which reads its Contexts,
	// when the program adopts the library's (adoptLibContexts).
	c.declPkg().Contexts = append(c.declPkg().Contexts, ctx)
}

// reportSelfReferentialDefault reports a context default that reads the
// context it is declaring -- the rule lookupValue holds a node's id to in its
// own arguments, asked of the one node whose id is its own declaration.
func (c *checker) reportSelfReferentialDefault(pos ast.Pos, ctx *ir.Context, def ir.Expr) {
	reported := false
	_ = ir.Walk(def, func(n ir.Node) error {
		r, ok := n.(*ir.ContextRead)
		if !ok || reported || r.Ref.In(c.pkg) != ctx {
			return nil
		}
		reported = true
		at := pos
		if r.AST != nil {
			at = r.AST.Pos
		}
		c.error(at, "%s names the context being declared, so its default cannot read it", ctx.Name)
		return nil
	})
}

// refuseSetContextName reports a `t.setContext` whose first argument is not a
// context. The call names the context it sets, so the argument is a read of
// one, which every later phase takes as the name; anything else -- a string
// spelling the name -- named nothing, and failed only when the test ran.
func (c *checker) refuseSetContextName(e ir.Expr) {
	call, ok := e.(*ir.Call)
	if !ok || !ir.IsTestCall(call, ir.TestSetContextID) || len(call.Args) < 2 {
		return
	}
	arg := call.Args[len(call.Args)-2].Value
	if cr, ok := arg.(*ir.ContextRead); ok {
		// A compile-time context has no run-time value to set: it folds.
		if cr.Ref.In(c.pkg) != nil && cr.Ref.In(c.pkg).Const {
			pos := call.AST.Pos
			if args := call.AST.Args.Args; len(args) > 0 {
				if a, ok := args[0].(ast.Arg); ok && a.Value.ExprPos() != nil {
					pos = *a.Value.ExprPos()
				}
			}
			c.error(pos, "t.setContext cannot set %q: a compile-time context (component const) folds at build time and has no run-time value", cr.Ref.In(c.pkg).Name)
		}
		return
	}
	pos := call.AST.Pos
	if args := call.AST.Args.Args; len(args) > 0 {
		if a, ok := args[0].(ast.Arg); ok && a.Value.ExprPos() != nil {
			pos = *a.Value.ExprPos()
		}
	}
	c.error(pos, "t.setContext sets a context: name one declared with `component var name = default`")
}

// adoptLibContexts puts the contexts a library package and what it imports
// declare on the program's list, in the order they were declared: a context is
// program-global whichever package declared it, and the library is loaded once
// for every check that reaches it.
func (c *checker) adoptLibContexts(pkg *ir.Package) {
	if pkg == nil || c.adoptedContexts[pkg] {
		return
	}
	if c.adoptedContexts == nil {
		c.adoptedContexts = map[*ir.Package]bool{}
	}
	c.adoptedContexts[pkg] = true
	for _, imp := range pkg.Imports {
		c.adoptLibContexts(imp.Pkg)
	}
	if pkg != c.pkg {
		c.adoptContexts(pkg)
	}
}
