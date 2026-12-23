package checker

import (
	"slices"

	"duckfam.us/sngl/ir"
)

// constraint is a single subset rule: pts(dst) ⊇ {funcs...} ∪ pts(srcs...).
type constraint struct {
	dst   ir.PointsToKey
	funcs []*ir.Func       // direct candidates
	srcs  []ir.PointsToKey // pts(src) ⊆ pts(dst) for each
	value ir.Expr
}

// collectConstraints walks the IR and emits subset constraints capturing
// every funcvar flow site. The resulting list is consumed by the fixpoint
// solver.
func collectConstraints(pkg *ir.Package) *pointsToWalker {
	w := &pointsToWalker{out: &[]constraint{}, held: &heldFuncs{
		parent: map[any]any{}, made: map[ir.Expr]bool{}, of: map[ir.Expr]any{}, linked: map[heldLink]bool{},
	}}
	w.walkPackage(pkg)
	w.flowsHeld(pkg)
	return w
}

// settled are the constraints, each class named by what it was last joined to.
func (w *pointsToWalker) settled() []constraint {
	for _, c := range (*w.out)[w.fielded:] {
		if f := fieldOf(c.dst); f != nil {
			c.dst, c.value = ir.PointsToKey{Kind: ir.SlotHeld, Held: heldField{f}}, nil
			*w.out = append(*w.out, c)
		}
	}
	w.fielded = len(*w.out)
	settle := func(k *ir.PointsToKey) {
		if k.Kind == ir.SlotHeld {
			*k = w.held.slot(k.Held)
		}
	}
	out := *w.out
	for i := range out {
		settle(&out[i].dst)
		for j := range out[i].srcs {
			settle(&out[i].srcs[j])
		}
	}
	return out
}

type pointsToWalker struct {
	out  *[]constraint
	fn   *ir.Func // enclosing function for SlotReturn keys
	held *heldFuncs
	// fielded counts the constraints settled has read for a heldField.
	fielded int
}

func (w *pointsToWalker) walkPackage(pkg *ir.Package) {
	for _, v := range pkg.Vars {
		w.walkVarInit(v)
	}
	for _, fn := range pkg.Funcs {
		w.walkFunc(fn)
	}
	for _, c := range pkg.Components {
		for _, v := range c.Vars {
			w.walkVarInit(v)
		}
		for _, fn := range c.Funcs {
			w.walkFunc(fn)
		}
		w.walkStmts(c.Stmts)
	}
	w.walkStmts(pkg.Body)
}

func (w *pointsToWalker) walkVarInit(v *ir.Var) {
	if v.Init == nil {
		return
	}
	if isFuncType(v.Type) {
		w.bindRHS(ir.SlotVarKey(v), v.Init)
	}
	// Always descend to capture nested funcvar flows (e.g. list literals,
	// struct literals containing funcvar fields).
	w.walkExpr(v.Init)
}

func (w *pointsToWalker) walkFunc(fn *ir.Func) {
	prev := w.fn
	w.fn = fn
	w.walkStmts(fn.Block)
	w.fn = prev
}

func (w *pointsToWalker) walkStmts(stmts []ir.Stmt) {
	for _, s := range stmts {
		w.walkStmt(s)
	}
}

func (w *pointsToWalker) walkStmt(s ir.Stmt) {
	switch x := s.(type) {
	case *ir.LocalVar:
		if isFuncType(x.Type) && x.Init != nil {
			w.bindRHS(localVarSlotKey(x), x.Init)
		}
		w.walkExpr(x.Init)
	case *ir.Assign:
		w.walkAssign(x)
	case *ir.Return:
		if w.fn != nil && isFuncType(w.fn.Return) && x.Value != nil {
			w.bindRHS(ir.SlotReturnKey(w.fn), x.Value)
		}
		w.walkExpr(x.Value)
	case *ir.If:
		w.walkExpr(x.Cond)
		w.walkStmts(x.Body)
		w.walkStmts(x.Else)
	case *ir.Match:
		w.walkExpr(x.Subject)
		for _, arm := range x.Arms {
			w.walkStmts(arm.Body)
		}
	case *ir.For:
		w.walkExpr(x.Iter)
		w.walkStmts(x.Body)
		w.walkStmts(x.Else)
	case *ir.CallStmt:
		w.walkExpr(x.Call)
	case *ir.NodeInst:
		// A component's func-typed prop is a parameter its body reads, so
		// what a call site hands it flows there as an argument does. Not a
		// library's: its declaration is every check's, and coloring the
		// prop's signature would write it. Nothing needs the color there --
		// the body is spliced where it is written, and the call through the
		// prop becomes a call of what the call site handed it.
		if x.Component.Raw != nil {
			for a := range x.ValueProps() {
				if !exprIsFuncTyped(a.Value) || x.Component.Raw.Frozen {
					w.walkExpr(a.Value)
					continue
				}
				for p := range x.Component.Raw.ValueProps() {
					if p.Name == a.Name && p.Sym != nil && isFuncType(p.Holds()) {
						w.bindRHS(ir.SlotParamKey(p.Sym), a.Value)
					}
				}
				w.walkExpr(a.Value)
			}
		}
		w.walkStmts(x.Children)
		for h := range x.Handlers() {
			w.walkFunc(h.Func())
		}
	case *ir.ErrorBoundary:
		w.walkStmts(x.Children)
		if x.Handler != nil {
			w.walkFunc(x.Handler)
		}
	}
}

