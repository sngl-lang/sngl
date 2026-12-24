package ir

import (
	"slices"

	"duckfam.us/sngl/ast"
)

// Expr is a type-checked expression node. Every Expr carries its resolved
// type. Concrete types have an AST field for source positions.
type Expr interface {
	Node
	exprNode()
	ExprType() *Type
}

// Literal is a constant value: int, float, string, bool, null, color, unit.
type Literal struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.LiteralExpr
	Type   *Type
	// Value is what the literal stands for, not how it was written: a string
	// carries its decoded content, and AST.Raw the spelling it was decoded
	// from. A number carries its digits, which are the same either way.
	Value  string
	Suffix string // unit suffix ("px") if unit; empty otherwise
}

// Ident is a resolved identifier reference.
type Ident struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen       bool `json:"-"`
	AST          *ast.IdentExpr
	Type         *Type
	Name         string      // original identifier name from source
	Sym          Ref[Symbol] // resolved: *Var, *Func, *Param, *LoopVar, etc.
	Member       string      // non-empty for bare enum member ("active" → Status.active)
	IsElementRef bool        // true when from #id syntax (ElementRefExpr)
	// Qualifier is the import a member of another package was named through:
	// `math.pi` is the Ident of pi qualified by math. A namespace is not a
	// value, so it is never an operand; SelAST is the select it was written
	// as, which is where its position is. An enum member read through its
	// type, `Status.active`, has a SelAST and no Qualifier.
	Qualifier *Namespace      `json:",omitempty"`
	SelAST    *ast.SelectExpr `json:"-"`
	// Synthesized marks Idents emitted by a lowering pass for refs to
	// pass-introduced Vars or Funcs (e.g. __slot<N>, __renderSlot<N>,
	// __n<N> widget refs). Codegen consumers use this to distinguish
	// pass-synthesized refs from user-named identifiers without string
	// prefix matching.
	Synthesized bool `json:"-"`
}

// Binary is a binary operation.
type Binary struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool            `json:"-"`
	AST    *ast.BinaryExpr // nil for synthetic (desugared interpolation)
	Type   *Type
	Op     ast.BinaryOp
	Left   Expr
	Right  Expr
}

// Unary is a unary operation.
type Unary struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.UnaryExpr
	Type    *Type
	Op      ast.UnaryOp
	Operand Expr
}

// Ternary is a conditional expression: cond ? then : else.
type Ternary struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.TernaryExpr
	Type   *Type
	Cond   Expr
	Then   Expr
	Else   Expr
}

// Call is a resolved function or method call.
//   - Plain function: Func set, Receiver nil
//   - Type-attached method (string.upper, list.push, etc.): Func set with
//     Func.Receiver != "", Receiver nil. The receiver value is Args[0]; both
//     "x.upper()" and "string.upper(x)" normalize to this shape.
//   - Qualified call (ns.foo, html.div): Func optionally set, Qualifier set to
//     the namespace it was named through, Receiver nil. A namespace is not a
//     value, so it is never an operand.
//   - Host call on a value (a node handle, a host package alias a codegen
//     synthesizes): Receiver set.
type Call struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen   bool `json:"-"`
	AST      *ast.CallExpr
	Type     *Type      // return type
	Func     Ref[*Func] // resolved function (nil for unresolved/dynamic)
	Callee   Expr       // callee expression when Func is nil (e.g. func-typed var)
	Receiver Expr       // non-nil only for component/element-ref/host calls
	// Qualifier is the import the callee was named through, `math.sqrt(x)`.
	Qualifier *Namespace `json:",omitempty"`
	Args      []CallArg  // resolved arguments (for type-methods, Args[0] is the receiver)
	// Detached says the call starts its callee and does not wait for it: the
	// caller goes on while an async callee waits, and reads no answer. So the
	// call colors nothing async, and a language that awaits writes it
	// without. The effect lowering makes its calls of a bracket's handlers
	// detached, since a lifetime begins when its mount starts, and a settle
	// waiting on one request would hold every other bracket with it.
	Detached bool `json:",omitempty"`
	// ReceiverArg says Args[0] is the value the method was called on, which
	// its parameters do not list: a method whose receiver is implicit, as a
	// `sngl:` one's and one on a generic type's are. ir.Convert prints such a
	// call in the form it was written, `xs.map(f)`, since `list.map(xs, f)`
	// would hand xs to the first parameter.
	ReceiverArg bool `json:",omitempty"`
	// TypeArgs are the type arguments the call site wrote, `first[int](xs)`.
	// What they bind is already in Type and the arguments' types; they are
	// kept so the call prints back as written.
	TypeArgs []*Type `json:",omitempty"`

	// Event is the event name when this call is an element-ref event
	// trigger (`c.inc.click()`), set by the checker after resolving the
	// field to a declared event on the addressed component. Empty for
	// ordinary method/function calls.
	Event string

	// Error handling. These are set by the checker + effect analysis.
	// ErrorHandler is an inline `@error(e) { ... }` attached to this call
	// site. ResolvedHandler is the handler this call's errors route to —
	// either ErrorHandler (per-call), or the nearest enclosing
	// errorBoundary, or the enclosing window's @error. Mode selects the
	// callsite lowering form.
	ErrorHandler    *Func
	ResolvedHandler *Func
	ErrorMode       ErrorMode
}

