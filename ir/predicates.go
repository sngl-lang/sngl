package ir

import (
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
)

// IR-level predicates and accessors shared by the checker and every codegen
// backend. These are properties of the IR, not of any target language, so they
// live here alongside IsColorStruct/IsDateStruct/etc. rather than being
// reimplemented per consumer.

// IsNullToFuncConv reports whether n converts a null literal to a func type
// (`null` used where a func value is expected). Consumers render their own
// language-specific stub for the callable substitute; the detection is shared.
func IsNullToFuncConv(n *Conversion) bool {
	if n == nil || n.Type == nil || n.Type.Kind != TypeFunc {
		return false
	}
	lit, ok := n.Operand.(*Literal)
	return ok && lit.Type != nil && lit.Type.Kind == TypeNull
}

// IsOptionUnwrap reports whether a conversion is the unwrap a null test
// earns: an option[T] read in the branch where it cannot be null, typed T.
//
// It is a conversion rather than a Unary{UnaryDeref} because a deref means
// ref[T] to everything that already reads one -- passNoRef rewrites it to
// `.value` on a box, and the folder drops it outright when the operand is not
// a ref. What each language emits for it differs: Go's option[T] is *T and
// needs the star, Kotlin's is T? and needs `!!`, and JavaScript's is the value
// itself and needs nothing.
func IsOptionUnwrap(n *Conversion) bool {
	if n == nil || n.Type == nil || n.Operand == nil {
		return false
	}
	src := n.Operand.ExprType()
	if src == nil || src.Kind != TypeOption || len(src.Elems) != 1 || src.Elems[0] == nil {
		return false
	}
	return src.Elems[0].Equal(n.Type)
}

// IsOptionWrap reports whether a conversion is the promotion of a bare T into
// the option[T] a declaration asked for -- the inverse of IsOptionUnwrap.
//
// A null operand is not one: `null` already IS the empty option on every
// target, and each language answers it before it reaches here. Neither is an
// option operand, which is variance between two options rather than a
// promotion.
//
// The wrap has to survive folding and reach codegen because it is not a no-op
// everywhere: Go's option[T] is *T, so the T needs a box. Kotlin's is T? and
// JavaScript's is the value itself, and both emit the operand unchanged.
func IsOptionWrap(n *Conversion) bool {
	if n == nil || n.Type == nil || n.Operand == nil {
		return false
	}
	if n.Type.Kind != TypeOption || len(n.Type.Elems) != 1 || n.Type.Elems[0] == nil {
		return false
	}
	src := n.Operand.ExprType()
	if src == nil {
		return false
	}
	switch src.Kind {
	case TypeNull, TypeOption, TypeInvalid:
		return false
	}
	return src.Equal(n.Type.Elems[0])
}

// IsErrorRaiseFunc reports whether fn is the error-raise intrinsic: either the
// "error.raise" intrinsic, or the stdlib error.raise method (whose wrapper does
// not carry Intrinsic, so the receiver+name pair is the stable identifier).
func IsErrorRaiseFunc(fn *Func) bool {
	if fn == nil {
		return false
	}
	if fn.Intrinsic == "error.raise" {
		return true
	}
	return fn.RecvName() == "error" && fn.Name == "raise"
}

// AlertConfirmID is sngl:dialog's Alert.confirm, the one call of Alert's that
// waits for an answer.
const AlertConfirmID = "Alert.confirm"

// The ids sngl:test's methods are marked with. No language emits them as calls:
// each test harness answers them where it lowers a test body.
const (
	TestAssertID     = "test.assert"
	TestMustID       = "test.must"
	TestSetLocaleID  = "test.setLocale"
	TestSetContextID = "test.setContext"
	TestWaitID       = "test.wait"
	TestSnapshotID   = "test.snapshot"
	TestTickID       = "test.tick"
	TestSubtestID    = "test.test"
)

// IsTestCall reports whether c calls the sngl:test method marked id.
func IsTestCall(c *Call, id string) bool {
	return c != nil && c.Func.Raw != nil && c.Func.Raw.Intrinsic == id
}

// IsTestType reports whether t is sngl:test's Test, the value a test's
// first parameter is and a helper it calls takes.
func IsTestType(t *Type) bool {
	if t == nil || t.Kind != TypeStruct {
		return false
	}
	sd, ok := t.Decl.Raw.(*StructDef)
	return ok && sd.Name == "Test" && sd.PkgPath() == "sngl:test"
}

