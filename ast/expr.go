package ast

// Expr represents any SNGL expression.
type Expr interface {
	ExprPos() *Pos
}

// TypeExpr is a type expression: named, qualified, generic, function,
// or anonymous declaration (StructDef, EnumDef, UnitDef).
type TypeExpr interface {
	Expr
	typeExpr()
}

// TargetExpr is an expression for an addressable target value.
type TargetExpr interface {
	Expr
	targetExpr()
}

// --- Enums ---

//go:generate go tool stringer -type=LiteralKind -trimprefix Literal

// LiteralKind identifies the type of a literal value.
type LiteralKind int

const (
	LiteralInt LiteralKind = iota
	LiteralFloat
	LiteralStringQuoted
	LiteralStringBackticked
	LiteralStringTrippleQuoted
	LiteralBool
	LiteralNull
	LiteralColor
	LiteralUnit
)

//go:generate go tool stringer -type=StringStyle -linecomment

// StringStyle identifies the quoting style of a string literal.
type StringStyle int

const (
	StyleDouble StringStyle = iota // "..."
	StyleTriple                    // """..."""
	StyleRaw                       // `...`
)

//go:generate go tool stringer -type=BinaryOp -linecomment

// BinaryOp identifies a binary operator.
type BinaryOp int

const (
	BinAdd BinaryOp = iota // +
	BinSub                 // -
	BinMul                 // *
	BinDiv                 // /
	BinMod                 // %
	BinEq                  // ==
	BinNeq                 // !=
	BinLt                  // <
	BinLte                 // <=
	BinGt                  // >
	BinGte                 // >=
	BinAnd                 // &&
	BinOr                  // ||
)

//go:generate go tool stringer -type=UnaryOp -linecomment

// UnaryOp identifies a unary operator.
type UnaryOp int

const (
	UnaryNot   UnaryOp = iota // !
	UnaryNeg                  // -
	UnaryAddr                 // &
	UnaryDeref                // *
)

//go:generate go tool stringer -type=AssignOp -linecomment

// AssignOp identifies an assignment operator.
type AssignOp int

const (
	AssignSet AssignOp = iota // =
	AssignAdd                 // +=
	AssignSub                 // -=
	AssignMul                 // *=
	AssignDiv                 // /=
	AssignMod                 // %=
)

// Binary is the operator a compound assignment applies; AssignSet has none
// and answers BinAdd.
func (op AssignOp) Binary() BinaryOp {
	switch op {
	case AssignSub:
		return BinSub
	case AssignMul:
		return BinMul
	case AssignDiv:
		return BinDiv
	case AssignMod:
		return BinMod
	}
	return BinAdd
}

// --- Type expressions ---

// NamedType is a type reference: int, pkg.Type, list[int].
type NamedType struct {
	Pos      Pos
	Name     string     // type name
	Package  string     // qualifier in pkg.Type (empty if unqualified)
	TypeArgs []TypeExpr // generic arguments: list[int], map[string, int] (nil if not generic)
}

// FuncTypeParam is one parameter in a func-type expression.
// Name is empty when the parameter has no declared name (positional-only when called).
type FuncTypeParam struct {
	Name string
	Type TypeExpr
}

// FuncType is a function type: func(int, string) -> bool.
type FuncType struct {
	Pos    Pos
	Params []FuncTypeParam // parameter types (Name="" means anonymous/positional-only)
	Return TypeExpr        // nil for void
}

// ComponentType is an anonymous component type: `component`, `component(Row)`,
// `component shape`, `component(Row) shape`. A parameter typed with one is a
// slot, and the type carries the slot's whole contract.
type ComponentType struct {
	Pos Pos
	// Params are what the slot is invoked with at its insertion point. A named
	// parameter documents the position; the name binds nothing here.
	Params []FuncTypeParam
	// HasParens records that `()` was written, which an empty Params cannot say
	// on its own.
	HasParens bool
	// Tree is what the slot accepts: the tree each supplied node belongs to,
	// wrapped, on a rest slot, in whatever bounds the count of nodes. Nil
	// accepts the tree the declaring component itself belongs to.
	Tree TypeExpr
}

// VariadicType is `...T`, a count bound written as a type prefix: the parameter
// collects the arguments nothing else matched. On a slot that is the children a
// caller writes bare.
type VariadicType struct {
	Pos  Pos
	Elem TypeExpr
}

