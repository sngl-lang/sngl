package checker

import (
	"fmt"
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// heldFuncs joins into classes every container of functions given to or taken
// from another. Joined rather than ordered, since a list has one type wherever
// it goes (design/language.md, "A function kept in a container").
type heldFuncs struct {
	parent map[any]any
	made   map[ir.Expr]bool
	decls  []heldDecl
	exprs  []heldExpr
	of     map[ir.Expr]any
	// applied are the calls through a value that pass or answer functions, and
	// values the functions one may be of. What a call reaches is points-to's
	// answer, so link joins them once that is known.
	applied []*ir.Call
	values  []heldValue
	linked  map[heldLink]bool
}

type heldValue struct {
	fn *ir.Func
	t  *ir.Type
}

type heldLink struct {
	call *ir.Call
	fn   *ir.Func
}

type heldDecl struct {
	class any
	t     **ir.Type
}

type heldExpr struct {
	class any
	e     ir.Expr
}

type (
	heldEvent  string
	heldReturn struct{ fn *ir.Func }
	// heldField is what a func-typed field was given in any value of its
	// struct: a copy of the whole value leaves points-to nothing to follow.
	heldField struct{ f *ir.StructField }
)

func eventClass(comp *ir.Component, name string) any {
	if comp != nil {
		if e := comp.EventNamed(name); e != nil && e.Sym != nil {
			return e.Sym
		}
	}
	return heldEvent(name)
}

func (h *heldFuncs) find(k any) any {
	for h.parent[k] != nil {
		k = h.parent[k]
	}
	return k
}

func (h *heldFuncs) join(a, b any) {
	if a == nil || b == nil {
		return
	}
	if a, b = h.find(a), h.find(b); a != b {
		h.parent[a] = b
	}
}

func (h *heldFuncs) slot(class any) ir.PointsToKey {
	return ir.PointsToKey{Kind: ir.SlotHeld, Held: h.find(class)}
}

func holdsFuncs(t *ir.Type) bool {
	if t == nil || t.Kind == ir.TypeFunc {
		return false
	}
	return slices.ContainsFunc(t.Elems, func(e *ir.Type) bool { return isFuncType(e) || holdsFuncs(e) })
}

func carriesFuncs(t *ir.Type) bool { return isFuncType(t) || holdsFuncs(t) }

func (w *pointsToWalker) flowsHeld(pkg *ir.Package) {
	h := w.held
	for _, o := range ir.Owners(pkg) {
		for _, v := range slices.Concat(o.Vars, o.Consts) {
			h.declares(v, &v.Type)
			w.gives(v, v.Type, v.Init)
		}
	}
	for _, comp := range pkg.Components {
		for _, p := range comp.Props {
			if p.Sym != nil {
				h.declares(p.Sym, &p.Sym.Type)
				h.declares(p.Sym, &p.Type)
				w.gives(p.Sym, p.Type, p.Default)
			}
		}
	}
	for _, sd := range pkg.Structs {
		for _, f := range sd.Fields {
			h.declares(f, &f.Type)
			w.gives(f, f.Type, f.Default)
			if isFuncType(f.Type) && f.Default != nil {
				w.bindRHS(ir.PointsToKey{Kind: ir.SlotHeld, Held: heldField{f}}, f.Default)
			}
		}
	}
	for _, ed := range pkg.Enums {
		for _, m := range ed.Members {
			h.declares(m, &m.Payload)
		}
	}
	for _, ctx := range pkg.Contexts {
		h.declares(ctx, &ctx.Typ)
		w.gives(ctx, ctx.Typ, ctx.Default)
	}
	for _, fn := range allFuncsAndLambdas(pkg) {
		for _, p := range fn.Params {
			h.declares(p, &p.Type)
			w.gives(p, p.Type, p.Default)
		}
		h.declares(heldReturn{fn}, &fn.Return)
		_ = ir.Walk(fn.Block, func(n ir.Node) error {
			switch x := n.(type) {
			case *ir.Lambda:
				return ir.SkipDir
			case *ir.Return:
				w.gives(heldReturn{fn}, fn.Return, x.Value)
			}
			return nil
		})
	}
	called := map[ir.Expr]bool{}
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok {
			called[c.Callee] = true
		}
		w.flowHeld(n, called)
		return nil
	})
}

