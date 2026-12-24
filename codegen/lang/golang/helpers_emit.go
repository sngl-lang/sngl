package golang

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// HelperSet records which lang-emitted runtime helpers and stdlib
// imports the generated Go code needs. Platforms call HelpersNeeded
// once at emit time, merge .Imports() into their import set, and
// append .Emit() to the generated source.
//
// This centralizes the helper bookkeeping in the lang layer: when a
// new typed literal lowering needs runtime support, the helper text
// and its import are recorded here and every platform picks them up
// automatically.
type HelperSet struct {
	// pkg is the build's package the helpers are recorded for and written
	// under.
	pkg *ir.Package
	// The parse helpers, one per date/time family member. Each is recorded
	// where a value of that type is *built* -- a literal, or a conversion's
	// target -- because that is the only place Go needs something to build
	// one from a string. A type annotation needs the `time` package spelled
	// and nothing else, which is NeedTimeImport below.
	NeedDate     bool
	NeedTime     bool
	NeedDateTime bool
	// NeedTimeImport is any mention of the family at all, annotation
	// included. It was the same four flags doing both jobs, and fyne's timer
	// is what separated them: its `*time.Ticker` carries a
	// `go.chan[time.datetime]`, which is a type nothing ever parses, so six
	// timer fixtures emitted a `mustParseDateTime` no line called.
	NeedTimeImport bool
	// `int(s)` and `float(s)` are conversions the language allows and Go does
	// not: `float64("3.5")` builds no number, and `int("42")` is a rune. They
	// go through strconv, and a string that is not a number reads as zero —
	// which is what the interpreter and the JavaScript backend already do.
	NeedParseInt   bool
	NeedParseFloat bool
	// A sngl:seq sequence that is not a loop head's own iterable: the loop
	// head becomes a counting `for` and needs nothing, and everywhere else
	// the sequence is the pull func iter[int] is spelled as. One helper says
	// that in three lines rather than a closure at every call site.
	NeedSeq bool
	// A bare T promoted into an option[T]. Go's option is *T and `&` is only
	// legal on an addressable operand, so the box is a helper rather than an
	// operator -- see the IsOptionWrap arm of evalConversion.
	NeedSome bool
	// NeedMapGet: a map read whose default is not what Go's own read answers.
	NeedMapGet bool
	// NeedOptEq: an option compared with a value of its element (OptionCompare).
	NeedOptEq bool
	// The helpers == between values Go's own == would get wrong calls
	// (equal.go): two lists, two options, and an option against a value,
	// each by its elements' == or by a func comparing them.
	NeedListEqual, NeedListEqualBy bool
	NeedOptEqual, NeedOptEqualBy   bool
	NeedOptHasBy                   bool
	// UnitStrings are the unit decls some string conversion renders, in the
	// order first seen. One helper each rather than one shared: a unit's bases
	// are per declaration, so the terms have to be written out.
	UnitStrings []*ir.UnitDef
	// Proto are the messages and enums a grpc.call reaches, each written as
	// code of its own (proto.go).
	Proto protoMessages
	// Codecs are what the json and http calls hand their runtimes (codec.go).
	Codecs codegen.Codecs
}

// needUnitString records that ud is rendered as a string somewhere, ignoring
// a decl already seen.
func (h *HelperSet) needUnitString(ud *ir.UnitDef) {
	if ud == nil {
		return
	}
	if slices.Contains(h.UnitStrings, ud) {
		return
	}
	h.UnitStrings = append(h.UnitStrings, ud)
}

// UnitStringFn names the helper that renders a value of ud as a string.
func UnitStringFn(ud *ir.UnitDef) string { return "snglStr" + ExportName(ud.Name) }

// UnitStringConversion reports the unit a string conversion renders, if it
// renders one. Go's own spelling is unusable for either shape a unit takes
// here: fmt.Sprint of the generated struct prints `{3 2 0 0 0}`, and
// time.Duration's String normalizes 1100ms to "1.1s" where the declared base
// is ms.
func UnitStringConversion(pkg *ir.Package, n *ir.Conversion) *ir.UnitDef {
	if n == nil || n.Type == nil || n.Type.Kind != ir.TypeString || n.Operand == nil {
		return nil
	}
	return ir.UnitDeclOf(pkg, n.Operand.ExprType())
}

