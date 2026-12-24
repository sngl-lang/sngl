// Package i18n carries the JavaScript runtime of sngl:i18n, which the html
// platform bundles into a page that translates or formats.
package i18n

import "embed"

// Files holds the runtime's modules; i18n.js is the one a page imports.
//
//go:embed i18n.js locale_currency.js
var Files embed.FS
