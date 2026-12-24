package ir

// BuiltinKind marks a declaration as one of the compiler's built-ins. The
// #[builtin] mark sets it during checking -- applyMarks runs from the
// registration functions of pass 1, not before them -- and the checker, this
// package and the optimizer read it. BuiltinNone ("") is an ordinary
// declaration.
//
// Type kinds (primitive, string-repr, generic, target-identity) mark a struct;
// node kinds mark a component. A declaration is at most one kind, so a single field carries them
// all, and the value doubles as the generic-constructor id.
//
// The kind classifies one declaration — it does not make two declarations the
// same type. Type identity is per-declaration (ir.Type.Equal compares Decl), so
// two structs sharing a mark would be two incompatible types, not aliases; the
// checker rejects a duplicated node mark outright.
type BuiltinKind string

const (
	BuiltinNone BuiltinKind = ""

	// Scalar primitives. Only the names with a stdlib struct decl are marked;
	// the mark distinguishes the built-in's own decl from a user declaration
	// that shadows the name. The concrete singleton is held by the compiler
	// (BuiltinScalar), keyed by these names.
	BuiltinInt    BuiltinKind = "int"
	BuiltinFloat  BuiltinKind = "float"
	BuiltinString BuiltinKind = "string"
	BuiltinBool   BuiltinKind = "bool"
	// Any is the constraint that says nothing about a type parameter. It is
	// read like a scalar -- its name is in the universe before sngl:builtin is
	// in scope, since sngl:family's `one[T any]` is checked first -- and is no
	// type a value may have.
	BuiltinAny BuiltinKind = "any"
	// The constraints that say something, each a struct sngl:builtin declares
	// and a type parameter's constraint names (TypeConstraint): AnyStruct a
	// struct, AnyFields a type with fields, FieldsOf[S] one with S's fields
	// and MethodsOf[S] one with a method fitting each function S declares;
	// Comparable a type `==` compares, and Ordered one `<` orders.
	BuiltinAnyStruct  BuiltinKind = "anyStruct"
	BuiltinAnyFields  BuiltinKind = "anyFields"
	BuiltinFieldsOf   BuiltinKind = "fieldsOf"
	BuiltinMethodsOf  BuiltinKind = "methodsOf"
	BuiltinComparable BuiltinKind = "comparable"
	BuiltinOrdered    BuiltinKind = "ordered"

	// The sized numerics, each a scalar of the width and signedness its name
	// says (TypInt8 … TypFloat64).
	BuiltinInt8    BuiltinKind = "int8"
	BuiltinInt16   BuiltinKind = "int16"
	BuiltinInt32   BuiltinKind = "int32"
	BuiltinInt64   BuiltinKind = "int64"
	BuiltinUint8   BuiltinKind = "uint8"
	BuiltinUint16  BuiltinKind = "uint16"
	BuiltinUint32  BuiltinKind = "uint32"
	BuiltinUint64  BuiltinKind = "uint64"
	BuiltinFloat32 BuiltinKind = "float32"
	BuiltinFloat64 BuiltinKind = "float64"

	// String-representable value types.
	BuiltinColor    BuiltinKind = "color"
	BuiltinDate     BuiltinKind = "date"
	BuiltinTime     BuiltinKind = "time"
	BuiltinDateTime BuiltinKind = "datetime"

	// Unit quantities. A unit kind marks a `unit` declaration, so the
	// compiler can hand out its type where no scope is in reach — a foreign
	// type importer mapping time.Duration, for one.
	BuiltinDuration BuiltinKind = "duration"

	// Generic constructors.
	BuiltinList BuiltinKind = "list"
	BuiltinMap  BuiltinKind = "map"
	BuiltinIter BuiltinKind = "iter"
	BuiltinRef  BuiltinKind = "ref"
	// BuiltinReadonly is the type of a loop variable bound by copy. Declared so
	// the documentation shows it; a program may not write it.
	BuiltinReadonly BuiltinKind = "readonly"
	BuiltinOption   BuiltinKind = "option"
	// TreeOne narrows a slot's content to exactly one member.
	BuiltinFamilyOne BuiltinKind = "familyOne"

	// The families the compiler itself has to name, each marked on the
	// component that declares it so no phase spells a package and a name.
	//
	// TreeFamily is `sngl:build`'s `family`, the family of families: every
	// family is a component that is a member of it, and it is the one member of
	// itself. The mark is where that regress stops.
	BuiltinFamilyOfFamilies BuiltinKind = "familyOfFamilies"
	// TreeRoot is the tree a package body accepts: the artifacts a program
	// builds and the generic `ui.app`. It is what makes those top-level
	// without a syntactic rule naming them.
	BuiltinFamilyRoot BuiltinKind = "familyRoot"
	// FamilySurface is `sngl:ui`'s `surface`: what a host shows, a window
	// and a program's own component of windows.
	BuiltinFamilySurface BuiltinKind = "familySurface"
	// FamilyProgram is `sngl:build`'s `program`: what an artifact holds, a
	// host showing surfaces.
	BuiltinFamilyProgram BuiltinKind = "familyProgram"
	// App is `sngl:ui`'s `app`, the generic root: the platform a build is for
	// overrides it as an artifact, a host and the main window.
	BuiltinApp BuiltinKind = "app"
	// TreeSpan is the inline rich-text family. A node hosting its members is a
	// flow, which passReactivity makes the render slot where a target cannot
	// render one among spans (slotFlows).
	BuiltinFamilySpan BuiltinKind = "familySpan"
	// TreeShape is the drawing tree. A node hosting its members is a canvas,
	// whose shapes passShapeDraw turns into the statements that paint them.
	BuiltinFamilyShape BuiltinKind = "familyShape"
	// FamilyImageSource is where an image's pixels come from: a shape hosting
	// one paints it (passShapeDraw).
	BuiltinFamilyImageSource BuiltinKind = "familyImageSource"
	// TreeLanguage and TreePlatform are `sngl:build`'s `language` and
	// `platform`: the families a build-target node is a member of, which is
	// what makes a component a target and says which tier it is.
	BuiltinFamilyLanguage BuiltinKind = "familyLanguage"
	BuiltinFamilyPlatform BuiltinKind = "familyPlatform"

	// Built-in visual nodes. Unlike the type marks above, these annotate a
	// component declaration: the checker dispatches a visual node to the
	// matching compiler construct (ir.ErrorBoundary, ir.ContextProvider) when
	// its target resolves to the marked component,
	// rather than matching a literal name.
	BuiltinContext       BuiltinKind = "context"
	BuiltinErrorBoundary BuiltinKind = "errorBoundary"
	// Effect brackets a lifetime: @mount when the node enters the tree,
	// @unmount when it leaves. `on` makes the bracket a keyed identity, so a
	// changed value ends one lifetime and begins the next. See sngl:builtin.
	BuiltinEffect BuiltinKind = "effect"
	// NavStack, NavPage and NavLink are sngl:ui/nav's stack, page and link,
	// which the compiler answers rather than a body: passNavigation lowers them
	// to plain UI on a target that does not declare `navigation`, and a target
	// that does renders them in its own codegen. A platform package may still
	// override one, which is how sngl:platform/none hands them to the
	// interpreter.
	BuiltinNavStack BuiltinKind = "navStack"
	BuiltinNavPage  BuiltinKind = "navPage"
	BuiltinNavLink  BuiltinKind = "navLink"

	// Application is what the package body's nodes are attached to: the
	// application a target runs, which hosts the windows a program opens. No
	// program writes one; a lowering pass names it where a node at the root
	// of the package body is attached, and a target answers it with its own.
	BuiltinApplication BuiltinKind = "application"

	// GenInputs is `sngl:x/gen/cache`'s `inputs`: what a generated file was
	// generated from. It is read rather than rendered, and a library package
	// may carry it -- a target serves generated
	// source of its own.
	BuiltinGenInputs BuiltinKind = "genInputs"

	// GenEmit and GenNode are `sngl:x/gen`'s `emit` and `node`: what a
	// family's override and a member's override say about the file a build
	// writes for the family. Neither is rendered; the emitter pass reads them
	// where they are written and nowhere else.
	BuiltinGenEmit BuiltinKind = "genEmit"
	BuiltinGenNode BuiltinKind = "genNode"
	// GenScheme is `sngl:x/gen`'s `scheme`: an import scheme a package
	// declares. Read where it is written and taken out of the package before
	// anything renders it.
	BuiltinGenScheme BuiltinKind = "genScheme"
	// GenRun and GenBuild are `sngl:x/gen`'s `run` and `build`: what `sngl
	// run` and `sngl build` do with a target's output, written in the body of
	// the target's build-tree node and read from there by the command.
	BuiltinGenRun   BuiltinKind = "genRun"
	BuiltinGenBuild BuiltinKind = "genBuild"
	// CLink is `sngl:language/c`'s `link`: a header and the flags a C preamble
	// includes for the package's `#[c.native]` declarations. Read into
	// Package.CLinks rather than rendered.
	BuiltinCLink BuiltinKind = "cLink"
	// CString, CInt, CDouble and CBool are `sngl:language/c`'s conversions of a
	// SNGL value into the C type a C function's parameter takes. They mark
	// functions: lower.CMarshal wraps each argument of a C call in the one
	// its parameter's type names.
	BuiltinCString BuiltinKind = "cString"
	BuiltinCInt    BuiltinKind = "cInt"
	BuiltinCDouble BuiltinKind = "cDouble"
	BuiltinCBool   BuiltinKind = "cBool"
	// CHeld is `sngl:language/c`'s `held`: an alias of its one type parameter, a
	// SNGL value a C function holds as a `void *` and hands back. It marks
	// the alias, which a C function's parameter or result written with it
	// records (Param.CAlias, Func.ReturnCAlias).
	BuiltinCHeld BuiltinKind = "cHeld"
	// Text is sngl:builtin's `_text`, a value's text as the target writes it,
	// which the checker makes an ir.Conversion: the primitive each builtin
	// type's format is written over, since `string(x)` is `x.format()`.
	BuiltinText BuiltinKind = "text"
	// FormatArgs is sngl:builtin's `_formatArgs[T]`: the arguments T's format
	// takes after its receiver, one field per parameter. A parameter of it
	// takes a call's named arguments its function does not declare, and the
	// type is a struct of T's format's parameters wherever T is bound
	// (FormatArgsFields).
	BuiltinFormatArgs BuiltinKind = "formatArgs"
	// FormatWith and AppendFormatWith are `_format` and `_appendFormat`: the
	// call of a T's format, or appendFormat, with a `_formatArgs[T]`'s fields
	// for its arguments, which is that call once T is bound (FormatCall).
	BuiltinFormatWith       BuiltinKind = "formatWith"
	BuiltinAppendFormatWith BuiltinKind = "appendFormatWith"
	// Identity is `_identity`: what tells one copy of a view loop from
	// another, of an element whose type is a type parameter where the loop is
	// written, which is the element's identity once T is bound (IdentityCall).
	BuiltinIdentity BuiltinKind = "identity"
	// Heard is sngl:internal/events' `heard`: whether a call site answers an
	// event, written in where the body asking is spliced (HeardEvent).
	BuiltinHeard BuiltinKind = "heard"

	// HTTPAnswer is sngl:http's `answer`, the context that answers a request
	// in place of the network, and HTTPClosed its `closed`, what a test sets
	// it to before its body runs, so no test reaches the network unless it
	// says so (lower.passTestAnswer).
	BuiltinHTTPAnswer BuiltinKind = "httpAnswer"
	BuiltinHTTPClosed BuiltinKind = "httpClosed"
	// DialogAnswer and DialogCancel are the same pair in sngl:dialog.
	BuiltinDialogAnswer BuiltinKind = "dialogAnswer"
	BuiltinDialogCancel BuiltinKind = "dialogCancel"

	// Predeclared constants. These annotate a const declaration whose written
	// value is a placeholder: the real one is not known until a build picks a
	// target, so the compiler supplies it. The target kind is typed by
	// sngl:build's `platform` family, whose values a platform's own node is
	// (`html.platform`).
	BuiltinNull           BuiltinKind = "null"
	BuiltinTargetPlatform BuiltinKind = "targetPlatform"
)