// IsLifetime reports whether t is sngl:async's Lifetime, which a request is
// handed.
func IsLifetime(pkg *Package, t *Type) bool {
	if t == nil || t.Kind != TypeStruct {
		return false
	}
	sd, ok := t.Decl.In(pkg).(*StructDef)
	return ok && sd.Name == "Lifetime" && sd.PkgPath() == "sngl:async"
}

// TakesTest reports whether fn, not itself a test, takes a test's Test: a
// helper a test hands it to, which asserts and waits through it as the test
// does, and is written with the tests.
func TakesTest(fn *Func) bool {
	if fn == nil || fn.IsTest {
		return false
	}
	for _, p := range fn.Params {
		if IsTestType(p.Type) {
			return true
		}
	}
	return false
}

// IsTestMethodCall reports whether c calls any sngl:test method.
func IsTestMethodCall(c *Call) bool {
	if c == nil || c.Func.Raw == nil {
		return false
	}
	switch c.Func.Raw.Intrinsic {
	case TestAssertID, TestMustID, TestSetLocaleID, TestSetContextID, TestWaitID, TestSnapshotID, TestTickID, TestSubtestID:
		return true
	}
	return false
}

// StmtPos returns the source position of an IR statement when one is available.
// Each statement's AST field points back at the originating AST node whose Pos
// is the position. Returns the zero Pos for statements with no AST origin
// (e.g. lower-pass-synthesized statements).
// NodePos is where the program wrote n: its Site where an override was
// substituted for it, and its own position otherwise.
func NodePos(n *NodeInst) ast.Pos {
	if n != nil && n.Site != nil {
		if p := n.Site.StmtPos(); p != nil {
			return *p
		}
	}
	return StmtPos(n)
}

func StmtPos(s Stmt) ast.Pos {
	switch n := s.(type) {
	case *Assign:
		if n.AST != nil {
			return n.AST.Pos
		}
	case *Toggle:
		if n.AST != nil {
			return n.AST.Pos
		}
	case *CallStmt:
		if n.Call != nil && n.Call.AST != nil {
			return n.Call.AST.Pos
		}
	case *LocalVar:
		if n.AST != nil {
			return n.AST.Pos
		}
		// A body's var hoisted to a local keeps its declaration on the Var.
		if n.Sym != nil && n.Sym.AST != nil {
			if p := n.Sym.AST.StmtPos(); p != nil {
				return *p
			}
		}
	case *Return:
		if n.AST != nil {
			return n.AST.Pos
		}
	case *NodeInst:
		// The one statement whose AST field is the interface rather than a
		// concrete node, which is why it was missing: a diagnostic about a
		// node -- an effect in the wrong scope, a prop a backend cannot emit
		// -- had nowhere to say where the node was written.
		if n != nil && n.AST != nil {
			if p := n.AST.StmtPos(); p != nil {
				return *p
			}
		}
	case *If:
		if n.AST != nil {
			return n.AST.Pos
		}
	case *For:
		if n.AST != nil {
			return n.AST.Pos
		}
	case *Match:
		if n.AST != nil {
			return n.AST.Pos
		}
	}
	return ast.Pos{}
}

// Keyable reports whether a value of t can key a lifetime: an effect's `on`,
// and the inputs an owned derived value is recomputed on. The checker and the
// ownership pass both ask this, so widening what a derived value may read is
// a change here and nowhere else.
func Keyable(t *Type) bool { return RebuildIncomparable(t) == "" }

// IsOwnedDerived reports whether fn is an owned derived value: a function of
// a component taking nothing but its receiver and answering an owned type,
// which lowering makes a var of the component made once per value of what it
// reads (lower.OwnedState). A const render may read one as it reads a prop.
func IsOwnedDerived(fn *Func) bool {
	if fn == nil || fn.IsTest || len(fn.Block) == 0 || !Owned(fn.Return) {
		return false
	}
	for _, p := range fn.Params {
		if !p.Receiver {
			return false
		}
	}
	return true
}

