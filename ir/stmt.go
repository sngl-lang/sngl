package ir

import (
	"iter"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
)

// --- IR statement types ---
//
// These capture type-checked statements so codegen never needs to
// disambiguate ast.VisualNode (component? function? element?) itself.

// Stmt is a type-checked statement node.
type Stmt interface {
	Node
	stmtNode()
}

// SlotNames is the names in slots, sorted: the order every pass visits a
// node's slot content in, since a pass that numbers what it finds must find it
// in one order twice and Go's map order is not one. Nearly every node has no
// named slot, and slices.Sorted(maps.Keys(m)) allocates its iterators even
// then -- once per node per pass, which was one allocation in thirteen of a
// build -- so the empty case returns without allocating.
func SlotNames(slots map[string]*SlotContent) []string {
	if len(slots) == 0 {
		return nil
	}
	names := make([]string, 0, len(slots))
	for name := range slots {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// NodeInst is a resolved component or platform-element instantiation.
// Component is non-nil when instantiating a user-defined component.
type NodeInst struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool     `json:"-"`
	AST    ast.Stmt // original *ast.VisualNode (or *ast.CallStmt for Foo() that's a component)
	// WrittenTypeArgs are the type arguments the node was written with,
	// `tagged[int](v=1)`, kept so the node prints back as written: TypeArgs
	// is what they and the props bound.
	WrittenTypeArgs []*Type `json:",omitempty"`
	// Site is the node a program wrote that this one stands for, where a
	// platform override's body was substituted for it: AST is then the
	// override's node, in the platform package, and a diagnostic about what
	// the program wrote belongs at Site. Nil for a node written where it
	// stands. NodePos reads it.
	Site ast.Stmt `json:"-"`
	// Instances are the `#id`s of the component instances whose spliced bodies
	// this node is a root of, outermost first, each rendered exactly where the
	// node is: what a test's null test of one asks, on a target that splices
	// it. A splice of this node hands them on to the roots of its own body.
	Instances []string `json:",omitempty"`
	// Crosses is `#[tree.crosses]` on this placement: the node may stand
	// where its family is not the one accepted. Only the membership check of
	// the position is lifted; the node's own body, slots and children are
	// held to their families as ever.
	Crosses   bool            `json:",omitempty"`
	Name      string          // resolved element/component name
	Component Ref[*Component] // non-nil for user component; nil for platform element
	// Props are the arguments the node was given, positional and named: the
	// values of its component's props, read through ValueProps, and what it
	// handles its events with, read through Handlers. The two share names,
	// since a two-way prop's report is an event of the prop's own name.
	Props    []Arg
	Children []Stmt // type-checked body
	// Slots is the content supplied per named slot; Children go to the rest
	// slot.
	Slots map[string]*SlotContent `json:",omitempty"`
	ID    string                  // #id binding
	// Handle is the binding that `ID` declared, when a program wrote one.
	//
	// The link exists because `ID` is a *name* and the checker distinguishes
	// handles by *symbol*: `declareNodeIDs` runs per body, so two unrelated
	// components each writing `#bar` declare two vars, while two spliced copies
	// of one body share theirs. Nothing else in the IR can tell those apart,
	// and the difference is what separates an id collision the inliner renames
	// from a read that cannot say which copy it meant.
	//
	// Not serialized: it points back into the symbol graph, and a reparse of a
	// printed tree re-declares the handle from the `#id` it prints.
	Handle *Var `json:"-"`
	// Wraps is, on the node lower's passImplicitState puts in a node's place,
	// the handle of the node its wrapper renders: the call site's handle,
	// which moved into the wrapper's body with the node. It says the handle is
	// the call site's component's still, so a splice of that component gives
	// its copy a handle of its own here, and the wrapper's splice gives the
	// node the same one.
	Wraps *Var `json:"-"`
	// Key is the copy a component built at run time under a loop is kept by,
	// where the loop tells its copies apart by identity
	// (lower.keyLoopInstances); nil keeps it by position.
	Key Expr
	// TypeArgs is what the call site bound the component's type parameters
	// to, in declaration order, where it is generic: a handle to the node
	// carries them, a generic family's slot reads them off its children, and
	// Events types a handler's parameters by them.
	TypeArgs []*Type `json:"-"`
	Ref      Expr    // ref binding (nil if none)

	// Params is the params cell of a nav.page: the parameter its content's
	// population binds, one struct value holding what the page is shown with,
	// typed by the `params` prop the call site wrote. passNavigationHrefs puts
	// it on the page, the node a target's own primitive for the page carries
	// it onward (AttachNodeSite), and html's documentsOf moves it onto the
	// window of the document written for the page, which a route then binds
	// from the request. Nil where the content wrote no population, and so
	// asked for nothing.
	//
	// The fields are the href's `{name}` placeholders, every one of them: the
	// struct is the contract, and the path is a plain string the lowering
	// holds to it.
	//
	// The *ir.Param the population declares, like every other population's
	// binding. That a target *stores* it -- one cell filled in before the body
	// renders -- is codegen's answer and is written down there
	// (CodegenCtx.ModelState); the checker makes no distinction, having none
	// to make.
	Params *Param `json:"-"`
	// Record is the node's value as a lowering spelled it, for a node whose
	// handle reads as a value: a nav.page's record of its family's props and
	// its id (lower's passNavigationValues). Nil on every other node.
	Record Expr `json:"-"`
	// Start is a nav.stack's: the record of the page it starts at, where that
	// is a copy of a page under a `for` or an `if` and so is not written
	// anywhere one could point at, for a target that declares the stack in
	// its own code (android) rather than lowering it. Nil on every other node.
	Start Expr `json:"-"`
	// Document marks the surface a target writes its document from (lower's
	// findSurfaces, on a target whose surfaces are documents): decided once,
	// before inlining, where navigation is decided per surface, and read by
	// the target where it writes the document, so the two cannot answer
	// differently. AttachNodeSite carries it onto the primitive standing for
	// the node.
	Document bool `json:",omitempty"`
	// Enter marks a synthesized `effect` whose @mount is run where the node
	// stands, each time its position is taken, ahead of every other bracket
	// of its scope (lower's passEffect): the restart of an instance a target
	// splices rather than builds (InlineComponents).
	Enter bool `json:",omitempty"`
}

// VisualNode is the source node n was built from, or nil where it was
// synthesized or came from a call statement.
//
// NodeInst.AST is the interface because `Foo()` parses as an *ast.CallStmt and
// `Foo { }` as an *ast.VisualNode, and both are instantiations. A caller that
// knows it holds the second -- the checker reading a window's block, which the
// parser only ever produces the one way -- asks here rather than repeating the
// assertion.
func (n *NodeInst) VisualNode() *ast.VisualNode {
	if n == nil {
		return nil
	}
	vn, _ := n.AST.(*ast.VisualNode)
	return vn
}

// Prop is the value written for name, or nil if the call site did not write
// it. checkAndSplitArgs binds a positional arg to its declared name before the
// slice reaches here, so a lookup by name finds what was written positionally.
// Nil-safe on the receiver.
func (n *NodeInst) Prop(name string) Expr {
	if n == nil {
		return nil
	}
	for p := range n.ValueProps() {
		if p.Name == name {
			return p.Read()
		}
	}
	return nil
}

// PropValue is what the instance gives its component's prop p: the value the
// call site wrote, else p's declared default, else the zero of p's type, which
// is what leaving out a prop with no default means. It is nil only where the
// type has no zero (ZeroExpr). The result is shared, not cloned.
func (n *NodeInst) PropValue(p *Prop) Expr {
	if v := n.Prop(p.Name); v != nil {
		return v
	}
	if p.Default != nil {
		return p.Default
	}
	return ZeroExpr(p.Holds())
}

// Binding is what the call site bound the two-way prop name to, or nil where
// it left the prop unbound. Nil-safe on the receiver.
func (n *NodeInst) Binding(name string) Expr {
	if n == nil {
		return nil
	}
	for a := range n.ValueProps() {
		if t := a.Bound(); t != nil && a.Name == name {
			return t
		}
	}
	return nil
}

// HasBindings reports whether the call site binds any two-way prop.
func (n *NodeInst) HasBindings() bool {
	return slices.ContainsFunc(n.Props, func(a Arg) bool { return a.Bound() != nil })
}

// SlotContent is what a call site supplies for one named slot. Params are the
// caller's own names for the insertion's arguments, matched by position.
type SlotContent struct {
	// Frozen says the checked package holds it, shared by every build
	// (FreezeShared). A build's copy is not.
	Frozen bool `json:"-"`
	Params []*Param
	Body   []Stmt
}

// Arg is a property assignment in a node instantiation.
// NamePos is the source position of the Name identifier for named props
// (zero Pos for positional or when the ast.Arg lacked NamePos).
type Arg struct {
	Name    string // empty for positional
	NamePos ast.Pos
	// Event says the argument handles one of the component's events, with the
	// function literal that is its Value.
	Event bool `json:",omitempty"`
	// ByName says a handler was given as a function by name, `change=note`,
	// which it calls (Named): the event is null where that function is.
	ByName bool `json:",omitempty"`
	// Value is the checked expression: `&place` where the call site binds a
	// two-way prop, until passPropBindings makes the binding a handler.
	Value Expr
}

// Handle is the argument that gives the event name the handler fn.
func Handle(name string, fn *Func) Arg {
	return Arg{Name: name, Event: true, Value: &Lambda{Type: fn.SymType(), Func: fn}}
}

// Func is the function literal a gives, nil where it gives something else.
func (a *Arg) Func() *Func {
	if l, ok := a.Value.(*Lambda); ok {
		return l.Func
	}
	return nil
}

// Named is the function a handler given by name calls, one of the enclosing
// component's own events among them; nil where the handler was written, or
// names a declaration, which is never null.
func (a *Arg) Named() Expr {
	fn := a.Func()
	if !a.ByName || fn == nil || len(fn.Block) != 1 {
		return nil
	}
	if cs, ok := fn.Block[0].(*CallStmt); ok && cs.Call != nil {
		return cs.Call.Callee
	}
	return nil
}

// NullTestedEvent is the event e compares with null, and whether e asks that
// it was given (`change != null`) rather than left out.
func NullTestedEvent(e Expr) (event *Param, present, ok bool) {
	b, isBinary := e.(*Binary)
	if !isBinary || b.Op != ast.BinEq && b.Op != ast.BinNeq {
		return nil, false, false
	}
	x, null := b.Left, b.Right
	if IsNull(x) {
		x, null = null, x
	}
	id, isIdent := x.(*Ident)
	if !isIdent || !IsNull(null) {
		return nil, false, false
	}
	p, isParam := id.Sym.Raw.(*Param)
	if !isParam || !p.Event {
		return nil, false, false
	}
	return p, b.Op == ast.BinNeq, true
}

// WithFunc is a giving the literal fn in place of its own.
func (a Arg) WithFunc(fn *Func) Arg {
	l := *a.Value.(*Lambda)
	l.Func = fn
	a.Value = &l
	return a
}

// ValueProps is each argument that gives a prop its value.
func (n *NodeInst) ValueProps() iter.Seq[*Arg] { return n.args(false) }

// Handlers is each argument that handles an event, every one with a Func.
func (n *NodeInst) Handlers() iter.Seq[*Arg] { return n.args(true) }

func (n *NodeInst) args(event bool) iter.Seq[*Arg] {
	return func(yield func(*Arg) bool) {
		for i := range n.Props {
			if n.Props[i].Event == event && !yield(&n.Props[i]) {
				return
			}
		}
	}
}

// Handler is what n handles the event name with, or nil. Nil-safe on the
// receiver.
func (n *NodeInst) Handler(name string) *Func {
	if h := n.HandlerArg(name); h != nil {
		return h.Func()
	}
	return nil
}

// HandlerArg is the argument that handles the event name, or nil. Nil-safe on
// the receiver.
func (n *NodeInst) HandlerArg(name string) *Arg {
	if n == nil {
		return nil
	}
	for h := range n.Handlers() {
		if h.Name == name {
			return h
		}
	}
	return nil
}

// HasHandlers reports whether n handles any event.
func (n *NodeInst) HasHandlers() bool {
	for range n.Handlers() {
		return true
	}
	return false
}

// HasProp reports whether n gives the prop name a value.
func (n *NodeInst) HasProp(name string) bool { return n.PropArg(name) != nil }

// PropArg is the argument giving the prop name its value, or nil.
func (n *NodeInst) PropArg(name string) *Arg {
	for p := range n.ValueProps() {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// SetValueProps replaces the values n gives its props, leaving its handlers.
func (n *NodeInst) SetValueProps(props ...Arg) {
	for h := range n.Handlers() {
		props = append(props, *h)
	}
	n.Props = props
}

// Bind is the argument that binds a two-way prop to the place target reads.
func Bind(name string, at ast.Pos, target Expr) Arg {
	return Arg{Name: name, NamePos: at, Value: &Unary{Type: RefOf(target.ExprType()), Op: ast.UnaryAddr, Operand: target}}
}

// Bound is the place a binds a two-way prop to, or nil where a gives a value.
func (a Arg) Bound() Expr {
	if u, ok := a.Value.(*Unary); ok && u.Op == ast.UnaryAddr {
		return u.Operand
	}
	return nil
}

// Read is the value a gives its prop: what a binding's place holds, or the
// expression itself.
func (a Arg) Read() Expr {
	if t := a.Bound(); t != nil {
		return t
	}
	return a.Value
}

// UnboundProps is each two-way prop of comp that n leaves unbound.
//
// Such a prop is state of the instance: a cell that starts from the value the
// call site gave the prop -- a one-way value says where it starts, not what it
// holds -- or from the prop's default, and that the host's reports write, as
// if comp had declared a `var` for it. So a checkbox nobody binds keeps what
// it is clicked to, and a read of `box.checked` reads that cell.
func UnboundProps(comp *Component, n *NodeInst) []*Prop {
	if comp == nil {
		return nil
	}
	var out []*Prop
	for p := range comp.ValueProps() {
		if !p.TwoWay() || p.Wildcard != "" {
			continue
		}
		if n.Binding(p.Name) == nil {
			out = append(out, p)
		}
	}
	return out
}

func (*NodeInst) stmtNode() {}

// CallStmt is a void function call — definitively not a component.
type CallStmt struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool     `json:"-"`
	AST    ast.Stmt // original *ast.CallStmt or *ast.VisualNode
	Call   *Call    // resolved call expression
}

func (*CallStmt) stmtNode() {}

// SlotInst is the slot pseudo-element.
type SlotInst struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.VisualNode
	Name   string
	// Crosses is `#[tree.crosses]` on this insertion: what the slot takes may
	// stand where its family is not the one accepted (NodeInst.Crosses).
	Crosses bool `json:",omitempty"`
	// Rest mirrors the declaration's: this insertion renders the children a
	// caller wrote bare, which arrive on NodeInst.Children rather than through
	// its Slots map.
	Rest     bool   `json:",omitempty"`
	Args     []Expr `json:",omitempty"` // values passed to a scoped slot
	Children []Stmt // fallback: rendered when the caller supplies nothing
	// Slots are this insertion's populations of the slot's component entries,
	// keyed by entry name. Written in the body holding the insertion, and
	// rendered wherever the population inserts the entry.
	Slots map[string]*SlotContent `json:",omitempty"`
	// Decl is the slot this inserts. Entry is set instead when the insertion
	// renders one of a population's component entries: Name is then what the
	// population bound it to, and Entry is the entry it names.
	Decl  *SlotDecl `json:"-"`
	Entry *SlotDecl `json:"-"`
}

func (*SlotInst) stmtNode() {}

// ErrorBoundary is a special-cased component that catches errors raised
// in the event handlers and expressions of its children. Effect analysis
// resolves each fallible call site beneath this node to Handler unless
// an inner boundary or per-call handler takes precedence.
type ErrorBoundary struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen  bool `json:"-"`
	AST     *ast.VisualNode
	Handler *Func // the @error handler; nil when only Failed was written
	// Children is what the boundary renders until it catches, and Failed what
	// it renders after -- the `failed` slot's population, held to the same
	// tree as Children.
	//
	// Only the checker and passBoundaryFailed see a non-empty Failed. That
	// pass rewrites the pair into a reactive `if` over a flag its @error
	// handler sets, so by codegen a boundary is the passthrough it has always
	// been and no platform emitter grew a case.
	Children []Stmt
	Failed   []Stmt `json:",omitempty"`
	// FailedSlot is what the declaration calls that slot, kept so Convert can
	// write the population back out under the name the program wrote. The
	// checker finds the slot by shape rather than by name -- it is the one
	// non-rest slot the marked component declares -- so nothing in Go spells
	// `failed`, and renaming it in the library needs no Go edit.
	FailedSlot string `json:",omitempty"`
	// Instances is NodeInst.Instances, for a boundary at the root of a spliced
	// body.
	Instances []string `json:",omitempty"`
}

