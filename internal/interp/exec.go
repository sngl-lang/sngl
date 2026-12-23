package interp

import (
	"fmt"
	"strconv"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/opeval"
	"duckfam.us/sngl/ir"
)

// AssertError is returned when an assertion fails. Msg is the structured
// failure message produced by RunAssert (named operands and their values
// for binary comparisons, list/string contains, etc.).
type AssertError struct {
	Expr ir.Expr // the expression that was asserted
	Got  any
	Msg  string
}

func (e *AssertError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return fmt.Sprintf("assert failed — got %v", e.Got)
}

// RaisedError is returned up the Go error chain by evalTypeMethodCall when
// a user calls error.raise. Callers that find a RaisedError in the return
// chain consult the originating ir.Call's ErrorMode to decide whether to
// invoke a resolved handler or propagate further up.
type RaisedError struct {
	Event map[string]any
	// from is the handler whose body let this raise out, so the render-tree
	// frames it is offered to start outside that handler rather than at it.
	from *ir.EventHandler
}

func (e *RaisedError) Error() string {
	if e == nil {
		return "raised error"
	}
	msg, _ := e.Event["message"].(string)
	kind, _ := e.Event["kind"].(string)
	if kind != "" {
		return fmt.Sprintf("raised: %s (%s)", msg, kind)
	}
	return fmt.Sprintf("raised: %s", msg)
}

// dispatchRaise routes a raise that came out of call through the mode the
// checker's effect analysis resolved for it. A per-call handler runs and the
// statement holding the call is over; a boundary's or window's handler runs
// and the event handler that made the call is over, which is a return. Any
// other mode passes the raise to the caller.
func (env *Env) dispatchRaise(call *ir.Call, raised *RaisedError) error {
	switch call.ErrorMode {
	case ir.ErrorPerCall:
		if call.ErrorHandler != nil {
			return env.invokeHandler(call.ErrorHandler, raised.Event)
		}
	case ir.ErrorInvokeAndTerminate:
		if call.ResolvedHandler != nil {
			if err := env.invokeHandler(call.ResolvedHandler, raised.Event); err != nil {
				return err
			}
			return &returnSignal{raised: true}
		}
	}
	return raised
}