// IsPrimitive reports whether the kind is a scalar primitive: int, float and
// string, and the sized numerics.
func (b BuiltinKind) IsPrimitive() bool {
	switch b {
	case BuiltinInt, BuiltinFloat, BuiltinString, BuiltinBool,
		BuiltinInt8, BuiltinInt16, BuiltinInt32, BuiltinInt64,
		BuiltinUint8, BuiltinUint16, BuiltinUint32, BuiltinUint64,
		BuiltinFloat32, BuiltinFloat64:
		return true
	}
	return false
}

// IsStringRepr reports whether the kind is a string-representable value type
// (color/date/time/datetime).
func (b BuiltinKind) IsStringRepr() bool {
	switch b {
	case BuiltinColor, BuiltinDate, BuiltinTime, BuiltinDateTime:
		return true
	}
	return false
}

// IsUnit reports whether the kind marks a unit declaration.
func (b BuiltinKind) IsUnit() bool {
	return b == BuiltinDuration
}

// IsSlotBound reports whether the kind marks a wrapper read where a slot's type
// is resolved rather than constructed as a type. Nothing builds an ir.Type from
// one, which is why it is not IsGeneric.
func (b BuiltinKind) IsSlotBound() bool {
	return b == BuiltinFamilyOne
}

// IsFamilyRole reports whether the kind marks a family the compiler itself has
// to name. Seven do -- the family of families, the package body's, the rich-text
// family, the drawing family, the image source family and the two build-target tiers -- because a phase
// asks after each by role rather than by declaration. Every other family is compared by declaration
// and never spelled.
func (b BuiltinKind) IsFamilyRole() bool {
	switch b {
	case BuiltinFamilyOfFamilies, BuiltinFamilyRoot, BuiltinFamilySurface, BuiltinFamilyProgram, BuiltinFamilySpan, BuiltinFamilyShape, BuiltinFamilyImageSource,
		BuiltinFamilyLanguage, BuiltinFamilyPlatform:
		return true
	}
	return false
}