func (*ErrorBoundary) stmtNode() {}

// Assign is a type-checked assignment statement.
type Assign struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.AssignStmt
	Target Expr
	Op     ast.AssignOp
	Value  Expr
}

func (*Assign) stmtNode() {}

// Toggle is a type-checked toggle statement.
type Toggle struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.ToggleStmt
	Target Expr
}

func (*Toggle) stmtNode() {}

// Raise is the statement raising event with args: a call of the parameter the
// event is.
func Raise(event *Param, args ...CallArg) *CallStmt {
	return &CallStmt{Call: &Call{
		Type:   TypVoid,
		Callee: &Ident{Name: event.Name, Type: event.Type, Sym: SymRef(event)},
		Args:   args,
	}}
}

// Raised is the event n raises, as the parameter it is called through, and the
// call that raises it; nil where n raises none. Only a statement raises: an
// event gives nothing back for an expression to read.
func Raised(n any) (*Param, *Call) {
	cs, ok := n.(*CallStmt)
	if !ok || cs.Call == nil {
		return nil, nil
	}
	id, ok := cs.Call.Callee.(*Ident)
	if !ok {
		return nil, nil
	}
	if p, ok := id.Sym.Raw.(*Param); ok && p.Event {
		return p, cs.Call
	}
	return nil, nil
}