// StringToNumberHelper names the helper a conversion needs, or "" when Go's
// own cast will do. `float(s)` and `int(s)` are conversions the language
// allows on a string and Go does not: `float64(s)` does not compile and
// `int(s)` would be a rune.
//
// The operand's declared type is what decides: only a string operand takes a
// helper, and every other one stays a plain cast.
func StringToNumberHelper(n *ir.Conversion) string {
	if n == nil || n.Type == nil || n.Operand == nil {
		return ""
	}
	src := n.Operand.ExprType()
	if src == nil || src.Kind != ir.TypeString {
		return ""
	}
	switch n.Type.Kind {
	case ir.TypeInt:
		return "snglParseInt"
	case ir.TypeFloat:
		return "snglParseFloat"
	}
	return ""
}

// HelpersNeeded walks pkg and returns the helpers the generated code
// will use. It inspects every typed var (on every state owner) and every
// checker-inserted ir.Conversion target.
//
// A test's own spelling of a time type is the test file's to import, which
// its GoIRContext does: counted here it left `time` imported and unused in a
// model whose program never spelled one. The helpers a test needs are still
// the model's, and import what they use.
func HelpersNeeded(pkg *ir.Package) HelperSet {
	h := helpersNeeded(pkg)
	if !codegen.BuildsTests(pkg) {
		return h
	}
	app := *pkg
	app.Funcs = slices.DeleteFunc(slices.Clone(pkg.Funcs), func(f *ir.Func) bool { return f.IsTest })
	h.NeedTimeImport = helpersNeeded(&app).NeedTimeImport || h.NeedDate || h.NeedTime || h.NeedDateTime
	return h
}

func helpersNeeded(pkg *ir.Package) HelperSet {
	h := HelperSet{pkg: pkg}
	if pkg == nil {
		return h
	}
	// A var's declared type is the whole of what says which parse helper its
	// initializer needs: LowerTypedLiteralGo reads the target type, not the
	// string literal's own. So the owners have to be enumerated rather than
	// left to the expression sweep below -- and asked through ir.Owners, since
	// passHoistState moves a root component's vars onto the window it lifts.
	for _, o := range ir.Owners(pkg) {
		for _, v := range o.Vars {
			recordInitHelpers(pkg, &h, v.Type, v.Init)
		}
		for _, c := range o.Consts {
			recordInitHelpers(pkg, &h, c.Type, c.Init)
		}
		for _, f := range o.Funcs {
			recordFuncHelpers(pkg, &h, f)
		}
	}
	// The loops above miss exprs that live only in the rendered visual tree
	// (component/window bodies, handlers, timers) — e.g. a date/time literal
	// synthesized as an inlined widget's zero-value default, like the bubbletea
	// datepicker's `mustParseDate("0001-01-01")`. Sweep every expression in the
	// package so such literals still flag their parse helper.
	ir.WalkExprs(pkg, func(e ir.Expr) error {
		switch n := e.(type) {
		case *ir.Literal:
			recordValueHelpers(pkg, &h, n.Type)
		case *ir.Conversion:
			recordValueHelpers(pkg, &h, n.Type)
			if ir.IsOptionWrap(n) && !BareOption(pkg, n.Type) {
				h.NeedSome = true
			}
			h.needUnitString(UnitStringConversion(pkg, n))
		case *ir.Call:
			recordProtoHelpers(&h, n)
			h.RecordMapGet(n)
		case *ir.Binary:
			if _, _, ok := OptionCompare(n); ok && !bareCompare(pkg, n) {
				h.NeedOptEq = true
			}
			(&goEqualer{pkg: pkg, h: &h}).binary(n, "a", "b")
		}
		return nil
	})
	// A spread's merge compares each field with its zero (mergeWrites).
	for _, sd := range pkg.MergeStructs {
		for _, f := range sd.Fields {
			if !goComparesNatively(pkg, f.Type) {
				(&goEqualer{pkg: pkg, h: &h}).equal(f.Type, "a", "b")
			}
		}
	}
	h.NeedSeq = packageBuildsASequence(pkg)
	h.Codecs = codegen.CodecsOf(pkg)
	return h
}