// IsConstraint reports whether the kind marks a constraint that says
// something about a type parameter, which only a constraint may name.
func (b BuiltinKind) IsConstraint() bool {
	switch b {
	case BuiltinAnyStruct, BuiltinAnyFields, BuiltinFieldsOf, BuiltinMethodsOf, BuiltinComparable, BuiltinOrdered:
		return true
	}
	return false
}

// IsGeneric reports whether the kind is a generic type constructor
// (list/map/iter/chan/ref/option).
func (b BuiltinKind) IsGeneric() bool {
	switch b {
	case BuiltinList, BuiltinMap, BuiltinIter, BuiltinRef, BuiltinReadonly, BuiltinOption:
		return true
	}
	return false
}

// IsNode reports whether the kind marks a built-in visual node. Node kinds are
// stamped on component declarations, not structs.
func (b BuiltinKind) IsNode() bool {
	switch b {
	case BuiltinErrorBoundary, BuiltinContext, BuiltinEffect,
		BuiltinNavStack, BuiltinNavPage, BuiltinNavLink:
		return true
	}
	return false
}

// IsDirective reports whether the kind marks a directive: a component a file's
// root instantiates to say something to the compiler, which is read rather
// than rendered.
func (b BuiltinKind) IsDirective() bool {
	return b == BuiltinGenInputs || b == BuiltinGenScheme || b == BuiltinCLink
}

