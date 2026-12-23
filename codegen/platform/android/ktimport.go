package android

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/buildhost"
	"duckfam.us/sngl/internal/gencache"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/internal/ktmeta"
	"duckfam.us/sngl/ir"
)

// The kotlin: scheme (lib/x/scheme/kotlin) is SNGL; compiling Kotlin is not.
// Its handler reads the file through the project and hands the text here,
// which compiles it with the native kotlinc the android build fetches,
// reads the declarations kotlinc wrote (ktmeta) and answers the SNGL that
// binds them. No JVM runs.
func init() {
	buildhost.RegisterIntrinsic("kotlin.generate", kotlinGenerateIntrinsic)
	gencache.RegisterSetting(kotlincSetting, func() string {
		// What kotlinc declares is the same whichever build of it ran.
		return Config{}.withDefaults().combo().Kotlin
	})
}

// kotlincSetting is what a kotlin: import's output records beside the file:
// the compiler that read it, so a stored package is written again when the
// toolchain changes and not only when the file does.
const kotlincSetting = "android.kotlinc"

// kotlinGenerateIntrinsic answers kotlin.generate(text, from): a
// `kotlin.Package` holding the file to write, its source and the notes the
// import gives.
func kotlinGenerateIntrinsic(rec *buildhost.Recorder, call *ir.Call, args []any) (any, error) {
	text, _ := args[0].(string)
	from, _ := args[1].(string)
	def, ret, err := buildhost.ReturnStruct(call, "kotlin.generate")
	if err != nil {
		return nil, err
	}
	decls, err := compileKotlin(text, path.Base(from))
	if err != nil {
		return nil, fmt.Errorf("kotlin:%s: %w", from, err)
	}
	if setting, err := gencache.Setting(kotlincSetting); err == nil && rec != nil {
		rec.Add(setting)
	}
	src, notes := kotlinBindings(decls, from)
	anyNotes := make([]any, len(notes))
	for i, n := range notes {
		anyNotes[i] = n
	}
	pkg := interp.NewStruct(def, ret)
	pkg.Set("file", strings.TrimSuffix(path.Base(from), ".kt")+".sngl")
	pkg.Set("source", src)
	pkg.Set("notes", anyNotes)
	return pkg, nil
}

// ToolRecords answers a tool's run from a record of an earlier one whose
// inputs, the files under dir and args, were these (testlaunch.Records).
type ToolRecords interface {
	AnswerTool(key, dir string, args []string, run func() (string, error)) (string, error)
}

// KotlincRecords, when set, answers the kotlinc a kotlin: import runs. A test
// harness sets it: kotlinc is a toolchain like the ones a script's build
// runs, so CI replays what a run on a host with it recorded rather than
// fetching and running it.
var KotlincRecords ToolRecords

// compileKotlin compiles one Kotlin file, against the Android platform and
// the Kotlin and Compose libraries the app builds with, and reads what it
// declares.
func compileKotlin(text, name string) ([]ktmeta.Decl, error) {
	dir, release, err := codegen.WorkDir("kotlin")
	if err != nil {
		return nil, err
	}
	defer release()
	srcDir := filepath.Join(dir, "src")
	if err := os.Mkdir(srcDir, 0o755); err != nil {
		return nil, err
	}
	src := filepath.Join(srcDir, name)
	if err := os.WriteFile(src, []byte(text), 0o644); err != nil {
		return nil, err
	}
	kotlin := Config{}.withDefaults().combo().Kotlin
	run := func() (string, error) {
		decls, err := runKotlinc(src, name, filepath.Join(dir, "classes"))
		if err != nil {
			return "", err
		}
		out, err := json.Marshal(decls)
		return string(out), err
	}
	var out string
	if KotlincRecords != nil {
		out, err = KotlincRecords.AnswerTool("kotlinc", srcDir, []string{kotlin}, run)
	} else {
		out, err = run()
	}
	if err != nil {
		return nil, err
	}
	var decls []ktmeta.Decl
	if err := json.Unmarshal([]byte(out), &decls); err != nil {
		return nil, fmt.Errorf("kotlinc's declarations: %w", err)
	}
	return decls, nil
}

// runKotlinc compiles src into classes and reads what it declares.
func runKotlinc(src, name, classes string) ([]ktmeta.Decl, error) {
	tc, err := resolveToolchain(Config{}.withDefaults().combo(), false, nil, !useNative())
	if err != nil {
		return nil, fmt.Errorf("resolving the Kotlin compiler: %w", err)
	}
	args := []string{"-cp", tc.classpath(), "-d", classes, "-no-reflect", "-no-stdlib"}
	args = append(args, tc.kotlincFlags...)
	args = append(args, src)
	cmd := exec.Command(tc.Kotlinc, args...)
	cmd.Dir = filepath.Dir(src)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("kotlinc: %w\n%s", err, strings.ReplaceAll(string(out), src, name))
	}
	return ktmeta.Read(os.DirFS(classes))
}