func (w *pointsToWalker) flowHeld(n ir.Node, called map[ir.Expr]bool) {
	h := w.held
	switch x := n.(type) {
	case *ir.LocalVar:
		if x.Sym != nil {
			h.declares(x.Sym, &x.Sym.Type)
			h.declares(x.Sym, &x.Type)
			w.gives(x.Sym, x.Type, x.Init)
		}
	case *ir.Assign:
		if x.Target != nil {
			w.gives(w.classOf(x.Target), nil, x.Value)
		}
	case *ir.For:
		for _, v := range []*ir.LoopVar{x.KeySym, x.ValueSym} {
			if v != nil && carriesFuncs(v.Type) {
				h.declares(v, &v.Type)
				h.join(v, w.classOf(x.Iter))
			}
		}
		h.declares(w.classOf(x.Iter), &x.ElemType)
	case *ir.ContextProvider:
		w.gives(x.Ref.Raw, nil, x.Value)
	case *ir.SlotInst:
		if x.Decl != nil {
			for _, a := range x.Args {
				w.gives(x.Decl, nil, a)
			}
		}
	case *ir.NodeInst:
		for a := range x.Handlers() {
			called[a.Value] = true
		}
		w.nodeHeld(x)
	case ir.Expr:
		if lit, ok := x.(*ir.StructLit); ok {
			w.fieldsHeld(lit)
		}
		if carriesFuncs(x.ExprType()) {
			if class := w.classOf(x); class != nil {
				h.exprs = append(h.exprs, heldExpr{class, x})
				h.of[x] = class
			}
		}
		if c, ok := x.(*ir.Call); ok {
			w.callHeld(c)
		} else if fn := funcValued(x); fn != nil && !called[x] {
			h.values = append(h.values, heldValue{fn, x.ExprType()})
		}
	}
}

func (w *pointsToWalker) fieldsHeld(lit *ir.StructLit) {
	for _, f := range lit.Fields {
		switch d := lit.Type.Decl.Raw.(type) {
		case *ir.StructDef:
			if at := fieldNamed(d, f.Name); at != nil && carriesFuncs(at.Type) {
				w.gives(at, at.Type, f.Value)
				continue
			}
		case *ir.EnumDef:
			if m := d.Member(f.Name); m != nil && carriesFuncs(m.Payload) {
				w.gives(m, nil, f.Value)
				continue
			}
		}
		if carriesFuncs(lit.Type) {
			w.gives(w.classOf(lit), nil, f.Value)
		}
	}
}

func fieldNamed(d *ir.StructDef, name string) *ir.StructField {
	if at := slices.IndexFunc(d.Fields, func(f *ir.StructField) bool { return f.Name == name }); at >= 0 {
		return d.Fields[at]
	}
	return nil
}

func (w *pointsToWalker) nodeHeld(x *ir.NodeInst) {
	comp := x.Component.Raw
	for a := range x.Handlers() {
		for _, p := range a.Func().Params {
			w.takes(p, eventClass(comp, a.Name))
		}
	}
	if comp == nil {
		return
	}
	for name, content := range x.Slots {
		for _, s := range comp.Slots {
			if s.Name == name {
				for _, p := range content.Params {
					w.takes(p, s)
				}
			}
		}
	}
	if comp.Frozen {
		return
	}
	for _, p := range comp.Props {
		if p.Sym == nil {
			continue
		}
		for _, a := range x.Props {
			if a.Name != p.Name {
				continue
			}
			w.gives(p.Sym, p.Type, a.Value)
			if p.TwoWay() && isFuncType(p.Holds()) {
				w.writesBack(p.Sym, a.Value)
			}
		}
	}
}

func (w *pointsToWalker) writesBack(p *ir.Param, site ir.Expr) {
	if at, ok := site.(*ir.Unary); ok && at.Op == ast.UnaryAddr {
		site = at.Operand
	}
	w.bindRHS(ir.SlotParamKey(p), site)
	if to, ok := slotKeyForAssignTarget(site); ok {
		w.flow(to, ir.SlotParamKey(p))
	}
	if class := w.classOf(site); class != nil {
		w.flow(ir.PointsToKey{Kind: ir.SlotHeld, Held: class}, ir.SlotParamKey(p))
	}
}