// RecordMapGet records the helper e calls where it is a map read with a
// default the read itself does not answer.
func (h *HelperSet) RecordMapGet(e ir.Expr) {
	call, ok := e.(*ir.Call)
	if !ok || call.Func.In(h.pkg) == nil || call.Func.In(h.pkg).Intrinsic != "map.get" {
		return
	}
	or := call.Args[len(call.Args)-1].Value
	switch d := or.(type) {
	case *ir.Literal:
		if d.Type.Kind == ir.TypeNull || isZeroLiteral(d) || d.Type.Kind != ir.TypeStruct && ir.SameConstant(d, ir.ZeroExpr(d.Type)) {
			return
		}
	case *ir.StructLit:
		if len(d.Fields) == 0 && !ir.IsBuilder(d.Type) && !ir.IsColorStruct(d.Type) {
			return
		}
	}
	h.NeedMapGet = true
}

// packageBuildsASequence reports whether any sngl:seq call has to produce a
// value. A call that is a counted loop's own iterable does not -- ForHead
// emits the bounds as a counting loop and never renders the call -- so a
// program that only writes sequences in loop heads needs no helper.
func packageBuildsASequence(pkg *ir.Package) bool {
	inLoopHead := map[ir.Expr]bool{}
	ir.WalkStmts(pkg, func(s ir.Stmt) error {
		if f, ok := s.(*ir.For); ok && ir.CountedSeq(f) != nil {
			inLoopHead[f.Iter] = true
		}
		return nil
	})
	found := false
	ir.WalkExprs(pkg, func(e ir.Expr) error {
		call, ok := e.(*ir.Call)
		if !ok || call.Func.In(pkg) == nil || inLoopHead[e] {
			return nil
		}
		switch call.Func.In(pkg).Intrinsic {
		case "seq.count", "seq.range", "seq.step":
			found = true
		}
		return nil
	})
	return found
}

// Imports returns the stdlib import paths needed by the recorded
// helpers. Returns nil when no helpers are needed.
func (h HelperSet) Imports() []string {
	var imps []string
	if h.NeedTimeImport {
		imps = append(imps, "time")
	}
	if h.NeedParseInt || h.NeedParseFloat {
		imps = append(imps, "strconv")
	}
	if len(h.Proto.nodes) > 0 {
		imps = append(imps, protowire, grpcRuntime, "strconv")
	}
	if len(h.Codecs.Groups) > 0 {
		imps = append(imps, jsonRuntime)
	}
	if h.Codecs.Response != nil {
		imps = append(imps, httpRuntime)
	}
	if len(h.UnitStrings) > 0 {
		imps = append(imps, "fmt")
		for _, ud := range h.UnitStrings {
			if ClassifyUnit(ud) == UnitDuration {
				imps = append(imps, "time")
				break
			}
		}
	}
	return imps
}

// EmitUnitStringFuncs renders the display helper for each recorded unit. The
// magnitude goes through fmt.Sprint rather than a spelling of its own, so a
// unit's number reads the way a bare float already does on this target.
func (h HelperSet) EmitUnitStringFuncs() string {
	var b strings.Builder
	for _, ud := range h.UnitStrings {
		fmt.Fprintf(&b, "func %s(v %s) string {\n", UnitStringFn(ud), IRTypeToGo(h.pkg, unitTypeOf(ud)))
		switch ClassifyUnit(ud) {
		case UnitDuration:
			// A time.Duration counts nanoseconds and the declared base is ms,
			// the same divide the cast makes.
			fmt.Fprintf(&b, "\treturn fmt.Sprint(float64(v)/float64(time.Millisecond)) + %q\n", ud.Bases()[0].Name)
		case UnitScalar:
			fmt.Fprintf(&b, "\treturn fmt.Sprint(float64(v)) + %q\n", ud.Bases()[0].Name)
		case UnitMultiBase:
			b.WriteString("\ts := \"\"\n")
			for i, base := range ud.Bases() {
				field := ExportName(base.Name)
				fmt.Fprintf(&b, "\tif v.%s != 0 {\n", field)
				if i > 0 {
					fmt.Fprintf(&b, "\t\tif s != \"\" {\n\t\t\ts += %q\n\t\t}\n", ir.UnitTermSep)
				}
				fmt.Fprintf(&b, "\t\ts += fmt.Sprint(v.%s) + %q\n\t}\n", field, base.Name)
			}
			fmt.Fprintf(&b, "\tif s == \"\" {\n\t\treturn %q\n\t}\n\treturn s\n", ir.FormatUnitZero(ud))
		}
		b.WriteString("}\n\n")
	}
	return b.String()
}

