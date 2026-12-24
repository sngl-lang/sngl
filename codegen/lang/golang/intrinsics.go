package golang

import (
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// langGo is this backend's registry key (matches LanguageIdentifier).
const langGo = "go"

// init registers the Go emitter for the intrinsics this backend implements,
// dispatched by ID (see codegen.EmitIntrinsicCall). Emitters declare the
// imports their native form needs ("strings"/"math"); GoIRContext applies them
// via RequireImport.
func init() {
	// A record handed to the i18n runtime is the map it takes.
	codegen.RegisterRecordSpeller(langGo, func(keys, vals []string) string {
		parts := make([]string, len(keys))
		for i := range keys {
			parts[i] = keys[i] + ": " + vals[i]
		}
		return "map[string]any{" + strings.Join(parts, ", ") + "}"
	})
	// reg registers an import-free emitter (builtins / slicing).
	reg := func(id string, fn func(a []string) string) {
		regImp(id, nil, fn)
	}

	// --- string ---
	// SNGL strings have rune (Unicode code point) semantics, not byte
	// semantics (bugs.md #16), so length counts runes and substring slices by
	// rune index — matching the interpreter and const folder.
	regImp("string.length", []string{"unicode/utf8"}, func(a []string) string { return "utf8.RuneCountInString(" + a[0] + ")" })
	regImp("string.indexOf", []string{"strings"}, func(a []string) string { return "strings.Index(" + a[0] + ", " + a[1] + ")" })
	reg("string.substring", func(a []string) string { return "string([]rune(" + a[0] + ")[" + a[1] + ":" + a[2] + "])" })
	// An option is a pointer, which snglparse answers; the interpreter reads
	// the same grammar there. A base left out is 10: an intrinsic with no body
	// is called as written.
	regImp("int.parse", []string{"duckfam.us/sngl/pkg/go/snglparse"}, func(a []string) string {
		base := "10"
		if len(a) > 1 {
			base = a[1]
		}
		return "snglparse.Int(" + a[0] + ", " + base + ")"
	})
	regTypedImp("option.or", func(pkg *ir.Package, a []string, ts []*ir.Type) (string, []string) {
		if BareOption(pkg, ts[0]) {
			return "cmp.Or(" + a[0] + ", " + a[1] + ")", []string{"cmp"}
		}
		return "snglopt.Or(" + a[0] + ", " + a[1] + ")", []string{"duckfam.us/sngl/pkg/go/snglopt"}
	})
	regImp("float.parse", []string{"duckfam.us/sngl/pkg/go/snglparse"}, func(a []string) string { return "snglparse.Float(" + a[0] + ")" })
	// A number no character is is U+FFFD, which Go's conversion answers for
	// a surrogate half, and for one out of range once it is out of the way:
	// rune(n) of a wider int keeps its low 32 bits.
	regImp("string.fromCodePoint", []string{"unicode/utf8"}, func(a []string) string {
		return "func(c int) string { if c < 0 || c > utf8.MaxRune { return string(utf8.RuneError) }; return string(rune(c)) }(" + a[0] + ")"
	})
	regImp("string.upper", []string{"strings"}, func(a []string) string { return "strings.ToUpper(" + a[0] + ")" })
	regImp("string.lower", []string{"strings"}, func(a []string) string { return "strings.ToLower(" + a[0] + ")" })
	regImp("string.trim", []string{"strings"}, func(a []string) string { return "strings.TrimSpace(" + a[0] + ")" })
	regImp("string.replace", []string{"strings"}, func(a []string) string { return "strings.ReplaceAll(" + a[0] + ", " + a[1] + ", " + a[2] + ")" })
	regImp("string.split", []string{"strings"}, func(a []string) string { return "strings.Split(" + a[0] + ", " + a[1] + ")" })

	// --- sngl:async ---
	// A lifetime and a queue are the numbers pkg/go/snglasync holds them by.
	regImp("async.begin", []string{asyncRuntime}, func(a []string) string { return "snglasync.Begin()" })
	regImp("async.end", []string{asyncRuntime}, func(a []string) string { return "snglasync.End(" + a[0] + ")" })
	regImp("async.ended", []string{asyncRuntime}, func(a []string) string { return "snglasync.Ended(" + a[0] + ")" })
	regImp("async.queueOpen", []string{asyncRuntime}, func(a []string) string { return "snglasync.OpenQueue()" })
	regImp("async.queueSend", []string{asyncRuntime}, func(a []string) string { return "snglasync.MustSend(" + a[0] + ", " + a[1] + ")" })
	regImp("async.queueClose", []string{asyncRuntime}, func(a []string) string { return "snglasync.CloseQueue(" + a[0] + ")" })

	// --- sngl:time ---
	// datetime is time.Time here and duration is time.Duration, so the host
	// operators line up and nothing is converted. .UTC() because every other
	// target produces UTC and a bare time.Now() carries the machine's zone; it
	// drops the monotonic reading, which this is documented as not needing.
	regImp("time.now", []string{"time"}, func(a []string) string { return "time.Now().UTC()" })
	reg("datetime.add", func(a []string) string { return "(" + a[0] + ").Add(" + a[1] + ")" })
	reg("time.between", func(a []string) string { return "(" + a[1] + ").Sub(" + a[0] + ")" })

	// --- float math --- (Math{Floor,Ceil,Round} return int)
	regImp("float.floor", []string{"math"}, func(a []string) string { return "math.Floor(" + a[0] + ")" })
	regImp("float.ceil", []string{"math"}, func(a []string) string { return "math.Ceil(" + a[0] + ")" })
	regImp("float.round", []string{"math"}, func(a []string) string { return "math.Round(" + a[0] + ")" })
	regImp("math.sqrt", []string{"math"}, func(a []string) string { return "math.Sqrt(" + a[0] + ")" })
	regImp("math.pow", []string{"math"}, func(a []string) string { return "math.Pow(" + a[0] + ", " + a[1] + ")" })
	regImp("math.sin", []string{"math"}, func(a []string) string { return "math.Sin(" + a[0] + ")" })
	regImp("math.cos", []string{"math"}, func(a []string) string { return "math.Cos(" + a[0] + ")" })
	regImp("math.tan", []string{"math"}, func(a []string) string { return "math.Tan(" + a[0] + ")" })
	regImp("math.asin", []string{"math"}, func(a []string) string { return "math.Asin(" + a[0] + ")" })
	regImp("math.acos", []string{"math"}, func(a []string) string { return "math.Acos(" + a[0] + ")" })
	regImp("math.atan", []string{"math"}, func(a []string) string { return "math.Atan(" + a[0] + ")" })
	regImp("math.atan2", []string{"math"}, func(a []string) string { return "math.Atan2(" + a[0] + ", " + a[1] + ")" })

	// --- builder ---
	// A builder is a []byte, added to in place: append reassigns the
	// receiver, as list.push does. `line()` arrives with no argument, since
	// an intrinsic's defaults are not written into its calls.
	reg(ir.BuilderAdd, func(a []string) string {
		return a[0] + " = append(" + a[0] + ", " + a[1] + "...)"
	})
	reg(ir.BuilderLine, func(a []string) string {
		if len(a) < 2 {
			return a[0] + " = append(" + a[0] + ", '\\n')"
		}
		return a[0] + " = append(append(" + a[0] + ", " + a[1] + "...), '\\n')"
	})
	reg(ir.BuilderString, func(a []string) string { return "string(" + a[0] + ")" })

	// --- list ---
	reg("list.length", func(a []string) string { return "len(" + a[0] + ")" })

	// --- list (in-place mutations) ---
	// ListPush/ListRemove mutate the receiver slice in place and return it;
	// `append` reassigns the receiver, matching the mutates-receiver semantics
	// the checker and reactivity rely on. No import (append is a builtin).
	reg("list.push", func(a []string) string {
		return a[0] + " = append(" + a[0] + ", " + a[1] + ")"
	})
	// An out-of-range index leaves the list unchanged (lib/builtin/methods.sngl).
	// The index is bound once: it is an arbitrary expression and the guard
	// reads it three times.
	reg("list.remove", func(a []string) string {
		return "if __i := " + a[1] + "; __i >= 0 && __i < len(" + a[0] + ") { " +
			a[0] + " = append(" + a[0] + "[:__i], " + a[0] + "[__i+1:]...) }"
	})
	// slices.Insert panics outside [0, len]; the declaration leaves the list
	// unchanged there instead.
	regImp("list.insert", []string{"slices"}, func(a []string) string {
		return "if __i := " + a[1] + "; __i >= 0 && __i <= len(" + a[0] + ") { " +
			a[0] + " = slices.Insert(" + a[0] + ", __i, " + a[2] + ") }"
	})
	reg("list.clear", func(a []string) string { return a[0] + " = " + a[0] + "[:0]" })
	// Stable for both, as the declarations promise; sort.Slice is not.
	regImp("list.sort", []string{"cmp", "slices"}, func(a []string) string {
		return "slices.SortStableFunc(" + a[0] + ", cmp.Compare)"
	})
	// before is bound once, being an arbitrary expression the comparison
	// reads twice.
	regTyped("list.sortBy", []string{"slices"}, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		return "{ __before := " + a[1] + "; slices.SortStableFunc(" + a[0] + ", func(__a, __b " + goElem(pkg, ts[0]) + ") int { " +
			"if __before(__a, __b) { return -1 }; if __before(__b, __a) { return 1 }; return 0 }) }"
	})

	// --- int/float min, max, abs, clamp ---
	// Their SNGL bodies are correct but spell the answer as a ternary, which
	// Go has no expression form for; these are the reason the `usable` flag
	// distinguishes "a backend may substitute" from "a backend must".
	regVariadicMinMax("int.min", "min")
	regVariadicMinMax("int.max", "max")
	reg("int.abs", func(a []string) string {
		return "func(x int) int { if x < 0 { return -x }; return x }(" + a[0] + ")"
	})
	// max(lo, min(x, hi)): with a malformed range lo wins, which is what the
	// declaration documents and its own body computes.
	reg("int.clamp", func(a []string) string {
		return "max(" + a[1] + ", min(" + a[0] + ", " + a[2] + "))"
	})
	regVariadicMinMax("float.min", "min")
	regVariadicMinMax("float.max", "max")
	regImp("float.abs", []string{"math"}, func(a []string) string { return "math.Abs(" + a[0] + ")" })
	regImp("float.clamp", []string{"math"}, func(a []string) string {
		return "math.Max(" + a[1] + ", math.Min(" + a[0] + ", " + a[2] + "))"
	})

	// --- list and map ---
	// Go is statically typed, so these name the element type they build rather
	// than falling back to []any: a list[int] is emitted as []int, and an []any
	// result would not assign to it.
	// strings.Join needs []string, so it only spells a list[string]. Every
	// other element type goes through the platform's default conversion, which
	// is what the declaration promises and what fmt.Sprint is.
	regTypedImp("list.join", func(pkg *ir.Package, a []string, ts []*ir.Type) (string, []string) {
		if goElem(pkg, ts[0]) == "string" {
			return "strings.Join(" + a[0] + ", " + a[1] + ")", []string{"strings"}
		}
		return "func() string { __src := " + a[0] + "; __parts := make([]string, len(__src)); " +
			"for __i, __v := range __src { __parts[__i] = fmt.Sprint(__v) }; " +
			"return strings.Join(__parts, " + a[1] + ") }()", []string{"strings", "fmt"}
	})
	regImp("list.indexOf", []string{"slices"}, func(a []string) string { return "slices.Index(" + a[0] + ", " + a[1] + ")" })
	// A Go slice expression aliases its operand and panics out of range; slice
	// is documented to copy and to clamp both bounds to [0, length].
	regTyped("list.slice", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		el := goElem(pkg, ts[0])
		return "func() []" + el + " { __src := " + a[0] + "; __n := len(__src); " +
			"__lo, __hi := " + a[1] + ", " + a[2] + "; " +
			"if __lo < 0 { __lo = 0 }; if __lo > __n { __lo = __n }; " +
			"if __hi < 0 { __hi = 0 }; if __hi > __n { __hi = __n }; " +
			"if __hi < __lo { __hi = __lo }; " +
			"__out := make([]" + el + ", __hi-__lo); copy(__out, __src[__lo:__hi]); return __out }()"
	})
	regTyped("list.reverse", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		el := goElem(pkg, ts[0])
		return "func() []" + el + " { __src := " + a[0] + "; __out := make([]" + el + ", len(__src)); for __i, __v := range __src { __out[len(__src)-1-__i] = __v }; return __out }()"
	})
	regTyped("list.filter", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		el := goElem(pkg, ts[0])
		return "func() []" + el + " { var __out []" + el + "; for _, __item := range " + a[0] + " { if " + a[1] + "(__item) { __out = append(__out, __item) } }; return __out }()"
	})
	regTyped("list.map", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		// The result element type is the mapper's return type, not the source's.
		out := "any"
		if len(ts) > 1 && ts[1] != nil && ts[1].Sig != nil && ts[1].Sig.Return != nil {
			out = IRTypeToGo(pkg, ts[1].Sig.Return)
		}
		return "func() []" + out + " { __src := " + a[0] + "; __out := make([]" + out + ", len(__src)); for __i, __item := range __src { __out[__i] = " + a[1] + "(__item) }; return __out }()"
	})
	reg("map.length", func(a []string) string { return "len(" + a[0] + ")" })
	regTyped("map.keys", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		k := goKey(pkg, ts[0])
		return "func() []" + k + " { __m := " + a[0] + "; __ks := make([]" + k + ", 0, len(__m)); for __k := range __m { __ks = append(__ks, __k) }; return __ks }()"
	})
	regTyped("map.values", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		v := goVal(pkg, ts[0])
		return "func() []" + v + " { __m := " + a[0] + "; __vs := make([]" + v + ", 0, len(__m)); for _, __v := range __m { __vs = append(__vs, __v) }; return __vs }()"
	})
	reg("map.contains", func(a []string) string {
		return "func() bool { _, __ok := " + a[0] + "[" + a[1] + "]; return __ok }()"
	})
	// In place, as the receiver's own map: a store copies one (ValueCopy).
	// Removing an entry a range has yet to reach means it is not reached.
	reg("map.remove", func(a []string) string { return "delete(" + a[0] + ", " + a[1] + ")" })
	regTyped("map.get", nil, func(pkg *ir.Package, a []string, ts []*ir.Type) string {
		v := goVal(pkg, ts[0])
		if isZeroValue(v, a[2]) {
			return a[0] + "[" + a[1] + "]"
		}
		if v == "any" {
			return "snglMapGet[" + goKey(pkg, ts[0]) + ", any](" + strings.Join(a, ", ") + ")"
		}
		return "snglMapGet(" + strings.Join(a, ", ") + ")"
	})

	// --- seq (sngl:seq) ---
	// A sequence in a loop head becomes the host's counting loop and never
	// reaches here (GoIRContext.ForHead). Everywhere else it is the pull
	// sequence iter[int] is spelled as, built by the snglSeq helper the
	// package emits (HelperSet.NeedSeq) -- so holding or passing one still
	// counts rather than building a slice, and reads as a call rather than a
	// closure written out at each site.
	seq := func(a, b, step string) string {
		return "snglSeq(" + a + ", " + b + ", " + step + ")"
	}
	reg("seq.count", func(a []string) string { return seq("0", a[0], "1") })
	reg("seq.range", func(a []string) string { return seq(a[0], a[1], "1") })
	reg("seq.step", func(a []string) string { return seq(a[0], a[1], a[2]) })

	regImp("i18n.exactly", []string{SnglI18nImportPath}, func(a []string) string {
		return "i18n.Exactly(" + a[0] + ")"
	})

	// --- color ---
	regImp("color.hex", []string{"duckfam.us/sngl/pkg/go/snglcolor"}, func(a []string) string { return "snglcolor.Hex(" + a[0] + ")" })

	// --- File ---
	// Alert.* is deliberately absent: GoIRContext.evalAlertCall owns it, so a
	// platform can replace it (gtk4 writes to os.Stderr) and the default
	// appends to m.toasts. An emitter here would win over both — the platform
	// would keep declaring the "os" import for a call that no longer used it.
	reg("File.pick", func(a []string) string { return `""` })
	reg("File.pickFolder", func(a []string) string { return `""` })

	// --- intl (locale-aware formatting) ---
	// Each maps to the same-named entry point in the Go i18n runtime; the
	// locale is already the leading argument by the time a call gets here.
	for id, goName := range map[string]string{
		"i18n._defaultLocale": "DefaultLocale", "i18n._format": "Format",
		"i18n._numberInt": "NumberInt", "i18n._numberFloat": "NumberFloat", "i18n._date": "Date",
		"i18n._time": "Time", "i18n._dateTime": "Datetime", "i18n._select": "Select",
		"i18n._plural": "Plural", "i18n._selectOrdinal": "Selectordinal",
	} {
		call := "i18n." + goName
		regImp(id, []string{SnglI18nImportPath}, func(a []string) string {
			return call + "(" + strings.Join(a, ", ") + ")"
		})
	}
	regImp("i18n._translate", []string{SnglI18nImportPath}, func(a []string) string {
		return translateCall(a[0], a[1], a[2], a[3])
	})

	// --- i18n entry points ---
	// Dispatched by id: a package function carries no receiver, so the
	// qualified name these were matched by is not there after lowering.
	for _, name := range []string{"defaultLocale", "tr", "trInline", "format", "numberInt", "numberFloat", "date", "time", "datetime", "select", "plural", "selectordinal"} {
		id := "i18n." + name
		qual := id
		regImp(id, []string{SnglI18nImportPath}, func(a []string) string {
			return goBuiltinMethodFromArgs(qual, a)
		})
	}

	// --- sngl:store/settings, over the place the program's main opened ---
	for id, goName := range map[string]string{
		"settings._read": "Read", "settings._write": "Write",
	} {
		call := "snglsettings." + goName
		regImp(id, []string{SettingsImportPath}, func(a []string) string {
			return call + "(" + strings.Join(a, ", ") + ")"
		})
	}

	// --- sngl:store/secret, over the OS keyring directly ---
	//
	// The service name is store._app folded to a literal, so the keyring call
	// needs no runtime state and no wrapper package. A test build never reaches
	// these: store._ephemeral folds its guard away first.
	keyringImps := []string{KeyringImportPath, "errors"}
	regImp("secret._available", keyringImps, func(a []string) string {
		return "func() bool { _, err := keyring.Get(" + a[0] + ", " + strconv.Quote(secretProbeKey) +
			"); return err == nil || errors.Is(err, keyring.ErrNotFound) }()"
	})
	regImp("secret._load", keyringImps, func(a []string) string {
		return "func() string { v, err := keyring.Get(" + a[0] + ", " + a[1] +
			"); if err != nil { return \"\" }; return v }()"
	})
	regImp("secret._save", []string{KeyringImportPath}, func(a []string) string {
		return "func() { _ = keyring.Set(" + a[0] + ", " + a[1] + ", " + a[2] + ") }()"
	})
	regImp("secret._forget", []string{KeyringImportPath}, func(a []string) string {
		return "func() { _ = keyring.Delete(" + a[0] + ", " + a[1] + ") }()"
	})

	// --- html placement directives (GitLab #27) ---
	// html.frontend(v)/html.backend(v) are identity directives consumed by the
	// html platform's placement analysis; for any non-html target they emit as
	// just the translated argument (pass-through).
	reg("html.frontend", func(a []string) string { return a[0] })
	reg("html.backend", func(a []string) string { return a[0] })
}

