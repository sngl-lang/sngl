package lower

import (
	"fmt"
	"strconv"

	"duckfam.us/sngl/ir"
)

var passUnit = pass{
	name:    "NoUnit",
	enabled: func(c Features) bool { return !c.Unit },
	apply:   lowerUnit,
}

// lowerUnit rewrites every unit-typed Literal to an int literal scaled by
// its suffix Factor. Identifiers and computed expressions retain their
// original Type *Type values; downstream consumers should treat the
// rewritten Literal's TypInt as authoritative.
func lowerUnit(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	rewrite := func(e ir.Expr) ir.Expr { return rewriteUnitExpr(pkg, e) }
	walkPackage(pkg, walkFuncs{
		expr:  rewrite,
		stmts: func(stmts []ir.Stmt) []ir.Stmt { return rewriteStmtExprs(stmts, rewrite) },
	})
	return nil
}

func rewriteUnitExpr(pkg *ir.Package, e ir.Expr) ir.Expr {
	if e == nil {
		return nil
	}
	switch x := e.(type) {
	case *ir.Literal:
		if x.Type != nil && x.Type.Kind == ir.TypeUnit {
			if scaled, ok := scaleUnitLiteral(pkg, x); ok {
				return scaled
			}
		}
	case *ir.Binary:
		x.Left = rewriteUnitExpr(pkg, x.Left)
		x.Right = rewriteUnitExpr(pkg, x.Right)
	case *ir.Unary:
		x.Operand = rewriteUnitExpr(pkg, x.Operand)
	case *ir.Ternary:
		x.Cond = rewriteUnitExpr(pkg, x.Cond)
		x.Then = rewriteUnitExpr(pkg, x.Then)
		x.Else = rewriteUnitExpr(pkg, x.Else)
	case *ir.MatchExpr:
		if x.Subject != nil {
			x.Subject = rewriteUnitExpr(pkg, x.Subject)
		}
		for _, arm := range x.Arms {
			for j := range arm.Patterns {
				arm.Patterns[j] = rewriteUnitExpr(pkg, arm.Patterns[j])
			}
			arm.Value = rewriteUnitExpr(pkg, arm.Value)
		}
	case *ir.Call:
		if x.Receiver != nil {
			x.Receiver = rewriteUnitExpr(pkg, x.Receiver)
		}
		for i := range x.Args {
			x.Args[i].Value = rewriteUnitExpr(pkg, x.Args[i].Value)
		}
	case *ir.Conversion:
		x.Operand = rewriteUnitExpr(pkg, x.Operand)
	case *ir.CConvert:
		x.Operand = rewriteUnitExpr(pkg, x.Operand)
	case *ir.Select:
		x.Operand = rewriteUnitExpr(pkg, x.Operand)
	case *ir.Index:
		x.Operand = rewriteUnitExpr(pkg, x.Operand)
		x.Idx = rewriteUnitExpr(pkg, x.Idx)
	case *ir.ListLit:
		for i := range x.Elems {
			x.Elems[i] = rewriteUnitExpr(pkg, x.Elems[i])
		}
	case *ir.StructLit:
		for i := range x.Fields {
			if x.Fields[i].Value != nil {
				x.Fields[i].Value = rewriteUnitExpr(pkg, x.Fields[i].Value)
			}
		}
	case *ir.Spread:
		x.Operand = rewriteUnitExpr(pkg, x.Operand)
	case *ir.MapLitIR:
		for i := range x.Entries {
			x.Entries[i].Key = rewriteUnitExpr(pkg, x.Entries[i].Key)
			x.Entries[i].Value = rewriteUnitExpr(pkg, x.Entries[i].Value)
		}
	case *ir.Lambda:
		if x.Func != nil {
			x.Func.Block = rewriteStmtExprs(x.Func.Block, func(e ir.Expr) ir.Expr { return rewriteUnitExpr(pkg, e) })
		}
	case *ir.Ident, *ir.ContextRead, *ir.SlotEmpty:
		// Terminal — no unit-typed sub-expressions to rewrite.
	default:
		panic(fmt.Sprintf("rewriteUnitExpr: unhandled %T", x))
	}
	return e
}

// scaleUnitLiteral multiplies lit's number by its suffix's Factor, returning
// a new int (or float) Literal with TypInt / TypFloat. Returns (nil, false)
// when the unit decl can't be resolved or the value can't be parsed.
//
// A multi-base unit is refused: erasing `measurement` to a bare number would
// make `1px` and `1em` the same value, and this pass has no record to put
// the other bases in. NoUnit is for a target with no unit vocabulary at all
// (the interpreter test runner), where a single-base unit is exactly its
// magnitude and a multi-base one has no meaning to preserve. Every real
// backend keeps ir.TypeUnit and maps it -- a number for one base, a per-base
// record for several -- because a platform still has to spell it (CSS wants
// `7px`), and a number that has forgotten its base cannot be spelled.
func scaleUnitLiteral(pkg *ir.Package, lit *ir.Literal) (*ir.Literal, bool) {
	if lit.Type == nil || lit.Type.Decl.In(pkg) == nil {
		return nil, false
	}
	decl, ok := lit.Type.Decl.In(pkg).(*ir.UnitDef)
	if !ok || !decl.IsSingleBase() {
		return nil, false
	}
	factor := 1.0
	if lit.Suffix != "" {
		suf := decl.SuffixByName(lit.Suffix)
		if suf == nil {
			return nil, false
		}
		if suf.Integer {
			mag, _, ok := ir.UnitMagnitude(lit)
			return &ir.Literal{Type: ir.TypInt, Value: ir.FormatUnitMagnitude(mag)}, ok
		}
		factor = suf.Factor
	}

	raw := lit.Value

	if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
		scaled := float64(i) * factor
		if scaled == float64(int64(scaled)) {
			return &ir.Literal{
				Type:  ir.TypInt,
				Value: strconv.FormatInt(int64(scaled), 10),
			}, true
		}
		return &ir.Literal{
			Type:  ir.TypFloat,
			Value: strconv.FormatFloat(scaled, 'g', -1, 64),
		}, true
	}
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		scaled := f * factor
		return &ir.Literal{
			Type:  ir.TypFloat,
			Value: strconv.FormatFloat(scaled, 'g', -1, 64),
		}, true
	}
	return nil, false
}