// unitTypeOf rebuilds the ir.Type for a UnitDef so IRTypeToGo can name it --
// duration included, which is time.Duration and not a type this package emits.
func unitTypeOf(ud *ir.UnitDef) *ir.Type {
	return &ir.Type{Kind: ir.TypeUnit, Decl: ir.SymRef(ud)}
}

// Emit returns the Go source for the helper functions recorded on h,
// concatenated in a stable order. Empty string when h is zero-valued.
func (h HelperSet) Emit() string {
	var b strings.Builder
	if h.NeedSeq {
		// The sign test is on the step: a `by` of 0 yields nothing, which is
		// what sngl:seq documents, rather than spinning.
		b.WriteString(`func snglSeq(start, end, step int) func(func(int) bool) {
	return func(yield func(int) bool) {
		if step > 0 {
			for i := start; i < end; i += step {
				if !yield(i) {
					return
				}
			}
		} else if step < 0 {
			for i := start; i > end; i += step {
				if !yield(i) {
					return
				}
			}
		}
	}
}

`)
	}
	if h.NeedSome {
		// By value, so the pointer addresses a copy: a SNGL struct is a value,
		// and `&x` would let a later write to x reach whatever holds the
		// option. It is also what makes a non-addressable operand work.
		b.WriteString(`func snglSome[T any](v T) *T {
	return &v
}

`)
	}
	if h.NeedMapGet {
		b.WriteString(`func snglMapGet[K comparable, V any](m map[K]V, key K, or V) V {
	if v, ok := m[key]; ok {
		return v
	}
	return or
}

`)
	}
	if h.NeedOptEq {
		// An option equals a value when it holds one and that one is equal.
		b.WriteString(`func snglOptEq[T comparable](p *T, v T) bool {
	return p != nil && *p == v
}

`)
	}
	if h.NeedListEqual {
		b.WriteString(`func snglListEqual[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

`)
	}
	if h.NeedListEqualBy {
		b.WriteString(`func snglListEqualBy[T any](a, b []T, eq func(T, T) bool) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !eq(a[i], b[i]) {
			return false
		}
	}
	return true
}

`)
	}
	if h.NeedOptEqual {
		// Two options are equal when neither holds a value or both hold
		// equal ones; their pointers are two reads of one value.
		b.WriteString(`func snglOptEqual[T comparable](p, q *T) bool {
	if p == nil || q == nil {
		return p == q
	}
	return *p == *q
}

`)
	}
	if h.NeedOptEqualBy {
		b.WriteString(`func snglOptEqualBy[T any](p, q *T, eq func(T, T) bool) bool {
	if p == nil || q == nil {
		return p == q
	}
	return eq(*p, *q)
}

`)
	}
	if h.NeedOptHasBy {
		b.WriteString(`func snglOptHasBy[T any](p *T, v T, eq func(T, T) bool) bool {
	return p != nil && eq(*p, v)
}

`)
	}
	if h.NeedParseInt {
		b.WriteString(`func snglParseInt(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

`)
	}
	if h.NeedParseFloat {
		b.WriteString(`func snglParseFloat(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

`)
	}
	if h.NeedDate {
		b.WriteString(`func mustParseDate(s string) time.Time {
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		panic(err)
	}
	return t
}

`)
	}
	if h.NeedTime {
		b.WriteString(`func mustParseTime(s string) time.Time {
	t, err := time.Parse("15:04:05", s)
	if err != nil {
		t, err = time.Parse("15:04", s)
		if err != nil {
			panic(err)
		}
	}
	return t
}

`)
	}
	if h.NeedDateTime {
		// The layouts the checker's datetime literal permits, widest first.
		// RFC3339 alone panicked on every offsetless one, which is most of
		// them: the seconds and the offset are both optional there.
		b.WriteString(`func mustParseDateTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	panic("not a datetime: " + s)
}

`)
	}
	b.WriteString(h.EmitUnitStringFuncs())
	b.WriteString(h.Proto.emit(h.pkg))
	b.WriteString(emitCodecs(h.pkg, h.Codecs))
	return b.String()
}

// recordTypeHelpers records what a type *annotation* needs, which is the
// `time` import and nothing else: a Go `time.Time` field needs the package
// spelled, and nothing there parses anything.
func recordTypeHelpers(pkg *ir.Package, h *HelperSet, t *ir.Type) {
	if t == nil {
		return
	}
	if namesTimePackage(pkg, t) {
		h.NeedTimeImport = true
	}
	for _, el := range t.Elems {
		recordTypeHelpers(pkg, h, el)
	}
}