// A library's function is taken to keep what it is given in what it answers
// and to hand it to each function it is given: `push`, `get`, `map`.
func (w *pointsToWalker) callHeld(c *ir.Call) {
	h, fn := w.held, c.Func.Raw
	switch {
	case fn == nil:
		if id, ok := c.Callee.(*ir.Ident); ok {
			if p, ok := id.Sym.Raw.(*ir.Param); ok && p.Event {
				for _, a := range c.Args {
					w.gives(p, nil, a.Value)
				}
				return
			}
		}
		if c.Callee != nil && (carriesFuncs(c.Type) || slices.ContainsFunc(c.Args, func(a ir.CallArg) bool { return carriesFuncs(a.Value.ExprType()) })) {
			h.applied = append(h.applied, c)
		}
	case !fn.Frozen && fn.Intrinsic == "":
		for i, a := range c.Args {
			p := c.ParamFor(nil, i)
			if p == nil {
				continue
			}
			if carriesFuncs(p.Type) {
				w.gives(p, p.Type, a.Value)
			} else {
				w.gives(c, nil, a.Value)
			}
		}
		if c.Receiver != nil {
			h.join(c, w.classOf(c.Receiver))
		}
	default:
		for i, a := range c.Args {
			p := c.ParamFor(nil, i)
			if p == nil || !isFuncType(p.Type) {
				w.gives(c, nil, a.Value)
				continue
			}
			if to := funcValued(a.Value); to != nil {
				for _, p := range to.Params {
					w.takes(p, c)
				}
				w.answers(to, c)
			}
		}
		if c.Receiver != nil {
			h.join(c, w.classOf(c.Receiver))
		}
	}
}

func funcValued(e ir.Expr) *ir.Func {
	switch x := e.(type) {
	case *ir.Lambda:
		return x.Func
	case *ir.Ident:
		fn, _ := x.Sym.Raw.(*ir.Func)
		return fn
	}
	return nil
}

func (w *pointsToWalker) gives(class any, t *ir.Type, e ir.Expr) {
	if e == nil || class == nil {
		return
	}
	switch et := e.ExprType(); {
	case holdsFuncs(et):
		w.held.join(class, w.classOf(e))
	case isFuncType(et) && !isFuncType(t):
		w.bindRHS(ir.PointsToKey{Kind: ir.SlotHeld, Held: class}, e)
	case isFuncType(et):
		if from := w.classOf(e); from != nil {
			if to, ok := heldSlot(class); ok {
				w.flow(to, ir.PointsToKey{Kind: ir.SlotHeld, Held: from})
			}
		}
	}
}

func heldSlot(class any) (ir.PointsToKey, bool) {
	switch x := class.(type) {
	case *ir.Var:
		return ir.SlotVarKey(x), true
	case *ir.Param:
		return ir.SlotParamKey(x), true
	case heldReturn:
		return ir.SlotReturnKey(x.fn), true
	}
	return ir.PointsToKey{}, false
}

func (w *pointsToWalker) takes(p *ir.Param, from any) {
	if isFuncType(p.Type) {
		w.flow(ir.SlotParamKey(p), ir.PointsToKey{Kind: ir.SlotHeld, Held: from})
	} else if holdsFuncs(p.Type) {
		w.held.join(p, from)
	}
}

func (w *pointsToWalker) answers(fn *ir.Func, to any) {
	if isFuncType(fn.Return) {
		w.flow(ir.PointsToKey{Kind: ir.SlotHeld, Held: to}, ir.SlotReturnKey(fn))
	} else if holdsFuncs(fn.Return) {
		w.held.join(heldReturn{fn}, to)
	}
}

func (w *pointsToWalker) flow(to, from ir.PointsToKey) {
	*w.out = append(*w.out, constraint{dst: to, srcs: []ir.PointsToKey{from}})
}

