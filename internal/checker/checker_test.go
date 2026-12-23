package checker_test

import (
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/internal/parser"
	"duckfam.us/sngl/ir"
)

// mockResolver provides fake packages for import tests.
type mockResolver struct {
	pkgs map[string]string // import path → SNGL source
}

func (m *mockResolver) Resolve(_ fs.FS, path string) ([]*ast.Document, error) {
	src, ok := m.pkgs[path]
	if !ok {
		return nil, fmt.Errorf("package %q not found", path)
	}
	doc, err := parser.Parse(path+".sngl", []byte(src))
	if err != nil {
		return nil, err
	}
	return []*ast.Document{doc}, nil
}

func (m *mockResolver) ResolveScheme(scheme, uri, dir string) (*ir.NativeImport, error) {
	return nil, fmt.Errorf("scheme imports not supported in tests")
}

func (m *mockResolver) ResolveSchemeFS(scheme, uri, dir string) ([]*ast.Document, fs.FS, error) {
	return nil, nil, nil
}

func parse(t *testing.T, src string) *ir.Package {
	t.Helper()
	doc, err := parser.Parse("test.sngl", []byte(withStd(src)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Logf("diagnostic: %s", d.Error())
		}
	}
	return pkg
}

func TestTernaryNumericPromotion(t *testing.T) {
	// A ternary mixing an int and a float constant branch types as float: the
	// untyped int constant `0` adopts the float type of the other branch. This
	// is constant representability, not a value-level int→float conversion —
	// the branch becomes a float literal rather than being wrapped in a cast.
	pkg := parse(t, `
component main node {
	func pick(b bool) => b ? 0 : 1.5
	text(value=string(pick(true)))
}`)
	var fn *ir.Func
	for _, c := range pkg.Components {
		for _, f := range c.Funcs {
			if f.Name == "pick" {
				fn = f
			}
		}
	}
	if fn == nil {
		t.Fatal("func pick not found")
	}
	if fn.Return == nil || fn.Return.Kind != ir.TypeFloat {
		t.Fatalf("pick return type = %v, want float", fn.Return)
	}
	ret, ok := fn.Block[0].(*ir.Return)
	if !ok {
		t.Fatalf("body[0] = %T, want *ir.Return", fn.Block[0])
	}
	tern, ok := ret.Value.(*ir.Ternary)
	if !ok {
		t.Fatalf("return value = %T, want *ir.Ternary", ret.Value)
	}
	if tern.Type == nil || tern.Type.Kind != ir.TypeFloat {
		t.Errorf("ternary type = %v, want float", tern.Type)
	}
	then := tern.Then.ExprType()
	if then == nil || then.Kind != ir.TypeFloat {
		t.Errorf("then-branch type = %v, want float (int 0 adopted the float branch's type)", then)
	}
}

func TestVarTypes(t *testing.T) {
	pkg := parse(t, `
var count int
var name string
var active bool
`)
	if len(pkg.Vars) != 3 {
		t.Fatalf("got %d vars, want 3", len(pkg.Vars))
	}
	tests := []struct {
		name string
		want string
	}{
		{"count", "int"},
		{"name", "string"},
		{"active", "bool"},
	}
	for i, tt := range tests {
		if pkg.Vars[i].Name != tt.name {
			t.Errorf("var %d: name = %q, want %q", i, pkg.Vars[i].Name, tt.name)
		}
		if pkg.Vars[i].Type.String() != tt.want {
			t.Errorf("var %d: type = %s, want %s", i, pkg.Vars[i].Type, tt.want)
		}
	}
}

func TestConstTypes(t *testing.T) {
	pkg := parse(t, `
const pi float = 3.14
const name = "hello"
`)
	if len(pkg.Consts) != 2 {
		t.Fatalf("got %d consts, want 2", len(pkg.Consts))
	}
	if pkg.Consts[0].Type.String() != "float" {
		t.Errorf("pi type = %s, want float", pkg.Consts[0].Type)
	}
	if !pkg.Consts[0].IsConst {
		t.Error("pi should be const")
	}
}

func TestStructDef(t *testing.T) {
	pkg := parse(t, `
struct Todo {
	title string
	done bool
}
`)
	if len(pkg.Structs) != 1 {
		t.Fatalf("got %d structs, want 1", len(pkg.Structs))
	}
	s := pkg.Structs[0]
	if s.Name != "Todo" {
		t.Errorf("name = %q, want Todo", s.Name)
	}
	if len(s.Fields) != 2 {
		t.Fatalf("got %d fields, want 2", len(s.Fields))
	}
	if s.Fields[0].Type.String() != "string" {
		t.Errorf("title type = %s, want string", s.Fields[0].Type)
	}
	if s.Fields[1].Type.String() != "bool" {
		t.Errorf("done type = %s, want bool", s.Fields[1].Type)
	}
}

