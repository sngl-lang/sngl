package golang

import (
	"go/token"
	"go/types"
	"slices"
	"strings"
	"unicode"

	"duckfam.us/sngl/ir"
)

// freeNames hands the functions a build emits free their Go names. Nothing
// generated is exported but what #[go.export] names, so each is its SNGL name
// begun in lower case, where Go resolves a local, an import and the emitter's
// own scaffolding ahead of it or in the same scope: a name any of those may
// hold takes a suffix.
type freeNames struct {
	pkg   *ir.Package
	taken map[string]bool
	// funcs is the name of each func by its SNGL name, and of each lifted
	// method by liftedKey.
	funcs map[string]string
}

func newFreeNames(pkg *ir.Package) *freeNames {
	n := &freeNames{pkg: pkg, taken: programNames(pkg), funcs: map[string]string{}}
	for _, fn := range pkg.Funcs {
		if fn.IsMethod() && LiftsToFreeFunc(pkg, fn) {
			n.funcs[liftedKey(fn.RecvName(), fn.Name)] = n.claim(fn.RecvName() + ExportName(fn.Name))
		}
	}
	return n
}

func (n *freeNames) add(fn *ir.Func) {
	if slices.Contains(n.pkg.Exports, fn) {
		n.funcs[fn.Name] = fn.Name
		return
	}
	n.funcs[fn.Name] = n.claim(fn.Name)
}

func (n *freeNames) claim(name string) string {
	name = unexportName(name)
	for n.taken[name] || emitterNames[name] || token.IsKeyword(name) || types.Universe.Lookup(name) != nil {
		name += "Func"
	}
	n.taken[name] = true
	return name
}

// programNames is every name pkg's own declarations, locals and imports put in
// a scope a free function is called from.
func programNames(pkg *ir.Package) map[string]bool {
	out := map[string]bool{}
	foreign := func(f *ir.Foreign) {
		if f.Path != "" && f.Path != ir.CPath {
			out[goAliasFor(f.Path)] = true
		}
	}
	for _, sd := range pkg.Structs {
		out[ExportName(sd.Name)] = true
		foreign(&sd.Foreign)
	}
	for _, ed := range pkg.Enums {
		out[ExportName(ed.Name)] = true
	}
	for _, ud := range pkg.Units {
		out[ExportName(ud.Name)] = true
	}
	for _, v := range pkg.Vars {
		out[v.Name] = true
	}
	for _, fn := range pkg.Exports {
		out[fn.Name] = true
	}
	params := func(fn *ir.Func) {
		for _, p := range fn.Params {
			out[p.Name] = true
		}
	}
	for _, fn := range pkg.Funcs {
		params(fn)
	}
	_ = ir.Walk(pkg, func(x ir.Node) error {
		switch x := x.(type) {
		case *ir.Ident:
			if fn, ok := x.Sym.In(pkg).(*ir.Func); !ok || fn == nil {
				out[x.Name] = true
			}
		case *ir.LocalVar:
			out[x.Name] = true
		case *ir.For:
			out[x.Key], out[x.Value] = true, true
		case *ir.Lambda:
			params(x.Func)
		case *ir.Call:
			if fn := x.Func.In(pkg); fn != nil {
				foreign(&fn.Foreign)
			}
		}
		return nil
	})
	return out
}

func liftedKey(recv, method string) string { return recv + "." + method }

// liftedMethodName is the free function a method on a type Go attaches none to
// is declared and called by.
func (gc *GoIRContext) liftedMethodName(recv, method string) string {
	if gc.Ctx != nil {
		if n := gc.Ctx.FreeFuncs[liftedKey(recv, method)]; n != "" {
			return n
		}
	}
	return ExportName(recv) + ExportName(method)
}

func unexportName(s string) string {
	r := []rune(s)
	if len(r) > 0 {
		r[0] = unicode.ToLower(r[0])
	}
	return string(r)
}

// emitterNames are the names the Go generators write themselves
// (TestEmitterNamesHoldsWhatTheGeneratorsWrite).
var emitterNames = func() map[string]bool {
	out := map[string]bool{}
	for name := range strings.FieldsSeq(`
	a app args b batch before bg binary buf bytes c canvas cb cbind cd cgo char cload cmd cmds
	cmp cn color conn container content context copies ctx currentModel currentTestModel d
	data devnull done dst e embed end err errors ext f final fmt fn focused fyne fynelayout
	fyneprefs fynetext gchar gen golang h handler held hex hi html http i i18n id image img
	init ip ir item iter js json k key keyring kp ks layout lipgloss ln log m main maps math
	message minimal modelState mountTestComponent msg mustParseDate mustParseDateTime
	mustParseTime mux n name net newTestComponent nm now num obj oc of ok os out overlayOpen p
	parts path pix png pos preset prev prevAt problem protowire r rand raw reflect registry
	result rpcIn rpcOut run runs runtime rv s sBack sFocused sPrefix sRows sText seen self
	sess setCurrentTestModel signal signalConnect size skey slices snapshotBytes spec sraw src
	start started status step stop stopped strconv strings sv sx sync t tabbed tea test
	testagent testing textarea textinput this time toastDismissMsg toastStyle tui typ unsafe
	url utf8 v val variant view visible vs w widget win x y yield zero
`) {
		out[name] = true
	}
	return out
}()