// Raises reports whether n raises the event named name.
func Raises(n any, name string) bool {
	p, _ := Raised(n)
	return p != nil && p.Name == name
}

// LocalVar is a local variable declaration with its resolved type.
type LocalVar struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.VarStmt
	Name   string
	Type   *Type
	Init   Expr // resolved initializer (nil if none)
	// Sym is the Var that Idents referring to this local resolve to. The
	// statement and the symbol are separate objects because the checker binds
	// the name in a scope while emitting the statement; an evaluator that
	// keys values by declaration needs the link between the two. Nil for the
	// node handles passDeclarative emits, which are addressed as element refs
	// rather than by symbol.
	Sym *Var
	// CanvasNode is the canvas instantiation this createNode flattened, kept
	// only when it is one.
	//
	// passDeclarative's whole job is to destroy the tree, so a drawing needs
	// something to ride across on -- its shapes are not widgets and are not
	// flattened with it. The node is the smallest such thing and carries
	// everything a platform asks of a canvas: the shapes, and the width,
	// height and scalingMode props. It used to be four fields holding a
	// synthesized draw func and three prop values copied out, which is the
	// same carrier written out longhand.
	CanvasNode *NodeInst
	// NodeAST is the source of the node a createNode flattened, so a platform
	// declining it can quote the spelling and position the program wrote.
	NodeAST ast.Stmt `json:"-"`
}

