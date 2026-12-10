package kotlin

import (
	"fmt"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// A value of an enum whose members carry payloads (ir/enums.go) is a sealed
// class: a data class per member carrying one, holding it as `value`, and an
// object per member carrying none. Two values compare with ==, which a data
// class answers member by member. An enum carrying nothing is an enum class,
// as it always was.
func init() {
	codegen.RegisterIntrinsic(langKt, ir.EnumIsIntrinsic, func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "(" + tr(args[0]) + " is " + enumVariant(pkg, args[0].ExprType(), enumMemberArg(args)) + ")", nil
	})
	codegen.RegisterIntrinsic(langKt, ir.EnumPayloadIntrinsic, func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		return "(" + tr(args[0]) + " as " + enumVariant(pkg, args[0].ExprType(), enumMemberArg(args)) + ").value", nil
	})
}

func enumMemberArg(args []ir.Expr) string {
	if lit, ok := args[1].(*ir.Literal); ok {
		return lit.Value
	}
	return ""
}

// enumVariant is the class of t's member called member.
func enumVariant(pkg *ir.Package, t *ir.Type, member string) string {
	return EnumName(t.Decl.In(pkg)) + "." + variantName(member)
}

// variantName is a member's class: its name, capitalized as a class's is.
// Not upper-cased like an enum class's entry, which would read as a constant.
func variantName(member string) string { return exportName(member) }

// PayloadEnumDecl declares ed, an enum carrying payloads, as a sealed class.
// Each variant prints as its SNGL member, as an enum class's entry does.
func PayloadEnumDecl(pkg *ir.Package, ed *ir.EnumDef) string {
	var b strings.Builder
	name := EnumName(ed)
	variants := map[string]bool{}
	for _, m := range ed.Members {
		variants[variantName(m.Name)] = true
	}
	payloads := make([]string, len(ed.Members))
	for i, m := range ed.Members {
		if m.Payload == nil {
			continue
		}
		payloads[i] = IRTypeToKt(pkg, m.Payload)
		// Inside the sealed class a variant's name is the variant, so a
		// payload naming a type the same, `loan Loan`, would hold itself.
		if namesAny(payloads[i], variants) {
			alias := name + "__" + variantName(m.Name)
			fmt.Fprintf(&b, "typealias %s = %s\n\n", alias, payloads[i])
			payloads[i] = alias
		}
	}
	fmt.Fprintf(&b, "sealed class %s {\n", name)
	for i, m := range ed.Members {
		v := variantName(m.Name)
		if m.Payload == nil {
			fmt.Fprintf(&b, "    data object %s : %s() { override fun toString(): String = %q }\n", v, name, m.Name)
			continue
		}
		fmt.Fprintf(&b, "    data class %s(val value: %s) : %s()\n", v, payloads[i], name)
	}
	b.WriteString("}\n")
	return b.String()
}

// namesAny reports whether the Kotlin type kt names any of names.
func namesAny(kt string, names map[string]bool) bool {
	for _, w := range strings.FieldsFunc(kt, func(r rune) bool {
		return !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	}) {
		if names[w] {
			return true
		}
	}
	return false
}

// enumLitKt is the value a literal or a member Ident of a payload enum builds.
func enumLitKt(pkg *ir.Package, t *ir.Type, member, payload string) string {
	if payload == "" {
		return enumVariant(pkg, t, member)
	}
	return enumVariant(pkg, t, member) + "(" + payload + ")"
}

// enumZeroKt is a payload enum's zero: its first member, with its payload's
// zero.
func enumZeroKt(pkg *ir.Package, t *ir.Type) string {
	ed := ir.PayloadEnum(pkg, t)
	first := ed.Members[0]
	if first.Payload == nil {
		return enumLitKt(pkg, t, first.Name, "")
	}
	return enumLitKt(pkg, t, first.Name, KtFieldZero(pkg, ir.MemberPayload(t, first.Name)))
}
