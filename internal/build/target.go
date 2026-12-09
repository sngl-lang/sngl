package build

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/ir"
)

// Target is one language/platform pair to build, with the options it carries.
type Target struct {
	Lang     string
	Platform string
	Options  *ir.StructLit
	// Name is the `#id` of the artifact this builds, which `--target` names,
	// and Output the checked package's projection of it: empty and nil for
	// a pair no artifact declares.
	Name   string
	Output *ir.Output
	// Release says the build is a release one (`--release`), which
	// `gen.release()` answers: an option its node declares a release default
	// for takes that default where nothing sets it.
	Release bool
}

// IsInterpreted reports whether a target runs the IR rather than being
// translated into a language.
//
// A language whose package names no translator (`none`, by #[gen.native]'s
// absence) says the program is not translated; something else runs it.
// A platform that generates for it says so (codegen.Untranslated) -- html,
// whose static site the browser runs. For every other platform it is the
// interpreter.
func IsInterpreted(t Target) bool {
	return t.Lang != "" && !codegen.Translates(t.Lang) && !codegen.GeneratesUntranslated(t.Platform)
}

// SelectedTargets is the caller's own target selection, as the checker takes
// it. One of `--language`/`--platform` alone is still a target: a platform
// selected without a language loads that platform's package, which carries its
// overrides.
func SelectedTargets(lang, plat string) []ir.StaticTarget {
	if lang == "" && plat == "" {
		return nil
	}
	return []ir.StaticTarget{{Platform: plat, Language: lang}}
}

// ResolveLangPlat completes a selection: a platform named alone takes its
// first supported language.
func ResolveLangPlat(cliLang, cliPlat string) (string, string, error) {
	if cliPlat != "" && cliLang == "" {
		plat := codegen.LookupPlatform(cliPlat)
		if plat == nil {
			return "", "", fmt.Errorf("unknown platform %q (available: %v)", cliPlat, codegen.Platforms())
		}
		langs := plat.SupportedLangs()
		if len(langs) == 0 {
			return "", "", fmt.Errorf("platform %q has no supported languages", cliPlat)
		}
		return langs[0], cliPlat, nil
	}
	if cliLang != "" && cliPlat == "" {
		return "", "", fmt.Errorf("--platform is required when --language is specified")
	}
	return cliLang, cliPlat, nil
}

// ValidateOutputs reports a root naming a target that does not exist, or a
// platform/language pair that is not supported.
func ValidateOutputs(pkg *ir.Package) error {
	for _, out := range pkg.Outputs {
		var pos ast.Pos
		if out.AST != nil {
			pos = out.AST.Pos
		}
		lang := codegen.LookupLang(out.Lang)
		if lang == nil {
			return fmt.Errorf("%s: unknown language %q (available: %v)", pos, out.Lang, codegen.Langs())
		}
		plat := codegen.LookupPlatform(out.Platform)
		if plat == nil {
			return fmt.Errorf("%s: unknown platform %q (available: %v)", pos, out.Platform, codegen.Platforms())
		}
		if !slices.Contains(plat.SupportedLangs(), out.Lang) {
			return fmt.Errorf("%s: platform %q does not support language %q (supported: %v)", pos, out.Platform, out.Lang, plat.SupportedLangs())
		}
	}
	return nil
}

