package android

import (
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/codegen/lang/kotlin"
	"duckfam.us/sngl/ir"
)

// The scaffold is written straight to its writer rather than through
// text/template: text/template looks names up with
// reflect.Value.MethodByName, and a binary that can reach that call keeps
// every exported method of every type it holds -- half the playground's wasm.

// scaffoldSources returns the scaffold's files under their names in the
// project's own layout, which scaffoldFiles remaps for Gradle. The Gradle
// build files are only there when d.Gradle, the adaptive-icon XML when
// d.HasAdaptiveIcon, and the resources, assets and native libraries last: the
// build's own (buildEntries) and the program's.
func scaffoldSources(d scaffoldData) []*codegen.OutputFile {
	file := func(name string, write func(io.Writer, scaffoldData)) *codegen.OutputFile {
		return codegen.WriterFile(name, func(w io.Writer) { write(w, d) })
	}
	printf := func(name, format string, args ...any) *codegen.OutputFile {
		return codegen.WriterFile(name, func(w io.Writer) { fmt.Fprintf(w, format, args...) })
	}
	static := func(name, content string) *codegen.OutputFile {
		return codegen.BytesFile(name, []byte(content))
	}
	// The app's activity is a component, which MainScreen.kt declares.
	files := []*codegen.OutputFile{file("AndroidManifest.xml", writeManifestXML), file("Theme.kt", writeThemeKt)}
	// The app's Application is a component too, the library's or the
	// program's; a batch snapshot's activities each start their own process.
	if d.Gradle {
		files = append(files,
			file("gradle/app.build.gradle.kts", writeAppBuildGradle),
			file("gradle/build.gradle.kts", writeRootBuildGradle),
			static("gradle/gradle.properties", gradleProperties),
			printf("gradle/gradlew", gradlew, d.GradleVersion),
			file("gradle/settings.gradle.kts", writeSettingsGradle),
			printf("gradle/wrapper/gradle-wrapper.properties", gradleWrapperProperties, d.GradleVersion),
		)
	}
	if d.HasAdaptiveIcon {
		files = append(files,
			static("res/mipmap-anydpi-v26/ic_launcher.xml", adaptiveIconXML(d.Monochrome)),
			static("res/mipmap-anydpi-v26/ic_launcher_round.xml", adaptiveIconXML(d.Monochrome)),
		)
	}
	// The build's own resources and the program's, which stands over them. The
	// build's are of the lowest rank and clash with none, nor do the program's
	// among themselves by now, so there is no error to return.
	entries, _ := mergeEntries(append(buildEntries(d), d.Files...))
	return append(files, entryFiles(entries)...)
}

// The platform's themes the application's window is drawn in before the
// app's first frame: no action bar, light or dark.
const (
	lightWindowTheme = "@android:style/Theme.Material.Light.NoActionBar"
	darkWindowTheme  = "@android:style/Theme.Material.NoActionBar"
)

// followsDevice says the app's theme option is the device's: "system", or
// unset.
func followsDevice(theme string) bool { return theme != "light" && theme != "dark" }

// windowTheme is the application's android:theme: the platform's own where
// the app says light or dark, and Theme.App, which res/values and
// res/values-night declare, where it follows the device.
func windowTheme(theme string) string {
	switch theme {
	case "light":
		return lightWindowTheme
	case "dark":
		return darkWindowTheme
	}
	return "@style/Theme.App"
}

// applicationElement is the <application> the manifest writes: the build's own
// columns from d -- the class, ".<Application>" where d names one, cleartext
// where set, the window's theme (windowTheme), the label, the icon and what
// every app says -- joined with the application element of d.Elements, whose
// attributes (manifest.application's attrs) stand over the build's. A test's application is the
// test, which starts no process: Robolectric would make the Application the
// manifest names and open what it opens, so a test's names none.
func applicationElement(d scaffoldData) ir.ManifestElement {
	e := ir.ManifestElement{Tag: "application"}
	if d.Application != "" && !d.TestMode {
		e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: "class", Value: "." + d.Application})
	}
	for _, from := range d.Elements {
		if from.Tag == "application" {
			e.Attrs = append(e.Attrs, from.Attrs...)
		}
	}
	said := e.Attrs
	build := func(prop, xml, value string) {
		if !slices.ContainsFunc(said, func(a ir.ManifestAttr) bool { return a.Name == xml }) {
			e.Attrs = append(e.Attrs, ir.ManifestAttr{Name: prop, Value: value})
		}
	}
	if d.Cleartext {
		build("cleartext", "android:usesCleartextTraffic", "true")
	}
	build("theme", "android:theme", windowTheme(d.Theme))
	always := func(xml, value string) { build(xml, xml, value) }
	always("android:allowBackup", strconv.FormatBool(!d.NoBackup))
	if d.LargeHeap {
		always("android:largeHeap", "true")
	}
	always("android:label", d.AppName)
	if d.HasIcon {
		always("android:icon", "@mipmap/ic_launcher")
		always("android:roundIcon", "@mipmap/ic_launcher_round")
	}
	always("android:supportsRtl", "true")
	return e
}

