package golang

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/irwalk"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/ir"
)

// SNGL's built-in `color` is image/color's NRGBA, whose fields are the
// struct's own; pkg/go/snglcolor formats one as a string. colorImportPath is
// registered on demand at the emit sites that actually reference the type:
// StructLit (a color value) and the canvas emitters (Style decls).
const (
	colorImportPath = "image/color"
	colorGoType     = "color.NRGBA"
	colorFormatPath = "duckfam.us/sngl/pkg/go/snglcolor"
)

// ColorString is a color value as its CSS string.
func (gc *GoIRContext) ColorString(operand string) string {
	gc.RequireImport(colorFormatPath)
	return "snglcolor.String(" + operand + ")"
}

// GoIRContext translates IR expressions and statements into Go code.
type GoIRContext struct {
	Ctx *codegen.ExprCtx

	// AlertFunc translates Alert.toast/info/warn/error calls.
	// If nil, a default "m.toasts = append(...)" implementation is used.
	AlertFunc func(ctx *GoIRContext, method string, args []ir.CallArg) []string

	// FreeFuncScope makes calls to component/window-scoped user funcs and
	// computeds render as free, exported package-level functions
	// (`Fib(n-1)`) rather than Model-receiver methods (`m.fib(n-1)`), as in a
	// program with no model to hold them (WriteProgram).
	FreeFuncScope bool

	// Wrapping is the import path of the package of Go wrappers of C
	// functions the context writes (sngl tool cgogen), which call the C
	// function a program calls through them -- a declaration's own C
	// spelling, never its wrapper -- and name the types it declares
	// unqualified.
	Wrapping string

	// placedTests says the test bodies the context writes are a placed
	// program's (WriteTests): a test's mount builds the program.
	placedTests bool

	// MethodRecvType, when set, emits EmitFuncDef's output as a method on that
	// Go type rather than as a free function or a Model method.
	MethodRecvType string

	// InstanceRecords says the host emits a component the build could not
	// inline as a record with a ctor of its own, rather than as a render
	// method on its Model. Set by the platform, because nothing in the IR
	// distinguishes the two: ir.RuntimeInstance(pkg, ir.Component) is stamped by the
	// inliner for every target, and whether that becomes a record is the
	// target's answer (see lower.hasInstanceRuntime).
	InstanceRecords bool
	// InstanceReads are the members the build's tests read through an
	// instance it builds at run time, which the Model holds each such
	// instance for where its root is bound (HoldInstance).
	InstanceReads []codegen.InstanceRead

	// ModelIsValue says the Go scope this context emits into holds the Model
	// as a value rather than a pointer, so handing it to something that takes
	// a `*Model` needs its address. bubbletea's hand-written receivers are
	// `func (m Model)` -- Update returns the mutated copy -- while everything
	// EmitFuncDef writes takes a pointer, which is why it clears this for the
	// bodies it emits.
	ModelIsValue bool

	// OffLoop, where set, makes a function literal handed to a call that
	// runs it off the event loop (lower.LeavesTheLoop) take a snapshot of the
	// Model where it is made, and read and write that. bubbletea sets it:
	// its Model's state is shared between the copies Update makes, and the
	// event loop owns it.
	OffLoop *OffLoopSnapshots

	// LiveModel, inside an off-loop literal's body, names the Model the
	// literal was made from -- the one the event loop owns -- where `m` is
	// the snapshot. An async.do there posts a closure that runs against it.
	LiveModel string

	// ExtraParam is appended verbatim to the signature EmitFuncDef writes, for
	// a parameter whose Go type no ir.Type spells -- today the `m *Model` a
	// lifted type method takes. Cleared for the body, which is a scope of its
	// own.
	ExtraParam string

	// EmitLineDirectives prepends `//line file:line` at statement boundaries,
	// so the Go compiler attributes errors back to the SNGL source.
	EmitLineDirectives bool

	// LineDirBase is the directory the emitted .go file will live in. gc
	// resolves a relative `//line` path against the directory of the file
	// carrying the directive, not the build's working directory. Empty
	// leaves the path as the compiler saw it.
	LineDirBase string

	// imports is shared across forked contexts (WithLocal, ForComponent), so a
	// child contributes to the parent's set.
	imports *importSet
}

// importSet is keyed by import path; the bool tracks whether the import is
// blank ("_").
type importSet struct {
	paths   map[string]bool // path → blank?
	order   []string
	aliases map[string]string // path → forced alias (overrides goAliasFor)
	named   map[string]string // path → the name references to it are written with (Qualified)
}

func newImportSet() *importSet {
	return &importSet{paths: map[string]bool{}, aliases: map[string]string{}}
}

func NewIRContext(ctx *codegen.ExprCtx) *GoIRContext {
	gc := &GoIRContext{Ctx: ctx, imports: newImportSet()}
	if ctx != nil {
		gc.EmitLineDirectives = ctx.Maps
		gc.LineDirBase = ctx.OutDir
	}
	return gc
}

// RequireImport is safe to call repeatedly; first insertion wins for ordering.
func (gc *GoIRContext) RequireImport(path string) {
	if path == "" || gc.imports == nil {
		return
	}
	if _, seen := gc.imports.paths[path]; seen {
		return
	}
	gc.imports.paths[path] = false
	gc.imports.order = append(gc.imports.order, path)
}

// RequireImportAs forces an explicit alias, for when the conventional one
// would collide and the call sites reference a fixed selector.
//
// A forced alias must be unique across paths: call sites qualify with the
// literal alias, so renderImports cannot suffix it to de-conflict without
// dangling the reference. Two paths forced to the same alias therefore panic.
// Re-forcing the same (path, alias) is idempotent.
func (gc *GoIRContext) RequireImportAs(path, alias string) {
	if path == "" || gc.imports == nil {
		return
	}
	gc.RequireImport(path)
	if gc.imports.aliases == nil || alias == "" {
		return
	}
	for p, a := range gc.imports.aliases {
		if a == alias && p != path {
			panic(fmt.Sprintf("golang: forced import alias %q claimed by two paths %q and %q", alias, p, path))
		}
	}
	gc.imports.aliases[path] = alias
}

// AliasFor registers path and returns the alias its symbols must be qualified
// with. A caller spelling the selector itself would be guessing at a Go
// package name that lives in the module's source, not in its path, and could
// not know what another import already claimed.
//
// Assignment happens in registration order, which is the walk order, so the
// result is stable across runs of one build; nothing depends on map iteration.
func (gc *GoIRContext) AliasFor(path string) string {
	if path == "" || path == "C" || gc.imports == nil {
		return ""
	}
	gc.RequireImport(path)
	if a := gc.imports.aliases[path]; a != "" {
		return a
	}
	if gc.imports.aliases == nil {
		gc.imports.aliases = map[string]string{}
	}
	taken := make(map[string]bool, len(gc.imports.aliases))
	for _, a := range gc.imports.aliases {
		taken[a] = true
	}
	base := goAliasFor(path)
	alias := base
	for i := 2; taken[alias]; i++ {
		alias = fmt.Sprintf("%s%d", base, i)
	}
	gc.imports.aliases[path] = alias
	return alias
}

// Qualified is name, a reference a `#[go.native]` mark spells with the
// qualifier of the Go package at path (`cgo.SnglWin32Append`,
// `*snglcanvas.Context`), written with the name that package's import has in
// the file gc writes, which it registers. Two packages of one name -- the
// platform's wrapper package and a program's own (`sngl tool cgogen`), both
// `cgo` -- cannot both be imported under it: the first keeps it, the next is
// `cgo2`, and every reference to it says so. A name with no qualifier is the
// file's own.
func (gc *GoIRContext) Qualified(path, name string) string {
	gc.RequireImport(path)
	at := strings.IndexFunc(name, func(r rune) bool { return r == '_' || unicode.IsLetter(r) })
	if path == "" || path == "C" || gc.imports == nil || at < 0 {
		return name
	}
	prefix, rest := name[:at], name[at:]
	dot := strings.IndexByte(rest, '.')
	if dot <= 0 {
		return name
	}
	return prefix + gc.importName(path, rest[:dot]) + rest[dot:]
}

// importName is the name path's import has in the file gc writes, which a
// reference first asked it as q: an alias forced on it, the name an earlier
// reference had, or q, made unique among the names other imports have. Only
// a name other than q is forced, so an import no other one collides with is
// written as it was.
func (gc *GoIRContext) importName(path, q string) string {
	if a := gc.imports.aliases[path]; a != "" {
		return a
	}
	if n := gc.imports.named[path]; n != "" {
		return n
	}
	taken := map[string]bool{}
	for _, a := range gc.imports.aliases {
		taken[a] = true
	}
	for _, n := range gc.imports.named {
		taken[n] = true
	}
	n := q
	for i := 2; taken[n]; i++ {
		n = fmt.Sprintf("%s%d", q, i)
	}
	if gc.imports.named == nil {
		gc.imports.named = map[string]string{}
	}
	gc.imports.named[path] = n
	if n != q {
		gc.imports.aliases[path] = n
	}
	return n
}

// ForcedAlias returns the explicit alias registered for path via
// RequireImportAs, or "" if none.
func (gc *GoIRContext) ForcedAlias(path string) string {
	if gc.imports == nil || gc.imports.aliases == nil {
		return ""
	}
	return gc.imports.aliases[path]
}

// RequireBlankImport records a side-effect-only import (`_ "path"`).
func (gc *GoIRContext) RequireBlankImport(path string) {
	if path == "" || gc.imports == nil {
		return
	}
	if _, seen := gc.imports.paths[path]; seen {
		return
	}
	gc.imports.paths[path] = true
	gc.imports.order = append(gc.imports.order, path)
}

// Imports returns the recorded import paths in insertion order.
func (gc *GoIRContext) Imports() []string {
	if gc.imports == nil {
		return nil
	}
	out := make([]string, len(gc.imports.order))
	copy(out, gc.imports.order)
	return out
}