// QualifiedName is "ns.member" for a call named through an import, read off
// what the call site wrote, and "" for any other call. A member a wildcard
// answers to has no declaration to name it, so the source is the only place
// its name is.
func (c *Call) QualifiedName() string {
	if c == nil || c.Qualifier == nil {
		return ""
	}
	if c.Func.Raw != nil {
		return c.Qualifier.Name + "." + c.Func.Raw.Name
	}
	if c.AST != nil {
		if sel, ok := c.AST.Func.(*ast.SelectExpr); ok {
			return c.Qualifier.Name + "." + sel.Field
		}
	}
	return ""
}

// ParamFor is the parameter c's argument i is for: the one its name picks
// where it is named, otherwise the one at its position aligned from the end,
// since a native in the receiver-first shape is called with the receiver as
// argument zero, which no parameter declares. Nil where no parameter answers.
// The parameter is one of the callee's as v holds it.
func (c *Call) ParamFor(v View, i int) *Param {
	if c == nil || c.Func.In(v) == nil || i < 0 || i >= len(c.Args) {
		return nil
	}
	params := c.Func.In(v).Params
	if name := c.Args[i].Name; name != "" {
		for _, p := range params {
			if p.Name == name {
				return p
			}
		}
		return nil
	}
	j := i - (len(c.Args) - len(params))
	if j < 0 || j >= len(params) {
		return nil
	}
	return params[j]
}

// ErrorMode describes how a fallible call's error is lowered at the callsite.
type ErrorMode int

const (
	// ErrorNone means the call cannot raise — no wrapping needed.
	ErrorNone ErrorMode = iota
	// ErrorPerCall means an inline @error handler absorbs the error and
	// execution continues after the handler body.
	ErrorPerCall
	// ErrorBubble means the enclosing function is itself fallible; the
	// error bubbles up its return channel unchanged.
	ErrorBubble
	// ErrorInvokeAndTerminate means a boundary or window handler was
	// resolved as the target; codegen invokes that handler and terminates
	// the current event-handler scope.
	ErrorInvokeAndTerminate
	// ErrorPropagateNative means no handler is reachable — codegen emits
	// the target language's native throw (panic / throw).
	ErrorPropagateNative
	// ErrorRender means a call a view's own expression makes -- a prop's
	// value, a loop's list, a condition -- whose raise the boundary or
	// window around it resolves: that handler runs, the call is its type's
	// zero value, and the render goes on. With no ResolvedHandler, its
	// component has no boundary, and the tree it renders in answers:
	// lower's passErrorScope, or the interpreter's raise frames. lower's
	// passRenderCatch turns each into a caught call, or a native one where
	// nothing answers, so no language sees this mode.
	ErrorRender
)

// CatchingHandler is the handler a raise leaving this call is caught by at
// the call site, or nil where it leaves the call site uncaught.
func CatchingHandler(call *Call) *Func {
	switch call.ErrorMode {
	case ErrorPerCall:
		return call.ErrorHandler
	case ErrorInvokeAndTerminate, ErrorRender:
		return call.ResolvedHandler
	}
	return nil
}