func writeManifestXML(w io.Writer, d scaffoldData) {
	// A Gradle build's libraries ask for their own permissions, and only the
	// merger can leave one out.
	tools := ""
	if d.Gradle && len(d.Without) > 0 {
		tools = `
    xmlns:tools="http://schemas.android.com/tools"`
	}
	fmt.Fprintf(w, `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android"%s
    package="%s"
    android:versionCode="%d"
    android:versionName="%s">
    <uses-sdk android:minSdkVersion="%d" android:targetSdkVersion="%d" />`, tools, d.Package, d.VersionCode, manifestEscaper.Replace(d.VersionName), d.MinSdk, d.TargetSdk)
	if tools != "" {
		for _, p := range d.Without {
			fmt.Fprintf(w, `
    <uses-permission android:name="%s" tools:node="remove" />`, manifestEscaper.Replace(p))
		}
	}
	// What the app asks for and defines is the manifest's, and the rest of
	// what it declares is the application's.
	for _, e := range d.Elements {
		if manifestIsRoot(e) {
			writeManifestElement(w, e, d.Package, "    ")
		}
	}
	io.WriteString(w, `
    <application`)
	writeManifestElement(w, applicationElement(d), d.Package, "        ")
	io.WriteString(w, ">")
	activities := d.Activities
	if len(activities) == 0 {
		activities = []ManifestActivity{goLauncher("MainActivity")}
	}
	for _, a := range activities {
		fmt.Fprintf(w, `
        <activity
            android:name=".%s"
            android:exported="%t"`, a.Name, a.Exported)
		if a.SupportsPictureInPicture {
			io.WriteString(w, `
            android:supportsPictureInPicture="true"`)
		}
		if a.ConfigChanges != "" {
			fmt.Fprintf(w, `
            android:configChanges="%s"`, a.ConfigChanges)
		}
		if a.LaunchMode != "" {
			fmt.Fprintf(w, `
            android:launchMode="%s"`, a.LaunchMode)
		}
		for _, m := range a.More {
			fmt.Fprintf(w, `
            android:%s="%s"`, m.Name, manifestValue(m.Value, d.Package))
		}
		io.WriteString(w, ">")
		for _, f := range a.Filters {
			writeManifestElement(w, f, d.Package, "            ")
		}
		io.WriteString(w, `
        </activity>`)
	}
	for _, e := range d.Elements {
		if !manifestIsRoot(e) && e.Tag != "application" {
			writeManifestElement(w, e, d.Package, "        ")
		}
	}
	io.WriteString(w, `
    </application>
</manifest>
`)
}

// kotlinFile is a Kotlin FileEmitter writing package pkg to w.
func kotlinFile(w io.Writer, pkg string) codegen.FileEmitter {
	return (&kotlin.Translator{}).NewFileEmitter(writerSink{w}, codegen.FileOptions{PackageName: pkg})
}

// writerSink is a Sink whose every file is w, for an emitter whose one file
// an OutputFile is writing.
type writerSink struct{ w io.Writer }

func (s writerSink) Create(string) (io.WriteCloser, error) { return nopCloser{s.w}, nil }

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }

// writeActivityKt writes a batch snapshot's Activity for one doc, showing the
// MainScreen screenImport names in the doc's own package (`fqn as Alias`). An
// app's activity is sngl:platform/android's `activity` component instead,
// whose body a snapshot's sources-only build of the doc does not compose.
func writeActivityKt(w io.Writer, d scaffoldData, class, screenImport string) {
	e := kotlinFile(w, d.Package)
	e.RequireImport("android.os.Bundle")
	e.RequireImport("androidx.activity.ComponentActivity")
	e.RequireImport("androidx.activity.compose.setContent")
	e.RequireImport("androidx.activity.enableEdgeToEdge")
	e.RequireImport(d.Package + ".ui.theme.AppTheme")
	e.RequireImport(d.Package + ".ui.theme.appBarStyle")
	screen := e.RequireImport(screenImport)
	// The doc's package, which declares the SnglProcess its screen reads.
	pkg, _, _ := strings.Cut(screenImport, ".MainScreen")
	process := pkg + ".SnglProcess"
	fmt.Fprintf(e, `class %s : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // A recorded picture does not follow the phone: light, whatever
        // the device or the option says.
        enableEdgeToEdge(
            statusBarStyle = appBarStyle(dark = false),
            navigationBarStyle = appBarStyle(dark = false),
        )
        // Started already by SnglApplication where the manifest names it;
        // a host naming an Application of its own may not have.
        %s.start(this)`, class, process)
	fmt.Fprintf(e, `
        setContent {
            AppTheme(dark = false) {
                %s()
            }
        }
    }
}
`, screen)
	e.Close()
}