// IsEmitter reports whether the kind marks one of the declarations an emitter
// is written from.
func (b BuiltinKind) IsEmitter() bool {
	return b == BuiltinGenEmit || b == BuiltinGenNode
}

// IsCommand reports whether the kind marks a command a target's node holds.
func (b BuiltinKind) IsCommand() bool {
	return b == BuiltinGenRun || b == BuiltinGenBuild
}

// IsCMarshal reports whether the kind marks a conversion a C call's argument
// is made through. These are the kinds a function carries.
func (b BuiltinKind) IsCMarshal() bool {
	switch b {
	case BuiltinCString, BuiltinCInt, BuiltinCDouble, BuiltinCBool:
		return true
	}
	return false
}

// IsConst reports whether the kind marks a predeclared constant. Const kinds
// are stamped on const declarations, and the compiler replaces the declared
// type and value.
func (b BuiltinKind) IsConst() bool {
	switch b {
	case BuiltinNull, BuiltinTargetPlatform:
		return true
	}
	return false
}

// AllBuiltinKinds returns every valid kind, in declaration order.
func AllBuiltinKinds() []BuiltinKind {
	return []BuiltinKind{
		BuiltinInt, BuiltinFloat, BuiltinString, BuiltinBool, BuiltinAny,
		BuiltinAnyStruct, BuiltinAnyFields, BuiltinFieldsOf, BuiltinMethodsOf, BuiltinComparable, BuiltinOrdered,
		BuiltinInt8, BuiltinInt16, BuiltinInt32, BuiltinInt64,
		BuiltinUint8, BuiltinUint16, BuiltinUint32, BuiltinUint64,
		BuiltinFloat32, BuiltinFloat64,
		BuiltinColor, BuiltinDate, BuiltinTime, BuiltinDateTime,
		BuiltinDuration,
		BuiltinList, BuiltinMap, BuiltinIter, BuiltinRef, BuiltinReadonly, BuiltinOption,
		BuiltinFamilyOne, BuiltinFamilyOfFamilies, BuiltinFamilyRoot, BuiltinFamilySurface, BuiltinFamilyProgram, BuiltinFamilySpan, BuiltinFamilyShape, BuiltinFamilyImageSource,
		BuiltinFamilyLanguage, BuiltinFamilyPlatform,
		BuiltinErrorBoundary, BuiltinContext, BuiltinEffect,
		BuiltinNavStack, BuiltinNavPage, BuiltinNavLink, BuiltinApplication, BuiltinApp,
		BuiltinGenInputs, BuiltinGenScheme, BuiltinCLink, BuiltinGenEmit, BuiltinGenNode, BuiltinGenRun, BuiltinGenBuild,
		BuiltinCString, BuiltinCInt, BuiltinCDouble, BuiltinCBool, BuiltinCHeld, BuiltinText,
		BuiltinFormatArgs, BuiltinFormatWith, BuiltinAppendFormatWith, BuiltinIdentity, BuiltinHeard,
		BuiltinHTTPAnswer, BuiltinHTTPClosed, BuiltinDialogAnswer, BuiltinDialogCancel,
		BuiltinNull, BuiltinTargetPlatform,
	}
}