// classOf is nil where e is a function points-to has a slot of its own for.
func (w *pointsToWalker) classOf(e ir.Expr) any {
	if e == nil || !carriesFuncs(e.ExprType()) {
		return nil
	}
	h := w.held
	among := func(of ...ir.Expr) any {
		for _, o := range of {
			w.gives(e, nil, o)
		}
		return e
	}
	if h.made[e] {
		return e
	}
	switch x := e.(type) {
	case *ir.Ident:
		switch sym := x.Sym.Raw.(type) {
		case *ir.Var:
			if !isFuncType(sym.Type) {
				return sym
			}
		case *ir.Param:
			if !isFuncType(sym.Type) {
				return sym
			}
		case *ir.LoopVar:
			return sym
		}
		return nil
	case *ir.ContextRead:
		return x.Ref.Raw
	case *ir.Index:
		return w.classOf(x.Operand)
	case *ir.Select:
		return w.memberClass(x)
	case *ir.Lambda:
		return nil
	}
	h.made[e] = true
	switch x := e.(type) {
	case *ir.Ternary:
		return among(x.Then, x.Else)
	case *ir.MatchExpr:
		for _, arm := range x.Arms {
			among(arm.Value)
		}
	case *ir.Binary:
		return among(x.Left, x.Right)
	case *ir.Unary:
		if to, ok := slotKeyForAssignTarget(x.Operand); ok && x.Op == ast.UnaryAddr && isFuncType(x.Operand.ExprType()) {
			w.flow(to, ir.PointsToKey{Kind: ir.SlotHeld, Held: e})
		}
		return among(x.Operand)
	case *ir.Conversion:
		return among(x.Operand)
	case *ir.Spread:
		return among(x.Operand)
	case *ir.ListLit:
		return among(x.Elems...)
	case *ir.MapLitIR:
		for _, ent := range x.Entries {
			among(ent.Value)
		}
	case *ir.StructLit:
		return e
	case *ir.Call:
		switch fn := x.Func.Raw; {
		case fn == nil:
		case fn.Intrinsic == ir.EnumPayloadIntrinsic:
			if m := payloadRead(x); m != nil && carriesFuncs(m.Payload) {
				h.join(e, m)
			}
		case fn.Frozen:
		case isFuncType(fn.Return):
			w.flow(ir.PointsToKey{Kind: ir.SlotHeld, Held: e}, ir.SlotReturnKey(fn))
		case holdsFuncs(fn.Return):
			h.join(e, heldReturn{fn})
		}
	}
	return e
}

func (w *pointsToWalker) memberClass(x *ir.Select) any {
	t := x.Operand.ExprType()
	if t == nil {
		return nil
	}
	switch d := t.Decl.Raw.(type) {
	case *ir.StructDef:
		if f := fieldNamed(d, x.Field); f != nil && isFuncType(f.Type) {
			return nil
		} else if f != nil && holdsFuncs(f.Type) {
			return f
		}
	case *ir.EnumDef:
		if m := d.Member(x.Field); m != nil && carriesFuncs(m.Payload) {
			return m
		}
	case *ir.Component:
		for _, v := range d.Vars {
			if v.Name == x.Field && !isFuncType(v.Type) {
				return v
			}
		}
		for _, p := range d.Props {
			if p.Name == x.Field && p.Sym != nil && !isFuncType(p.Type) {
				return p.Sym
			}
		}
		return nil
	}
	return w.classOf(x.Operand)
}

func (h *heldFuncs) declares(class any, t **ir.Type) {
	held := false
	switch class.(type) {
	case *ir.LoopVar, *ir.EnumMember:
		held = isFuncType(*t)
	}
	if class != nil && (held || holdsFuncs(*t)) {
		h.decls = append(h.decls, heldDecl{class, t})
	}
}

// link joins what a call through a value passes and answers with the functions
// points-to says it may reach, or, where it can say none, with every function
// used as a value of that type. It reports whether it joined one it had not.
func (w *pointsToWalker) link(info *ir.PointsToInfo) bool {
	linked := w.linkReached(info, false)
	return linked || w.linkReached(info, true)
}

