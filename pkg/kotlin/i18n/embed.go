// Package i18n carries the Kotlin runtime of sngl:i18n, which the android
// platform writes into a project that translates or formats.
package i18n

import _ "embed"

//go:embed I18n.kt
var Source string