// ImportsRead is Imports less what body, the Go written so far, never names: a
// view evaluates an expression it then draws nothing of, or takes back.
func (gc *GoIRContext) ImportsRead(body string) []string {
	return slices.DeleteFunc(gc.Imports(), func(path string) bool {
		if path == "C" || gc.IsBlankImport(path) {
			return false
		}
		name := cmp.Or(gc.imports.aliases[path], gc.imports.named[path], goAliasFor(path))
		return !regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\.`).MatchString(body)
	})
}

// IsBlankImport reports whether the given path was registered as a
// blank import.
func (gc *GoIRContext) IsBlankImport(path string) bool {
	if gc.imports == nil {
		return false
	}
	return gc.imports.paths[path]
}

func (gc *GoIRContext) EvalExpr(e ir.Expr) string { return irwalk.EvalExpr(gc, e) }

func (gc *GoIRContext) EvalStmt(s ir.Stmt) []string { return irwalk.EvalStmt(gc, s) }

func (gc *GoIRContext) NilExpr() string              { return "nil" }
func (gc *GoIRContext) Literal(n *ir.Literal) string { return gc.evalLiteral(n) }
func (gc *GoIRContext) Ident(n *ir.Ident) string {
	if s, ok := gc.hostValueIdent(n); ok {
		return gc.wholeDuration(n.Type, s)
	}
	return gc.evalIdent(n)
}

func (gc *GoIRContext) Binary(n *ir.Binary, left, right string) string {
	if out, ok := goMultiBaseUnitBinary(gc.Ctx.Pkg, n, left, right); ok {
		if n.Op == ast.BinMod {
			gc.RequireImport("math")
		}
		return out
	}
	if out, ok := goUnitRatio(n, left, right); ok {
		return out
	}
	if out, ok := goScalarUnitScale(gc.Ctx.Pkg, n, left, right); ok {
		if strings.Contains(out, "time.") {
			gc.RequireImport("time")
		}
		if strings.Contains(out, "math.") {
			gc.RequireImport("math")
		}
		return out
	}
	// A list, an option or a struct holding one, written out from its type
	// (equal.go).
	if out, ok := goEqualBinary(gc.Ctx.Pkg, n, left, right); ok {
		return out
	}
	// option[T] against a T: Go's option is *T, and comparing the pointer
	// with a value does not compile. Each operand is evaluated once.
	if optLeft, _, ok := OptionCompare(n); ok && !bareCompare(gc.Ctx.Pkg, n) {
		opt, val := left, right
		if !optLeft {
			opt, val = right, left
		}
		eq := "snglOptEq(" + opt + ", " + val + ")"
		if n.Op == ast.BinNeq {
			return "!" + eq
		}
		return eq
	}
	if bareCompare(gc.Ctx.Pkg, n) {
		if ir.IsNullLiteral(n.Left) {
			left = `""`
		}
		if ir.IsNullLiteral(n.Right) {
			right = `""`
		}
	}
	// A divisor the program wrote as zero is a division by zero when it
	// runs, as the interpreter's is; Go refuses one it can see at compile
	// time, so it is handed over as no constant.
	if (n.Op == ast.BinDiv || n.Op == ast.BinMod) && isZeroLiteral(n.Right) {
		right = "func() " + typeToGo(n.Right.ExprType(), gc.site()) + " { return " + right + " }()"
	}
	if n.Op == ast.BinMod && n.Type != nil && n.Type.Kind == ir.TypeFloat {
		// An untyped constant converts to the float64 it is written as.
		if n.Type.Bits == 32 {
			left, right = float32Operand(n.Left, left), float32Operand(n.Right, right)
		}
		return gc.floatMod(n.Type, left, right)
	}
	return "(" + left + " " + irBinaryOp(n.Op) + " " + right + ")"
}

func float32Operand(e ir.Expr, v string) string {
	if _, ok := e.(*ir.Literal); ok {
		return "float32(" + v + ")"
	}
	return v
}

// floatMod is `%` on floats, which Go defines only on integers.
func (gc *GoIRContext) floatMod(t *ir.Type, left, right string) string {
	gc.RequireImport("math")
	if t.Bits == 32 {
		return "float32(math.Mod(float64(" + left + "), float64(" + right + ")))"
	}
	return "math.Mod(" + left + ", " + right + ")"
}

// isZeroLiteral reports whether e is a number literal whose value is zero.
func isZeroLiteral(e ir.Expr) bool {
	lit, ok := e.(*ir.Literal)
	if !ok || lit.Type == nil || (lit.Type.Kind != ir.TypeInt && lit.Type.Kind != ir.TypeFloat) {
		return false
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(lit.Value, "_", ""), 64)
	return err == nil && v == 0
}

// goUnitRatio emits `unit / unit`, which the checker types as the
// dimensionless float the two magnitudes divide to. Both operands are the
// unit's host representation -- an integer time.Duration for a duration -- so
// the bare `/` is Go's integer division and the func returning it does not
// compile against its float64 result.
//
// No conversion out of the representation is needed: it cancels.
func goUnitRatio(n *ir.Binary, left, right string) (string, bool) {
	if !ir.IsUnitRatio(n) {
		return "", false
	}
	return "(float64(" + left + ") / float64(" + right + "))", true
}

// goMultiBaseUnitBinary expands a binary op over each base field of a
// multi-base unit struct, projecting a unit operand's field and using a scalar
// one verbatim. Returns ("", false) when neither operand is such a unit.
func goMultiBaseUnitBinary(pkg *ir.Package, n *ir.Binary, left, right string) (string, bool) {
	ud, ok := multiBaseUnitOperand(pkg, n.Left, n.Right)
	if !ok {
		return "", false
	}
	leftIsStruct := isMultiBaseUnitType(pkg, n.Left.ExprType())
	rightIsStruct := isMultiBaseUnitType(pkg, n.Right.ExprType())
	op := n.Op.String()

	// Equality on two unit structs is fine via Go struct equality.
	if n.Op == ast.BinEq || n.Op == ast.BinNeq {
		return "(" + left + " " + op + " " + right + ")", true
	}

	bases := UnitBases(ud)
	parts := make([]string, 0, len(bases))
	for _, base := range bases {
		field := ExportName(base.Name)
		lhs := left + "." + field
		rhs := right + "." + field
		if !leftIsStruct {
			lhs = baseScalarGo(base, n.Left, left)
		}
		if !rightIsStruct {
			rhs = baseScalarGo(base, n.Right, right)
		}
		if n.Op == ast.BinMod && !base.Integer() {
			parts = append(parts, fmt.Sprintf("%s: %s(math.Mod(float64(%s), float64(%s)))", field, baseGoType(base), lhs, baseGoType(base)+"("+rhs+")"))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s: %s %s %s", field, lhs, op, rhs))
	}
	return fmt.Sprintf("%s{%s}", TypeName(pkg, ud.Name), strings.Join(parts, ", ")), true
}

// baseScalarGo is v, a number a unit is scaled by, in the type base is held
// in, since Go scales neither a float64 by an int nor the reverse. A literal
// is an untyped constant and needs nothing.
func baseScalarGo(base *ir.UnitSuffix, e ir.Expr, v string) string {
	if _, lit := e.(*ir.Literal); lit || e.ExprType().Equal(base.CountType()) {
		return v
	}
	return baseGoType(base) + "(" + v + ")"
}

func (gc *GoIRContext) Unary(n *ir.Unary, operand string) string {
	if n.Op == ast.UnaryNot {
		return "!" + operand
	}
	return "-" + operand
}

// Ternary is a function literal called in place, which evaluates one branch
// as the ternary does. NoTernary lowers a Go program's own ternaries; this is
// the rest, such as html's route holes, whose IR keeps the ternaries the page's
// JavaScript writes and whose server renders them in Go.
func (gc *GoIRContext) Ternary(n *ir.Ternary, cond, then, els string) string {
	return fmt.Sprintf("func() %s { if %s { return %s }; return %s }()", gc.goType(n.ExprType()), cond, then, els)
}

func (gc *GoIRContext) Select(n *ir.Select, operand string) string {
	if n.Field == "length" && ir.HasLength(n.Operand.ExprType()) {
		return "len(" + operand + ")"
	}
	if t := n.Operand.ExprType(); ir.PayloadEnum(gc.Ctx.Pkg, t) != nil {
		return enumSelectGo(gc.Ctx.Pkg, t, n.Field, operand)
	}
	// A Select on a RawFieldAccess ident reads the unexported field directly,
	// so a generated `_test.go` in the same package can touch Model fields.
	if gc.rawFieldAccess(n.Operand) {
		// A MethodFields field is surfaced by platform codegen as a zero-arg
		// method, so the raw read lowers to a method call.
		if gc.methodField(n.Field) {
			return operand + "." + n.Field + "()"
		}
		return operand + "." + n.Field
	}
	// `c.<id>.<prop>` → `c.<id><Prop>()`, the getter platforms emit per
	// (id, prop) binding. Triggered by the outer Select's operand being a
	// Select on a RawFieldAccess Ident: `c.out` is an element ref and
	// `.value` is a prop of the element it names.
	//
	// Not when the inner reads a struct or a unit: `c.state.entry` is a field of a
	// value the component holds, and it rendered as the getter
	// `c.stateEntry()`, which is nobody's method.
	if inner, ok := n.Operand.(*ir.Select); ok {
		if id, ok := inner.Operand.(*ir.Ident); ok && gc.rawFieldAccess(id) && !isStructExpr(gc.Ctx.Pkg, inner) && !isMultiBaseUnitType(gc.Ctx.Pkg, inner.ExprType()) {
			return fmt.Sprintf("%s.%s%s()", id.Name, inner.Field, ExportName(n.Field))
		}
	}
	// `c.<id>[idx].<prop>` → `c.<id>()[idx].<Prop>()`, for an <id> inside a
	// `for` loop, whose per-iteration widgets come back from `<id>()`.
	if idxExpr, ok := n.Operand.(*ir.Index); ok {
		if inner, ok := idxExpr.Operand.(*ir.Select); ok {
			if id, ok := inner.Operand.(*ir.Ident); ok && gc.rawFieldAccess(id) && gc.methodField(inner.Field) {
				return fmt.Sprintf("%s.%s()[%s].%s()", id.Name, inner.Field, gc.EvalExpr(idxExpr.Idx), ExportName(n.Field))
			}
		}
	}
	if field, ok := gc.modelField(n); ok {
		return operand + "." + field
	}
	read := operand + "." + goFieldName(gc.Ctx.Pkg, n.Operand.ExprType(), n.Field)
	if sd, ok := structDefOf(gc.Ctx.Pkg, n.Operand.ExprType()); ok && sd.Foreign.Path != "" && !sd.Foreign.Marked {
		return gc.wholeDuration(n.ExprType(), read)
	}
	return read
}

// structDefOf is the struct a value of t, or of an option of it, is.
func structDefOf(pkg *ir.Package, t *ir.Type) (*ir.StructDef, bool) {
	for t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 {
		t = t.Elems[0]
	}
	if t == nil {
		return nil, false
	}
	sd, ok := t.Decl.In(pkg).(*ir.StructDef)
	return sd, ok
}

// goFieldName is how Go spells field of a value of type t: a struct a go:
// import declared keeps the Go field's own name (`URL`), which ExportName of
// the imported `url` is not.
func goFieldName(pkg *ir.Package, t *ir.Type, field string) string {
	if sd, ok := structDefOf(pkg, t); ok && sd.Foreign.Path != "" {
		if f := ir.FieldNamed(sd.Fields, field); f != nil && f.Foreign.Name != "" {
			return f.Foreign.Name
		}
	}
	return ExportName(field)
}

func (gc *GoIRContext) Index(_ *ir.Index, operand, idx string) string {
	return operand + "[" + idx + "]"
}

func (gc *GoIRContext) ListLit(n *ir.ListLit, elems []string) string {
	elemType := "any"
	if n.Type != nil && n.Type.Kind == ir.TypeList && len(n.Type.Elems) > 0 {
		elemType = gc.goType(n.Type.Elems[0])
	}
	if !slices.ContainsFunc(n.Elems, isSpread) {
		return "[]" + elemType + "{" + strings.Join(elems, ", ") + "}"
	}
	gc.RequireImport("slices")
	var parts, run []string
	flush := func() {
		if len(run) > 0 {
			parts = append(parts, "[]"+elemType+"{"+strings.Join(run, ", ")+"}")
			run = nil
		}
	}
	for i, el := range n.Elems {
		if isSpread(el) {
			flush()
			parts = append(parts, elems[i])
			continue
		}
		run = append(run, elems[i])
	}
	flush()
	return "slices.Concat(" + strings.Join(parts, ", ") + ")"
}

// atGoZero reports whether f holds Go's own zero for it -- nil for an
// option, a zero number, false, "", a struct of those -- which is what a
// composite literal gives a field it leaves out.
func atGoZero(pkg *ir.Package, f ir.FieldInit) bool {
	if ir.IsNullLiteral(f.Value) {
		return true
	}
	if lit, ok := f.Value.(*ir.StructLit); ok {
		return structAtGoZero(pkg, lit)
	}
	lit, ok := f.Value.(*ir.Literal)
	if !ok || lit.Type == nil {
		return false
	}
	switch lit.Type.Kind {
	case ir.TypeString:
		return lit.Value == ""
	case ir.TypeBool:
		return lit.Value == "false"
	case ir.TypeInt, ir.TypeFloat:
		n, err := strconv.ParseFloat(lit.Value, 64)
		return err == nil && n == 0
	}
	return false
}

func structAtGoZero(pkg *ir.Package, lit *ir.StructLit) bool {
	if _, _, ok := ir.EnumLitMember(lit); ok || lit.Type == nil {
		return false
	}
	if sd, ok := lit.Type.Decl.In(pkg).(*ir.StructDef); ok && sd.RefBox {
		return false
	}
	zero := true
	lit.LookFields(func(f ir.FieldInit) { zero = zero && !f.Spread && atGoZero(pkg, f) })
	return zero
}

// OmitsField reports whether a composite literal leaves f to Go's zero.
func (gc *GoIRContext) OmitsField(f ir.FieldInit) bool {
	return !f.Spread && atGoZero(gc.Ctx.Pkg, f)
}

// opaqueC reports whether t is a type a `c:` import declares without its
// fields: a handle, whose value only C makes.
func opaqueC(pkg *ir.Package, t *ir.Type) bool {
	if t == nil {
		return false
	}
	sd, ok := t.Decl.In(pkg).(*ir.StructDef)
	return ok && sd.Foreign.Path == ir.CPath && len(sd.Fields) == 0
}

func isSpread(e ir.Expr) bool {
	_, ok := e.(*ir.Spread)
	return ok
}

func (gc *GoIRContext) MapLit(n *ir.MapLitIR, keys, vals []string) string {
	keyType := "any"
	valType := "any"
	if n.Type != nil && n.Type.Kind == ir.TypeMap && len(n.Type.Elems) == 2 {
		keyType = gc.goType(n.Type.Elems[0])
		valType = gc.goType(n.Type.Elems[1])
	}
	parts := make([]string, len(keys))
	for i := range keys {
		parts[i] = keys[i] + ": " + vals[i]
	}
	return "map[" + keyType + "]" + valType + "{" + strings.Join(parts, ", ") + "}"
}

func (gc *GoIRContext) StructLit(n *ir.StructLit, fieldStrs []string) string {
	if member, _, ok := ir.EnumLitMember(n); ok {
		return enumLitGo(gc.Ctx.Pkg, n.Type, member, fieldStrs[0])
	}
	if isColorStructLit(gc.Ctx.Pkg, n) {
		gc.RequireImport(colorImportPath)
	}
	// A channel has no composite literal either, and for the same reason: the
	// only one that reaches here is the zero the checker synthesizes for an
	// uninitialized `var done go.chan[bool]`, and a channel's zero is nil.
	// `make` is what produces a usable one, which is go.makechan.
	if isChanLit(gc.Ctx.Pkg, n) {
		return "nil"
	}
	// A builder is Go's []byte, and its zero the empty one, typed so that
	// `b := …` declares a []byte.
	if ir.IsBuilder(n.Type) {
		return "[]byte(nil)"
	}
	gc.requireForeignStructImport(n)
	name := gc.structLitTypeName(n)
	if sd, ok := n.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef); ok && sd.RefBox {
		return "&" + strings.TrimPrefix(name, "*") + "{" + strings.Join(gc.structLitParts(n, fieldStrs), ", ") + "}"
	}
	// A native type whose host spelling is a pointer has no composite literal:
	// `*time.Ticker{}` does not parse. Only the empty literal can reach here
	// for one -- it is the zero the checker synthesizes for `var t Ticker`,
	// since a program cannot build a value of a type it only names -- and nil
	// is what that zero is.
	//
	// The panic is the other half of that sentence. If a populated one ever
	// arrives the invariant has changed, and falling through would emit Go
	// that does not parse rather than say so.
	if strings.HasPrefix(name, "*") {
		if len(n.Fields) > 0 {
			panic("golang: composite literal for pointer-spelled native type " + name)
		}
		return "nil"
	}
	// Nor has a C type whose fields C keeps to itself, a handle cgo spells
	// as a pointer or a number by what its typedef says; only its zero
	// reaches here, and that is what `new` makes of either.
	if len(n.Fields) == 0 && opaqueC(gc.Ctx.Pkg, n.Type) {
		return "*new(" + name + ")"
	}
	return name + "{" + strings.Join(gc.structLitParts(n, fieldStrs), ", ") + "}"
}

// structLitParts are n's fields as a composite literal names them.
func (gc *GoIRContext) structLitParts(n *ir.StructLit, fieldStrs []string) []string {
	parts := make([]string, 0, len(n.Fields))
	for i, f := range n.Fields {
		if f.Spread {
			panic("golang: struct spread must be lowered by flatten_struct_spread")
		}
		if gc.OmitsField(f) {
			continue
		}
		parts = append(parts, goFieldName(gc.Ctx.Pkg, n.Type, f.Name)+": "+fieldStrs[i])
	}
	return parts
}

func (gc *GoIRContext) Spread(_ *ir.Spread, operand string) string { return operand }

func (gc *GoIRContext) Call(n *ir.Call) string {
	out := gc.maybeWrapErrorReturn(n, gc.evalCall(n))
	if fn := n.Func.In(gc.Ctx.Pkg); fn != nil && fn.Foreign.Path != "" && !fn.Foreign.Marked {
		return gc.wholeDuration(fn.Return, out)
	}
	return out
}

func (gc *GoIRContext) Conversion(n *ir.Conversion) string { return gc.evalConversion(n) }
func (gc *GoIRContext) Lambda(n *ir.Lambda) string         { return gc.evalLambda(n) }

func (gc *GoIRContext) AssignText(n *ir.Assign, target, value string) string {
	if t := n.Target.ExprType(); n.Op == ast.AssignMod && t != nil && t.Kind == ir.TypeFloat {
		return target + " = " + gc.floatMod(t, target, value)
	}
	if t := n.Target.ExprType(); value == "1" && t != nil && t.Kind == ir.TypeInt {
		switch n.Op {
		case ast.AssignAdd:
			return target + "++"
		case ast.AssignSub:
			return target + "--"
		}
	}
	return target + " " + irAssignOp(n.Op) + " " + value
}
func (gc *GoIRContext) ToggleText(_ *ir.Toggle, target string) string {
	return target + " = !" + target
}
func (gc *GoIRContext) CallStmtLines(n *ir.CallStmt) []string {
	// A placed program's test, and a helper it hands its Test, call the
	// agent's test.
	if gc.placedTests && n.Call != nil && ir.IsTestMethodCall(n.Call) {
		return lowerTestStmt(n, gc)
	}
	if lines, ok := gc.selectLines(n); ok {
		return lines
	}
	if n.Call != nil && n.Call.ErrorMode != ir.ErrorNone {
		if lines := gc.evalErrorAwareCall(n.Call); lines != nil {
			return lines
		}
		if lines := gc.catchAtCall(n.Call); lines != nil {
			return lines
		}
		if lines := gc.raiseFailure(n.Call); lines != nil {
			return lines
		}
	}
	// A C call's result converted to Go's type (cCall) is an expression no
	// statement may discard.
	if fn := n.Call.Func.In(gc.Ctx.Pkg); fn != nil && fn.Foreign.Path == ir.CPath && !fn.IsCCast() && wrapper(&fn.Foreign, gc.calls()) == nil && fn.Return != nil && fn.Return.Kind != ir.TypeVoid {
		return []string{"_ = " + gc.EvalExpr(n.Call)}
	}
	return []string{gc.EvalExpr(n.Call)}
}

// raiseFailure turns a bubbling `fails` native's error result into a raise, so
// the catch block around it recovers it as one.
func (gc *GoIRContext) raiseFailure(call *ir.Call) []string {
	if call.ErrorMode != ir.ErrorBubble || call.Func.In(gc.Ctx.Pkg) == nil || !call.Func.In(gc.Ctx.Pkg).HasErrorReturn {
		return nil
	}
	head := "if __err := " + gc.evalCall(call) + "; __err != nil {"
	if call.Func.In(gc.Ctx.Pkg).Return != nil {
		head = "if _, __err := " + gc.evalCall(call) + "; __err != nil {"
	}
	return []string{head, "\tpanic(ErrorEvent{Message: __err.Error()})", "}"}
}
func (gc *GoIRContext) EmitText(event string, argStrs []string) string {
	return "emit(" + fmt.Sprintf("%q", event) + ", " + strings.Join(argStrs, ", ") + ")"
}

// LocalVarText declares a local. A **numeric** one that is no plain int is
// declared with its type written out rather than left to `:=`, because that is
// where Go's answer and the program's can differ: `:=` takes the *default type* of an untyped
// constant, which is `int` for a whole number and `float64` for a fractional
// one, whatever the declaration said.
//
//	var acc float32 = 1.0   ->  acc := 1.0    // a float64; the next line,
//	                                          // adding a float32, does not compile
//	var acc float  = 2.0    ->  acc := 2      // an int, for the same reason
//
// Every other kind is left inferred, and not out of caution: a string, a bool,
// a struct, a slice each have exactly one Go type that `:=` reads off a
// correctly typed initializer, so an annotation would restate it. It would
// also do harm -- gtk4 emits twice and keeps the run that mentions no `C.`
// symbol, so spelling a widget handle's type is what tips a program out of its
// cgo-free mode.
func (gc *GoIRContext) LocalVarText(n *ir.LocalVar, initStr string) string {
	// Spelled only where the declaration is written with its type: `:=`
	// names no package, and requiring one there left it imported and unused.
	goType := "any"
	if n.Type != nil {
		goType = typeToGo(n.Type, gc.site())
	}
	// `x := nil` is not Go -- an untyped nil has no type to infer one from --
	// and the declared form says the same thing, since nil is the zero of
	// every type that can hold it. The reconcile a reactive slot performs
	// opens each position that way: `var <id> <Comp> = null`, then one branch
	// or the other binds it.
	if n.Init == nil || initStr == "nil" {
		gc.requireTypeImports(n.Type)
		return "var " + n.Name + " " + goType
	}
	if n.Type != nil && n.Type.IsNumeric() && !gc.infersInt(n) {
		gc.requireTypeImports(n.Type)
		return "var " + n.Name + " " + goType + " = " + initStr
	}
	return n.Name + " := " + initStr
}

// infersInt reports whether `:=` gives n the int it is declared as. A Go
// constant the program imports may default to another type: a rune does.
func (gc *GoIRContext) infersInt(n *ir.LocalVar) bool {
	if n.Type.Kind != ir.TypeInt || n.Type.Bits != 0 {
		return false
	}
	foreign := errors.New("foreign")
	return ir.WalkExprs(n.Init, func(e ir.Expr) error {
		if id, ok := e.(*ir.Ident); ok {
			if v, ok := id.Sym.In(gc.Ctx.Pkg).(*ir.Var); ok && v.Foreign.Path != "" {
				return foreign
			}
		}
		return nil
	}) == nil
}

func (gc *GoIRContext) ReturnText(n *ir.Return, valueStr string) string {
	if n.Value != nil {
		return "return " + valueStr
	}
	return "return"
}

func (gc *GoIRContext) ForHead(n *ir.For, iter string) string {
	if n.Label != "" {
		return n.Label + ": " + gc.forHead(n, iter)
	}
	return gc.forHead(n, iter)
}

// BreakText names the loop a labeled break leaves: Go's switch takes a bare
// break as its own.
func (gc *GoIRContext) BreakText(n *ir.Break) string {
	if n.Label != "" {
		return "break " + n.Label
	}
	return "break"
}

func (gc *GoIRContext) forHead(n *ir.For, iter string) string {
	// A loop that declared no variable still needs a counter where Go has no
	// discard for one: `for range xs` covers the element and map forms, but a
	// counted loop counts, so it names a variable the condition reads -- which
	// is also what keeps Go from calling it unused.
	n = WithUnreadVarsDropped(n)
	key := n.Key
	if key == "" {
		key = "__i"
	}
	switch n.IterKind {
	case ir.IterForever:
		// Go's own spelling: `for {` is the condition form below with the
		// condition left out.
		return "for {"
	case ir.IterCondition:
		return "for " + iter + " {"
	case ir.IterCounted:
		c := n.Counted
		start, end := gc.EvalExpr(c.Start), gc.EvalExpr(c.End)
		// `seq.count(n)` -- from zero, by one -- is Go's range over an int
		// (1.22), which counts the same way including the empty case for a
		// bound of zero or less. No temp: range evaluates its operand once.
		if n.Value == "" && c.Step == 1 && start == "0" {
			if key == "__i" {
				return fmt.Sprintf("for range %s {", end)
			}
			return fmt.Sprintf("for %s := range %s {", key, end)
		}
		cmp, step := "<", fmt.Sprintf(" += %d", c.Step)
		switch {
		case c.Step == 1:
			step = "++"
		case c.Step < 0:
			cmp, step = ">", fmt.Sprintf(" -= %d", -c.Step)
		}
		if n.Value != "" {
			// Two variables: Key is the ordinal, Value the number. Both are
			// counters, so the ordinal costs an increment rather than the
			// sequence it would otherwise be indexing into. Go has no
			// compound assignment in a two-name post statement, so the step
			// is spelled as the sum it is.
			next := fmt.Sprintf("%s + %d", n.Value, c.Step)
			if c.Step < 0 {
				next = fmt.Sprintf("%s - %d", n.Value, -c.Step)
			}
			return fmt.Sprintf("for %s, %s, __end := 0, %s, %s; %s %s __end; %s, %s = %s+1, %s {",
				n.Key, n.Value, start, end, n.Value, cmp, n.Key, n.Value, n.Key, next)
		}
		// The end bound is bound to a temp in the init clause: it is an
		// arbitrary expression and the condition reads it once per iteration,
		// where SNGL evaluates the iterable once. A nested counted loop
		// declares its own __end in its own scope.
		return fmt.Sprintf("for %s, __end := %s, %s; %s %s __end; %s%s {",
			key, start, end, key, cmp, key, step)
	case ir.IterMapEntries:
		if n.Key == "" {
			return fmt.Sprintf("for range %s {", iter)
		}
		if n.Value == "" || n.Value == "_" {
			return fmt.Sprintf("for %s := range %s {", n.Key, iter)
		}
		return fmt.Sprintf("for %s, %s := range %s {", n.Key, n.Value, iter)
	case ir.IterIndexed:
		if n.Key == "" {
			return fmt.Sprintf("for range %s {", iter)
		}
		if n.Value == "_" {
			return fmt.Sprintf("for %s := range %s {", n.Key, iter)
		}
		return fmt.Sprintf("for %s, %s := range %s {", n.Key, n.Value, iter)
	default:
		// An iter[T] is a func, and `range` over one yields the element
		// alone; a slice yields (index, element). Which of the two the
		// iterable is, is a Go representation question rather than a shape
		// question, so IterKind does not classify it -- IRTypeToGo makes the
		// same choice from the same type.
		if lazyIter(gc.Ctx.Pkg, n.Iter) {
			if n.Key == "" {
				return fmt.Sprintf("for range %s {", iter)
			}
			return fmt.Sprintf("for %s := range %s {", n.Key, iter)
		}
		if n.Key == "" {
			return fmt.Sprintf("for range %s {", iter)
		}
		return fmt.Sprintf("for _, %s := range %s {", n.Key, iter)
	}
}

// lazyIter reports whether e is spelled as a pull sequence in Go -- an
// iter[T], which IRTypeToGo renders as func(func(T) bool). A list or map
// reaching an iter[T] position carries an ir.Conversion, so this reads the
// expression's own type and not the loop's element type.
func lazyIter(pkg *ir.Package, e ir.Expr) bool {
	if e == nil {
		return false
	}
	t := e.ExprType()
	// A channel ranges like a pull sequence and not like a slice: one variable,
	// the element.
	return t != nil && (t.Kind == ir.TypeIter || isChanType(pkg, t))
}

func (gc *GoIRContext) IfHead(_ *ir.If, cond string) string { return "if " + cond + " {" }
func (gc *GoIRContext) ElseHead() string                    { return "} else {" }
func (gc *GoIRContext) BlockEnd() string                    { return "}" }
func (gc *GoIRContext) Indent() string                      { return "\t" }

func (gc *GoIRContext) MutTargetIdent(n *ir.Ident) string {
	if host, ok := gc.hostValueIdent(n); ok {
		return host
	}
	if _, ok := n.Sym.In(gc.Ctx.Pkg).(*codegen.Receiver); ok {
		return n.Name
	}
	if v, ok := gc.shadowedStateVar(n.Sym.In(gc.Ctx.Pkg)); ok {
		return gc.recvFor(v) + "." + gc.StateFieldName(n.Name)
	}
	sym, kind := gc.Ctx.Resolve(n.Name)
	if kind == codegen.NameStateVar {
		return gc.recvFor(sym) + "." + gc.StateFieldName(n.Name)
	}
	return n.Name
}
func (gc *GoIRContext) MutTargetField(n *ir.Select) string {
	if field, ok := gc.modelField(n); ok {
		return field
	}
	// A test's instance is read raw, so it is written raw: spelled exported,
	// a handler run from a test wrote a field the Model does not declare.
	if gc.rawFieldAccess(n.Operand) {
		return n.Field
	}
	return goFieldName(gc.Ctx.Pkg, n.Operand.ExprType(), n.Field)
}

// modelField reports the Go name for a field selected straight off the model
// receiver, which is the name the platform declared it with.
//
// A platform declares Model fields verbatim -- a node id, a slot, a canvas
// context -- which is what an element-ref Ident already renders. ExportName here spelled the same field
// two different ways depending on which path reached it: read through Select,
// written through MutTargetField. It went unnoticed because ExportName is the
// identity on the synthesized ids (`__n1`), and broke on the first `#id` a
// program wrote -- `m.Inc = widget.NewButton(...)` against a field named
// `inc`, so no fyne or gtk4 program with a tagged widget compiled.
//
// One function for both paths, because two was the bug.
func (gc *GoIRContext) modelField(n *ir.Select) (string, bool) {
	id, ok := n.Operand.(*ir.Ident)
	if !ok {
		return "", false
	}
	// A component instance's record reaches the Model through a field, which is
	// a receiver by another name than RecvName.
	outer := gc.Ctx != nil && gc.Ctx.OuterReceiver != "" && id.Name == gc.Ctx.OuterReceiver
	if _, ok := id.Sym.In(gc.Ctx.Pkg).(*codegen.Receiver); !ok && id.Name != gc.RecvName() && !outer {
		return "", false
	}
	// And it has to *be* the receiver. A binding that merely shares its name
	// shadows it -- `for var m = entry().typeDoc.methods` in a Model whose receiver
	// is `m` -- and its fields are its own type's, exported like any other Go
	// struct's, rather than the Model's unexported state.
	switch sym := id.Sym.In(gc.Ctx.Pkg).(type) {
	case nil, *ir.Component, *codegen.Receiver:
		// A synthesized receiver read carries no symbol.
	case *ir.Param:
		if !sym.Receiver {
			return "", false
		}
	default:
		return "", false
	}
	return n.Field, true
}

func (gc *GoIRContext) StmtPrefix(s ir.Stmt) []string {
	if !gc.EmitLineDirectives {
		return nil
	}
	pos := ir.StmtPos(s)
	if !pos.IsValid() || pos.File == "" {
		return nil
	}
	return []string{fmt.Sprintf("//line %s:%d", lineDirPath(pos.File, gc.LineDirBase), pos.Line)}
}

// lineDirPath rewrites a SNGL source path to resolve from base, the
// directory the emitted .go file lands in. Relative rather than absolute so
// golden output does not vary per machine; anything Rel cannot express is
// left alone.
func lineDirPath(file, base string) string {
	if base == "" {
		return file
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		return file
	}
	absFile, err := filepath.Abs(file)
	if err != nil {
		return file
	}
	rel, err := filepath.Rel(absBase, absFile)
	if err != nil {
		return file
	}
	return rel
}

func (gc *GoIRContext) Scoped(name string) irwalk.Renderer { return gc.WithLocal(name) }

// goFloatLiteral spells a float literal so Go reads it as one. A float whose
// magnitude is whole folds to a spelling with no point in it, and an untyped
// Go constant with no point is an *integer* constant.
//
// Most positions survive that: an assignment to a float64 field, an argument
// to a float64 parameter, or arithmetic against a float64 operand each convert
// the constant from the other half of the expression, and a local now carries
// its declared type (LocalVarText). What is left is the position no type
// annotation reaches -- an element of an `any` composite -- where `[]any{2}`
// boxes an `int` that compares unequal to every float64 beside it, and
// compiles. testdata/go_untyped_constant_types.txtar holds both halves.
//
// It is *not* about `2 / 10`: two literals never reach a backend undivided,
// because the folder answers them first.
//
// A free function because three call sites in this package spell a literal and
// each used to do it for itself.
func goFloatLiteral(v string) string {
	if !strings.ContainsAny(v, ".eE") {
		return v + ".0"
	}
	return v
}

func (gc *GoIRContext) evalLiteral(n *ir.Literal) string {
	if n.Type == nil {
		return n.Value
	}
	switch n.Type.Kind {
	case ir.TypeString:
		return fmt.Sprintf("%q", n.Value)
	case ir.TypeFloat:
		return goFloatLiteral(n.Value)
	case ir.TypeInt, ir.TypeBool:
		return n.Value
	case ir.TypeNull:
		return "nil"
	case ir.TypeUnit:
		if out, ok := LowerUnitLiteralGo(gc.Ctx.Pkg, n); ok {
			gc.requireTypeImports(n.Type)
			return out
		}
		return n.Value
	case ir.TypeStruct:
		if out, ok := LowerTimeLiteralGo(n); ok {
			return out
		}
		if ir.StringReprStruct(n.Type) {
			return fmt.Sprintf("%q", n.Value)
		}
		return n.Value
	default:
		return n.Value
	}
}

func (gc *GoIRContext) evalIdent(n *ir.Ident) string {
	if n.Member != "" {
		if ir.PayloadEnum(gc.Ctx.Pkg, n.Type) != nil {
			return enumLitGo(gc.Ctx.Pkg, n.Type, n.Member, "")
		}
		return fmt.Sprintf("%q", n.Member)
	}
	// i18n plural-category constants: map SNGL names (zero/one/…/other) to
	// the qualified Go runtime names (i18n.PluralZero/PluralOne/…/PluralOther).
	if ir.IsI18nPluralKey(n) {
		if goName := i18nPluralKeyGoName(n.Name); goName != "" {
			gc.RequireImport(SnglI18nImportPath)
			return "i18n." + goName
		}
	}

	// passNoImplicitRecv's synthesized receiver renders as the Model's `m`.
	if _, ok := n.Sym.In(gc.Ctx.Pkg).(*ir.Component); ok {
		return gc.RecvName()
	}
	if _, ok := n.Sym.In(gc.Ctx.Pkg).(*codegen.Receiver); ok {
		return n.Name
	}

	name := n.Name
	// A node handle is stored as a struct field of whatever the scope
	// dispatches through, so it must be qualified: a bare ident would not
	// resolve in the method scope. Asked of both halves, because the two say it
	// in different places -- a lowering pass marks the `__nN` references it
	// synthesizes, while a program's own `#id` is marked on the declaration the
	// checker bound and its reads carry nothing. Neither is in Component.Vars,
	// so Ctx.Resolve below answers for neither.
	//
	// Ahead of Resolve, so it does not see Locals/Renames. That holds only
	// because the two places that deliberately spell a node ref as a local --
	// fyne's localElementRef and gtk4's qualifyNodeExpr -- each build a *fresh*
	// ir.Ident carrying no Sym. Copy one with its Sym instead and the local
	// silently becomes a field read.
	// A free function's body has no receiver holding node handles, nor has
	// a lambda in one: a node
	// placement made is a local of the function that made it, wherever the
	// ident reading it was copied from -- one it declared with no symbol
	// (declarativeState's), or a handler's read of the node it was written
	// on, resolves as nothing else.
	if gc.Ctx.FreeBody || gc.FreeFuncScope {
		_, kind := gc.Ctx.Resolve(name)
		v, _ := n.Sym.In(gc.Ctx.Pkg).(*ir.Var)
		// A var the package holds is that var whatever else the name is: an
		// import's alias, `#c` beside sngl:language/c's `c`, a test's instance `c`,
		// whose reads placement made the program's, and a render slot's
		// `parent` beside a component's var of the name.
		if v != nil && !v.IsConst && gc.Ctx.Pkg != nil && slices.Contains(gc.Ctx.Pkg.Vars, v) {
			return gc.recvFor(v) + "." + gc.StateFieldName(name)
		}
		if kind == codegen.NameLocal || kind == codegen.NameUnknown && (n.IsElementRef || v != nil && v.NodeHandle) {
			return gc.Ctx.RenamedName(name)
		}
	}
	if v, ok := n.Sym.In(gc.Ctx.Pkg).(*ir.Var); ok && v.NodeHandle {
		return gc.NodeRecv(name) + "." + name
	}
	if host, ok := gc.hostValueIdent(n); ok {
		return host
	}
	if n.IsElementRef && n.Synthesized {
		return gc.NodeRecv(name) + "." + name
	}
	if v, ok := gc.shadowedStateVar(n.Sym.In(gc.Ctx.Pkg)); ok {
		return gc.recvFor(v) + "." + gc.StateFieldName(name)
	}
	sym, kind := gc.Ctx.Resolve(name)
	switch kind {
	case codegen.NameLocal:
		return gc.Ctx.RenamedName(name)
	case codegen.NameComputed:
		// A function with no parameters is a computed to resolve, and read
		// as one it is called. Named as a value -- `run(syncHello)`, typed
		// a func -- it is the function, as NameFunc spells one. Either way a
		// func the build emits free has no receiver.
		ref := gc.recvFor(sym) + "." + name
		if gc.FreeFuncScope || gc.Ctx != nil && gc.Ctx.FreeFuncs[name] != "" {
			ref = gc.FreeFuncName(name)
		}
		if t := n.ExprType(); t != nil && t.Kind == ir.TypeFunc {
			return ref
		}
		return ref + "()"
	case codegen.NameStateVar:
		return gc.recvFor(sym) + "." + gc.StateFieldName(name)
	case codegen.NameConst:
		// A component's const is a field of the receiver inside a method the
		// Model dispatches through; a free function has no receiver, and
		// route mode's State holds vars alone.
		if !gc.Ctx.FreeBody && !gc.Ctx.StateFieldsExported && !slices.Contains(gc.Ctx.Pkg.Consts, sym.(*ir.Var)) && (gc.Ctx.Component != nil || gc.Ctx.Surface != nil || gc.Ctx.App) {
			return gc.recvFor(sym) + "." + name
		}
		return name
	case codegen.NameFunc:
		// Named as a value -- `xs.filter(keep)` -- this is a Go method value,
		// which carries its receiver and matches the callback's signature.
		//
		// Spelled the way whoever emits it names it. EmitFuncDef writes
		// fn.Name verbatim, so a reference is verbatim too -- exporting here
		// named a method that was never declared: `m.Inc_click_handler`
		// against `func (m *Model) inc_click_handler()`, which is every
		// promoted handler on a tagged widget.
		//
		// Route mode is the exception, and says so by asking for exported
		// names: writeRouteFuncs renames each func before emitting, because
		// there they are methods on a per-request State struct. Same split as
		// MutTargetIdent makes for a state var.
		//
		// A func emitted free is named the way a call to it is, with no
		// receiver: handed as a value to a component's func-typed prop,
		// `render=encode` came out `m.encode` beside a free `encode`. In
		// a free-function scope every func is one, as every call says.
		if gc.FreeFuncScope || gc.Ctx != nil && gc.Ctx.FreeFuncs[name] != "" {
			return gc.FreeFuncName(name)
		}
		return gc.recvFor(sym) + "." + gc.StateFieldName(name)
	case codegen.NameExternFunc, codegen.NameExternVar:
		return gc.recvFor(sym) + "." + ExportName(name)
	default:
		return name
	}
}

// maybeWrapErrorReturn wraps a native call whose imported signature is
// (T, error), which would otherwise be a 2-value RHS against a 1-value LHS and
// fail to compile. The Go importer records this as `HasErrorReturn`.
//
// The wrap is an IIFE rather than a top-level helper, to avoid threading
// "needs helper" plumbing through every platform's emit pipeline. Errors are
// silently discarded; http.go's `nativeMustOK` logs them instead.
func (gc *GoIRContext) maybeWrapErrorReturn(n *ir.Call, raw string) string {
	if n.Func.In(gc.Ctx.Pkg) == nil || !n.Func.In(gc.Ctx.Pkg).HasErrorReturn || n.Func.In(gc.Ctx.Pkg).Return == nil {
		return raw
	}
	rt := gc.goType(n.Func.In(gc.Ctx.Pkg).Return)
	return fmt.Sprintf("func() %s { v, _ := %s; return v }()", rt, raw)
}

// OffLoopSnapshots is the function literals a scope hands to work leaving
// the event loop, and whether any took a snapshot (OffLoop).
type OffLoopSnapshots struct {
	lambdas map[*ir.Lambda]bool
	// Used says a literal spelled the Model's snapshot methods, which the
	// platform then declares.
	Used bool
}

// SnapshotMethod and SnapshotRefMethod are the Model's methods copying it
// for an off-loop literal, by value and by pointer.
const (
	SnapshotMethod    = "snapshot"
	SnapshotRefMethod = "snapshotRef"
)

// liveModelVar is the local an off-loop literal keeps the Model it was made
// from in, beside the snapshot it reads (OffLoopSnapshots).
const liveModelVar = "__live"

// withLiveModel translates an off-loop literal's body with LiveModel naming
// the Model it was made from.
func (gc *GoIRContext) withLiveModel(n *ir.Lambda) string {
	prev := gc.LiveModel
	gc.LiveModel = liveModelVar
	defer func() { gc.LiveModel = prev }()
	return gc.evalLambda(n)
}

// PostFunc is what a platform whose event loop owns the Model
// (OffLoopSnapshots) declares to answer async.do: it hands a closure to the
// loop, which runs it there.
const PostFunc = "__snglPost"

// RunPostsFunc is what such a platform declares for a test waiting on what
// was posted: it runs the posts that arrive within a duration.
const RunPostsFunc = "__snglRunPosts"

// evalPost spells a post made off the loop: its closure writes the live
// Model, not the snapshot the code around it reads.
func (gc *GoIRContext) evalPost(n *ir.Call) (string, bool) {
	if gc.OffLoop == nil || gc.LiveModel == "" || !lower.IsPost(n.Func.In(gc.Ctx.Pkg)) || len(n.Args) != 1 {
		return "", false
	}
	l, ok := n.Args[0].Value.(*ir.Lambda)
	if !ok {
		return "", false
	}
	inner := *gc
	inner.LiveModel = ""
	body := inner.evalLambda(l)
	head, rest, ok := strings.Cut(body, "{")
	if !ok || head != "func() " {
		return gc.post(n, body), true
	}
	return gc.post(n, "func() {\n\t\t"+postedModel+rest), true
}

func (gc *GoIRContext) post(n *ir.Call, f string) string {
	if n.Func.In(gc.Ctx.Pkg).Intrinsic != lower.AsyncRunIntrinsic {
		return PostFunc + "(" + f + ")"
	}
	gc.RequireImport(asyncRuntime)
	return runPosted(PostFunc, f)
}

func (gc *GoIRContext) evalCall(n *ir.Call) string {
	if out, ok := gc.evalPost(n); ok {
		return out
	}
	if gc.OffLoop != nil && lower.LeavesTheLoop(n.Func.In(gc.Ctx.Pkg)) {
		if gc.OffLoop.lambdas == nil {
			gc.OffLoop.lambdas = map[*ir.Lambda]bool{}
		}
		for _, a := range n.Args {
			if l, ok := a.Value.(*ir.Lambda); ok {
				gc.OffLoop.lambdas[l] = true
			}
		}
	}
	// Ahead of the registry, because make's spelling comes from the call's
	// return type and an emitter is handed only its arguments.
	if out, ok := gc.MakeChanText(n); ok {
		return out
	}
	// Ahead of the registry too: a codec call reads the type it reads or
	// writes, which is the call's and not its arguments'.
	if out, ok := gc.codecCall(n); ok {
		return out
	}
	if out, ok := gc.grpcCall(n); ok {
		return out
	}
	if out, ok := gc.sqlCall(n); ok {
		return out
	}
	if fn := n.Func.In(gc.Ctx.Pkg); fn != nil && fn.Intrinsic == ir.AlertConfirmID {
		return gc.evalConfirm(n)
	}
	// Dispatch by intrinsic ID, never by method name. An unregistered ID falls
	// through to the paths below.
	if out, imports, ok := codegen.EmitIntrinsicCall(gc.Ctx.Pkg, langGo, gc.Ctx.Platform, n, gc.EvalExpr); ok {
		for _, p := range imports {
			gc.RequireImport(p)
		}
		return out
	}
	// Before either call path: a declaration that *is* a Go identifier is one
	// wherever the call site reached it. This used to sit inside the namespace
	// path alone, so `go.httpGet(url)` emitted http.Get and the same call
	// reached through an inlined body emitted `httpGet` -- a name nothing
	// declares.
	if out, ok := gc.nativeCall(n); ok {
		return out
	}

	if out, ok := gc.evalCreateComponent(n); ok {
		return out
	}
	if n.Qualifier != nil && n.Func.In(gc.Ctx.Pkg) != nil {
		if out, ok := gc.evalQualifiedCall(n); ok {
			return out
		}
	}
	// A member nothing declares -- an import that resolved to no package --
	// is named as the call site wrote it.
	if n.Qualifier != nil && n.Func.In(gc.Ctx.Pkg) == nil {
		return n.QualifiedName() + "(" + strings.Join(gc.evalCallArgs(n.Args), ", ") + ")"
	}
	if n.Receiver != nil {
		return gc.evalNamespaceCall(n)
	}

	if n.Func.In(gc.Ctx.Pkg) != nil && n.Func.In(gc.Ctx.Pkg).IsMethod() {
		return gc.evalTypeMethodCall(n)
	}

	if n.Func.In(gc.Ctx.Pkg) != nil {
		fname := n.Func.In(gc.Ctx.Pkg).Name
		args := gc.evalCallArgs(n.Args)

		// A component-scope func is a method on Model, so it must be called
		// through the receiver or it references an undefined identifier.
		fsym, kind := gc.Ctx.Resolve(fname)
		if kind == codegen.NameComputed || kind == codegen.NameFunc {
			// A free-function scope has no Model receiver, so the call uses
			// the exported name. A func not emitted into the lib then yields
			// a clean "undefined" Go error rather than silent bad code.
			if gc.FreeFuncScope || (gc.Ctx != nil && gc.Ctx.FreeFuncs[fname] != "") {
				return gc.FreeFuncName(fname) + "(" + strings.Join(args, ", ") + ")"
			}
			// Route mode emits these as State methods under their exported
			// name, which is also what a reference to one as a value renders
			// (NameFunc below); the Model and instance-record paths keep the
			// name as written.
			return gc.liveRecv(n, gc.recvFor(fsym)) + "." + gc.StateFieldName(fname) + "(" + strings.Join(args, ", ") + ")"
		}

		// A declaration called is never the local or the state a name
		// resolves to, though one shares its name: a paint handler calling
		// the platform's `paint` beside a root's `#paint` called the button.
		if kind != codegen.NameUnknown && (gc.FreeFuncScope || gc.Ctx != nil && gc.Ctx.FreeFuncs[fname] != "") {
			return gc.FreeFuncName(fname) + "(" + strings.Join(args, ", ") + ")"
		}

		codegen.RequireIntrinsicFallback(gc.Ctx.Pkg, langGo, n)
		return fname + "(" + strings.Join(args, ", ") + ")"
	}

	args := gc.evalCallArgs(n.Args)
	if n.Callee != nil {
		return gc.EvalExpr(n.Callee) + "(" + strings.Join(args, ", ") + ")"
	}
	return "(" + strings.Join(args, ", ") + ")"
}

// nativeCall renders a call to a declaration that *is* a Go identifier, and
// reports whether n was one.
//
// #[foreign] is excluded by Marked: that names a declaration this file also
// emits, under that declaration's own name. An unmarked foreign path is the
// other case -- the identifier already exists, so the call becomes a call to
// it and the package it lives in is required here, at the call site rather
// than at the top of whatever library package declared it.
//
// The name is spelled as Go spells it after the import, `http.Get`, which is
// what the path makes available. RequireImport adds the path; nothing here
// derives a qualifier from it, because a Go package's name is not a function
// of its import path. A C function is CInterop's to call (cinterop.go).
func (gc *GoIRContext) nativeCall(n *ir.Call) (string, bool) {
	if n.Func.In(gc.Ctx.Pkg) == nil {
		return "", false
	}
	f := &n.Func.In(gc.Ctx.Pkg).Foreign
	if gc.Wrapping == "" {
		f = spelling(f, gc.calls())
	}
	if f.Path == "" || f.Marked {
		return "", false
	}
	// A cast lower.CMarshal never saw: a library body a pass promoted after
	// it ran, which is the library's own and not rewritten -- c.free's.
	// One a wrapper makes -- a number made a pointer -- is called as any
	// wrapper is.
	if n.Func.In(gc.Ctx.Pkg).IsCCast() && len(n.Args) == 1 && f.Path == ir.CPath {
		return gc.CConvert(ir.NewCConvert(n.Func.In(gc.Ctx.Pkg), n.Args[0].Value)), true
	}
	args := gc.evalCallArgs(n.Args)
	if f.Path == ir.CPath {
		return gc.CCall(n, args), true
	}
	// A wrapper's `#[c.outs]` callback answers the wrapper package's record,
	// field for field the program's, which a function converting it adapts.
	if off := len(args) - len(n.Func.In(gc.Ctx.Pkg).Params); n.Func.In(gc.Ctx.Pkg).Foreign.Path == ir.CPath && off >= 0 {
		for i, p := range n.Func.In(gc.Ctx.Pkg).Params {
			if !p.CStatic || !p.COuts || p.Type == nil || p.Type.Sig == nil {
				continue
			}
			var params, names []string
			for k, sp := range p.Type.Sig.Params {
				a := fmt.Sprintf("a%d", k)
				params = append(params, a+" "+gc.goType(sp.Type))
				names = append(names, a)
			}
			outs := WrapperOutsName(gc.Qualified(f.Path, f.Name), p)
			args[off+i] = "func(" + strings.Join(params, ", ") + ") " + outs + " { return " + outs + "(" + args[off+i] + "(" + strings.Join(names, ", ") + ")) }"
		}
	}
	// A method is written on its receiver, never with its qualifier.
	name := f.Name
	if n.Func.In(gc.Ctx.Pkg).NativeMethod {
		gc.RequireImport(f.Path)
	} else {
		name = gc.Qualified(f.Path, f.Name)
	}
	// Context-taking native call: inject the context expression as the first
	// argument. When the importer flagged HasContextArg, supply
	// gc.Ctx.ContextVar (e.g. "r.Context()"), defaulting to
	// context.Background() when unset.
	if n.Func.In(gc.Ctx.Pkg).HasContextArg {
		ctxVar := ""
		if gc.Ctx != nil {
			ctxVar = gc.Ctx.ContextVar
		}
		if ctxVar == "" {
			ctxVar = "context.Background()"
			gc.RequireImport("context")
		}
		args = append([]string{ctxVar}, args...)
	}
	// `method` says the identifier is invoked on its first argument rather
	// than handed it: `c.Circle(1, 2)` where the default is
	// `canvas.Context.Circle(c, 1, 2)`. Both are valid Go for the same
	// method, and which one a host API wants is the API's to say.
	if n.Func.In(gc.Ctx.Pkg).NativeMethod && len(args) > 0 {
		return args[0] + "." + methodTail(name) + "(" + strings.Join(args[1:], ", ") + ")", true
	}
	call := name + "(" + strings.Join(args, ", ") + ")"
	// A C function's wrapper answers what a held parameter registered as
	// it is, and the program asserts it back (CCall).
	if n.Func.In(gc.Ctx.Pkg).Foreign.Path == ir.CPath && n.Func.In(gc.Ctx.Pkg).ReturnCAlias.IsCHeld() && n.Func.In(gc.Ctx.Pkg).Return != nil && n.Func.In(gc.Ctx.Pkg).Return.Kind == ir.TypeOption {
		call = gc.heldOut(n.Func.In(gc.Ctx.Pkg).Return, call)
	}
	// The record a call taking a `ref` hands back is lower.RefParams's, and
	// the wrapper's own is field for field the same, which Go converts.
	if n.Func.In(gc.Ctx.Pkg).Foreign.Path == ir.CPath && n.Type != nil && n.Type.Kind == ir.TypeStruct && n.Type != n.Func.In(gc.Ctx.Pkg).Return && slices.ContainsFunc(n.Func.In(gc.Ctx.Pkg).Params, func(p *ir.Param) bool { return p.Type != nil && p.Type.Kind == ir.TypeRef }) {
		if sd, ok := n.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef); ok && !sd.IsCStruct() && sd.Foreign.Path == "" {
			call = gc.goType(n.Type) + "(" + call + ")"
		}
	}
	return call, true
}

// methodTail is the last segment of a qualified native name, which is the
// method to call on the receiver: `canvas.Context.Circle` invoked on a
// receiver is `.Circle`, since the package and type come from the receiver's
// own type rather than from the call.
func methodTail(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// evalCreateComponent is lower.CreateComponent(comp, props), which builds a
// component instance: m.render<Comp>(propArgs...), with the prop literal's
// fields reordered to the component's declared prop order.
func (gc *GoIRContext) evalCreateComponent(n *ir.Call) (string, bool) {
	comp := CreateComponentTarget(gc.Ctx.Pkg, n)
	if comp == nil || !ir.IsNodeOpCall(n) || len(n.Args) != 2 {
		return "", false
	}
	var pargs []string
	lit, _ := n.Args[1].Value.(*ir.StructLit)
	for p := range comp.ValueProps() {
		var val ir.Expr
		if lit != nil {
			for _, f := range lit.Fields {
				if f.Name == p.Name {
					val = f.Value
					break
				}
			}
		}
		switch {
		case val != nil:
			pargs = append(pargs, gc.EvalExpr(val))
		case p.Default != nil:
			pargs = append(pargs, gc.EvalExpr(p.Default))
		default:
			// Left out with no default is the type's zero, which is also
			// what a folded literal drops a field for holding: `title=""`
			// arrives as no field at all.
			pargs = append(pargs, ZeroValueGo(gc.goType(p.Type)))
		}
	}
	// A host that builds the component as a record calls the record's ctor,
	// which is a free function: there is no receiver to reach it through, and
	// the instance it returns is what the caller holds.
	if gc.InstanceRecords && ir.RuntimeInstance(gc.Ctx.Pkg, comp) {
		pargs = append([]string{gc.ModelRef()}, pargs...)
		return ComponentInstanceCtor(comp.Name) + "(" + strings.Join(pargs, ", ") + ")", true
	}
	return gc.RecvName() + "." + ComponentRenderMethod(comp.Name) + "(" + strings.Join(pargs, ", ") + ")", true
}

// evalQualifiedCall is a call named through an import, where the import still
// means something in Go. A SNGL package's declarations are emitted into this
// very Go package, so the alias names nothing Go has, and the call is an
// ordinary one: false. The alias survives only for a native import, which
// nativeCall answers before this.
func (gc *GoIRContext) evalQualifiedCall(n *ir.Call) (string, bool) {
	// An i18n.* entry point is the runtime package's.
	if ir.IsI18nCall(n) {
		if result := goBuiltinMethodFromArgs("i18n."+n.Func.In(gc.Ctx.Pkg).Name, gc.evalCallArgs(n.Args)); result != "" {
			gc.RequireImport(SnglI18nImportPath)
			return result, true
		}
	}
	return "", false
}

func (gc *GoIRContext) evalNamespaceCall(n *ir.Call) string {
	receiver := gc.EvalExpr(n.Receiver)
	args := gc.evalCallArgs(n.Args)

	if n.Func.In(gc.Ctx.Pkg) != nil {
		fname := n.Func.In(gc.Ctx.Pkg).Name
		qualName := n.Func.In(gc.Ctx.Pkg).RecvName() + "." + fname
		allArgs := append([]string{receiver}, args...)
		if result := goBuiltinMethodFromArgs(qualName, allArgs); result != "" {
			return result
		}
		if result := goBuiltinMethodFromArgs("*."+fname, allArgs); result != "" {
			return result
		}

		codegen.RequireIntrinsicFallback(gc.Ctx.Pkg, langGo, n)
		return receiver + "." + fname + "(" + strings.Join(args, ", ") + ")"
	}

	return receiver + "(" + strings.Join(args, ", ") + ")"
}

// isStructExpr reports whether an expression reads a plain struct — a value a
// component holds, as opposed to an element ref, which reads as a component.
// An untyped expression is not one: hand-built IR carries no types, and the
// getter form is the older behavior to fall back on.
func isStructExpr(pkg *ir.Package, e ir.Expr) bool {
	t := e.ExprType()
	if t == nil || t.Kind != ir.TypeStruct {
		return false
	}
	sd, ok := t.Decl.In(pkg).(*ir.StructDef)
	return ok && sd.Builtin == ir.BuiltinNone
}

func (gc *GoIRContext) evalTypeMethodCall(n *ir.Call) string {
	method := n.Func.In(gc.Ctx.Pkg).Name
	receiverName := n.Func.In(gc.Ctx.Pkg).RecvName()
	qualName := receiverName + "." + method

	if receiverName == "Alert" {
		return gc.evalAlertCall(method, n.Args)
	}

	args := gc.evalCallArgs(n.Args)

	if result := goBuiltinMethodFromArgs(qualName, args); result != "" {
		return result
	}
	if result := goBuiltinMethodFromArgs("*."+method, args); result != "" {
		return result
	}

	// Resolved once here rather than by each branch's own name search.
	var pkg *ir.Package
	if gc.Ctx != nil {
		pkg = gc.Ctx.Pkg
	}
	_, resolved := codegen.OwnerMethod(pkg, receiverName, method)

	// Go allows no methods on int/float/string/bool, so a user-attached method
	// on one lifts to a free `TypeNameMethodName` function.
	if isPrimitiveTypeName(receiverName) && resolved {
		goName := gc.liftedMethodName(receiverName, method)
		if gc.Ctx.StateFieldsExported {
			goName = gc.RecvName() + "." + goName
		}
		return goName + "(" + strings.Join(gc.withModelArg(n.Func.In(pkg), args), ", ") + ")"
	}

	// Bubbletea/Fyne emit an owner's funcs as methods on their Model, so a
	// call on one has to dispatch through `m`. The receiver naming the
	// component being emitted is the plain case; the other is a clone the
	// inliner hoisted onto main or onto a window, whose receiver still names
	// the component it was written in -- a declaration pkg.Components no
	// longer lists -- while the definition is a member of the emitting scope.
	//
	// What says so is the *receiver*, not which owner holds the func. It was
	// the owner while a window owned funcs: a clone hoisted into a window body
	// was a window's, and only a genuine top-level method on a user type was
	// the package's. A window owns nothing now, so both are pkg.Funcs and
	// `!owner.IsPackage()` could not tell them apart -- `step__inst0` came out
	// of the call site as the free `MainStep__inst0(m, n)` beside the
	// `func (m *Model) step__inst0` the same build emitted.
	//
	// LiftsToFreeFunc is that question and is already the emit loops' answer,
	// so the definition and the call site now read one rule. A receiver naming
	// nothing the package declares is the hoisted clone: the component it
	// names is gone, and there is no Go type to attach the method to.
	if gc.Ctx != nil && (gc.Ctx.Component != nil && gc.Ctx.Component.Name == receiverName ||
		resolved && !LiftsToFreeFunc(pkg, n.Func.In(pkg))) {
		// A method-form call threads the receiver as args[0]; a zero-arg
		// computed referenced by name carries none, and still dispatches
		// through `m` rather than lifting to a free func.
		//
		// Which receiver, though, is whichever one the call wrote. In an
		// ordinary body that is the Model; in a test body the instance is a
		// local the test named, so `screen.tick()` dispatches through
		// `screen` -- rawFieldAccess is the set the test lowering binds, and
		// asking only whether args[0] spells the Model gave `m.tick(screen)`
		// against a receiver no test file declares.
		name := gc.StateFieldName(method)
		if len(args) >= 1 && (args[0] == gc.RecvName() || gc.rawFieldAccess(n.Args[0].Value)) {
			return gc.liveRecv(n, args[0]) + "." + name + "(" + strings.Join(args[1:], ", ") + ")"
		}
		// Inside a component instance record, a method the component does
		// not declare is the Model's: a write there updating the page calls
		// the root's functions through what holds the record.
		return gc.liveRecv(n, gc.recvFor(n.Func.In(pkg))) + "." + name + "(" + strings.Join(args, ", ") + ")"
	}

	// In a test body the component instance is a local — `c := newTestComponent()`
	// — so a call on it dispatches through that local. Lifting it to a free
	// function instead gave `MainPress(c, k)` for what is a method on Model.
	if len(n.Args) > 0 && gc.rawFieldAccess(n.Args[0].Value) && len(args) > 0 {
		return args[0] + "." + method + "(" + strings.Join(args[1:], ", ") + ")"
	}

	// Lifted to a free `ReceiverName + MethodName(args...)`: otherwise a
	// static-form call like `S.helper(5)` falls through to `args[0].method()`,
	// where args[0] is the first explicit arg rather than a receiver.
	if resolved {
		goName := gc.liftedMethodName(receiverName, method)
		if gc.Ctx.StateFieldsExported {
			goName = gc.RecvName() + "." + goName
		}
		args = gc.withModelArg(n.Func.In(pkg), args)
		for i := range args {
			args[i] = gc.liveRecv(n, args[i])
		}
		return goName + "(" + strings.Join(args, ", ") + ")"
	}

	codegen.RequireIntrinsicFallback(pkg, langGo, n)
	if len(args) == 0 {
		return "/* unresolved method " + qualName + " */"
	}
	return args[0] + "." + method + "(" + strings.Join(args[1:], ", ") + ")"
}

// withModelArg appends the Model to a lifted type method's arguments when its
// signature declares the parameter. EmitTypeMethodDef reads the same map, so
// the two cannot disagree about the arity.
func (gc *GoIRContext) withModelArg(fn *ir.Func, args []string) []string {
	if gc.Ctx == nil || !gc.Ctx.ModelParamFuncs[fn] {
		return args
	}
	return append(append([]string{}, args...), gc.ModelArg())
}

// rawFieldAccess reports whether e is an ident flagged in gc.Ctx.RawFieldAccess
// (nil-safe). A test runner sets it for the receiver ident so field accesses
// bypass ExportName / method-getter lowering.
func (gc *GoIRContext) rawFieldAccess(e ir.Expr) bool {
	id, ok := e.(*ir.Ident)
	if !ok {
		return false
	}
	return gc.Ctx != nil && gc.Ctx.RawFieldAccess != nil && gc.Ctx.RawFieldAccess[id.Name]
}

// methodField reports whether a field name is flagged in gc.Ctx.MethodFields
// (nil-safe); such a field lowers to a zero-arg method call.
func (gc *GoIRContext) methodField(field string) bool {
	return gc.Ctx != nil && gc.Ctx.MethodFields != nil && gc.Ctx.MethodFields[field]
}

// isPrimitiveTypeName reports whether a SNGL receiver type name refers to a
// primitive type whose Go representation cannot host methods directly.
func isPrimitiveTypeName(name string) bool {
	switch name {
	case "int", "float", "bool", "string", "list", "option":
		return true
	}
	return false
}

// evalErrorAwareCall emits Go statements for a fallible call whose error
// handler effect analysis resolved. Only error.raise is recognized; anything
// else returns nil and the caller falls back to the expression path.
func (gc *GoIRContext) evalErrorAwareCall(call *ir.Call) []string {
	if call == nil || call.Func.In(gc.Ctx.Pkg) == nil {
		return nil
	}
	if !ir.IsErrorRaiseFunc(call.Func.In(gc.Ctx.Pkg)) {
		return nil
	}
	msg := `""`
	kind := `""`
	if len(call.Args) >= 1 {
		msg = gc.EvalExpr(call.Args[0].Value)
	}
	if len(call.Args) >= 2 {
		kind = gc.EvalExpr(call.Args[1].Value)
	}
	evt := fmt.Sprintf("ErrorEvent{Message: %s, Kind: %s}", msg, kind)

	switch call.ErrorMode {
	case ir.ErrorPropagateNative, ir.ErrorBubble:
		// catchAtCall's recover is what stops a bubbling panic.
		return []string{"panic(" + evt + ")"}
	case ir.ErrorInvokeAndTerminate:
		if call.ResolvedHandler == nil {
			return []string{"panic(" + evt + ")"}
		}
		return gc.emitHandlerInvoke(evt, call.ResolvedHandler)
	case ir.ErrorPerCall:
		if call.ErrorHandler == nil {
			return []string{"_ = " + evt}
		}
		return gc.emitHandlerInvoke(evt, call.ErrorHandler)
	}
	return nil
}

// catchAtCall emits a call to a fallible function whose raise a handler at
// this site catches: the call's own @error, or the boundary or window one it
// resolved to. The raise is a panic by the time it leaves the callee, so the
// call runs under a recover, and a panic that is not a raise is re-panicked.
// A `fails` native reports through its error result instead.
func (gc *GoIRContext) catchAtCall(call *ir.Call) []string {
	handler := ir.CatchingHandler(call)
	if handler == nil {
		return nil
	}
	param := ""
	if len(handler.Params) > 0 {
		param = handler.Params[0].Name
	}
	body := func(indent string) []string {
		var out []string
		for _, stmt := range handler.Block {
			for _, l := range gc.EvalStmt(stmt) {
				out = append(out, indent+l)
			}
		}
		return out
	}
	if call.Func.In(gc.Ctx.Pkg) != nil && call.Func.In(gc.Ctx.Pkg).HasErrorReturn {
		raw := gc.evalCall(call)
		head := "if __err := " + raw + "; __err != nil {"
		if call.Func.In(gc.Ctx.Pkg).Return != nil {
			head = "if _, __err := " + raw + "; __err != nil {"
		}
		lines := []string{head}
		indent := "\t"
		wrap := ir.BlockReturns(handler.Block)
		if wrap {
			lines = append(lines, "\tfunc() {")
			indent = "\t\t"
		}
		if param != "" {
			lines = append(lines,
				indent+param+" := ErrorEvent{Message: __err.Error()}",
				indent+"_ = "+param)
		}
		lines = append(lines, body(indent)...)
		if wrap {
			lines = append(lines, "\t}()")
		}
		return append(lines, "}")
	}
	bind := "_"
	if param != "" {
		bind = param
	}
	lines := []string{
		"func() {",
		"\tdefer func() {",
		"\t\t__r := recover()",
		"\t\tif __r == nil {",
		"\t\t\treturn",
		"\t\t}",
		"\t\t" + bind + ", __ok := __r.(ErrorEvent)",
		"\t\tif !__ok {",
		"\t\t\tpanic(__r)",
		"\t\t}",
	}
	if param != "" {
		lines = append(lines, "\t\t_ = "+param)
	}
	lines = append(lines, body("\t\t")...)
	return append(lines,
		"\t}()",
		"\t"+gc.EvalExpr(call),
		"}()")
}

// Catch renders a catch block as a closure called in place, whose deferred
// recover runs the handler for an ErrorEvent and re-panics anything else. A
// closure rather than a helper taking two, so nothing has to declare the
// helper, and a `return` in the body ends the event handler it was written in.
func (gc *GoIRContext) Catch(n *ir.If, body []string) []string {
	h := n.Catch
	bind := "_"
	if h != nil && len(h.Params) > 0 {
		bind = h.Params[0].Name
	}
	lines := []string{
		"func() {",
		"\tdefer func() {",
		"\t\t__r := recover()",
		"\t\tif __r == nil {",
		"\t\t\treturn",
		"\t\t}",
		"\t\t" + bind + ", __ok := __r.(ErrorEvent)",
		"\t\tif !__ok {",
		"\t\t\tpanic(__r)",
		"\t\t}",
	}
	if bind != "_" {
		lines = append(lines, "\t\t_ = "+bind)
	}
	if h != nil {
		for _, stmt := range h.Block {
			for _, l := range gc.EvalStmt(stmt) {
				lines = append(lines, "\t\t"+l)
			}
		}
	}
	lines = append(lines, "\t}()")
	for _, l := range body {
		lines = append(lines, "\t"+l)
	}
	return append(lines, "}()")
}

// Finally renders a finally block as a closure deferring it, which runs
// however the body ends, a panic carrying a raise included.
func (gc *GoIRContext) Finally(_ *ir.If, body, finally []string) []string {
	lines := []string{"func() {", "\tdefer func() {"}
	lines = append(lines, irwalk.IndentLines("\t\t", finally)...)
	lines = append(lines, "\t}()")
	lines = append(lines, irwalk.IndentLines("\t", body)...)
	return append(lines, "}()")
}

// emitHandlerInvoke declares the event variable and inlines the handler body,
// wrapped in a Go lexical block so the variable does not leak. It is what a
// raise no catch block covers gets: a direct raise with a per-call handler,
// or one in a view body, where there is no event handler to end.
func (gc *GoIRContext) emitHandlerInvoke(evt string, handler *ir.Func) []string {
	paramName := "e"
	if handler != nil && len(handler.Params) > 0 {
		paramName = handler.Params[0].Name
	}
	// A `return` in the handler ends the handler, not the function it was
	// inlined into, so a body holding one is a closure called in place.
	open, closeLine := "{", "}"
	if ir.BlockReturns(handler.Block) {
		open, closeLine = "func() {", "}()"
	}
	lines := []string{
		open,
		fmt.Sprintf("\t%s := %s", paramName, evt),
		fmt.Sprintf("\t_ = %s", paramName),
	}
	for _, stmt := range handler.Block {
		for _, l := range gc.EvalStmt(stmt) {
			lines = append(lines, "\t"+l)
		}
	}
	lines = append(lines, closeLine)
	return lines
}

func (gc *GoIRContext) evalConfirm(n *ir.Call) string {
	ask, imports, ok := codegen.EmitIntrinsicCall(gc.Ctx.Pkg, langGo, gc.Ctx.Platform, n, gc.EvalExpr)
	if !ok {
		codegen.RequireIntrinsicFallback(gc.Ctx.Pkg, langGo, n)
	}
	for _, imp := range imports {
		gc.RequireImport(imp)
	}
	hook := codegen.ConfirmHook(n)
	if hook == nil {
		return ask
	}
	return fmt.Sprintf("func() bool { if __snglH := %s; __snglH != nil { return (*__snglH)(%s) }; return %s }()", gc.EvalExpr(hook), gc.EvalExpr(n.Args[0].Value), ask)
}

func (gc *GoIRContext) evalAlertCall(method string, args []ir.CallArg) string {
	if gc.AlertFunc != nil {
		return strings.Join(gc.AlertFunc(gc, method, args), "; ")
	}
	switch method {
	case "toast":
		msg := gc.EvalExpr(args[0].Value)
		variant := `"info"`
		if len(args) > 1 {
			variant = gc.EvalExpr(args[1].Value)
		}
		return fmt.Sprintf("m.toasts = append(m.toasts, snglToast{%s, %s})", msg, variant)
	case "info", "warn", "error":
		msg := gc.EvalExpr(args[0].Value)
		return fmt.Sprintf("m.toasts = append(m.toasts, snglToast{%s, %q})", msg, method)
	}
	return "// unsupported Alert." + method
}

func (gc *GoIRContext) evalConversion(n *ir.Conversion) string {
	if ir.IsNullToFuncConv(n) {
		return nullFuncStubGo(gc.Ctx.Pkg, n.Type)
	}
	if n.Type != nil && n.Type.Kind == ir.TypeNative {
		if ref, ok := n.Type.Meta.(ir.NativeTypeRef); ok && ref.CgoC {
			// An empty Name gives a bare unsafe.Pointer(y), for void* args.
			gc.RequireImport("unsafe")
			if ref.Name == "" {
				return "unsafe.Pointer(" + gc.EvalExpr(n.Operand) + ")"
			}
			return "(" + gc.goType(n.Type) + ")(unsafe.Pointer(" + gc.EvalExpr(n.Operand) + "))"
		}
		return gc.goType(n.Type) + "(" + gc.EvalExpr(n.Operand) + ")"
	}
	// Go's `time.Time("...")` cast does not compile, so route a temporal
	// conversion through the parse helpers.
	if n.Type != nil {
		if lit, ok := n.Operand.(*ir.Literal); ok {
			if s, ok2 := LowerTypedLiteralGo(lit, n.Type); ok2 {
				return s
			}
		}
		// And a computed string the same way: the helper is what reads one.
		if src := n.Operand.ExprType(); src != nil && src.Kind == ir.TypeString {
			switch {
			case ir.IsDateStruct(n.Type):
				return "mustParseDate(" + gc.EvalExpr(n.Operand) + ")"
			case ir.IsTimeStruct(n.Type):
				return "mustParseTime(" + gc.EvalExpr(n.Operand) + ")"
			case ir.IsDateTimeStruct(n.Type):
				return "mustParseDateTime(" + gc.EvalExpr(n.Operand) + ")"
			}
		}
	}
	// `null` into a nillable target takes Go's untyped nil directly: plain
	// conversion would give `*string(nil)`, which is not valid Go.
	if lit, ok := n.Operand.(*ir.Literal); ok && lit.Type != nil && lit.Type.Kind == ir.TypeNull {
		if n.Type != nil {
			if BareOption(gc.Ctx.Pkg, n.Type) {
				return `""`
			}
			switch n.Type.Kind {
			case ir.TypeOption, ir.TypeRef, ir.TypeMap, ir.TypeList, ir.TypeFunc:
				return "nil"
			}
		}
	}
	// A list flowing into an iter[T] position becomes the pull sequence that
	// type is. slices.Values is that, in the standard library: it yields the
	// slice's elements one at a time and copies nothing.
	if n.Type != nil && n.Type.Kind == ir.TypeIter && len(n.Type.Elems) == 1 {
		if src := n.Operand.ExprType(); src != nil && src.Kind == ir.TypeList {
			gc.RequireImport("slices")
			return "slices.Values(" + gc.EvalExpr(n.Operand) + ")"
		}
	}
	// A narrowed option: Go's option[T] is *T, so reading it as the T a null
	// test proved it to be is the star.
	// The whole deref is parenthesized, not just its operand: `*` binds looser
	// than a selector, so `*(m.h.Inner).Value` is a deref OF the field and Go
	// rejects it. The branch's own fixture read a narrowed path as a call
	// argument, where nothing follows the unwrap and either spelling compiles.
	if ir.IsOptionUnwrap(n) {
		if BareOption(gc.Ctx.Pkg, n.Operand.ExprType()) {
			return gc.EvalExpr(n.Operand)
		}
		return "(*(" + gc.EvalExpr(n.Operand) + "))"
	}
	// And the promotion the other way. Not `&(x)`: `&` needs an addressable
	// operand, so `&f()` does not compile -- and where it would compile it is
	// wrong, because it aliases. A SNGL struct is a value, so `h.inner = b`
	// must not let a later write to `b` reach h. The helper takes its argument
	// by value and addresses the copy, which answers both at once.
	if ir.IsOptionWrap(n) {
		if BareOption(gc.Ctx.Pkg, n.Type) {
			return gc.EvalExpr(n.Operand)
		}
		// A literal is Go's int or float64 to snglSome's inference, which a
		// sized option is not: `snglSome(264)` is a *int.
		if _, lit := n.Operand.(*ir.Literal); lit && n.Type != nil && len(n.Type.Elems) == 1 && n.Type.Elems[0].IsSized() {
			return "snglSome[" + gc.goType(n.Type.Elems[0]) + "](" + gc.EvalExpr(n.Operand) + ")"
		}
		return "snglSome(" + gc.EvalExpr(n.Operand) + ")"
	}
	// An option put into an option of itself is a wrap too, which
	// ir.IsOptionWrap leaves out since every other target holds one option
	// as both: Go's is a pointer to the pointer, and a conversion of *T to
	// **T does not compile. An async.query over an option[T] answer holds
	// its value so.
	if src := n.Operand.ExprType(); src != nil && src.Kind == ir.TypeOption && n.Type != nil && n.Type.Kind == ir.TypeOption && len(n.Type.Elems) == 1 && src.Equal(n.Type.Elems[0]) {
		return "snglSome(" + gc.EvalExpr(n.Operand) + ")"
	}
	goType := typeToGo(n.Type, gc.site())
	operand := gc.EvalExpr(n.Operand)
	if src, dst, ok := ir.NumericListConversion(n); ok {
		gc.requireTypeImports(n.Type)
		srcGo, elemGo := gc.goType(src), gc.goType(dst.Elems[0])
		return "func(s " + srcGo + ") " + goType + " { out := make(" + goType + ", len(s)); " +
			"for i, v := range s { out[i] = " + elemGo + "(v) }; return out }(" + operand + ")"
	}
	// An enum is the string of its member's name, and its number is the
	// index of that member in the order the enum declares them.
	if src := n.Operand.ExprType(); src != nil && src.Kind == ir.TypeEnum && n.Type != nil && (n.Type.Kind == ir.TypeInt || n.Type.Kind == ir.TypeFloat) {
		if ed, ok := src.Decl.In(gc.Ctx.Pkg).(*ir.EnumDef); ok && !ed.Carries() {
			names := make([]string, len(ed.Members))
			for i, m := range ed.Members {
				names[i] = strconv.Quote(m.Name)
			}
			gc.RequireImport("slices")
			return goType + "(slices.Index([]string{" + strings.Join(names, ", ") + "}, " + operand + "))"
		}
	}
	// Go's string(int) builds a single-rune string.
	if n.Type != nil && n.Type.Kind == ir.TypeString {
		if ud := UnitStringConversion(gc.Ctx.Pkg, n); ud != nil {
			return UnitStringFn(ud) + "(" + operand + ")"
		}
		if code, imports, ok := codegen.ColorStringConversion(gc.Ctx.Pkg, langGo, n, gc.EvalExpr); ok {
			for _, imp := range imports {
				gc.RequireImport(imp)
			}
			return code
		}
		// An enum value is the string of its member's name already.
		if src := n.Operand.ExprType(); src != nil && src.Kind == ir.TypeEnum {
			return operand
		}
		// A date, time or datetime is the literal it was written as on every
		// other target, since each holds it as that string. Go holds a
		// time.Time, so it writes the same spelling back: fmt.Sprint wrote
		// "2024-03-05 00:00:00 +0000 UTC".
		if src := n.Operand.ExprType(); src != nil {
			switch {
			case ir.IsColorStruct(src):
				return gc.ColorString(operand)
			case ir.IsDateStruct(src):
				return operand + `.Format("2006-01-02")`
			case ir.IsDateTimeStruct(src):
				gc.RequireImport("time")
				return operand + ".Format(time.RFC3339)"
			case ir.IsTimeStruct(src):
				// HH:MM, or HH:MM:SS where it has seconds: the two spellings
				// a time literal takes.
				gc.RequireImport("time")
				return "func(t time.Time) string { if t.Second() == 0 { return t.Format(\"15:04\") }; return t.Format(\"15:04:05\") }(" + operand + ")"
			}
		}
		gc.RequireImport("fmt")
		return "fmt.Sprint(" + operand + ")"
	}
	if parse := StringToNumberHelper(n); parse != "" {
		return parse + "(" + operand + ")"
	}
	if expr := gc.durationToNumber(n, goType, operand); expr != "" {
		return expr
	}
	// `*T(x)` is invalid; `(*T)(x)` is the valid form.
	gc.requireTypeImports(n.Type)
	if strings.HasPrefix(goType, "*") || strings.HasPrefix(goType, "[") || strings.HasPrefix(goType, "map[") {
		return "(" + goType + ")(" + operand + ")"
	}
	return goType + "(" + operand + ")"
}

// durationToNumber converts a duration out of Go's representation of one, or
// returns "" for any other conversion. A time.Duration counts nanoseconds
// while `duration` declares its base as ms, so a cast here divides where every
// other target, holding a plain number of ms, does not.
func (gc *GoIRContext) durationToNumber(n *ir.Conversion, goType, operand string) string {
	if n.Type == nil || n.Operand == nil {
		return ""
	}
	if ClassifyUnit(unitDeclOf(gc.Ctx.Pkg, n.Operand.ExprType())) != UnitDuration {
		return ""
	}
	switch n.Type.Kind {
	case ir.TypeInt, ir.TypeFloat:
		gc.RequireImport("time")
		return goType + "(" + operand + " / time.Millisecond)"
	}
	return ""
}

// nullFuncStubGo is a callable substitute for a null func: it returns the
// declared return type's zero value.
func nullFuncStubGo(pkg *ir.Package, t *ir.Type) string {
	if t == nil || t.Sig == nil {
		return "nil"
	}
	sig := t.Sig
	params := make([]string, len(sig.Params))
	for i, p := range sig.Params {
		pt := "any"
		if p != nil && p.Type != nil {
			pt = IRTypeToGo(pkg, p.Type)
		}
		params[i] = "_ " + pt
	}
	ret := ""
	body := ""
	if sig.Return != nil && sig.Return.Kind != ir.TypeInvalid {
		retGo := IRTypeToGo(pkg, sig.Return)
		ret = " " + retGo
		body = " return " + ZeroValueGo(retGo) + " "
	}
	return "func(" + strings.Join(params, ", ") + ")" + ret + " {" + body + "}"
}

// isColorStructLit reports whether a struct literal is a `color{r,g,b,a}`
// (including the lowered form of a #rrggbb literal), by type or by Def name.
func isColorStructLit(pkg *ir.Package, n *ir.StructLit) bool {
	if n == nil {
		return false
	}
	if ir.IsColorStruct(n.Type) {
		return true
	}
	return n.Def.In(pkg) != nil && n.Def.In(pkg).Name == "color"
}

// isChanLit reports whether a literal's type is a channel, resolving the
// declaration the way structLitTypeName does -- a synthesized zero carries the
// type on n.Type and leaves Def nil.
func isChanLit(pkg *ir.Package, n *ir.StructLit) bool {
	if n == nil {
		return false
	}
	def := n.Def.In(pkg)
	if def == nil && n.Type != nil {
		if sd, ok := n.Type.Decl.In(pkg).(*ir.StructDef); ok {
			def = sd
		}
	}
	return def != nil && def.Intrinsic == chanIntrinsic
}

// chanIntrinsic is sngl:language/go's `chan[T]`: Go's `chan T`, which SNGL
// declares as a struct it cannot describe.
const chanIntrinsic = "go:chan"

// isChanType reports whether t is a `chan[T]`.
func isChanType(pkg *ir.Package, t *ir.Type) bool {
	if t == nil || t.Kind != ir.TypeStruct {
		return false
	}
	sd, _ := t.Decl.In(pkg).(*ir.StructDef)
	return sd != nil && sd.Intrinsic == chanIntrinsic
}

// structLitTypeName picks the Go type prefix for a struct literal. An
// anonymous struct materializes an inline `struct { … }`, since Go rejects a
// bare `{…}` literal.
// requireForeignStructImport registers the package a literal of a Go type is
// spelled from: a folded `go:` value reaches the file as `pkg.Item{…}` with no
// call beside it to have registered pkg.
func (gc *GoIRContext) requireForeignStructImport(n *ir.StructLit) {
	sd := n.Def.In(gc.Ctx.Pkg)
	if sd == nil && n.Type != nil {
		sd, _ = n.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef)
	}
	if sd == nil || sd.Foreign.Name == "" || sd.Foreign.Marked {
		return
	}
	if p := spelling(&sd.Foreign, gc.calls()).Path; p != "" && p != "C" {
		gc.RequireImport(p)
	}
}

// TypeImports is every package IRTypeToGo's spelling of t names: a struct
// declaration's field types are spelled with no expression beside them to
// have required one.
func TypeImports(pkg *ir.Package, t *ir.Type) []string { return typeImports(pkg, t, ir.CCallsWrapper) }

// typeImports is TypeImports for a build calling C as calls says.
func typeImports(pkg *ir.Package, t *ir.Type, calls ir.CCalls) []string {
	var out []string
	add := func(p string) {
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	t.Any(func(e *ir.Type) bool {
		switch {
		case ir.IsColorStruct(e):
			add(colorImportPath)
		case ir.IsDateStruct(e) || ir.IsTimeStruct(e) || ir.IsDateTimeStruct(e):
			add("time")
		case ClassifyUnit(unitDeclOf(pkg, e)) == UnitDuration:
			add("time")
		default:
			if sd, ok := e.Decl.In(pkg).(*ir.StructDef); ok && wrapper(&sd.Foreign, calls) != nil {
				add(wrapper(&sd.Foreign, calls).Path)
			} else if calls == ir.CCallsPurego && ok && sd.Foreign.C != nil && !sd.IsCStruct() {
				add("unsafe")
			} else if ct := ir.CTypeOf(e); ct != nil && strings.Contains(CTypeToGo(ct), "unsafe.") {
				add("unsafe")
			} else if sd, ok := e.Decl.In(pkg).(*ir.StructDef); ok && sd.Foreign.Name != "" && !sd.Foreign.Marked && sd.Foreign.Path != "" && sd.Foreign.Path != ir.CPath {
				add(sd.Foreign.Path)
			}
		}
		return false
	})
	return out
}

func (gc *GoIRContext) structLitTypeName(n *ir.StructLit) string {
	if n == nil {
		return "struct{}"
	}
	// An anonymous literal keeps Def nil but carries the target type in
	// n.Type, which is where the named type the call expects comes from.
	def := n.Def.In(gc.Ctx.Pkg)
	if def == nil && n.Type != nil {
		if sd, ok := n.Type.Decl.In(gc.Ctx.Pkg).(*ir.StructDef); ok {
			def = sd
		}
	}
	if def == nil {
		return "struct{}"
	}
	if def.Name == "color" || ir.IsColorStruct(n.Type) {
		return colorGoType
	}
	// Everything else about how a struct type is spelled is IRTypeToGo's --
	// the stdlib types a backend maps onto its host language's own among them.
	// This used to answer for itself and knew only about color, so
	// `http.Result{…}` wrote a name the output did not declare while every
	// other mention of that type wrote `http.Response`.
	if n.Type != nil && n.Type.Kind == ir.TypeStruct && n.Type.Decl.In(gc.Ctx.Pkg) != nil {
		return typeToGo(n.Type, gc.site())
	}
	if name := TypeName(gc.Ctx.Pkg, def.Name); name != "" {
		return name
	}
	if len(def.Fields) == 0 {
		return "struct{}"
	}
	var fb strings.Builder
	fb.WriteString("struct{ ")
	for i, f := range def.Fields {
		if i > 0 {
			fb.WriteString("; ")
		}
		fb.WriteString(ExportName(f.Name))
		fb.WriteString(" ")
		fb.WriteString(IRTypeToGo(gc.Ctx.Pkg, f.Type))
	}
	fb.WriteString(" }")
	return fb.String()
}

// goReturnType is the result clause of a Go signature, leading space
// included, or "" for a function that returns nothing.
//
// Nothing is the answer for a nil or void return.
func goReturnType(ret *ir.Type, at site) string {
	if ret == nil || ret.Kind == ir.TypeVoid {
		return ""
	}
	return " " + typeToGo(ret, at)
}

func (gc *GoIRContext) evalLambda(n *ir.Lambda) string {
	if n.Func == nil {
		return "func() any { return nil }"
	}
	if gc.OffLoop != nil && gc.OffLoop.lambdas[n] && (gc.Ctx == nil || gc.Ctx.StateReceiver == "") && gc.RecvName() == codegen.ModelReceiver {
		// Made on the event loop, run off it: a literal that reads the Model
		// closes over a copy of it taken here rather than the state the loop
		// owns.
		delete(gc.OffLoop.lambdas, n)
		nested := gc.LiveModel != ""
		body := gc.withLiveModel(n)
		reads := readsModel(body)
		posts := strings.Contains(body, liveModelVar)
		if !reads && (nested || !posts) {
			return body
		}
		if !reads && !gc.ModelIsValue {
			return strings.ReplaceAll(strings.ReplaceAll(body, "\n\t\t"+postedModel, ""), liveModelVar, codegen.ModelReceiver)
		}
		gc.OffLoop.Used = gc.OffLoop.Used || reads
		snap := SnapshotRefMethod
		if gc.ModelIsValue {
			snap = SnapshotMethod
		}
		params := make([]string, len(n.Func.Params))
		for i, p := range n.Func.Params {
			params[i] = p.Name + " " + gc.goType(p.Type)
		}
		ft := "func(" + strings.Join(params, ", ") + ")" + goReturnType(n.Func.Return, gc.site())
		m := codegen.ModelReceiver
		snapshot := ""
		if reads {
			snapshot = m + " := " + m + "." + snap + "()\n\t\t"
		}
		// Only a body that posts reads the Model it was made from. One made
		// inside another's reads the name the outer one bound: its own m is
		// already a snapshot, which a post would write to no effect.
		if !nested && posts {
			snapshot = liveModelVar + " := " + m + "\n\t\t" + snapshot
		}
		return "func() " + ft + " {\n\t\t" + snapshot + "return " + body + "\n\t}()"
	}
	params := make([]string, len(n.Func.Params))
	for i, p := range n.Func.Params {
		goType := "any"
		if p.Type != nil {
			goType = gc.goType(p.Type)
		}
		params[i] = p.Name + " " + goType
	}
	// Same rule as a named func's signature: a lambda that returns nothing
	// says nothing, so an event handler reads `func()` and can be assigned to
	// a host callback field of that type. It used to read `func() any`, which
	// Go rejected at the assignment and again for the missing return.
	retType := goReturnType(n.Func.Return, gc.site())

	// The body reads its parameters as the locals they are: one sharing a
	// field's name -- a platform override's `func(on bool)` inlined into a
	// component with a `var on` -- read the field.
	for _, p := range n.Func.Params {
		gc = gc.WithLocal(p.Name)
	}
	for _, name := range codegen.BodyLocals(n.Func.Block) {
		gc = gc.WithLocal(name)
	}

	if len(n.Func.Block) == 1 {
		if ret, ok := n.Func.Block[0].(*ir.Return); ok && ret.Value != nil {
			body := gc.EvalExpr(ret.Value)
			return "func(" + strings.Join(params, ", ") + ")" + retType + " { return " + body + " }"
		}
	}

	var b strings.Builder
	b.WriteString("func(" + strings.Join(params, ", ") + ")" + retType + " {\n")
	for _, stmt := range n.Func.Block {
		for _, line := range gc.EvalStmt(stmt) {
			b.WriteString("\t\t" + line + "\n")
		}
	}
	b.WriteString("\t}")
	return b.String()
}

func (gc *GoIRContext) evalCallArgs(args []ir.CallArg) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = gc.EvalExpr(a.Value)
	}
	return out
}

func (gc *GoIRContext) WithLocal(name string) *GoIRContext {
	return &GoIRContext{
		Ctx:                gc.Ctx.WithLocal(name),
		AlertFunc:          gc.AlertFunc,
		FreeFuncScope:      gc.FreeFuncScope,
		Wrapping:           gc.Wrapping,
		placedTests:        gc.placedTests,
		EmitLineDirectives: gc.EmitLineDirectives,
		LineDirBase:        gc.LineDirBase,
		InstanceRecords:    gc.InstanceRecords,
		InstanceReads:      gc.InstanceReads,
		ModelIsValue:       gc.ModelIsValue,
		OffLoop:            gc.OffLoop,
		LiveModel:          gc.LiveModel,
		imports:            gc.imports, // shared so child writes propagate
	}
}

// WithRenamedLocal binds name as a local that renders as `as` -- what a
// parameter needs where the emitted code holds its value under another name.
func (gc *GoIRContext) WithRenamedLocal(name, as string) *GoIRContext {
	c := gc.WithLocal(name)
	c.Ctx = gc.Ctx.WithRenamedLocal(name, as)
	return c
}

func (gc *GoIRContext) ForComponent(comp *ir.Component) *GoIRContext {
	return &GoIRContext{
		Ctx:                gc.Ctx.ForComponent(comp),
		AlertFunc:          gc.AlertFunc,
		FreeFuncScope:      gc.FreeFuncScope,
		Wrapping:           gc.Wrapping,
		placedTests:        gc.placedTests,
		EmitLineDirectives: gc.EmitLineDirectives,
		LineDirBase:        gc.LineDirBase,
		InstanceRecords:    gc.InstanceRecords,
		InstanceReads:      gc.InstanceReads,
		ModelIsValue:       gc.ModelIsValue,
		OffLoop:            gc.OffLoop,
		LiveModel:          gc.LiveModel,
		imports:            gc.imports, // shared so child writes propagate
	}
}

// goType is gc.goType(t), with each package that spelling names required
// of the file gc writes.
func (gc *GoIRContext) goType(t *ir.Type) string {
	gc.requireTypeImports(t)
	return typeToGo(t, gc.site())
}

// requireTypeImports requires of the file gc writes each package
// IRTypeToGo's spelling of t names, where the output spells it.
func (gc *GoIRContext) requireTypeImports(t *ir.Type) {
	for _, p := range typeImports(gc.Ctx.Pkg, t, gc.calls()) {
		if p != gc.Wrapping {
			gc.RequireImport(p)
		}
	}
}

// IRTypeToGo converts an IR type to a Go type string.
func IRTypeToGo(pkg *ir.Package, t *ir.Type) string { return typeToGo(t, site{pkg: pkg}) }

// site is where a type is spelled: a file in the Go package own, which names
// its own types unqualified -- a wrapper package (sngl tool cgogen) naming the
// C struct it declares -- of a build calling C as calls says. qualify, where
// the file has one, writes a type a `#[go.native]` mark names with the name
// its package's import has there (GoIRContext.Qualified); without one, the
// mark's qualifier is written as it is.
type site struct {
	pkg     *ir.Package
	own     string
	calls   ir.CCalls
	qualify func(path, name string) string
}

// site is where gc's file spells a type.
func (gc *GoIRContext) site() site {
	return site{pkg: gc.buildPkg(), own: gc.Wrapping, calls: gc.calls(), qualify: gc.Qualified}
}

// named is name, a Go type of the package at path, as at writes it.
func (at site) named(path, name string) string {
	if at.qualify == nil {
		return name
	}
	return at.qualify(path, name)
}

// buildPkg is the build's package gc emits, which a context built without
// one has none of.
func (gc *GoIRContext) buildPkg() *ir.Package {
	if gc.Ctx == nil {
		return nil
	}
	return gc.Ctx.Pkg
}

// calls is how gc's build calls C (ir.Package.CCalls).
func (gc *GoIRContext) calls() ir.CCalls {
	if gc.Ctx == nil || gc.Ctx.Pkg == nil {
		return ir.CCallsWrapper
	}
	return gc.Ctx.Pkg.CCalls
}

// typeToGo is IRTypeToGo for a file at, which names a type as at says.
func typeToGo(t *ir.Type, at site) string {
	if t == nil {
		return "any"
	}
	// A test's Test, which a helper it is handed to takes, is the agent's.
	if ir.IsTestType(t) {
		return "*testagent.T"
	}
	switch t.Kind {
	case ir.TypeAny:
		// What a Go wrapper takes and answers for a value C holds, whose
		// type is the program's (internal/cgogen).
		return "any"
	case ir.TypeBool:
		return "bool"
	case ir.TypeInt:
		if t.Bits != 0 {
			if t.Unsigned {
				return fmt.Sprintf("uint%d", t.Bits)
			}
			return fmt.Sprintf("int%d", t.Bits)
		}
		return "int"
	case ir.TypeFloat:
		if t.Bits != 0 {
			return fmt.Sprintf("float%d", t.Bits)
		}
		return "float64"
	case ir.TypeString:
		return "string"
	case ir.TypeList:
		if len(t.Elems) > 0 {
			return "[]" + typeToGo(t.Elems[0], at)
		}
		return "[]any"
	case ir.TypeMap:
		if len(t.Elems) == 2 {
			return "map[" + typeToGo(t.Elems[0], at) + "]" + typeToGo(t.Elems[1], at)
		}
		return "map[any]any"
	case ir.TypeRef:
		if len(t.Elems) > 0 {
			return "*" + typeToGo(t.Elems[0], at)
		}
		return "unsafe.Pointer"
	case ir.TypeOption:
		if BareOption(at.pkg, t) {
			return "string"
		}
		if len(t.Elems) > 0 {
			return "*" + typeToGo(t.Elems[0], at)
		}
		return "*any"
	case ir.TypeStruct:
		// Bidirectional, because SNGL does not spell a direction. A host
		// channel that is receive-only reaches a program as a field read and
		// is selected on rather than bound, so no Go type is written for it;
		// binding one to a var would spell this and not compile.
		if ir.IsBuilder(t) {
			return "[]byte"
		}
		if isChanType(at.pkg, t) {
			if len(t.Elems) == 1 {
				return "chan " + typeToGo(t.Elems[0], at)
			}
			return "chan any"
		}
		// date/time/datetime are stdlib structs mapping to time.Time; detect
		// them by name before the generic struct path.
		if ir.IsDateStruct(t) || ir.IsTimeStruct(t) || ir.IsDateTimeStruct(t) {
			return "time.Time"
		}
		if ir.IsColorStruct(t) {
			return colorGoType
		}
		if sd, ok := t.Decl.In(at.pkg).(*ir.StructDef); ok {
			// A C type with a Go wrapper is the wrapper package's.
			if g := wrapper(&sd.Foreign, at.calls); g != nil {
				if g.Path == at.own {
					return g.Name[strings.LastIndexByte(g.Name, '.')+1:]
				}
				return at.named(g.Path, g.Name)
			}
			// A C struct with fields is, in the wrapper package, the type
			// it declares, which its first generation spells before any
			// mark names it.
			if at.own != "" && sd.Foreign.Path == ir.CPath && sd.IsCStruct() {
				return WrapperTypeName(sd.Name)
			}
			// A C struct with fields is the program's own, declared below
			// and converted at the call (CInterop). One C holds opaquely is
			// cgo's type, or the pointer purego hands back.
			if sd.Foreign.C != nil && !sd.IsCStruct() {
				if at.calls == ir.CCallsPurego {
					return "unsafe.Pointer"
				}
				return CTypeToGo(sd.Foreign.C)
			}
			// A mark names a type this file also declares, so using the mark's
			// name here would leave two names for one type and no import.
			if sd.Foreign.Name != "" && !sd.Foreign.Marked {
				return at.named(sd.Foreign.Path, sd.Foreign.Name)
			}
			if name := TypeName(at.pkg, sd.Name); name != "" {
				// A box is a reference, and Go's struct a value.
				if sd.RefBox {
					return "*" + name
				}
				return name
			}
			if len(sd.Fields) == 0 {
				return "struct{}"
			}
			var fb strings.Builder
			fb.WriteString("struct{ ")
			for i, f := range sd.Fields {
				if i > 0 {
					fb.WriteString("; ")
				}
				fb.WriteString(ExportName(f.Name))
				fb.WriteString(" ")
				fb.WriteString(typeToGo(f.Type, at))
			}
			fb.WriteString(" }")
			return fb.String()
		}
		return "any"
	case ir.TypeEnum:
		if ed := ir.PayloadEnum(at.pkg, t); ed != nil {
			return TypeName(at.pkg, ed.Name)
		}
		return "string"
	case ir.TypeUnit:
		if ud := ir.UnitDeclOf(at.pkg, t); ud != nil {
			if ud.Builtin == ir.BuiltinDuration {
				return "time.Duration"
			}
			return TypeName(at.pkg, ud.Name)
		}
		if t.Decl.In(at.pkg) != nil {
			return TypeName(at.pkg, t.Decl.In(at.pkg).SymName())
		}
		return "any"
	case ir.TypeFunc:
		if t.Sig != nil {
			return irFuncSigToGo(t.Sig, at)
		}
		return "func()"
	case ir.TypeNull:
		return "any"
	case ir.TypeVoid:
		// Rendered empty so a caller building `func name(params) <T>` gets
		// `func name(params)`.
		return ""
	case ir.TypeIter:
		// An iter[T] is a pull sequence, never a materialized one: the shape
		// `range` accepts over a function (Go 1.23), spelled structurally so
		// nothing has to import "iter" to name it. A list reaching an iter[T]
		// position is wrapped by evalConversion, and the wrapper yields the
		// elements one at a time -- so no list is ever built to be iterated.
		if len(t.Elems) == 1 {
			return "func(func(" + typeToGo(t.Elems[0], at) + ") bool)"
		}
		return "func(func(any) bool)"
	case ir.TypeInstance:
		// A live instance of a component is the generated record every Go
		// platform allocates for it. Decl carries which component; without one
		// the handle is a platform node, which has no shared Go spelling.
		if c, ok := t.Decl.In(at.pkg).(*ir.Component); ok && c != nil {
			return "*" + ComponentInstanceType(c.Name)
		}
		return "any"
	case ir.TypeComponent, ir.TypeTypeParam, ir.TypeInvalid:
		// These have no first-class Go representation, and fall back to `any`.
		// Listed explicitly so the default arm catches a new TypeKind.
		return "any"
	case ir.TypeNative:
		if ref, ok := t.Meta.(ir.NativeTypeRef); ok {
			if ref.Bare {
				return ref.Name
			}
			if ref.CgoC {
				return "*C." + ref.Name
			}
			return "*" + ref.Name
		}
		return "unsafe.Pointer"
	default:
		panic(fmt.Sprintf("IRTypeToGo: unhandled ir.TypeKind %v", t.Kind))
	}
}

func IRLiteralToGo(pkg *ir.Package, e ir.Expr) string {
	if e == nil {
		return `""`
	}
	switch n := e.(type) {
	case *ir.Conversion:
		// A zero-value callable lambda, so a call through the var returns the
		// return type's zero instead of panicking on a nil func.
		if ir.IsNullToFuncConv(n) {
			return nullFuncStubGo(pkg, n.Type)
		}
		if BareOption(pkg, n.Type) && ir.IsNullLiteral(n.Operand) {
			return `""`
		}
		return IRLiteralToGo(pkg, n.Operand)
	case *ir.Literal:
		if n.Type == nil {
			return n.Value
		}
		switch n.Type.Kind {
		case ir.TypeString:
			return fmt.Sprintf("%q", n.Value)
		case ir.TypeFloat:
			return goFloatLiteral(n.Value)
		case ir.TypeInt, ir.TypeBool:
			return n.Value
		case ir.TypeNull:
			return "nil"
		case ir.TypeUnit:
			if out, ok := LowerUnitLiteralGo(pkg, n); ok {
				return out
			}
			return n.Value
		case ir.TypeStruct:
			if out, ok := LowerTimeLiteralGo(n); ok {
				return out
			}
			if ir.StringReprStruct(n.Type) {
				return fmt.Sprintf("%q", n.Value)
			}
			return n.Value
		default:
			return n.Value
		}
	case *ir.ListLit:
		parts := make([]string, len(n.Elems))
		for i, el := range n.Elems {
			parts[i] = IRLiteralToGo(pkg, el)
		}
		elemType := "any"
		if n.Type != nil && n.Type.Kind == ir.TypeList && len(n.Type.Elems) > 0 {
			elemType = IRTypeToGo(pkg, n.Type.Elems[0])
		}
		return "[]" + elemType + "{" + strings.Join(parts, ", ") + "}"
	case *ir.MapLitIR:
		keyType := "any"
		valType := "any"
		if n.Type != nil && n.Type.Kind == ir.TypeMap && len(n.Type.Elems) == 2 {
			keyType = IRTypeToGo(pkg, n.Type.Elems[0])
			valType = IRTypeToGo(pkg, n.Type.Elems[1])
		}
		var parts []string
		for _, e := range n.Entries {
			parts = append(parts, IRLiteralToGo(pkg, e.Key)+": "+IRLiteralToGo(pkg, e.Value))
		}
		return "map[" + keyType + "]" + valType + "{" + strings.Join(parts, ", ") + "}"
	case *ir.StructLit:
		name := "struct{}"
		if isColorStructLit(pkg, n) {
			name = colorGoType
		} else if n.Def.In(pkg) != nil {
			name = IRTypeToGo(pkg, n.Type)
			if name == "any" || name == "" {
				name = TypeName(pkg, n.Def.In(pkg).Name)
			}
		}
		var parts []string
		n.EachField(func(f ir.FieldInit) {
			if !atGoZero(pkg, f) {
				parts = append(parts, ExportName(f.Name)+": "+IRLiteralToGo(pkg, f.Value))
			}
		})
		return name + "{" + strings.Join(parts, ", ") + "}"
	case *ir.Lambda:
		return irLambdaLiteralToGo(pkg, n)
	}
	// Callers may pass a non-literal expr (a component prop default), so ""
	// is a deliberate fallback rather than a missing case.
	return `""`
}

func irLambdaLiteralToGo(pkg *ir.Package, n *ir.Lambda) string {
	if n.Func == nil {
		return "nil"
	}
	params := make([]string, len(n.Func.Params))
	for i, p := range n.Func.Params {
		goType := "any"
		if p != nil && p.Type != nil {
			goType = IRTypeToGo(pkg, p.Type)
		}
		params[i] = "_ " + goType
	}
	retType := ""
	if n.Func.Return != nil && n.Func.Return.Kind != ir.TypeInvalid {
		retType = " " + IRTypeToGo(pkg, n.Func.Return)
	}
	body := ""
	if len(n.Func.Block) == 1 {
		if ret, ok := n.Func.Block[0].(*ir.Return); ok && ret.Value != nil {
			body = " return " + IRLiteralToGo(pkg, ret.Value) + " "
		}
	}
	return "func(" + strings.Join(params, ", ") + ")" + retType + " {" + body + "}"
}

func irFuncSigToGo(sig *ir.FuncSig, at site) string {
	params := make([]string, len(sig.Params))
	for i, p := range sig.Params {
		params[i] = typeToGo(p.Type, at)
	}
	ret := ""
	if sig.Return != nil {
		ret = " " + typeToGo(sig.Return, at)
	}
	return "func(" + strings.Join(params, ", ") + ")" + ret
}

func irBinaryOp(op ast.BinaryOp) string {
	return op.String()
}

func irAssignOp(op ast.AssignOp) string {
	return op.String()
}

// EmitFuncDef renders a complete Go function definition from an *ir.Func.
// Includes the receiver clause (for Model methods), param list, return
// type, and body. Body statements flow through EvalStmt — Synthesized
// idents resolve to m.<name>, native funcs to their C identifier, etc.
//
// Returns the source as a slice of lines (each line WITHOUT trailing
// newline). The caller joins with "\n" or writes each line followed by
// its own newline.
// RecvName is the identifier a component's own members dispatch through. It is
// the Model receiver `m` in every host that emits a Model, the per-request
// State value in html's route mode, and the record itself inside a component
// instance's ctor and setters: in each, the component's funcs are methods on
// that struct and its vars are its fields, so one name answers for both.
//
// Exported because a platform's intrinsic translator writes node fields
// against the same struct -- see codegen.RecvFieldRef -- and hardcoding `m`
// there put a model reference inside an instance method.
// StateFieldName is the name a component's own member carries on the receiver
// this scope dispatches through. Verbatim, unless the projection asked for
// exported names -- see codegen.ExprCtx.StateFieldsExported.
func (gc *GoIRContext) StateFieldName(name string) string {
	if gc.Ctx != nil && gc.Ctx.StateFieldsExported {
		return ExportName(name)
	}
	return name
}

// liveRecv is recv, or the live Model's name where recv is the snapshot's and
// n calls a function that posts what it does to the Model it is called on.
func (gc *GoIRContext) liveRecv(n *ir.Call, recv string) string {
	if name := strings.TrimPrefix(recv, "&"); gc.LiveModel != "" && name == codegen.ModelReceiver && n.Func.In(gc.Ctx.Pkg).OffLoop {
		return strings.TrimSuffix(recv, name) + gc.LiveModel
	}
	return recv
}

func (gc *GoIRContext) RecvName() string {
	if gc.Ctx != nil && gc.Ctx.StateReceiver != "" {
		return gc.Ctx.StateReceiver
	}
	return codegen.ModelReceiver
}

// recvFor is the receiver a resolved member is reached through: RecvName, or
// inside a component instance record the Model, for a member the component
// does not declare.
func (gc *GoIRContext) recvFor(sym ir.Symbol) string {
	if gc.Ctx == nil || gc.Ctx.OuterReceiver == "" || gc.Ctx.Component == nil {
		return gc.RecvName()
	}
	switch s := sym.(type) {
	case *ir.Var:
		if slices.Contains(gc.Ctx.Component.Vars, s) {
			return gc.RecvName()
		}
	case *ir.Func:
		if slices.Contains(gc.Ctx.Component.Funcs, s) {
			return gc.RecvName()
		}
	}
	return gc.Ctx.OuterReceiver
}

// NodeRecv is the receiver the node field name is reached through: the Model
// for one of the page's, the scope's own receiver for any other.
func (gc *GoIRContext) NodeRecv(name string) string {
	if gc.Ctx != nil && gc.Ctx.OuterReceiver != "" && gc.Ctx.OuterNodes[name] {
		return gc.Ctx.OuterReceiver
	}
	return gc.RecvName()
}

// NodeRecvRef is NodeRecv as an expression, typed as the struct it is: the
// Model, or the component instance record a ctor fills.
func (gc *GoIRContext) NodeRecvRef(name string) *ir.Ident {
	recv := gc.NodeRecv(name)
	if recv == "" {
		recv = codegen.ModelReceiver
	}
	return codegen.ReceiverRef(recv, gc.recvType(recv))
}

// RecvRef is RecvName as an expression, typed as NodeRecvRef's is.
func (gc *GoIRContext) RecvRef() *ir.Ident {
	return codegen.ReceiverRef(gc.RecvName(), gc.recvType(gc.RecvName()))
}

// recvType is the struct the receiver named recv is: a component instance's
// record for the scope's own receiver inside one, and the Model otherwise.
func (gc *GoIRContext) recvType(recv string) *ir.Type {
	if gc.Ctx != nil && gc.Ctx.Component != nil && gc.Ctx.StateReceiver != "" && recv == gc.Ctx.StateReceiver {
		return ir.NativeGoPointerOf(ComponentInstanceType(gc.Ctx.Component.Name))
	}
	if gc.ModelIsValue && recv == codegen.ModelReceiver {
		return ir.NativeGoNamed(codegen.ModelTypeName)
	}
	return codegen.ModelType()
}

// ModelRef is the Model this scope belongs to, as a `*Model`: the one a
// component instance record holds, or the receiver.
func (gc *GoIRContext) ModelRef() string {
	if gc.Ctx != nil && gc.Ctx.OuterReceiver != "" {
		return gc.Ctx.OuterReceiver
	}
	return gc.ModelArg()
}

// ModelArg spells the Model where a call hands it to something taking a
// `*Model`. See ModelIsValue for why the two spellings exist.
func (gc *GoIRContext) ModelArg() string {
	if gc.ModelIsValue {
		return "&" + gc.RecvName()
	}
	return gc.RecvName()
}

// EmitTypeMethodDef emits a method on a user type as the free function its
// call sites name: `func glyphRow(gl Glyph, row int) string`, with the
// receiver as the first parameter (passNoImplicitRecv already put it there).
func (gc *GoIRContext) EmitTypeMethodDef(fn *ir.Func) []string {
	fnCopy := *fn
	fnCopy.Name = gc.liftedMethodName(fn.RecvName(), fn.Name)
	fnCopy.Receiver = nil
	sub := *gc
	if gc.Ctx != nil && gc.Ctx.ModelParamFuncs[fn] {
		sub.ExtraParam = gc.RecvName() + " *" + codegen.ModelTypeName
	}
	return sub.EmitFuncDef(&fnCopy)
}

func (gc *GoIRContext) EmitFuncDef(fn *ir.Func) []string {
	var lines []string

	params := make([]string, len(fn.Params))
	for i, p := range fn.Params {
		params[i] = p.Name + " " + gc.goType(p.Type)
	}
	extra := gc.ExtraParam
	retType := goReturnType(fn.Return, gc.site())

	sig := "func "
	switch {
	case gc.MethodRecvType != "":
		// Emitted as a method on a type the host names, with the receiver the
		// rest of this context dispatches through. html's route mode uses it
		// to put a component's funcs on the per-request State, which is the
		// only receiver that file has.
		sig += "(" + gc.RecvName() + " *" + gc.MethodRecvType + ") "
		if len(params) > 0 && fn.IsMethod() {
			// The component receiver arrives as an ordinary first parameter
			// (passNoImplicitRecv). As a Go method it is the receiver, so it
			// is not also an argument.
			params = params[1:]
		}
		sig += fn.Name + "(" + appendParam(params, extra) + ")" + retType + " {"
		lines = append(lines, sig)
		return gc.emitFuncBody(lines, fn, params)
	case fn.IsMethod():
		sig += "(m *" + fn.RecvName() + ") "
		// The synthetic receiver passNoImplicitRecv prepended is this method's
		// Go receiver, so it is not also an argument. Emitting it as one gave
		// `func (m *Model) press(this any, k Key)` against call sites that pass
		// only `k`.
		if len(fn.Params) > 0 && fn.Params[0].Receiver {
			params = params[1:]
		}
	}
	sig += fn.Name + "(" + appendParam(params, extra) + ")" + retType + " {"
	lines = append(lines, sig)

	return gc.emitFuncBody(lines, fn, params)
}

// appendParam renders a parameter list with one extra entry whose Go type no
// ir.Type spells. Empty extra leaves the list as it was.
func appendParam(params []string, extra string) string {
	if extra == "" {
		return strings.Join(params, ", ")
	}
	return strings.Join(append(append([]string{}, params...), extra), ", ")
}

// emitFuncBody appends a function's statements and its closing brace.
func (gc *GoIRContext) emitFuncBody(lines []string, fn *ir.Func, _ []string) []string {
	// Nothing EmitFuncDef writes holds the Model by value, so the body starts
	// from the pointer answer rather than inheriting the caller's.
	inner := *gc
	inner.ModelIsValue = false
	if gc.Ctx != nil {
		inner.Ctx = gc.Ctx.Clone()
		inner.Ctx.FreeBody = !fn.IsMethod() && gc.MethodRecvType == "" && gc.ExtraParam == ""
	}
	inner.ExtraParam = ""
	bodyGC := &inner
	for _, p := range fn.Params {
		bodyGC = bodyGC.WithLocal(p.Name)
	}
	for _, name := range codegen.BodyLocals(fn.Block) {
		bodyGC = bodyGC.WithLocal(name)
	}
	for _, stmt := range codegen.WithoutDeadReturn(fn.Block) {
		for _, line := range bodyGC.EvalStmt(stmt) {
			lines = append(lines, "\t"+line)
		}
	}
	return append(lines, "}")
}

// hostValueIdent resolves a reference to a const or var that *is* a Go
// identifier -- `math.Pi`, `os.Args` -- to that identifier, and requires its
// import. Nothing is emitted for the declaration.
//
// Asked on the read and the write path both: a host var is assignable, which
// is the whole reason a var may carry the mark, and answering only on the read
// side emitted `hostArgs = []string{}` against a name this package declares
// nowhere. Ahead of Ctx.Resolve in both, for the reason a node handle is --
// the names Resolve answers for are this package's, and this one is not.
func (gc *GoIRContext) hostValueIdent(n *ir.Ident) (string, bool) {
	v, ok := n.Sym.In(gc.Ctx.Pkg).(*ir.Var)
	if !ok || !ir.IsHostValue(v) {
		return "", false
	}
	return gc.Qualified(v.Foreign.Path, v.Foreign.Name), true
}

func loopReadNames(n *ir.For) map[string]bool {
	read := map[string]bool{}
	for _, block := range [][]ir.Stmt{n.Body, n.Else} {
		_ = ir.Walk(block, func(nd ir.Node) error {
			if id, ok := nd.(*ir.Ident); ok && !shadows(id, n) {
				read[id.Name] = true
			}
			return nil
		})
	}
	return read
}

// shadows reports whether id names another variable by one of n's names: an
// inner loop's or a lambda's parameter, which a read of n's variable is not.
// An ident with no symbol may be either, so it counts as a read.
func shadows(id *ir.Ident, n *ir.For) bool {
	if id.Sym.IsNil() {
		return false
	}
	if id.Name == n.Key && n.KeySym != nil {
		return id.Sym.In(nil) != ir.Symbol(n.KeySym)
	}
	if id.Name == n.Value && n.ValueSym != nil {
		return id.Sym.In(nil) != ir.Symbol(n.ValueSym)
	}
	return false
}

// WithUnreadVarsDropped is n with a loop variable its body never names left
// out, since Go refuses one declared and not used. A lowering can leave one: a
// slot matches its instances against the inner loop's element and never reads
// the outer loop's. Asked by name, so anything that might read it keeps it.
func WithUnreadVarsDropped(n *ir.For) *ir.For {
	read := loopReadNames(n)
	if n.KeyRead {
		// The copy key, written as text, reads the loop's identity where it
		// has one, and its index where it has none.
		if n.Identity == nil {
			read[n.Key] = true
		}
		_ = ir.Walk(n.Identity, func(nd ir.Node) error {
			if id, ok := nd.(*ir.Ident); ok {
				read[id.Name] = true
			}
			return nil
		})
	}
	// A counted loop's variable is read by its own condition, which ForHead
	// names __i when the body does not name one.
	if n.IterKind == ir.IterCounted {
		if n.Value != "" || n.Key == "" || read[n.Key] {
			return n
		}
		cp := *n
		cp.Key = ""
		return &cp
	}
	if (n.Key == "" || read[n.Key]) && (n.Value == "" || read[n.Value]) {
		return n
	}
	cp := *n
	switch {
	case n.Value == "":
		cp.Key = ""
	case !read[n.Key] && !read[n.Value]:
		cp.Key, cp.Value = "", ""
	case !read[n.Key]:
		cp.Key = "_"
	default:
		cp.Value = "_"
	}
	return &cp
}

// OptionCompare reports whether n compares an option with a value of its
// element type (== or !=), and whether the option is the left operand. A
// comparison with null, or of two options, is the pointer comparison Go
// already spells.
func OptionCompare(n *ir.Binary) (optionLeft, valueRight, ok bool) {
	if n == nil || (n.Op != ast.BinEq && n.Op != ast.BinNeq) {
		return false, false, false
	}
	lt, rt := n.Left.ExprType(), n.Right.ExprType()
	isOpt := func(t *ir.Type) bool { return t != nil && t.Kind == ir.TypeOption }
	isVal := func(t *ir.Type) bool {
		return t != nil && t.Kind != ir.TypeOption && t.Kind != ir.TypeNull
	}
	switch {
	case isOpt(lt) && isVal(rt):
		return true, true, true
	case isOpt(rt) && isVal(lt):
		return false, true, true
	}
	return false, false, false
}

// bareCompare reports whether n compares an option Go holds with no pointer,
// which its own == compares with a value, another option or null.
func bareCompare(pkg *ir.Package, n *ir.Binary) bool {
	return (n.Op == ast.BinEq || n.Op == ast.BinNeq) &&
		(BareOption(pkg, n.Left.ExprType()) || BareOption(pkg, n.Right.ExprType()))
}

// Match writes a match statement as a switch: a tagless one for a headless
// match, and the arm taken unasked as the default.
func (gc *GoIRContext) Match(n *ir.Match, subject string, patterns, bodies [][]string) []string {
	lines := []string{switchHead(&n.MatchArms, subject)}
	for i := range n.Arms {
		lines = append(lines, switchCase(gc.Ctx.Pkg, &n.MatchArms, i, patterns[i]))
		lines = append(lines, irwalk.IndentLines(gc.Indent(), bodies[i])...)
	}
	return append(lines, "}")
}

// SwitchHead opens a switch over m, for a platform writing a match's arms
// itself -- bubbletea's view and the walks that follow it. Each arm opens
// with SwitchCase, and the switch closes with BlockEnd.
func (gc *GoIRContext) SwitchHead(m *ir.MatchArms) string {
	subject := ""
	if m.Subject != nil {
		subject = gc.EvalExpr(m.Subject)
	}
	return switchHead(m, subject)
}

// SwitchCase opens arm i of a switch SwitchHead opened.
func (gc *GoIRContext) SwitchCase(m *ir.MatchArms, i int) string {
	var pats []string
	for _, p := range m.Arms[i].Patterns {
		pats = append(pats, gc.EvalExpr(p))
	}
	return switchCase(gc.Ctx.Pkg, m, i, pats)
}

func switchHead(m *ir.MatchArms, subject string) string {
	if m.Subject == nil {
		return "switch {"
	}
	return "switch " + subject + " {"
}

func switchCase(pkg *ir.Package, m *ir.MatchArms, i int, patterns []string) string {
	if m.Unasked(i) {
		return "default:"
	}
	if m.Subject != nil && BareOption(pkg, m.Subject.ExprType()) {
		patterns = slices.Clone(patterns)
		for j, p := range m.Arms[i].Patterns {
			if ir.IsNullLiteral(p) {
				patterns[j] = `""`
			}
		}
	}
	return "case " + strings.Join(patterns, ", ") + ":"
}

// MatchExpr is never reached: Go has no switch expression, and passTernary
// writes a match expression as a switch assigning a temp.
func (gc *GoIRContext) MatchExpr(*ir.MatchExpr) string {
	panic("ir.MatchExpr reached Go codegen — NoTernary lifts it into a switch for every Go platform")
}

// shadowedStateVar is ExprCtx.ShadowedStateVar, for a context that may have
// none.
func (gc *GoIRContext) shadowedStateVar(sym ir.Symbol) (*ir.Var, bool) {
	if gc.Ctx == nil {
		return nil, false
	}
	return gc.Ctx.ShadowedStateVar(sym)
}
