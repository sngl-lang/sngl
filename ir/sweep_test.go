package ir

import (
	"sync"
	"testing"
)

func sweptContext(p *Package, name string) *Context {
	ctx := &Context{}
	ctx.Name, ctx.Pkg = name, p
	p.Contexts = append(p.Contexts, ctx)
	return ctx
}

// A sweep that reaches a declaration an earlier one marked writes nothing
// into it: a build of another program is reading it, which -race reports.
func TestSweepDoesNotWriteAMarkedDeclaration(t *testing.T) {
	lib := &Package{Path: "sngl:swept", Library: true}
	ctx := sweptContext(lib, "c")
	Freeze(lib)
	FreezeShared(lib)
	if !ctx.Shared() {
		t.Fatal("the library's declaration is not marked")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				// A program adopts the contexts of what it imports.
				prog := &Package{Contexts: []*Context{ctx}}
				FreezeShared(prog)
				if !ctx.Shared() || !ctx.Frozen {
					t.Error("the library's declaration lost its mark")
				}
			}
		})
	}
	wg.Wait()
}

// A library package swept while a check could still write it is swept once
// more after the check that froze it, for what that check added.
func TestSweepMarksWhatWasAddedBeforeAnOpenPackageFroze(t *testing.T) {
	lib := &Package{Path: "sngl:platform/open", Library: true}
	first := sweptContext(lib, "first")
	FreezeShared(lib)
	if !first.Shared() {
		t.Fatal("the open package's declaration is not marked")
	}
	added := sweptContext(lib, "added")
	Freeze(lib)
	FreezeShared(&Package{})
	if !added.Shared() {
		t.Error("the declaration added before the package froze is not marked")
	}
	sweepMu.Lock()
	open := openPackages[lib]
	sweepMu.Unlock()
	if open {
		t.Error("a frozen package is still held open")
	}
}
