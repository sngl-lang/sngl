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

### State (`68271574a`: verify green, measured)

Total change against the `67fcaef06` baseline (benchstat, 6 runs, 25 example/target pairs). Bytes and allocations are deterministic; time is from two runs:

|                                       | bytes  | allocations | time, idle run at `2e87556e0` | time, run at `68271574a` |
|---------------------------------------|--------|-------------|-------------------------------|--------------------------|
| `Emit` (one target, geomean)          | -31.0% | -8.2%       | -29.5%                        | -22.3%                   |
| `EmitAll` (all targets of an example) | -23.3% | -5.7%       | -21.0%                        | -8.6%                    |
| golden suite, wall                    |        |             | 85-87s -> 54s                 | 58s                      |

The run at `68271574a` was on a slower machine state: its controls, code this branch does not change, read `Parse` +13% to +23% and `Check` +31% in time with bytes equal. `ir.Ref` added no allocation (bytes and allocations equal `2e87556e0`'s to half a percent); its lookup is about 3% of the golden suite's CPU in a profile. Repeat the timing on an idle machine before quoting a time figure for the head (`sh tmp/perfbase/run.sh`).

### What was measured, and what it says about one library

Taken over the golden suite with a throwaway instrument (the session's gitignored `tmp/cow/zz_stats.go.txt`: hook `ir.RecordLowered` after the second `optimize.Optimize` in `emitTarget`, report from a test that runs last):

- The library is 50% of the IR in a build of pokedex and 85-95% in a small program for gtk4 or win32.
- About four in five library declarations a build copies leave the pipeline exactly as checked. Not copying them is the open half of this work.
- 5-15% of library declarations lower differently for two programs of one target: `RuntimeInstance`, pruned events, whether a callee was inlined, a rename out of the program's way (`plus__r0`), counters (`__effect3`), and whether the declaration was live at all. So a library lowered once per target and shared is not sound today.

### Decided (2026-12-06)

The owner chose the reference type over a copy-on-write `Rewrite` alone: "1 sounds like the way to go for correctness, performance, and regressions." A target will later hold more than one platform, where a reference must resolve through scope anyway, and the library must then lower the same for every program.

### Done since

- `ir.Ref` (`bf1b4d20a`): the cross-declaration reference fields are `ir.Ref`, read as `ref.In(pkg)` or `ref.Raw`. Converted by `tmp/reftool` (gitignored; `go run ./tmp/reftool Struct.Field ...` rewrites reads, writes and literals from type information, and `tmp/reftool/fixsym.py` turns `RefTo` into `SymRef` where the field is a `Symbol`). Behavior is unchanged while a build owns every body it reaches.
- `TestRawReferenceReadsOnlyFall` (root package) holds the `Raw` reads after the check at zero in lowering, the optimizer and `internal/build`, and at ten in codegen, which stay: an output block's option read before any build exists, and the build-time scheme intrinsics the interpreter runs. A free function took a `pkg` parameter (`tmp/plumb`), a method its pass's or generator's package, a callback a closure; `codegen.IntrinsicEmitter` and `LangTranslator.TranslateIRLiteral` take the package too.
- Two wrong answers the conversion surfaced, both a checked declaration met where the build's was read: a platform's protocol function comes off the library as loaded (`Features.connect`, `Features.platform`) and `protocolSplice` now resolves it with `ir.Of`; a family read off a type (`ir.TypeFamily`) in `DataFamilies` is read under the build. The second is `Type.Decl` (step 2) showing itself.
- `Ref.In` stays a lookup: made to create the build's copy as `ir.Of` does, a parameter of a function the build shares whole got a copy its body does not name (win32 goldens).

- `Type.Decl` is an `ir.Ref[Symbol]`, read as `t.Decl.In(pkg)`; the ratchet counts it. Codegen keeps ten reads as stored, all the interpreter's or before a build. Converting it showed a build adopting the checked `Request` and `Response` of `sngl:http` into its own struct list beside its copies (the second tree-shake read a type's declaration as stored); one recorded bubbletea test program's declaration order moved when it stopped.

- The `ir` helpers that return a declaration read off a type or a reference take the view first (`ir.PayloadEnum(pkg, t)`, `UnitDeclOf`, `CStructOf`, `CopiedStruct`, `Func.RecvDecl`, `ReleaseOf`, `RetainOf`, `TypeFamily`, `ResolveMethod` and the format and constraint helpers over it, `StaticCallee`, `SetContextArg`, `Call.ParamFor`, ...). A nil view reads as stored: the interpreter, and checker helpers with no package in reach. Not converted: `ReachedHandles`, whose map is keyed by the stored `*Var`.

- `ir.DynScope` is a view: a scoped walk reads what it meets under its scope, and a callback can (`ref.In(scope)`).
- `sngl dump --format json|spew` writes a reference as the declaration it names.

### Measured (2026-12-06): what sharing unread bodies would return

By body size, not by count, what a build copies of the library and leaves unchanged is 21-27% for gtk4 and win32, about half for html, android and bubbletea, 71% for fyne, 37% over the golden suite (`tmp/cow/size-report.txt`); the copy is about a fifth of `Emit`'s CPU. So the ceiling is under a tenth of a build. The experiment (`tmp/cow/lazy-experiment.patch`: bodies left checked until `Rewrite` sees a replacement, shells made for all of reach up front) met its first pass that rewrites under a node a read-only walk found (`passLoopIdentity`) at once. Recorded in `design/performance.md`; not pursued unless the owner asks.

### Order of work

1. **A library lowered the same for every program**: move the program's facts off the library's declarations (`RuntimeInstance`, pruned events, inlining decisions, renames, counters) into the build; the instrument's `differ` count per target is the measure (`tmp/cow/zz_stats.go.txt`). This is what a target holding several platforms needs for correctness, and what would let a process (the golden suite, the LSP, `sngl test`) lower the library once per target. Needs the owner's go-ahead on scope: it changes what several passes write.
2. Before merge: `go tool verify` (read its own exit and FAIL rows), the measurement again against `67fcaef06`, the MR description, and delete this file, moving what is still open into `ISSUES.md`.

### Smaller things open

- `ir.ClonePackage` has one caller left, the optimizer's probe fold (`evalNativeRounds`), which forks a build's own state.
- A check merging overrides into an open target package while a build reads it: the clone had the same window, shorter.