func (*LocalVar) stmtNode() {}

// Return is a type-checked return statement.
type Return struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.ReturnStmt
	Value  Expr // nil for bare return
}

func (*Return) stmtNode() {}

// Break and Continue are the loop escapes, acting on the innermost enclosing
// loop. There is nothing to type-check about either, so neither carries an
// expression; the AST node is kept for the position a diagnostic needs.
type Break struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.BreakStmt
	// Label is the loop's For.Label where the break stands in a match the
	// target writes as its switch: Go's and JavaScript's switch take a bare
	// break as their own, so the break names the loop it leaves.
	Label string `json:",omitempty"`
}

func (*Break) stmtNode() {}

type Continue struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.ContinueStmt
}

func (*Continue) stmtNode() {}

// If is a type-checked if statement with IR bodies.
type If struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.IfStmt
	Cond   Expr
	Body   []Stmt
	Else   []Stmt
	// LoweredSlotID is set by passReactivity to the slot ID assigned when
	// the If's Cond depends on a reactive Var. "" when the construct is not
	// reactive. Pass-2 of passReactivity rewrites these into CallStmt
	// __renderSlot<N>() invocations.
	LoweredSlotID string `json:"-"`
	// FromTernary marks an If synthesized by NoTernary lowering to implement a
	// `cond ? a : b` expression: its branch bodies are plain Assigns into a
	// sibling `var __ltN` temp, not visual NodeInsts. RenderModel view emitters
	// (which otherwise treat an If in the view body as a structural conditional
	// and render only its NodeInst children) must emit it as imperative control
	// flow so the temp is assigned in scope for the consuming widget.
	FromTernary bool `json:"-"`
	// Catch makes this a catch block rather than a conditional, set by
	// passErrorCatch: Body runs, and a raise that escapes it runs Catch with the
	// error and then carries on after the If. Cond is the literal true, so a
	// walk that does not know the field still reads Body as run once. Catch is
	// an alias -- the handler belongs to a call, a boundary or a window, and
	// walks reach it there.
	Catch *Func `json:"-"`
	// Finally runs after Body whether Body finished or raised, and a raise
	// carries on from there: a `try`/`finally`, which no program writes and
	// a lowering does where state it set must be put back however Body ends
	// -- a slot's render clearing its re-entry guard (lower's renderOnce). Cond
	// is the literal true, as for Catch, so a walk that does not know the
	// field reads Body as run once; ir.Walk visits it. Body holds no `return`
	// or `break` leaving it, since Go says it as a deferred call in a closure.
	Finally []Stmt `json:",omitempty"`
	// Instances is NodeInst.Instances, for an `if` at the root of a spliced
	// body: the instance renders where the `if` stands, whichever branch it
	// takes.
	Instances []string `json:",omitempty"`
}

