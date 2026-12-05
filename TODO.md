# TODO

The plan of branch `ir-dynamic-scope` (MR !311). CI's `no-todo` job fails while this file exists: delete it in the commit that finishes the work, moving what is still true into `design/architecture.md` and `design/performance.md`.

**When a step here is completed**, the session rewrites *State* and *Order of work* so the next session can resume from this file alone.

## Shared IR: no `ir.ClonePackage`, copy on write

### Goal (the owner's words, condensed)

- The checked package and the library stay frozen and are shared by every build. No `ir.ClonePackage`/`ClonePackageFor`.
- A build does not mutate what it shares. Copy on write.
- `ir.Walk` and friends own this. Hand-written walks are already unsafe.
- `ir.DynScope` is a typed struct with fields; anything a pass threads by hand that belongs there (build options, async color, override selection) is collected along the way. Async color monomorphizes per call path, so users never need to know about async; a declaration's optimized or inlined version is the same problem.
- Focus is correctness. Performance is reported as the TOTAL change against the baseline taken at `67fcaef06`, not per part. Bytes and allocations per op are deterministic; compare those first.
- Process: design work stays in the main session; at most one subagent at a time, only for repetitive mechanical edits; no concurrent verifies; no superpowers skills.
- Side goal, steps only where natural: let the Go-implemented codegen optionally emit an AST directly (Go, esbuild) and/or feed a hash, so fixtures asserting only on hashes build no buffers and nothing is reparsed.

### Done

- `ir.DynScope`, `ir.WalkScoped`, `ir.RewriteScoped`, `ir.RewriteExprScoped`; both context passes ported (`67fcaef06`).
- `ir.RewriteTypes` keeps its visited set between walks (`80dfe458a`): Emit bytes down 9-35% per target.
- The shared build is the only one: `ir.BuildOf` everywhere, `ClonePackageFor` deleted (`1a260de4e` .. `f02853727`).
- A build reaches from its own output block and installs no override of what it does not reach (`b9c35c82d` and the commit after it): golden suite 76s -> 54s.
- The build's copier allocates less than the cloner did (`2e87556e0`).

### The model as built

`ir/build.go`, the comment on `ir.Build`; `design/architecture.md` and `design/stdlib.md` describe it, `design/performance.md` what it costs.

- `ir.BuildOf(pkg, platform, lang)` is one target's view of the checked package. The checked package and the library are frozen (`ir.FreezeShared`), shared by every build and never written; the golden harness's fingerprint guard (`internal/goldentest/library.go`) holds every build to that.
- A build holds a *shell* of each declaration its target reaches (`ir.Of`), with the body copied and every reference in it naming a shell. What the target does not reach stays the checked declaration, one pointer.
- Reach is the target's own: its output block, its overrides, and no override of a declaration it does not reach.
- A declaration found by name (a scope lookup) is the checked one; `ir.Of` resolves it.

### State (`2e87556e0`: verify green, measured)

Total change against the `67fcaef06` baseline (benchstat, 6 runs, 25 example/target pairs):

|                                            | time          | bytes  | allocations |
|--------------------------------------------|---------------|--------|-------------|
| `Emit` (one target, geomean)               | -29.5%        | -31.8% | -9.1%       |
| `EmitAll` (all targets of an example)      | -21.0%        | -24.3% | -6.9%       |
| making the build's package (was the clone) | -33.3%        | -32.2% | -24.9%      |
| golden suite, wall                         | 85-87s -> 54s |        |             |

### What was measured, and what it says about one library

Taken over the golden suite with a throwaway instrument (the session's gitignored `tmp/cow/zz_stats.go.txt`: hook `ir.RecordLowered` after the second `optimize.Optimize` in `emitTarget`, report from a test that runs last):

- The library is 50% of the IR in a build of pokedex and 85-95% in a small program for gtk4 or win32.
- About four in five library declarations a build copies leave the pipeline exactly as checked. Not copying them is the open half of this work.
- 5-15% of library declarations lower differently for two programs of one target: `RuntimeInstance`, pruned events, whether a callee was inlined, a rename out of the program's way (`plus__r0`), counters (`__effect3`), and whether the declaration was live at all. So a library lowered once per target and shared is not sound today.

### Open, for the owner

- **Not copying a body the build only reads.** Two obstacles, both about the passes rather than the build. (1) A shared body names checked declarations and the build's own are shells, so a reader following a reference out of one must ask the build (`ir.Of`) -- thousands of reads, and a missed one is silent. (2) Lowering writes nodes where they stand in about 260 `ir.Walk` and 50 `ir.Rewrite` callbacks, so only a guard run can say which bodies a build leaves alone. The ways through that were weighed: make every reference a type that cannot be read without the build (compiler-enforced, a mechanical change to most of `lower`, `optimize` and `codegen`); or make `ir.Rewrite` copy on write and convert each callback that writes in place, with the guard naming them. Neither is small, and which one is the owner's call.
- **A library lowered once per target** needs the program-dependent facts above moved off the library's declarations into the build first; the instrument's `differ` count per target is the measure, and zero is the condition.
- `ir.ClonePackage` has one caller left, the optimizer's probe fold (`evalNativeRounds`), which folds a copy of a build's package destructively and discards it. It forks a build's own state, not the checked package; it runs only for a program with unresolved pure native calls.
- `ir.DynScope` holds the context environment only. Build options, async color and override selection are not on it; override selection is `Build.only` and `ir/specialize.go`'s `pick`.
- A check merging overrides into an open target package while a build reads it: the clone had the same window, shorter.

### Order of work

1. The owner's decision on the first item above.
2. Then that conversion, measured by the instrument (declarations copied and unchanged per target) and the perf harness (`sh tmp/perfbase/run.sh` on an idle machine; baseline `tmp/perfbase/raw-67fcaef06/`).
3. Before merge: `go tool verify` (read its own exit and FAIL rows), the measurement again, the MR description, and delete this file, moving what is still open into `ISSUES.md`.