// SlotType reads a parameter's type as a slot's contract: the component type it
// names, and whether an `...` bounds the count. ok is false for an ordinary
// parameter — a variadic non-component included, since `...` bounds a count and
// only a slot has a count to bound.
//
// It lives here rather than in the checker because every walk over a
// ComponentDecl's parameter list has to tell a slot from a prop, and the docs
// site and the CLI walk one without a checker in reach.
func SlotType(t TypeExpr) (ct *ComponentType, rest, ok bool) {
	if w := SlotWrapper(t); w != nil {
		t = w.TypeArgs[0]
	}
	if v, isVariadic := t.(*VariadicType); isVariadic {
		ct, isComp := v.Elem.(*ComponentType)
		return ct, true, isComp
	}
	ct, isComp := t.(*ComponentType)
	return ct, false, isComp
}

// SlotWrapper is the `option[…]` or `list[…]` written around a slot's component
// type, which counts the slot's insertions, or nil. Written around a rest slot's
// `...` it is still recognized, so the checker can refuse it: the rest slot is
// inserted exactly once. Matched by shape alone, whatever the name: a component
// type is no type argument anywhere else, and whether the name is the builtin,
// or an alias of it, is the checker's question, not this one's.
func SlotWrapper(t TypeExpr) *NamedType {
	nt, ok := t.(*NamedType)
	if !ok || nt.Package != "" || len(nt.TypeArgs) != 1 {
		return nil
	}
	inner := nt.TypeArgs[0]
	if v, isVariadic := inner.(*VariadicType); isVariadic {
		inner = v.Elem
	}
	if _, isComp := inner.(*ComponentType); !isComp {
		return nil
	}
	return nt
}

// IsSlot reports whether p declares a slot rather than a prop.
func (p Param) IsSlot() bool {
	_, _, ok := SlotType(p.Type)
	return ok
}

// StructDef, EnumDef, and UnitDef also implement TypeExpr for anonymous type forms.

// --- Expressions ---

// LiteralExpr is a literal value: int, float, string, bool, nil, color, unit.
type LiteralExpr struct {
	Pos  Pos
	Kind LiteralKind
	// Raw is the source spelling between the delimiters — a string's escapes
	// unprocessed. StringValue decodes it; ir.Literal.Value is that decode.
	Raw string
}

// UnitLiteral is the value stored in a LiteralExpr with Kind == LiteralUnit.
type UnitLiteral struct {
	Pos Pos
	LiteralExpr
	Suffix string // "px", "ms", "em"
}

// IdentExpr is an identifier reference.
type IdentExpr struct {
	Pos  Pos
	Name string
}

// BinaryExpr is a binary operation.
type BinaryExpr struct {
	Pos   Pos
	Op    BinaryOp
	Left  Expr
	Right Expr
}

// UnaryExpr is a unary operation.
type UnaryExpr struct {
	Pos     Pos
	Op      UnaryOp
	Operand Expr
}

// TernaryExpr is a ternary conditional: cond ? then : else.
type TernaryExpr struct {
	Pos  Pos
	Cond Expr
	Then Expr
	Else Expr
}

// SelectExpr is member access: operand.field.
type SelectExpr struct {
	Pos     Pos
	Operand Expr
	Field   string
}

// IndexExpr is a bracket after an operand: an index, `xs[i]`, or the type
// arguments of a generic declaration, `first[int]`, `map[string, int]`. The
// parser cannot tell the two apart and the checker does; an index holds one
// value.
type IndexExpr struct {
	Pos     Pos
	Operand Expr
	Indices []Expr
}

// CallExpr is a call expression: callee(args...).
// Func is any expression — IdentExpr for plain calls, SelectExpr for method calls.
type CallExpr struct {
	Pos  Pos
	Func Expr
	Args ArgList
	// ID is the element-reference name from `Func #id(args)` declaration
	// syntax (e.g. `button #inc(...)`). Empty for ordinary calls. Node
	// declarations carry it onto VisualNode.ID.
	ID string
}

// StructFieldLit is a field in a struct literal.
// NamePos records the source position of the Name identifier (zero
// when synthesized or when Spread is true).
type StructFieldLit struct {
	Name    string
	NamePos Pos
	Value   Expr
	Spread  bool // if true, Value is the spread operand
}

