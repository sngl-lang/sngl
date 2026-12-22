package checker

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"duckfam.us/sngl/ir"
)

// LibraryState is what a target says about itself that changes the package it
// serves beyond its name and whether it is available: gtk4's GIR setting
// decides which widgets sngl:platform/gtk4 declares.
type LibraryState interface {
	LibraryState() string
}

// processLibs is the library each configuration of targets checks against,
// loaded lazily and kept for the life of the process.
var processLibs struct {
	sync.Mutex
	byKey map[string]*libCache
}

// sharedLibCache is the process's cache for cfg's targets, or nil when cfg
// substitutes library source or asks for a library of its own.
func sharedLibCache(cfg *Config) *libCache {
	if cfg != nil && (cfg.LibSources != nil || cfg.PrivateLibrary) {
		return nil
	}
	key := libKey(cfg)
	processLibs.Lock()
	defer processLibs.Unlock()
	if processLibs.byKey == nil {
		processLibs.byKey = map[string]*libCache{}
	}
	l := processLibs.byKey[key]
	if l == nil {
		l = newLibCache()
		l.key = key
		l.shared = true
		processLibs.byKey[key] = l
	}
	return l
}

// EjectLibraries drops every library the process holds, so the next check
// loads afresh; a check already running keeps the one it holds.
func EjectLibraries() {
	processLibs.Lock()
	defer processLibs.Unlock()
	processLibs.byKey = nil
}

// libKey names what a library check reads besides the embedded source: each
// registered target, whether it is available, and its LibraryState.
func libKey(cfg *Config) string {
	if cfg == nil {
		return ""
	}
	var parts []string
	add := func(tier, name string, t any) {
		part := tier + ":" + name
		if err := targetUnavailable(t); err != nil {
			part += "!" + err.Error()
		}
		if s, ok := t.(LibraryState); ok {
			part += "=" + s.LibraryState()
		}
		parts = append(parts, part)
	}
	for _, l := range cfg.Languages {
		add("language", l.LanguageIdentifier(), l)
	}
	for _, p := range cfg.Platforms {
		add("platform", p.PlatformIdentifier(), p)
	}
	slices.Sort(parts)
	return strings.Join(parts, "\n")
}

// libHold is one check's hold on its cache, shared with the checks nested in
// it -- a directory import, a scheme's package -- so neither lock is taken
// twice by one chain of checks.
//
// A check holds the cache for reading from start to end, which is what lets
// it read the cache's tables without a lock of its own. A load trades that for
// the write lock while it writes them, and freezes what it loaded as it lets
// go: everything another check finds in the cache is finished.
type libHold struct {
	libs   *libCache
	read   bool
	writes int
	// replayed is the packages whose load diagnostics this check has
	// reported (replayLoad).
	replayed map[string]bool
	// current is what entryCurrent has found of each kept package's source
	// and imports in this chain.
	current map[*pkgEntry]bool
}

func (cfg *Config) libHold(libs *libCache) *libHold {
	if cfg != nil && cfg.hold != nil {
		return cfg.hold
	}
	return &libHold{libs: libs, replayed: map[string]bool{}, current: map[*pkgEntry]bool{}}
}

// check holds the cache for reading for a check, and returns its end. A
// nested check holds nothing more.
func (h *libHold) check() func() {
	if h.read || h.writes > 0 {
		return func() {}
	}
	h.libs.mu.RLock()
	h.read = true
	return func() {
		h.read = false
		h.libs.mu.RUnlock()
	}
}

// load holds the cache for writing, and returns the load's end. Another check
// may load between letting go of the read lock and taking the write lock, so a
// load looks again for what it is about to load once it holds the cache.
func (h *libHold) load() func() {
	if h.writes++; h.writes > 1 {
		return func() { h.writes-- }
	}
	if h.read {
		h.libs.mu.RUnlock()
	}
	h.libs.mu.Lock()
	return func() {
		if h.writes--; h.writes > 0 {
			return
		}
		h.libs.freezeLoaded()
		h.libs.mu.Unlock()
		if h.read {
			h.libs.mu.RLock()
		}
	}
}