// writeThemeKt writes AppTheme and appBarStyle. AppTheme is Material's
// scheme, dark or light as d.Theme says -- the device's setting for "system"
// or "" -- with the program's accent as its primary where `color` sets one,
// and otherwise the device's own colors where it has them (Android 12 on),
// Material's baseline before. Its content is on a full-window Surface of the
// scheme's background, so a dark scheme is a dark window and not dark text on
// the window's white. setContent's view wraps its content, so the Surface
// fills the window itself, and holds the content in a Box, which measures it
// as it would with no Surface: one the content's size was a box of the
// scheme's background on the window's own, and a Surface handing its fill on
// would stretch every root. appBarStyle is the system bars' style to match. Each takes
// `dark`, null for what the option says: a class Go writes passes false, as
// a recorded picture does not follow the phone.
func writeThemeKt(w io.Writer, d scaffoldData) {
	e := kotlinFile(w, d.Package+".ui.theme")
	e.RequireImport("androidx.activity.SystemBarStyle")
	e.RequireImport("androidx.compose.foundation.layout.Box")
	e.RequireImport("androidx.compose.foundation.layout.fillMaxSize")
	e.RequireImport("androidx.compose.material3.MaterialTheme")
	e.RequireImport("androidx.compose.material3.Surface")
	e.RequireImport("androidx.compose.material3.darkColorScheme")
	e.RequireImport("androidx.compose.material3.lightColorScheme")
	e.RequireImport("androidx.compose.runtime.Composable")
	e.RequireImport("androidx.compose.ui.Modifier")
	isDark, bars := "dark ?: isSystemInDarkTheme()", `when (dark) {
    null -> SystemBarStyle.auto(android.graphics.Color.TRANSPARENT, android.graphics.Color.TRANSPARENT)
    true -> SystemBarStyle.dark(android.graphics.Color.TRANSPARENT)
    false -> SystemBarStyle.light(android.graphics.Color.TRANSPARENT, android.graphics.Color.TRANSPARENT)
}`
	switch d.Theme {
	case "light", "dark":
		isDark = "dark ?: " + strconv.FormatBool(d.Theme == "dark")
		bars = `if (` + isDark + `) {
    SystemBarStyle.dark(android.graphics.Color.TRANSPARENT)
} else {
    SystemBarStyle.light(android.graphics.Color.TRANSPARENT, android.graphics.Color.TRANSPARENT)
}`
	default:
		e.RequireImport("androidx.compose.foundation.isSystemInDarkTheme")
	}
	var scheme string
	if a, ok := accentARGB(d.Accent); ok {
		e.RequireImport("androidx.compose.ui.graphics.Color")
		fmt.Fprintf(e, `private val Accent = Color(0x%s)

private val AccentColorScheme = lightColorScheme(
    primary = Accent,
    onPrimary = Color.White,
    secondary = Accent,
    onSecondary = Color.White,
    tertiary = Accent,
)

private val AccentDarkColorScheme = darkColorScheme(
    primary = Accent,
    onPrimary = Color.White,
    secondary = Accent,
    onSecondary = Color.White,
    tertiary = Accent,
)
`, a)
		scheme = `    val colorScheme = if (isDark) AccentDarkColorScheme else AccentColorScheme`
	} else {
		e.RequireImport("androidx.compose.material3.dynamicDarkColorScheme")
		e.RequireImport("androidx.compose.material3.dynamicLightColorScheme")
		e.RequireImport("androidx.compose.ui.platform.LocalContext")
		io.WriteString(e, `private val DefaultColorScheme = lightColorScheme()

private val DefaultDarkColorScheme = darkColorScheme()
`)
		scheme = `    val colorScheme = when {
        android.os.Build.VERSION.SDK_INT >= android.os.Build.VERSION_CODES.S ->
            if (isDark) dynamicDarkColorScheme(LocalContext.current) else dynamicLightColorScheme(LocalContext.current)
        isDark -> DefaultDarkColorScheme
        else -> DefaultColorScheme
    }`
	}
	fmt.Fprintf(e, `
@Composable
fun AppTheme(dark: Boolean? = null, content: @Composable () -> Unit) {
    val isDark = %s
%s
    MaterialTheme(colorScheme = colorScheme) {
        Surface(modifier = Modifier.fillMaxSize(), color = MaterialTheme.colorScheme.background) {
            Box { content() }
        }
    }
}

fun appBarStyle(dark: Boolean? = null): SystemBarStyle = %s
`, isDark, scheme, bars)
	e.Close()
}

