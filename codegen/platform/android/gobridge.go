package android

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// A `go:` import on android is reached through golib.aar, the module gomobile
// binds. Each Go function the program calls gets an exported wrapper there,
// taking its arguments and returning its result as JSON, and the Kotlin side
// gets an object named for the Go package -- a @Serializable data class per
// struct and a function per call -- so `store.Todo` and `store.Load()` are
// spelled in Kotlin as Go spells them. design/import-schemes.md has the rest.

// goBridge is what a program's `go:` imports put into golib and MainScreen.kt.
type goBridge struct {
	pkgs []*bridgePkg
}

// bridgePkg is one imported Go package.
type bridgePkg struct {
	name    string // the Go package name, which Foreign.Name qualifies with
	path    string // its import path
	structs []*ir.StructDef
	funcs   []*ir.Func // the ones the program calls, by name
}

//go:embed golibrt/bridge.go
var golibRuntime string

// collectGoBridge finds the Go functions pkg calls through a `go:` import, and
// refuses one whose signature the bridge cannot carry. Nil when there are none.
func collectGoBridge(pkg *ir.Package) (*goBridge, error) {
	imps := codegen.GoImports(pkg)
	if len(imps) == 0 {
		return nil, nil
	}
	byPath := map[string]*bridgePkg{}
	b := &goBridge{}
	for _, imp := range imps {
		path := imp.Native.ImportPath
		if byPath[path] != nil {
			continue
		}
		bp := &bridgePkg{path: path, structs: imp.Native.Structs}
		byPath[path] = bp
		b.pkgs = append(b.pkgs, bp)
	}
	called := map[*ir.Func]bool{}
	var errs []string
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch n := n.(type) {
		case *ir.Call:
			if !codegen.IsGoImported(pkg, n.Func) || called[n.Func] {
				return nil
			}
			called[n.Func] = true
			if why := unbridgeable(n.Func); why != "" {
				errs = append(errs, fmt.Sprintf("%s%s %s", callAt(n), n.Func.Foreign.Name, why))
				return nil
			}
			bp := byPath[n.Func.Foreign.Path]
			bp.funcs = append(bp.funcs, n.Func)
		case *ir.Ident:
			if v, ok := n.Sym.(*ir.Var); ok && v.Foreign.Name != "" && v.Foreign.Scheme == "" && byPath[v.Foreign.Path] != nil {
				errs = append(errs, fmt.Sprintf("%s%s is a Go variable, which android cannot reach: wrap it in a function", identAt(n), v.Foreign.Name))
			}
		}
		return nil
	})
	if len(errs) > 0 {
		slices.Sort(errs)
		errs = slices.Compact(errs)
		return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	names := map[string]string{}
	for _, bp := range b.pkgs {
		for _, fn := range bp.funcs {
			bp.name, _, _ = strings.Cut(fn.Foreign.Name, ".")
		}
		if bp.name == "" {
			// Nothing called: its structs may still be named, so they are
			// declared, under the name its types are spelled with.
			for _, sd := range bp.structs {
				bp.name, _, _ = strings.Cut(sd.Foreign.Name, ".")
			}
		}
		if bp.name == "" {
			continue
		}
		if prev, ok := names[bp.name]; ok {
			return nil, fmt.Errorf("go:%s and go:%s are both package %s, which android declares one Kotlin object for", prev, bp.path, bp.name)
		}
		names[bp.name] = bp.path
		slices.SortFunc(bp.funcs, func(a, b *ir.Func) int { return strings.Compare(a.Name, b.Name) })
	}
	return b, nil
}

// unbridgeable says why fn's signature cannot cross to Kotlin, or "".
func unbridgeable(fn *ir.Func) string {
	if fn.Foreign.Unusable != "" {
		return fn.Foreign.Unusable
	}
	for _, p := range fn.Params {
		if why := carried(p.Type, map[*ir.StructDef]bool{}); why != "" {
			return fmt.Sprintf("takes %s, which android's go: bridge cannot carry: %s", typeString(p.Type), why)
		}
	}
	if fn.Return != nil && fn.Return.Kind != ir.TypeVoid {
		if why := carried(fn.Return, map[*ir.StructDef]bool{}); why != "" {
			return fmt.Sprintf("returns %s, which android's go: bridge cannot carry: %s", typeString(fn.Return), why)
		}
	}
	return ""
}