// BlockReturns reports whether a `return` in stmts leaves this block's own
// function, which a lambda body's does not.
func BlockReturns(stmts []Stmt) bool {
	for _, s := range stmts {
		switch x := s.(type) {
		case *Return:
			return true
		case *If:
			if BlockReturns(x.Body) || BlockReturns(x.Else) {
				return true
			}
		case *For:
			if BlockReturns(x.Body) || BlockReturns(x.Else) {
				return true
			}
		case *Match:
			for _, arm := range x.Arms {
				if BlockReturns(arm.Body) {
					return true
				}
			}
		}
	}
	return false
}

// CallArg is a resolved argument in a function call.
// NamePos records the source position of the Name identifier for named
// args (zero for positional).
type CallArg struct {
	Name    string // empty for positional
	NamePos ast.Pos
	Value   Expr
}

// Conversion is a builtin type coercion: int(x), float(x), string(x), bool(x).
type Conversion struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.CallExpr
	Type    *Type // target type
	Operand Expr
}

// Select is a resolved field or member access.
type Select struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.SelectExpr
	Type    *Type
	Operand Expr
	Field   string
	// Ref is set when Field names a `#id` written in the body of the component
	// Operand is, and says how many nodes the read names. Type already says
	// so; this is what tells an evaluator the value is a node lookup rather
	// than a member.
	Ref RefCount `json:",omitempty"`
	// Populated says Field names a node written in a slot population of the
	// node Via reads -- `c.card.title`, through `card` -- rather than one in
	// the body of the component Operand is an instance of. Operand is still
	// the owner, `c`, which is the reach a compiled target answers; Via is
	// which instance of the populated node, which only an evaluator asks. Via is
	// also set on a read of a boundary's fallback, which is not Populated, so
	// the read prints back as written.
	Populated bool `json:",omitempty"`
	Via       Expr `json:",omitempty"`
	// Spread is nonzero on a field read a spread argument expanded to, one id
	// per site, when its operand is not a plain path and so must be evaluated
	// once for all of them (StatementSpreads).
	Spread int
}

// RefCount is how many nodes an element ref names, which its position
// decides: the wrappers around one node, outermost first, ending in `1` --
// `l` for each loop or list slot the node is reached through, `o` for a
// conditional or option slot. Nested loops are a list of lists, so an index
// names the iteration it would in the loops. RefNone is no ref at all.
type RefCount string

const (
	RefNone RefCount = ""
	RefOne  RefCount = "1"
)

// RefOption and RefList are the wrappers a RefCount is spelled with.
const (
	RefOption byte = 'o'
	RefList   byte = 'l'
)

// Inside is k with w wrapped around the node, inside every wrapper k has. An
// option inside an option says nothing more, and one directly around a list
// says nothing an empty list does not; an option inside a list stays, so the
// list keeps one entry per iteration.
func (k RefCount) Inside(w byte) RefCount {
	wraps := string(k[:len(k)-1])
	if n := len(wraps); n > 0 && wraps[n-1] == RefOption {
		if w == RefOption {
			return k
		}
		wraps = wraps[:n-1]
	}
	return RefCount(wraps + string(w) + "1")
}

// Wrap is t as a read with this count types it, each list built by listOf:
// the list a check builds is its own library's.
func (k RefCount) Wrap(t *Type, listOf func(*Type) *Type) *Type {
	for i := len(k) - 2; i >= 0; i-- {
		switch k[i] {
		case RefOption:
			t = OptionOf(t)
		case RefList:
			t = listOf(t)
		}
	}
	return t
}

// InsideSlot is k for what fills slot of host, which renders as often as host
// inserts it.
func (k RefCount) InsideSlot(host *Component, slot *SlotDecl) RefCount {
	switch host.InsertsOf(slot) {
	case InsertOptional:
		return k.Inside(RefOption)
	case InsertMany:
		return k.Inside(RefList)
	}
	return k
}