// IsShorthand reports whether the field was written `{a}` rather than
// `{a = a}`. The parser puts the shorthand's ident at the *name's* position,
// since `{a}` is one token and `{a = a}` is two. A field with no position is
// one the compiler synthesized, and those are written out in full.
func (f StructFieldLit) IsShorthand() bool {
	if f.Spread || !f.NamePos.IsSet() {
		return false
	}
	ident, ok := f.Value.(*IdentExpr)
	return ok && ident.Name == f.Name && ident.Pos == f.NamePos
}

// NativeRef names a foreign declaration the way an encoded value writes it:
// the import path it was read through, scheme and all, and its name there.
// Path is the whole path a program's own import line would carry, so nothing
// has to reassemble one to compare the two.
type NativeRef struct{ Path, Name string }

// StructExpr is a struct literal: Name{field = value, ...expr} or pkg.Name{...}.
type StructExpr struct {
	Pos     Pos
	Package string // qualifier in pkg.Type (empty if unqualified)
	Name    string
	// Native is the foreign declaration the value names. Only
	// parser.ParseNativeValue can produce one; it names the declaration
	// outright where Name would leave the reader matching on a bare name.
	Native *NativeRef `json:",omitempty"`
	// Anon is the inline type of a `struct { … }{ … }` value: the literal
	// spells its own type rather than naming one, so the declaration travels
	// with the expression instead of sitting at the top of the file.
	Anon *StructDef `json:",omitempty"`
	// TypeArgs are the type arguments written after the name, `Box[int]{…}`,
	// as the expressions a type's name is spelled with.
	TypeArgs  []Expr `json:",omitempty"`
	Fields    []StructFieldLit
	Multiline bool
}

// ListExpr is a list literal: [a, b, ...c].
type ListExpr struct {
	Pos         Pos
	Elements    []Expr
	IsMultiline bool
	// ElemLeading are the comments written on their own lines above each
	// element and ElemTrailing the comment written after each on its line,
	// indexed as Elements is; Tail are those written after the last element,
	// before the closing bracket. A list written on one line has none: it
	// shares its line with what follows, whose comment it is.
	ElemLeading  [][]*Comment `json:"-"`
	ElemTrailing []*Comment   `json:"-"`
	Tail         []*Comment   `json:"-"`
}

// MapLit is a map literal: {<keyExpr>: <valueExpr>, ...}.
// The colon separator distinguishes from struct literals (which use =).
type MapLit struct {
	Pos       Pos
	Entries   []MapEntry
	Multiline bool
}

// MapEntry is one key-value pair in a MapLit.
type MapEntry struct {
	Pos   Pos
	Key   Expr
	Value Expr
}

// SpreadExpr represents a spread operation: ...expr.
type SpreadExpr struct {
	Pos     Pos
	Operand Expr
}

// InterpolationExpr is a string with interpolated expressions.
// Parts alternate between *LiteralExpr (string) and expression nodes; Text
// tells the two apart.
type InterpolationExpr struct {
	Pos   Pos
	Parts []Expr
	Style StringStyle
}

// Text is part as text the string holds, or false for an expression it
// interpolates. Text is a literal in the string's own quoting; an
// interpolated `{1}` or `{#336699}` is a literal too, and was read as text --
// the empty text, since neither is a string.
func (x *InterpolationExpr) Text(part Expr) (*LiteralExpr, bool) {
	lit, ok := part.(*LiteralExpr)
	if !ok {
		return nil, false
	}
	want := LiteralStringQuoted
	if x.Style == StyleTriple {
		want = LiteralStringTrippleQuoted
	}
	return lit, lit.Kind == want
}

// FormatExpr is an interpolated field written with arguments, `{x, a, b}`,
// which formats Value by its format method: `x.format(a, b)`. A field written
// with none, `{x}`, is the bare expression.
type FormatExpr struct {
	Pos   Pos
	Value Expr
	Args  ArgList
}

// LambdaExpr is a function literal: func(params) => expr or func(params) [Type] { }.
// Exactly one of Body or Block is set.
type LambdaExpr struct {
	Pos        Pos
	Params     ParamList
	ReturnType TypeExpr
	Body       Expr      // expression form (=> expr)
	Block      StmtBlock // block form ({ ... })
}

