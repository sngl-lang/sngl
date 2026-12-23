package ir

import "slices"

// StmtWaits reports whether s makes, before the statement after it runs, a
// call waits holds of. A function literal's calls are not made where it is
// written, so they are not s's; what an error handler s carries does is.
func StmtWaits(s Stmt, waits func(*Call) bool) bool {
	switch x := s.(type) {
	case *CallStmt:
		return ExprWaits(x.Call, waits)
	case *Assign:
		return ExprWaits(x.Target, waits) || ExprWaits(x.Value, waits)
	case *Toggle:
		return ExprWaits(x.Target, waits)
	case *Emit:
		return slices.ContainsFunc(x.Args, func(a CallArg) bool { return ExprWaits(a.Value, waits) })
	case *LocalVar:
		return ExprWaits(x.Init, waits)
	case *Return:
		return ExprWaits(x.Value, waits)
	case *If:
		return ExprWaits(x.Cond, waits) || BlockWaits(x.Body, waits) || BlockWaits(x.Else, waits) ||
			handlerWaits(x.Catch, waits) || BlockWaits(x.Finally, waits)
	case *Match:
		return ExprWaits(x.Subject, waits) || slices.ContainsFunc(x.Arms, func(a *MatchArm) bool {
			return BlockWaits(a.Body, waits) || slices.ContainsFunc(a.Patterns, func(p Expr) bool { return ExprWaits(p, waits) })
		})
	case *For:
		return ExprWaits(x.Iter, waits) || BlockWaits(x.Body, waits) || BlockWaits(x.Else, waits)
	}
	return false
}

// BlockWaits is StmtWaits of any statement of stmts.
func BlockWaits(stmts []Stmt, waits func(*Call) bool) bool {
	return slices.ContainsFunc(stmts, func(s Stmt) bool { return StmtWaits(s, waits) })
}

func handlerWaits(h *EventHandler, waits func(*Call) bool) bool {
	return h != nil && h.Func != nil && BlockWaits(h.Func.Block, waits)
}

// ExprWaits is StmtWaits of an expression.
func ExprWaits(e Expr, waits func(*Call) bool) bool {
	in := func(e Expr) bool { return ExprWaits(e, waits) }
	switch x := e.(type) {
	case *Call:
		return waits(x) || in(x.Receiver) || in(x.Callee) ||
			slices.ContainsFunc(x.Args, func(a CallArg) bool { return in(a.Value) }) ||
			x.ErrorMode == ErrorPerCall && handlerWaits(x.ErrorHandler, waits)
	case *Binary:
		return in(x.Left) || in(x.Right)
	case *Unary:
		return in(x.Operand)
	case *Ternary:
		return in(x.Cond) || in(x.Then) || in(x.Else)
	case *MatchExpr:
		return in(x.Subject) || slices.ContainsFunc(x.Arms, func(a *MatchArm) bool {
			return in(a.Value) || slices.ContainsFunc(a.Patterns, in)
		})
	case *Conversion:
		return in(x.Operand)
	case *CConvert:
		return in(x.Operand)
	case *Select:
		return in(x.Operand)
	case *Index:
		return in(x.Operand) || in(x.Idx)
	case *Spread:
		return in(x.Operand)
	case *ListLit:
		return slices.ContainsFunc(x.Elems, in)
	case *StructLit:
		return slices.ContainsFunc(x.Fields, func(f FieldInit) bool { return in(f.Value) })
	case *MapLitIR:
		return slices.ContainsFunc(x.Entries, func(e MapEntry) bool { return in(e.Key) || in(e.Value) })
	}
	return false
}

func callsAsync(x *Call) bool {
	return !x.Detached && (x.Func.Raw != nil && x.Func.Raw.IsAsync || CallsAsyncValue(x))
}

// BlockHasFuncvarAsyncCall returns true if any statement in stmts contains a
// funcvar call whose slot color is Async (or whose candidates include an async
// func for uncolored slots like SlotParam/SlotReturn). Falls back to
// BlockHasAsyncCall when pts is nil.
func BlockHasFuncvarAsyncCall(stmts []Stmt, pts *PointsToInfo) bool {
	if pts == nil {
		return BlockHasAsyncCall(stmts)
	}
	return BlockWaits(stmts, func(x *Call) bool {
		if callsAsync(x) {
			return true
		}
		// Funcvar call: Func is nil, Callee carries the funcvar expression.
		if x.Detached || x.Func.Raw != nil {
			return false
		}
		k, ok := CalleeSlotKey(x.Callee)
		if !ok {
			return false
		}
		if color, present := pts.SlotColor[k]; present {
			return color == ColorAsync
		}
		return slices.ContainsFunc(pts.Candidates(k), func(fn *Func) bool { return fn.IsAsync })
	})
}

// CalleeSlotKey resolves a funcvar callee expression to its PointsToKey.
// Used by any pass that needs to look up the points-to slot for a funcvar
// invocation (checker async analysis, JS codegen, etc.).
func CalleeSlotKey(e Expr) (PointsToKey, bool) {
	switch x := e.(type) {
	case *Ident:
		switch sym := x.Sym.Raw.(type) {
		case *Var:
			return SlotVarKey(sym), true
		case *Param:
			return SlotParamKey(sym), true
		}
	case *Select:
		if x.Operand != nil {
			t := x.Operand.ExprType()
			if t != nil && t.Kind == TypeStruct {
				return SlotFieldKey(t, x.Field), true
			}
		}
	case *Index:
		if x.Operand != nil {
			t := x.Operand.ExprType()
			if t != nil && t.Kind == TypeList {
				return SlotListElemKey(t), true
			}
		}
	case *Call:
		if x.Func.Raw != nil {
			return SlotReturnKey(x.Func.Raw), true
		}
	}
	return PointsToKey{}, false
}

func BlockHasAsyncCall(stmts []Stmt) bool { return BlockWaits(stmts, callsAsync) }

func StmtHasAsyncCall(s Stmt) bool { return StmtWaits(s, callsAsync) }

func ExprHasAsyncCall(e Expr) bool { return ExprWaits(e, callsAsync) }

// CallsAsyncValue reports whether call is a call through a func value whose
// signature the checker colored async: an async function may flow into the
// slot it reads (checker.colorAsyncSlots).
//
// A function literal called where it stands -- a func-typed prop's argument
// substituted for the parameter its component calls -- waits where its own
// function does, or where its body does: a literal the checker saw only as a
// prop's argument carries no flag, and `fetch = func(k) => fetch()` in a
// component given `fetch=func() => lookup(w)` was a Kotlin lambda calling a
// suspend function from one that is not.
func CallsAsyncValue(call *Call) bool {
	if call.Func.Raw != nil || call.Callee == nil {
		return false
	}
	switch x := call.Callee.(type) {
	case *Lambda:
		if x.Func != nil && (x.Func.IsAsync || BlockHasAsyncCall(x.Func.Block)) {
			return true
		}
	case *Closure:
		if x.Func.Raw != nil && (x.Func.Raw.IsAsync || BlockHasAsyncCall(x.Func.Raw.Block)) {
			return true
		}
	}
	return WaitedFor(call.Callee.ExprType())
}

// HoldsWaited is whether t is a container of functions a caller waits for.
func HoldsWaited(t *Type) bool {
	return t != nil && t.Kind != TypeFunc && slices.ContainsFunc(t.Elems, func(e *Type) bool { return WaitedFor(e) || HoldsWaited(e) })
}

func WaitedFor(t *Type) bool {
	return t != nil && t.Sig != nil && t.Sig.Color == ColorAsync
}