// RefIn is the first node in a checked body that match picks, and the count a
// read of it off an instance of the body's component names; RefNone where
// match picks none. A slot population's nodes are its own, and not searched.
func RefIn(stmts []Stmt, match func(*NodeInst) bool) (*NodeInst, RefCount) {
	var walk func(stmts []Stmt, k RefCount) (*NodeInst, RefCount)
	walk = func(stmts []Stmt, k RefCount) (*NodeInst, RefCount) {
		for _, st := range stmts {
			var n *NodeInst
			var at RefCount
			switch x := st.(type) {
			case *NodeInst:
				if match(x) {
					return x, k
				}
				inner := k
				if x.Component.Raw != nil {
					if rest := x.Component.Raw.RestSlot(); rest != nil {
						inner = k.InsideSlot(x.Component.Raw, rest)
					}
				}
				n, at = walk(x.Children, inner)
			case *SlotInst:
				n, at = walk(x.Children, k.Inside(RefOption))
			case *If:
				if n, at = walk(x.Body, k.Inside(RefOption)); n == nil {
					n, at = walk(x.Else, k.Inside(RefOption))
				}
			case *Match:
				for _, arm := range x.Arms {
					if n, at = walk(arm.Body, k.Inside(RefOption)); n != nil {
						break
					}
				}
			case *For:
				if n, at = walk(x.Body, k.Inside(RefList)); n == nil {
					n, at = walk(x.Else, k.Inside(RefOption))
				}
			case *ErrorBoundary:
				inner := k
				if len(x.Failed) > 0 {
					inner = k.Inside(RefOption)
				}
				n, at = walk(x.Children, inner)
			case *ContextProvider:
				n, at = walk(x.Children, k)
			}
			if n != nil {
				return n, at
			}
		}
		return nil, RefNone
	}
	return walk(stmts, RefOne)
}

// Index is a resolved index operation: operand[index].
type Index struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.IndexExpr
	Type    *Type
	Operand Expr
	Idx     Expr
	// LoopElem says this is the element an `&` loop stands on, which is in
	// the list wherever the loop's body is rendered.
	LoopElem bool `json:",omitempty"`
}

// StructLit is a resolved struct literal. Fields are the ones the program
// wrote, in the order written: a field the literal leaves out is not in it,
// and holds what Field answers for it. A reader asking a field's value asks
// Field, and one spelling the whole value asks EachField, so nothing reads a
// field's presence and nothing writes the omitted ones into the IR.
type StructLit struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.StructExpr
	Type   *Type
	Def    Ref[*StructDef] // resolved struct definition (nil if anonymous/unresolved)
	Fields []FieldInit
}

// Field is what lit holds in the field named name: the value it writes, else
// the field's declared default, else its type's zero (FieldZero). nil where
// the literal does not say: a spread after the last write of name may write
// it, a host's own struct holds what the host gives a field left out, and a
// field typed by a type parameter nothing binds has no zero.
func (lit *StructLit) Field(name string) Expr {
	for _, f := range slices.Backward(lit.Fields) {
		if f.Spread {
			return nil
		}
		if f.Name == name {
			return f.Value
		}
	}
	d := lit.LeftOut(name)
	if d == nil {
		return nil
	}
	return fieldRead(lit.Type, d)
}

// LeftOut is the declaration of the field named name, whose default a literal
// not writing it holds: nil where Field would not say.
func (lit *StructLit) LeftOut(name string) *StructField {
	if !lit.declared() {
		return nil
	}
	return FieldNamed(lit.Def.Raw.Fields, name)
}

// EachField calls fn with every field lit holds, in its declaration's order,
// each as Field answers it: what a backend spells where a host has no default
// of the declaration's own. A literal holding a spread, of no declaration or
// of a host's own struct is handed over as written.
func (lit *StructLit) EachField(fn func(FieldInit)) { lit.eachField(fieldRead, fn) }

// LookFields is EachField for a caller that keeps no value it is handed: the
// null of an option left out is one node, shared, and names no option.
func (lit *StructLit) LookFields(fn func(FieldInit)) { lit.eachField(FieldZero, fn) }

func (lit *StructLit) eachField(zero func(*Type, *StructField) Expr, fn func(FieldInit)) {
	if !lit.declared() || slices.ContainsFunc(lit.Fields, func(f FieldInit) bool { return f.Spread }) {
		for _, f := range lit.Fields {
			fn(f)
		}
		return
	}
	for _, d := range lit.Def.Raw.Fields {
		if i := slices.IndexFunc(lit.Fields, func(f FieldInit) bool { return f.Name == d.Name }); i >= 0 {
			fn(lit.Fields[i])
			continue
		}
		if v := zero(lit.Type, d); v != nil {
			fn(FieldInit{Name: d.Name, Value: v})
		}
	}
	// A field the declaration does not name, which the checker reported.
	for _, f := range lit.Fields {
		if FieldNamed(lit.Def.Raw.Fields, f.Name) == nil {
			fn(f)
		}
	}
}