// ReleaseOf is the function that gives a value of t back, the one t's
// declaration names as v holds it, or nil when t is not owned.
func ReleaseOf(v View, t *Type) *Func {
	if t == nil || t.Kind != TypeStruct {
		return nil
	}
	if sd, ok := t.Decl.In(v).(*StructDef); ok {
		return sd.Release
	}
	return nil
}

// WroteBody reports whether fn's declaration was written with a body, `{}`
// included. A function whose block is empty may be either: one the program
// wrote `{}`, which is a function like any other wherever it is a value,
// since only its calls are inlined away; or a declaration with nothing behind
// it -- a native, a handler lowering attached where none was written --
// which no output defines. The block cannot tell them apart.
func WroteBody(fn *Func) bool {
	return fn != nil && fn.AST != nil && (fn.AST.Body != nil || fn.AST.Block.IsDefined())
}

// IsRelease reports whether fn is the release some owned type declares, or
// the one synthesized for a type owned by what it holds.
func IsRelease(fn *Func) bool {
	return fn != nil && (fn.Releases != nil || len(fn.Params) == 1 && ReleaseOf(nil, fn.Params[0].Type) == fn)
}

// RetainOf is the retain an owned struct, as v holds it, declares beside its
// release, nil for a type that declares none or is not a struct.
func RetainOf(v View, t *Type) *Func {
	if t == nil || t.Kind != TypeStruct {
		return nil
	}
	if sd, ok := t.Decl.In(v).(*StructDef); ok {
		return sd.Retain
	}
	return nil
}

// IsRetain reports whether fn is the retain some owned type declares.
func IsRetain(fn *Func) bool {
	return fn != nil && len(fn.Params) == 1 && RetainOf(nil, fn.Params[0].Type) == fn
}

// RebuildIncomparable is "" when two values of t can be asked "is this the
// same one" and get the same answer on every target, and otherwise the type
// that is not, with the field path that reaches it in parentheses.
//
// That is the question a keyed lifetime asks of its `on`, and a built instance
// of a #[construct] prop. It is not isComparable, which asks what may be a map
// key and admits any named struct: a name is no promise that two values compare
// alike everywhere, and the defect this answers was a struct key that held one
// lifetime on the Go build and tore down and remounted on every settle of the
// JS one.
//
// Structural and recursive rather than a list of primitive kinds, because the
// comparison is emitted from this same walk: a struct compares field by field,
// so a struct whose fields all compare alike does too, and one with no fields
// is always equal to another -- which is exactly what a bracket with no `on`
// wants of `effect[T = struct {}]`.
//
// A phrase rather than a bool because a struct's answer is about something the
// type's name does not show. "struct changed is not comparable" sends a reader
// to the wrong declaration; "list[string] (field tags of struct changed)" names
// the line to change.
func RebuildIncomparable(t *Type) string {
	bad, path := rebuildIncomparable(t, nil)
	switch {
	case bad == "":
		return ""
	case len(path) == 0:
		return bad
	}
	return bad + " (" + strings.Join(path, ", ") + ")"
}