// recordInitHelpers mirrors LowerVarInit: a binding whose declared type is a
// date, time or datetime and whose initializer is a literal is spelled with
// the parse helper, and the type it parses into is the *binding's* rather
// than the literal's -- the fold that settled `date("2026-05-09")` leaves a
// plain string behind, so neither half says on its own that a helper is
// wanted.
func recordInitHelpers(pkg *ir.Package, h *HelperSet, t *ir.Type, init ir.Expr) {
	recordTypeHelpers(pkg, h, t)
	if _, isLit := init.(*ir.Literal); isLit {
		recordValueHelpers(pkg, h, t)
	}
	recordExprHelpers(pkg, h, init)
}

// recordValueHelpers is the same question asked where a value of the type is
// *built* -- a literal, or a conversion's target -- which is what the parse
// helpers are for.
func recordValueHelpers(pkg *ir.Package, h *HelperSet, t *ir.Type) {
	if t == nil {
		return
	}
	switch {
	case ir.IsDateStruct(t):
		h.NeedDate = true
	case ir.IsTimeStruct(t):
		h.NeedTime = true
	case ir.IsDateTimeStruct(t):
		h.NeedDateTime = true
	}
	for _, el := range t.Elems {
		recordValueHelpers(pkg, h, el)
	}
	recordTypeHelpers(pkg, h, t)
}

// namesTimePackage reports whether t is spelled with Go's `time` package.
func namesTimePackage(pkg *ir.Package, t *ir.Type) bool {
	if ir.IsDateStruct(t) || ir.IsTimeStruct(t) || ir.IsDateTimeStruct(t) {
		return true
	}
	if t.Kind == ir.TypeUnit {
		ud, ok := t.Decl.In(pkg).(*ir.UnitDef)
		return ok && ud.Builtin == ir.BuiltinDuration
	}
	return false
}

func recordExprHelpers(pkg *ir.Package, h *HelperSet, e ir.Expr) {
	if e != nil {
		recordHelpers(pkg, h, e)
	}
}

// recordHelpers records what everything under root needs: a literal's or a
// conversion's value, a local's declared type and each function's
// signature, the functions a closure, a lambda or a handler holds included.
func recordHelpers(pkg *ir.Package, h *HelperSet, root any) {
	sig := func(f *ir.Func) {
		if f == nil {
			return
		}
		for _, p := range f.Params {
			if p != nil {
				recordTypeHelpers(pkg, h, p.Type)
			}
		}
		recordTypeHelpers(pkg, h, f.Return)
	}
	_ = ir.Walk(root, func(n ir.Node) error {
		switch n := n.(type) {
		case *ir.Conversion:
			recordValueHelpers(pkg, h, n.Type)
			switch StringToNumberHelper(n) {
			case "snglParseInt":
				h.NeedParseInt = true
			case "snglParseFloat":
				h.NeedParseFloat = true
			}
		case *ir.Literal:
			recordValueHelpers(pkg, h, n.Type)
		case *ir.LocalVar:
			recordTypeHelpers(pkg, h, n.Type)
			if _, isLit := n.Init.(*ir.Literal); isLit {
				recordValueHelpers(pkg, h, n.Type)
			}
		case *ir.Lambda:
			sig(n.Func)
		case *ir.Closure:
			// The walk reaches a closure's state and not its function.
			recordFuncHelpers(pkg, h, n.Func.In(pkg))
		case *ir.NodeInst:
			for hd := range n.Handlers() {
				sig(hd.Func())
			}
		case *ir.ErrorBoundary:
			if n.Handler != nil {
				sig(n.Handler)
			}
		}
		return nil
	})
}

func recordFuncHelpers(pkg *ir.Package, h *HelperSet, f *ir.Func) {
	if f == nil {
		return
	}
	for _, p := range f.Params {
		if p != nil {
			recordTypeHelpers(pkg, h, p.Type)
		}
	}
	recordTypeHelpers(pkg, h, f.Return)
	recordStmtHelpers(pkg, h, f.Block)
}

func recordStmtHelpers(pkg *ir.Package, h *HelperSet, stmts []ir.Stmt) {
	recordHelpers(pkg, h, stmts)
}