// accentARGB is a `#RRGGBB` color as the hex of an opaque ARGB Long, which
// Compose's Color takes; false for anything else.
func accentARGB(hex string) (string, bool) {
	h, ok := strings.CutPrefix(hex, "#")
	if !ok || len(h) != 6 {
		return "", false
	}
	if _, err := strconv.ParseUint(h, 16, 32); err != nil {
		return "", false
	}
	return "FF" + strings.ToUpper(h), true
}

func writeAppBuildGradle(w io.Writer, d scaffoldData) {
	io.WriteString(w, `plugins {
    id("com.android.application")
    id("org.jetbrains.kotlin.android")
    id("org.jetbrains.kotlin.plugin.compose")`)
	if d.HasSerialization {
		io.WriteString(w, `
    id("org.jetbrains.kotlin.plugin.serialization")`)
	}
	fmt.Fprintf(w, `
}

android {
    namespace = "%[1]s"
    compileSdk = %[2]d

    defaultConfig {
        applicationId = "%[1]s"
        minSdk = %[3]d
        targetSdk = %[4]d
        versionCode = %[5]d
        versionName = %[6]s
    }

    buildFeatures {
        compose = true
    }

    kotlinOptions {
        jvmTarget = "17"
    }

    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }`, d.Package, d.CompileSdk, d.MinSdk, d.TargetSdk, d.VersionCode, kotlin.Quote(d.VersionName))
	if d.TestMode {
		io.WriteString(w, `

    // Robolectric needs real Android resources packaged into the
    // unit-test classpath; otherwise Compose tests fail at
    // Resources.NotFound on the first inflate.
    testOptions {
        unitTests.isIncludeAndroidResources = true
        unitTests.all {
            // Forward sngl.agent.port from gradle's JVM to the forked
            // test JVM so MainScreenAgentTest can dial back to the
            // driver-side listener. Gradle does NOT propagate -D
            // automatically — has to be wired explicitly.
            it.systemProperty(
                "sngl.agent.port",
                System.getProperty("sngl.agent.port") ?: ""
            )
        }
    }`)
	}
	fmt.Fprintf(w, `
}

dependencies {
    implementation(platform("androidx.compose:compose-bom:%s"))
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.compose.ui:ui-tooling-preview")
    implementation("androidx.activity:activity-compose:%s")`, d.ComposeBOM, d.ActivityCompose)
	if d.HasNav {
		fmt.Fprintf(w, `
    implementation("androidx.navigation:navigation-compose:%s")`, d.Navigation)
	}
	if d.HasSerialization {
		fmt.Fprintf(w, `
    implementation("org.jetbrains.kotlinx:kotlinx-serialization-json:%s")`, d.Serialization)
	}
	if d.HasGRPC {
		fmt.Fprintf(w, `
    implementation("com.squareup.okhttp3:okhttp:%s")`, d.OkHttp)
	}
	for _, dep := range d.Dependencies {
		fmt.Fprintf(w, `
    implementation(%q)`, dep)
	}
	io.WriteString(w, `
    debugImplementation("androidx.compose.ui:ui-tooling")`)
	if d.HasGoLib {
		io.WriteString(w, `
    implementation(files("golib.aar"))`)
	}
	if d.HasTestAgent {
		io.WriteString(w, `
    implementation("us.duckfam.git.jonathan.sngl:testagent")`)
	}
	if d.TestMode {
		io.WriteString(w, `

    // Compose UI tests run via Robolectric on the JVM — no emulator
    // needed. ui-test-manifest is debug-scoped because it injects a
    // ComponentActivity into the test manifest; ui-test-junit4 brings
    // createComposeRule() and the finder/asserter DSL.
    testImplementation("junit:junit:4.13.2")
    testImplementation("org.robolectric:robolectric:4.13")
    testImplementation("androidx.compose.ui:ui-test-junit4")
    debugImplementation("androidx.compose.ui:ui-test-manifest")`)
	}
	io.WriteString(w, `
}
`)
}