func (*If) stmtNode() {}

// Guarded reports whether n is a block its Catch or Finally runs around
// rather than a condition: its Cond is the literal true by construction, and
// a fold taking the branch in its place would drop what guards it.
func (n *If) Guarded() bool { return n.Catch != nil || len(n.Finally) > 0 }

// InstancesOf is where s records the instances whose spliced bodies it is a
// root of: a node, an `if`, a `for` or a boundary. Nil for any other statement.
func InstancesOf(s Stmt) *[]string {
	switch s := s.(type) {
	case *NodeInst:
		return &s.Instances
	case *If:
		return &s.Instances
	case *Match:
		return &s.Instances
	case *For:
		return &s.Instances
	case *ErrorBoundary:
		return &s.Instances
	}
	return nil
}

// activityRootPrefix begins the reserved entry of Instances that says whose
// activity a root is. An `#id` is an identifier, so none is spelled so.
const activityRootPrefix = "activity:"

// ActivityRoot is the entry of a root's Instances saying the statement is a
// root of the spliced body of the activity class named class.
func ActivityRoot(class string) string { return activityRootPrefix + class }

// ActivityOf is the class of the activity whose spliced body s is a root of,
// "" for none: the entry on s itself, never one of the statements it holds.
func ActivityOf(s Stmt) string {
	ins := InstancesOf(s)
	if ins == nil {
		return ""
	}
	for _, id := range *ins {
		if class, ok := strings.CutPrefix(id, activityRootPrefix); ok {
			return class
		}
	}
	return ""
}

