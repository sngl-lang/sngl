package android

import (
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// scaffoldData is what the scaffold's files are written from.
type scaffoldData struct {
	Package         string // e.g. "test.sngl.app"
	AppName         string // e.g. "My App"
	HasIcon         bool
	HasAdaptiveIcon bool   // true when icon is SVG (produces VectorDrawable foreground)
	Color           string // e.g. "#6750A4" (empty if not set)
	Accent          string // the theme's primary as the program set it; "" for the device's colors
	Gradle          bool   // true for Gradle scaffold
	HasGoLib        bool   // true when Go module (golib.aar) is included
	// ActivityBase is the class MainActivity extends in place of
	// ComponentActivity: SnglActivity, where the program overrides a host
	// method.
	ActivityBase string
	// HostActivity is the class of the program's activity component, which
	// MainScreen.kt declares and the manifest names; "" for none, where the
	// scaffold writes MainActivity.kt.
	HostActivity string
	// Activities, when non-empty, replaces the default MainActivity
	// declaration in AndroidManifest.xml with one entry per element.
	// Used by batch snapshot to declare N activities in a single APK.
	Activities []ManifestActivity
	// Permissions are what the manifest asks for: what the program reaches
	// asks (permissions), and INTERNET for the on-device test agent.
	Permissions []string
	// Dependencies are the libraries the Gradle build file names beside the
	// toolchain's, as group:artifact:version.
	Dependencies []string
	// SupportsPictureInPicture, ConfigChanges and LaunchMode are what the
	// manifest says of the launcher activity, each written where it is set.
	SupportsPictureInPicture bool
	ConfigChanges            string
	LaunchMode               string
	// Services are the services the manifest declares.
	Services []ir.AndroidService
	// TestMode is true when generating the project for the test
	// runner. Adds Robolectric + Compose UI test deps and the
	// testOptions block to app/build.gradle.kts.
	TestMode bool
	// HasTestAgentBootstrap, when true, causes MainActivity.kt to
	// call TestAgentBootstrap.start(this) in onCreate. Set under
	// testMode=agent && testRunner=device so the on-device agent host
	// starts its TCP listener when launched with SNGL_AGENT_PORT.
	HasTestAgentBootstrap bool
	// HasTestAgent, when true, adds the pkg/kotlin/testagent dependency
	// to app/build.gradle.kts so the on-device agent code compiles. Set
	// alongside HasTestAgentBootstrap. TestAgentInclude is the absolute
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

// ManifestActivity describes one <activity> entry to emit into the manifest
// when batch-snapshotting. Exactly one entry should have IsLauncher=true.
type ManifestActivity struct {
	Name       string
	IsLauncher bool
}

func newScaffoldData(cfg Config) scaffoldData {
	combo := cfg.combo()
	return scaffoldData{
		Package:         cfg.Package,
		AppName:         appLabel(cfg),
		HasIcon:         cfg.Icon != "",
		HasAdaptiveIcon: cfg.Icon != "" && strings.HasSuffix(strings.ToLower(cfg.Icon), ".svg"),
		Color:           cfg.Color,
		Accent:          cfg.accent,
		Gradle:          cfg.UseGradle(),
		HasGoLib:        cfg.hasGoLib(),
		ActivityBase:    cfg.activityBaseName(),
		HostActivity:    cfg.hostActivity,

		SupportsPictureInPicture: cfg.SupportsPictureInPicture,
		ConfigChanges:            cfg.ConfigChanges,
		LaunchMode:               cfg.LaunchMode,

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
// perms are the permissions the manifest asks for.
// bootstrap causes MainActivity to call TestAgentBootstrap.start(this);
// set under testMode=agent && testRunner=device.
func scaffoldFiles(cfg Config, facts reached, bootstrap bool, testAgentInclude string, testMode bool) []*codegen.OutputFile {
	perms := facts.Permissions
	data := newScaffoldData(cfg)
	data.Permissions = perms
	data.Dependencies = facts.Dependencies
	data.Services = facts.Services
	if bootstrap {
		// The on-device test agent listens on a loopback ServerSocket the
		// host driver adb-forwards a TCP port to.
		data.Permissions = withPermission(perms, internetPermission)
	}
	data.HasTestAgentBootstrap = bootstrap
	data.HasTestAgent = testAgentInclude != ""
	data.TestAgentInclude = testAgentInclude
	data.TestMode = testMode
	pkgPath := pkgToPath(cfg.Package)

	files := scaffoldSources(data)

	// Remap output paths for the Gradle project layout:
	// - MainActivity.kt / Theme.kt → app/src/main/java/{pkg}/...
	// - AndroidManifest.xml → app/src/main/...
	// - res/ → app/src/main/res/...
	// - gradle/* → root (strip gradle/ prefix for build files)
	for _, f := range files {
		switch {
		case f.Name == "MainActivity.kt" || f.Name == "SnglApplication.kt":
			f.Name = "app/src/main/java/" + pkgPath + "/" + f.Name
		case f.Name == "Theme.kt":
			f.Name = "app/src/main/java/" + pkgPath + "/ui/theme/Theme.kt"
		case f.Name == "AndroidManifest.xml":
			f.Name = "app/src/main/" + f.Name
		case strings.HasPrefix(f.Name, "res/"):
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
// perms are the permissions the manifest asks for.
// bootstrap causes MainActivity to call TestAgentBootstrap.start(this);
// set under testMode=agent && testRunner=device.
func directBuildFiles(cfg Config, facts reached, bootstrap bool) []*codegen.OutputFile {
	data := newScaffoldData(cfg)
	perms := facts.Permissions
	data.Gradle = false
	data.Permissions = perms
	data.Services = facts.Services
	if bootstrap {
		// The on-device test agent listens on a loopback ServerSocket the
		// host driver adb-forwards a TCP port to.
		data.Permissions = withPermission(perms, internetPermission)
	}
	data.HasTestAgentBootstrap = bootstrap
	return scaffoldSources(data)
}

// directBuildFilesWithActivities is the batch-snapshot variant of
// directBuildFiles: the manifest declares the given Activities (instead of a
// single default MainActivity) and the canonical MainActivity.kt is omitted —
// callers emit per-doc Activity sources separately.
func directBuildFilesWithActivities(cfg Config, activities []ManifestActivity) []*codegen.OutputFile {
	data := newScaffoldData(cfg)
	data.Gradle = false
	data.Activities = activities
	files := scaffoldSources(data)
	out := files[:0]
	for _, f := range files {
		if f.Name == "MainActivity.kt" {
			continue
		}
		out = append(out, f)
	}
	return out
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

// activityBaseName is SnglActivity where the build wrote one, and "" where
// MainActivity is a ComponentActivity itself.
func (c Config) activityBaseName() string {
	if c.activityBase {
		return activityBase
	}
	return ""
}