func TestEnumDef(t *testing.T) {
	pkg := parse(t, `
enum Color { red, green, blue }
`)
	if len(pkg.Enums) != 1 {
		t.Fatalf("got %d enums, want 1", len(pkg.Enums))
	}
	e := pkg.Enums[0]
	if e.Name != "Color" {
		t.Errorf("name = %q, want Color", e.Name)
	}
	if len(e.Members) != 3 {
		t.Fatalf("got %d members, want 3", len(e.Members))
	}
}

func TestFuncDef(t *testing.T) {
	pkg := parse(t, `
func add(a int, b int) => a + b
`)
	if len(pkg.Funcs) != 1 {
		t.Fatalf("got %d funcs, want 1", len(pkg.Funcs))
	}
	f := pkg.Funcs[0]
	if f.Name != "add" {
		t.Errorf("name = %q, want add", f.Name)
	}
	if len(f.Params) != 2 {
		t.Fatalf("got %d params, want 2", len(f.Params))
	}
}

func TestMethodDef(t *testing.T) {
	pkg := parse(t, `
func int.double(x int) => x + x
`)
	if len(pkg.Funcs) != 1 {
		t.Fatalf("got %d funcs, want 1", len(pkg.Funcs))
	}
	f := pkg.Funcs[0]
	if f.RecvName() != "int" {
		t.Errorf("receiver = %q, want int", f.RecvName())
	}
	if f.Name != "double" {
		t.Errorf("name = %q, want double", f.Name)
	}
	// Should be registered as a method.
	if _, ok := pkg.Symbols.LookupMethod("int", "double"); !ok {
		t.Error("method int.double not registered")
	}
}

func TestComponentDef(t *testing.T) {
	pkg := parse(t, `
component Counter(label string, count ref[int] = 0, click func() = null) node {
}
`)
	if len(pkg.Components) != 1 {
		t.Fatalf("got %d components, want 1", len(pkg.Components))
	}
	comp := pkg.Components[0]
	if comp.Name != "Counter" {
		t.Errorf("name = %q, want Counter", comp.Name)
	}
	if len(slices.Collect(comp.ValueProps())) != 2 {
		t.Errorf("got %d props, want 2", len(slices.Collect(comp.ValueProps())))
	}
	if len(slices.Collect(comp.Events())) != 1 {
		t.Errorf("got %d events, want 1", len(slices.Collect(comp.Events())))
	}
	if !slices.Collect(comp.ValueProps())[1].TwoWay() {
		t.Error("count should be bidirectional")
	}
}

func TestPurityAnalysis(t *testing.T) {
	pkg := parse(t, `
var count int
func pure(a int, b int) => a + b
`)
	for _, f := range pkg.Funcs {
		if f.Name == "pure" && f.Purity != ir.PurityPure {
			t.Errorf("pure func purity = %d, want PurityPure", f.Purity)
		}
	}
}

func TestDiagnosticUnknownType(t *testing.T) {
	src := `var x Nonexistent`
	doc, err := parser.Parse("test.sngl", []byte(withStd(src)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true})
	found := false
	for _, d := range diags {
		if d.Severity == ir.Error {
			found = true
		}
	}
	if !found {
		t.Error("expected error diagnostic for unknown type")
	}
}

// expectError parses src, runs Check, and asserts at least one error diagnostic
// contains the given substring.
func expectError(t *testing.T, src, substr string) {
	t.Helper()
	doc, err := parser.Parse("test.sngl", []byte(withStd(src)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true})
	for _, d := range diags {
		if d.Severity == ir.Error && contains(d.Msg, substr) {
			return
		}
	}
	var msgs strings.Builder
	for _, d := range diags {
		msgs.WriteString("\n  " + d.Error())
	}
	t.Errorf("expected error containing %q, got:%s", substr, msgs.String())
}

// expectNoErrors parses src, runs Check, and asserts no error diagnostics.
func expectNoErrors(t *testing.T, src string) {
	t.Helper()
	doc, err := parser.Parse("test.sngl", []byte(withStd(src)))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Errorf("unexpected error: %s", d.Error())
		}
	}
}

func contains(s, substr string) bool {
	return len(substr) > 0 && len(s) >= len(substr) && containsStr(s, substr)
}

