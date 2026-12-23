package kotlin

import (
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// langKt is this backend's registry key (matches LanguageIdentifier).
const langKt = "kotlin"

// init registers the Kotlin emitter for the intrinsics this backend implements
// by ID (see codegen.EmitIntrinsicCall). Only import-free intrinsics are
// registered here: the in-place list mutations map to MutableList.add /
// removeAt. Intrinsics whose native form needs an import flow through
// ktBuiltinMethodFromArgs until the emitter interface can declare imports.
func init() {
	// A record handed to the i18n runtime is the map it takes.
	codegen.RegisterRecordSpeller(langKt, func(keys, vals []string) string {
		parts := make([]string, len(keys))
		for i := range keys {
			parts[i] = keys[i] + " to " + vals[i]
		}
		return "mapOf(" + strings.Join(parts, ", ") + ")"
	})
	// Most emissions below are a Kotlin builtin (String members, MutableList
	// members) or fully qualified (java.lang.Math, auto-imported on the JVM)
	// and declare no imports; the i18n entry points need the runtime class.
	regImp := func(id string, imports []string, fn func(a []string) string) {
		codegen.RegisterIntrinsic(langKt, id, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
			a := make([]string, len(args))
			for i, e := range args {
				a[i] = tr(e)
			}
			return fn(a), imports
		})
	}
	reg := func(id string, fn func(a []string) string) { regImp(id, nil, fn) }

	// --- string ---
	// sngl:store/settings, over SnglSettings beside the screen (android). A test
	// build keeps values in memory instead (store._ephemeral folds true).
	reg("settings._read", func(a []string) string { return "SnglSettings.read(" + a[0] + ", " + a[1] + ")" })
	reg("settings._write", func(a []string) string { return "SnglSettings.write(" + a[0] + ", " + a[1] + ", " + a[2] + ")" })
	// sngl:store/secret, over SnglSecret (AndroidKeyStore) beside the screen.
	reg("secret._available", func(a []string) string { return "SnglSecret.available(" + a[0] + ")" })
	reg("secret._load", func(a []string) string { return "SnglSecret.load(" + a[0] + ", " + a[1] + ")" })
	reg("secret._save", func(a []string) string { return "SnglSecret.save(" + a[0] + ", " + a[1] + ", " + a[2] + ")" })
	reg("secret._forget", func(a []string) string { return "SnglSecret.forget(" + a[0] + ", " + a[1] + ")" })
	// int.parse and float.parse read the grammar snglparse (Go) and the
	// interpreter read: toIntOrNull takes any script's digits, and
	// toDoubleOrNull spaces, hex and a type suffix.
	reg("int.parse", func(a []string) string {
		base := "10"
		if len(a) > 1 {
			base = a[1]
		}
		return "run { val __ps = " + a[0] + "; val __pb = " + base + "; if (__pb !in 2..36 || !Regex(\"^[+-]?[0-9A-Za-z]+$\").matches(__ps)) null else __ps.toIntOrNull(__pb) }"
	})
	reg("option.or", func(a []string) string { return "(" + a[0] + " ?: " + a[1] + ")" })
	reg("float.parse", func(a []string) string {
		return "run { val __ps = " + a[0] + "; if (!Regex(\"^[+-]?(([0-9]+\\\\.?[0-9]*|\\\\.[0-9]+)([eE][+-]?[0-9]+)?|(?i:inf|infinity|nan))$\").matches(__ps)) null else when (__ps.lowercase().trimStart('+', '-')) { \"nan\" -> Double.NaN; \"inf\", \"infinity\" -> if (__ps.startsWith(\"-\")) Double.NEGATIVE_INFINITY else Double.POSITIVE_INFINITY; else -> __ps.toDouble().takeIf { it.isFinite() } } }"
	})

	reg("string.length", func(a []string) string { return a[0] + ".length" })
	reg("string.indexOf", func(a []string) string { return a[0] + ".indexOf(" + a[1] + ")" })
	// A bound past the string is held to it, where Kotlin's substring throws:
	// take and drop hold the upper one, and refuse a negative count.
	reg("string.substring", func(a []string) string {
		count := func(n string) string {
			if i, err := strconv.Atoi(n); err == nil {
				return strconv.Itoa(max(i, 0))
			}
			return "maxOf(0, " + n + ")"
		}
		taken := a[0] + ".take(" + count(a[2]) + ")"
		if from := count(a[1]); from != "0" {
			taken += ".drop(" + from + ")"
		}
		return taken
	})
	// Character.toChars throws past U+10FFFF and answers a lone surrogate
	// half as it is: both are U+FFFD.
	reg("string.fromCodePoint", func(a []string) string {
		return "run { val __cp = " + a[0] + "; if (__cp >= 0 && __cp <= 0x10FFFF && (__cp < 0xD800 || __cp > 0xDFFF)) String(Character.toChars(__cp)) else \"\\uFFFD\" }"
	})
	reg("string.upper", func(a []string) string { return a[0] + ".uppercase()" })
	reg("string.lower", func(a []string) string { return a[0] + ".lowercase()" })
	reg("string.trim", func(a []string) string { return a[0] + ".trim()" })
	reg("string.replace", func(a []string) string { return a[0] + ".replace(" + a[1] + ", " + a[2] + ")" })
	// Kotlin's split answers `["", "a", "b", "c", ""]` for an empty separator
	// where Go and JavaScript both answer `["a", "b", "c"]`. A calculator
	// splitting its entry into characters got two blank cells it never asked
	// for, one of them shifting the whole readout along. The helper is the
	// one meaning, on every target.
	reg("string.split", func(a []string) string { return SplitFn + "(" + a[0] + ", " + a[1] + ")" })

	// --- sngl:time ---
	// Instant.toString writes RFC3339; OffsetDateTime reads it, because
	// Instant.parse refuses a string with no offset and a SNGL datetime
	// literal may be written without one. Z is supplied only where no offset
	// is there -- unconditionally makes `...+05:00` throw -- and `let` keeps
	// that to one evaluation of what may be any expression. Index tests rather
	// than a Regex: these land inside `derivedStateOf`, which re-runs on every
	// recomposition, and a Regex there is compiled per frame.
	local := func(x string) string {
		return "java.time.OffsetDateTime.parse(" + x +
			`.let { if (it.endsWith("Z") || it.length > 16 && (it[it.length - 6] == '+' || it[it.length - 6] == '-')) it else it + "Z" }).toInstant()`
	}
	reg("time.now", func(a []string) string { return "java.time.Instant.now().toString()" })
	reg("datetime.add", func(a []string) string {
		return local(a[0]) + ".plusMillis(" + a[1] + ").toString()"
	})
	reg("time.between", func(a []string) string {
		return "java.time.Duration.between(" + local(a[0]) + ", " + local(a[1]) + ").toMillis()"
	})

	// --- float math --- (java.lang.Math)
	reg("float.floor", func(a []string) string { return "Math.floor(" + a[0] + ")" })
	reg("float.ceil", func(a []string) string { return "Math.ceil(" + a[0] + ")" })
	// Math.round(Double) returns Long; float is Double.
	reg("float.round", func(a []string) string { return "Math.round(" + a[0] + ").toDouble()" })
	reg("math.sqrt", func(a []string) string { return "Math.sqrt(" + a[0] + ")" })
	reg("math.pow", func(a []string) string { return "Math.pow(" + a[0] + ", " + a[1] + ")" })
	reg("math.sin", func(a []string) string { return "Math.sin(" + a[0] + ")" })
	reg("math.cos", func(a []string) string { return "Math.cos(" + a[0] + ")" })
	reg("math.tan", func(a []string) string { return "Math.tan(" + a[0] + ")" })
	reg("math.asin", func(a []string) string { return "Math.asin(" + a[0] + ")" })
	reg("math.acos", func(a []string) string { return "Math.acos(" + a[0] + ")" })
	reg("math.atan", func(a []string) string { return "Math.atan(" + a[0] + ")" })
	reg("math.atan2", func(a []string) string { return "Math.atan2(" + a[0] + ", " + a[1] + ")" })

	// --- builder ---
	// A builder is a StringBuilder, added to in place. `line()` arrives with
	// no argument, since an intrinsic's defaults are not written into its
	// calls.
	reg(ir.BuilderAdd, func(a []string) string { return a[0] + ".append(" + a[1] + ")" })
	reg(ir.BuilderLine, func(a []string) string {
		if len(a) < 2 {
			return a[0] + ".append('\\n')"
		}
		return a[0] + ".append(" + a[1] + ").append('\\n')"
	})
	reg(ir.BuilderString, func(a []string) string { return a[0] + ".toString()" })

	// --- list (in-place mutations) ---
	reg("list.push", func(a []string) string { return a[0] + ".add(" + a[1] + ")" })
	// removeAt throws out of range; an out-of-range index is documented to
	// leave the list unchanged.
	reg("list.remove", func(a []string) string {
		return "run { val __l = " + a[0] + "; val __i = " + a[1] + "; " +
			"if (__i >= 0 && __i < __l.size) __l.removeAt(__i) }"
	})
	reg("list.insert", func(a []string) string {
		return "run { val __l = " + a[0] + "; val __i = " + a[1] + "; " +
			"if (__i >= 0 && __i <= __l.size) __l.add(__i, " + a[2] + ") }"
	})
	reg("list.clear", func(a []string) string { return a[0] + ".clear()" })
	// MutableList.sort and sortWith are stable, being java.util's.
	reg("list.sort", func(a []string) string { return a[0] + ".sort()" })
	reg("list.sortBy", func(a []string) string {
		return "run { val __before = " + a[1] + "; " + a[0] +
			".sortWith { __a, __b -> if (__before(__a, __b)) -1 else if (__before(__b, __a)) 1 else 0 } }"
	})

	// --- list and map (non-mutating) ---
	reg("list.length", func(a []string) string { return a[0] + ".size" })
	reg("list.indexOf", func(a []string) string { return a[0] + ".indexOf(" + a[1] + ")" })
	reg("list.join", func(a []string) string { return a[0] + ".joinToString(" + a[1] + ")" })
	reg("list.reverse", func(a []string) string { return a[0] + ".reversed()" })
	// subList returns a live view of the receiver and throws out of range;
	// slice is documented to copy and to clamp both bounds to [0, length].
	reg("list.slice", func(a []string) string {
		return "run { val __l = " + a[0] + "; val __n = __l.size; " +
			"val __lo = (" + a[1] + ").coerceIn(0, __n); " +
			"val __hi = (" + a[2] + ").coerceIn(0, __n); " +
			"__l.subList(__lo, maxOf(__lo, __hi)).toList() }"
	})
	reg("list.filter", func(a []string) string { return a[0] + ".filter(" + a[1] + ")" })
	reg("list.map", func(a []string) string { return a[0] + ".map(" + a[1] + ")" })
	reg("map.length", func(a []string) string { return a[0] + ".size" })
	// A new list, which a SNGL list local is free to push to or sort: mutable,
	// as a list literal a local holds is (LocalVarText).
	reg("map.keys", func(a []string) string { return a[0] + ".keys.toMutableList()" })
	reg("map.values", func(a []string) string { return a[0] + ".values.toMutableList()" })
	reg("map.contains", func(a []string) string { return a[0] + ".containsKey(" + a[1] + ")" })
	reg("map.get", func(a []string) string { return a[0] + ".getOrDefault(" + a[1] + ", " + a[2] + ")" })
	// A statement, which KtIRContext.mapRemove writes with the holder's path;
	// this is the spelling where the receiver is a plain var.
	reg("map.remove", func(a []string) string { return a[0] + " = " + a[0] + " - (" + a[1] + ")" })

	// --- numeric ---
	regVariadicMinMax("int.min", "min")
	regVariadicMinMax("int.max", "max")
	reg("int.abs", func(a []string) string { return "kotlin.math.abs(" + a[0] + ")" })
	// max(lo, min(x, hi)): with a malformed range lo wins, which is what the
	// declaration documents and its own body computes.
	// Not coerceIn, which throws when lo > hi rather than answering lo.
	reg("int.clamp", func(a []string) string {
		return "maxOf(" + a[1] + ", minOf(" + a[0] + ", " + a[2] + "))"
	})
	regVariadicMinMax("float.min", "min")
	regVariadicMinMax("float.max", "max")
	reg("float.abs", func(a []string) string { return "kotlin.math.abs(" + a[0] + ")" })
	reg("float.clamp", func(a []string) string {
		return "maxOf(" + a[1] + ", minOf(" + a[0] + ", " + a[2] + "))"
	})

	// --- seq (sngl:seq) ---
	// A sequence in a loop head becomes a range loop and never reaches here
	// (KtIRContext.ForHead). Everywhere else it is an IntProgression, which
	// is an Iterable that computes its elements rather than holding them --
	// so `.toList()` would be the one allocation this package exists to
	// avoid. A negative step counts down, and `downTo __b + 1` keeps the end
	// bound exclusive; a `by` of 0 yields nothing rather than spinning.
	seq := func(a, b, step string) string {
		return "run { val __a = " + a + "; val __b = " + b + "; val __s = " + step + "; " +
			"if (__s > 0) (__a until __b step __s) " +
			"else if (__s < 0) ((__a downTo __b + 1) step -__s) " +
			"else IntRange.EMPTY }"
	}
	reg("seq.count", func(a []string) string { return seq("0", a[0], "1") })
	reg("seq.range", func(a []string) string { return seq(a[0], a[1], "1") })
	reg("seq.step", func(a []string) string { return seq(a[0], a[1], a[2]) })

	reg("i18n.exactly", func(a []string) string { return `("=" + (` + a[0] + "))" })

	// --- i18n entry points ---
	// Dispatched by id: a package function carries no receiver, so the
	// qualified name these were matched by is not there after lowering.
	for _, name := range []string{"defaultLocale", "tr", "trInline", "format", "numberInt", "numberFloat", "date", "time", "datetime", "select", "plural", "selectordinal"} {
		id := "i18n." + name
		qual := id
		regImp(id, []string{SnglI18nKotlinPackage + ".I18n"}, func(a []string) string {
			return kotlinBuiltinMethodFromArgs(qual, a)
		})
	}

	// --- color ---
	// let keeps the operand from being evaluated three times, and
	// String.format takes no UByte.
	// The operand is the Color data class the android platform declares, not
	// a String — IRTypeToKt maps a color struct to String for an *annotation*
	// while values emit as Color(r=…, g=…, b=…, a=…), which is a discrepancy
	// of its own and the reason this looked like a String.
	reg("color.hex", func(a []string) string {
		return a[0] + `.let { if (it.a == 255.toUByte()) String.format("#%02x%02x%02x", it.r.toInt(), it.g.toInt(), it.b.toInt()) ` +
			`else String.format("#%02x%02x%02x%02x", it.r.toInt(), it.g.toInt(), it.b.toInt(), it.a.toInt()) }`
	})

	// --- Alert and File ---
	// Alert.* is an Android Toast. `context` is in scope because the android
	// backend gates `val context = LocalContext.current` on
	// CommonAnalysis.NeedsToast, and these calls sit inside @Composable
	// handler lambdas that capture it.
	reg("Alert.toast", func(a []string) string {
		return "Toast.makeText(context, " + a[0] + ", Toast.LENGTH_SHORT).show()"
	})
	longToast := func(a []string) string {
		return "Toast.makeText(context, " + a[0] + ", Toast.LENGTH_LONG).show()"
	}
	reg("Alert.info", longToast)
	reg("Alert.warn", longToast)
	reg("Alert.error", longToast)
	reg("Alert.confirm", func(a []string) string { return "true" })
	reg("File.pick", func(a []string) string { return `""` })
	reg("File.pickFolder", func(a []string) string { return `""` })

	// --- html placement directives (GitLab #27) ---
	// html.frontend(v)/html.backend(v) are identity directives consumed by the
	// html platform's placement analysis; for any non-html target they emit as
	// just the translated argument (pass-through).
	reg("html.frontend", func(a []string) string { return a[0] })
	reg("html.backend", func(a []string) string { return a[0] })

	// --- intl (locale-aware formatting) ---
	// Each maps to the same-named entry point in the kotlin i18n runtime; the
	// locale is already the leading argument by the time a call gets here.
	for id, name := range map[string]string{
		"i18n._date":          "date",
		"i18n._dateTime":      "datetime",
		"i18n._defaultLocale": "defaultLocale",
		"i18n._format":        "format",
		"i18n._numberFloat":   "numberFloat",
		"i18n._numberInt":     "numberInt",
		"i18n._plural":        "plural",
		"i18n._select":        "selectStr",
		"i18n._selectOrdinal": "selectordinal",
		"i18n._time":          "time",
		"i18n._translate":     "translate",
	} {
		call := "I18n." + name
		regImp(id, []string{SnglI18nKotlinPackage + ".I18n"}, func(a []string) string {
			return call + "(" + strings.Join(a, ", ") + ")"
		})
	}
}

// regVariadicMinMax emits `minOf(a, e1, e2)`, Kotlin's vararg form, when the
// rest is a literal list, and the list's own min or max over it and the first
// otherwise.
func regVariadicMinMax(id, fn string) {
	codegen.RegisterIntrinsic(langKt, id, func(_ *ir.Package, args []ir.Expr, tr func(ir.Expr) string) (string, []string) {
		if parts, ok := codegen.VariadicArgs(args, tr); ok {
			return fn + "Of(" + strings.Join(parts, ", ") + ")", nil
		}
		return "(listOf(" + tr(args[0]) + ") + " + tr(codegen.VariadicRest(args[1])) + ")." + fn + "()", nil
	})
}