// freezeLoaded freezes what loads have added to the cache, but a target
// package a check against no target loaded, whose overrides a later check
// merges into it. The caller holds the write lock.
func (l *libCache) freezeLoaded() {
	if !l.loaded {
		return
	}
	l.loaded = false
	var frozen []*ir.Package
	for _, p := range l.packages() {
		if p.Frozen {
			continue
		}
		if name, ok := strings.CutPrefix(p.Path, "sngl:"); ok && !l.extended[name] {
			if _, _, isTarget := targetTierName(name); isTarget {
				continue
			}
		}
		ir.Freeze(p)
		frozen = append(frozen, p)
	}
	l.sweep(frozen...)
}

// sweep gives packages the cache is about to publish the builds' marks
// (ir.FreezeShared), where other checks read the cache. The marks are writes,
// and this is the last moment nothing else reads the packages: left to the
// first build to reach them, they were written under a check copying a
// library component for an override or a specialization
// (TestConcurrentChecksAndBuildsShareTheLibrary). A cache one check has to
// itself leaves them to its build, as before.
func (l *libCache) sweep(pkgs ...*ir.Package) {
	if l.shared && len(pkgs) > 0 {
		ir.FreezeShared(pkgs...)
	}
}

// recordLoad keeps what loading key reported, from start on, for every later
// check that finds it loaded. The caller holds the write lock.
func (c *checker) recordLoad(key string, start int) {
	c.libKeys = append(c.libKeys, key)
	c.libs.loaded = true
	c.hold.replayed[key] = true
	if diags := c.diags[start:]; len(diags) > 0 {
		c.libs.diags[key] = slices.Clone(diags)
	}
}

// replayLoad reports what loading key reported, to a check that found it
// loaded: a library problem is every program's that reaches it, as it was
// when each check loaded its own.
func (c *checker) replayLoad(key string) {
	c.libKeys = append(c.libKeys, key)
	if c.hold.replayed[key] {
		return
	}
	c.hold.replayed[key] = true
	diags := c.libs.diags[key]
	if len(diags) == 0 {
		return
	}
	seen := make(map[string]bool, len(c.diags))
	for _, d := range c.diags {
		seen[diagKey(d)] = true
	}
	for _, d := range diags {
		if !seen[diagKey(d)] {
			c.diags = append(c.diags, d)
		}
	}
}

func diagKey(d ir.Diagnostic) string {
	return fmt.Sprintf("%d %s", d.Severity, d.Error())
}

// loadHold is libHold.load for this check, taken in a defer. Before the
// outermost load lets go it settles what a later check would otherwise write
// into a declaration others are reading: every macro's signature and every
// prop's symbol. A load that panics leaves the cache half-written, so the
// process drops it.
func (c *checker) loadHold() func() {
	end := c.hold.load()
	return func() {
		if r := recover(); r != nil {
			c.libs.eject()
			end()
			panic(r)
		}
		if c.hold.writes == 1 && c.libs.loaded {
			for _, p := range c.libs.packages() {
				if !p.Frozen {
					c.settle(p)
				}
			}
		}
		end()
	}
}

// settle writes what a check reaching p's declarations would otherwise write
// into them lazily, before p is shared: every macro's signature and every
// prop's symbol.
func (c *checker) settle(p *ir.Package) {
	for _, fn := range p.Macros {
		c.resolveMacroSig(p, fn)
	}
	for _, comp := range p.Components {
		for prop := range comp.ValueProps() {
			if prop.Sym == nil {
				propParam(prop)
			}
		}
	}
}

// eject drops l from the process, if it is the cache its key names.
func (l *libCache) eject() {
	processLibs.Lock()
	defer processLibs.Unlock()
	if processLibs.byKey[l.key] == l {
		delete(processLibs.byKey, l.key)
	}
}
