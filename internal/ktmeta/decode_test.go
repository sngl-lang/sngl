package ktmeta

import (
	"os"
	"reflect"
	"testing"
)

// The classes are testdata/keystore.kt compiled by kotlinc 2.1.0: an object
// implementing a gobind interface, a class with a constructor and a suspend
// function returning a nullable, and a file facade holding a top-level
// function.
func TestReadDeclarations(t *testing.T) {
	decls, err := Read(os.DirFS("testdata/classes"))
	if err != nil {
		t.Fatal(err)
	}
	str := Type{Class: "kotlin/String"}
	want := []Decl{
		{
			Kind:   File,
			FQName: "us/x/native/KeystoreKt",
			Funcs: []Func{{
				Name:   "topLevel",
				Params: []Param{{Name: "a", Type: Type{Class: "kotlin/Double"}}},
				Result: Type{Class: "kotlin/Boolean"},
			}},
		},
		{
			Kind:       Object,
			FQName:     "us/x/native/KeystoreStore",
			Supertypes: []Type{{Class: "go/auth/Store"}},
			Funcs: []Func{
				{
					Name: "count",
					Params: []Param{
						{Name: "xs", Type: Type{Class: "kotlin/collections/List", Args: []Type{str}}},
						{Name: "n", Type: Type{Class: "kotlin/Int"}, HasDefault: true},
					},
					Result: Type{Class: "kotlin/Long"},
				},
				{
					Name:   "install",
					Params: []Param{{Name: "context", Type: Type{Class: "android/content/Context"}}},
					Result: Type{Class: "kotlin/Unit"},
				},
				{Name: "load", Result: str},
				{Name: "save", Params: []Param{{Name: "c", Type: str}}, Result: Type{Class: "kotlin/Unit"}},
			},
		},
		{
			Kind:   Class,
			FQName: "us/x/native/Widget",
			Ctors:  []Func{{Params: []Param{{Name: "name", Type: str}}}},
			Funcs: []Func{{
				Name:    "fetch",
				Result:  Type{Class: "kotlin/String", Nullable: true},
				Suspend: true,
			}},
			Props: []Prop{{Name: "name", Type: str}},
		},
	}
	if !reflect.DeepEqual(decls, want) {
		t.Errorf("Read:\n got %+v\nwant %+v", decls, want)
	}
}

// A metadata version newer than the decoder knows is refused by name, not
// read as whatever its bytes happen to say.
func TestReadRefusesNewerMetadata(t *testing.T) {
	if _, _, err := decodeMetadata("us/x/Y", metadata{kind: 1, version: []int{99, 0, 0}}); err == nil {
		t.Fatal("want an error for metadata version 99")
	}
}