// HandOnInstances is stmts, for a pass replacing from by what it holds, with
// the instances whose spliced bodies from is a root of put onto its roots.
// Where no root can carry them -- an empty branch, one of locals -- stmts is
// held in an `if true` that does: the instance is rendered wherever its call
// site is, rendering nothing included.
func HandOnInstances(from Stmt, stmts []Stmt) []Stmt {
	ins := InstancesOf(from)
	if ins == nil || len(*ins) == 0 {
		return stmts
	}
	carried := false
	for _, s := range stmts {
		if root := InstancesOf(s); root != nil {
			*root = append(slices.Clone(*ins), *root...)
			carried = true
		}
	}
	if carried {
		return stmts
	}
	return []Stmt{&If{Cond: &Literal{Type: TypBool, Value: "true"}, Body: stmts, Instances: slices.Clone(*ins)}}
}

// For is a type-checked for statement with IR bodies and resolved element type.
type For struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool `json:"-"`
	AST    *ast.ForStmt
	Key    string // iterator variable name
	Value  string // optional second variable (empty for single-var form)
	// Iter is what the loop head evaluates to: an iterable to walk, a bool to
	// test before each iteration, or nil for `for { }`. IterKind is the
	// classification of the three.
	Iter     Expr
	ElemType *Type
	Body     []Stmt
	Else     []Stmt
	// KeySym and ValueSym are the symbols Idents in the body resolve to for
	// Key and Value. ValueSym is nil in the single-var form, and both are nil
	// for a name-only loop a codegen backend emits for itself.
	KeySym   *LoopVar
	ValueSym *LoopVar
	// LoweredSlotID is set by passReactivity to the slot ID assigned when
	// the For's Iter depends on a reactive Var. "" when the construct is not
	// reactive. Pass-2 of passReactivity rewrites these into CallStmt
	// __renderSlot<N>() invocations.
	LoweredSlotID string `json:"-"`
	// RefElem is true when the element loop variable was &-bound
	// (`for var &t = list` / `for var i, &t = list`): the element var has type
	// ref[T] and writes through it must update the original list element.
	// Set by the checker for addressable mutable list iterables. It is a
	// transient marker: the RefLoop lowering pass consumes it — rewriting
	// element uses to indexed list access and desugaring the loop into an
	// ordinary two-var (index, _) loop — then clears it, so codegen never
	// sees a RefElem loop. The headless interpreter (which does not lower)
	// reads it directly to bind the element as a reference.
	RefElem bool
	// Instances is NodeInst.Instances, for a `for` at the root of a spliced
	// body: the instance renders where the loop stands, however many copies
	// it makes.
	Instances []string `json:",omitempty"`
	// Label names the loop for a Break.Label, which passMatch gives a break
	// that leaves it from inside a match the target writes as its switch.
	// A language whose switch takes no break of its own needs neither.
	Label string `json:",omitempty"`
	// KeyRead says a backend reads Key in code it writes as text -- a copy
	// key (CopyKey) -- which no Ident in Body shows, so a head that declares
	// only what the body reads must declare it.
	KeyRead bool `json:",omitempty"`
	// Counted is the arithmetic sequence this loop walks when its iterable is
	// a sngl:seq call in a shape a host counting loop can express. Set by the
	// passIterKind lowering pass alongside IterKind; nil for every other loop.
	Counted *Counted `json:"-"`
	// IterKind records how this loop iterates — element, (index, element),
	// or (key, value) — so each language's ForHead emits a pure template
	// instead of re-deriving the map-vs-list choice from Iter's type. Stamped
	// by the passIterKind lowering pass (always-on, late, so it observes the
	// final post-RefLoop shape). Zero value (IterElement) holds until lowering
	// runs; the headless interpreter ignores it.
	IterKind IterKind
	// Identity is what tells one copy of a view loop from another, over the
	// loop's variables, as the string a target keeps it by: the element's
	// `key()`, or the element itself where it is a scalar or an enum carrying
	// no payload. Nil where the copy is its position. A copy keeps its state and lifetimes while a copy
	// of its identity is rendered, wherever in the list it is.
	Identity Expr `json:",omitempty"`
}

