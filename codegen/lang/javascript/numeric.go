package javascript

import (
	"fmt"

	"duckfam.us/sngl/ir"
)

// JS has a single number type (IEEE float64), so sized SNGL numerics need
// explicit width enforcement in the emitted code:
//   - float32           → Math.fround
//   - int/uint 8/16/32  → bit-masking (JS bit ops are 32-bit)
//   - int64/uint64      → BigInt (Number can't represent the range exactly),
//     wrapped with BigInt.asIntN / asUintN
// Plain int/float (Bits==0) keep native number semantics and are untouched, so
// existing generated code is unchanged.

// jsIsBigInt reports whether a numeric IR type is represented as a JS BigInt.
func jsIsBigInt(t *ir.Type) bool {
	return t != nil && t.Kind == ir.TypeInt && t.Bits == 64
}

// NumericLiteral renders an integer or float literal in its sized-width JS
// representation: a BigInt literal (123n) for 64-bit integers, Math.fround for
// float32, and the plain number text otherwise. ok is false for non-numeric
// (or nil) literals, which each literal emitter renders its own way. This is
// the single source of truth for numeric-literal width so the JS emitters
// cannot drift apart (they did once, silently dropping BigInt).
func NumericLiteral(n *ir.Literal) (string, bool) {
	if n == nil || n.Type == nil {
		return "", false
	}
	switch n.Type.Kind {
	case ir.TypeInt:
		if n.Type.Bits == 64 {
			return n.Value + "n", true
		}
		return n.Value, true
	case ir.TypeFloat:
		if n.Type.Bits == 32 {
			return "Math.fround(" + n.Value + ")", true
		}
		return n.Value, true
	}
	return "", false
}

// jsWrapArith wraps the JS text of an arithmetic (or negation) result so it
// carries type t's declared width. Non-sized and non-numeric types pass
// through unchanged.
func jsWrapArith(expr string, t *ir.Type) string {
	if t == nil {
		return expr
	}
	switch t.Kind {
	case ir.TypeFloat:
		if t.Bits == 32 {
			return "Math.fround(" + expr + ")"
		}
		return expr
	case ir.TypeInt:
		return jsWrapInt(expr, t)
	}
	return expr
}

// jsWrapInt masks an integer-valued JS expression to width t. For ≤32-bit
// widths JS bit operators both truncate and mask; the 64-bit widths use BigInt
// (expr must already evaluate to a BigInt).
func jsWrapInt(expr string, t *ir.Type) string {
	switch t.Bits {
	case 0:
		return expr // plain int
	case 64:
		if t.Unsigned {
			return "BigInt.asUintN(64, " + expr + ")"
		}
		return "BigInt.asIntN(64, " + expr + ")"
	case 32:
		if t.Unsigned {
			return "((" + expr + ") >>> 0)"
		}
		return "((" + expr + ") | 0)"
	case 8, 16:
		if t.Unsigned {
			return fmt.Sprintf("((%s) & 0x%X)", expr, (1<<t.Bits)-1)
		}
		shift := 32 - int(t.Bits)
		return fmt.Sprintf("((%s) << %d >> %d)", expr, shift, shift)
	}
	return expr
}

// jsConvert renders an explicit numeric conversion of operand from src to dst,
// bridging the number/BigInt domains as needed.
func jsConvert(operand string, src, dst *ir.Type) string {
	srcBig := jsIsBigInt(src)
	switch dst.Kind {
	case ir.TypeInt:
		if dst.Bits == 64 {
			// Into a BigInt width. From a Number, truncate then lift to BigInt;
			// from a BigInt, re-wrap directly.
			if srcBig {
				return jsWrapInt(operand, dst)
			}
			return jsWrapInt("BigInt(Math.trunc("+operand+"))", dst)
		}
		// Into a ≤32-bit or plain int.
		base := operand
		if srcBig {
			base = "Number(" + operand + ")"
		}
		if dst.Bits == 0 {
			return "Math.trunc(" + base + ")"
		}
		// Bit-mask (also truncates any fractional part).
		return jsWrapInt(base, dst)
	case ir.TypeFloat:
		base := operand
		if srcBig {
			base = "Number(" + operand + ")"
		}
		if dst.Bits == 32 {
			return "Math.fround(" + base + ")"
		}
		if srcBig || src != nil && (src.Kind == ir.TypeInt || src.Kind == ir.TypeFloat) {
			return base
		}
		return "parseFloat(" + base + ")"
	}
	return operand
}