// rebuildIncomparable answers the offending type and the field path down to it,
// outermost last. seen is the structs already on the walk, so a type that
// contains itself answers rather than recursing: a cycle has no finite
// field-wise comparison to emit.
func rebuildIncomparable(t *Type, seen []*StructDef) (string, []string) {
	if t == nil {
		return "an unknown type", nil
	}
	switch t.Kind {
	case TypeEnum:
		// A value compares as the member it holds and that member's payload.
		ed := PayloadEnum(nil, t)
		if ed == nil {
			return "", nil
		}
		for _, m := range ed.Members {
			if m.Payload == nil {
				continue
			}
			if bad, path := rebuildIncomparable(MemberPayload(t, m.Name), seen); bad != "" {
				return bad, append(path, fmt.Sprintf("payload of member %s of enum %s", m.Name, ed.Name))
			}
		}
		return "", nil
	case TypeBool, TypeInt, TypeFloat, TypeString, TypeUnit:
		return "", nil
	case TypeOption:
		// Absent against absent, and otherwise the element: emitted as a null
		// test of each side and the element's own comparison, since an
		// option is a pointer on Go and its == is the pointer's.
		if len(t.Elems) != 1 {
			return t.String(), nil
		}
		if bad, path := rebuildIncomparable(t.Elems[0], seen); bad != "" {
			return bad, append(path, "element of "+t.String())
		}
		return "", nil
	case TypeTypeParam:
		// Judged where the parameter is bound to a concrete type. Answering
		// here would make a generic declaration undeclarable.
		//
		// That claim is owed a place where the answer is actually given, and
		// for a while there was none for an effect's `on`: the guard ran on
		// the effect node, where the type is still the parameter, and the
		// declaration's own call site was never asked. The checker's
		// checkRebuildKeys is that place for both rules -- it walks the
		// package's instances with the bindings in hand, so the site that
		// pinned the parameter is the site that answers, however many generics
		// the value passed through on the way down.
		return "", nil
	case TypeStruct:
		sd, _ := t.Decl.Raw.(*StructDef)
		if sd == nil {
			// An unresolved struct type: no fields to walk.
			return t.String(), nil
		}
		// A #[builtin] struct that declares no fields is opaque: a target holds
		// its own date for a `date`, so walking the zero fields would answer
		// "always equal" for two different days. `color` is not one of these --
		// it declares four numbers and every target holds it as four numbers,
		// so the field walk is the right answer for it.
		if sd.Builtin != BuiltinNone && len(sd.Fields) == 0 {
			return t.String(), nil
		}
		if slices.Contains(seen, sd) {
			return "struct " + sd.Name, []string{"which contains itself"}
		}
		seen = append(seen, sd)
		fields, _ := FieldsOf(t)
		for _, f := range fields {
			if f == nil {
				continue
			}
			if bad, path := rebuildIncomparable(f.Type, seen); bad != "" {
				return bad, append(path, fmt.Sprintf("field %s of struct %s", f.Name, sd.Name))
			}
		}
		return "", nil
	}
	return t.String(), nil
}

// ComponentSelfRefs reports whether comp's body instantiates comp -- direct
// self-recursion. Mutual recursion is not this question: a caller detects that
// with an in-flight set, since the cycle is not visible from one declaration.
//
// A recursive component cannot be substituted into its caller to a finite
// body, so every pass that substitutes one asks this. It is a full walk rather
// than a switch over the statements a body usually holds: a self-call under a
// boundary, a context override or a handler is still a self-call, and each
// hand-rolled copy of this walk was missing a different one of them.
func ComponentSelfRefs(comp *Component) bool {
	if comp == nil {
		return false
	}
	found := false
	Walk(comp.Stmts, func(n Node) error {
		if inst, ok := n.(*NodeInst); ok && inst.Component.Raw == comp {
			found = true
		}
		return nil
	})
	return found
}

// IsHostValue reports whether v *is* a host identifier: a `#[<lang>.native]`
// mark naming `math.Pi`, `StrokeCap.Round`, `Math.PI`, `os.Args`.
//
// Const and var both, and the difference between them is the host's: a const
// names something the program only reads, a var names a host global it may
// also assign to. Neither is emitted and every reference resolves to the host
// name, which is the rule a native func already follows. Unmarked, the way
// Foreign says "this is the host's own and not a name to spell beside it".
func IsHostValue(v *Var) bool {
	return v != nil && v.Foreign.Name != "" && !v.Foreign.Marked
}

// NumericListConversion reports whether a conversion re-types a list's
// numeric elements, as widening a list[int] into a list[float] does, and
// returns the two list types. A host holding each element in its own
// representation converts element by element rather than casting the list.
func NumericListConversion(n *Conversion) (src, dst *Type, ok bool) {
	if n == nil || n.Type == nil || n.Operand == nil {
		return nil, nil, false
	}
	src = n.Operand.ExprType()
	if !isNumericList(src) || !isNumericList(n.Type) || src.Elems[0].Equal(n.Type.Elems[0]) {
		return nil, nil, false
	}
	return src, n.Type, true
}

func isNumericList(t *Type) bool {
	if t == nil || t.Kind != TypeList || len(t.Elems) != 1 || t.Elems[0] == nil {
		return false
	}
	k := t.Elems[0].Kind
	return k == TypeInt || k == TypeFloat
}

// IsNull reports whether e is null itself: a literal, or an expression of its
// type, which has no other value.
func IsNull(e Expr) bool {
	if e == nil {
		return false
	}
	t := e.ExprType()
	return t != nil && t.Kind == TypeNull
}