// ParenExpr preserves explicit parentheses: (expr).
type ParenExpr struct {
	Pos   Pos
	Inner Expr
}

// ConstExpr asserts at check time that its operand is a constant expression.
// The wrapper has no runtime representation; the checker validates constness
// and then the optimizer folds the operand to a literal.
type ConstExpr struct {
	Pos     Pos
	Operand Expr
}

// --- Statements ---

// Stmt is any node valid inside a StmtBlock: declarations, statements, expressions.
type Stmt interface {
	StmtPos() *Pos
}

// AssignStmt is an assignment: target op= value.
type AssignStmt struct {
	Pos    Pos
	Target TargetExpr
	Op     AssignOp
	Value  Expr
}

// ToggleStmt is a boolean toggle: target!!.
type ToggleStmt struct {
	Pos    Pos
	Target TargetExpr
}

// IncDecStmt is a postfix increment or decrement: target++ / target--.
// Statement-only (not an expression). Lowered in the checker to
// `target = target + 1` or `target = target - 1`.
type IncDecStmt struct {
	Pos    Pos
	Target TargetExpr
	IsDec  bool // false: ++, true: --
}

// StmtBlock is a braced list of statements: { stmt; stmt }.
type StmtBlock struct {
	Pos         Pos
	IsMultiline bool
	Stmts       []Stmt
	// EndPos is the closing brace. A block the parser synthesized around a
	// braceless body has none, and it is the zero Pos there. Knowing where a
	// block ends is what lets the formatter place a comment inside it and
	// space declarations the way the source did, rather than guess from the
	// statement count.
	EndPos Pos
}

// ArgList is an ordered list of arguments (positional, named, binding, event).
type ArgList struct {
	// Pos is the first argument's, or the parenthesis of a call given none.
	Pos         Pos
	IsMultiline bool
	Args        []ArgOrEventHandler
	// Leading and Trailing are the comments written above each argument and
	// after its comma, indexed as Args is, in a list written across lines.
	// Without them a comment there went to the statement after the call.
	Leading  [][]*Comment `json:"-"`
	Trailing []*Comment   `json:"-"`
}

// Arg is a single argument: positional (Name empty) or named (Name set).
// NamePos records the source position of the Name identifier for named
// args (zero Pos otherwise). Used by LSP semantic tokens and prop hover.
type Arg struct {
	Name    string
	NamePos Pos
	Value   Expr
}

// ArgOrEventHandler is an argument or inline event handler in an ArgList.
type ArgOrEventHandler interface {
	argOrEventHandler()
}

func (Arg) argOrEventHandler()          {}
func (EventHandler) argOrEventHandler() {}

func (x StmtBlock) IsDefined() bool { return x.Pos.IsSet() }

// VarStmt is a local variable declaration inside a function body.
type VarStmt struct {
	Pos  Pos
	Name string
	Type TypeExpr
	Init Expr
}

// ReturnStmt is a return statement in a block function.
type ReturnStmt struct {
	Pos   Pos
	Value Expr // nil for bare return
}

// BreakStmt and ContinueStmt are the loop escapes. Neither carries a label:
// they act on the innermost enclosing loop, which is what the checker verifies
// there is one of.
type BreakStmt struct {
	Pos Pos
}

type ContinueStmt struct {
	Pos Pos
}

// CallStmt wraps a CallExpr used as a statement.
type CallStmt struct {
	Pos  Pos
	Call *CallExpr
	// Attrs are the marks written on it, which only a node written as a call
	// -- `ui.text(value=v)`, with no block -- has a use for.
	Attrs []MacroAttr
}

// I18nInterpExpr is a translatable string: $"text {placeholder} more".
// Parts alternate between *LiteralExpr (string segment) and *I18nPlaceholderExpr.
type I18nInterpExpr struct {
	Pos   Pos
	Parts []Expr
	Style StringStyle
}

// I18nPlaceholderExpr is a single placeholder inside an I18nInterpExpr:
// {expr} or {expr, type} or {expr, type, case1{...} case2{...}} or {expr, type, style}.
type I18nPlaceholderExpr struct {
	Pos   Pos
	Value Expr
	Type  string     // e.g. "plural", "select", "number", "date" — empty for simple {expr}
	Style string     // bare style ident e.g. "short", "medium", "currency" — mutually exclusive with Cases
	Cases []I18nCase // non-nil only when Type is set and cases are present
	// Multiline records that the cases were written one per line. A message
	// with four branches is unreadable on one, and the author's choice is the
	// only thing that says which it is.
	Multiline bool
}

