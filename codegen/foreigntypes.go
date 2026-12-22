package codegen

import (
	"slices"

	"duckfam.us/sngl/ir"
)

var foreignType = map[string]string{
	"kotlin": "the Kotlin class %s (#[kt.native])",
	"go":     "the Go type %s (#[go.native])",
	"js":     "the JavaScript type %s (#[js.native])",
	"c":      "the C type %s (#[c.native])",
}

// Run once the build is shaken, so only what the program reaches is refused.
func declineForeignTypes(plat PlatformGenerator, req *Request) error {
	if req.Pkg == nil {
		return nil
	}
	lang := req.Lang.LanguageIdentifier()
	pkg := req.Pkg
	writes := []string{lang}
	switch {
	case plat.PlatformIdentifier() == "html":
		writes = append(writes, "js")
	case lang == "go":
		writes = append(writes, "c")
	}
	foreign := func(t *ir.Type) *ir.StructDef {
		var found *ir.StructDef
		t.Any(func(e *ir.Type) bool {
			sd, ok := e.Decl.In(pkg).(*ir.StructDef)
			if !ok || foreignType[sd.Foreign.Scheme] == "" || sd.Foreign.Marked ||
				slices.ContainsFunc(writes, func(l string) bool { return sd.Foreign.In(l) != nil }) {
				return false
			}
			found = sd
			return true
		})
		return found
	}
	decline := func(what string, sd *ir.StructDef) error {
		return ir.Decline(lang, "%s names %s, "+foreignType[sd.Foreign.Scheme]+", and this build emits %s, which has no name for it", what, sd.Name, sd.Foreign.Name, lang)
	}
	// A spliced func is renamed per instance and keeps its AST, which
	// names it as the program wrote it, and where.
	funcName := func(fn *ir.Func) string {
		if fn.AST != nil && fn.AST.Pos.IsValid() {
			return fn.AST.Pos.String() + ": func " + fn.AST.Name
		}
		return "func " + fn.Name
	}
	for _, o := range ir.Owners(pkg) {
		for _, fn := range o.Funcs {
			if fn == nil || fn.IsTest {
				continue
			}
			for _, p := range fn.Params {
				if sd := foreign(p.Type); sd != nil {
					return decline(funcName(fn), sd)
				}
			}
			if sd := foreign(fn.Return); sd != nil {
				return decline(funcName(fn), sd)
			}
		}
		for _, v := range o.Vars {
			if v == nil {
				continue
			}
			if sd := foreign(v.Type); sd != nil {
				return decline("var "+v.Name, sd)
			}
		}
	}
	return nil
}