func (*For) stmtNode() {}

// IterKind classifies a For loop's iteration shape. DeriveIterKind computes it
// from the loop's resolved Iter type and variable arity.
type IterKind int

const (
	// IterElement is single-var iteration over a list/iter[T]: bind each
	// element to Key.
	IterElement IterKind = iota
	// IterCounted is iteration over an integer sequence, from the bounds in
	// Counted: the number binds to Key, or to Value with its ordinal in Key
	// when a second variable is written. The sequence is never built.
	IterCounted
	// IterIndexed is two-var iteration over a list/iter[T]: bind (index,
	// element) to (Key, Value).
	IterIndexed
	// IterMapEntries is iteration over a map: bind (key, value) to
	// (Key, Value); Value may be empty (caller substitutes a discard).
	IterMapEntries
	// IterCondition is a loop over a bool head, tested before each iteration:
	// `for x < n { }`. It declares no variable and walks nothing.
	IterCondition
	// IterForever is a loop with no head at all: `for { }`. It ends by a
	// `break` or a `return` in its body.
	IterForever
)

// DeriveIterKind classifies n's iteration shape from whether it has a head at
// all, that head's resolved type, and the loop's variable arity — the single
// decision every language's ForHead used to make independently. No head is
// the forever loop and a bool head is a condition; past those, a map iterable
// yields key/value pairs, otherwise a second variable means indexed iteration
// and a lone variable binds the element.
func DeriveIterKind(n *For) IterKind {
	if n == nil {
		return IterElement
	}
	// No head is the forever loop, and a bool head is a condition -- neither
	// iterates anything, so neither reaches the questions below.
	if n.Iter == nil {
		return IterForever
	}
	if t := n.Iter.ExprType(); t != nil && t.Kind == TypeBool {
		return IterCondition
	}
	if CountedSeq(n) != nil {
		return IterCounted
	}
	if t := n.Iter.ExprType(); t != nil && t.Kind == TypeMap {
		return IterMapEntries
	}
	if n.Value != "" {
		return IterIndexed
	}
	return IterElement
}

