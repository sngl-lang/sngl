package ir

import (
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// HandedBackName is the field of the record f returns that holds what its
// parameter k was written to, on a language with no references: the
// parameter's own name. The lowering declares the record and `sngl tool
// cgogen` the wrapper's, which convert to each other only where the fields are
// named alike.
//
// A backend may capitalize a field, so two parameters apart only by that are
// one name.
func HandedBackName(f *Func, k int) string {
	spelled := func(p *Param) string {
		name, _, _ := strings.Cut(strings.TrimLeft(p.Name, "_"), "__")
		r, size := utf8.DecodeRuneInString(name)
		if size == 0 {
			return ""
		}
		return string(unicode.ToLower(r)) + name[size:]
	}
	name := spelled(f.Params[k])
	same := func(p *Param) bool { return spelled(p) == name }
	if name == "" || name == "result" || slices.ContainsFunc(f.Params[:k], same) || slices.ContainsFunc(f.Params[k+1:], same) {
		return "out" + strconv.Itoa(k)
	}
	return name
}