func containsStr(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestBinaryOpTypeMismatch(t *testing.T) {
	expectError(t, `const x = "hello" + true`, "operator + not defined")
	expectError(t, `const x = "hello" - 1`, "operator - not defined")
	expectError(t, `const x = true && 1`, "operator && not defined")
	expectError(t, `const x = 1 || 2`, "operator || not defined")
}

func TestBinaryOpValid(t *testing.T) {
	expectNoErrors(t, `const x = 1 + 2`)
	expectNoErrors(t, `const x = 1.0 + 2`)
	expectNoErrors(t, `const x = "a" + "b"`)
	expectNoErrors(t, `const x = true && false`)
	expectNoErrors(t, `const x = 1 < 2`)
	expectNoErrors(t, `const x = 1 == 2`)
}

func TestUnaryOpTypeMismatch(t *testing.T) {
	expectError(t, `const x = !1`, "operator ! not defined")
	expectError(t, `const x = -true`, "operator - not defined")
}

func TestUnaryOpValid(t *testing.T) {
	expectNoErrors(t, `const x = !true`)
	expectNoErrors(t, `const x = -1`)
	expectNoErrors(t, `const x = -1.5`)
}

func TestCheckRefAndDeref(t *testing.T) {
	expectNoErrors(t, `
component main node {
    var x int = 0
    var p ref[int] = &x
    var y int = *p
}`)
}

func TestCheckAddrOfNonLvalue(t *testing.T) {
	expectError(t, `
component main node {
    var p ref[int] = &(1 + 2)
}`, "non-lvalue")
}

// A ref[T] parameter takes a plain T, and the value is what the callee gets.
// One declaration then serves the caller who wants the handle and the caller who
// wants the contents, which is the whole point: `&` is the difference, written
// where the choice belongs.
func TestCheckValueForARefParam(t *testing.T) {
	expectNoErrors(t, `
func peek(r ref[int]) => *r

component main node {
    var n int = 1
    var a int = peek(&n)
    var b int = peek(n)
}`)
}

// Only where the callee does nothing with the parameter but read through it. A
// value has no cell to write back to, or to outlive the call in, so a callee
// that hands the ref on has to be given a real one.
func TestCheckValueForAnEscapingRefParam(t *testing.T) {
	expectError(t, `
func keep(r ref[int]) ref[int] {
    return r
}

component main node {
    var n int = 1
    var a int = *keep(n)
}`, "lets it escape")
}

// The callee is held to that once every body is checked, not at the call: a call
// may be reached before the declaration it names.
func TestCheckValueForARefParamDeclaredLater(t *testing.T) {
	expectError(t, `
component main node {
    var n int = 1
    var a int = *keep(n)
}

func keep(r ref[int]) ref[int] {
    return r
}`, "lets it escape")
}

func TestCheckDerefNonRef(t *testing.T) {
	expectError(t, `
component main node {
    var x int = 0
    var y int = *x
}`, "cannot dereference")
}

func TestCheckAutoDerefSelect(t *testing.T) {
	expectNoErrors(t, `
struct Node {
    value int
}
component main node {
    var n Node = Node{value=0}
    var p ref[Node] = &n
    var v int = p.value
    func bump() { p.value = p.value + 1 }
}`)
}

func TestConstExprLiteral(t *testing.T) {
	expectNoErrors(t, `const x = const 42`)
	expectNoErrors(t, `const x = const (1 + 2)`)
	expectNoErrors(t, `const x = const ("a" + "b")`)
	expectNoErrors(t, `
const base = 10
const x = const (base * 2)
`)
}

func TestConstExprNonConstVarRejected(t *testing.T) {
	expectError(t, `
var y int = 3
const x = const (y + 1)
`, "not a constant expression")
}

func TestConstExprInsideComponent(t *testing.T) {
	expectError(t, `
component main node {
	var count = 0
	text(value=const count)
}
`, "not a constant expression")
}

// TestConstExprErasedFromIR guards the invariant that the checker flattens
// ConstExpr away: the operand is returned directly so downstream phases
// (optimizer, codegen) never encounter a wrapper.
func TestConstExprErasedFromIR(t *testing.T) {
	pkg := parse(t, `const x = const (1 + 2)`)
	if len(pkg.Consts) != 1 {
		t.Fatalf("got %d consts, want 1", len(pkg.Consts))
	}
	init := pkg.Consts[0].Init
	if _, ok := init.(*ir.Binary); !ok {
		t.Fatalf("expected unwrapped *ir.Binary, got %T", init)
	}
}

//
// The primary motivation for `const` is to force compile-time evaluation of
// pure function calls. If a user refactors a function from pure → impure,
// every `const fn(...)` call site surfaces the regression as a check error.

func TestConstExprUserPureFunc(t *testing.T) {
	// A const func is a compile-time value; refactoring away its purity (e.g.
	// by reading a var) is refused at the func itself.
	expectNoErrors(t, `
const func double(x int) int { return x * 2 }
var y int = const double(21)
`)
}

func TestConstExprInferredPureFuncRejected(t *testing.T) {
	// Inferred purity promises nothing: only a declared const func is a
	// compile-time value, so a caller can rely on it staying one.
	expectError(t, `
func double(x int) int { return x * 2 }
var y int = const double(21)
`, "not a constant expression")
}

func TestConstExprUserImpureFuncRejected(t *testing.T) {
	// Mutating a module-level var makes the func impure.
	expectError(t, `
var counter int
func bump(x int) int {
	counter = counter + 1
	return x + counter
}
var y int = const bump(1)
`, "not a constant expression")
}

// importResolver is a mock ResolveScheme that hands back a pre-built
// NativeImport so tests can exercise imported-func purity without running
// the real go: importer.
type importResolver struct {
	mockResolver
	native map[string]*ir.NativeImport
}

func (r *importResolver) ResolveScheme(scheme, uri, _ string) (*ir.NativeImport, error) {
	key := scheme + ":" + uri
	if ni, ok := r.native[key]; ok {
		return ni, nil
	}
	return nil, fmt.Errorf("unknown scheme import %q", key)
}

// checkWithImports runs the checker with a resolver that supplies native
// imports keyed by "scheme://uri".
func checkWithImports(src string, native map[string]*ir.NativeImport) []ir.Diagnostic {
	doc, err := parser.Parse("test.sngl", []byte(withStd(src)))
	if err != nil {
		return []ir.Diagnostic{{Severity: ir.Error, Msg: err.Error()}}
	}
	r := &importResolver{native: native}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true, Resolver: r})
	return diags
}

