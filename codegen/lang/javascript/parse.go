package javascript

import (
	"strings"

	"duckfam.us/sngl/ir"
)

// ParseHelpers are the functions int.parse and float.parse call where the
// platform writes helpers beside the script, by intrinsic ID. They read the
// grammar snglparse (Go) and the interpreter read, which parseInt and Number
// do not hold to: parseInt stops at the first stray character, and Number
// takes spaces and hex.
var ParseHelpers = map[string]struct{ Name, JS string }{
	"int.parse": {"_snglParseInt", `(s, base) => {
    if (base < 2 || base > 36 || !/^[+-]?[0-9a-z]+$/i.test(s)) return null;
    const digits = s.replace(/^[+-]/, "");
    if ([...digits].some((c) => parseInt(c, 36) >= base)) return null;
    const n = parseInt(s, base);
    return Math.abs(n) <= 9223372036854775807 ? n : null;
}`},
	"float.parse": {"_snglParseFloat", `(s) => {
    if (/^[+-]?nan$/i.test(s)) return NaN;
    if (/^[+-]?inf(inity)?$/i.test(s)) return s[0] === "-" ? -Infinity : Infinity;
    if (!/^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)(e[+-]?[0-9]+)?$/i.test(s)) return null;
    const n = Number(s);
    return Number.isFinite(n) ? n : null;
}`},
}

func parseArgs(id string, a []string) string {
	if id == "int.parse" && len(a) == 1 {
		a = append(a, "10")
	}
	return strings.Join(a, ", ")
}

func (jc *JsIRContext) parseCall(n *ir.Call) (string, bool) {
	fn := n.Func.In(jc.Ctx.Pkg)
	if fn == nil || jc.Ctx.Helpers == nil {
		return "", false
	}
	h, ok := ParseHelpers[fn.Intrinsic]
	if !ok {
		return "", false
	}
	jc.Ctx.Helpers[h.Name] = true
	return h.Name + "(" + parseArgs(fn.Intrinsic, jc.evalCallArgs(n.Args)) + ")", true
}
