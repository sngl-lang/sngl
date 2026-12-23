package ir

import (
	"fmt"
	"strconv"
	"strings"
)

// DynScope is what the code at one point of a walk stands under dynamically:
// the finite, compiler-known set of things a program passes down the tree
// rather than through parameters. A pass asks the scoped walk for it
// (WalkScoped, RewriteScoped) instead of tracking it itself, so the binders
// that push it -- a provider, a component's slot, a test's override -- are
// written once, here.
//
// Today it holds the context environment: each *Context bound to the value
// expression the nearest binder gave it. It grows by field as more of what
// passes thread by hand moves here (build options, async color, the version of
// a declaration a scope reads), each field a persistent structure so that a
// binder pushes in O(1) and a scope captured at one point stays valid while
// the walk goes on.
//
// The zero DynScope binds nothing and carries no program tables, so a walk
// under it treats a component's slot as the caller's own scope; RootDynScope
// is the scope a pass starts a program under.
//
// It is passed by value and never written through: Bind returns a new scope
// that shares the old one's bindings.
type DynScope struct {
	ctx  *ctxBinding
	prog *dynProgram
}

// ctxBinding is one link in a scope's context chain. value was written under
// env: a provider's value is evaluated outside the scope it establishes, and a
// slot's at the instance, so a context read inside it answers there.
type ctxBinding struct {
	ctx   *Context
	value Expr
	env   *ctxBinding
	next  *ctxBinding
}

// dynProgram is what a scope knows of the whole program, computed once when a
// pass makes its root scope.
type dynProgram struct {
	slots slotTable
	// pkg is the package the scope was made for, which is the view a
	// reference met under the scope is read in.
	pkg *Package
}

// viewBuild makes a scope a View: a reference read under one is read as the
// build the scope was made for holds it, which is where a scope that picks a
// declaration's version -- a platform inside a target, an async color --
// answers. The zero scope reads a reference as stored.
func (s DynScope) viewBuild() *Build {
	if s.prog == nil {
		return nil
	}
	return s.prog.pkg.viewBuild()
}

// slotTable records, per component and per slot, the context values a provider
// in that component's body establishes over that slot's insertion point. The
// rest slot is keyed by "", which is where a caller's bare children go
// (NodeInst.Children); a named slot by its name, matching NodeInst.Slots.
//
// A recorded value is written in the callee's terms: its ContextReads are the
// values the callee was entered with, and an Ident naming one of its props is
// that prop.
type slotTable map[*Component]map[string][]slotBinding

type slotBinding struct {
	ctx   *Context
	value Expr
}

// RootDynScope is the scope a pass enters pkg under: no context bound, and the
// slot table built from pkg as it stands. The table is read long after it is
// built, by every walk under the scope, so it is built before the pass that
// asks for the scope changes a body.
func RootDynScope(pkg *Package) DynScope {
	return DynScope{prog: &dynProgram{slots: computeSlotEnvs(pkg), pkg: pkg}}
}

// Bind is s with ctx bound to v, which was written under s.
func (s DynScope) Bind(ctx *Context, v Expr) DynScope {
	return s.bindIn(ctx, v, s)
}

// bindIn is s with ctx bound to v, which was written under env.
func (s DynScope) bindIn(ctx *Context, v Expr, env DynScope) DynScope {
	s.ctx = &ctxBinding{ctx: ctx, value: v, env: env.ctx, next: s.ctx}
	return s
}

// Lookup is the value the nearest binder gave ctx and the scope that value was
// written under, or false where nothing binds it.
func (s DynScope) Lookup(ctx *Context) (Expr, DynScope, bool) {
	for b := s.ctx; b != nil; b = b.next {
		if b.ctx == ctx {
			return b.value, DynScope{ctx: b.env, prog: s.prog}, true
		}
	}
	return nil, DynScope{}, false
}

// Binds reports whether a binder in s gives ctx a value.
func (s DynScope) Binds(ctx *Context) bool {
	_, _, ok := s.Lookup(ctx)
	return ok
}

// Value is what a read of ctx answers in s: the nearest binding, or the
// context's default where nothing binds it, written at the root.
func (s DynScope) Value(ctx *Context) (Expr, DynScope) {
	if v, env, ok := s.Lookup(ctx); ok {
		return v, env
	}
	return ctx.Default, DynScope{prog: s.prog}
}

// Bound is every context s binds, each once, the nearest binding first.
func (s DynScope) Bound() []*Context {
	var out []*Context
	for b := s.ctx; b != nil; b = b.next {
		if !s.shadowed(b) {
			out = append(out, b.ctx)
		}
	}
	return out
}

// shadowed reports whether a binding nearer than b binds b's context.
func (s DynScope) shadowed(b *ctxBinding) bool {
	for n := s.ctx; n != b; n = n.next {
		if n.ctx == b.ctx {
			return true
		}
	}
	return false
}

