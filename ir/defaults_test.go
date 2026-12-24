package ir

import "testing"

func TestAnOptionsNullIsItsTreesOwn(t *testing.T) {
	opt := OptionOf(TypString)
	first := ZeroExpr(opt).(*Conversion)
	first.Operand.(*Literal).Type = nil
	if !IsNullLiteral(ZeroExpr(opt).(*Conversion).Operand) {
		t.Error("writing one zero's null wrote another's")
	}
}
