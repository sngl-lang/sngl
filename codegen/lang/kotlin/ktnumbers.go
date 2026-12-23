package kotlin

import (
	"strconv"
	"strings"
)

func ktDigits(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// ktNumberLiteral is the literal v as conv, a call converting it, answers it,
// where Kotlin spells that as a literal. A Byte, a Short and their unsigned
// kinds have no spelling of their own: a literal is one of those only where
// the type it lands in says so.
func ktNumberLiteral(v, conv string) (string, bool) {
	whole, frac, isFloat := strings.Cut(v, ".")
	if !ktDigits(whole) || isFloat && !ktDigits(frac) {
		return "", false
	}
	switch conv {
	case "toFloat()":
		return v + "f", true
	case "toDouble()":
		if !isFloat {
			v += ".0"
		}
		return v, true
	}
	if isFloat {
		return "", false
	}
	bits, suffix := 0, ""
	switch conv {
	case "toInt()":
		bits = 31
	case "toUInt()":
		bits, suffix = 32, "u"
	case "toLong()":
		bits, suffix = 63, "L"
	case "toULong()":
		bits, suffix = 64, "uL"
	default:
		return "", false
	}
	if _, err := strconv.ParseUint(whole, 10, bits); err != nil {
		return "", false
	}
	return v + suffix, true
}

// typeLiterals writes a number literal converted on the spot as a literal of
// the type it is converted to, `0.0.toFloat()` as `0.0f`.
func typeLiterals(toks []ktToken) {
	for i := range toks {
		if toks[i].kind != ktValue {
			continue
		}
		end := i
		if minus, _ := neighbour(toks, i, -1); minus > 0 && toks[minus].text == "-" {
			if opening, _ := neighbour(toks, minus, -1); opening >= 0 && toks[opening].text == "(" {
				if closing, _ := neighbour(toks, i, 1); closing == toks[opening].pair {
					end = closing
				}
			}
		}
		if end+4 >= len(toks) || toks[end+1].text != "." || toks[end+3].text != "(" || toks[end+4].text != ")" {
			continue
		}
		lit, ok := ktNumberLiteral(toks[i].text, toks[end+2].text+"()")
		if !ok {
			continue
		}
		toks[i].text = lit
		for j := end + 1; j <= end+4; j++ {
			toks[j].dropped = true
		}
	}
}