// carried says why a value of type t cannot be written as JSON on one side
// and read on the other, or "". The Go importer maps a Go type to these and to
// datetime and duration, which kotlinx.serialization has no format for that
// Go's encoding agrees with.
func carried(t *ir.Type, seen map[*ir.StructDef]bool) string {
	if t == nil {
		return "no type"
	}
	switch t.Kind {
	case ir.TypeString, ir.TypeBool, ir.TypeInt, ir.TypeFloat:
		return ""
	case ir.TypeList:
		if len(t.Elems) != 1 {
			return bridgeCarries
		}
		return carried(t.Elems[0], seen)
	case ir.TypeStruct:
		sd, ok := t.Decl.(*ir.StructDef)
		if !ok || sd.Foreign.Name == "" || sd.Foreign.Marked {
			return bridgeCarries
		}
		if seen[sd] {
			return ""
		}
		seen[sd] = true
		for _, f := range sd.Fields {
			if f.Foreign.Unusable != "" {
				return f.Foreign.Unusable
			}
			if why := carried(f.Type, seen); why != "" {
				return fmt.Sprintf("field %s: %s", f.Name, why)
			}
		}
		return ""
	}
	return bridgeCarries
}

const bridgeCarries = "it carries strings, bools, ints, floats, and lists and Go structs of them"

func typeString(t *ir.Type) string {
	if t == nil {
		return "nothing"
	}
	return t.String()
}

// bridgeName is the golib function a Go function is reached through. gomobile
// lowers its first letter for Java.
func bridgeName(bp *bridgePkg, fn *ir.Func) string {
	return "Bridge" + exportName(bp.name) + exportName(fn.Name)
}

// goSource is golib/bridge.go: the runtime, and a wrapper per function.
func (b *goBridge) goSource() []byte {
	rt := golibRuntime
	// The package clause, and the doc comment above it, are golibrt's.
	if i := strings.Index(rt, "\npackage golibrt\n"); i >= 0 {
		rt = rt[i+len("\npackage golibrt\n"):]
	}
	imports, rest, _ := strings.Cut(rt, ")\n")
	var w strings.Builder
	w.WriteString("package golib\n")
	w.WriteString(imports)
	for _, bp := range b.pkgs {
		if len(bp.funcs) > 0 {
			fmt.Fprintf(&w, "\t%s %q\n", bp.name, bp.path)
		}
	}
	w.WriteString(")\n")
	w.WriteString(rest)
	for _, bp := range b.pkgs {
		for _, fn := range bp.funcs {
			fmt.Fprintf(&w, "\n// %s calls %s.\nfunc %s(args string) (string, error) {\n\treturn snglCall(%s, args)\n}\n",
				bridgeName(bp, fn), fn.Foreign.Name, bridgeName(bp, fn), fn.Foreign.Name)
		}
	}
	return []byte(w.String())
}

// golibGoMod is golib/go.mod. It requires the module the imported packages are in,
// at no version: the build replaces it with the directory the program was
// generated from (golib.Bind), which a generated file cannot know.
func golibGoMod(goVersion, hostModule string) []byte {
	var w strings.Builder
	fmt.Fprintf(&w, "module golib\n\ngo %s\n", goVersion)
	if hostModule != "" {
		fmt.Fprintf(&w, "\nrequire %s v0.0.0-00010101000000-000000000000\n", hostModule)
	}
	return []byte(w.String())
}