// Counted is the sequence an IterCounted loop walks: bounds as expressions,
// step as a constant. End is exclusive, in the direction Step points.
//
// The step is a constant because nothing else can pick the comparison: `i <
// end` and `i > end` are different loop heads, and a step whose sign is only
// known at run time chooses between them at run time. Such a loop keeps the
// materializing form instead, which is correct for either sign.
type Counted struct {
	Start Expr
	End   Expr
	Step  int // never 0; negative counts down
}

// CountedSeq reports the sequence n iterates when its iterable is one of
// sngl:seq's constructors written directly in the loop head, or nil when the
// loop is anything else.
//
// Dispatch is on the #[intrinsic] id, not the function's name: `seq.range` is
// an ordinary package function, so a program's own `range` reaches here too.
// The arguments are read positionally, which the checker has already made
// safe -- it normalizes a named-argument call into declaration order.
//
// The two-variable form counts too: the ordinal beside each number is another
// counter, not a reason to build the numbers.
func CountedSeq(n *For) *Counted {
	if n == nil {
		return nil
	}
	call, ok := n.Iter.(*Call)
	if !ok || call.Func.Raw == nil {
		return nil
	}
	arg := func(i int) Expr {
		if i >= len(call.Args) {
			return nil
		}
		return call.Args[i].Value
	}
	switch call.Func.Raw.Intrinsic {
	case "seq.count":
		// count(n) is range(0, n): the sole argument is the end bound.
		if n := arg(0); n != nil {
			return &Counted{Start: &Literal{Type: TypInt, Value: "0"}, End: n, Step: 1}
		}
	case "seq.range":
		if start, end := arg(0), arg(1); start != nil && end != nil {
			return &Counted{Start: start, End: end, Step: 1}
		}
	case "seq.step":
		start, end, by := arg(0), arg(1), arg(2)
		if start == nil || end == nil {
			return nil
		}
		step, ok := constInt(by)
		if !ok || step == 0 {
			return nil
		}
		return &Counted{Start: start, End: end, Step: step}
	}
	return nil
}

// constInt reads an integer literal's value, and reports false for anything
// else -- including a folded constant that never became a literal.
func constInt(e Expr) (int, bool) {
	lit, ok := e.(*Literal)
	if !ok || lit.Type == nil || lit.Type.Kind != TypeInt {
		return 0, false
	}
	v, err := strconv.Atoi(lit.Value)
	if err != nil {
		return 0, false
	}
	return v, true
}

// CanvasRedrawStmt is injected by passCanvasReactivity into handler/timer
// bodies that mutate state vars read by a canvas draw function. Each platform
// translates this to its native "clear and redraw the canvas" operation.
type CanvasRedrawStmt struct {
	// Frozen says the node is a checked package's, shared by every build
	// (Freeze): a build copies it before writing it. A copy is not.
	Frozen bool      `json:"-"`
	Canvas *NodeInst // the canvas element
}

func (*CanvasRedrawStmt) stmtNode() {}
