package checker

import (
	"fmt"

	"duckfam.us/sngl/ir"
)

// A wildcard is matched where every other name is: a scope checks its
// wildcards after its map of identifiers (ir.Scope.WildcardMatches), so
// nothing here knows about packages, platforms, or roots. What remains is the
// prop side, where the "scope" is a component's prop list.

// compileWildcard reports whether a pattern is usable, at the position it was
// written, rather than leaving a bad one to match nothing at every call site.
func compileWildcard(pattern string) error {
	_, err := ir.CompileWildcard(pattern)
	return err
}

// wildcardProp returns the prop of comp whose wildcard pattern covers name.
// A declared prop of that name beats every wildcard, so the caller looks one
// up first; two wildcards covering one name is ambiguous and reported by the
// caller, which knows the use site.
func wildcardProp(comp *ir.Component, name string) (*ir.Prop, bool, error) {
	return wildcardOf(comp, name, false)
}

// wildcardEvent is wildcardProp for an event of comp.
func wildcardEvent(comp *ir.Component, name string) (*ir.Prop, bool, error) {
	return wildcardOf(comp, name, true)
}

func wildcardOf(comp *ir.Component, name string, event bool) (*ir.Prop, bool, error) {
	if comp == nil {
		return nil, false, nil
	}
	var found *ir.Prop
	for _, p := range comp.Props {
		if p.Wildcard == "" || p.IsEvent() != event || !ir.MatchesWildcard(p.Wildcard, name) {
			continue
		}
		if found != nil {
			what := "prop"
			if event {
				what = "event"
			}
			return nil, false, fmt.Errorf("%[1]s %[2]q matches both wildcard %[1]ss %[3]q and %[4]q on component %[5]s", what, name, found.Name, p.Name, comp.Name)
		}
		found = p
	}
	return found, found != nil, nil
}
