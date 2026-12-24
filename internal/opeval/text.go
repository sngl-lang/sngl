package opeval

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"duckfam.us/sngl/ir"
)

// Text is v, a number, a bool or a string of type t, as an interpolation
// writes it at run time in language, or on the interpreter where that is "".
func Text(v any, t *ir.Type, language string) string {
	f, ok := v.(float64)
	if !ok {
		return fmt.Sprint(v)
	}
	bits := 64
	if t != nil && t.Kind == ir.TypeFloat && t.Bits == 32 {
		bits = 32
	}
	return floatText(f, bits, language)
}

// UnitText is n, an amount of base, as Text writes it. The interpreter and C
// write a whole float magnitude out in full, and the others as they do any
// float.
func UnitText(n any, base *ir.UnitSuffix, language string) string {
	t := base.CountType()
	if _, ok := n.(float64); !ok || language == "" || language == "c" && t.Bits != 32 {
		return ir.FormatUnitTerm(n, base)
	}
	return Text(n, t, language) + base.Name
}

func floatText(f float64, bits int, language string) string {
	switch {
	case language != "js" && language != "kotlin":
		if bits == 32 {
			return fmt.Sprint(float32(f))
		}
		return fmt.Sprint(f)
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 0):
		return strings.TrimPrefix(strconv.FormatFloat(f, 'g', -1, 64), "+") + "inity"
	case f == 0:
		return "0"
	}
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, bits), "e")
	exp, _ := strconv.Atoi(exponent)
	if language == "js" {
		if exp >= -6 && exp < 21 {
			return strconv.FormatFloat(shortest(f, bits), 'f', -1, 64)
		}
		return fmt.Sprintf("%se%+d", mantissa, exp)
	}
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	if exp >= -3 && exp < 7 {
		return strconv.FormatFloat(f, 'f', -1, bits)
	}
	if !strings.Contains(mantissa, ".") {
		mantissa += ".0"
	}
	return fmt.Sprintf("%sE%d", mantissa, exp)
}

func shortest(f float64, bits int) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(f, 'g', -1, bits), 64)
	return v
}