// regTyped registers an emitter that needs its arguments' types, not only
// their emitted text. Go names every type it builds, so a list or map helper
// has to spell the element type out.
func regTyped(id string, imports []string, fn func(pkg *ir.Package, a []string, ts []*ir.Type) string) {
	codegen.RegisterIntrinsic(langGo, id, func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		a := make([]string, len(args))
		ts := make([]*ir.Type, len(args))
		for i, e := range args {
			a[i] = tr(e)
			if e != nil {
				ts[i] = e.ExprType()
			}
		}
		return fn(pkg, a, ts), imports
	})
}

// regTypedImp registers an emitter whose imports depend on the argument types
// it was given, so a form that only some element types take does not declare an
// import the others would leave unused.
func regTypedImp(id string, fn func(pkg *ir.Package, a []string, ts []*ir.Type) (string, []string)) {
	codegen.RegisterIntrinsic(langGo, id, func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		a := make([]string, len(args))
		ts := make([]*ir.Type, len(args))
		for i, e := range args {
			a[i] = tr(e)
			if e != nil {
				ts[i] = e.ExprType()
			}
		}
		return fn(pkg, a, ts)
	})
}

// goElem, goKey and goVal name a container's parts in Go. An unresolved type
// degrades to any rather than emitting nothing: the result still compiles when
// the surrounding context is itself dynamic.
func goElem(pkg *ir.Package, t *ir.Type) string {
	if t == nil || len(t.Elems) < 1 {
		return "any"
	}
	return IRTypeToGo(pkg, t.Elems[0])
}

