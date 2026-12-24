package ir

import (
	"fmt"
	"strings"
)

// ExprKey is what two expressions computing the same value share. False for an
// expression whose equality this cannot decide, which keeps it out of every
// group rather than merging it with something else.
func ExprKey(e Expr) (string, bool) {
	// The symbol, not the name: two names may be one binding, and one name in
	// two scopes is two.
	return ExprKeyBy(e, func(id *Ident) (string, bool) { return fmt.Sprintf("%p", id.Sym.Raw), !id.Sym.IsNil() })
}

// ExprKeyBy is ExprKey spelling what each name is bound to as spell does,
// which answers false for one no key may hold.
func ExprKeyBy(e Expr, spell func(*Ident) (string, bool)) (string, bool) {
	k := exprKeyer{spell: spell}
	k.expr(e)
	return k.b.String(), !k.undecided
}

type exprKeyer struct {
	b         strings.Builder
	spell     func(*Ident) (string, bool)
	undecided bool
}

func (k *exprKeyer) expr(e Expr) {
	if k.undecided {
		return
	}
	switch x := e.(type) {
	case *Literal:
		if x.Type == nil {
			k.undecided = true
			return
		}
		fmt.Fprintf(&k.b, "lit(%s,%q%s)", x.Type, x.Value, x.Suffix)
	case *Ident:
		name, ok := k.spell(x)
		if !ok {
			k.undecided = true
			return
		}
		fmt.Fprintf(&k.b, "id(%s.%s)", name, x.Member)
	case *Select:
		k.group("sel "+x.Field, x.Operand)
	case *Binary:
		k.group("bin "+x.Op.String(), x.Left, x.Right)
	case *Unary:
		k.group("un "+x.Op.String(), x.Operand)
	case *Ternary:
		k.group("if", x.Cond, x.Then, x.Else)
	case *Index:
		k.group("index", x.Operand, x.Idx)
	case *Conversion:
		k.group("to "+x.Type.String(), x.Operand)
	case *CConvert:
		k.group("c "+x.To.String(), x.Operand)
	case *ListLit:
		k.group("list "+x.Type.String(), x.Elems...)
	case *Call:
		if x.Func.IsNil() {
			k.undecided = true
			return
		}
		fmt.Fprintf(&k.b, "call(%p", x.Func.Raw)
		if x.Receiver != nil {
			k.group("recv", x.Receiver)
		}
		for _, a := range x.Args {
			k.group(a.Name, a.Value)
		}
		k.b.WriteByte(')')
	case *StructLit:
		fmt.Fprintf(&k.b, "struct %s(", x.Type)
		for _, f := range x.Fields {
			if f.Spread {
				k.b.WriteString("...")
			}
			k.group(f.Name, f.Value)
		}
		k.b.WriteByte(')')
	default:
		k.undecided = true
	}
}

func (k *exprKeyer) group(head string, parts ...Expr) {
	k.b.WriteString(head + "(")
	for _, p := range parts {
		k.expr(p)
		k.b.WriteByte(',')
	}
	k.b.WriteByte(')')
}
