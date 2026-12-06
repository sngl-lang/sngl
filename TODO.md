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

### Decided (2026-12-06)

The owner chose the reference type over a copy-on-write `Rewrite` alone: "1 sounds like the way to go for correctness, performance, and regressions." A target will later hold more than one platform, where a reference must resolve through scope anyway, and the library must then lower the same for every program.

### Done since

- `ir.Ref` (`bf1b4d20a`): the cross-declaration reference fields are `ir.Ref`, read as `ref.In(pkg)` or `ref.Raw`. Converted by `tmp/reftool` (gitignored; `go run ./tmp/reftool Struct.Field ...` rewrites reads, writes and literals from type information, and `tmp/reftool/fixsym.py` turns `RefTo` into `SymRef` where the field is a `Symbol`). Behavior is unchanged while a build owns every body it reaches.
- `TestRawReferenceReadsOnlyFall` (root package) holds the `Raw` reads after the check at zero in lowering, the optimizer and `internal/build`, and at ten in codegen, which stay: an output block's option read before any build exists, and the build-time scheme intrinsics the interpreter runs. A free function took a `pkg` parameter (`tmp/plumb`), a method its pass's or generator's package, a callback a closure; `codegen.IntrinsicEmitter` and `LangTranslator.TranslateIRLiteral` take the package too.
- Two wrong answers the conversion surfaced, both a checked declaration met where the build's was read: a platform's protocol function comes off the library as loaded (`Features.connect`, `Features.platform`) and `protocolSplice` now resolves it with `ir.Of`; a family read off a type (`ir.TypeFamily`) in `DataFamilies` is read under the build. The second is `Type.Decl` (step 2) showing itself.
- `Ref.In` stays a lookup: made to create the build's copy as `ir.Of` does, a parameter of a function the build shares whole got a copy its body does not name (win32 goldens).

- `Type.Decl` is an `ir.Ref[Symbol]`, read as `t.Decl.In(pkg)`; the ratchet counts it. Codegen keeps ten reads as stored, all the interpreter's or before a build. Converting it showed a build adopting the checked `Request` and `Response` of `sngl:http` into its own struct list beside its copies (the second tree-shake read a type's declaration as stored); one recorded bubbletea test program's declaration order moved when it stopped.

- The `ir` helpers that return a declaration read off a type or a reference take the view first (`ir.PayloadEnum(pkg, t)`, `UnitDeclOf`, `CStructOf`, `CopiedStruct`, `Func.RecvDecl`, `ReleaseOf`, `RetainOf`, `TypeFamily`, `ResolveMethod` and the format and constraint helpers over it, `StaticCallee`, `SetContextArg`, `Call.ParamFor`, ...). A nil view reads as stored: the interpreter, and checker helpers with no package in reach. Not converted: `ReachedHandles`, whose map is keyed by the stored `*Var`.

### Order of work

1. **Type equality across a checked declaration and a build's copy.** `sameDecl` has no view and matches a program's declarations by pointer (a library's by package and name), so a build's copy must record the checked declaration it came from before a type naming one can equal a type naming the other. The `Type` methods that answer from a declaration's contents (`ir/types.go`, 33 reads as stored) have no view either: fine while a build's types name its copies (`Build.typeOf`), to be audited when a shared body's types name checked ones.
2. **`ir.DynScope` as a view**: give it the build so a scoped walk's callback reads `ref.In(scope)`, which is where a platform picked inside a target would be told apart.
3. **Share a body the build only reads.** With every read under a view: a shell keeps the checked body until a walk that writes enters it; `ir.Walk` is read-only by contract and `ir.Rewrite` copies the path to a node its callback replaces. The guard (`-golden.fingerprint=each`) names each callback that writes a node in place; convert those. Measure with the instrument in `tmp/cow/zz_stats.go.txt`.
4. **A library lowered the same for every program**: move the program's facts off the library's declarations (`RuntimeInstance`, pruned events, inlining decisions, renames, counters) into the build; the instrument's `differ` count per target is the measure.
5. Before merge: `go tool verify` (read its own exit and FAIL rows), the measurement again, the MR description, and delete this file, moving what is still open into `ISSUES.md`.

### Smaller things open

- `sngl dump --format json|spew` now prints a reference as `{"Raw": ...}`; flatten it in `cmd/sngl/dumpomit.go`.
- `ir.ClonePackage` has one caller left, the optimizer's probe fold (`evalNativeRounds`), which forks a build's own state.
- A check merging overrides into an open target package while a build reads it: the clone had the same window, shorter.