func intType() *ir.Type { return &ir.Type{Kind: ir.TypeInt} }

func nativeMath(purity ir.Purity) map[string]*ir.NativeImport {
	fn := &ir.Func{
		Name:    "Square",
		Params:  []*ir.Param{{Name: "x", Type: intType()}},
		Return:  intType(),
		Purity:  purity,
		Const:   purity == ir.PurityPure,
		Foreign: ir.Foreign{Path: "math", Name: "math.Square"},
	}
	return map[string]*ir.NativeImport{
		"go:math": {
			ImportPath: "math",
			Funcs:      []*ir.Func{fn},
		},
	}
}

func TestConstExprImportedPureFunc(t *testing.T) {
	src := `
import math "go:math"
var y = const math.Square(4)
`
	diags := checkWithImports(src, nativeMath(ir.PurityPure))
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Errorf("unexpected error: %s", d.Error())
		}
	}
}

func TestConstExprImportedImpureFuncRejected(t *testing.T) {
	src := `
import math "go:math"
var y = const math.Square(4)
`
	diags := checkWithImports(src, nativeMath(ir.PurityUnknown))
	found := false
	for _, d := range diags {
		if d.Severity == ir.Error && contains(d.Msg, "not a constant expression") {
			found = true
		}
	}
	if !found {
		t.Error("expected 'not a constant expression' error for impure import")
	}
}

func TestImportIdentAlias(t *testing.T) {
	r := &mockResolver{pkgs: map[string]string{
		"widgets": counterPkg,
	}}
	doc, err := parser.Parse("test.sngl", []byte(`
import . "sngl:ui"
import w "widgets"

component main node {
    w.Counter(label="Clicks")
}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true, Resolver: r})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Errorf("unexpected error: %s", d.Error())
		}
	}
}

func TestImportReplaceRoutesToReplacementURL(t *testing.T) {
	// Replace routes resolution to the replacement path. Original path "widgets"
	// resolves via "widgets_v2" (no scheme so the directory resolver is used).
	r := &mockResolver{pkgs: map[string]string{
		"widgets_v2": counterPkg,
	}}
	doc, err := parser.Parse("test.sngl", []byte(`
import . "sngl:ui"
import "widgets" => "widgets_v2"

component main node {
    widgets.Counter(label="x")
}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true, Resolver: r})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Errorf("unexpected error: %s", d.Error())
		}
	}
}

func TestImportReplacePropagatesToLibrary(t *testing.T) {
	// Main declares a replace; a library it imports has a bare `import "widgets"`
	// which must be redirected via the main's replace map.
	r := &mockResolver{pkgs: map[string]string{
		"shim": `
import . "sngl:ui"
import "widgets"

component Wrapped(label = "") node {
    widgets.Counter(label=label)
}
`,
		"widgets_v2": counterPkg,
	}}
	doc, err := parser.Parse("test.sngl", []byte(`
import "shim"
import . "sngl:ui"
import "widgets" => "widgets_v2"

component main node {
    shim.Wrapped(label="x")
}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true, Resolver: r})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Errorf("unexpected error: %s", d.Error())
		}
	}
}

func TestImportSchemeFSDispatch(t *testing.T) {
	// Verify registerImport tries ResolveSchemeFS first for scheme imports
	// (git://, http://, …) and falls back to ResolveScheme only when FS says
	// "not my scheme" (nil docs).
	r := &schemeFSResolver{
		fsPkgs: map[string]string{
			"git://example.com/widgets@v1#-": counterPkg,
		},
	}
	doc, err := parser.Parse("test.sngl", []byte(`
import . "sngl:ui"
import "widgets" => "git://example.com/widgets@v1#-"

component main node {
    widgets.Counter(label="x")
}
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true, Resolver: r})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Errorf("unexpected error: %s", d.Error())
		}
	}
}

