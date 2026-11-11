// Package ui is named like the subpackage android's theme lives in
// (<app>.ui.theme), which an object named ui in <app> would collide with
// (testdata/android_go_import_bridge.txtar).
package ui

// Title answers a title.
func Title() string { return "Todos" }
