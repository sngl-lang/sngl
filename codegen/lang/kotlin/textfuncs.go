package kotlin

import "strings"

// The top-level functions an expression is translated to a call of, where
// Kotlin's own differ from what SNGL says.
const (
	FloatStringFn = "_snglFloatStr"
	SplitFn       = "_snglSplit"
	ParseIntFn    = "_snglParseInt"
	ParseFloatFn  = "_snglParseFloat"
)

var helpers = []struct{ name, decl string }{
	// Double.toString always writes a fraction; Go's fmt.Sprint and
	// JavaScript's String both drop it for a whole number.
	{FloatStringFn, `fun ` + FloatStringFn + `(n: Number): String {
    val v = n.toDouble()
    return if (v.isFinite() && v == kotlin.math.floor(v) && kotlin.math.abs(v) < 9.007199254740992E15) v.toLong().toString() else n.toString()
}
`},
	// Kotlin's split answers a leading and a trailing empty string for an
	// empty separator. The walk is by UTF-16 unit, as JavaScript's is; Go
	// splits by rune.
	{SplitFn, `fun ` + SplitFn + `(s: String, sep: String): List<String> =
    if (sep.isEmpty()) s.map { it.toString() } else s.split(sep)
`},
	// The parsers read the grammar snglparse (Go) and the interpreter read:
	// toIntOrNull takes any script's digits, and toDoubleOrNull spaces, hex
	// and a type suffix.
	{ParseIntFn, `private val _snglIntText = Regex("^[+-]?[0-9A-Za-z]+$")

fun ` + ParseIntFn + `(s: String, base: Int): Int? =
    if (base !in 2..36 || !_snglIntText.matches(s)) null else s.toIntOrNull(base)
`},
	{ParseFloatFn, `private val _snglFloatText = Regex("^[+-]?(([0-9]+\\.?[0-9]*|\\.[0-9]+)([eE][+-]?[0-9]+)?|(?i:inf|infinity|nan))$")

fun ` + ParseFloatFn + `(s: String): Double? =
    if (!_snglFloatText.matches(s)) {
        null
    } else {
        when (s.lowercase().trimStart('+', '-')) {
            "nan" -> Double.NaN
            "inf", "infinity" -> if (s.startsWith("-")) Double.NEGATIVE_INFINITY else Double.POSITIVE_INFINITY
            else -> s.toDouble().takeIf { it.isFinite() }
        }
    }
`},
}

// HelperDecls is the declaration of each helper body calls, or of every one
// where all is set: a test's own file calls them too.
func HelperDecls(body string, all bool) string {
	var out strings.Builder
	for _, h := range helpers {
		if all || strings.Contains(body, h.name+"(") {
			out.WriteString(h.decl)
			out.WriteString("\n")
		}
	}
	return out.String()
}
