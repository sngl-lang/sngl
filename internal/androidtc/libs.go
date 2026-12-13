package androidtc

import "duckfam.us/sngl/ir"

// Lib is one library a gradle-free build compiles and dexes against: an AAR
// or a jar, where to download it, and its SHA-256.
type Lib struct {
	Group   string `json:"group"`
	Module  string `json:"module"`
	Version string `json:"version"`
	File    string `json:"file"` // file name, <module>-<version>.aar or .jar
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

// Libs is the resolved closure of the combo's LibraryRoots, which
// `go run ./internal/androidtc/resolvelibs` writes into libs_gen.go. It is
// what Gradle resolves for the scaffold, without the Kotlin standard library
// the kotlinc distribution carries.
func (c Combo) Libs() []Lib { return comboLibs[c.Name] }

// LibraryRoots are the libraries the Gradle scaffold declares, as
// group:module[:version], and the BOM that versions the ones without one.
func (c Combo) LibraryRoots() (roots []string, bom string) {
	return []string{
		"androidx.compose.ui:ui",
		"androidx.compose.material3:material3",
		"androidx.compose.ui:ui-tooling-preview",
		"androidx.activity:activity-compose:" + c.ActivityCompose,
		"androidx.navigation:navigation-compose:" + c.Navigation,
		"org.jetbrains.kotlinx:kotlinx-serialization-json:" + c.Serialization,
	}, "androidx.compose:compose-bom:" + c.ComposeBOM
}

// GRPCLibs are what a program calling gRPC adds to Libs: OkHttp's closure,
// less what Libs already has.
func (c Combo) GRPCLibs() []Lib { return comboGRPCLibs[c.Name] }

// GRPCRoots are the libraries the Gradle scaffold adds for a program calling
// gRPC.
func (c Combo) GRPCRoots() []string {
	return []string{"com.squareup.okhttp3:okhttp:" + c.OkHttp}
}

// Combos is every combo, for the generator.
func Combos() []Combo { return append([]Combo(nil), combos...) }

// LibManifest is what the manifest of one library of a combo declares: the
// entries AGP's merger would add to the app's, which a gradle-free build
// writes itself. Each element, and each child of one, is From the library.
type LibManifest struct {
	Group, Module, Version string
	Elements               []ir.ManifestElement
}

// LibManifests is what the manifests of every combo's AARs declare, which
// `go run ./internal/androidtc/resolvelibs` reads and writes into
// manifest_gen.go: one entry per library that declares anything, in the
// order of their coordinates. It is a table and not a component of the
// library because a node costs every build what any rendered node costs,
// and this is every android build's. The caller does not write to it.
func LibManifests() []LibManifest { return libManifests }
