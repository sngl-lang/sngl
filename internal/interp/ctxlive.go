package interp

import (
	"maps"

	"duckfam.us/sngl/ir"
)

// contextOrigin is the key under which a scope's context values carry where
// they came from, so that wherever the values are copied to, it goes along.
var contextOrigin = &ir.Context{Name: "__origin"}

// contextSource is nil where the values are what a call was given, which stay
// what they were.
type contextSource struct {
	entry    *contextEntry
	provided map[*ir.Context]contextProvision
}

// contextEntry is what an instance is mounted under, renewed by each mount.
type contextEntry struct {
	vals map[*ir.Context]any
	gen  int
}

type contextProvision struct {
	value ir.Expr
	env   *Env
	outer map[*ir.Context]any
}

func (e *contextEntry) renew(vals map[*ir.Context]any) {
	e.vals = vals
	e.gen++
}

func contextSourceOf(vals map[*ir.Context]any) *contextSource {
	s, _ := vals[contextOrigin].(*contextSource)
	return s
}

// mountUnder gives an instance the context values caller stands under.
func (env *Env) mountUnder(caller *Env) {
	env.ContextVals = capturedContext(caller)
	if env.ContextVals == nil && env.ctxEntry == nil {
		return
	}
	if env.ctxEntry == nil {
		env.ctxEntry = &contextEntry{}
	}
	env.ctxEntry.renew(maps.Clone(env.ContextVals))
	if env.ContextVals != nil {
		env.ContextVals[contextOrigin] = &contextSource{entry: env.ctxEntry}
	}
}

// provideContext records that value, evaluated in env under outer, provides ctx.
func (env *Env) provideContext(ctx *ir.Context, value ir.Expr, outer map[*ir.Context]any) {
	src := contextSourceOf(env.ContextVals)
	if src == nil {
		src = &contextSource{entry: &contextEntry{}}
	}
	provided := maps.Clone(src.provided)
	if provided == nil {
		provided = map[*ir.Context]contextProvision{}
	}
	provided[ctx] = contextProvision{value: value, env: env, outer: outer}
	env.ContextVals[contextOrigin] = &contextSource{entry: src.entry, provided: provided}
}

// heldContext is what a function value made in env keeps. One made in a called
// function reads what the call was given, as the parameter a compiled target
// passes it in does, and one made outside any component what stood there.
func (env *Env) heldContext() (map[*ir.Context]any, int) {
	vals := capturedContext(env)
	src := contextSourceOf(vals)
	if src == nil {
		return vals, 0
	}
	if env.depth > 0 || env.Comp == nil {
		delete(vals, contextOrigin)
		return vals, 0
	}
	return vals, src.entry.gen
}

// liveContext is held as it reads now. gen is the entry's when it was held.
func liveContext(held map[*ir.Context]any, gen int) map[*ir.Context]any {
	src := contextSourceOf(held)
	if src == nil || src.entry.gen == gen && len(src.provided) == 0 {
		return held
	}
	out := maps.Clone(held)
	for ctx, v := range src.entry.vals {
		if _, own := src.provided[ctx]; !own && ctx != raiseScope && ctx != contextOrigin {
			out[ctx] = v
		}
	}
	for ctx, p := range src.provided {
		scope := p.env.Snapshot()
		for o := p.env.origin; o != nil; o = o.origin {
			scope.refreshFrom(o)
		}
		v, err := scope.underContext(liveContext(p.outer, -1), func() (any, error) { return scope.view(p.value) })
		if err == nil {
			out[ctx] = v
		}
	}
	return out
}