// I18nCase is one branch of a plural/select formatter: selector{body}.
type I18nCase struct {
	Pos      Pos
	Selector string // "one", "other", "=0", etc.
	Body     []Expr // literal segments and nested *I18nPlaceholderExpr
	// Leading holds the comments written above the case. A placeholder is an
	// expression, so its comments have no statement list to live in.
	Leading []*Comment `json:",omitempty"`
}

// --- ExprPos implementations ---

func (x *LiteralExpr) ExprPos() *Pos         { return &x.Pos }
func (x *IdentExpr) ExprPos() *Pos           { return &x.Pos }
func (x *BinaryExpr) ExprPos() *Pos          { return &x.Pos }
func (x *UnaryExpr) ExprPos() *Pos           { return &x.Pos }
func (x *TernaryExpr) ExprPos() *Pos         { return &x.Pos }
func (x *MatchExpr) ExprPos() *Pos           { return &x.Pos }
func (x *SelectExpr) ExprPos() *Pos          { return &x.Pos }
func (x *IndexExpr) ExprPos() *Pos           { return &x.Pos }
func (x *CallExpr) ExprPos() *Pos            { return &x.Pos }
func (x *StructExpr) ExprPos() *Pos          { return &x.Pos }
func (x *ListExpr) ExprPos() *Pos            { return &x.Pos }
func (x *MapLit) ExprPos() *Pos              { return &x.Pos }
func (x *SpreadExpr) ExprPos() *Pos          { return &x.Pos }
func (x *InterpolationExpr) ExprPos() *Pos   { return &x.Pos }
func (x *LambdaExpr) ExprPos() *Pos          { return &x.Pos }
func (x *FormatExpr) ExprPos() *Pos          { return &x.Pos }
func (x *ParenExpr) ExprPos() *Pos           { return &x.Pos }
func (x *ConstExpr) ExprPos() *Pos           { return &x.Pos }
func (x *I18nInterpExpr) ExprPos() *Pos      { return &x.Pos }
func (x *I18nPlaceholderExpr) ExprPos() *Pos { return &x.Pos }
func (x *NamedType) ExprPos() *Pos           { return &x.Pos }
func (x *FuncType) ExprPos() *Pos            { return &x.Pos }
func (x *ComponentType) ExprPos() *Pos       { return &x.Pos }
func (x *VariadicType) ExprPos() *Pos        { return &x.Pos }
func (x *StructDef) ExprPos() *Pos           { return &x.Pos }
func (x *EnumDef) ExprPos() *Pos             { return &x.Pos }
func (x *UnitDef) ExprPos() *Pos             { return &x.Pos }
func (x *StmtBlock) ExprPos() *Pos           { return &x.Pos }

// --- typeExpr implementations ---

func (*NamedType) typeExpr()     {}
func (*FuncType) typeExpr()      {}
func (*ComponentType) typeExpr() {}
func (*VariadicType) typeExpr()  {}
func (*StructDef) typeExpr()     {}
func (*EnumDef) typeExpr()       {}
func (*UnitDef) typeExpr()       {}

// --- targetExpr implementations ---

func (*IdentExpr) targetExpr()  {}
func (*SelectExpr) targetExpr() {}
func (*IndexExpr) targetExpr()  {}
func (*UnaryExpr) targetExpr()  {}

// --- StmtPos implementations ---

func (x *AssignStmt) StmtPos() *Pos   { return &x.Pos }
func (x *ToggleStmt) StmtPos() *Pos   { return &x.Pos }
func (x *IncDecStmt) StmtPos() *Pos   { return &x.Pos }
func (x *VarStmt) StmtPos() *Pos      { return &x.Pos }
func (x *ReturnStmt) StmtPos() *Pos   { return &x.Pos }
func (x *BreakStmt) StmtPos() *Pos    { return &x.Pos }
func (x *ContinueStmt) StmtPos() *Pos { return &x.Pos }
func (x *CallStmt) StmtPos() *Pos     { return &x.Pos }