func writeRootBuildGradle(w io.Writer, d scaffoldData) {
	fmt.Fprintf(w, `plugins {
    id("com.android.application") version "%s" apply false
    id("org.jetbrains.kotlin.android") version "%s" apply false
    id("org.jetbrains.kotlin.plugin.compose") version "%s" apply false`, d.AGPVersion, d.KotlinVersion, d.ComposePluginV)
	if d.HasSerialization {
		fmt.Fprintf(w, `
    id("org.jetbrains.kotlin.plugin.serialization") version "%s" apply false`, d.KotlinVersion)
	}
	io.WriteString(w, `
}
`)
}

const gradleProperties = `android.useAndroidX=true
kotlin.code.style=official
# A generated composable is one long function, and the Compose plugin's IR
# lowering of one runs out of the default heap -- examples/showcase died with
# "GC overhead limit exceeded" rather than a diagnostic. Kotlin compiles in
# Gradle's daemon, whose heap holds both, rather than in a daemon of its own
# that outlives the build.
org.gradle.jvmargs=-Xmx3g
kotlin.compiler.execution.strategy=in-process
`

// gradlew takes the Gradle version.
const gradlew = `#!/bin/sh
# Lightweight Gradle bootstrap — downloads and caches a Gradle distribution.
set -e

GRADLE_VERSION="%s"
GRADLE_URL="https://services.gradle.org/distributions/gradle-${GRADLE_VERSION}-bin.zip"
GRADLE_CACHE="${GRADLE_USER_HOME:-$HOME/.gradle}/wrapper/dists/gradle-${GRADLE_VERSION}-bin"
GRADLE_BIN="$GRADLE_CACHE/gradle-${GRADLE_VERSION}/bin/gradle"

if [ ! -x "$GRADLE_BIN" ]; then
    echo "Downloading Gradle $GRADLE_VERSION..." >&2
    mkdir -p "$GRADLE_CACHE"
    DIST_ZIP="$GRADLE_CACHE/gradle-${GRADLE_VERSION}-bin.zip"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL -o "$DIST_ZIP" "$GRADLE_URL"
    elif command -v wget >/dev/null 2>&1; then
        wget -q -O "$DIST_ZIP" "$GRADLE_URL"
    else
        echo "Error: curl or wget required to download Gradle" >&2
        exit 1
    fi
    if command -v unzip >/dev/null 2>&1; then
        unzip -q -o "$DIST_ZIP" -d "$GRADLE_CACHE"
    else
        JAR="${JAVA_HOME:+$JAVA_HOME/bin/}jar"
        command -v "$JAR" >/dev/null 2>&1 || JAR=jar
        if ! command -v "$JAR" >/dev/null 2>&1; then
            echo "Error: unzip or a JDK's jar required to unpack Gradle" >&2
            exit 1
        fi
        (cd "$GRADLE_CACHE" && "$JAR" xf "${DIST_ZIP##*/}")
        # jar drops the zip's executable bits.
        chmod +x "$GRADLE_BIN"
    fi
    rm -f "$DIST_ZIP"
fi

exec "$GRADLE_BIN" "$@"
`

func writeSettingsGradle(w io.Writer, d scaffoldData) {
	fmt.Fprintf(w, `pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}
dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.PREFER_SETTINGS)
    repositories {
        google()
        mavenCentral()
    }
}

rootProject.name = "%s"
include(":app")`, d.AppName)
	if d.HasTestAgent {
		fmt.Fprintf(w, `
includeBuild("%s")`, d.TestAgentInclude)
	}
	io.WriteString(w, "\n")
}

// gradleWrapperProperties takes the Gradle version.
const gradleWrapperProperties = `distributionBase=GRADLE_USER_HOME
distributionPath=wrapper/dists
distributionUrl=https\://services.gradle.org/distributions/gradle-%s-bin.zip
zipStoreBase=GRADLE_USER_HOME
zipStorePath=wrapper/dists
`

// adaptiveIconXML layers the background, the foreground and the monochrome
// drawable Android 13 tints for a themed icon.
func adaptiveIconXML(monochrome string) string {
	return `<?xml version="1.0" encoding="utf-8"?>
<adaptive-icon xmlns:android="http://schemas.android.com/apk/res/android">
    <background android:drawable="@color/ic_launcher_background"/>
    <foreground android:drawable="@drawable/ic_launcher_foreground"/>
    <monochrome android:drawable="@drawable/` + monochrome + `"/>
</adaptive-icon>
`
}
