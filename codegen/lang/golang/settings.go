package golang

import (
	"strconv"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// SettingsApp is what a program's settings are kept under: output's name, or
// "sngl-app" for a program that gave none.
func SettingsApp(name string) string {
	if name == "" {
		return "sngl-app"
	}
	return name
}

// OpenSettings is the statement at the head of a main that opens place for
// sngl:store/settings, or "" where pkg keeps none. A shipped program's _read and
// _write reach the place it opens; a test build folds store._ephemeral true and
// keeps its values in memory, never reaching them, so a test touches no place
// whether or not its main runs.
func OpenSettings(pkg *ir.Package, place string) string {
	if pkg == nil || !codegen.UsesSettings(pkg) {
		return ""
	}
	return "\tsnglsettings.Open(" + place + ")\n"
}

// SettingsFile is the place gtk4 and bubbletea keep values: a file under the
// user's configuration directory, named for the app.
func SettingsFile(name string) string {
	return "snglsettings.File(" + strconv.Quote(SettingsApp(name)) + ")"
}
