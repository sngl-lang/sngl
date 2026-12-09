package ir

import (
	"fmt"
	"strings"
)

// ExprKey is what two expressions computing the same value share. Nil for an
// expression whose equality this cannot decide, which keeps it out of every
// group rather than merging it with something else.
func ExprKey(e Expr) (string, bool) {
	switch x := e.(type) {
	case *Literal:
		if x.Type == nil {
			return "", false
		}
		return "lit(" + x.Type.String() + "," + x.Value + x.Suffix + ")", true
	case *Ident:
		if x.Sym.IsNil() {
			return "", false
		}
		// The symbol, not the name: two names may be one binding, and one
		// name in two scopes is two.
		return "id(" + fmt.Sprintf("%p", x.Sym.Raw) + ")", true
	case *Select:
		operand, ok := ExprKey(x.Operand)
		if !ok {
			return "", false
		}
		return "sel(" + operand + "." + x.Field + ")", true
	case *Binary:
		lhs, lok := ExprKey(x.Left)
		rhs, rok := ExprKey(x.Right)
		if !lok || !rok {
			return "", false
		}
		return "bin(" + x.Op.String() + "," + lhs + "," + rhs + ")", true
	case *Call:
		if x.Func.IsNil() {
			return "", false
		}
		var key strings.Builder
		key.WriteString("call(" + fmt.Sprintf("%p", x.Func.Raw))
		if x.Receiver != nil {
			recv, ok := ExprKey(x.Receiver)
			if !ok {
				return "", false
			}
			key.WriteString(",recv=" + recv)
		}
		for _, a := range x.Args {
			arg, ok := ExprKey(a.Value)
			if !ok {
				return "", false
			}
			key.WriteString("," + a.Name + "=" + arg)
		}
		return key.String() + ")", true
	case *Unary:
		operand, ok := ExprKey(x.Operand)
		if !ok {
			return "", false
		}
		return "un(" + x.Op.String() + "," + operand + ")", true
	case *CConvert:
		operand, ok := ExprKey(x.Operand)
		if !ok {
			return "", false
		}
		return "c(" + x.To.String() + "," + operand + ")", true
	}
	return "", false
}