// Key is a canonical, comparable key for the values s gives ctxs, in the order
// given: two scopes with equal keys give each of them an equal value. A value is
// keyed by its structure, a context read inside it by what that read answers
// where the value was written, and a declaration by its identity, so two reads
// of one enum member or const merge. A shape with no structural key (one no
// constant has) keys by identity, which only ever splits two equal values,
// never merges two distinct ones.
func (s DynScope) Key(ctxs []*Context) string {
	var b strings.Builder
	for i, ctx := range ctxs {
		v, env := s.Value(ctx)
		b.WriteString(strconv.Itoa(i))
		b.WriteByte('=')
		writeValueKey(&b, v, env)
		b.WriteByte(';')
	}
	return b.String()
}

func writeValueKey(b *strings.Builder, e Expr, env DynScope) {
	key := func(e Expr) { writeValueKey(b, e, env) }
	switch x := e.(type) {
	case nil:
		b.WriteString("nil")
	case *Literal:
		fmt.Fprintf(b, "lit(%v:%v)", x.Type, x.Value)
	case *Ident:
		switch {
		case x.Sym.Raw != nil:
			fmt.Fprintf(b, "sym(%p)", x.Sym.In(env))
		default:
			b.WriteString("id(" + x.Name + "." + x.Member + ")")
		}
	case *ContextRead:
		v, venv := env.Value(x.Ref.In(env))
		writeValueKey(b, v, venv)
	case *Select:
		b.WriteString("sel(")
		key(x.Operand)
		b.WriteString("." + x.Field + ")")
	case *Binary:
		fmt.Fprintf(b, "bin(%v,", x.Op)
		key(x.Left)
		b.WriteByte(',')
		key(x.Right)
		b.WriteByte(')')
	case *Unary:
		fmt.Fprintf(b, "un(%v,", x.Op)
		key(x.Operand)
		b.WriteByte(')')
	case *Ternary:
		b.WriteString("tern(")
		key(x.Cond)
		b.WriteByte(',')
		key(x.Then)
		b.WriteByte(',')
		key(x.Else)
		b.WriteByte(')')
	case *Conversion:
		fmt.Fprintf(b, "conv(%v,", x.Type)
		key(x.Operand)
		b.WriteByte(')')
	case *Index:
		b.WriteString("idx(")
		key(x.Operand)
		b.WriteByte(',')
		key(x.Idx)
		b.WriteByte(')')
	case *ListLit:
		b.WriteString("list(")
		for _, el := range x.Elems {
			key(el)
			b.WriteByte(',')
		}
		b.WriteByte(')')
	case *StructLit:
		fmt.Fprintf(b, "struct(%p,", x.Def.In(env))
		for _, f := range x.Fields {
			b.WriteString(f.Name + ":")
			key(f.Value)
			b.WriteByte(',')
		}
		b.WriteByte(')')
	case *Call:
		fmt.Fprintf(b, "call(%p,", x.Func.In(env))
		key(x.Receiver)
		for _, a := range x.Args {
			b.WriteString(a.Name + ":")
			key(a.Value)
			b.WriteByte(',')
		}
		b.WriteByte(')')
	default:
		fmt.Fprintf(b, "node(%p)", e)
	}
}

// closed is v, written under env, as one expression standing on its own: a
// copy with every context read env binds replaced by the value it binds, itself
// closed. A read env leaves unbound stays a read.
func closed(v Expr, env DynScope) Expr {
	if v == nil {
		return nil
	}
	out, _ := RewriteExpr(CloneExprSharingDecls(v), func(n Node) (Node, error) {
		r, ok := n.(*ContextRead)
		if !ok {
			return n, nil
		}
		if bv, benv, found := env.Lookup(r.Ref.In(env)); found {
			return closed(bv, benv), SkipDir
		}
		return n, nil
	})
	return out
}

// slotEnv is what callee's body wraps slot's insertion point in, by the root
// scope's table; nil under a scope with none. The walkers' slotScope binds it
// over the content a caller writes into that slot.
func (s DynScope) slotEnv(callee *Component, slot string) []slotBinding {
	if s.prog == nil || callee == nil {
		return nil
	}
	return s.prog.slots[callee][slot]
}