// invokeHandler executes the handler body with the error bound to the
// handler's param. Propagates any error raised by the handler body itself to
// the caller.
//
// The body's own `return` ends the body alone. One that stands for a raise the
// body made and a handler further out caught is passed on, because that raise
// ends the event handler this one was invoked from too.
func (env *Env) invokeHandler(handler *ir.EventHandler, event map[string]any) error {
	if handler == nil || handler.Func == nil {
		return nil
	}
	// Before the body, so a handler that raises again leaves the fallback
	// showing rather than the content that failed. passBoundaryFailed orders
	// its flag the same way, for the same reason.
	env.markCaught(handler)
	// A handler with no declared parameter has nothing that can name the
	// event, so there is nothing to bind.
	if len(handler.Func.Params) > 0 {
		p := handler.Func.Params[0]
		saved, existed := env.vals.get(p)
		env.Set(p, event)
		defer func() {
			if existed {
				env.vals.set(p, saved)
			} else {
				env.vals.del(p)
			}
		}()
	}
	for _, stmt := range handler.Func.Block {
		err := env.Exec(stmt)
		if ret, ok := err.(*returnSignal); ok && !ret.raised {
			return nil
		}
		if raised, ok := err.(*RaisedError); ok {
			raised.from = handler
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// raiseScope is the key, among the context values a node is mounted under,
// that holds the boundaries and windows around it, nearest first. The checker
// resolves a raise within the component it was written in; one that escapes
// that is the render tree's, and which instance of the component raised is
// only known here.
var raiseScope = &ir.Context{Name: "__raise"}

type raiseFrame struct {
	handler *ir.EventHandler
	// env is the scope that rendered the boundary, where its handler runs.
	env *Env
}

// pushRaiseScope makes h the nearest frame for what is mounted until the
// returned func restores the previous ones.
func (env *Env) pushRaiseScope(h *ir.EventHandler) func() {
	prev, had := env.ContextVals[raiseScope]
	frames, _ := prev.([]raiseFrame)
	env.SetContext(raiseScope, append([]raiseFrame{{handler: h, env: env}}, frames...))
	return func() {
		if had {
			env.ContextVals[raiseScope] = prev
		} else {
			delete(env.ContextVals, raiseScope)
		}
	}
}

// catchEscaped offers a raise that left an event handler to the frames it was
// mounted under, starting outside the handler that let it out.
func catchEscaped(vals map[*ir.Context]any, err error) error {
	raised, ok := err.(*RaisedError)
	if !ok {
		return err
	}
	frames, _ := vals[raiseScope].([]raiseFrame)
	i := 0
	if raised.from != nil {
		for j, f := range frames {
			if f.handler == raised.from {
				i = j + 1
				break
			}
		}
	}
	for ; i < len(frames); i++ {
		err := frames[i].env.invokeHandler(frames[i].handler, raised.Event)
		next, ok := err.(*RaisedError)
		if !ok {
			if IsReturn(err) {
				return nil
			}
			return err
		}
		raised = next
	}
	return raised
}

// returnSignal carries a `return` out of the blocks it was written inside.
// Exec reports what happened to a statement as an error, so a return travels
// that same channel: execIf and execFor pass one up without looking at it, and
// whoever is running the function body catches it. Reading a Return only where
// it sits at the top of a body — which is what the interpreter used to do — let
// a guard clause fall through to the statement after its `if`.
//
// raised marks the return a caught raise stands for; see dispatchRaise.
type returnSignal struct {
	value  any
	raised bool
}

func (*returnSignal) Error() string { return "return outside a function body" }

// IsReturn reports whether an Exec error is a `return` looking for its
// function body rather than a failure.
func IsReturn(err error) bool {
	_, ok := err.(*returnSignal)
	return ok
}

// breakSignal and continueSignal travel the same channel a return does, and
// for the same reason: the statement that has to act on them is the loop, and
// what is between the two is an arbitrary nest of ifs. runLoopBody catches
// both, for every loop shape; nothing else looks at them, so one reaching a
// function body is a loop escape the checker should have refused.
type breakSignal struct{}

func (*breakSignal) Error() string { return "break outside a loop" }

type continueSignal struct{}

func (*continueSignal) Error() string { return "continue outside a loop" }

// ExecBlock runs a statement stream that is not a function body — a test body,
// an event handler — stopping at a `return` rather than reporting one.
func (env *Env) ExecBlock(block []ir.Stmt) error {
	for _, stmt := range block {
		err := env.Exec(stmt)
		if _, ok := err.(*returnSignal); ok {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Exec executes an IR statement, mutating the environment.
func (env *Env) Exec(s ir.Stmt) error {
	if groups := ir.StatementSpreads(s); len(groups) > 0 {
		saved := env.spreadVals
		defer func() { env.spreadVals = saved }()
		env.spreadVals = make(map[int]any, len(groups))
		for _, g := range groups {
			v, err := env.Eval(g.Operand)
			if err != nil {
				return err
			}
			env.spreadVals[g.ID] = v
		}
	}
	return env.exec(s)
}

func (env *Env) exec(s ir.Stmt) error {
	switch n := s.(type) {
	case *ir.Assign:
		return env.execAssign(n)
	case *ir.Toggle:
		return env.execToggle(n)
	case *ir.CallStmt:
		if n.Call == nil {
			return nil
		}
		_, err := env.evalCall(n.Call)
		return err
	case *ir.Emit:
		return env.emit(n)
	case *ir.LocalVar:
		if n.Init == nil {
			env.Set(n.Sym, nil)
			return nil
		}
		v, err := env.Eval(n.Init)
		if err != nil {
			return err
		}
		env.Set(n.Sym, copyOf(v, n.Init.ExprType()))
		return nil
	case *ir.If:
		return env.execIf(n)
	case *ir.Match:
		return env.execMatch(n)
	case *ir.For:
		return env.execFor(n)
	case *ir.Break:
		return &breakSignal{}
	case *ir.Continue:
		return &continueSignal{}
	case *ir.Return:
		if n.Value == nil {
			return &returnSignal{}
		}
		v, err := env.Eval(n.Value)
		if err != nil {
			return err
		}
		return &returnSignal{value: v}
	case *ir.NodeInst:
		// Visual nodes don't execute in statement position in the headless
		// interpreter (they're rendered elsewhere). Skipping preserves
		// forward-compat with boundary/window structures appearing as
		// statements inside handler-adjacent scopes.
		return nil
	case *ir.ErrorBoundary:
		return nil
	case *ir.ContextProvider:
		restore, err := env.pushContext(n.Ref.Raw, n.Value)
		defer restore()
		if err != nil {
			return err
		}
		for _, child := range n.Children {
			if err := env.Exec(child); err != nil {
				return err
			}
		}
		return nil
	default:
		panic(fmt.Sprintf("testrunner.Exec: unhandled ir.Stmt %T", s))
	}
}

// placeHeld is what the place e holds, for a write into it: each map entry on
// the way that is missing is made, from its value's zero.
func (env *Env) placeHeld(e ir.Expr) (any, error) {
	switch x := e.(type) {
	case *ir.Select:
		if !throughIndex(x.Operand) {
			break
		}
		obj, err := env.placeHeld(x.Operand)
		if err != nil {
			return nil, err
		}
		if st, ok := obj.(*Struct); ok {
			v, _ := st.Get(x.Field)
			return v, nil
		}
	case *ir.Index:
		obj, err := env.placeHeld(x.Operand)
		if err != nil {
			return nil, err
		}
		idx, err := env.Eval(x.Idx)
		if err != nil {
			return nil, err
		}
		m, ok := obj.(map[string]any)
		if !ok {
			return env.indexOf(x, obj, idx)
		}
		key := fmt.Sprintf("%v", idx)
		if v, present := m[key]; present {
			return v, nil
		}
		z, err := env.zeroOf(x.Type)
		if err != nil {
			return nil, err
		}
		m[key] = z
		return z, nil
	}
	return env.Eval(e)
}

// settledPlace is e, a place about to be written, with each index on the way
// evaluated where evaluating it again could answer something else, or ask the
// user again: a write reads its target more than once.
func (env *Env) settledPlace(e ir.Expr) (ir.Expr, error) {
	switch x := e.(type) {
	case *ir.Select:
		on, err := env.settledPlace(x.Operand)
		if err != nil || on == x.Operand {
			return e, err
		}
		cp := *x
		cp.Operand = on
		return &cp, nil
	case *ir.Index:
		on, err := env.settledPlace(x.Operand)
		if err != nil {
			return nil, err
		}
		if !ir.ExprWaits(x.Idx, func(*ir.Call) bool { return true }) {
			if on == x.Operand {
				return e, nil
			}
			cp := *x
			cp.Operand = on
			return &cp, nil
		}
		v, err := env.Eval(x.Idx)
		if err != nil {
			return nil, err
		}
		l := env.writes()
		at := l.indexes[x]
		if at == nil {
			at = &ir.Var{Name: "index", Type: x.Idx.ExprType(), Synthesized: true}
			if l.indexes == nil {
				l.indexes = map[*ir.Index]*ir.Var{}
			}
			l.indexes[x] = at
		}
		env.Set(at, v)
		cp := *x
		cp.Operand, cp.Idx = on, &ir.Ident{Name: at.Name, Type: at.Type, Sym: ir.SymRef(at)}
		return &cp, nil
	}
	return e, nil
}

func throughIndex(e ir.Expr) bool {
	for {
		switch x := e.(type) {
		case *ir.Select:
			e = x.Operand
		case *ir.Index:
			return true
		default:
			return false
		}
	}
}

func (env *Env) execAssign(s *ir.Assign) error {
	val, err := env.Eval(s.Value)
	if err != nil {
		return err
	}
	val = copyOf(val, s.Value.ExprType())
	place, err := env.settledPlace(s.Target)
	if err != nil {
		return err
	}
	switch target := place.(type) {
	case *ir.Ident:
		owner := env.findVarOwner(target.Sym.Raw)
		if owner == nil {
			return fmt.Errorf("cannot assign to undefined variable %q", target.Name)
		}
		nv, err := ApplyOp(s.Op, owner.vals.at(target.Sym.Raw), val, target.ExprType())
		if err != nil {
			return err
		}
		owner.vals.set(target.Sym.Raw, nv)
		owner.noteAssigned(target.Sym.Raw)
		env.noteWrite(target, writeReplace, 0, nil)
		return owner.writeBound(target.Sym.Raw, nv)
	case *ir.Select:
		obj, err := env.placeHeld(target.Operand)
		if err != nil {
			return err
		}
		if cv, ok := obj.(ComponentValue); ok {
			// The harness records the write itself, since it settles before
			// returning.
			return cv.SetField(s.Op, target.Field, val)
		}
		if st, ok := obj.(*Struct); ok {
			old, _ := st.Get(target.Field)
			nv, err := ApplyOp(s.Op, old, val, target.ExprType())
			if err != nil {
				return err
			}
			st.Set(target.Field, nv)
			env.noteWrite(target, writeReplace, 0, nil)
			return nil
		}
		if m, ok := obj.(map[string]any); ok {
			nv, err := ApplyOp(s.Op, m[target.Field], val, target.ExprType())
			if err != nil {
				return err
			}
			if err := writeThroughHandle(m, target.Field, nv); err != nil {
				return err
			}
			m[target.Field] = nv
			return nil
		}
		return fmt.Errorf("cannot assign to field %q on %s", target.Field, typeNameOf(target.Operand, obj))
	case *ir.Index:
		obj, err := env.placeHeld(target.Operand)
		if err != nil {
			return err
		}
		idx, err := env.Eval(target.Idx)
		if err != nil {
			return err
		}
		if list, ok := obj.([]any); ok {
			i := ToInt(idx)
			if i < 0 || i >= len(list) {
				return fmt.Errorf("index %d out of range (len %d)", i, len(list))
			}
			nv, err := ApplyOp(s.Op, list[i], val, target.ExprType())
			if err != nil {
				return err
			}
			list[i] = nv
			env.noteWrite(target, writeReplace, 0, nil)
			return nil
		}
		if m, ok := obj.(map[string]any); ok {
			key := fmt.Sprintf("%v", idx)
			old, present := m[key]
			if !present && s.Op != ast.AssignSet {
				if old, err = env.zeroOf(target.ExprType()); err != nil {
					return err
				}
			}
			nv, err := ApplyOp(s.Op, old, val, target.ExprType())
			if err != nil {
				return err
			}
			m[key] = nv
			env.noteWrite(target, writeReplace, 0, nil)
			return nil
		}
		return fmt.Errorf("cannot index-assign to %s", typeNameOf(target.Operand, obj))
	case *ir.Unary:
		// `*n = val` — whole-element write through an &-bound loop element
		// (`for var &n = list { n = … }`). The operand is a listRef; write back.
		if target.Op == ast.UnaryDeref {
			obj, err := env.Eval(target.Operand)
			if err != nil {
				return err
			}
			if ref, ok := obj.(*listRef); ok {
				nv, err := ApplyOp(s.Op, ref.get(), val, target.ExprType())
				if err != nil {
					return err
				}
				ref.set(nv)
				env.noteWrite(target, writeReplace, 0, nil)
				return nil
			}
			return fmt.Errorf("cannot deref-assign to %s", typeNameOf(target.Operand, obj))
		}
	}
	return fmt.Errorf("invalid assignment target %T", s.Target)
}

func (env *Env) execToggle(s *ir.Toggle) error {
	place, err := env.settledPlace(s.Target)
	if err != nil {
		return err
	}
	switch target := place.(type) {
	case *ir.Ident:
		owner := env.findVarOwner(target.Sym.Raw)
		if owner == nil {
			return fmt.Errorf("cannot toggle undefined variable %q", target.Name)
		}
		b, ok := owner.vals.at(target.Sym.Raw).(bool)
		if !ok {
			return fmt.Errorf("cannot toggle non-bool variable %q", target.Name)
		}
		owner.vals.set(target.Sym.Raw, !b)
		owner.noteAssigned(target.Sym.Raw)
		env.noteWrite(target, writeReplace, 0, nil)
		return owner.writeBound(target.Sym.Raw, !b)
	case *ir.Select:
		obj, err := env.placeHeld(target.Operand)
		if err != nil {
			return err
		}
		if cv, ok := obj.(ComponentValue); ok {
			return cv.Toggle(target.Field)
		}
		if st, ok := obj.(*Struct); ok {
			cur, _ := st.Get(target.Field)
			b, ok := cur.(bool)
			if !ok {
				return fmt.Errorf("cannot toggle non-bool %s", target.Field)
			}
			st.Set(target.Field, !b)
			env.noteWrite(target, writeReplace, 0, nil)
			return nil
		}
		// A two-way prop through a node's handle: what it holds now, written
		// back negated the way an assignment through the handle is.
		if _, ok := obj.(map[string]any); ok {
			cur, err := env.Eval(target)
			if err != nil {
				return err
			}
			b, ok := cur.(bool)
			if !ok {
				return fmt.Errorf("cannot toggle non-bool %s", target.Field)
			}
			return env.execAssign(&ir.Assign{Target: target, Op: ast.AssignSet, Value: &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(!b)}})
		}
	}
	return fmt.Errorf("invalid toggle target %T", s.Target)
}

func (env *Env) execIf(s *ir.If) error {
	if s.Catch != nil {
		return env.execCatch(s)
	}
	cond, err := env.Eval(s.Cond)
	if err != nil {
		return err
	}
	b, _ := cond.(bool)
	body := s.Body
	if !b {
		body = s.Else
	}
	for _, st := range body {
		if err := env.Exec(st); err != nil {
			return err
		}
	}
	return nil
}

// maxLoopIterations bounds a condition or forever loop the interpreter runs.
//
// A compiled target has an operating system to stop it; a fixture does not.
// `sngl test` runs its fixtures in-process, so one loop that never terminates
// hangs the whole suite with no output saying which fixture did it -- which is
// why the bound is an error naming the loop rather than a silent stop. It is
// far above any loop a fixture has reason to run.
const maxLoopIterations = 10_000_000

// iterationLimit is the most turns a condition or forever loop, or a run of
// tail calls, may take: maxLoopIterations unless SetMaxIterations says less.
func (env *Env) iterationLimit() int {
	if env.maxIterations > 0 {
		return env.maxIterations
	}
	return maxLoopIterations
}

// SetMaxIterations bounds each loop and each run of tail calls env and the
// frames made from it run at n turns; zero restores maxLoopIterations. The
// optimizer folds under a bound far below a run's, since a fold that cannot
// finish quickly is one to leave for run time.
func (env *Env) SetMaxIterations(n int) { env.maxIterations = n }

func (env *Env) execFor(s *ir.For) error {
	// No iterable is the forever loop, and a bool one is a condition: both
	// walk nothing, so neither reaches the iteration below.
	if s.Iter == nil {
		return env.execLoop(s, nil)
	}
	if t := s.Iter.ExprType(); t != nil && t.Kind == ir.TypeBool {
		return env.execLoop(s, s.Iter)
	}
	iter, err := env.Eval(s.Iter)
	if err != nil {
		return err
	}
	switch v := iter.(type) {
	case map[string]any:
		if len(v) == 0 {
			return env.execStmts(s.Else)
		}
		for k, val := range v {
			env.Set(s.KeySym, k)
			env.Set(s.ValueSym, val)
			done, err := env.runLoopBody(s)
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
		env.unbindLoopVars(s)
	case *Stream:
		return env.execStreamLoop(s, v)
	default:
		// A list, or the sequence sngl:seq computes -- an iter[T] is whichever
		// of the two produced it, and neither is walked by building the other.
		n, at, isIterable := asIterable(iter)
		if !isIterable {
			return fmt.Errorf("for iterator must be list or map, got %s", ValueTypeName(iter))
		}
		if n == 0 {
			return env.execStmts(s.Else)
		}
		list, _ := iter.([]any)
		for i := range n {
			bindLoopElem(env, s, i, at(i), list)
			done, err := env.runLoopBody(s)
			if err != nil {
				return err
			}
			if done {
				break
			}
		}
		env.unbindLoopVars(s)
	}
	return nil
}

// execLoop runs the two loops that iterate nothing: cond is the head to test
// before each iteration, or nil for a loop with no head, which runs until its
// body breaks or returns.
func (env *Env) execLoop(s *ir.For, cond ir.Expr) error {
	limit := env.iterationLimit()
	for i := 0; ; i++ {
		if i >= limit {
			pos := ""
			if s.AST != nil {
				pos = s.AST.Pos.String() + ": "
			}
			return fmt.Errorf("%sloop ran %d iterations without terminating", pos, i)
		}
		if cond != nil {
			v, err := env.Eval(cond)
			if err != nil {
				return err
			}
			ok, isBool := v.(bool)
			if !isBool {
				return fmt.Errorf("for condition must be bool, got %s", ValueTypeName(v))
			}
			if !ok {
				// The body never ran: that is what the else case is.
				if i == 0 {
					return env.execStmts(s.Else)
				}
				return nil
			}
		}
		done, err := env.runLoopBody(s)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

// runLoopBody runs one iteration, reporting whether the loop should stop.
// A `continue` ends the iteration and a `break` ends the loop; anything else
// -- a failure, or a `return` looking for its function body -- travels on.
func (env *Env) runLoopBody(s *ir.For) (done bool, err error) {
	for _, st := range s.Body {
		switch err := env.Exec(st); err.(type) {
		case nil:
		case *continueSignal:
			return false, nil
		case *breakSignal:
			return true, nil
		default:
			return false, err
		}
	}
	return false, nil
}

// execStmts runs a statement list, passing every signal up: it is the
// interpreter's plain block, used where a block is not a loop body.
func (env *Env) execStmts(stmts []ir.Stmt) error {
	for _, st := range stmts {
		if err := env.Exec(st); err != nil {
			return err
		}
	}
	return nil
}

// bindLoopElem binds one iteration's variables: the element, and the index
// beside it in the two-variable form.
//
// Which is which is the checker's answer -- Key is the index and Value the
// element once a second variable is written (`for var i, x = xs`), and Key is
// the element on its own. Both loop sites had it the other way round, so a
// two-variable loop bound the element to the index name and every compiled
// backend disagreed with the interpreter about the same program.
//
// list is the backing slice when the iterable is one, and nil otherwise; only
// a list can carry a &-bound element, since only a list has an element to
// write back to.
func bindLoopElem(env *Env, s *ir.For, i int, item any, list []any) {
	elemSym, idxSym := s.KeySym, s.ValueSym
	if s.Value != "" {
		elemSym, idxSym = s.ValueSym, s.KeySym
	}
	if s.RefElem && list != nil {
		// &-bound element: bind a listRef so field/whole-element writes
		// (through the checker's Unary{Deref}) update the list in place.
		env.Set(elemSym, &listRef{list: list, idx: i, iter: s.Iter, at: env})
	} else {
		env.Set(elemSym, item)
	}
	env.Set(idxSym, i)
}

// unbindLoopVars drops the loop's bindings once the loop is done, so a read
// after the loop resolves the same way it did before it.
func (env *Env) unbindLoopVars(s *ir.For) {
	if s.KeySym != nil {
		env.vals.del(s.KeySym)
	}
	if s.ValueSym != nil {
		env.vals.del(s.ValueSym)
	}
}

func ApplyOp(op ast.AssignOp, cur, val any, targetType *ir.Type) (any, error) {
	// The declared target type drives the width so sized-integer compound
	// assignment wraps at the right width. When the target type is unavailable
	// (IR built by hand), fall back to
	// inferring from the current runtime carrier.
	kind := numKindOf(targetType)
	if kind == (opeval.NumKind{}) {
		kind = numKindOfValue(cur)
	}
	switch op {
	case ast.AssignSet:
		return val, nil
	case ast.AssignAdd:
		if s, ok := cur.(string); ok {
			return s + fmt.Sprintf("%v", val), nil
		}
		return opeval.Arith(ast.BinAdd, cur, val, kind)
	case ast.AssignSub:
		return opeval.Arith(ast.BinSub, cur, val, kind)
	case ast.AssignMul:
		return opeval.Arith(ast.BinMul, cur, val, kind)
	case ast.AssignDiv:
		return opeval.Arith(ast.BinDiv, cur, val, kind)
	case ast.AssignMod:
		return opeval.Arith(ast.BinMod, cur, val, kind)
	}
	return val, nil
}

// numKindOfValue infers an opeval width descriptor from a runtime value's Go
// carrier type. Only used where the static IR type is unavailable (compound
// assignment).
func numKindOfValue(v any) opeval.NumKind {
	switch v.(type) {
	case uint64:
		return opeval.NumKind{Bits: 64, Unsigned: true}
	case float64:
		return opeval.NumKind{Float: true}
	}
	return opeval.NumKind{}
}

// execCatch runs a catch block. Only lowered IR holds one -- `sngl test` runs
// checked IR -- so this answers a caller that interprets after lowering, as the
// build-time Fold does (optimize.NewFold).
func (env *Env) execCatch(s *ir.If) error {
	for _, st := range s.Body {
		err := env.Exec(st)
		if raised, ok := err.(*RaisedError); ok {
			return env.invokeHandler(s.Catch, raised.Event)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// WriteBound is writeBound for a write made through the instance from
// outside its body: a method a test calls on it, handed it as its receiver.
func (env *Env) WriteBound(sym ir.Symbol, val any) error { return env.writeBound(sym, val) }

// writeBound carries a write of one of this instance's two-way props out to
// the var its call site bound it to, `:checked=on`: a component writing its
// own prop -- an override reporting what its control now holds -- writes the
// caller's state, as every compiled target's lowering makes it do. A prop the
// call site left unbound is the instance's own cell, which the write already
// was; the node's `#id` is bound to what the last mount showed (bindHandle),
// and a handler about to run reads it before the next mount does, so it is
// written there too.
func (env *Env) writeBound(sym ir.Symbol, val any) error {
	if env.inst == nil || env.Comp == nil || env.parent == nil {
		return nil
	}
	var prop *ir.Prop
	for _, p := range env.Comp.Props {
		if p.Bidirectional && p.Sym != nil && ir.Symbol(p.Sym) == sym {
			prop = p
		}
	}
	if prop == nil {
		return nil
	}
	for _, b := range env.inst.Bindings {
		if b.PropName != prop.Name {
			continue
		}
		tmp := &ir.Param{Name: "__bound"}
		env.parent.Set(tmp, val)
		err := env.parent.execAssign(&ir.Assign{Target: b.Target, Op: ast.AssignSet, Value: &ir.Ident{Name: tmp.Name, Sym: ir.SymRef(tmp)}})
		env.parent.vals.del(tmp)
		// The scope the node was mounted from may be a loop iteration's copy
		// of the caller's, which the write landed in. A handler's emit
		// carries what it wrote back (runHandler), and so does this: an
		// effect's mount writing the prop, rebound onto the root after it
		// ran, found the var there only where the caller was the root, and
		// a query under a `for` or a tab in any other component answered
		// nothing.
		env.parent.writeBackMountCopies()
		return err
	}
	if env.inst.Handle != nil {
		if m, ok := env.parentValue(env.inst.Handle).(map[string]any); ok {
			m[prop.Name] = val
		}
	}
	return nil
}

func (env *Env) writeBoundList(sym ir.Symbol, list []any, kind writeKind, index int, item any) error {
	if env.inst == nil || env.Comp == nil || env.parent == nil {
		return nil
	}
	for _, p := range env.Comp.Props {
		if !p.Bidirectional || p.Sym == nil || ir.Symbol(p.Sym) != sym {
			continue
		}
		target := env.inst.Binding(p.Name)
		switch t := target.(type) {
		case *ir.Ident:
			if _, isRef := env.parentValue(t.Sym.Raw).(*listRef); isRef {
				return env.writeBound(sym, list)
			}
		case *ir.Select, *ir.Index:
		default:
			return env.writeBound(sym, list)
		}
		_, err := env.parent.writeBackList(target, list, kind, index, item)
		env.parent.writeBackMountCopies()
		return err
	}
	return nil
}

// parentValue is sym's value in the scope env was mounted from, or nil.
func (env *Env) parentValue(sym ir.Symbol) any {
	if env.parent == nil {
		return nil
	}
	v, _ := env.parent.Value(sym)
	return v
}

// readThroughHandle reads a two-way prop of the node m is a handle to where
// the call site bound it, as writeThroughHandle writes it there. The handle's
// own copy is what the node last rendered, which a handler of the report that
// changed it has not seen.
func readThroughHandle(m map[string]any, field string) (any, bool, error) {
	inst, _ := m["__inst"].(*ir.NodeInst)
	owner, _ := m["__ownerEnv"].(*Env)
	t := inst.Binding(field)
	if t == nil || owner == nil {
		return nil, false, nil
	}
	v, err := owner.Eval(t)
	return v, true, err
}

// writeThroughHandle writes a two-way prop of the node m is a handle to --
// `w.visible = true` in `func window.open(w window)` -- where a write of the
// prop lands: the var the call site bound, in the scope the node was written
// in, or the instance's own cell where nothing is bound. A write of anything
// else stays the handle's.
func writeThroughHandle(m map[string]any, field string, val any) error {
	inst, _ := m["__inst"].(*ir.NodeInst)
	if inst == nil || inst.Component.Raw == nil {
		return nil
	}
	var prop *ir.Prop
	for _, p := range inst.Component.Raw.Props {
		if p.Name == field && p.Bidirectional {
			prop = p
		}
	}
	if prop == nil {
		return nil
	}
	if t := inst.Binding(field); t != nil {
		owner, _ := m["__ownerEnv"].(*Env)
		if owner == nil {
			return nil
		}
		tmp := &ir.Param{Name: "__bound"}
		owner.Set(tmp, val)
		err := owner.execAssign(&ir.Assign{Target: t, Op: ast.AssignSet, Value: &ir.Ident{Name: tmp.Name, Sym: ir.SymRef(tmp)}})
		owner.vals.del(tmp)
		return err
	}
	if ce, _ := m["__compEnv"].(*Env); ce != nil && prop.Sym != nil {
		ce.Set(prop.Sym, val)
		ce.Redraws()
	}
	return nil
}