func (w *pointsToWalker) linkReached(info *ir.PointsToInfo, unknown bool) bool {
	h, linked := w.held, false
	for _, c := range h.applied {
		fns := h.reached(info, c.Callee)
		if (len(fns) == 0) != unknown {
			continue
		}
		if unknown {
			for _, v := range h.values {
				if v.t.Equal(c.Callee.ExprType()) {
					fns = append(fns, v.fn)
				}
			}
		}
		for _, fn := range fns {
			if at := (heldLink{c, fn}); fn.Frozen || h.linked[at] {
				continue
			} else {
				h.linked[at], linked = true, true
			}
			params := takenParams(fn, len(c.Args))
			for i, a := range c.Args {
				if i < len(params) {
					w.gives(params[i], params[i].Type, a.Value)
					if isFuncType(params[i].Type) {
						w.bindRHS(ir.SlotParamKey(params[i]), a.Value)
					}
				}
			}
			w.answers(fn, c)
		}
	}
	return linked
}

func (h *heldFuncs) reached(info *ir.PointsToInfo, callee ir.Expr) []*ir.Func {
	if l, ok := callee.(*ir.Lambda); ok {
		return []*ir.Func{l.Func}
	}
	fns := slices.Clone(h.calls(info, callee))
	if k, ok := ir.CalleeSlotKey(callee); ok {
		fns = append(fns, info.Candidates(k)...)
		if f := fieldOf(k); f != nil {
			fns = append(fns, info.Candidates(h.slot(heldField{f}))...)
		}
	}
	return fns
}

func fieldOf(k ir.PointsToKey) *ir.StructField {
	if k.Kind != ir.SlotField || k.Type == nil {
		return nil
	}
	if d, ok := k.Type.Decl.Raw.(*ir.StructDef); ok {
		return fieldNamed(d, k.Field)
	}
	return nil
}

func payloadRead(c *ir.Call) *ir.EnumMember {
	if len(c.Args) != 2 {
		return nil
	}
	name, ok := c.Args[1].Value.(*ir.Literal)
	if !ok {
		return nil
	}
	t := c.Args[0].Value.ExprType()
	if t == nil {
		return nil
	}
	if d, ok := t.Decl.Raw.(*ir.EnumDef); ok {
		return d.Member(fmt.Sprint(name.Value))
	}
	return nil
}

func (h *heldFuncs) color(info *ir.PointsToInfo) bool {
	changed := false
	waits := func(class any) bool { return slotWaits(info, h.slot(class)) }
	for _, d := range h.decls {
		if waits(d.class) {
			if t := holdingWaited(*d.t); t != *d.t {
				*d.t, changed = t, true
			}
		}
	}
	for _, x := range h.exprs {
		if waits(x.class) {
			t := x.e.ExprType()
			if waited := holdingWaited(t); waited != t {
				setExprType(x.e, waited)
				changed = true
			}
		}
	}
	return changed
}

func holdingWaited(t *ir.Type) *ir.Type {
	if isFuncType(t) {
		return waitedFor(t)
	}
	if !holdsFuncs(t) {
		return t
	}
	elems, changed := slices.Clone(t.Elems), false
	for i, e := range elems {
		elems[i] = holdingWaited(e)
		changed = changed || elems[i] != e
	}
	if !changed {
		return t
	}
	out := *t
	out.Elems = elems
	return &out
}

func setExprType(e ir.Expr, t *ir.Type) {
	switch x := e.(type) {
	case *ir.Ident:
		x.Type = t
	case *ir.Call:
		x.Type = t
	case *ir.Index:
		x.Type = t
	case *ir.Select:
		x.Type = t
	case *ir.ListLit:
		x.Type = t
	case *ir.MapLitIR:
		x.Type = t
	case *ir.StructLit:
		x.Type = t
	case *ir.Ternary:
		x.Type = t
	case *ir.MatchExpr:
		x.Type = t
	case *ir.Binary:
		x.Type = t
	case *ir.Unary:
		x.Type = t
	case *ir.Conversion:
		x.Type = t
	case *ir.Spread:
		x.Type = t
	case *ir.ContextRead:
		x.Typ = t
	}
}

func (h *heldFuncs) calls(info *ir.PointsToInfo, e ir.Expr) []*ir.Func {
	if class := h.of[e]; class != nil {
		return info.Candidates(h.slot(class))
	}
	return nil
}

func (h *heldFuncs) forget(info *ir.PointsToInfo) {
	for k := range info.Sites {
		if k.Kind == ir.SlotHeld {
			delete(info.Sites, k)
		}
	}
	info.Values = slices.DeleteFunc(info.Values, func(v ir.SlotValue) bool { return v.Slot.Kind == ir.SlotHeld })
}
