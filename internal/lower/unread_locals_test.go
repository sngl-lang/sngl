package lower

import (
	"testing"

	"duckfam.us/sngl/ir"
)

// A record's constructor binds the symbol its setters take as a parameter, so
// a local nothing reads in its own block goes though another function names
// its symbol: Go refuses to declare one.
func TestUnreadLocalNamedInAnotherFunc(t *testing.T) {
	self := &ir.Var{Name: "__self", Type: ir.TypInt}
	read := &ir.Var{Name: "read", Type: ir.TypInt}
	zero := func() ir.Expr { return &ir.Literal{Type: ir.TypInt, Value: "0"} }
	name := func(v *ir.Var) ir.Expr { return &ir.Ident{Type: v.Type, Name: v.Name, Sym: ir.SymRef(v)} }
	ctor := &ir.Func{Name: "new", Return: ir.TypInt, Block: []ir.Stmt{
		&ir.LocalVar{Sym: self, Init: zero()},
		&ir.LocalVar{Sym: read, Init: zero()},
		&ir.Return{Value: name(read)},
	}}
	setter := &ir.Func{Name: "set", Return: ir.TypInt, Block: []ir.Stmt{&ir.Return{Value: name(self)}}}
	pkg := &ir.Package{Funcs: []*ir.Func{ctor, setter}}
	if err := lowerUnreadLocals(pkg, Features{}, Options{}); err != nil {
		t.Fatal(err)
	}
	if len(ctor.Block) != 2 {
		t.Fatalf("the constructor holds %d statements, want the local it reads and its return", len(ctor.Block))
	}
	if lv, ok := ctor.Block[0].(*ir.LocalVar); !ok || lv.Sym != read {
		t.Errorf("the constructor kept %T, want the local it reads", ctor.Block[0])
	}
}
