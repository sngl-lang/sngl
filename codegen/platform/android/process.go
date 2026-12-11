package android

import (
	"fmt"
	"io"
	"strings"

	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// On android the application is the process: Android starts one for an
// activity, a service or a worker alike, and ends it without notice. So the
// program's state is not MainScreen's -- an activity comes and goes, and a
// service has none -- but SnglProcess's, made once when the process starts.
// SnglApplication starts it before anything else in the process runs, and an
// activity starts it too, which is a no-op past the first, so a host that
// names an Application of its own still shows the screen.

// i18nRuntime is the class the i18n runtime file declares.
const i18nRuntime = "us.duckfam.git.jonathan.sngl.i18n.I18n"

// writeProcessKt writes the SnglProcess object into MainScreen.kt's body:
// the runtimes the build wrote, opened with the application's context, then
// the page's state. noHost says a host class's method hands a func the
// activity context's default, which the program's own reads may not.
func writeProcessKt(b *strings.Builder, kc *kotlin.KtIRContext, cfg Config, mounts string, noHost bool) {
	ctxType := kc.Name("android.content.Context")
	b.WriteString("object SnglProcess {\n")
	fmt.Fprintf(b, "    lateinit var context: %s\n", ctxType)
	b.WriteString("    lateinit var state: MainScreenState\n\n")
	if callsNative(kc.Ctx.Pkg, appContextNative) {
		fmt.Fprintf(b, "    fun appContext(): %s = context\n\n", ctxType)
	}
	switch {
	case testHosted(cfg, kc.Ctx.Pkg):
		// A test shows the window in an activity of its own and starts no
		// other, so that one hosts whatever the test runs: its setup sets
		// testHost, as it sets context.
		fmt.Fprintf(b, "    var testHost: %s? = null\n", kc.Name(ktComponentActivity))
		fmt.Fprintf(b, "    val noHost: %s get() = testHost ?: throw IllegalStateException(%q)\n\n", kc.Name(ktComponentActivity), noHostMessage)
	case noHost || readsNative(kc.Ctx.Pkg, noHostNative):
		fmt.Fprintf(b, "    val noHost: %s get() = throw IllegalStateException(%q)\n\n", kc.Name(ktComponentActivity), noHostMessage)
	}
	fmt.Fprintf(b, "    fun start(context: %s) {\n", ctxType)
	b.WriteString("        if (::state.isInitialized) return\n")
	b.WriteString("        this.context = context.applicationContext\n")
	if cfg.i18n {
		fmt.Fprintf(b, "        %s.init(this.context)\n", kc.Name(i18nRuntime))
	}
	if cfg.assets {
		b.WriteString("        SnglAssets.init(this.context)\n")
	}
	if cfg.settings {
		b.WriteString("        SnglSettings.init(this.context)\n")
	}
	if cfg.secret {
		b.WriteString("        SnglSecret.init(this.context)\n")
	}
	if cfg.sql {
		b.WriteString("        SnglSql.init(this.context)\n")
	}
	b.WriteString("        state = MainScreenState()\n")
	b.WriteString(mounts)
	b.WriteString("    }\n\n")
	fmt.Fprintf(b, "    fun started(context: %s): MainScreenState {\n", ctxType)
	b.WriteString("        start(context)\n")
	b.WriteString("        return state\n")
	b.WriteString("    }\n")
	b.WriteString("}\n\n")
}

// writeApplicationKt writes SnglApplication, which the manifest names: it
// starts the process before any activity, service or worker in it runs.
func writeApplicationKt(w io.Writer, pkg string) {
	e := kotlinFile(w, pkg)
	e.RequireImport("android.app.Application")
	io.WriteString(e, `class SnglApplication : Application() {
    override fun onCreate() {
        super.onCreate()
        SnglProcess.start(this)
    }
}
`)
	e.Close()
}

// appContextNative is what sngl:platform/android's appContext names: the
// process's application Context, declared where the program reaches it.
const appContextNative = "SnglProcess.appContext"

// testHosted reports whether SnglProcess declares testHost: a test build
// whose program reads the activity context's default, which is every read of
// android.host a func makes under a test -- a test of components reaches no
// activity component, so nothing provides the context and the read is folded
// to the default (passUnprovidedContext). The Robolectric runner's setup
// assigns it where this says it is declared.
func testHosted(cfg Config, pkg *ir.Package) bool {
	return cfg.Test && readsNative(pkg, noHostNative)
}

// noHostNative is what sngl:platform/android's noHost names: the default of
// its `host` context, read where no activity provides one, which raises.
const noHostNative = "SnglProcess.noHost"

// noHostMessage is what a read of the activity raises with where no activity
// hosts the reader: the context as a program writes it, `android.host`.
const noHostMessage = "android.host: no activity hosts this"

// ktComponentActivity is the type of sngl:platform/android's `host` context,
// which SnglProcess.noHost is declared as.
const ktComponentActivity = "androidx.activity.ComponentActivity"

// readsNative reports whether pkg reads the Kotlin host value named name.
func readsNative(pkg *ir.Package, name string) bool {
	found := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if id, ok := n.(*ir.Ident); ok {
			if v, ok := id.Sym.In(pkg).(*ir.Var); ok && ir.IsHostValue(v) && v.Foreign.Scheme == "kotlin" && v.Foreign.Name == name {
				found = true
			}
		}
		return nil
	})
	return found
}

// callsNative reports whether pkg calls the Kotlin native named name.
func callsNative(pkg *ir.Package, name string) bool {
	found := false
	_ = ir.Walk(pkg, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && c.Func.In(pkg) != nil && c.Func.In(pkg).Foreign.Scheme == "kotlin" && c.Func.In(pkg).Foreign.Name == name {
			found = true
		}
		return nil
	})
	return found
}
