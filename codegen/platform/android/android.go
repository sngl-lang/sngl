package android

import (
	_ "embed"
	"fmt"
	"maps"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

//go:embed preview.css
var previewCSS string

func init() {
	codegen.RegisterNative("android", &Generator{})
}

// writeAndroidFile writes content to a named file in sink. Plain bytes;
// no source-file header. Used for manifests, go.mod, icon resources, etc.
func writeAndroidFile(sink codegen.Sink, name string, content []byte) error {
	w, err := sink.Create(name)
	if err != nil {
		return err
	}
	if _, err := w.Write(content); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

// writeAndroidSourceFile routes through the language's FileEmitter so the
// file gets a generated-by header, gofmt/source-map handling, and (when
// enabled) source-map sidecar emission.
func writeAndroidSourceFile(sink codegen.Sink, name string, lang codegen.LangTranslator, opts codegen.FileOptions, content []byte) error {
	opts.Name = name
	e := lang.NewFileEmitter(sink, opts)
	if _, err := e.Write(content); err != nil {
		e.Close()
		return err
	}
	return e.Close()
}

// writeOutputFile writes an OutputFile's content into sink using its name.
func writeOutputFile(sink codegen.Sink, f *codegen.OutputFile) error {
	return writeOutputFileAs(sink, f.Name, f)
}

// writeOutputFileAs writes an OutputFile's content into sink under an overridden name.
func writeOutputFileAs(sink codegen.Sink, name string, f *codegen.OutputFile) error {
	w, err := sink.Create(name)
	if err != nil {
		return err
	}
	_, werr := f.WriteTo(w)
	if cerr := w.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// Generator implements codegen.PlatformGenerator for Android (Jetpack Compose).
type Generator struct{}

func (g *Generator) PlatformIdentifier() string { return "android" }
func (g *Generator) Description() string {
	return "Android app. Emits Jetpack Compose; a `go:` import is bridged in through golib.aar."
}
func (g *Generator) SupportedLangs() []string { return []string{"kotlin"} }
func (g *Generator) PreviewCSS() string       { return previewCSS }

// RendersNative claims `#[kt.native]` components: a composable is called by the
// name the mark gives, under either language, since the screen is Kotlin.
func (g *Generator) RendersNative(scheme string) bool { return scheme == nativeScheme }

// Generate writes android platform output directly into sink. This is
// the sink-based path platforms migrate to during the codegen unification.
func (g *Generator) Generate(req *codegen.Request, sink codegen.Sink) error {
	// Agent-mode test build: both robolectric and device paths emit the
	// full Android Gradle Plugin scaffold (manifest,
	// app/build.gradle.kts, gradlew). The difference is the entry point:
	//   device: MainActivity.onCreate calls TestAgentBootstrap.start(this)
	//     when SNGL_AGENT_PORT is present on the launching intent. The
	//     launcher installs the APK and dials in over adb forward.
	//   robolectric: a JUnit @Test class (MainScreenAgentTest.kt) sits
	//     under app/src/test/kotlin and runs under :app:testDebugUnitTest.
	//     The JUnit body dials back to a driver-side listener using
	//     System.getProperty("sngl.agent.port").
	// Both paths reuse the same AGP build (compose deps resolve cleanly).
	c := &compilation{}
	m, err := c.BuildRenderModel(req, codegen.AnalyzeCommon(req.Pkg))
	if err != nil {
		return err
	}
	return c.EmitFromRender(m, req, sink)
}

// Generate is the legacy entry point; delegates to Generate via a
// MemSink and converts captured files back to the Response shape.
// compilation holds per-request build state flowing between
// BuildRenderModel and EmitFromRender.
type compilation struct {
	ctx  *codegen.CodegenCtx
	cfg  Config
	lang string
}

func (c *compilation) BuildRenderModel(req *codegen.Request, analysis *codegen.CommonAnalysis) (*codegen.RenderModel, error) {
	c.lang = req.Lang.LanguageIdentifier()
	if c.lang != "kotlin" {
		return nil, fmt.Errorf("android: unsupported lang %q", c.lang)
	}
	c.ctx = codegen.NewCodegenCtx(req, "android")
	cfg, err := (&Generator{}).configFromRequest(req)
	if err != nil {
		return nil, err
	}
	c.cfg = cfg
	if nav, _ := collectAndroidNav(c.ctx); nav != nil && len(nav.stacks) > 0 {
		c.cfg.Nav = true
	}
	bridge, err := collectGoBridge(req.Pkg)
	if err != nil {
		return nil, err
	}
	c.cfg.bridge = bridge
	if bridge != nil {
		c.cfg.goBound = boundGoPackages(req.Pkg)
	}
	c.cfg.GRPC = kotlin.UsesGRPC(req.Pkg)
	var stmts []ir.Stmt
	if main := c.ctx.RootDecl(); main != nil {
		stmts = main.Stmts
	}
	return c.ctx.BuildRender(stmts), nil
}

func (c *compilation) EmitFromRender(_ *codegen.RenderModel, req *codegen.Request, sink codegen.Sink) error {
	return c.emitKotlin(req, sink)
}

func (g *Generator) configFromRequest(req *codegen.Request) (Config, error) {
	var cfg Config
	if err := codegen.ApplyOptions(&cfg, req.Options); err != nil {
		return Config{}, fmt.Errorf("android: configFromRequest: %w", err)
	}
	cfg.theme = codegen.OptionString(req.Options, "theme")
	// A test is light whatever the program or the phone says: what it records
	// does not follow the phone, as a snapshot's does not.
	if codegen.OptionBool(req.Options, "test") {
		cfg.theme = "light"
	}
	return cfg.withDefaults(), nil
}

func (c *compilation) emitKotlin(req *codegen.Request, sink codegen.Sink) error {
	cfg := c.cfg
	cfg.settings = codegen.UsesSettings(req.Pkg)
	cfg.secret = codegen.UsesSecret(req.Pkg)
	cfg.sql = kotlin.UsesSQL(req.Pkg)
	ctx := c.ctx
	// In --opt test=true builds the Compose source needs a hoisted
	// MainScreenState class so generated tests can construct a state
	// instance, assert against its fields, and mutate from outside the
	// composition. CompileTestIR is the only difference between the
	// two emit paths.
	testMode := codegen.OptionBool(req.Options, "test")
	agentMode := codegen.OptionString(req.Options, "testMode") == "agent"
	deviceAgent := testMode && agentMode && cfg.TestRunner == "device"
	robolectricAgent := testMode && agentMode && cfg.TestRunner == "robolectric"

	// Agent-mode (both robolectric and device) needs the full AGP
	// scaffold so compose dependencies resolve cleanly. Robolectric
	// runs :app:testDebugUnitTest under JVM; device runs
	// :app:assembleDebug + adb. Force gradle-scaffold on regardless
	// of cfg.Main so the launcher has the project layout it expects.
	effectiveMain := cfg.Main
	if deviceAgent || robolectricAgent {
		effectiveMain = true
	}
	// The activity's class is the app's, not a host's to extend, wherever
	// the project is the build's own.
	cfg.Main = effectiveMain
	cfg.deviceAgent = deviceAgent
	usesI18n := hasI18nCalls(req.Pkg)
	// What SnglProcess opens: the runtimes this build writes.
	cfg.assets = usesAssets(req.Pkg)
	cfg.i18n = usesI18n && effectiveMain
	var (
		src     ktSource
		members map[string]string
		err     error
	)
	if testMode {
		src, members, err = compileTestIR(ctx, cfg)
	} else {
		src, err = compileIR(ctx, cfg)
	}
	if err != nil {
		return err
	}
	cfg.activities = src.activities
	cfg.application = src.application
	if err := checkLibraries(req.Pkg); err != nil {
		return err
	}
	if _, clash := services(req.Pkg); clash != "" {
		return ir.Decline("android", "service %q is declared twice, and differently", clash)
	}
	// What the manifest asks for beyond what the program reaches: the
	// on-device test agent listens on a loopback ServerSocket the host driver
	// adb-forwards a TCP port to.
	var agentPermissions []string
	if deviceAgent {
		agentPermissions = []string{internetPermission}
	}
	if cfg.bridge != nil {
		if err := c.writeGoLib(req, sink); err != nil {
			return err
		}
	}

	ktOpts := codegen.FileOptions{Source: req.Source, Platform: "android", Maps: req.Maps}

	if src.color {
		if err := emitColorRuntimeFile(sink, cfg); err != nil {
			return err
		}
	}

	if !effectiveMain {
		if err := checkResIDs(req.Pkg, cfg, nil); err != nil {
			return err
		}
		if err := src.write(sink, "MainScreen.kt", req.Lang, ktOpts); err != nil {
			return err
		}
		if err := emitBesideScreen(req, sink, "MainScreen.kt", cfg, "", ktBeside); err != nil {
			return err
		}
	} else if cfg.UseGradle() {
		pkgPath := pkgToPath(cfg.Package)
		if err := src.write(sink, "app/src/main/java/"+pkgPath+"/MainScreen.kt", req.Lang, ktOpts); err != nil {
			return err
		}
		if err := emitBesideScreen(req, sink, "app/src/main/java/"+pkgPath+"/MainScreen.kt", cfg, assetsDirFor(true), ktGradle); err != nil {
			return err
		}
		testAgentInc := ""
		if deviceAgent || robolectricAgent {
			p, err := findTestAgentPath()
			if err != nil {
				return fmt.Errorf("android: locate pkg/kotlin/testagent: %w", err)
			}
			if err := copyTestAgent(sink, p); err != nil {
				return err
			}
			testAgentInc = testAgentDir
		}
		// scaffoldTestMode sets app/build.gradle.kts's TestMode flag,
		// which adds junit+robolectric+compose-ui-test deps and a
		// testOptions block. Required for both agent-robolectric and
		// native-robolectric paths so :app:testDebugUnitTest can
		// compile + run the generated JUnit class. Device path skips
		// this since instrumented tests live in androidTest sourceset
		// with a different dep set.
		scaffoldTestMode := robolectricAgent || (testMode && cfg.TestRunner != "device")
		facts, err := reachedFacts(req.Pkg, cfg, agentPermissions...)
		if err != nil {
			return err
		}
		if err := checkResIDs(req.Pkg, cfg, facts.Files); err != nil {
			return err
		}
		for _, f := range scaffoldFiles(cfg, facts, testAgentInc, scaffoldTestMode) {
			if err := writeOutputFile(sink, f); err != nil {
				return err
			}
			// The Gradle project, the manifest and the theme:
			// what a build needs around the program rather than anything the
			// program said. A sink that files output for review takes the
			// digest of these and the text of the rest. The theme is the
			// program's where its `color` is the theme's primary.
			if strings.HasSuffix(f.Name, "/Theme.kt") && cfg.accent != "" || facts.wrote(strings.TrimPrefix(f.Name, "app/src/main/")) {
				continue
			}
			codegen.MarkBoilerplate(sink, f.Name)
		}
		iconRes, err := iconFiles(cfg)
		if err != nil {
			return err
		}
		for _, f := range iconRes {
			if err := writeOutputFileAs(sink, "app/src/main/"+f.Name, f); err != nil {
				return err
			}
		}
	} else {
		if err := src.write(sink, "MainScreen.kt", req.Lang, ktOpts); err != nil {
			return err
		}
		if err := emitBesideScreen(req, sink, "MainScreen.kt", cfg, assetsDirFor(false), ktFlat); err != nil {
			return err
		}
		if err := emitProjectLibs(sink, cfg, req.Pkg.Reached.Libraries); err != nil {
			return err
		}
		if err := emitProjectTools(sink, req.Pkg.Reached.Libraries); err != nil {
			return err
		}
		facts, err := reachedFacts(req.Pkg, cfg, agentPermissions...)
		if err != nil {
			return err
		}
		if err := checkResIDs(req.Pkg, cfg, facts.Files); err != nil {
			return err
		}
		for _, f := range directBuildFiles(cfg, facts) {
			if err := writeOutputFile(sink, f); err != nil {
				return err
			}
			// Boilerplate as the Gradle project's copies are.
			if f.Name == "Theme.kt" && cfg.accent != "" || facts.wrote(f.Name) {
				continue
			}
			codegen.MarkBoilerplate(sink, f.Name)
		}
		iconRes, err := iconFiles(cfg)
		if err != nil {
			return err
		}
		for _, f := range iconRes {
			if err := writeOutputFile(sink, f); err != nil {
				return err
			}
		}
	}

	// When i18n is in use, inject the Kotlin runtime and manifest. Gate on
	// effectiveMain (not cfg.Main) so the runtime lands in the gradle source
	// set whenever a full project is emitted — including agent/test builds
	// that force the scaffold on while cfg.Main is false.
	if usesI18n && effectiveMain {
		gradle := cfg.UseGradle()
		if err := emitI18nRuntimeFile(sink, gradle); err != nil {
			return err
		}
		if err := emitI18nManifestFile(sink, cfg, req.ProjectFS, assetsDirFor(gradle)); err != nil {
			return err
		}
	}

	// Test sources: native mode lands in the gradle test/androidTest
	// sourceset alongside MainScreen.kt; agent mode emits driver,
	// model accessor, and snapshot capture files for the launcher
	// to relocate.
	if testMode {
		if err := emitKotlinTestSources(req, sink, cfg, ktOpts, effectiveMain, members); err != nil {
			return err
		}
	}

	return nil
}

// emitBesideScreen writes what the platform ships beside MainScreen.kt,
// whose path is mainScreen: the composables and runtimes the program uses,
// and the Kotlin files it reaches, placed as layout says.
func emitBesideScreen(req *codegen.Request, sink codegen.Sink, mainScreen string, cfg Config, assetsDir string, layout ktSourceLayout) error {
	if err := emitShippedComposables(req, sink, mainScreen, cfg.Package); err != nil {
		return err
	}
	if err := emitCodecFile(req, sink, mainScreen, cfg.Package); err != nil {
		return err
	}
	if err := emitAssetsFile(req, sink, mainScreen, cfg.Package, assetsDir); err != nil {
		return err
	}
	if err := emitSettingsFile(req, sink, mainScreen, cfg.Package); err != nil {
		return err
	}
	if err := emitSecretFile(req, sink, mainScreen, cfg.Package); err != nil {
		return err
	}
	if err := emitGoBridgeFile(sink, &cfg, mainScreen, layout); err != nil {
		return err
	}
	return writeKtSources(sink, req.Pkg, cfg.Package, layout)
}

// emitKotlinTestSources emits the Kotlin test files for an android
// build. Behavior splits on testMode:
//
//   - native (default): one JUnit-style MainScreenTest.kt under
//     app/src/test/kotlin (robolectric) or app/src/androidTest/kotlin
//     (device), suitable for `./gradlew test` / `connectedCheck`.
//   - agent: TestAgentRunner.kt + TestModelAccessor.kt
//   - RobolectricSnapshot.kt (when testRunner=robolectric). The launcher
//     relocates these into a generated project.
func emitKotlinTestSources(req *codegen.Request, sink codegen.Sink, cfg Config, ktOpts codegen.FileOptions, gradleScaffold bool, members map[string]string) error {
	testFns, suffixes, methodFields := codegen.CollectTestFuncs(req.Pkg)
	surf := kotlin.TestSurface{
		MethodFields:   methodFields,
		Pkg:            req.Pkg,
		Members:        members,
		Platform:       "android",
		KeyedInstances: keyedInstanceIDs(req.Pkg),
		InstanceReads:  map[string]codegen.InstanceRead{},
	}
	for _, r := range codegen.InstanceReads(req.Pkg) {
		surf.InstanceReads[codegen.InstanceReadMethod(r)] = r
	}
	if len(testFns) == 0 {
		return nil
	}
	agent := codegen.OptionString(req.Options, "testMode") == "agent"
	mode := kotlin.TestEmitNative
	if agent {
		mode = kotlin.TestEmitAgent
	}
	src := kotlin.LowerTestFile(cfg.Package, testFns, suffixes, surf, mode, cfg.TestRunner)

	if !agent {
		// Native: target gradle test sourceset (robolectric) or
		// androidTest sourceset (device). Matches the layout the
		// android gradle plugin scans by default.
		sub := "test"
		if cfg.TestRunner == "device" {
			sub = "androidTest"
		}
		fname := fmt.Sprintf("app/src/%s/kotlin/%s/MainScreenTest.kt",
			sub, strings.ReplaceAll(cfg.Package, ".", "/"))
		return writeAndroidSourceFile(sink, fname, req.Lang, ktOpts, []byte(src))
	}

	// Agent mode: when running under the gradle scaffold (device path),
	// agent files belong inside the app's main sourceset so AGP compiles
	// them. Without the scaffold (robolectric path) the launcher
	// relocates them into a synthetic project.
	prefix := ""
	if gradleScaffold {
		prefix = "app/src/main/java/" + pkgToPath(cfg.Package) + "/"
	}
	// TestAgentRunner.kt references androidx.compose.ui.test types
	// (ComposeContentTestRule + onNodeWithTag/runOnUiThread/etc.),
	// which only live on the testImplementation classpath. Under the
	// robolectric path that means it has to live in src/test/, not
	// src/main/, or :app:compileDebugKotlin can't resolve those refs.
	// Device path keeps it in main because instrumented tests pull
	// the same deps into the runtime classpath via androidTest.
	runnerPath := cfg.TestRunner
	if runnerPath == "" {
		runnerPath = "robolectric"
	}
	runnerPrefix := prefix
	if gradleScaffold && runnerPath == "robolectric" {
		runnerPrefix = "app/src/test/kotlin/" + pkgToPath(cfg.Package) + "/"
	}
	if err := writeAndroidSourceFile(sink, runnerPrefix+"TestAgentRunner.kt", req.Lang, ktOpts, []byte(src)); err != nil {
		return err
	}
	accessor := []byte("package " + cfg.Package + `

import androidx.compose.runtime.Composable
import androidx.compose.runtime.key
import androidx.compose.runtime.mutableStateOf

private val __snglCurrentModel = mutableStateOf<MainScreenState?>(null)

// Set by a runner hosting CurrentTestScreen, to let the composition catch up
// with a model a test has just installed.
var onTestModelSet: () -> Unit = {}

internal fun setCurrentTestModel(m: MainScreenState) {
    __snglCurrentModel.value = m
    onTestModelSet()
}

// Disposes the last test's composition before the next test builds its state:
// a new MainScreenState is the file's ` + "`state`" + `, so an @unmount running in
// the old composition's teardown wrote into the next test's model.
fun clearCurrentTestModel() {
    if (__snglCurrentModel.value == null) return
    __snglCurrentModel.value = null
    onTestModelSet()
}
internal fun currentTestModel(): MainScreenState =
    __snglCurrentModel.value ?: error("currentTestModel: no model set yet")

@Composable
fun CurrentTestScreen() {
    __snglCurrentModel.value?.let { key(it) { MainScreen(it) } }
}

// Made where a test mounts it, from what the test set up ahead of that.
internal fun newTestComponent(pre: Map<String, Any?> = emptyMap()): MainScreenState = MainScreenState(pre)
`)
	if err := writeAndroidSourceFile(sink, prefix+"TestModelAccessor.kt", req.Lang, ktOpts, accessor); err != nil {
		return err
	}
	runner := cfg.TestRunner
	if runner == "" {
		runner = "robolectric"
	}
	switch runner {
	case "robolectric":
		// Robolectric path runs under AGP's :app:testDebugUnitTest task.
		// Emit a JUnit @Test class that dials back to the driver-side
		// listener and serves the RPC loop. Lands under app/src/test/
		// kotlin/<pkg>/ regardless of where the rest of the sources go
		// (AGP scans only that sourceset for unit tests).
		testPrefix := "app/src/test/kotlin/" + pkgToPath(cfg.Package) + "/"
		if err := writeAndroidSourceFile(sink, testPrefix+"MainScreenAgentTest.kt", req.Lang, ktOpts, robolectricAgentTestKotlin(cfg.Package, activeCounters(req.Pkg), hasI18nCalls(req.Pkg), testHosted(cfg, req.Pkg))); err != nil {
			return err
		}
	case "device":
		// No separate entry point — MainActivity.onCreate is it, and
		// starts the agent before it sets its content (agentBootstrap).
		if err := writeAndroidSourceFile(sink, prefix+"TestAgentBootstrap.kt", req.Lang, ktOpts, deviceAgentBootstrapKotlin(cfg.Package)); err != nil {
			return err
		}
		if err := writeAndroidSourceFile(sink, prefix+"DeviceSnapshot.kt", req.Lang, ktOpts, deviceSnapshotCaptureKotlin(cfg.Package)); err != nil {
			return err
		}
	}
	return nil
}

// robolectricAgentTestKotlin returns the source of MainScreenAgentTest,
// a single @RunWith(RobolectricTestRunner)-annotated JUnit class with
// one @Test method. The method:
//  1. Touches SnglTestRegistration so its init {} block fires, wiring
//     every generated test function into the testagent Registry.
//  2. Registers a Snapshots capture closure that rasterizes the
//     ComposeContentTestRule's root into a PNG (used by t.snapshot()).
//  3. Reads -Dsngl.agent.port=<N> and dials back to the driver-side
//     listener, then runs the same RPC loop as the device path.
//
// Runs under AGP's :app:testDebugUnitTest, which Robolectric instruments
// with a fake Android runtime — so android.graphics.Bitmap, compose UI
// test infra, etc. all resolve to real implementations on the JVM.
//
// A program that waits on a request has a test's wait for idle wait for the
// work each runtime counts as well -- the bodies SnglCodec.start began, the
// pictures SnglAssets is fetching -- so a test reads what an answer wrote
// rather than what was there before it arrived. Compose recomposes on each
// turn of that wait, as an app draws frames while a request is in flight: a
// write an answer makes rekeys an effect then, and the effect's unmount can
// end the lifetime of a request still waiting
// (cmd/sngl/testdata/async_lifetime_cancels_runs.txt).
//
// A program that translates loads its manifest before the screen mounts, as
// MainActivity.onCreate does: the test never runs MainActivity, and every
// `$"..."` answered its inlined English template whatever the locale.
// activeCounters is the counter of work in flight each runtime the program
// carries keeps.
func activeCounters(pkg *ir.Package) []string {
	var out []string
	if kotlin.UsesCodec(pkg) {
		out = append(out, "SnglCodec.active")
	}
	if usesAssets(pkg) {
		out = append(out, "SnglAssets.active")
	}
	return out
}

func robolectricAgentTestKotlin(pkg string, counters []string, i18n, testHost bool) []byte {
	rule, waiter := "composeRule", "composeRule"
	hostInit := ""
	if testHost {
		hostInit = `
        // And no MainActivity: android.host is the activity the test shows
        // the window in, for a func that reads it outside the composition.
        SnglProcess.testHost = composeRule.activity
`
	}
	i18nImport, i18nInit := "", ""
	if i18n {
		i18nImport = "import " + kotlin.SnglI18nKotlinPackage + ".I18n\n"
		i18nInit = `
        // The manifest, as MainActivity.onCreate loads it.
        I18n.init(composeRule.activity)
`
	}
	if len(counters) > 0 {
		busy := make([]string, len(counters))
		for i, c := range counters {
			busy[i] = c + ".get() > 0"
		}
		running := strings.Join(busy, " || ")
		waiter = "composeTestRule"
		rule = `object : androidx.compose.ui.test.junit4.ComposeContentTestRule by composeRule {
            override fun waitForIdle() {
                composeRule.waitForIdle()
                val deadline = System.currentTimeMillis() + 10_000
                while ((` + running + `) && System.currentTimeMillis() < deadline) {
                    shadowOf(Looper.getMainLooper()).idle()
                    Thread.sleep(1)
                    composeRule.waitForIdle()
                }
            }
        }`
	}
	return []byte("package " + pkg + `

import android.graphics.Bitmap
import android.os.Looper
import androidx.activity.ComponentActivity
import androidx.compose.ui.test.junit4.createAndroidComposeRule
import org.junit.Rule
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import us.duckfam.git.jonathan.sngl.testagent.Snapshots
import us.duckfam.git.jonathan.sngl.testagent.TestAgent
` + i18nImport + `import java.io.ByteArrayOutputStream

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [33])
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class MainScreenAgentTest {
    @get:Rule val composeRule = createAndroidComposeRule<ComponentActivity>()

    @Test fun runAgent() {
        // Publish the @Rule to the package-scope composeTestRule
        // lateinit var that TestAgentRunner.kt's package-level test
        // functions reference. Must happen before SnglTestRegistration
        // (or any registered test body) executes.
        composeTestRule = ` + rule + `

        // Force-load SnglTestRegistration so its init {} block wires
        // every test function into the testagent Registry before the
        // driver issues its first "list"/"run".
        SnglTestRegistration.ensure()
` + i18nInit + `
        // A test starts no process; android.appContext() is the test
        // application's.
        SnglProcess.context = composeRule.activity.applicationContext
` + hostInit + `        // setContent may be called once per rule, so one composition shows
        // whichever model the running test installed.
        composeRule.setContent { CurrentTestScreen() }
        onTestModelSet = {
            shadowOf(Looper.getMainLooper()).idle()
            ` + waiter + `.waitForIdle()
        }

        Snapshots.register("robolectric/") {
            // Connection between testagent and Compose UI:
            // TestAgent.connectAndDrive (used by the robolectric path)
            // keeps the dispatch loop on the JUnit thread, so this
            // closure runs synchronously on the main thread Robolectric
            // accepts. No marshaling needed.
            shadowOf(Looper.getMainLooper()).idle()
            composeRule.waitForIdle()

            // captureToImage uses PixelCopy or forceRedraw — neither works
            // reliably under Robolectric (no real surface). Fall back to
            // drawing the host Activity's decor view tree directly into
            // an offscreen bitmap via View.draw(Canvas). createAndroid-
            // ComposeRule<ComponentActivity> gives us a real Activity
            // backed view hierarchy on the JVM under Robolectric.
            val decor = composeRule.activity.window.decorView
            val w = decor.width.coerceAtLeast(1)
            val h = decor.height.coerceAtLeast(1)
            val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
            decor.draw(android.graphics.Canvas(bmp))
            val out = ByteArrayOutputStream()
            bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
            "image/png" to out.toByteArray()
        }

        val port = System.getProperty("sngl.agent.port")?.toIntOrNull()
            ?: error("sngl.agent.port system property not set")
        TestAgent.connectAndDrive(port)
    }
}
`)
}

// deviceAgentBootstrapKotlin returns the source of the on-device
// testagent bootstrap. MainActivity.onCreate calls
// TestAgentBootstrap.start(this) when the launching intent carries a
// non-zero SNGL_AGENT_PORT extra; the bootstrap binds startTcp on that
// port in a background daemon thread and attaches the activity to
// DeviceSnapshotCapture so the snapshot RPC can rasterize its view.
func deviceAgentBootstrapKotlin(pkg string) []byte {
	return []byte("package " + pkg + `

import android.app.Activity
import kotlin.concurrent.thread
import us.duckfam.git.jonathan.sngl.testagent.TestAgent

object TestAgentBootstrap {
    fun start(activity: Activity) {
        val port = activity.intent?.getIntExtra("SNGL_AGENT_PORT", 0) ?: 0
        if (port <= 0) return
        DeviceSnapshotCapture.attach(activity)
        // Force test registration before we accept the first RPC call.
        // SnglTestRegistration's init {} block does the Registry.register
        // calls; ensure() is just a touch-point.
        SnglTestRegistration.ensure()
        thread(start = true, isDaemon = false, name = "sngl-testagent") {
            TestAgent.startTcp(port)
        }
    }
}
`)
}

// deviceSnapshotCaptureKotlin returns the source of the on-device
// snapshot capture object. The init block registers the capture
// function with the testagent Snapshots singleton under the "device/"
// namePrefix; the testagent runtime invokes it when the agent's
// snapshot RPC fires. The Activity pointer is populated by
// TestAgentBootstrap.start before the agent loop starts serving.
func deviceSnapshotCaptureKotlin(pkg string) []byte {
	return []byte("package " + pkg + `

import android.app.Activity
import android.graphics.Bitmap
import android.graphics.Canvas
import android.view.View
import us.duckfam.git.jonathan.sngl.testagent.Snapshots
import java.io.ByteArrayOutputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

object DeviceSnapshotCapture {
    @Volatile private var activity: Activity? = null

    init {
        Snapshots.register("device/") {
            val a = activity ?: error("DeviceSnapshotCapture: no Activity attached")
            // Wait for first layout pass — without this the content view
            // reports 0x0 on a fresh activity and the snapshot is a 1x1
            // pixel. The agent thread isn't the UI thread, so we post to
            // the activity's main looper, draw, and signal via a latch.
            val ready = CountDownLatch(1)
            var captured: ByteArray = ByteArray(0)
            a.runOnUiThread {
                val v = a.findViewById<View>(android.R.id.content)
                if (v == null) { ready.countDown(); return@runOnUiThread }
                val capture = Runnable {
                    val w = v.width.coerceAtLeast(1)
                    val h = v.height.coerceAtLeast(1)
                    val bmp = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
                    v.draw(Canvas(bmp))
                    val out = ByteArrayOutputStream()
                    bmp.compress(Bitmap.CompressFormat.PNG, 100, out)
                    captured = out.toByteArray()
                    ready.countDown()
                }
                if (v.width > 0 && v.height > 0) {
                    capture.run()
                } else {
                    v.post(capture)
                }
            }
            ready.await(5, TimeUnit.SECONDS)
            "image/png" to captured
        }
    }

    fun attach(a: Activity) { activity = a }
}
`)
}

// keyedInstanceIDs is every id a copy of which may be an instance -- one built
// at run time and handed its key, or a spliced one whose roots carry it --
// and so registers in kotlin.PresentRegistry under its key.
func keyedInstanceIDs(pkg *ir.Package) map[string]bool {
	ids := codegen.KeyedInstanceIDs(pkg)
	maps.Copy(ids, codegen.InstanceRootIDs(pkg))
	return ids
}

// assetsDirFor is where an app's assets go: a Gradle project's source set,
// or the assets directory the gradle-free build hands aapt2.
func assetsDirFor(gradle bool) string {
	if gradle {
		return "app/src/main/assets"
	}
	return "assets"
}
