package codegen

import (
	"duckfam.us/sngl/ir"
)

// declineKotlinTypes declines a build emitting no Kotlin whose program
// reaches a `#[kt.native]` struct with no spelling in its language: a
// reached func taking or returning one, or a var holding one. The struct is
// a Kotlin class, which only a Kotlin build can name, and a Go generator
// spelling it `*android.os.Bundle` was a compiler fault rather than an
// answer. The build is shaken by now, so what is left is what the program
// reaches: a #[kt.override] func nothing calls is gone, and one something
// calls is an ordinary func.
func declineKotlinTypes(req *Request) error {
	lang := req.Lang.LanguageIdentifier()
	if lang == "kotlin" || req.Pkg == nil {
		return nil
	}
	pkg := req.Pkg
	kotlinOnly := func(t *ir.Type) *ir.StructDef {
		var found *ir.StructDef
		t.Any(func(e *ir.Type) bool {
			sd, ok := e.Decl.In(pkg).(*ir.StructDef)
			if ok && sd.Foreign.In("kotlin") != nil && sd.Foreign.In(lang) == nil {
				found = sd
				return true
			}
			return false
		})
		return found
	}
	decline := func(what string, sd *ir.StructDef) error {
		return ir.Decline(lang, "%s names %s, the Kotlin class %s (#[kt.native]), and this build emits %s, which has no name for it", what, sd.Name, sd.Foreign.In("kotlin").Name, lang)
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
				if sd := kotlinOnly(p.Type); sd != nil {
					return decline(funcName(fn), sd)
				}
			}
			if sd := kotlinOnly(fn.Return); sd != nil {
				return decline(funcName(fn), sd)
			}
		}
		for _, v := range o.Vars {
			if v == nil {
				continue
			}
			if sd := kotlinOnly(v.Type); sd != nil {
				return decline("var "+v.Name, sd)
			}
		}
	}
	return nil
}