// walkAssign handles every assignment target shape that may bind a funcvar.
func (w *pointsToWalker) walkAssign(a *ir.Assign) {
	if a.Value == nil {
		w.walkExpr(a.Target)
		return
	}
	if !exprIsFuncTyped(a.Value) {
		w.walkExpr(a.Target)
		w.walkExpr(a.Value)
		return
	}
	dst, ok := slotKeyForAssignTarget(a.Target)
	if ok {
		w.bindRHS(dst, a.Value)
	}
	w.walkExpr(a.Target)
	w.walkExpr(a.Value)
}

func (w *pointsToWalker) walkExpr(e ir.Expr) {
	if e == nil {
		return
	}
	switch x := e.(type) {
	case *ir.Call:
		w.walkCall(x)
	case *ir.Binary:
		w.walkExpr(x.Left)
		w.walkExpr(x.Right)
	case *ir.Unary:
		w.walkExpr(x.Operand)
	case *ir.Ternary:
		w.walkExpr(x.Cond)
		w.walkExpr(x.Then)
		w.walkExpr(x.Else)
	case *ir.MatchExpr:
		w.walkExpr(x.Subject)
		for _, arm := range x.Arms {
			w.walkExpr(arm.Value)
		}
	case *ir.Conversion:
		w.walkExpr(x.Operand)
	case *ir.Select:
		w.walkExpr(x.Operand)
	case *ir.Index:
		w.walkExpr(x.Operand)
		w.walkExpr(x.Idx)
	case *ir.ListLit:
		elemKey, ok := slotListElemKeyForListType(x.Type)
		for _, el := range x.Elems {
			if ok && exprIsFuncTyped(el) {
				w.bindRHS(elemKey, el)
			}
			w.walkExpr(el)
		}
	case *ir.StructLit:
		for _, f := range x.Fields {
			if !f.Spread && exprIsFuncTyped(f.Value) {
				if k, ok := structFieldKey(x.Type, f.Name); ok {
					w.bindRHS(k, f.Value)
				}
			}
			w.walkExpr(f.Value)
		}
	case *ir.Spread:
		w.walkExpr(x.Operand)
	case *ir.Lambda:
		// Lambda candidate: the binding is recorded at the enclosing
		// assignment/arg site via bindRHS, not here. Walk the lambda body
		// to capture any nested funcvar flows.
		if x.Func != nil {
			w.walkFunc(x.Func)
		}
	}
}

// walkCall emits pts(param-slot) ⊇ candidates(arg) for each funcvar parameter.
func (w *pointsToWalker) walkCall(c *ir.Call) {
	// A library's function is shared by every program checked against it, and
	// coloring its parameter would write the library: a call handing one an
	// async function is refused where it matters (checkAsyncRules), and its
	// body is never the program's to emit.
	if c.Func.Raw != nil && !c.Func.Raw.Frozen {
		params := takenParams(c.Func.Raw, len(c.Args))
		for i, a := range c.Args {
			if at := slices.IndexFunc(params, func(p *ir.Param) bool { return a.Name != "" && p.Name == a.Name }); at >= 0 {
				i = at
			}
			if i >= len(params) {
				break
			}
			p := params[i]
			if !isFuncType(p.Type) {
				continue
			}
			if exprIsFuncTyped(a.Value) {
				w.bindRHS(ir.SlotParamKey(p), a.Value)
			}
		}
	}
	w.walkExpr(c.Receiver)
	for _, a := range c.Args {
		w.walkExpr(a.Value)
	}
}

// takenParams leaves out the instance a component's method takes first, which
// a call of it does not write.
func takenParams(fn *ir.Func, args int) []*ir.Param {
	if len(fn.Params) > args && fn.Params[0].Type != nil && fn.Params[0].Type.Kind == ir.TypeComponent {
		return fn.Params[1:]
	}
	return fn.Params
}