func goKey(pkg *ir.Package, t *ir.Type) string { return goElem(pkg, t) }

func goVal(pkg *ir.Package, t *ir.Type) string {
	if t == nil || len(t.Elems) < 2 {
		return "any"
	}
	return IRTypeToGo(pkg, t.Elems[1])
}

// regImp registers an emitter that declares the given Go import paths.
func regImp(id string, imports []string, fn func(a []string) string) {
	codegen.RegisterIntrinsic(langGo, id, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		a := make([]string, len(args))
		for i, e := range args {
			a[i] = tr(e)
		}
		return fn(a), imports
	})
}

// regVariadicMinMax emits `min(a, rest...)` and its max twin as Go's builtin,
// which takes any number of arguments of one ordered type -- float NaN
// included, as math.Min did. A rest that is not a literal list folds over the
// slice instead, since the builtin takes no slice.
func regVariadicMinMax(id, builtin string) {
	codegen.RegisterIntrinsic(langGo, id, func(pkg *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		if parts, ok := codegen.VariadicArgs(args, tr); ok {
			return builtin + "(" + strings.Join(parts, ", ") + ")", nil
		}
		t := IRTypeToGo(pkg, args[0].ExprType())
		return "func(__m " + t + ", __xs []" + t + ") " + t + " { for _, __x := range __xs { __m = " + builtin + "(__m, __x) }; return __m }(" +
			tr(args[0]) + ", " + tr(codegen.VariadicRest(args[1])) + ")", nil
	})
}

// isZeroValue reports whether value, as written, is what Go gives a missing
// key of a map of typ. An empty list or map is not: the zero of one is nil.
func isZeroValue(typ, value string) bool {
	switch {
	case value == "nil":
		return true
	case strings.HasPrefix(typ, "[]"), strings.HasPrefix(typ, "map["):
		return false
	}
	switch typ {
	case "any":
		return false
	case "string":
		return value == `""`
	case "bool":
		return value == "false"
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64":
		return value == "0" || value == "0.0"
	}
	return value == typ+"{}" || value == "*new("+typ+")"
}
