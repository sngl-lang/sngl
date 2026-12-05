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
- The shared build, behind `SNGL_SHARE=1` (`1a260de4e` .. `898a33c19`).

### The model as built (`ir/build.go`, comment on `ir.Build`)

- `SNGL_SHARE=1` selects it; `ir.BuildOf(pkg, platform, lang)` picks between `ir.NewBuild` and `ClonePackageFor`. `internal/build.emitTarget` uses it.
- **Marks.** Every Expr/Stmt node, every declaration type and every pointer-held sub-struct (Prop, StructField, EnumMember, MatchArm, SlotContent, Output, EventDecl, Import, Alias, UnitSuffix, Param, SlotDecl, LoopVar, TypeParamSym) has `Frozen bool`. `ir.FreezeShared(pkg)` sets them across the checked package and library once (`Package.Swept`, `DeclInfo.SweptAt`); the sweep walks scopes too.
- **Shell.** `ir.Of(pkg, sym)` is the build's copy of a declaration's own struct, made on first use, stable after. Its directly held lists and sub-structs are the build's; small declarations (var, param, context, struct, enum) are fully owned at once. A func's `Block` / component's `Stmts` is `[]Stmt{&ir.Unloaded{...}}` until owned.
- **Own.** `ir.Own(pkg, sym)` copies the body; in the copy every reference edge names the build's shell and every `*Type` is the build's (`Build.typeOf`). A reader following a reference out of an owned body needs no `Of`.
- **Unreached library declarations** (`unreachedLibrary`, `Build.share`) get NO shell: `of` returns the checked declaration, as the clone shared it. Library package shells' lists hold shells for reached, checked for the rest.
- **Walkers.** `Walk` and `Rewrite` load an `Unloaded` list they are handed and own a shell they enter. `Rewrite` copies a shared node it meets and resolves each visited node's reference edges (`resolveRefs`) when it knows the build: from the package root, a declaration's `Pkg`, or `buildNamedIn` on the first shared node of a bare root. A package walk skips frozen structs and enums. The cloner loads a placeholder before copying it.
- **Loading.** `ir.LoadLists(pkg)` runs in `NewBuild`, at the top of `optimize.Optimize`, after specialization and before each lowering pass; `ir.LoadAll` before codegen and before the interpreted return. Direct body reads in lower/optimize go through `Func.Loaded()` / `Component.Loaded()`.
- **Where `Of`/`Own` is still needed by hand:** code that indexes a callee's body without a walker; scope lookups by name (`pkg.Symbols`), which return checked symbols; lists of imported library package shells; anything comparing or keying by a pointer it got from one of those.

### Checks

- The golden harness's fingerprint guard (`internal/goldentest/library.go`) is the "a build wrote nothing it shares" check. `SNGL_SHARE_WHAT=1` lists the written objects, `SNGL_SHARE_UNSWEPT=1` what the sweep missed, `-golden.fingerprint=each` names the fixture.
- `SNGL_SHARE_RECOVER=1` turns a pass's panic into that fixture's failure with the first non-ir frames. `SNGL_SHARE_REFS=1` traces shared references left after each pass. `SNGL_SHARE_DUMP=dir` writes each failing golden's want/got.
- Survey: `SNGL_SHARE=1 SNGL_SHARE_RECOVER=1 SNGL_SHARE_WHAT=1 go test . -run TestGolden -count=1`
- The temporary env diagnostics go away with `SNGL_SHARE` in step 2.

### State (`898a33c19`, pushed)

Default mode green. Under `SNGL_SHARE=1`, 409 of 712 goldens are byte-identical. Remaining, largest first:

1. About 205 go/gtk4 fixtures: ternary temps `__lt0` -> `__lt2`. Two extra functions with ternaries are lowered and then shaken. Dump `pkg.Funcs` at `lowerTernary` (`internal/lower/ternary.go`) in both modes and diff.
2. "a build wrote the library": builtin methods `format` and `or` are changed in place, and their receiver param `x` is unfrozen and no longer reached. `internal/lower/builtin_methods.go` `visit` writes `fn.Name`/`fn.Receiver` on `call.Func`; it now maps through `ir.Of` first, so find the other writer, and why the sweep misses the receiver.
3. About 25 "ir.Walk and ir.Rewrite diverge" in lowered IR on gtk4/win32 (`walkDivergence`): likely the rewriter's skip of frozen structs/enums, or its copy of a shared node, where `Walk` does neither. Make them agree.
4. Eight `Walk: unhandled *ir.Unloaded` (a pass built a list around an unread body) and one `foldStmt: unhandled *ir.Unloaded`.
5. A few c/gtk4 `__r0` renames (a duplicate declaration seen by reserved names) and android import/order differences.

### Order of work

1. Drive the golden suite to zero differences under `SNGL_SHARE`. Then fixtures, CLI scripts, and the other `ClonePackageFor` callers (`cmd/sngl/dump.go`, `docs/docs.go`, `internal/interp/session.go`, `lsp/color.go`, `playground/api.go`, snapshot, fixtures, testlaunch, `internal/optimize/optimize.go`, `internal/testutil/roots.go`) moved to `BuildOf` or justified.
2. Flip the default; delete `ClonePackage*`, `SNGL_SHARE` and the temporary diagnostics; keep the fingerprint guard; delete pass-local clones that existed only because later passes mutate in place.
3. `RewriteTypes` as a walk over what the build owns.
4. Collect into `DynScope`: build options, async color, override selection.
5. Real sharing: codegen stops requiring every reached body loaded (`ir.LoadAll`). Until then this stage copies about what the clone did, and the gain is the ownership model.
6. Docs (`design/architecture.md`, `design/performance.md`, the CLAUDE.md rule "every phase after the check works on a copy"), full `go tool verify` (read its own exit and FAIL rows), final measurement against the `67fcaef06` baseline with benchstat (the harness is the session's gitignored `tmp/perfbase/run.sh`: the root `BenchmarkEmit` and golden-suite profiles; rebuild it from `design/performance.md` if absent), the MR description, and delete this file.