// kotlin is the objects MainScreen.kt declares for the imported packages.
func (b *goBridge) kotlin(kc *kotlin.KtIRContext) string {
	kc.RequireImport("kotlinx.serialization.Serializable")
	kc.RequireImport("kotlinx.serialization.SerialName")
	kc.RequireImport("kotlinx.serialization.decodeFromString")
	kc.RequireImport("kotlinx.serialization.json.Json")
	kc.RequireImport("kotlinx.serialization.json.JsonArray")
	kc.RequireImport("kotlinx.serialization.json.JsonElement")
	kc.RequireImport("kotlinx.serialization.json.encodeToJsonElement")
	var w strings.Builder
	w.WriteString(`private val snglGoJson = Json { ignoreUnknownKeys = true; coerceInputValues = true; encodeDefaults = true }

private fun snglGoArgs(vararg args: JsonElement): String = JsonArray(args.toList()).toString()

`)
	for _, bp := range b.pkgs {
		if bp.name == "" {
			continue
		}
		fmt.Fprintf(&w, "object %s {\n", bp.name)
		for _, sd := range bp.structs {
			_, simple, _ := strings.Cut(sd.Foreign.Name, ".")
			if carried(sd.SymType(), map[*ir.StructDef]bool{}) == "" {
				w.WriteString("    @Serializable\n")
			}
			fields := slices.DeleteFunc(slices.Clone(sd.Fields), func(f *ir.StructField) bool { return f.Foreign.Unusable != "" })
			if len(fields) == 0 {
				fmt.Fprintf(&w, "    class %s\n\n", simple)
				continue
			}
			fmt.Fprintf(&w, "    data class %s(\n", simple)
			for i, f := range fields {
				comma := ","
				if i == len(fields)-1 {
					comma = ""
				}
				fmt.Fprintf(&w, "        @SerialName(%q) var %s: %s = %s%s\n",
					f.Foreign.Name, kotlin.SafeIdent(f.Name), kotlin.IRTypeToKt(f.Type), kotlin.KtFieldZero(f.Type), comma)
			}
			w.WriteString("    )\n\n")
		}
		for _, fn := range bp.funcs {
			params := make([]string, len(fn.Params))
			args := make([]string, len(fn.Params))
			for i, p := range fn.Params {
				name := kotlin.SafeIdent(p.Name)
				params[i] = name + ": " + kotlin.IRTypeToKt(p.Type)
				args[i] = "snglGoJson.encodeToJsonElement<" + kotlin.IRTypeToKt(p.Type) + ">(" + name + ")"
			}
			call := fmt.Sprintf("golib.Golib.%s(snglGoArgs(%s))", lowerFirst(bridgeName(bp, fn)), strings.Join(args, ", "))
			if fn.Return == nil || fn.Return.Kind == ir.TypeVoid {
				fmt.Fprintf(&w, "    fun %s(%s) {\n        %s\n    }\n\n", fn.Name, strings.Join(params, ", "), call)
				continue
			}
			// Go writes null for a nil slice or pointer, which is the
			// zero value SNGL has no nil for.
			ret := kotlin.IRTypeToKt(fn.Return)
			fmt.Fprintf(&w, "    fun %s(%s): %s =\n        snglGoJson.decodeFromString<%s?>(%s) ?: %s\n\n",
				fn.Name, strings.Join(params, ", "), ret, ret, call, kotlin.KtFieldZero(fn.Return))
		}
		w.WriteString("}\n\n")
	}
	// Each member ends in a blank line; the last one's is the object's to
	// close.
	return strings.ReplaceAll(w.String(), "\n\n}\n", "\n}\n")
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// callAt and identAt are where the source wrote an expression, as a prefix
// for a diagnostic, or "" when it has no syntax: a lowering pass's call has
// none.
func callAt(n *ir.Call) string {
	if n.AST != nil {
		return posPrefix(n.AST.Pos)
	}
	return ""
}

func identAt(n *ir.Ident) string {
	switch {
	case n.AST != nil:
		return posPrefix(n.AST.Pos)
	case n.SelAST != nil:
		return posPrefix(n.SelAST.Pos)
	}
	return ""
}

func posPrefix(p ast.Pos) string {
	if p.IsValid() {
		return p.String() + ": "
	}
	return ""
}

// hasGoLib reports whether the build has a golib module to bind: the
// program's own functions under --lang go, or a bridge to its `go:` imports.
func (c Config) hasGoLib() bool {
	return c.GoLib || c.bridge != nil
}

// writeGoLib writes golib/bridge.go and golib/go.mod for the program's `go:`
// imports. Under --lang go golib.go, the program's own functions, is written
// beside them by emitGo, and go.mod is this one either way.
func (c *compilation) writeGoLib(req *codegen.Request, sink codegen.Sink) error {
	host := ""
	if c.cfg.bridge != nil {
		host = codegen.HostModulePath()
	}
	if err := writeAndroidFile(sink, "golib/go.mod", golibGoMod(c.cfg.GoVersion, host)); err != nil {
		return err
	}
	if c.cfg.bridge == nil {
		return nil
	}
	opts := codegen.FileOptions{Source: req.Source, Platform: "android", Maps: req.Maps}
	return writeAndroidSourceFile(sink, "golib/bridge.go", codegen.LookupLang("go"), opts, c.cfg.bridge.goSource())
}