// HoldsOmitted reports whether f, a field of lit, holds what lit would hold
// with f left out, so that a literal spelled from a value need not write it.
//
// Not where the declaration's default is unfolded (DefaultFolded): what lit
// would hold is the same, but a backend spells a field left out from the
// declaration, and could not spell that one.
func (lit *StructLit) HoldsOmitted(f FieldInit) bool {
	if f.Spread || !lit.declared() {
		return false
	}
	d := FieldNamed(lit.Def.Raw.Fields, f.Name)
	return d != nil && d.DefaultFolded() && SameConstant(f.Value, FieldZero(lit.Type, d))
}

// HoldsNull reports whether lit holds null in the field named name where it
// leaves it out (HoldsOmitted).
func (lit *StructLit) HoldsNull(name string) bool {
	return lit.HoldsOmitted(FieldInit{Name: name, Value: sharedNull})
}

// declared reports whether lit's declaration says what a field it leaves out
// holds: not a host's own struct, whose host does.
func (lit *StructLit) declared() bool {
	return lit.Def.Raw != nil && (lit.Def.Raw.Foreign.Name == "" || lit.Def.Raw.Foreign.Marked)
}

// FieldInit is a field in a struct literal. NamePos records the source
// position of the Name identifier (zero for spread or synthesized).
type FieldInit struct {
	Name    string // empty for spread
	NamePos ast.Pos
	Value   Expr
	Spread  bool
}

// ListLit is a resolved list literal.
type ListLit struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.ListExpr
	Type   *Type
	Elems  []Expr
	// From is the function a fold took the list from the answer of.
	From string `json:"-"`
}

// MapEntry is one key-value pair in a MapLitIR.
type MapEntry struct {
	Key   Expr
	Value Expr
}

// MapLitIR is a resolved map literal.
type MapLitIR struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.MapLit
	Type    *Type
	Entries []MapEntry
}

// Spread is a spread operation: ...expr.
type Spread struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.SpreadExpr
	Type    *Type
	Operand Expr
}

// Lambda is a resolved function literal / closure.
type Lambda struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.LambdaExpr
	Type   *Type
	Func   *Func // resolved params, return type, checked body
}

// Closure is a lifted lambda: a top-level Func plus a captured-state struct
// literal. NoLambda emits Closures in place of every Lambda. Codegen for
// closure-supporting target languages never sees a Closure (their cap is
// off); closure-free targets translate Closure into a (state, fn-ref) pair.
type Closure struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool            `json:"-"`
	AST    *ast.LambdaExpr // original lambda position; nil for synthesized handler lifts
	Type   *Type           // user-visible TypeFunc — without the synthesized leading state param
	Func   Ref[*Func]      // lifted top-level Func; first Param is the state struct
	State  *StructLit      // captured-state struct construction at this site
}

// --- Expr interface implementations ---

func (*Literal) exprNode()    {}
func (*Ident) exprNode()      {}
func (*Binary) exprNode()     {}
func (*Unary) exprNode()      {}
func (*Ternary) exprNode()    {}
func (*Call) exprNode()       {}
func (*Conversion) exprNode() {}
func (*Select) exprNode()     {}
func (*Index) exprNode()      {}
func (*StructLit) exprNode()  {}
func (*ListLit) exprNode()    {}
func (*MapLitIR) exprNode()   {}
func (*Spread) exprNode()     {}
func (*Lambda) exprNode()     {}
func (*Closure) exprNode()    {}

func (x *Literal) ExprType() *Type    { return x.Type }
func (x *Ident) ExprType() *Type      { return x.Type }
func (x *Binary) ExprType() *Type     { return x.Type }
func (x *Unary) ExprType() *Type      { return x.Type }
func (x *Ternary) ExprType() *Type    { return x.Type }
func (x *Call) ExprType() *Type       { return x.Type }
func (x *Conversion) ExprType() *Type { return x.Type }
func (x *Select) ExprType() *Type     { return x.Type }
func (x *Index) ExprType() *Type      { return x.Type }
func (x *StructLit) ExprType() *Type  { return x.Type }
func (x *ListLit) ExprType() *Type    { return x.Type }
func (x *MapLitIR) ExprType() *Type   { return x.Type }
func (x *Spread) ExprType() *Type     { return x.Type }
func (x *Lambda) ExprType() *Type     { return x.Type }
func (x *Closure) ExprType() *Type    { return x.Type }