// schemeFSResolver returns canned SNGL source for specific scheme URIs via
// ResolveSchemeFS. ResolveScheme never fires for these; falling back to it
// is a bug the test would catch.
type schemeFSResolver struct {
	mockResolver
	fsPkgs map[string]string // full "scheme://uri" → SNGL source
}

func (r *schemeFSResolver) ResolveSchemeFS(scheme, uri, _ string) ([]*ast.Document, fs.FS, error) {
	key := scheme + ":" + uri
	src, ok := r.fsPkgs[key]
	if !ok {
		return nil, nil, nil
	}
	doc, err := parser.Parse(key, []byte(src))
	if err != nil {
		return nil, nil, err
	}
	return []*ast.Document{doc}, nil, nil
}

// counterPkg is the stock imported package for the resolver tests: one
// exported component, nothing else. Shared so a test's own body shows only
// what it is actually testing.
const counterPkg = `import . "sngl:ui"

component Counter(label = "") node {
    text(value=label)
}`

func TestImportReplaceDuplicate(t *testing.T) {
	r := &mockResolver{pkgs: map[string]string{
		"widgets_v2": counterPkg,
		"widgets_v3": counterPkg,
	}}
	doc, err := parser.Parse("test.sngl", []byte(`
import "widgets" => "widgets_v2"
import "widgets" => "widgets_v3"
`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_, diags := checker.Check(doc, &checker.Config{IsMain: true, Resolver: r})
	found := false
	for _, d := range diags {
		if d.Severity == ir.Error && contains(d.Msg, "duplicate import replace") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected duplicate import replace error; diags: %v", diags)
	}
}

func TestIfConditionMustBeBool(t *testing.T) {
	expectError(t, `
func foo() {
	if 1 {
	}
}`, "if condition must be bool")
}

func TestIfConditionBoolOk(t *testing.T) {
	expectNoErrors(t, `
func foo() {
	if true {
	}
}`)
}

func TestForIteratorMustBeList(t *testing.T) {
	expectError(t, `
func foo() {
	var x int
	for var item = x {
	}
}`, "for iterator must be list")
}

func TestForIteratorListOk(t *testing.T) {
	expectNoErrors(t, `
func foo() {
	var items list[int]
	for var item = items {
	}
}`)
}

func TestAssignTypeMismatch(t *testing.T) {
	expectError(t, `
func foo() {
	var x int
	x = "hello"
}`, "cannot assign string to int")
}

func TestAssignValid(t *testing.T) {
	expectNoErrors(t, `
func foo() {
	var x int
	x = 42
}`)
}

func TestAssignIntToFloat(t *testing.T) {
	expectNoErrors(t, `
func foo() {
	var x float
	x = 42
}`)
}

func TestConstReassignment(t *testing.T) {
	expectError(t, `
const x = 1
func foo() {
	x = 2
}`, "cannot assign to const")
}

func TestReturnTypeMismatch(t *testing.T) {
	expectError(t, `
func foo() int {
	return "hello"
}`, "cannot return string as int")
}

func TestReturnTypeValid(t *testing.T) {
	expectNoErrors(t, `
func foo() int {
	return 42
}`)
}

func TestExprBodyReturnMismatch(t *testing.T) {
	// Expression body funcs infer return type from body — no explicit
	// return type annotation, so no mismatch possible for => form.
	// Test block form instead.
	expectError(t, `
func foo() int {
	return "hello"
}`, "cannot return string as int")
}

func TestExprBodyReturnValid(t *testing.T) {
	expectNoErrors(t, `
func foo() int {
	return 42
}`)
}

func TestConstNonConstRef(t *testing.T) {
	expectError(t, `
var mutable = 5
const BAD = mutable + 1
`, "non-const")
}

func TestConstConstRefOk(t *testing.T) {
	expectNoErrors(t, `
const a = 1
const b = a + 2
`)
}

func TestConstFuncCallNotAllowed(t *testing.T) {
	expectError(t, `
func compute() => 42
const x = compute()
`, "non-const")
}

func TestVarInitTypeMismatch(t *testing.T) {
	expectError(t, `var x int = "hello"`, "cannot initialize int with string")
}

func TestVarInitValid(t *testing.T) {
	expectNoErrors(t, `var x int = 42`)
}

func TestVarInitIntToFloat(t *testing.T) {
	expectNoErrors(t, `var x float = 42`)
}

func TestFuncArgTypeMismatch(t *testing.T) {
	expectError(t, `
func add(a int, b int) => a + b
func test() {
	var x = add("hello", 1)
}
`, "cannot pass string as int")
}

func TestFuncArgArityMismatch(t *testing.T) {
	expectError(t, `
func add(a int, b int) => a + b
func test() {
	var x = add(1)
}
`, "missing required argument")
}

func TestFuncArgValid(t *testing.T) {
	expectNoErrors(t, `
func add(a int, b int) => a + b
func test() {
	var x = add(1, 2)
}
`)
}

func TestGenericTypeInference(t *testing.T) {
	pkg := parse(t, `
func identity[T any](x T) => x
func first[T any](items list[T]) T {
	return items[0]
}
func test() {
	var a = identity(42)
	var b = identity("hello")
	var items list[int]
	var c = first(items)
}
`)
	// Verify inferred return types via function IR.
	for _, fn := range pkg.Funcs {
		switch fn.Name {
		case "identity":
			if fn.Return == nil || fn.Return.String() != "T" {
				t.Errorf("identity return type: got %s, want T", fn.Return)
			}
		case "first":
			if fn.Return == nil || fn.Return.String() != "T" {
				t.Errorf("first return type: got %s, want T", fn.Return)
			}
		}
	}
}

func TestMethodInstanceCall(t *testing.T) {
	// 2.add(3) — receiver is implicit first arg.
	expectNoErrors(t, `
func int.add(a int, b int) => a + b
func test() {
	var x = 2.add(3)
}
`)
}

func TestMethodStaticCall(t *testing.T) {
	// int.add(2, 3) — all args explicit.
	expectNoErrors(t, `
func int.add(a int, b int) => a + b
func test() {
	var x = int.add(2, 3)
}
`)
}

func TestMethodInstanceWrongArgType(t *testing.T) {
	expectError(t, `
func int.add(a int, b int) => a + b
func test() {
	var x = 2.add("hello")
}
`, "cannot pass string as int")
}

func TestMethodStaticWrongArgType(t *testing.T) {
	expectError(t, `
func int.add(a int, b int) => a + b
func test() {
	var x = int.add(2, "hello")
}
`, "cannot pass string as int")
}

func TestMethodStaticArity(t *testing.T) {
	expectError(t, `
func int.add(a int, b int) => a + b
func test() {
	var x = int.add(2)
}
`, "missing required argument")
}

func TestMethodInstanceArity(t *testing.T) {
	// Instance form shifts sig: 2.add() passes only receiver, missing second param.
	expectError(t, `
func int.add(a int, b int) => a + b
func test() {
	var x = 2.add()
}
`, "missing required argument")
}

func TestMethodStringReceiver(t *testing.T) {
	expectNoErrors(t, `
func string.shout(s string) string {
	return s
}
func test() {
	var x = "hello".shout()
	var y = string.shout("hello")
}
`)
}

func TestStdlibComponentResolution(t *testing.T) {
	// text() should resolve as a stdlib component, not an error.
	expectNoErrors(t, `
component main node {
	text(value="hello")
}
`)
}

func TestStdlibComponentWithChildren(t *testing.T) {
	expectNoErrors(t, `
component main node {
	vbox {
		text(value="a")
		text(value="b")
	}
}
`)
}

func TestStdlibComponentUnknownProp(t *testing.T) {
	expectError(t, `
component main node {
	text(bogus="bad")
}
`, `unknown prop "bogus" on component text`)
}

func TestStdlibMethodCall(t *testing.T) {
	expectNoErrors(t, `
func test() {
	var x = "hello".upper()
	var y = "hello".length()
}
`)
}

func TestStdlibListMethodCall(t *testing.T) {
	expectNoErrors(t, `
func test() {
	var items = [1, 2, 3]
	var n = items.length()
}
`)
}

func TestStdlibComponentCallStmt(t *testing.T) {
	expectNoErrors(t, `
component main node {
	text(value="hello")
	button(text="click me")
}
`)
}

func TestStdlibQualifiedAccess(t *testing.T) {
	// A stdlib import's alias qualifies the stdlib even when the user shadows
	// the same name unqualified.
	expectNoErrors(t, `
import sngl "sngl:ui"

component text() sngl.node {}
component main sngl.node {
	sngl.text(value="stdlib text")
	text()
}
`)
}

func TestBodyDisambiguation(t *testing.T) {
	pkg := parse(t, `
component greeting() node {}

func sideEffect() {}

component main node {
	greeting()
	button(text="go", @click { sideEffect() })
	if true {
		greeting()
	}
}
`)
	// Find main component.
	var main *ir.Component
	for _, c := range pkg.Components {
		if c.Name == "main" {
			main = c
		}
	}
	if main == nil {
		t.Fatal("main component not found")
	}
	if len(main.Stmts) == 0 {
		t.Fatal("Body is empty")
	}

	// First statement: greeting() → NodeInst (component instantiation).
	ni, ok := main.Stmts[0].(*ir.NodeInst)
	if !ok {
		t.Fatalf("Body[0]: want *NodeInst, got %T", main.Stmts[0])
	}
	if ni.Name != "greeting" {
		t.Errorf("NodeInst.Name = %q, want %q", ni.Name, "greeting")
	}
	if ni.Component.In(pkg) == nil {
		t.Error("NodeInst.Component is nil, want resolved component")
	}

	// Second statement: a node, whose handler is where the call went. The
	// disambiguation this test is about is between a component call and a
	// function call; a function call is only a statement in a body that runs,
	// so the function half of the pair is asserted in a handler.
	btn, ok := main.Stmts[1].(*ir.NodeInst)
	if !ok {
		t.Fatalf("Body[1]: want *NodeInst, got %T", main.Stmts[1])
	}
	handlers := slices.Collect(btn.Handlers())
	if len(handlers) != 1 {
		t.Fatalf("Body[1]: want one resolved handler, got %#v", handlers)
	}
	cs, ok := handlers[0].Func().Block[0].(*ir.CallStmt)
	if !ok {
		t.Fatalf("handler[0]: want *CallStmt, got %T", handlers[0].Func().Block[0])
	}
	if cs.Call == nil {
		t.Error("CallStmt.Call is nil, want resolved call")
	} else if cs.Call.Func.In(pkg) == nil {
		t.Error("CallStmt.Call.Func is nil, want resolved function")
	}

	// Third statement: if → If with nested NodeInst.
	ifStmt, ok := main.Stmts[2].(*ir.If)
	if !ok {
		t.Fatalf("Body[2]: want *If, got %T", main.Stmts[2])
	}
	if len(ifStmt.Body) != 1 {
		t.Fatalf("If.Body length = %d, want 1", len(ifStmt.Body))
	}
	if _, ok := ifStmt.Body[0].(*ir.NodeInst); !ok {
		t.Errorf("If.Body[0]: want *NodeInst, got %T", ifStmt.Body[0])
	}
}

func TestBodyForLoop(t *testing.T) {
	pkg := parse(t, `
component main node {
	var items = [1, 2, 3]
	for var item = items {
		text(value="hi")
	}
}
`)
	var main *ir.Component
	for _, c := range pkg.Components {
		if c.Name == "main" {
			main = c
		}
	}
	if main == nil {
		t.Fatal("main component not found")
	}

	// Find the For statement (skip any non-For stmts).
	var forStmt *ir.For
	for _, s := range main.Stmts {
		if f, ok := s.(*ir.For); ok {
			forStmt = f
			break
		}
	}
	if forStmt == nil {
		t.Fatal("For statement not found in Body")
	}
	if forStmt.ElemType == nil {
		t.Fatal("For.ElemType is nil")
	}
	if len(forStmt.Body) != 1 {
		t.Fatalf("For.Body length = %d, want 1", len(forStmt.Body))
	}
	if _, ok := forStmt.Body[0].(*ir.NodeInst); !ok {
		t.Errorf("For.Body[0]: want *NodeInst, got %T", forStmt.Body[0])
	}
}

// A function call is not a statement of a view body, in either spelling. A view
// body describes a rendered tree and nothing walks it looking for something to
// run, so such a call was checked, lowered and then dropped -- it compiled
// clean and never ran.
func TestBodyRejectsAFunctionCall(t *testing.T) {
	for _, tc := range []struct {
		what string
		body string
	}{
		{"called", "doStuff()"},
		// The bare identifier resolved to a call of its own, so it has to be
		// refused by the same rule rather than through the parser.
		{"bare", "doStuff"},
		{"method", "xs.push(1)"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectError(t, `
func doStuff() {}

component main node {
	var xs = [1]

	`+tc.body+`
}
`, "not a statement in a view body")
		})
	}
}

// And it is a statement everywhere a body runs.
func TestAFunctionCallIsAStatementWhereSomethingRunsIt(t *testing.T) {
	expectNoErrors(t, `
import . "sngl:ui"

func doStuff() {}

component main node {
	func local() {
		doStuff()
	}

	effect(@mount { doStuff() })
	button(text="go", @click { doStuff() })
}
`)
}

func TestBodyRejectsAnImperativeStatement(t *testing.T) {
	for _, tc := range []struct {
		what string
		stmt string
	}{
		{"assign", "n = 5"},
		{"compound", "n += 1"},
		{"index", "xs[0] = 2"},
		{"field", "p.x = 2"},
		{"increment", "n++"},
		{"decrement", "n--"},
		{"toggle", "flag!!"},
		{"return", "return"},
		{"returnValue", "return 3"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			expectError(t, `
struct point {
	x int
}

component main node {
	var n = 0
	var flag = false
	var xs = [1]
	var p = point{x = 1}

	`+tc.stmt+`
}
`, "not a statement in a view body")
		})
	}
}