// Valid reports whether the kind names a built-in (i.e. is not BuiltinNone and
// not an unrecognized string).
func (b BuiltinKind) Valid() bool {
	return b == BuiltinAny || b.IsConstraint() || b == BuiltinApplication || b == BuiltinApp || b.IsPrimitive() || b.IsStringRepr() || b.IsUnit() || b.IsGeneric() ||
		b.IsSlotBound() || b.IsFamilyRole() || b.IsNode() || b.IsDirective() || b.IsEmitter() || b.IsCommand() || b.IsCMarshal() || b.IsConst() || b == BuiltinText || b == BuiltinCHeld ||
		b == BuiltinFormatArgs || b == BuiltinFormatWith || b == BuiltinAppendFormatWith || b == BuiltinIdentity || b == BuiltinHeard || b == BuiltinHTTPAnswer || b == BuiltinHTTPClosed || b == BuiltinDialogAnswer || b == BuiltinDialogCancel
}

// TestAnswer pairs a context that answers a call in place of the network or
// the user with the function every test starts it as.
type TestAnswer struct {
	Context, Start BuiltinKind
}

var TestAnswers = []TestAnswer{
	{BuiltinHTTPAnswer, BuiltinHTTPClosed},
	{BuiltinDialogAnswer, BuiltinDialogCancel},
}