// bindRHS emits a constraint binding pts(dst) ⊇ candidates(rhs).
func (w *pointsToWalker) bindRHS(dst ir.PointsToKey, rhs ir.Expr) {
	switch x := rhs.(type) {
	case *ir.Ident:
		switch sym := x.Sym.Raw.(type) {
		case *ir.Func:
			*w.out = append(*w.out, constraint{dst: dst, funcs: []*ir.Func{sym}, value: x})
		case *ir.Var:
			*w.out = append(*w.out, constraint{dst: dst, srcs: []ir.PointsToKey{ir.SlotVarKey(sym)}})
		case *ir.Param:
			*w.out = append(*w.out, constraint{dst: dst, srcs: []ir.PointsToKey{ir.SlotParamKey(sym)}})
		}
	case *ir.Lambda:
		if x.Func != nil {
			*w.out = append(*w.out, constraint{dst: dst, funcs: []*ir.Func{x.Func}, value: x})
		}
	case *ir.Call:
		if x.Func.Raw != nil {
			*w.out = append(*w.out, constraint{dst: dst, srcs: []ir.PointsToKey{ir.SlotReturnKey(x.Func.Raw)}})
		}
	case *ir.Select:
		if x.Operand != nil {
			// Struct field read: subset of the field slot.
			if k, ok := structFieldKey(exprType(x.Operand), x.Field); ok {
				*w.out = append(*w.out, constraint{dst: dst, srcs: []ir.PointsToKey{k}})
			}
		}
	case *ir.Index:
		// Reading a list element: subset of the elem slot.
		if x.Operand != nil {
			if k, ok := slotListElemKeyForListType(exprType(x.Operand)); ok {
				*w.out = append(*w.out, constraint{dst: dst, srcs: []ir.PointsToKey{k}})
			}
		}
	}
	if class := w.classOf(rhs); class != nil {
		w.flow(dst, ir.PointsToKey{Kind: ir.SlotHeld, Held: class})
	}
}

// localVarSlotKey keys a LocalVar by the symbol an Ident referring to it
// resolves to, and falls back to the statement only where there is none: every
// *read* of a funcvar slot -- ir.CalleeSlotKey, slotKeyForAssignTarget -- asks
// for SlotVar, so binding the statement would file the candidates under a key
// nothing looks up.
func localVarSlotKey(x *ir.LocalVar) ir.PointsToKey {
	if x.Sym != nil {
		return ir.SlotVarKey(x.Sym)
	}
	return ir.SlotLocalKey(x)
}

func isFuncType(t *ir.Type) bool {
	return t != nil && t.Kind == ir.TypeFunc
}

func exprIsFuncTyped(e ir.Expr) bool {
	return isFuncType(exprType(e))
}

func slotKeyForAssignTarget(t ir.Expr) (ir.PointsToKey, bool) {
	switch x := t.(type) {
	case *ir.Ident:
		switch sym := x.Sym.Raw.(type) {
		case *ir.Var:
			return ir.SlotVarKey(sym), true
		case *ir.Param:
			return ir.SlotParamKey(sym), true
		}
	case *ir.Select:
		if k, ok := structFieldKey(exprType(x.Operand), x.Field); ok {
			return k, true
		}
	case *ir.Index:
		if k, ok := slotListElemKeyForListType(exprType(x.Operand)); ok {
			return k, true
		}
	}
	return ir.PointsToKey{}, false
}

// structFieldKey returns the PointsToKey for a struct field access.
// Uses the *Type pointer of the struct type as the identity (field-insensitive
// across instances, per the Andersen model).
func structFieldKey(t *ir.Type, name string) (ir.PointsToKey, bool) {
	if t == nil || t.Kind != ir.TypeStruct {
		return ir.PointsToKey{}, false
	}
	return ir.SlotFieldKey(t, name), true
}

func slotListElemKeyForListType(t *ir.Type) (ir.PointsToKey, bool) {
	if t == nil || t.Kind != ir.TypeList {
		return ir.PointsToKey{}, false
	}
	return ir.SlotListElemKey(t), true
}