func TestAnImperativeStatementIsFineWhereSomethingRunsIt(t *testing.T) {
	expectNoErrors(t, `
import . "sngl:ui"

var n = 0
var flag = false

func bump() {
	n = 5
	n += 1
	n++
	n--
	flag!!
}

component main node {
	func local() {
		n++
	}

	effect(@mount { n = 1 })
	button(text="go", @click { flag!! })
}
`)
}

func TestAValueFuncMayAskTheHost(t *testing.T) {
	expectNoErrors(t, `
import dialog "sngl:dialog"
import . "sngl:ui"

func sure() bool {
	return dialog.Alert.confirm("Delete?")
}

component main node {
	var kept = true

	button(text="{kept}", @click { kept = !sure() })
}
`)
}

func TestAnonymousWindowHasEmptyName(t *testing.T) {
	src, err := os.ReadFile("../../testdata/window_anonymous_no_synthetic.sngl")
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	doc, err := parser.Parse("window_anonymous_no_synthetic.sngl", src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, diags := checker.Check(doc, &checker.Config{IsMain: true})
	for _, d := range diags {
		if d.Severity == ir.Error {
			t.Fatalf("unexpected diagnostic: %s", d.Error())
		}
	}
	if len(pkg.Body) != 1 {
		t.Fatalf("got %d root statements, want the window", len(pkg.Body))
	}
	w, ok := pkg.Body[0].(*ir.NodeInst)
	if !ok {
		t.Fatalf("root statement is %T, want the window", pkg.Body[0])
	}
	if got := w.ID; got != "" {
		t.Fatalf("want empty id, got %q", got)
	}
}

// A canvas accepts shapes because its default slot names that tree.
func TestCheckShapeType(t *testing.T) {
	expectNoErrors(t, `
import . "sngl:ui"
import draw "sngl:ui/draw"

component myWidget() node {
    draw.canvas(width=400px, height=300px) {
        draw.rect(x=10.0, y=10.0, w=100.0, h=50.0)
        draw.circle(cx=50.0, cy=50.0, r=30.0)
    }
}
`)
}

// A member hosts nothing unless it declares a slot: `rect` declares none, so
// the old "a shape contains shapes without saying so" rule is gone. A member
// that does declare one, and names no tree on it, hosts its own family.
func TestCheckShapeHostsOnlyThroughASlot(t *testing.T) {
	expectError(t, `
import . "sngl:ui"
import draw "sngl:ui/draw"

component myWidget() node {
    draw.canvas(width=400px, height=300px) {
        draw.rect(x=10.0, y=10.0, w=100.0, h=50.0) {
            draw.circle(cx=50.0, cy=50.0, r=30.0)
        }
    }
}
`, "does not accept children")

	expectNoErrors(t, `
import . "sngl:ui"
import draw "sngl:ui/draw"

component group(children ...component) draw.shape {
    children
}

component myWidget() node {
    draw.canvas(width=400px, height=300px) {
        group() {
            draw.circle(cx=50.0, cy=50.0, r=30.0)
        }
    }
}
`)
}

func TestCheckShapeTypeRejectsNonShape(t *testing.T) {
	expectError(t, `
import . "sngl:ui"
import draw "sngl:ui/draw"

component notAShape() node {}
component myWidget() node {
    draw.canvas(width=400px, height=300px) {
        notAShape() {}
    }
}
`, "expected shape component in canvas, got notAShape")
}

// `shape` names the tree, so it resolves -- as a type whose values are
// handles to its members, and not as a value itself.
func TestCheckShape_IsNotAValue(t *testing.T) {
	expectError(t, `
import . "sngl:ui"
import draw "sngl:ui/draw"

component myWidget() node {
    var bad = draw.shape
}
`, "shape names a family, which is not a value")
}

func TestCheckCanvasStdlib(t *testing.T) {
	// Its own imports, because writing any leaves withStd's alone: the drawing
	// surface is imported by a program that draws, not by every program.
	expectNoErrors(t, `
import . "sngl:ui"
import draw "sngl:ui/draw"

component myWidget() node {
    draw.canvas(width=400px, height=300px) {
        draw.rect(x=10.0, y=10.0, w=100.0, h=50.0, style=draw.Style{}) {}
        draw.circle(cx=50.0, cy=50.0, r=30.0, style=draw.Style{}) {}
        draw.canvasText(x=10.0, y=10.0, content="hello", style=draw.Style{}) {}
    }
}
`)
}

// A component-level func is desugared onto the component: a synthetic
// declaration is built with a receiver prepended. The marks belong to the
// declaration and not to its parameter list, so they are carried over — a mark
// written in a component body would otherwise be accepted by the parser and
// reach the IR as nothing at all.
func TestComponentFuncKeepsItsMarks(t *testing.T) {
	src := withStd(`
component main node {
    #[foreign("js:./api", "shout")]
    func shout() => "hi"

    text(value=shout())
}
`)
	doc, err := parser.Parse("test.sngl", []byte(src))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	pkg, _ := checker.Check(doc, &checker.Config{IsMain: true})
	for _, fn := range pkg.Funcs {
		if fn.Name != "shout" {
			continue
		}
		if fn.Foreign.Name != "shout" || fn.Foreign.Path != "./api" {
			t.Errorf("Foreign = %+v, want the mark the declaration carries", fn.Foreign)
		}
		return
	}
	t.Fatal("no shout method registered")
}