// ParseCLIOpts converts a --opt key=value slice into a map. Empty entries and
// the cobra-default sentinel "[]" (left over from flag reset between
// in-process test invocations) are filtered.
func ParseCLIOpts(optSlice []string) map[string]string {
	out := make(map[string]string)
	for _, kv := range optSlice {
		if kv == "" || kv == "[]" {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		if k == "" {
			continue
		}
		out[k] = v
	}
	return out
}

// ResolveTargets is the targets to build: the one the caller selected, or
// every one the package's own roots declare.
func ResolveTargets(pkg *ir.Package, cliLang, cliPlat string, cliOpts map[string]string) ([]Target, error) {
	if cliLang != "" && cliPlat != "" {
		// Seed from a matching output declaration so flags select the target
		// without discarding its declared options (e.g. stylesheet="..."). CLI
		// --opt values still override below. Falls back to empty options when
		// no root declares the requested target.
		var base *ir.StructLit
		t := Target{Lang: cliLang, Platform: cliPlat}
		for _, o := range pkg.Outputs {
			// A generic root is the platform's, in whichever of its
			// languages the command line chose.
			if o.Platform == cliPlat && (o.Lang == cliLang || o.Node != nil && o.Host == nil) {
				base = o.Options
				if o.Node != nil {
					t.Name, t.Output = o.Name, o
				}
				break
			}
		}
		if base == nil {
			if err := validateUndeclaredTargetOpts(cliLang, cliPlat, cliOpts); err != nil {
				return nil, err
			}
		}
		t.Options = cloneStructLit(pkg, base)
		if base == nil {
			// No root declares this target, so its options carry no
			// schema; an enum option is still held to its members, as it is
			// where one is written.
			for k, v := range cliOpts {
				ft := codegen.TargetOptionType(cliLang, cliPlat, k)
				if ft == nil || ft.Kind != ir.TypeEnum {
					continue
				}
				if _, err := enumOption(pkg, k, v, ft); err != nil {
					return nil, err
				}
			}
		}
		if err := applyCLIOpts(pkg, t.Options, cliOpts); err != nil {
			return nil, err
		}
		if base != nil {
			// A root the program writes declares its options, so a key that
			// is none of them, and no other target's either, has no meaning
			// for any build. One another target declares is that target's:
			// a command line is often written once for several platforms.
			known := map[string]string{}
			for k, v := range cliOpts {
				if !declaredByATarget(k) {
					known[k] = v
				}
			}
			if err := validateCLIOptsAcrossTargets(pkg, known, []Target{t}); err != nil {
				return nil, err
			}
		}
		return chooseLanguages(pkg, []Target{t}), nil
	}
	var targets []Target
	for _, o := range pkg.Outputs {
		opts := cloneStructLit(pkg, o.Options)
		// Errors from per-target validation are deferred — an opt may be
		// valid for one target's schema and unknown to another. Below we
		// only error if no target accepts the key.
		if err := applyCLIOpts(pkg, opts, cliOpts); err != nil {
			return nil, err
		}
		t := Target{Lang: o.Lang, Platform: o.Platform, Options: opts}
		if o.Node != nil {
			t.Name, t.Output = o.Name, o
		}
		targets = append(targets, t)
	}
	if err := validateCLIOptsAcrossTargets(pkg, cliOpts, targets); err != nil {
		return nil, err
	}
	return chooseLanguages(pkg, targets), nil
}

// chooseLanguages gives each target the language its platform chooses for
// this program, where it chooses one (codegen.LanguageChooser).
func chooseLanguages(pkg *ir.Package, targets []Target) []Target {
	for i, t := range targets {
		if c, ok := codegen.LookupPlatform(t.Platform).(codegen.LanguageChooser); ok {
			if lang := c.LanguageFor(pkg); lang != "" {
				targets[i].Lang = lang
			}
		}
	}
	return targets
}

// SelectTargets is the targets `--target` names, in the order it names them,
// or all of them where it names none. A name no artifact carries is an error
// listing the ones that do.
func SelectTargets(targets []Target, names []string) ([]Target, error) {
	if len(names) == 0 {
		return targets, nil
	}
	var out []Target
	for _, name := range names {
		found := false
		for _, t := range targets {
			if t.Name == name {
				out = append(out, t)
				found = true
			}
		}
		if !found {
			var have []string
			for _, t := range targets {
				if t.Name != "" {
					have = append(have, t.Name)
				}
			}
			if len(have) == 0 {
				return nil, fmt.Errorf("unknown target %q: no root of the package carries an #id", name)
			}
			return nil, fmt.Errorf("unknown target %q (available: %s)", name, strings.Join(have, ", "))
		}
	}
	return out, nil
}

// Dir names the target among the others of one build: its artifact's name,
// or its language and platform.
func (t Target) Dir() string {
	if t.Name != "" {
		return t.Name
	}
	return t.Lang + "-" + t.Platform
}

// A key valid for at least one target passes: per-target ApplyOptions drops it
// on the others on purpose, since an opt name often varies by platform.
func validateCLIOptsAcrossTargets(pkg *ir.Package, kv map[string]string, targets []Target) error {
	if len(kv) == 0 {
		return nil
	}
	var anySchema bool
	for _, t := range targets {
		if t.Options != nil && t.Options.Def.In(pkg) != nil {
			anySchema = true
			break
		}
	}
	if !anySchema {
		return nil
	}
	for k := range kv {
		matched := buildOnlyOpts[k] || ir.ProgramOption(pkg, k) != nil
		for _, t := range targets {
			if t.Options != nil && optionFieldType(pkg, t.Options, k) != nil {
				matched = true
				break
			}
		}
		if !matched {
			var available []string
			seen := make(map[string]bool)
			for _, t := range targets {
				if t.Options == nil || t.Options.Def.In(pkg) == nil {
					continue
				}
				for _, f := range t.Options.Def.In(pkg).Fields {
					if !seen[f.Name] {
						seen[f.Name] = true
						available = append(available, f.Name)
					}
				}
			}
			return fmt.Errorf("unknown --opt %q (available: %v)", k, available)
		}
	}
	return nil
}

// A target no output block declares carries no schema, so its keys are
// checked against the props of the three components an output block would
// have instantiated: `output`, the language's and the platform's.
func validateUndeclaredTargetOpts(lang, plat string, kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	known := map[string]bool{}
	addProps := func(docs []*ast.Document, component string) {
		for _, doc := range docs {
			for _, stmt := range doc.Stmts {
				decl, ok := stmt.(*ast.ComponentDecl)
				if !ok || decl.Name != component {
					continue
				}
				for _, p := range decl.Props.Props {
					if param, ok := p.(ast.Param); ok {
						known[param.Name] = true
					}
				}
			}
		}
	}
	platDocs := codegen.PlatformDocs(codegen.LookupPlatform(plat))
	langDocs := codegen.LangDocs(codegen.LookupLang(lang))
	if len(platDocs) == 0 && len(langDocs) == 0 {
		return nil
	}
	addProps(checker.PackageDocsFor("builtin"), "output")
	addProps(langDocs, "language")
	addProps(platDocs, "platform")
	for k := range kv {
		if known[k] || buildOnlyOpts[k] {
			continue
		}
		available := slices.Sorted(maps.Keys(known))
		return fmt.Errorf("unknown --opt %q for %s/%s (available: %v)", k, lang, plat, available)
	}
	return nil
}

// The Fields slice is copied so a per-target option mutation (CLI overlay,
// projectDir injection) cannot reach the IR shared across targets.
func cloneStructLit(pkg *ir.Package, src *ir.StructLit) *ir.StructLit {
	if src == nil {
		return &ir.StructLit{}
	}
	out := &ir.StructLit{Type: src.Type, Def: ir.RefTo(src.Def.In(pkg))}
	out.Fields = append(out.Fields, src.Fields...)
	return out
}

// ApplyCLIOpts overlays --opt values onto one target's options.
func ApplyCLIOpts(pkg *ir.Package, opts *ir.StructLit, kv map[string]string) error {
	return applyCLIOpts(pkg, opts, kv)
}

// declaredByATarget reports whether some registered language or platform
// declares an option named k.
func declaredByATarget(k string) bool {
	for _, l := range codegen.Langs() {
		if codegen.TargetOptionType(l, "", k) != nil {
			return true
		}
	}
	for _, p := range codegen.Platforms() {
		if codegen.TargetOptionType("", p, k) != nil {
			return true
		}
	}
	return false
}

// buildOnlyOpts are the options no *target* declares, because the compiler
// reads them itself whatever is being built for -- so the per-target scoping
// below does not apply to them. A key a platform's schema does not mention is
// normally another platform's; these are nobody's, and a program whose
// root carries a schema had them dropped.
var buildOnlyOpts = map[string]bool{
	"rootComponent": true,
	"projectDir":    true,
	"executable":    true,
	// gtk4's Configure reads gir before any target is chosen, and `sngl run`
	// reads host for an interpreted target.
	"gir":  true,
	"host": true,
}

// A non-string field's value is parsed as a SNGL const expression and checked
// against the declared type. An unknown type (no Def, or the field absent from
// it) is wrapped as a raw string literal, so simple cases work with no checker
// pass.
func applyCLIOpts(pkg *ir.Package, opts *ir.StructLit, kv map[string]string) error {
	if len(kv) == 0 {
		return nil
	}
	for k, v := range kv {
		// An option the program declares is the program's, whatever a target
		// calls its own.
		// The check gave it its value (applyProgramOptions).
		if ir.ProgramOption(pkg, k) != nil {
			continue
		}
		ft := optionFieldType(pkg, opts, k)
		// A key this target does not declare is left to the cross-target
		// validation in ResolveTargets, so one --opt can be scoped to
		// whichever output declares it.
		if opts != nil && opts.Def.In(pkg) != nil && ft == nil && !buildOnlyOpts[k] {
			continue
		}
		if ft != nil && ft.Kind == ir.TypeEnum {
			member, err := enumOption(pkg, k, v, ft)
			if err != nil {
				return err
			}
			codegen.SetOptionField(opts, k, member)
			continue
		}
		if ft != nil && ft.Kind != ir.TypeString {
			parsed, err := parseConstOption(v, ft)
			if err == nil {
				codegen.SetOptionField(opts, k, parsed)
				continue
			}
			// Fall back to string-as-raw on parse failure; the platform
			// will surface a clearer error from ApplyOptions.
		}
		codegen.SetOptionField(opts, k, v)
	}
	return nil
}

// Mirrors codegen.ApplyOptions, because the optimizer needs the flag before
// any platform Config struct is populated.
func optionBool(pkg *ir.Package, opts *ir.StructLit, name string) bool {
	v, ok := codegen.OptionField(opts, name)
	if !ok {
		return false
	}
	lit, ok := v.(*ir.Literal)
	if !ok {
		return false
	}
	return lit.Value == "true"
}

func optionFieldType(pkg *ir.Package, opts *ir.StructLit, name string) *ir.Type {
	if opts == nil || opts.Def.In(pkg) == nil {
		return nil
	}
	for _, f := range opts.Def.In(pkg).Fields {
		if f.Name == name {
			return f.Type
		}
	}
	return nil
}

// enumOption is the member of t that raw, an option name's value on the
// command line, names: the expression the program would have written for it
// on its artifact, `optimize=o2`. A name that is no member is refused,
// naming the members; so is one that carries a payload, which no command line
// can write.
func enumOption(pkg *ir.Package, name, raw string, t *ir.Type) (ir.Expr, error) {
	def, _ := t.Decl.In(pkg).(*ir.EnumDef)
	if def == nil {
		return nil, fmt.Errorf("--opt %s=%q: its type declares no members", name, raw)
	}
	var names []string
	for _, m := range def.Members {
		if m.Payload != nil {
			continue
		}
		if m.Name == raw {
			return &ir.Ident{Name: m.Name, Member: m.Name, Type: t}, nil
		}
		names = append(names, m.Name)
	}
	list := strings.Join(names, ", ")
	if n := len(names); n > 1 {
		list = strings.Join(names[:n-1], ", ") + " or " + names[n-1]
	}
	return nil, fmt.Errorf("--opt %s=%q: %s is no member of %s: %s", name, raw, raw, def.Name, list)
}

// Raw is set so codegen.ApplyOptions reads the same shape as a source-declared
// option.
func parseConstOption(raw string, t *ir.Type) (*ir.Literal, error) {
	switch t.Kind {
	case ir.TypeBool:
		switch raw {
		case "true", "false":
			return &ir.Literal{Type: ir.TypBool, Value: raw}, nil
		}
		return nil, fmt.Errorf("expected bool, got %q", raw)
	case ir.TypeInt:
		return &ir.Literal{Type: ir.TypInt, Value: raw}, nil
	case ir.TypeFloat:
		return &ir.Literal{Type: ir.TypFloat, Value: raw}, nil
	}
	if ir.IsColorStruct(t) {
		// A color arrives as a raw hex string, which is what ApplyOptions
		// reads out of .Value anyway.
		return &ir.Literal{Type: ir.TypString, Value: raw}, nil
	}
	return &ir.Literal{Type: t, Value: raw}, nil
}

// programOptionValue is the expression raw, the command line's value for the
// build option o, stands for: what the program would have written as o's
// initializer.
func programOptionValue(pkg *ir.Package, o *ir.Var, raw string) (ir.Expr, error) {
	switch o.Type.Kind {
	case ir.TypeEnum:
		return enumOption(pkg, o.Name, raw, o.Type)
	case ir.TypeString:
		return &ir.Literal{Type: ir.TypString, Value: strconv.Quote(raw)}, nil
	case ir.TypeInt:
		if _, err := strconv.ParseInt(raw, 0, 64); err != nil {
			return nil, fmt.Errorf("--opt %s=%q: %s is an int", o.Name, raw, o.Name)
		}
	case ir.TypeFloat:
		if _, err := strconv.ParseFloat(raw, 64); err != nil {
			return nil, fmt.Errorf("--opt %s=%q: %s is a float", o.Name, raw, o.Name)
		}
	case ir.TypeBool:
		if raw != "true" && raw != "false" {
			return nil, fmt.Errorf("--opt %s=%q: %s is a bool, true or false", o.Name, raw, o.Name)
		}
	}
	return &ir.Literal{Type: o.Type, Value: raw}, nil
}

// applyProgramOptions gives each build option pkg declares the value the
// command line wrote for it, as the const's initializer: every phase after
// the check then reads it as it reads any const, the interpreter and each
// target alike. It is the last step of the check, on a package nothing else
// holds yet.
func applyProgramOptions(pkg *ir.Package, kv map[string]string) error {
	for _, o := range ir.ProgramOptions(pkg) {
		raw, ok := kv[o.Name]
		if !ok {
			continue
		}
		val, err := programOptionValue(pkg, o, raw)
		if err != nil {
			return err
		}
		o.Init = val
	}
	return nil
}