// analyzePointsTo runs the constraint walker, solves to fixpoint, and
// computes per-slot colors. Mutates pkg.PointsTo in place and returns it.
func analyzePointsTo(pkg *ir.Package) (*ir.PointsToInfo, *heldFuncs) {
	info := ir.NewPointsToInfo()
	pkg.PointsTo = info

	w := collectConstraints(pkg)
	solve(info, w.settled())
	for w.link(info) {
		solve(info, w.settled())
	}
	for _, c := range *w.out {
		if c.value != nil {
			info.Values = append(info.Values, ir.SlotValue{Slot: c.dst, Value: c.value})
		}
	}

	// Compute slot color for storage slots only.
	// SlotParam and SlotReturn are left uncolored; consumers fall back to
	// candidate inspection.
	for key, fns := range info.Sites {
		switch key.Kind {
		case ir.SlotVar, ir.SlotLocal, ir.SlotField, ir.SlotListElem:
			color := ir.ColorSync
			for _, fn := range fns {
				if fn.IsAsync {
					color = ir.ColorAsync
					break
				}
			}
			info.SlotColor[key] = color
		}
	}

	return info, w.held
}

func solve(info *ir.PointsToInfo, cs []constraint) {
	for changed := true; changed; {
		changed = false
		for _, c := range cs {
			for _, fn := range c.funcs {
				if info.AddCandidate(c.dst, fn) {
					changed = true
				}
			}
			for _, src := range c.srcs {
				for _, fn := range info.Candidates(src) {
					if info.AddCandidate(c.dst, fn) {
						changed = true
					}
				}
			}
		}
	}
}

func slotWaits(info *ir.PointsToInfo, k ir.PointsToKey) bool {
	return slices.ContainsFunc(info.Candidates(k), func(f *ir.Func) bool { return f.IsAsync })
}

// colorAsyncSlots stamps ColorAsync on the signature of every parameter --
// a component's prop among them --, var and struct field an async function
// may flow into, and reports whether it stamped one it had not. The color
// travels with the type into declarations points-to never saw.
func colorAsyncSlots(info *ir.PointsToInfo, held *heldFuncs) bool {
	changed := held.color(info)
	for key, fns := range info.Sites {
		if t := slotType(key); t != nil && t.Sig != nil {
			for _, fn := range fns {
				changed = waitsAs(t.Sig, fn) || changed
			}
		}
		if !slices.ContainsFunc(fns, func(f *ir.Func) bool { return f.IsAsync }) {
			continue
		}
		if t := slotType(key); t != nil && t.Sig != nil && t.Sig.Color != ir.ColorAsync {
			t.Sig.Color = ir.ColorAsync
			changed = true
		}
	}
	for _, v := range info.Values {
		if !ir.WaitedFor(slotType(v.Slot)) && !(v.Slot.Kind == ir.SlotHeld && slotWaits(info, v.Slot)) {
			continue
		}
		switch x := v.Value.(type) {
		case *ir.Lambda:
			x.Type = waitedFor(x.Type)
		case *ir.Ident:
			x.Type = waitedFor(x.Type)
		}
	}
	return changed
}

// waitsAs colors what sig takes and returns as fn, held under it, does.
func waitsAs(sig *ir.FuncSig, fn *ir.Func) bool {
	changed := false
	match := func(t **ir.Type, as *ir.Type) {
		if carriesFuncs(*t) && !ir.HoldsWaited(*t) && !ir.WaitedFor(*t) && (ir.HoldsWaited(as) || ir.WaitedFor(as)) {
			*t, changed = holdingWaited(*t), true
		}
	}
	params := takenParams(fn, len(sig.Params))
	for i, p := range sig.Params {
		if i < len(params) {
			match(&p.Type, params[i].Type)
		}
	}
	match(&sig.Return, fn.Return)
	return changed
}

func waitedFor(t *ir.Type) *ir.Type {
	if t == nil || t.Sig == nil || ir.WaitedFor(t) {
		return t
	}
	out, sig := *t, *t.Sig
	sig.Color = ir.ColorAsync
	out.Sig = &sig
	return &out
}

func slotType(key ir.PointsToKey) *ir.Type {
	switch key.Kind {
	case ir.SlotParam:
		return key.Param.Type
	case ir.SlotVar:
		return key.Var.Type
	case ir.SlotReturn:
		return key.Func.Return
	case ir.SlotField:
		return unfrozenFieldType(key.Type, key.Field)
	}
	return nil
}

// unfrozenFieldType is the type of t's field name, where the check declaring
// t has not ended. A library struct is frozen before a program fills it, so
// its field keeps its color in the program's points-to alone
// (codegen.CommonAnalysis.AsyncFields).
func unfrozenFieldType(t *ir.Type, name string) *ir.Type {
	if t == nil {
		return nil
	}
	sd, ok := t.Decl.Raw.(*ir.StructDef)
	if !ok || sd.Frozen {
		return nil
	}
	for _, f := range sd.Fields {
		if f.Name == name {
			return f.Type
		}
	}
	return nil
}