// computeSlotEnvs builds the slot table of pkg.
//
// A provider covers what is under it in the rendered tree, and a slot
// insertion is a hole in that tree the caller fills -- so `list { listItem() }`
// puts the item under whatever `list`'s body wrapped its `items` around, even
// though the item is written at the call site. Lexically the population is the
// caller's, outside the callee's provider, so only this table can say so.
//
// A slot inserted into another component's slot stands under what that
// component wraps its own slot in as well: `ui.vbox { content }` puts the
// content under the vbox's flexShare. So the walk crosses a call to read its
// callee's table, each value rewritten into the outer component's terms -- a
// prop it reads becomes the argument the call passes -- and a component nesting
// its slot in itself reads its own table as it stands, empty.
//
// Every component a node renders has an entry, listed by the package or not:
// a builtin its target overrides is composed through a copy of its
// declaration the package does not list (lower's composeOverriddenBuiltins),
// and a table of the listed alone left what a program wrote in `ui.app` under
// none of the providers the override wraps its slot in. So the walk of each
// body builds the entry of whatever it meets, and the package's own body is
// walked too, which is where a root is rendered.
func computeSlotEnvs(pkg *Package) slotTable {
	out := slotTable{}
	if pkg == nil || len(pkg.Contexts) == 0 {
		return out
	}
	// No table yet, and the package, so the walk reads what it meets as the
	// build holds it.
	base := DynScope{prog: &dynProgram{pkg: pkg}}
	begun := map[*Component]bool{}
	var envOf func(*Component) map[string][]slotBinding
	envOf = func(comp *Component) map[string][]slotBinding {
		if begun[comp] {
			return out[comp]
		}
		begun[comp] = true
		per := map[string][]slotBinding{}
		collectSlotEnv(comp.Stmts, base, per, envOf)
		if len(per) > 0 {
			out[comp] = per
		}
		return per
	}
	for _, comp := range pkg.Components {
		envOf(comp)
	}
	collectSlotEnv(pkg.Body, base, map[string][]slotBinding{}, envOf)
	return out
}

// collectSlotEnv records, for every SlotInst under root, what s and the
// providers between hold there, closed. A provider is the scoped walk's own
// binder; an instance of a component with a table is crossed by hand, since
// what it binds is rewritten into this component's terms (composeSlot), which
// the walk's slot binder, serving a pass, does not do.
func collectSlotEnv(root any, s DynScope, out map[string][]slotBinding, envOf func(*Component) map[string][]slotBinding) {
	_ = WalkScoped(root, s, func(n Node, s DynScope) error {
		switch x := n.(type) {
		case *NodeInst:
			if x.Component.In(s) == nil {
				return nil
			}
			env := envOf(x.Component.In(s))
			if len(env) == 0 {
				return nil
			}
			collectSlotEnv(x.Children, composeSlot(s, env[""], x), out, envOf)
			for _, name := range SlotNames(x.Slots) {
				collectSlotEnv(x.Slots[name].Body, composeSlot(s, env[name], x), out, envOf)
			}
			return SkipDir
		case *SlotInst:
			if s.ctx == nil {
				return nil
			}
			key := x.Name
			if x.Rest {
				key = ""
			}
			bound := s.Bound()
			rec := make([]slotBinding, len(bound))
			// Outermost first, so the order values are bound in at an instance
			// follows the order their providers were written in.
			for i, ctx := range bound {
				v, env, _ := s.Lookup(ctx)
				rec[len(bound)-1-i] = slotBinding{ctx: ctx, value: closed(v, env)}
			}
			out[key] = rec
		}
		return nil
	})
}

// composeSlot is s overridden by env, what inst's callee wraps one of its slots
// in, with a prop the value reads rewritten into the argument inst passes it.
// Each value is written under s, which answers the reads of the callee's entry
// values it holds.
func composeSlot(s DynScope, env []slotBinding, inst *NodeInst) DynScope {
	if len(env) == 0 {
		return s
	}
	props := map[Symbol]Expr{}
	for p := range inst.Component.In(s).ValueProps() {
		if p.Sym == nil {
			continue
		}
		if val := inst.PropValue(p); val != nil {
			props[p.Sym] = val
		}
	}
	out := s
	for _, sb := range env {
		v, _ := RewriteExpr(CloneExprSharingDecls(sb.value), func(n Node) (Node, error) {
			if id, ok := n.(*Ident); ok && id.Sym.Raw != nil {
				if arg, ok := props[id.Sym.In(s)]; ok {
					return CloneExprSharingDecls(arg), SkipDir
				}
			}
			return n, nil
		})
		out = out.bindIn(sb.ctx, v, s)
	}
	return out
}

// SetContextArg is the index of the argument naming the context a test's
// `t.setContext(ctx, value)` sets, and that context as v holds it; nil where
// c is no such call. The value is the argument after it.
func SetContextArg(v View, c *Call) (int, *Context) {
	if c == nil || !IsTestCall(c, TestSetContextID) {
		return 0, nil
	}
	for i := range c.Args {
		if cr, ok := c.Args[i].Value.(*ContextRead); ok && i+1 < len(c.Args) {
			return i, cr.Ref.In(v)
		}
	}
	return 0, nil
}

// setContextOf is SetContextArg for a statement.
func setContextOf(s Stmt) (*CallStmt, int, *Context) {
	cs, ok := s.(*CallStmt)
	if !ok {
		return nil, 0, nil
	}
	i, ctx := SetContextArg(nil, cs.Call)
	if ctx == nil {
		return nil, 0, nil
	}
	return cs, i, ctx
}
