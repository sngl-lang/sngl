package golang

import (
	"cmp"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

func init() {
	codegen.RegisterNative("go", &Translator{})
}

// Translator implements codegen.LangTranslator for Go.
type Translator struct{}

func (t *Translator) LanguageIdentifier() string { return "go" }
func (t *Translator) Description() string {
	return "Generate Go source. Supports HTTP route mode and WASM bindings."
}

func (t *Translator) GenerateIdentifier(name *ir.Ident) string {
	return ExportName(name.Name)
}

func (t *Translator) TranslateIRLiteral(pkg *ir.Package, e ir.Expr) string {
	if lit, ok := e.(*ir.Literal); ok {
		return translateIRLiteral(pkg, lit)
	}
	return `""`
}

func (t *Translator) ExportName(name string) string {
	return ExportName(name)
}

// goBuiltinMethodFromCall returns native Go code for stdlib methods, or "" if not a stdlib method.
// sel is the SelectExpr (receiver.method), args are the already-extracted argument expressions.
func goBuiltinMethodFromArgs(qualName string, argExprs []string) string {
	a := func(i int) string {
		if i < len(argExprs) {
			return argExprs[i]
		}
		return "nil"
	}

	switch qualName {
	// Everything else is emitted by intrinsic id through the registry
	// (intrinsics.go). What is left here is i18n, whose wrappers rearrange
	// their arguments and so are not a pass-through of any single intrinsic.
	//
	// i18n — wrapper calls delegate to per-locale runtime entry points.
	// NoContext threads __ctx_locale as the trailing arg; we lift it to the
	// leading positional arg the runtime expects (i18n.<Foo>(locale, ...)).
	// Falls back to i18n.GetTranslator() (process-global) when no locale arg
	// was threaded — e.g. legacy callers reached before NoContext runs.
	case "i18n.tr":
		// Wrapper params: (key, args, __ctx_locale).
		if len(argExprs) >= 3 {
			return translateCall(a(2), a(0), a(0), a(1))
		}
		return "i18n.GetTranslator().Tr(" + a(0) + ", " + a(0) + ", " + a(1) + ")"
	case "i18n.trInline":
		// Wrapper params: (key, inlinedTemplate, args, __ctx_locale).
		if len(argExprs) >= 4 {
			return translateCall(a(3), a(0), a(1), a(2))
		}
		return "i18n.GetTranslator().Tr(" + a(0) + ", " + a(1) + ", " + a(2) + ")"
	case "i18n.format":
		// Wrapper params: (template, args, __ctx_locale).
		if len(argExprs) >= 3 {
			return "i18n.Format(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().Format(" + a(0) + ", " + a(1) + ")"
	case "i18n.numberInt":
		// Wrapper params: (n, style, __ctx_locale).
		if len(argExprs) >= 3 {
			return "i18n.NumberInt(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().NumberInt(" + a(0) + ", " + a(1) + ")"
	case "i18n.numberFloat":
		if len(argExprs) >= 3 {
			return "i18n.NumberFloat(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().NumberFloat(" + a(0) + ", " + a(1) + ")"
	case "i18n.date":
		if len(argExprs) >= 3 {
			return "i18n.Date(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().Date(" + a(0) + ", " + a(1) + ")"
	case "i18n.time":
		if len(argExprs) >= 3 {
			return "i18n.Time(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().Time(" + a(0) + ", " + a(1) + ")"
	case "i18n.datetime":
		// Wrapper params: (dt, dateStyle, timeStyle, __ctx_locale).
		if len(argExprs) >= 4 {
			return "i18n.Datetime(" + a(3) + ", " + a(0) + ", " + a(1) + ", " + a(2) + ")"
		}
		return "i18n.GetTranslator().Datetime(" + a(0) + ", " + a(1) + ", " + a(2) + ")"
	case "i18n.select":
		if len(argExprs) >= 3 {
			return "i18n.Select(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().Select(" + a(0) + ", " + a(1) + ")"
	case "i18n.plural":
		if len(argExprs) >= 3 {
			return "i18n.Plural(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().Plural(" + a(0) + ", " + a(1) + ")"
	case "i18n.selectordinal":
		if len(argExprs) >= 3 {
			return "i18n.Selectordinal(" + a(2) + ", " + a(0) + ", " + a(1) + ")"
		}
		return "i18n.GetTranslator().Selectordinal(" + a(0) + ", " + a(1) + ")"
	case "i18n.defaultLocale":
		// No args. Returns the process-startup BCP-47 locale string.
		return "i18n.DefaultLocale()"
	}
	return ""
}

// translateCall is the runtime's translation of key. The template is left out
// where it is the key, the locale where it is the process's, and the
// arguments where there are none.
func translateCall(locale, key, template, args string) string {
	if args == "map[string]any{}" {
		args = ""
	}
	given := []string{key}
	name := "Tr"
	if template != key {
		name = "Translate"
		given = []string{locale, key, template, cmp.Or(args, "nil")}
	} else {
		if locale != "i18n.DefaultLocale()" {
			name = "TrIn"
			given = []string{locale, key}
		}
		if args != "" {
			given = append(given, args)
		}
	}
	return "i18n." + name + "(" + strings.Join(given, ", ") + ")"
}

// i18nPluralKeyGoName maps a SNGL plural-category name (zero, one, …, other) to
// the unqualified Go runtime constant name (PluralZero, PluralOne, …,
// PluralOther). Returns "" for unknown names.
func i18nPluralKeyGoName(snglName string) string {
	switch snglName {
	case "zero":
		return "PluralZero"
	case "one":
		return "PluralOne"
	case "two":
		return "PluralTwo"
	case "few":
		return "PluralFew"
	case "many":
		return "PluralMany"
	case "other":
		return "PluralOther"
	}
	return ""
}

// SnglI18nImportPath is the Go import path of duckfam.us/sngl/pkg/go/i18n,
// which each i18n spelling registers where it is emitted.
const SnglI18nImportPath = "duckfam.us/sngl/pkg/go/i18n"

// SettingsImportPath is the runtime sngl:store/settings is kept through, and
// FyneSettingsImportPath fyne's place in it.
const (
	SettingsImportPath     = "duckfam.us/sngl/pkg/go/snglsettings"
	FyneSettingsImportPath = "duckfam.us/sngl/pkg/go/fyneprefs"
)

// KeyringImportPath is the OS keyring sngl:store/secret calls directly, with
// no wrapper: a shipped program's secret store is keyring.Get/Set/Delete under
// the output's name, and secretProbeKey is the absent key a probe reads to
// learn whether the keyring answers (reading an absent key never prompts).
const (
	KeyringImportPath = "github.com/zalando/go-keyring"
	secretProbeKey    = "\x00sngl.secret.probe"
)

// PackageUsesI18n reports whether any function or component in pkg
// contains an i18n stdlib call. Platform generators use this to decide
// whether to embed the program's translation manifest. The answer is stamped onto
// the package by the StampUsage lowering pass (which uses the same
// call + plural-key-Select predicate this used to compute inline).
func PackageUsesI18n(pkg *ir.Package) bool {
	return pkg != nil && pkg.UsesI18n
}

// NewFileEmitter returns a Go FileEmitter (see fileemit.go).
func (t *Translator) NewFileEmitter(sink codegen.Sink, opts codegen.FileOptions) codegen.FileEmitter {
	return newFileEmitter(sink, opts)
}
