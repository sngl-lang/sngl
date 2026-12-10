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
	Kind   DeclKind `json:",omitempty"`
	FQName string   `json:",omitempty"`
	// Supertypes are the declared ones, kotlin/Any left out.
	Supertypes []Type `json:",omitempty"`
	Ctors      []Func `json:",omitempty"`
	Funcs      []Func `json:",omitempty"`
	Props      []Prop `json:",omitempty"`
}

// Func is a public function or constructor (whose Name is empty).
type Func struct {
	Name    string  `json:",omitempty"`
	Params  []Param `json:",omitempty"`
	Result  Type    `json:",omitzero"`
	Suspend bool    `json:",omitempty"`
}

// Param is a value parameter.
type Param struct {
	Name       string `json:",omitempty"`
	Type       Type   `json:",omitzero"`
	HasDefault bool   `json:",omitempty"`
}

// Prop is a public property.
type Prop struct {
	Name string `json:",omitempty"`
	Type Type   `json:",omitzero"`
	Var  bool   `json:",omitempty"`
}

// Type is a use of a class, with its arguments. A type parameter's use has
// an empty Class.
type Type struct {
	Class    string `json:",omitempty"`
	Nullable bool   `json:",omitempty"`
	Args     []Type `json:",omitempty"`
}
