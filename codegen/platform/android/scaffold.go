package android

import (
	"cmp"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// scaffoldData is what the scaffold's files are written from.
type scaffoldData struct {
	Package         string // e.g. "test.sngl.app"
	AppName         string // e.g. "My App"
	HasIcon         bool
	Monochrome      string // the drawable of the adaptive icon's monochrome layer
	HasAdaptiveIcon bool   // true when icon is SVG (produces VectorDrawable foreground)
	Color           string // e.g. "#6750A4" (empty if not set)
	Accent          string // the theme's primary as the program set it; "" for the device's colors
	Theme           string // "light", "dark", or "system" or "" to follow the device
	Gradle          bool   // true for Gradle scaffold
	HasGoLib        bool   // true when Go module (golib.aar) is included
	// Application is the class of the app's Application component -- the
	// program's own, or the library's SnglApplication -- which the manifest
	// names (".<Application>") where the build is no test and no batch
	// snapshot; "" where the build reaches none.
	Application string
	// Cleartext says the application is written with
	// android:usesCleartextTraffic="true".
	Cleartext bool
	// VersionName and VersionCode are the app's version, as shown and as
	// compared.
	VersionName string
	VersionCode int
	NoBackup    bool
	LargeHeap   bool
	// Without are the permissions a Gradle build has the manifest merger
	// leave out of what the libraries ask for.
	Without []string
	// Activities are the manifest's <activity> entries: the build's
	// (Config.activities), or a batch snapshot's one per doc. Where there
	// are none, the manifest names Go's MainActivity, the launcher.
	Activities []ManifestActivity
	// Elements are what the manifest declares beside its activities, merged
	// and in the order they are written (manifestElements).
	Elements []ir.ManifestElement
	// Files are the resources, assets and native libraries the program
	// reaches (reachedFiles).
	Files []appEntry
	// Dependencies are the libraries the Gradle build file names beside the
	// toolchain's, as group:artifact:version.
	Dependencies []string
	// TestMode is true when generating the project for the test
	// runner. Adds Robolectric + Compose UI test deps and the
	// testOptions block to app/build.gradle.kts.
	TestMode bool
	// HasTestAgent, when true, adds the pkg/kotlin/testagent dependency
	// to app/build.gradle.kts so the on-device agent code compiles. Set
	// under testMode=agent. TestAgentInclude is the absolute
	// path to pkg/kotlin/testagent on the host, written into the root
	// settings.gradle.kts as `includeBuild(...)`.
	HasTestAgent     bool
	TestAgentInclude string

	// Toolchain versions (from the selected androidtc.Combo) injected into the
	// Gradle scaffold so every version reference has a single source of truth.
	GradleVersion   string
	AGPVersion      string
	KotlinVersion   string
	ComposePluginV  string
	ComposeBOM      string
	ActivityCompose string
	// HasNav adds navigation-compose, what a sngl:ui/nav stack is built on.
	HasNav bool
	// HasSerialization adds the kotlinx.serialization plugin and its JSON
	// runtime: a nav stack's typed routes and a go: bridge are written with it.
	HasSerialization bool
	// HasGRPC adds OkHttp, which SnglGrpc carries a call over.
	HasGRPC       bool
	OkHttp        string
	Navigation    string
	Serialization string
	CompileSdk    int
	TargetSdk     int
	MinSdk        int
}

// ManifestActivity is one <activity> of the manifest: its class, whether
// another app may start it, what the launcher's says of it where it is set,
// and its intent filters, merged and sorted (mergeManifest, sortManifest).
type ManifestActivity struct {
	Name                      string
	Exported                  bool
	SupportsPictureInPicture  bool
	ConfigChanges, LaunchMode string
	// More are what manifest.self says of it that no field above does, in the
	// order written, and Filters its children: the filters, and any <meta-data>.
	More    []ir.ManifestAttr
	Filters []ir.ManifestElement
}

// goLauncher is an activity Go writes the class of -- a device test's
// launcher, a batch snapshot's first, the MainActivity of a build that
// reaches none -- exported, and the launcher.
func goLauncher(name string) ManifestActivity {
	return ManifestActivity{Name: name, Exported: true, Filters: []ir.ManifestElement{launcherFilter()}}
}

func newScaffoldData(cfg Config) scaffoldData {
	combo := cfg.combo()
	return scaffoldData{
		Package:         cfg.Package,
		AppName:         appLabel(cfg),
		HasIcon:         cfg.Icon != "",
		Monochrome:      monochromeDrawable(cfg),
		HasAdaptiveIcon: cfg.Icon != "" && strings.HasSuffix(strings.ToLower(cfg.Icon), ".svg"),
		Color:           cfg.Color,
		Accent:          cfg.accent,
		Theme:           cfg.theme,
		Gradle:          cfg.UseGradle(),
		HasGoLib:        cfg.hasGoLib(),
		Activities:      cfg.activities,
		Application:     cfg.application,
		Cleartext:       cfg.Cleartext,
		VersionName:     cmp.Or(cfg.Version, "1.0"),
		VersionCode:     cmp.Or(cfg.VersionCode, 1),
		NoBackup:        cfg.AllowBackup != nil && !*cfg.AllowBackup,
		LargeHeap:       cfg.LargeHeap,
		Without:         cfg.Without,

		HasSerialization: cfg.Nav || cfg.bridge != nil,
		GradleVersion:    combo.Gradle,
		AGPVersion:       combo.AGP,
		KotlinVersion:    combo.Kotlin,
		ComposePluginV:   combo.ComposePlugin,
		ComposeBOM:       combo.ComposeBOM,
		ActivityCompose:  combo.ActivityCompose,
		HasNav:           cfg.Nav,
		HasGRPC:          cfg.GRPC,
		OkHttp:           combo.OkHttp,
		Navigation:       combo.Navigation,
		Serialization:    combo.Serialization,
		CompileSdk:       combo.CompileSdk,
		TargetSdk:        combo.CompileSdk,
		MinSdk:           cfg.minSdk(),
	}
}

// scaffoldFiles generates all scaffold files for a full Gradle project.
func scaffoldFiles(cfg Config, facts reached, testAgentInclude string, testMode bool) []*codegen.OutputFile {
	data := newScaffoldData(cfg)
	data.Elements = facts.Elements
	data.Dependencies = facts.Dependencies
	data.Files = facts.Files
	data.HasTestAgent = testAgentInclude != ""
	data.TestAgentInclude = testAgentInclude
	data.TestMode = testMode
	pkgPath := pkgToPath(cfg.Package)

	files := scaffoldSources(data)

	// Remap output paths for the Gradle project layout:
	// - Theme.kt → app/src/main/java/{pkg}/ui/theme/...
	// - AndroidManifest.xml → app/src/main/...
	// - res/, assets/, jniLibs/ → app/src/main/...
	// - gradle/* → root (strip gradle/ prefix for build files)
	for _, f := range files {
		switch {
		case f.Name == "Theme.kt":
			f.Name = "app/src/main/java/" + pkgPath + "/ui/theme/Theme.kt"
		case f.Name == "AndroidManifest.xml":
			f.Name = "app/src/main/" + f.Name
		case strings.HasPrefix(f.Name, "res/"), strings.HasPrefix(f.Name, "assets/"), strings.HasPrefix(f.Name, "jniLibs/"):
			f.Name = "app/src/main/" + f.Name
		case f.Name == "gradle/app.build.gradle.kts":
			f.Name = "app/build.gradle.kts"
		case f.Name == "gradle/build.gradle.kts":
			f.Name = "build.gradle.kts"
		case f.Name == "gradle/settings.gradle.kts":
			f.Name = "settings.gradle.kts"
		case f.Name == "gradle/gradle.properties":
			f.Name = "gradle.properties"
		case f.Name == "gradle/gradlew":
			f.Name = "gradlew"
		case f.Name == "gradle/wrapper/gradle-wrapper.properties":
			// keep as-is
		}
	}

	return files
}

// directBuildFiles returns the minimal files for a gradle-free build.
// The same files as scaffoldFiles, with Gradle=false so the Gradle files are left out.
func directBuildFiles(cfg Config, facts reached) []*codegen.OutputFile {
	data := newScaffoldData(cfg)
	data.Gradle = false
	data.Elements = facts.Elements
	data.Files = facts.Files
	return scaffoldSources(data)
}

// directBuildFilesWithActivities is the batch-snapshot variant of
// directBuildFiles: the manifest declares the given Activities instead of
// the app's one; callers emit per-doc Activity sources separately.
func directBuildFilesWithActivities(cfg Config, activities []ManifestActivity) []*codegen.OutputFile {
	data := newScaffoldData(cfg)
	data.Gradle = false
	data.Activities = activities
	return scaffoldSources(data)
}

func appLabel(cfg Config) string {
	if cfg.AppName != "" {
		return cfg.AppName
	}
	return appNameFromPkg(cfg.Package)
}

func appNameFromPkg(pkg string) string {
	parts := strings.Split(pkg, ".")
	if len(parts) > 0 {
		return exportName(parts[len(parts)-1])
	}
	return "App"
}

// monochromeDrawable is the drawable of the adaptive icon's monochrome layer:
// the app's own drawing where it gives one, else the icon's foreground.
func monochromeDrawable(cfg Config) string {
	if cfg.IconMonochrome != "" {
		return "ic_launcher_monochrome"
	}
	return "ic_launcher_foreground"
}
