package fyne

import (
	"fmt"
	astgo "go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/module"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// intrinsicPrefix is the namespace every fyne primitive's #[intrinsic] id
// carries. The prefix is the platform whose codegen answers to the id, so a
// fyne primitive can never collide with a stdlib intrinsic or with another
// platform's.
const intrinsicPrefix = "fyne:"

// specPropName is the primitive prop carrying the Spec record. Renaming it
// here means renaming it in fyne.sngl.
const specPropName = "spec"

// fyneArg is one argument the Go constructor is called with, decoded from the
// SNGL `Arg` record. Prop names a value prop of the primitive; when the
// instantiation supplied it, its expression is the argument. Raw is Go source
// spliced verbatim, and is the fallback when Prop names a prop the caller left
// out — a Fyne constructor takes its content up front, so the argument has to
// be something.
type fyneArg struct {
	Raw  string
	Prop string
	// Type is the Go declaration a Raw argument continues from, when Raw is a
	// call or a literal belonging to a package this file has to name. The
	// alias is the emitting context's to assign, so the Native is qualified
	// where the argument is rendered and Raw is whatever follows it --
	// `fynetext.Style` plus `().WithBold()`. Empty for the arguments a Spec
	// writes in fyne.sngl, which name no package.
	Type fyneNative
	// Method and MethodArg end a typed Raw in one more call whose argument
	// is an expression the build cannot write as text: a span's kind read
	// from data.
	Method    string
	MethodArg ir.Expr
}

// fyneHandler is the Fyne callback field one declared event is assigned to,
// decoded from the SNGL `Handler` record. Signature is Fyne's spelling of the
// event's parameters.
type fyneHandler struct {
	Field     string
	Signature string
	// Set is the function a handler is attached through, handed the widget
	// and the handler, where the callback is no field the handler's Go type
	// can be assigned to: a window's key, which hears the program's own
	// KeyPress. Field is still what detaching clears. Empty has the handler
	// assigned to Field.
	Set fyneNative
	// Press is the function a test's trigger of the event calls, handed the
	// widget and the event's arguments, where the event has a route into the
	// widget the way a user's input takes it: a window's key, heard by the
	// window and then delivered to what is focused. Empty has the trigger run
	// Field.
	Press fyneNative
	// Report says the host only tells of the event, so an empty handler is
	// attached nowhere.
	Report bool
}

// ignores reports whether a handler of the event with this body is left off
// the widget.
func (h fyneHandler) ignores(body []ir.Stmt) bool {
	return (h.Report || h.Set.Name != "") && len(body) == 0
}

// fyneSpec is one widget's construction, decoded from the SNGL `Spec` record
// the primitive was instantiated with. Everything this platform knows about
// Fyne arrives here: no Go code below names a Fyne type, a constructor, or a
// component.
// fyneNative is a Go declaration reference: the import path and the
// identifier in it. The alias it is qualified with is not here, because it is
// not the Spec's to choose -- see fyneSpec.qualify.
type fyneNative struct {
	Path string
	Name string
}

type fyneSpec struct {
	// toplevel is the platform's own Toplevel (toplevelSpec).
	toplevel bool
	// slotBox is the field holding the *fyne.Container a render slot inside the
	// widget renders into, for a widget that is not one itself.
	slotBox string
	New     fyneNative
	Args    []fyneArg
	GoType  fyneNative
	// Add is the method a multi-child container attaches each child with;
	// Content the field a single-child container assigns its child to. Which
	// applies is decided by Content being set, because that is the case with
	// no method to call.
	Add     string
	Content string
	// Setters maps a value prop to the Go method it becomes, without the
	// receiver: "SetText" emits `w.SetText(v)`. A prop absent here has no
	// Fyne surface to reach, so the assignment is dropped.
	Setters map[string]string
	// SetterFuncs maps a value prop to the Go function it becomes, which
	// takes the widget first: a setter fyne gives no method for.
	SetterFuncs map[string]fyneNative
	// SetterArgs splits a prop's value into the setter's arguments, for a
	// setter that takes a record's fields rather than the record: a span's
	// style is a SNGL struct the runtime has no type for.
	SetterArgs map[string]func(ir.Expr) []ir.Expr
	// Currents maps a prop to the Go field holding the value its setter
	// writes, for a widget whose setter fires its own change callback even
	// when the value is the one it holds: the assignment is skipped then, or
	// a binding's write-back re-syncing the widget from inside that callback
	// calls it again until the stack runs out (Select.SetSelected).
	Currents map[string]string
	// Handlers maps a declared event to its callback field.
	Handlers map[string]fyneHandler
	// CtorProps holds the expression the instantiation gave each prop an Arg
	// names. Harvested from the prop assignments lowering emits immediately
	// after the node's CreateNode, which is the only place they are known to
	// be in scope.
	CtorProps map[string]ir.Expr
	// CtorOnly names the props the constructor reads and no setter can write
	// again. The write that seeded CtorProps is answered by the constructor;
	// any other write to one of these reaches the screen not at all.
	CtorOnly map[string]bool
	// Boxed is set when the node's look asks for anything, which shows it in
	// a fynelayout.Box; see box.go.
	Boxed bool
}

// fyneColor is an RGBA color a span's literal names.
type fyneColor struct{ R, G, B, A uint8 }

// aliaser assigns the alias an import path's symbols are qualified with. The
// Go context implements it; see golang.GoIRContext.AliasFor.
type aliaser interface {
	AliasFor(path string) string
}

// qualify renders a Native as Go source: the identifier, qualified with
// whatever alias the emitting context assigns its path. A Native with no path
// is a bare identifier and is emitted as written.
//
// The prefix is the pointer and slice syntax a type carries, which sits
// outside the qualification: "*Container" in fyne.io/fyne/v2 is
// "*<alias>.Container".
func (n fyneNative) qualify(a aliaser) string {
	if n.Name == "" {
		return ""
	}
	if n.Path == "" || a == nil {
		return n.Name
	}
	alias := a.AliasFor(n.Path)
	if alias == "" {
		return n.Name
	}
	i := 0
	for i < len(n.Name) && (n.Name[i] == '*' || n.Name[i] == '[' || n.Name[i] == ']') {
		i++
	}
	return n.Name[:i] + alias + "." + n.Name[i:]
}

// isSingleChild reports whether this widget takes its child through a field
// rather than through a method.
func (s *fyneSpec) isSingleChild() bool { return s.Content != "" }

// addMethod is the method one child is attached with. Fyne's containers all
// spell it `Add`, so a Spec that says nothing gets that.
func (s *fyneSpec) addMethod() string {
	if s.Add != "" {
		return s.Add
	}
	return "Add"
}

// fynePrimitive returns the primitive a component resolved to — "Widget",
// "Container", "Wrapper" — or "" for anything that is not one. Read off the
// #[intrinsic] id rather than the declaration's name: every widget in
// fyne.sngl inlines down to one of these, and matching the name would also
// match a user component that happened to be called Widget.
func fynePrimitive(comp *ir.Component) string {
	if comp == nil {
		return ""
	}
	id, ok := strings.CutPrefix(comp.Intrinsic, intrinsicPrefix)
	if !ok {
		return ""
	}
	return id
}

// specFromProps decodes the Spec a primitive node was instantiated with.
// props is the node's prop expressions by name, harvested from the
// assignments lowering emits after CreateNode.
//
// A primitive with no decodable Spec is an authoring error rather than a node
// to skip: skipping it drops the widget while leaving the AppendChild that
// names it behind, which is issue #120's shape — output that does not compile,
// from a build that reported success.
func specFromProps(pkg *ir.Package, tag string, props map[string]ir.Expr) (*fyneSpec, error) {
	sp, err := decodeSpec(pkg, tag, props)
	if sp != nil {
		sp.Boxed = boxedLook(props)
	}
	return sp, err
}

func decodeSpec(pkg *ir.Package, tag string, props map[string]ir.Expr) (*fyneSpec, error) {
	if markupTags(tag) {
		return markupSpec(pkg, tag, props)
	}
	if tag == toplevelTag {
		return toplevelSpec(pkg, props), nil
	}
	if sp := imageSpecFor(tag, props); sp != nil {
		return sp, nil
	}
	if sp := menuSpecFor(tag, props); sp != nil {
		return sp, nil
	}
	if sp := tabsSpecFor(tag, props); sp != nil {
		return sp, nil
	}
	raw := props[specPropName]
	if raw == nil {
		return nil, fmt.Errorf("fyne primitive %s was instantiated without a %s record", tag, specPropName)
	}
	lit := specRecord(tag, specPropName, raw)
	sp := &fyneSpec{
		Setters:   map[string]string{},
		Currents:  map[string]string{},
		Handlers:  map[string]fyneHandler{},
		CtorProps: props,
	}
	for _, f := range lit.Fields {
		switch f.Name {
		case "new":
			sp.New = nativeFromExpr(tag, f.Value)
		case "goType":
			sp.GoType = nativeFromExpr(tag, f.Value)
		case "add":
			sp.Add = specString(tag, "spec.add", f.Value)
		case "content":
			sp.Content = specString(tag, "spec.content", f.Value)
		case "args":
			for _, e := range specList(tag, "spec.args", f.Value) {
				sl := specRecord(tag, "spec.args", e)
				var a fyneArg
				a.Raw = specString(tag, "Arg.raw", structField(sl, "raw"))
				a.Prop = specString(tag, "Arg.prop", structField(sl, "prop"))
				sp.Args = append(sp.Args, a)
			}
		case "setters":
			for _, e := range specList(tag, "spec.setters", f.Value) {
				sl := specRecord(tag, "spec.setters", e)
				prop := specString(tag, "Setter.prop", structField(sl, "prop"))
				call := specString(tag, "Setter.call", structField(sl, "call"))
				if prop != "" && call != "" {
					sp.Setters[prop] = call
				}
				if fn := structField(sl, "fn"); prop != "" && fn != nil {
					if n := nativeFromExpr(tag, fn); n.Name != "" {
						if sp.SetterFuncs == nil {
							sp.SetterFuncs = map[string]fyneNative{}
						}
						sp.SetterFuncs[prop] = n
					}
				}
				if cur := specString(tag, "Setter.current", structField(sl, "current")); prop != "" && cur != "" {
					sp.Currents[prop] = cur
				}
			}
		case "handlers":
			for _, e := range specList(tag, "spec.handlers", f.Value) {
				sl := specRecord(tag, "spec.handlers", e)
				on := specString(tag, "Handler.on", structField(sl, "on"))
				var h fyneHandler
				h.Field = specString(tag, "Handler.field", structField(sl, "field"))
				h.Signature = specString(tag, "Handler.signature", structField(sl, "signature"))
				if report, ok := structField(sl, "report").(*ir.Literal); ok {
					h.Report = report.Value == "true"
				}
				if _, err := signatureParams(tag, on, h.Signature); err != nil {
					return nil, err
				}
				if on != "" && h.Field != "" {
					sp.Handlers[on] = h
				}
			}
		}
	}
	if sp.New.Name == "" || sp.GoType.Name == "" {
		return nil, ir.Decline("fyne", "fyne primitive %s: Spec needs both `new` and `goType`", tag)
	}
	if err := checkSpecGo(tag, sp); err != nil {
		return nil, err
	}
	// A prop an Arg hands the constructor and no Setter writes is the
	// constructor's alone: a grid's column count. Its first write is answered
	// by the constructor, and any other is reported as reaching nothing.
	for _, a := range sp.Args {
		_, set := sp.Setters[a.Prop]
		if _, fn := sp.SetterFuncs[a.Prop]; fn {
			set = true
		}
		if a.Prop != "" && !set {
			if sp.CtorOnly == nil {
				sp.CtorOnly = map[string]bool{}
			}
			sp.CtorOnly[a.Prop] = true
		}
	}
	return sp, nil
}

// goIdent is a Go identifier, and goTypeName one a type carries its pointer
// and slice syntax in front of ("*Label", "[]string").
var (
	goIdent    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	goTypeName = regexp.MustCompile(`^[*\[\]]*[A-Za-z_][A-Za-z0-9_]*$`)
)

// checkSpecGo holds what a Spec splices into the Go it writes to what that
// position takes: an import path, a name, a method or a field, and an
// argument's raw Go an expression. A Spec a program writes for a widget of its
// own is believed as fyne.sngl's are, and one that names no Go the platform
// can write is the platform declining the program, not Go that fails to
// compile.
func checkSpecGo(tag string, sp *fyneSpec) error {
	bad := func(what, v string) error {
		return ir.Decline("fyne", "fyne primitive %s: %s %q is not one Go takes", tag, what, v)
	}
	natives := map[string]fyneNative{"new": sp.New, "goType": sp.GoType}
	for prop, n := range sp.SetterFuncs {
		natives["the setter of "+prop] = n
	}
	for _, what := range slices.Sorted(maps.Keys(natives)) {
		n := natives[what]
		if n.Path != "" && module.CheckImportPath(n.Path) != nil {
			return bad(what+"'s path", n.Path)
		}
		if !goTypeName.MatchString(n.Name) {
			return bad(what+"'s name", n.Name)
		}
	}
	written := map[string]string{"add": sp.Add, "content": sp.Content}
	for _, what := range slices.Sorted(maps.Keys(written)) {
		v := written[what]
		if v != "" && !goIdent.MatchString(v) {
			return bad(what, v)
		}
	}
	for _, m := range []map[string]string{sp.Setters, sp.Currents} {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if v := m[k]; !goIdent.MatchString(v) {
				return bad("the method or field", v)
			}
		}
	}
	for _, ev := range slices.Sorted(maps.Keys(sp.Handlers)) {
		if h := sp.Handlers[ev]; !goIdent.MatchString(h.Field) {
			return bad("the handler field", h.Field)
		}
	}
	for _, a := range sp.Args {
		if a.Raw == "" {
			continue
		}
		if _, err := parser.ParseExpr(a.Raw); err != nil {
			return bad("the argument", a.Raw)
		}
	}
	return nil
}

