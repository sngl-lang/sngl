package checker_test

import (
	"strings"

	"duckfam.us/sngl/internal/checker"
	"duckfam.us/sngl/ir"
	"duckfam.us/sngl/lib"
)

// Every target lib/ declares is registered, as codegen's registry registers
// them in a binary that links the generators: a target package imports
// another -- html's imports sngl:language/js, a program imports
// sngl:language/c for a mark -- and only a registered one is a target. The
// checker reads a target's package from lib/ by its layout, so a stub naming
// it is all these tests need.
//
// A stub rather than internal/testtargets: that registers the generators,
// and importing codegen from here compiled codegen and every platform a
// second time for this package's tests.
func init() {
	for _, path := range lib.Packages() {
		tier, name, ok := strings.Cut(path, "/")
		if !ok || strings.Contains(name, "/") {
			continue
		}
		switch tier {
		case "language":
			checker.RegisterTargetPackage(path, stubLanguage{name})
		case "platform":
			checker.RegisterTargetPackage(path, namedStubPlatform{name})
		}
	}
}

type stubLanguage struct{ name string }

func (l stubLanguage) LanguageIdentifier() string { return l.name }
func (l stubLanguage) Description() string        { return "stub language " + l.name }

// stubLanguages is a stub of every language lib/ declares, for a Config that
// names its languages itself.
func stubLanguages() []ir.Language {
	var out []ir.Language
	for _, path := range lib.Packages() {
		if name, ok := strings.CutPrefix(path, "language/"); ok && !strings.Contains(name, "/") {
			out = append(out, stubLanguage{name})
		}
	}
	return out
}