// IsConst reports whether e can, in principle, be evaluated at compile time.
// This mirrors the optimizer's isConstExpr but without evalCtx: loop vars and
// native-import purity are not considered const here, since those determinations
// belong to later phases. Suitable for check-time assertions like const(expr).
func IsConst(e Expr) bool { return IsConstIn(e, nil) }

// IsConstIn is IsConst where loop says which loop variables are constants too:
// the caller's to say, as one is a constant only to what reads the loop an
// iteration at a time. A nil loop says none is.
func IsConstIn(e Expr, loop func(*LoopVar) bool) bool {
	if e == nil {
		return false
	}
	switch x := e.(type) {
	case *Literal:
		return true
	case *Ident:
		// A bare enum member (e.g. `active` resolving to `Status.active`) is a
		// compile-time constant; it carries Member but no resolved Sym.
		if x.Member != "" {
			return true
		}
		if v, ok := x.Sym.Raw.(*Var); ok && v.IsConst {
			return true
		}
		// A build-target node read as a value is its name.
		if _, _, ok := TargetNode(x.Sym.Raw); ok {
			return true
		}
		if _, ok := x.Sym.Raw.(*EnumDef); ok {
			return true
		}
		if _, ok := x.Sym.Raw.(*StructDef); ok {
			return true
		}
		// A const parameter is constant at every call site, so a read of it
		// is a compile-time value wherever the body is evaluated.
		if p, ok := x.Sym.Raw.(*Param); ok && p.Const {
			return true
		}
		if v, ok := x.Sym.Raw.(*LoopVar); ok && loop != nil {
			return loop(v)
		}
		return false
	case *Binary:
		return IsConstIn(x.Left, loop) && IsConstIn(x.Right, loop)
	case *Unary:
		// Reference operations (&x, *p) are never const: storage may be
		// mutated through aliases, and `&` of a literal is not legal.
		if x.Op == ast.UnaryAddr || x.Op == ast.UnaryDeref {
			return false
		}
		return IsConstIn(x.Operand, loop)
	case *Ternary:
		return IsConstIn(x.Cond, loop) && IsConstIn(x.Then, loop) && IsConstIn(x.Else, loop)
	case *MatchExpr:
		if x.Subject != nil && !IsConstIn(x.Subject, loop) {
			return false
		}
		for _, arm := range x.Arms {
			if !IsConstIn(arm.Value, loop) {
				return false
			}
			for _, p := range arm.Patterns {
				if !IsConstIn(p, loop) {
					return false
				}
			}
		}
		return true
	case *Call:
		for _, a := range x.Args {
			if !IsConstIn(a.Value, loop) {
				return false
			}
		}
		if x.Receiver != nil && !IsConstIn(x.Receiver, loop) {
			return false
		}
		// Declared, not inferred: a call is a compile-time value because the
		// callee says it is one, and a caller may rely on that. Inferred
		// Purity drives the optimizer and promises nothing.
		return x.Func.Raw != nil && x.Func.Raw.Const
	case *Conversion:
		return IsConstIn(x.Operand, loop)
	case *CConvert:
		return IsConstIn(x.Operand, loop)
	case *Select:
		return IsConstIn(x.Operand, loop)
	case *Index:
		return IsConstIn(x.Operand, loop) && IsConstIn(x.Idx, loop)
	case *ListLit:
		for _, el := range x.Elems {
			if !IsConstIn(el, loop) {
				return false
			}
		}
		return true
	case *MapLitIR:
		for _, en := range x.Entries {
			if !IsConstIn(en.Key, loop) || !IsConstIn(en.Value, loop) {
				return false
			}
		}
		return true
	case *StructLit:
		for _, f := range x.Fields {
			if !IsConstIn(f.Value, loop) {
				return false
			}
		}
		return true
	case *Spread:
		return IsConstIn(x.Operand, loop)
	}
	return false
}
