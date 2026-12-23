package codegen

import (
	"context"
	"fmt"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// IntrinsicTranslator is implemented by codegen platforms that consume
// lowered IR. Each method returns a slice of IR statements (rather than
// target-language source), so the platform stays language-agnostic — a
// future C, Rust, or Python frontend can render the same IR using its
// own language renderer.
//
// Expression hooks (OnIter, OnCond) return ir.Expr for the same reason.
//
// ctx carries cross-cutting state (e.g. the current language renderer
// reference, per-call diagnostics, scope info). Implementations should
// treat ctx as opaque — only consume keys they registered themselves.
type IntrinsicTranslator interface {
	OnCreateNode(ctx context.Context, id, tag string) []ir.Stmt
	// OnCreateComponent handles a `LocalVar id = lower.CreateComponent(...)`
	// — a non-inlinable (recursive) user component left in place by the
	// lower pass. Mutation-model platforms promote id to a Model field so
	// references to it elsewhere (qualified to m.id) resolve consistently.
	//
	// id names the INSTANCE, not the widget: a component that cannot be
	// inlined still declares state, and one cell per instance is what the
	// build-time `__instN` renaming cannot provide when the count is only
	// known at runtime. ComponentRoot is how the tree gets a node back.
	OnCreateComponent(ctx context.Context, id string, call *ir.Call) []ir.Stmt
	// OnComponentRoot handles `LocalVar id = lower.ComponentRoot(inst, key?)`,
	// binding id to the node an instance renders as, so AppendChild has
	// something to attach. Separate from CreateComponent because an instance
	// outlives any one attachment: it is detached and reattached as its
	// position in the tree comes and goes. key is the copy the instance stands
	// in now (ir.CopyKey), nil where a test reaches no one copy of it.
	OnComponentRoot(ctx context.Context, id string, inst, key ir.Expr) []ir.Stmt
	// OnUpdateComponent handles `lower.UpdateComponent(inst, "prop", value)`
	// — a reactive prop crossing into a live instance. The platform patches
	// whatever inside the instance reads that prop. A prop the instance
	// cannot absorb is not routed here: lowering destroys and recreates the
	// instance instead, which is what the #[construct] mark selects.
	OnUpdateComponent(ctx context.Context, inst ir.Expr, prop string, value ir.Expr) []ir.Stmt
	// OnDestroyComponent handles `lower.DestroyComponent(inst)`: the instance
	// is going away for good. Effect teardowns, timer cancels, and whatever
	// the host needs to release. Distinct from RemoveChild, which only
	// unparents a node that may well be attached again.
	OnDestroyComponent(ctx context.Context, inst ir.Expr) []ir.Stmt
	OnAppendChild(ctx context.Context, parent, child ir.Expr) []ir.Stmt
	OnRemoveChild(ctx context.Context, parent, child ir.Expr) []ir.Stmt
	OnAttachHandler(ctx context.Context, node ir.Expr, event string, handler ir.Expr) []ir.Stmt
	// OnDetachHandler undoes one OnAttachHandler, given the same handler
	// expression. A node that outlives the render that built it keeps the
	// handler that render gave it, and that handler closed over the iteration
	// -- so re-pointing it starts by taking the old one off.
	OnDetachHandler(ctx context.Context, node ir.Expr, event string, handler ir.Expr) []ir.Stmt
	OnPropAssign(ctx context.Context, node ir.Expr, prop string, value ir.Expr) []ir.Stmt
	OnSlotReset(ctx context.Context, slot *ir.Var) []ir.Stmt
	OnSlotAppend(ctx context.Context, slot *ir.Var, child ir.Expr) []ir.Stmt
	OnIter(ctx context.Context, iter ir.Expr) ir.Expr
	OnCond(ctx context.Context, cond ir.Expr) ir.Expr
	OnDefault(ctx context.Context, stmt ir.Stmt) []ir.Stmt
}

// NodeSites is implemented by a translator that reports a problem with a node
// it builds at the source the node was written in: a createNode op carries
// only the node's name, and its LocalVar the rest.
type NodeSites interface {
	NodeSite(id string, at ast.Stmt)
}

// ChildInserter is implemented by a platform whose container can put a child
// at a position rather than only at the end.
//
// Optional, and the only optional operation in the protocol: a keyed
// reconciliation inserting in the middle needs it, and a toolkit whose
// container appends is not wrong for lacking one. Declared as its own
// interface rather than a method on IntrinsicTranslator so a platform that
// cannot do it says so by not writing the method, instead of writing one that
// quietly does nothing -- which is the shape every silent-drop bug in this
// package has had.
//
// A platform implementing this must also declare the matching capability, or
// lowering will never emit the op it answers; a platform declaring the
// capability without implementing this emits an op nothing dispatches. The two
// are checked against each other in codegen's tests.
type ChildInserter interface {
	// OnInsertBefore puts child into parent immediately before ref. A ref the
	// parent does not hold, or a null ref, means the end -- the same rule the
	// DOM's insertBefore follows, so a reconciliation walking a desired order
	// can pass the next surviving node without checking whether there is one.
	OnInsertBefore(ctx context.Context, parent, child, ref ir.Expr) []ir.Stmt
}

// SlotPlacer is implemented by a platform that puts a render slot's entries in
// order itself, and declares the placeSlot capability with it.
type SlotPlacer interface {
	// OnPlaceSlot gives parent the entries of next in place of those of prev,
	// which the slot held before the render.
	OnPlaceSlot(ctx context.Context, parent, prev, next ir.Expr) []ir.Stmt
}

// NodeMaker is implemented by a platform whose widgets a
// #[gen.protocol(create)] function makes: lowering splices the call into the
// createNode op as its second operand, so the call is IR the passes saw, and
// the platform puts what it returns where the node lives. A createNode
// without one is still OnCreateNode's.
type NodeMaker interface {
	OnMakeNode(ctx context.Context, id, tag string, made ir.Expr) []ir.Stmt
}

// ChildProtocol is implemented by a platform whose containers a
// #[gen.protocol(append)] and #[gen.protocol(remove)] function fill: lowering
// splices the call into the AppendChild or RemoveChild op as its third
// operand, and the platform emits it where the scope holds the two nodes. An
// op without one is still OnAppendChild's or OnRemoveChild's.
type ChildProtocol interface {
	OnAppendThrough(ctx context.Context, parent, child, call ir.Expr) []ir.Stmt
	OnRemoveThrough(ctx context.Context, parent, child, call ir.Expr) []ir.Stmt
}

// HandlerConnector is implemented by a platform whose widgets a
// #[gen.protocol(connect)] function connects handlers to: lowering splices the
// call into the AttachHandler op as its fourth operand with every parameter
// bound but the handler, which is left as the parameter it is written as. The
// platform puts the walked handler there, shaped as its trampoline calls it.
// An op without one is still OnAttachHandler's.
type HandlerConnector interface {
	OnConnectThrough(ctx context.Context, node ir.Expr, event string, handler, call ir.Expr) []ir.Stmt
}

// WalkLowered iterates the lowered IR statement sequence and dispatches
// each known shape to t. Returns the concatenated emissions in source
// order. ctx is passed through to every translator method; if the
// caller has no context, pass context.Background().
func WalkLowered(pkg *ir.Package, ctx context.Context, stmts []ir.Stmt, t IntrinsicTranslator) []ir.Stmt {
	var out []ir.Stmt
	for _, s := range stmts {
		out = append(out, walkOne(pkg, ctx, s, t)...)
	}
	return out
}

func childProtocol(t IntrinsicTranslator) ChildProtocol {
	cp, ok := t.(ChildProtocol)
	if !ok {
		panic(fmt.Sprintf("codegen: a child is placed through a declared protocol, and %T takes none", t))
	}
	return cp
}

func walkOne(pkg *ir.Package, ctx context.Context, s ir.Stmt, t IntrinsicTranslator) []ir.Stmt {
	switch n := s.(type) {
	case *ir.LocalVar:
		if call, ok := n.Init.(*ir.Call); ok {
			if isLowerIntrinsic(pkg, call, "CreateNode") {
				if ns, ok := t.(NodeSites); ok {
					ns.NodeSite(n.Name, n.NodeAST)
				}
				tag, _ := extractStringLit(call.Args[0].Value)
				if len(call.Args) == 2 {
					nm, ok := t.(NodeMaker)
					if !ok {
						panic(fmt.Sprintf("codegen: %s is made by a declared create, and %T takes none", tag, t))
					}
					return nm.OnMakeNode(ctx, n.Name, tag, call.Args[1].Value)
				}
				return t.OnCreateNode(ctx, n.Name, tag)
			}
			if isLowerIntrinsic(pkg, call, "CreateComponent") {
				return t.OnCreateComponent(ctx, n.Name, walkComponentProps(pkg, ctx, call, t))
			}
			if isLowerIntrinsic(pkg, call, ir.NodeOpComponentRoot) && len(call.Args) >= 1 && len(call.Args) <= 2 {
				var key ir.Expr
				if len(call.Args) == 2 {
					key = call.Args[1].Value
				}
				return t.OnComponentRoot(ctx, n.Name, call.Args[0].Value, key)
			}
		}
		if v, changed := walkExprLambdas(pkg, ctx, n.Init, t); changed {
			cp := *n
			cp.Init = v
			return []ir.Stmt{&cp}
		}
	case *ir.CallStmt:
		if n.Call != nil {
			switch {
			case isLowerIntrinsic(pkg, n.Call, "AppendChild"):
				if len(n.Call.Args) == 3 {
					return childProtocol(t).OnAppendThrough(ctx, n.Call.Args[0].Value, n.Call.Args[1].Value, n.Call.Args[2].Value)
				}
				return t.OnAppendChild(ctx, n.Call.Args[0].Value, n.Call.Args[1].Value)
			case isLowerIntrinsic(pkg, n.Call, "RemoveChild"):
				if len(n.Call.Args) == 3 {
					return childProtocol(t).OnRemoveThrough(ctx, n.Call.Args[0].Value, n.Call.Args[1].Value, n.Call.Args[2].Value)
				}
				return t.OnRemoveChild(ctx, n.Call.Args[0].Value, n.Call.Args[1].Value)
			case isLowerIntrinsic(pkg, n.Call, "AttachHandler"):
				evt, _ := extractStringLit(n.Call.Args[1].Value)
				handler := walkHandlerBody(pkg, ctx, n.Call.Args[2].Value, t)
				if len(n.Call.Args) == 4 {
					hc, ok := t.(HandlerConnector)
					if !ok {
						panic(fmt.Sprintf("codegen: a handler is connected through a declared protocol, and %T takes none", t))
					}
					return hc.OnConnectThrough(ctx, n.Call.Args[0].Value, evt, handler, n.Call.Args[3].Value)
				}
				return t.OnAttachHandler(ctx, n.Call.Args[0].Value, evt, handler)
			case isLowerIntrinsic(pkg, n.Call, ir.NodeOpDetachHandler) && len(n.Call.Args) == 3:
				evt, _ := extractStringLit(n.Call.Args[1].Value)
				return t.OnDetachHandler(ctx, n.Call.Args[0].Value, evt, n.Call.Args[2].Value)
			case isLowerIntrinsic(pkg, n.Call, ir.NodeOpUpdateComponent) && len(n.Call.Args) == 3:
				prop, _ := extractStringLit(n.Call.Args[1].Value)
				return t.OnUpdateComponent(ctx, n.Call.Args[0].Value, prop,
					walkHandlerBody(pkg, ctx, n.Call.Args[2].Value, t))
			case isLowerIntrinsic(pkg, n.Call, ir.NodeOpDestroyComponent) && len(n.Call.Args) == 1:
				return t.OnDestroyComponent(ctx, n.Call.Args[0].Value)
			case isLowerIntrinsic(pkg, n.Call, ir.NodeOpInsertBefore) && len(n.Call.Args) == 3:
				// Only a platform that declared the capability can be reached
				// by this op, so a translator without the interface here is a
				// capability declared and not implemented rather than an
				// ordinary absence.
				ins, ok := t.(ChildInserter)
				if !ok {
					panic("codegen: a platform emitted " + ir.NodeOpInsertBefore +
						" without implementing ChildInserter; the capability and the interface must agree")
				}
				return ins.OnInsertBefore(ctx, n.Call.Args[0].Value, n.Call.Args[1].Value, n.Call.Args[2].Value)
			}
			if isLowerIntrinsic(pkg, n.Call, ir.NodeOpPlaceSlot) && len(n.Call.Args) == 3 {
				sp, ok := t.(SlotPlacer)
				if !ok {
					panic("codegen: a platform emitted " + ir.NodeOpPlaceSlot +
						" without implementing SlotPlacer; the capability and the interface must agree")
				}
				return sp.OnPlaceSlot(ctx, n.Call.Args[0].Value, n.Call.Args[1].Value, n.Call.Args[2].Value)
			}
			// A slot append as a bare call. push mutates its receiver and
			// returns nothing, so the lowering emits the call rather than an
			// assignment back to the slot; the Assign arm below still answers
			// the older shape.
			if n.Call.Func.In(pkg) != nil && n.Call.Func.In(pkg).Intrinsic == "list.push" && len(n.Call.Args) == 2 {
				if id, ok := n.Call.Args[0].Value.(*ir.Ident); ok && id.Synthesized {
					if v := resolveSlotVar(pkg, id); v != nil {
						return t.OnSlotAppend(ctx, v, n.Call.Args[1].Value)
					}
				}
			}
			// Any argument may be a callback, and everything a handler would
			// have done is inside it. This was gated on an offloaded blocking
			// call, whose two halves carry the rest of the body as closures --
			// but a plain `run(func() { … })` is the same shape and got
			// nothing, so an element ref written inside one kept the name the
			// program gave it rather than the variable the page emitted, and
			// the page threw on a name nothing declared.
			call, changed := walkCallLambdas(pkg, ctx, n.Call, t)
			if caught, moved := walkCatchingHandler(pkg, ctx, call, t); moved {
				call, changed = caught, true
			}
			if changed {
				cp := *n
				cp.Call = call
				return []ir.Stmt{&cp}
			}
		}
	case *ir.Assign:
		if id, ok := n.Target.(*ir.Ident); ok && id.Synthesized {
			if ll, ok := n.Value.(*ir.ListLit); ok && len(ll.Elems) == 0 {
				if v := resolveSlotVar(pkg, id); v != nil {
					return t.OnSlotReset(ctx, v)
				}
			}
			// The older append shape, `__slotN = list.push(__slotN, x)`. Both
			// reach OnSlotAppend: which one a build emits depends on whether
			// its `push` returns the list or nothing.
			if call, ok := n.Value.(*ir.Call); ok && call.Func.In(pkg) != nil && call.Func.In(pkg).Intrinsic == "list.push" && len(call.Args) == 2 {
				if v := resolveSlotVar(pkg, id); v != nil {
					return t.OnSlotAppend(ctx, v, call.Args[1].Value)
				}
			}
		}
		if sel, ok := n.Target.(*ir.Select); ok {
			if id, ok := sel.Operand.(*ir.Ident); ok && id.IsElementRef {
				return t.OnPropAssign(ctx, sel.Operand, sel.Field, n.Value)
			}
		}
		// `handle = setInterval(func() { … })` is a callback held by an
		// assignment, which is the shape this class of walk keeps missing.
		if v, changed := walkExprLambdas(pkg, ctx, n.Value, t); changed {
			cp := *n
			cp.Value = v
			return []ir.Stmt{&cp}
		}
	case *ir.Return:
		// `return func() { … }` hands the callback to whoever called.
		if v, changed := walkExprLambdas(pkg, ctx, n.Value, t); changed {
			cp := *n
			cp.Value = v
			return []ir.Stmt{&cp}
		}
	case *ir.For:
		// The iterable may hold callbacks: a data slot's list is records
		// whose event fields are the call site's handlers.
		iter := n.Iter
		if v, changed := walkExprLambdas(pkg, ctx, iter, t); changed {
			iter = v
		}
		iterExpr := t.OnIter(ctx, iter)
		body := WalkLowered(pkg, ctx, n.Body, t)
		cp := *n
		cp.Iter = iterExpr
		cp.Body = body
		return []ir.Stmt{&cp}
	case *ir.ErrorBoundary:
		// A raise reaches its handler through Call.ResolvedHandler, so once its
		// children are flat statements the boundary itself holds nothing.
		return WalkLowered(pkg, ctx, n.Children, t)
	case *ir.If:
		cp := *n
		cond := n.Cond
		// `menu.length() > 0` over a data slot counts records the call site
		// built, each holding its handlers.
		if v, changed := walkExprLambdas(pkg, ctx, cond, t); changed {
			cond = v
		}
		cp.Cond = t.OnCond(ctx, cond)
		cp.Body = WalkLowered(pkg, ctx, n.Body, t)
		if len(n.Else) > 0 {
			cp.Else = WalkLowered(pkg, ctx, n.Else, t)
		}
		if len(n.Finally) > 0 {
			cp.Finally = WalkLowered(pkg, ctx, n.Finally, t)
		}
		// A catch block renders its handler in place, so the handler's widget
		// writes are this body's and need the same translation.
		if n.Catch != nil {
			h := *n.Catch
			h.Block = WalkLowered(pkg, ctx, n.Catch.Block, t)
			cp.Catch = &h
		}
		return []ir.Stmt{&cp}
	case *ir.Match:
		cp := *n
		if n.Subject != nil {
			cp.Subject = t.OnCond(ctx, n.Subject)
		}
		cp.Arms = make([]*ir.MatchArm, len(n.Arms))
		for i, arm := range n.Arms {
			a := *arm
			a.Body = WalkLowered(pkg, ctx, arm.Body, t)
			cp.Arms[i] = &a
		}
		return []ir.Stmt{&cp}
	}
	return t.OnDefault(ctx, s)
}

// walkCatchingHandler walks the handler a language inlines at a fallible call
// site -- the call's own @error, or the boundary's or window's it resolved to.
// A boundary's or window's handler is also emitted where it is declared, so
// the walk rewrites a copy.
func walkCatchingHandler(pkg *ir.Package, ctx context.Context, call *ir.Call, t IntrinsicTranslator) (*ir.Call, bool) {
	if call == nil {
		return call, false
	}
	h := ir.CatchingHandler(call)
	if h == nil {
		return call, false
	}
	walked := *h
	walked.Block = WalkLowered(pkg, ctx, h.Block, t)
	cp := *call
	if cp.ErrorHandler == h {
		cp.ErrorHandler = &walked
	}
	if cp.ResolvedHandler == h {
		cp.ResolvedHandler = &walked
	}
	return &cp, true
}

// walkCallLambdas rewrites every callback a call hands over, answering a copy
// and whether anything moved. Copied rather than rewritten in place for the
// reason walkComponentProps gives: walking one body twice nests the
// translation inside itself.
func walkCallLambdas(pkg *ir.Package, ctx context.Context, call *ir.Call, t IntrinsicTranslator) (*ir.Call, bool) {
	if call == nil {
		return call, false
	}
	changed := false
	args := append([]ir.CallArg(nil), call.Args...)
	for i := range args {
		if v, moved := walkExprLambdas(pkg, ctx, args[i].Value, t); moved {
			args[i].Value = v
			changed = true
		}
	}
	// A lambda called where it is written, `func(b int) { … }(x)`, is how a
	// handler runs where an event is fired from inside a value.
	callee, movedCallee := walkExprLambdas(pkg, ctx, call.Callee, t)
	if !changed && !movedCallee {
		return call, false
	}
	cp := *call
	cp.Args = args
	if movedCallee {
		cp.Callee = callee
	}
	return &cp, true
}

// walkExprLambdas walks the body of a lambda an expression *is*, or of any
// callback a call inside it hands over. It stops at the outermost lambda,
// because WalkLowered on its block reaches whatever is nested below.
func walkExprLambdas(pkg *ir.Package, ctx context.Context, e ir.Expr, t IntrinsicTranslator) (ir.Expr, bool) {
	switch x := e.(type) {
	case *ir.Lambda:
		if walked := walkHandlerBody(pkg, ctx, x, t); walked != e {
			return walked, true
		}
	case *ir.Call:
		if call, changed := walkCallLambdas(pkg, ctx, x, t); changed {
			return call, true
		}
	case *ir.ListLit:
		// A list of callbacks is one call argument, which is what go.select's
		// arms are. Without this the widget writes inside a select arm reach
		// the emitter untranslated -- a bare `__n0.Text =` rather than the
		// platform's setter, which is not a field any Fyne widget has.
		changed := false
		elems := append([]ir.Expr(nil), x.Elems...)
		for i := range elems {
			if v, moved := walkExprLambdas(pkg, ctx, elems[i], t); moved {
				elems[i] = v
				changed = true
			}
		}
		if changed {
			cp := *x
			cp.Elems = elems
			return &cp, true
		}
	case *ir.StructLit:
		// A record holding its own callback -- `Entry{click = func() { … }}`
		// -- is how a value hands over the handler that belongs to it.
		changed := false
		fields := append([]ir.FieldInit(nil), x.Fields...)
		for i := range fields {
			if v, moved := walkExprLambdas(pkg, ctx, fields[i].Value, t); moved {
				fields[i].Value = v
				changed = true
			}
		}
		if changed {
			cp := *x
			cp.Fields = fields
			return &cp, true
		}
	case *ir.Spread:
		// A data slot's list spreads what an `if` or a `for` among its records
		// built, each a record holding the call site's handlers.
		if v, moved := walkExprLambdas(pkg, ctx, x.Operand, t); moved {
			cp := *x
			cp.Operand = v
			return &cp, true
		}
	case *ir.Ternary:
		then, movedThen := walkExprLambdas(pkg, ctx, x.Then, t)
		els, movedElse := walkExprLambdas(pkg, ctx, x.Else, t)
		if movedThen || movedElse {
			cp := *x
			cp.Then, cp.Else = then, els
			return &cp, true
		}
	case *ir.MatchExpr:
		changed := false
		arms := make([]*ir.MatchArm, len(x.Arms))
		for i, arm := range x.Arms {
			a := *arm
			if v, moved := walkExprLambdas(pkg, ctx, arm.Value, t); moved {
				a.Value, changed = v, true
			}
			arms[i] = &a
		}
		if changed {
			cp := *x
			cp.Arms = arms
			return &cp, true
		}
	case *ir.Conversion:
		if v, moved := walkExprLambdas(pkg, ctx, x.Operand, t); moved {
			cp := *x
			cp.Operand = v
			return &cp, true
		}
	case *ir.CConvert:
		if v, moved := walkExprLambdas(pkg, ctx, x.Operand, t); moved {
			cp := *x
			cp.Operand = v
			return &cp, true
		}
	case *ir.Binary:
		left, movedLeft := walkExprLambdas(pkg, ctx, x.Left, t)
		right, movedRight := walkExprLambdas(pkg, ctx, x.Right, t)
		if movedLeft || movedRight {
			cp := *x
			cp.Left, cp.Right = left, right
			return &cp, true
		}
	case *ir.Unary:
		if v, moved := walkExprLambdas(pkg, ctx, x.Operand, t); moved {
			cp := *x
			cp.Operand = v
			return &cp, true
		}
	case *ir.Select:
		if v, moved := walkExprLambdas(pkg, ctx, x.Operand, t); moved {
			cp := *x
			cp.Operand = v
			return &cp, true
		}
	case *ir.Index:
		if v, moved := walkExprLambdas(pkg, ctx, x.Operand, t); moved {
			cp := *x
			cp.Operand = v
			return &cp, true
		}
	case *ir.MapLitIR:
		changed := false
		entries := append([]ir.MapEntry(nil), x.Entries...)
		for i := range entries {
			if v, moved := walkExprLambdas(pkg, ctx, entries[i].Value, t); moved {
				entries[i].Value = v
				changed = true
			}
		}
		if changed {
			cp := *x
			cp.Entries = entries
			return &cp, true
		}
	}
	return e, false
}

// walkHandlerBody rewrites an inline handler's body through the same
// translator as any other statement block, and returns the handler unchanged
// when it is not one. A handler attached as a closure -- how one reading a
// loop variable has to be attached -- sits inside an expression, which the
// statement walk does not otherwise enter.
func walkHandlerBody(pkg *ir.Package, ctx context.Context, handler ir.Expr, t IntrinsicTranslator) ir.Expr {
	lam, ok := handler.(*ir.Lambda)
	if !ok || lam.Func == nil {
		return handler
	}
	cp := *lam
	fn := *lam.Func
	fn.Block = WalkLowered(pkg, ctx, lam.Func.Block, t)
	cp.Func = &fn
	return &cp
}

// walkComponentProps rewrites every handler an instantiation hands over in its
// props struct, and answers with the call to emit.
//
// A prop is where a handler crosses into an instance -- an event the call site
// subscribed to is a func-typed prop, and its lambda is a field of the struct
// the create call carries. That is two levels below an argument, so the walk
// reached it neither as a statement nor as a bare arg, and the body went to the
// language backend raw: a write to a widget the enclosing Model owns kept its
// IR shape, naming the field as a bare local the render function does not
// declare. On the Go platforms that is a file which does not compile.
//
// The call is copied rather than rewritten in place: it is the same node the
// reuse branch's UpdateComponent aliases, and walking one body twice would
// nest the translation inside itself.
func walkComponentProps(pkg *ir.Package, ctx context.Context, call *ir.Call, t IntrinsicTranslator) *ir.Call {
	if call == nil || len(call.Args) < 2 {
		return call
	}
	lit, ok := call.Args[1].Value.(*ir.StructLit)
	if !ok {
		return call
	}
	fields := make([]ir.FieldInit, len(lit.Fields))
	copy(fields, lit.Fields)
	changed := false
	for i := range fields {
		if w := walkHandlerBody(pkg, ctx, fields[i].Value, t); w != fields[i].Value {
			fields[i].Value = w
			changed = true
		}
	}
	if !changed {
		return call
	}
	litCopy := *lit
	litCopy.Fields = fields
	args := make([]ir.CallArg, len(call.Args))
	copy(args, call.Args)
	args[1].Value = &litCopy
	callCopy := *call
	callCopy.Args = args
	return &callCopy
}

// resolveSlotVar returns the *ir.Var pointed to by a Synthesized slot
// ident. The lower pass historically left Sym unset on synthesized
// slot idents; when that's the case we synthesize a Var carrying the
// ident's Name/Type so the translator still has the data it needs.
// resolveSlotVar returns the slot accumulator id names, or nil when it names
// something else.
//
// The name is what decides, not the Sym: a `list.push` onto a synthesized var
// is not necessarily a slot append. An instance registry is a synthesized list
// of the same shape pushed to in the same loop, and taking it for a slot
// emitted its reconcile as `m.__inst0_next = append(...)` -- a field of the
// Model, against a local the same function had just declared.
func resolveSlotVar(pkg *ir.Package, id *ir.Ident) *ir.Var {
	if !ir.IsSlotVarName(id.Name) {
		return nil
	}
	if v, ok := id.Sym.In(pkg).(*ir.Var); ok {
		return v
	}
	if id.Synthesized {
		return &ir.Var{Name: id.Name, Type: id.Type, Synthesized: true}
	}
	return nil
}

func isLowerIntrinsic(pkg *ir.Package, call *ir.Call, name string) bool {
	return call != nil && call.Func.In(pkg) != nil && call.Func.In(pkg).Intrinsic == name
}

func extractStringLit(e ir.Expr) (string, bool) {
	if l, ok := e.(*ir.Literal); ok && l.Type == ir.TypString {
		return l.Value, true
	}
	return "", false
}

func identName(e ir.Expr) string {
	if id, ok := e.(*ir.Ident); ok {
		return id.Name
	}
	return ""
}
