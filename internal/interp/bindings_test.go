package interp

import (
	"maps"
	"math/rand/v2"
	"testing"

	"duckfam.us/sngl/ir"
)

// A snapshot of bindings reads as the copy it replaced: every scope of a
// random history of writes, removals and snapshots binds what a scope made
// by copying its parent's map binds, whichever of them wrote afterwards.
func TestBindingsSnapshotReadsAsACopy(t *testing.T) {
	syms := make([]ir.Symbol, 40)
	for i := range syms {
		syms[i] = &ir.Param{Name: string(rune('a' + i))}
	}
	type scope struct {
		got  *bindings
		want map[ir.Symbol]any
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 200 {
		scopes := []scope{{&bindings{}, map[ir.Symbol]any{}}}
		for step := range 400 {
			s := scopes[rng.IntN(len(scopes))]
			sym := syms[rng.IntN(len(syms))]
			switch op := rng.IntN(10); {
			case op < 5:
				s.got.set(sym, step)
				s.want[sym] = step
			case op < 7:
				s.got.del(sym)
				delete(s.want, sym)
			case op < 9:
				cp := s.got.snapshot()
				scopes = append(scopes, scope{&cp, maps.Clone(s.want)})
			default:
				// Rewriting what a scope binds as it is walked, as
				// refreshFrom does.
				s.got.each(func(sym ir.Symbol, v any) bool {
					s.got.set(sym, v.(int)+1)
					return true
				})
				for sym, v := range s.want {
					s.want[sym] = v.(int) + 1
				}
			}
		}
		for i, s := range scopes {
			for _, sym := range syms {
				got, ok := s.got.get(sym)
				want, wantOK := s.want[sym]
				if ok != wantOK || got != want {
					t.Fatalf("round %d scope %d: %s is %v (bound %v), want %v (bound %v)", round, i, sym.SymName(), got, ok, want, wantOK)
				}
			}
			seen := map[ir.Symbol]any{}
			s.got.each(func(sym ir.Symbol, v any) bool {
				if _, twice := seen[sym]; twice {
					t.Fatalf("round %d scope %d: each visits %s twice", round, i, sym.SymName())
				}
				seen[sym] = v
				return true
			})
			if !maps.Equal(seen, s.want) {
				t.Fatalf("round %d scope %d: each visits %d bindings, want %d", round, i, len(seen), len(s.want))
			}
		}
	}
}

// A chain of layers stays short however many snapshots are taken of a scope
// that writes between them: a read probes a number of maps logarithmic in
// what the scope binds.
func TestBindingsChainStaysShort(t *testing.T) {
	var b bindings
	for i := range 2000 {
		b.set(&ir.Param{Name: "global"}, i)
	}
	counter := &ir.Param{Name: "i"}
	for i := range 10000 {
		b.set(counter, i)
		if i%3 == 0 {
			b.set(&ir.Param{Name: "local"}, i)
		}
		b.snapshot()
	}
	depth := 0
	for l := b.base; l != nil; l = l.next {
		depth++
	}
	if depth > 16 {
		t.Fatalf("%d layers under a scope binding %d", depth, 2000+10000/3)
	}
}

// A scope snapshotted from inside a walk of its own bindings is still walked
// whole, each binding once: the snapshot freezes, and may merge, the maps the
// walk was reading.
func TestBindingsEachSurvivesASnapshotOfItsScope(t *testing.T) {
	var b bindings
	want := map[ir.Symbol]any{}
	bind := func(n int) {
		for i := range n {
			sym := &ir.Param{Name: "p"}
			b.set(sym, i)
			want[sym] = i
		}
	}
	bind(8)
	b.snapshot()
	bind(5)
	b.snapshot()
	bind(3)
	seen := map[ir.Symbol]any{}
	b.each(func(sym ir.Symbol, v any) bool {
		if _, twice := seen[sym]; twice {
			t.Fatalf("a binding is visited twice")
		}
		seen[sym] = v
		b.set(sym, v)
		b.snapshot()
		return true
	})
	if !maps.Equal(seen, want) {
		t.Fatalf("each visited %d bindings of %d", len(seen), len(want))
	}
}
