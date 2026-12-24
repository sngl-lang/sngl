// Package snglcolor carries the Kotlin runtime SNGL's `color` is held in. The
// Go here exists only so the android platform can reach the file, which it
// writes beside the program.
package snglcolor

import _ "embed"

// Package is the Kotlin package SnglColor.kt declares.
const Package = "us.duckfam.git.jonathan.sngl.snglcolor"

// Source is SnglColor.kt.
//
//go:embed SnglColor.kt
var Source string
