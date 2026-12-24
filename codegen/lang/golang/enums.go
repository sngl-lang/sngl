package golang

import (
	"fmt"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// A value of an enum whose members carry payloads (ir/enums.go) is a struct
// of a tag and a field per member carrying one: the tag is the position of
// the member held, so the struct's zero is the first member's with its
// payload's zero, and two values compare with ==. The tag is unexported,
// which no payload field -- an exported member name -- can collide with. An
// enum carrying nothing is its member's name, as it always was.
func init() {
	codegen.RegisterIntrinsic(langGo, ir.EnumIsIntrinsic, func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "(" + tr(args[0]) + ".tag == " + enumTag(pkg, args[0].ExprType(), enumMemberArg(args)) + ")", nil
	})
	codegen.RegisterIntrinsic(langGo, ir.EnumPayloadIntrinsic, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return tr(args[0]) + "." + ExportName(enumMemberArg(args)), nil
	})
}

// BareOption reports whether t is an option Go holds with no pointer: of an
// enum carrying nothing, which is its member's name, and "" is no member's.
func BareOption(pkg *ir.Package, t *ir.Type) bool {
	return t != nil && t.Kind == ir.TypeOption && len(t.Elems) == 1 &&
		t.Elems[0] != nil && t.Elems[0].Kind == ir.TypeEnum && ir.PayloadEnum(pkg, t.Elems[0]) == nil
}

func enumMemberArg(args []ir.Expr) string {
	if lit, ok := args[1].(*ir.Literal); ok {
		return lit.Value
	}
	return ""
}

// enumTag is the tag of t's member called name.
func enumTag(pkg *ir.Package, t *ir.Type, name string) string {
	ed := ir.PayloadEnum(pkg, t)
	return strconv.Itoa(ed.MemberIndex(name))
}

// EmitEnumTypeDecls declares a struct per enum carrying payloads. A generic
// one is declared once per instantiation, which passMonomorphize has made a
// declaration of its own by now.
func EmitEnumTypeDecls(pkg *ir.Package, enums []*ir.EnumDef) string {
	var b strings.Builder
	for _, ed := range enums {
		if !ed.Carries() || len(ed.TypeParams) > 0 {
			continue
		}
		fmt.Fprintf(&b, "type %s struct {\n\ttag int\n", TypeName(pkg, ed.Name))
		for _, m := range ed.Members {
			if m.Payload != nil {
				fmt.Fprintf(&b, "\t%s %s\n", ExportName(m.Name), IRTypeToGo(pkg, m.Payload))
			}
		}
		b.WriteString("}\n\n")
	}
	return b.String()
}

// enumLitGo is the value a literal or a member Ident of a payload enum builds.
func enumLitGo(pkg *ir.Package, t *ir.Type, member, payload string) string {
	tag := enumTag(pkg, t, member)
	if payload == "" {
		return IRTypeToGo(pkg, t) + "{tag: " + tag + "}"
	}
	return IRTypeToGo(pkg, t) + "{tag: " + tag + ", " + ExportName(member) + ": " + payload + "}"
}

// enumSelectGo is `v.member` off a value of a payload enum, the option Go
// spells as a pointer: the payload's address where v holds member, nil where
// it holds another. The value is a copy the function took, so its address is
// no alias of the value read. A payload that is itself a bare enum is held as
// BareOption says.
func enumSelectGo(pkg *ir.Package, t *ir.Type, member, operand string) string {
	goT := IRTypeToGo(pkg, t)
	payload := IRTypeToGo(pkg, ir.MemberPayload(t, member))
	if BareOption(pkg, &ir.Type{Kind: ir.TypeOption, Elems: []*ir.Type{ir.MemberPayload(t, member)}}) {
		return "func(e " + goT + ") string { if e.tag == " + enumTag(pkg, t, member) + " { return e." + ExportName(member) + " }; return \"\" }(" + operand + ")"
	}
	return "func(e " + goT + ") *" + payload + " { if e.tag == " + enumTag(pkg, t, member) + " { return &e." + ExportName(member) + " }; return nil }(" + operand + ")"
}
