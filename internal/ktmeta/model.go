// Package ktmeta reads the public declarations of compiled Kotlin out of the
// `@kotlin.Metadata` annotation kotlinc writes on every class file it emits.
//
// The annotation is the compiler's own description of the declaration as
// Kotlin sees it -- nullability, default arguments, `suspend`, `object` --
// which the JVM signature has lost. Reading it here, rather than through
// kotlin-reflect, keeps the `kotlin:` importer from needing a JVM: the native
// kotlinc compiles the file, and this reads what it wrote.
//
// Names are JVM internal class names (`kotlin/collections/List`,
// `us/x/Outer.Inner`), as the metadata spells them.
package ktmeta

// DeclKind is what kind of top-level Kotlin declaration a class file holds.
type DeclKind int

const (
	// Class is an ordinary class: constructed, with members.
	Class DeclKind = iota
	// Interface is an interface, which Kotlin or Go implements.
	Interface
	// Object is a singleton: its members are called on the one instance.
	Object
	// File is a file facade (`KeystoreKt`): the top-level functions and
	// properties of one source file.
	File
)

// Decl is one class file's public declaration.
type Decl struct {
	Kind   DeclKind
	FQName string
	// Supertypes are the declared ones, kotlin/Any left out.
	Supertypes []Type
	Ctors      []Func
	Funcs      []Func
	Props      []Prop
}

// Func is a public function or constructor (whose Name is empty).
type Func struct {
	Name    string
	Params  []Param
	Result  Type
	Suspend bool
}

// Param is a value parameter.
type Param struct {
	Name       string
	Type       Type
	HasDefault bool
}

// Prop is a public property.
type Prop struct {
	Name string
	Type Type
	Var  bool
}

// Type is a use of a class, with its arguments. A type parameter's use has
// an empty Class.
type Type struct {
	Class    string
	Nullable bool
	Args     []Type
}