// kotlinBindings is the SNGL declaring decls, read from the Kotlin file
// from, and what it left out.
func kotlinBindings(decls []ktmeta.Decl, from string) (string, []string) {
	b := &ktBindingWriter{from: from}
	var body strings.Builder
	// A file's functions first, then each class: the order kotlinc's files
	// sort in puts a facade (`…Kt`) anywhere.
	slices.SortStableFunc(decls, func(a, c ktmeta.Decl) int {
		return boolOrder(a.Kind != ktmeta.File) - boolOrder(c.Kind != ktmeta.File)
	})
	known := map[string]string{}
	for _, d := range decls {
		if d.Kind != ktmeta.File {
			known[d.FQName] = simpleName(d.FQName)
		}
	}
	b.known = known
	for _, d := range decls {
		b.decl(&body, d)
	}
	var head strings.Builder
	fmt.Fprintf(&head, "// Code generated by the kotlin: scheme from %s; DO NOT EDIT.\n\n", from)
	if b.usesAndroid {
		head.WriteString("import android \"sngl:platform/android\"\n")
	}
	head.WriteString("import kt \"sngl:language/kotlin\"\n")
	return head.String() + body.String(), b.notes
}

func boolOrder(b bool) int {
	if b {
		return 1
	}
	return 0
}

type ktBindingWriter struct {
	from        string
	known       map[string]string // a class the file declares, by internal name
	usesAndroid bool
	notes       []string
}

func (b *ktBindingWriter) note(format string, args ...any) {
	b.notes = append(b.notes, fmt.Sprintf(format, args...))
}

func (b *ktBindingWriter) marks(w *strings.Builder, native string) {
	fmt.Fprintf(w, "\n#[kt.source(%q)]\n#[kt.native(%s)]\n", b.from, native)
}

func (b *ktBindingWriter) decl(w *strings.Builder, d ktmeta.Decl) {
	fq := dotted(d.FQName)
	if d.Kind == ktmeta.File {
		pkg := fq[:max(strings.LastIndexByte(fq, '.'), 0)]
		for _, f := range d.Funcs {
			b.fn(w, "", f, fmt.Sprintf("%q", pkg+"."+f.Name), f.Name)
		}
		return
	}
	name := simpleName(d.FQName)
	b.marks(w, fmt.Sprintf("%q", fq))
	fmt.Fprintf(w, "struct %s {}\n", name)
	if d.Kind == ktmeta.Class {
		for i, c := range d.Ctors {
			if i > 0 {
				b.note("%s: a second constructor is left out", name)
				break
			}
			c.Result = ktmeta.Type{Class: d.FQName}
			b.fn(w, name, c, fmt.Sprintf("%q", fq), "create")
		}
	}
	for _, f := range d.Funcs {
		if d.Kind == ktmeta.Object {
			b.fn(w, name, f, fmt.Sprintf("%q", fq+"."+f.Name), f.Name)
		} else {
			b.fn(w, name, f, fmt.Sprintf("%q, \"\", method", f.Name), f.Name)
		}
	}
	for _, p := range d.Props {
		b.note("%s.%s: a property is left out", name, p.Name)
	}
}

// fn writes one function, on recv where it is not "", or a note saying why
// it is left out.
func (b *ktBindingWriter) fn(w *strings.Builder, recv string, f ktmeta.Func, native, name string) {
	label := name
	if recv != "" {
		label = recv + "." + name
	}
	if f.Suspend {
		b.note("%s: a suspend function is left out", label)
		return
	}
	var params []string
	for _, p := range f.Params {
		t, ok := b.typ(p.Type)
		if !ok {
			b.note("%s: %s's type %s has no SNGL name", label, p.Name, dotted(p.Type.Class))
			return
		}
		params = append(params, p.Name+" "+t)
	}
	result := ""
	if f.Result.Class != "" && f.Result.Class != "kotlin/Unit" {
		t, ok := b.typ(f.Result)
		if !ok {
			b.note("%s: its result's type %s has no SNGL name", label, dotted(f.Result.Class))
			return
		}
		result = " " + t
	}
	for _, p := range f.Params {
		if p.HasDefault {
			b.note("%s: %s has a default, which a call from SNGL always passes", label, p.Name)
		}
	}
	b.marks(w, native)
	fmt.Fprintf(w, "func %s(%s)%s\n", label, strings.Join(params, ", "), result)
}

// ktScalars are the Kotlin types SNGL holds at their width.
var ktScalars = map[string]string{
	"kotlin/String":  "string",
	"kotlin/Boolean": "bool",
	"kotlin/Int":     "int",
	"kotlin/Long":    "int64",
	"kotlin/Short":   "int16",
	"kotlin/Byte":    "int8",
	"kotlin/Double":  "float",
	"kotlin/Float":   "float32",
}

// typ is t's SNGL spelling, if it has one.
func (b *ktBindingWriter) typ(t ktmeta.Type) (string, bool) {
	var s string
	switch {
	case ktScalars[t.Class] != "":
		s = ktScalars[t.Class]
	case t.Class == "kotlin/collections/List" && len(t.Args) == 1:
		e, ok := b.typ(t.Args[0])
		if !ok {
			return "", false
		}
		s = "list[" + e + "]"
	case t.Class == "android/content/Context":
		b.usesAndroid = true
		s = "android.Context"
	case b.known[t.Class] != "":
		s = b.known[t.Class]
	default:
		return "", false
	}
	if t.Nullable {
		s = "option[" + s + "]"
	}
	return s, true
}

// dotted is an internal class name as Kotlin spells it.
func dotted(internal string) string { return strings.ReplaceAll(internal, "/", ".") }

// simpleName is a class's name without its package.
func simpleName(internal string) string {
	return strings.ReplaceAll(path.Base(internal), ".", "_")
}