// emPx is an em on this platform: the default theme's text size.
const emPx = 14

// enumOrString reads an enum member, or a plain string, as its name.
func enumOrString(e ir.Expr) string {
	if id, ok := e.(*ir.Ident); ok && id.Member != "" {
		return id.Member
	}
	v, _ := codegen.IRLiteralString(e)
	return v
}

// colorFromExpr reads a `color{r=.., g=.., b=.., a=..}` literal, or nil for any
// other expression.
func colorFromExpr(e ir.Expr) *fyneColor {
	sl, ok := e.(*ir.StructLit)
	if !ok {
		return nil
	}
	var c fyneColor
	into := map[string]*uint8{"r": &c.R, "g": &c.G, "b": &c.B, "a": &c.A}
	seen := 0
	for _, f := range sl.Fields {
		p, ok := into[f.Name]
		if !ok {
			continue
		}
		v, ok := literalNumber(f.Value)
		if !ok {
			return nil
		}
		*p = uint8(v)
		seen++
	}
	if seen == 0 {
		return nil
	}
	return &c
}

// literalNumber reads a numeric literal: a color's channel. A measurement is
// ir.MeasurementPx's.
func literalNumber(e ir.Expr) (float64, bool) {
	lit, ok := e.(*ir.Literal)
	if !ok || lit == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(lit.Value, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// ctorArgs renders this widget's constructor arguments. A prop-backed Arg
// resolves to the expression the instantiation gave that prop; when the prop
// was left out, the Arg's raw text stands in.
func (s *fyneSpec) ctorArgs(al aliaser) []ir.Expr {
	out := make([]ir.Expr, 0, len(s.Args))
	for _, a := range s.Args {
		if a.Prop != "" {
			if e, ok := s.CtorProps[a.Prop]; ok && e != nil {
				out = append(out, e)
				continue
			}
		}
		// The spec writes the argument as Go and says its type where it
		// names one; text it leaves untyped is no SNGL value.
		if a.Type.Name != "" {
			t := ir.NativeGoNamed(a.Type.qualify(al))
			e := rawGoExpr(a.Type.qualify(al)+a.Raw, t)
			if a.Method != "" {
				e = methodCall(e, a.Method, []ir.Expr{a.MethodArg}, t)
			}
			out = append(out, e)
			continue
		}
		out = append(out, rawGoExpr(a.Raw, nil))
	}
	return out
}

// rawGoExpr wraps Go source so the language renderer emits it verbatim. An
// ir.Ident resolving to nothing renders as its name, which is what makes a
// Spec able to name a constructor argument — `nil`, `""`, a numeric default —
// without this package holding a table of the ones it knows.
func rawGoExpr(src string, t *ir.Type) ir.Expr {
	return &ir.Ident{Name: src, Type: t}
}

// structField returns the value of a named field in a struct literal, or nil.
func structField(sl *ir.StructLit, name string) ir.Expr {
	for _, f := range sl.Fields {
		if f.Name == name {
			return f.Value
		}
	}
	return nil
}

// signatureParams parses a callback signature into its parameters, one name
// and Go type each.
//
// Parsed as Go rather than split on spaces: the parameters become the promoted
// handler's, and the handler body refers to one of them by the name Spec's
// `param` gives -- so what counts as a parameter has to be what Go says, not
// what a delimiter guess says. Two string heuristics that disagreed is how an
// unnamed parameter got dropped from `func(string)` while `func(v, w int)`,
// which names every one of them, was rejected.
func signatureParams(tag, on, sig string) ([]*ir.Param, error) {
	if sig == "" {
		return nil, nil
	}
	expr, err := parser.ParseExpr(sig + "{}")
	if err != nil {
		return nil, fmt.Errorf("fyne primitive %s: handler %q signature %q is not a Go func type: %v", tag, on, sig, err)
	}
	fn, ok := expr.(*astgo.FuncLit)
	if !ok || fn.Type == nil {
		return nil, fmt.Errorf("fyne primitive %s: handler %q signature %q is not a func type", tag, on, sig)
	}
	if fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
		return nil, fmt.Errorf("fyne primitive %s: handler %q signature %q returns a value; "+
			"the promoted handler returns nothing", tag, on, sig)
	}
	var out []*ir.Param
	if fn.Type.Params == nil {
		return out, nil
	}
	for _, f := range fn.Type.Params.List {
		var buf strings.Builder
		if err := printer.Fprint(&buf, token.NewFileSet(), f.Type); err != nil {
			return nil, fmt.Errorf("fyne primitive %s: handler %q signature %q: %v", tag, on, sig, err)
		}
		if len(f.Names) == 0 {
			return nil, fmt.Errorf("fyne primitive %s: handler %q signature %q needs a name for every "+
				"parameter (the %s has none); the handler body refers to one by name", tag, on, sig, buf.String())
		}
		for _, n := range f.Names {
			out = append(out, &ir.Param{
				Name: n.Name,
				Type: ir.NativeGoNamed(buf.String()),
			})
		}
	}
	return out, nil
}

// nativeFromExpr reads a Native record. A bare string is accepted as the
// identifier alone, which is what a Go builtin or a name already in scope
// needs.
func nativeFromExpr(tag string, e ir.Expr) fyneNative {
	if sl, ok := e.(*ir.StructLit); ok {
		var n fyneNative
		n.Path = specString(tag, "Native.path", structField(sl, "path"))
		n.Name = specString(tag, "Native.name", structField(sl, "name"))
		return n
	}
	return fyneNative{Name: specString(tag, "Native", e)}
}

// The Spec is a const prop, so the optimizer has folded it to literals all the
// way down (optimize.foldConstArg). A part of it that is not one is a compiler
// bug, and reading it as empty would build a widget out of nothing. A field
// the record leaves out is nil, which is the empty the declaration defaults to.

func specString(tag, what string, e ir.Expr) string {
	if e == nil {
		return ""
	}
	s, ok := codegen.IRLiteralString(e)
	if !ok {
		panic(fmt.Sprintf("internal: fyne primitive %s: %s not folded to a string literal: %T", tag, what, e))
	}
	return s
}

func specList(tag, what string, e ir.Expr) []ir.Expr {
	if e == nil {
		return nil
	}
	ll, ok := e.(*ir.ListLit)
	if !ok {
		panic(fmt.Sprintf("internal: fyne primitive %s: %s not folded to a list literal: %T", tag, what, e))
	}
	return ll.Elems
}

func specRecord(tag, what string, e ir.Expr) *ir.StructLit {
	sl, ok := e.(*ir.StructLit)
	if !ok {
		panic(fmt.Sprintf("internal: fyne primitive %s: %s not folded to a struct literal: %T", tag, what, e))
	}
	return sl
}
