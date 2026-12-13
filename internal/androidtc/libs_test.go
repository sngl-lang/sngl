package androidtc

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestLibsAreResolved holds libs_gen.go to every combo: a combo added or
// changed without running resolvelibs builds against nothing, or the old set.
func TestLibsAreResolved(t *testing.T) {
	hex := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, c := range combos {
		libs := c.Libs()
		if len(libs) == 0 {
			t.Errorf("combo %q has no libraries: run go run ./internal/androidtc/resolvelibs", c.Name)
			continue
		}
		seen := map[string]bool{}
		for _, l := range libs {
			key := l.Group + ":" + l.Module
			if seen[key] {
				t.Errorf("combo %q lists %s twice", c.Name, key)
			}
			seen[key] = true
			if !hex.MatchString(l.SHA256) || !strings.HasPrefix(l.URL, "https://") {
				t.Errorf("combo %q: %s has URL %q and sum %q", c.Name, key, l.URL, l.SHA256)
			}
			if l.Group == "org.jetbrains.kotlin" && strings.HasPrefix(l.Module, "kotlin-stdlib") {
				t.Errorf("combo %q lists %s, which kotlinc carries", c.Name, key)
			}
		}
		// SavedStateHandle reads MutableLiveData from here; missing it, a
		// NavHost failed at launch.
		for _, want := range []string{"androidx.lifecycle:lifecycle-livedata-core", "androidx.savedstate:savedstate", "androidx.navigation:navigation-compose"} {
			if !seen[want] {
				t.Errorf("combo %q does not list %s", c.Name, want)
			}
		}
	}
}

// TestUniversalNamesComboLibs holds manifest_gen.go, what the manifests of
// every combo's AARs declare as resolvelibs read them, to libs_gen.go: a
// build writes a library's declarations only where it is built with that
// library, so an entry naming a library of no combo is never written, and a
// combo whose libraries moved without resolvelibs run loses what they
// declare.
func TestUniversalNamesComboLibs(t *testing.T) {
	type coord struct{ group, module, version string }
	of := map[coord][]string{}
	for _, c := range combos {
		for _, l := range slices.Concat(c.Libs(), c.GRPCLibs()) {
			k := coord{l.Group, l.Module, l.Version}
			of[k] = append(of[k], c.Name)
		}
	}
	if len(LibManifests()) == 0 {
		t.Fatal("no library's manifest is recorded: run go run ./internal/androidtc/resolvelibs")
	}
	// The startup provider is what runs each library's initializer: every
	// combo has it from startup-runtime at its own version.
	has := map[string]bool{}
	seen := map[coord]bool{}
	for _, m := range LibManifests() {
		k := coord{m.Group, m.Module, m.Version}
		from := m.Group + ":" + m.Module + ":" + m.Version
		if seen[k] {
			t.Errorf("%s is recorded twice", from)
		}
		seen[k] = true
		if len(of[k]) == 0 {
			t.Errorf("%s is recorded, and is a library of no combo", from)
		}
		if len(m.Elements) == 0 {
			t.Errorf("%s is recorded with no declaration", from)
		}
		for _, e := range m.Elements {
			if e.From != from {
				t.Errorf("a <%s> of %s says it is from %q", e.Tag, from, e.From)
			}
			for _, c := range e.Children {
				if c.From != from {
					t.Errorf("a <%s> in a <%s> of %s says it is from %q", c.Tag, e.Tag, from, c.From)
				}
			}
			if m.Group == "androidx.startup" && m.Module == "startup-runtime" && e.Tag == "provider" && e.Attr("name") == "androidx.startup.InitializationProvider" {
				for _, name := range of[k] {
					has[name] = true
				}
			}
		}
	}
	for _, c := range combos {
		if !has[c.Name] {
			t.Errorf("combo %q has androidx.startup's provider from no startup-runtime of its own", c.Name)
		}
	}
}
