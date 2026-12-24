# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Reviewing changes

**Start with `testdata/`.** Every language feature in SNGL has at least one fixture in `testdata/*.sngl` that exercises it. Reading those fixtures is the fastest way to understand what a change is meant to do and to spot gaps. When proposing a feature, write the fixture first and let the test framework drive the implementation. Fixtures use directives like `// ERROR(check) "msg"` and `// FOLD(...)` to assert behavior at specific compiler phases — see `internal/testutil/sample.go` for the framework. A fixture written ahead of the lowering that would let a backend emit it carries `// SKIP(codegen) "reason"` (see `design/testing.md`).

Every fixture is written the way `sngl fmt` writes it, and
`TestFixtures` says so, so add one with `sngl fmt` rather than by
hand. A fixture whose exact layout is the thing under test opts out with
`// NOFMT "reason"`; the directive exempts it from that test only, so do not
run `sngl fmt` over the tree while one is in it. An `// ERROR(...)` directive
names the line it sits on, which is why the formatter keeps a comment on the
line it was written on.

## Where the rest is written

**What the language means is `docs/reference/specification.md`**, whose
grammar blocks are generated from `internal/parser/sngl.ebnf`, and how to write
it well is `docs/reference/effective-sngl.md`. Read the spec's section before
changing what a construct means, and change the spec with it. A function is
`func f(…) [T] { … }` or `func f(…) => expr`; `func f(…) -> T` is not SNGL.

**How the compiler holds it is `design/*.md`**: each rule, the bug that
motivated it, and the fixture that pins it. Neither is loaded automatically.
**Read the `design/` file for the area you are changing before you change
it**, and grep `design/` for a function or pass name before concluding nothing
explains it. A note there that only says what a construct means belongs in the
spec instead.

- `design/language.md` — `const`; bodyless components and overrides; events; loops and for-else; view walks (`ir.ViewBlocks`, `blocks.go`); lambda bodies; `match`; payload enums; `async.query`; contexts; formatting an interpolated field
- `design/architecture.md` — codegen registry and models, how each platform translates a `ui.Style`, per-platform details, `ir`/`checker`/`optimize`/`lower` packages and the always-on passes, runtime `pkg/` packages, AST
- `design/stdlib.md` — `lib/` tiers and what each package holds, package docs, library loading/caching/freezing, clones, target nodes and reserved names, `#[builtin]`, marks, scalars, macros, i18n; `sngl:http` and `sngl:json`; `sngl:sql`; `sngl:store/settings` and `sngl:store/secret`
- `design/families.md` — families, data components and records, generated families (`gen.emit`), family inference and membership, `#[family.crosses]`, boundaries and raises
- `design/windows.md` — `root`, artifacts and hosts, `ui.app`, windows, prop reads through an `#id`, self-reference and declarative cycles, view-block state, surface components, build options and `@run`, how each platform shows windows, unavailable targets
- `design/slots.md` — slot types and counts, spreads and variadics, rest slots, entries, fallbacks, `.empty`, slots in runtime instances, populations
- `design/nodes.md` — `#[intrinsic]` and native marks, `go.chan`/`go.select`, element refs and presence, event parameters, handles and prop writes, `#[foreign]`, pure funcs
- `design/instances.md` — body-scoped declarations, `__instN`, override bodies and helpers, runtime instances, render slots, unbound two-way props, bubbletea state/focus, nested funcs
- `design/markup.md` — `sngl:ui/markup`, the `md:` scheme, `md.document`
- `design/images.md` — `ui.imageSource` and each target's answer
- `design/plugins.md` — plugin principles and known gaps
- `design/import-schemes.md` — plugin schemes, `c:`, `openapi:`, `grpc:` and `sql:`
- `design/navigation.md` — `sngl:ui/nav` on each target
- `design/win32.md` — win32gen and its metadata pin, the Go wrappers (`sngl tool cgogen`), the win32 runtime's layout
- `design/types.md` — anonymous and generic structs, constraint functions and aliases, monomorphization, units and their display, member lookup, sized numerics on each target
- `design/generics.md` — agreed, mostly unbuilt: shared code written once (library functions for lowering machinery, generic declarations on Go and Kotlin, bubbletea records)
- `design/testing.md` — fixture directives, goldens and `deny`, recorded runs, the two harnesses, test lowering and test reach
- `design/performance.md` — profiling, the store (`internal/gencache`), what costs, the allocation budget (`TestAllocBudget`)
- `design/trust.md` — grants, `--allow-eval`, fetch gating, the LSP
- `design/ownership.md` — `#[owned]`, `#[retains]`/`#[moves]`, the four lifetimes, `ir.Keyable`, the interpreter's handles and leak check, application teardown, the C target's per-turn arena

**Where a new note goes.** A rule a session must follow whatever it is
working on goes here, in a sentence or two. The reasoning behind a design --
what it replaced, which bug it fixed, which fixture pins it -- goes in the
`design/` file for its area, or in the commit message. Do not append a
paragraph here per change: this file is loaded into every session.

## Rules that hold everywhere

- **`ir.IsConst` asks the declaration, never the inferred purity.** A
  target package's component that says const is inlined into every program
  (strict); one that does not is a body like a program's and may hold state,
  as an override may.
- **Built-ins are declared, not hardcoded.** The compiler finds a built-in by
  its `#[builtin("kind")]` mark, never by name, so every one is shadowable.
- **Every phase after the check works on a build** (`ir.BuildOf`), a view
  that owns what its target reaches; the checked package and the library are
  shared and never written. A declaration found by name (a scope lookup) is
  the checked one: resolve it with `ir.Of` before reading its body or
  writing it.
- **A reference to a declaration is an `ir.Ref`, read as `ref.In(pkg)`**
  under the build's package, or `ref.In(scope)` in a scoped walk's callback.
  `Type.Decl` is one, and an `ir` helper that returns a declaration takes
  the view first (`ir.PayloadEnum(pkg, t)`). `ref.Raw` is for the checker,
  the `ir` package and the interpreter; anywhere else it is counted
  (`TestRawReferenceReadsOnlyFall`) and the count only falls.
- **An AST is immutable once parsed.**
- **A capability not written is not held**: a target that says nothing in
  `#[gen.can]` gets every lowering pass.
- **A walk over a view asks `ir.ViewBlocks`; a walk over everything is
  `ir.Walk`.** Never hand-write a switch over statement kinds. A walk that
  needs what a provider, slot or test override binds asks the scoped walk
  (`ir.WalkScoped`, `ir.RewriteScoped`), never tracks it itself.
- **Write the qualified form of an import** (`ui.text`, `#[marks.builtin]`);
  dot imports are legal but the repository does not use them.
- **A nil `*trust.Policy` refuses everything.**
- **A build of a program that checked clean succeeds or fails with an
  `ir.Declined`** (`ir.Decline` where no more particular type fits); any
  other error from codegen is a compiler fault, and `FuzzPipeline` reports it.
- **A build over its budget is reported, not re-recorded.** When
  `TestAllocBudget` fails, take the cost out; where that cannot be done, tell
  the user what it costs and why, and raise a ceiling only once they agree.
- **A platform translates a `ui.Style` in SNGL**, in its own package, and
  lists each field it cannot express, with a reason, in its `unstyled` const;
  no generator reads a Style field in Go.

## Build & Test Commands

```bash
go install ./cmd/sngl          # build CLI (preferred over go build)
go build ./...                 # verify all packages compile
go tool verify                 # full suite; unchanged packages replay from cache
go tool verify -cover          # rerun every package, measuring coverage
go tool verify -update         # rerecord every package's goldens and recorded runs
go test ./path/to/pkg/...      # test a single package tree
go test -run TestName ./pkg/   # run a single test
go fmt .                       # format Go (run from package dir)
go tool docsgen                # build docs site to _site/
```

`githooks/pre-commit` refuses a commit over the two `verify` steps that fail for
purely mechanical reasons — `go fix` rewriting a loop, `mdox fmt` reformatting a
paragraph — because neither is visible until CI says so. It checks staged files
only and takes about a second. Install it with `git config core.hooksPath githooks`; `git commit --no-verify` skips it.

`verify` runs `go tool deadcode -test` and fails on a function nothing reaches.
Delete it, or, when generated code, a `go:` import or another `GOOS` calls it,
name the package or the function in `internal/cmd/verify/deadcode.go` with how.
CI skips the step (it needs about 5GB), so run `verify` locally before pushing.

`mdox fmt --check` covers every markdown file `verify` finds, a scratch note at
the repository root included, so run `go tool mdox fmt --soft-wraps <file>` on
one before committing it.

WASM build (used by docsgen for playground):

```bash
GOOS=js GOARCH=wasm go build ./internal/playground
```

## Architecture

SNGL is a UI language that compiles to multiple platforms. The pipeline:

```
.sngl source → Parser → AST → Checker → Optimizer → Lower → Platform+Lang Codegen → Output
```

**Public API** is in `sngl.go`: `Parse`, `Format`, `FormatTo`, `FormatExpr`,
`Check`, `Convert`. Keep this file intact as the stable surface.

- `ast/`, `internal/parser/` — syntax, lexer, parser, formatter
  (`internal/parser/sngl.ebnf` is the grammar)
- `internal/checker/` — two-pass type checker producing `ir/`
- `internal/optimize/` — folding, DCE, the per-document `Fold`
- `internal/lower/` — capability-gated IR→IR passes; entry `lower.Lower`
- `codegen/lang/{golang,javascript,kotlin,c}`, `codegen/platform/{html,fyne,gtk4,bubbletea,android,win32}` — generators
- `internal/interp/` — the interpreter, the reference every target is held to
- `internal/build/` — what `sngl generate` runs, shared with the golden harness
- `lib/<path>` is `sngl:<path>`; `lib/platform/<name>` and
  `lib/language/<name>` are the targets; `pkg/<lang>/<name>` are runtimes
  generated code imports

## Tests

- `testdata/*.sngl` — language fixtures, run by the root `TestFixtures`
  (not by `go test ./internal/checker/`); their test functions run on the
  interpreter in `TestRunFixtures`, `SKIP(codegen)` fixtures included.
- `testdata/*.txtar` — codegen goldens (`go test . -run TestGolden -update`).
  Assert generated code with a golden, and absence with a `deny` line, never a
  grep. An archive that does not check lists its errors in `error` lines.
- `cmd/sngl/testdata/*.txt` — CLI script tests, including anything that runs
  generated code.
- Toolchain, browser and gtk4 runs are recorded, in the goldens, the scripts
  and the packages' own records (html, win32, `internal/build`). After a codegen
  change, `go tool verify -update` rerecords all of them (scripts' android runs
  want `ANDROID_HOME` set); `-verify` on one package reruns it whatever its
  records say.
- **A test that reads the checkout through a subprocess says so** with
  `internal/testinputs` (`Packages` for a `go build`, `Tree` for other
  files): CI replays cached results, and go test cannot see what a
  subprocess read (`design/testing.md`).
- **Confirm a new fixture fails when the behavior is reverted.** The `sngl`
  on `PATH` resolves `./cmd/sngl` against the current directory, so run an
  out-of-tree binary out of tree.

## Debugging

Structured logging via `slog` at three levels controlled by CLI flags:

- `-v, --verbose` — Info: phase timing, file discovery, external commands run
- `--debug` — Debug: const folding, dead code elimination, import resolution
- `-q, --quiet` — Error only

`sngl dump` inspects each compiler phase. It ships in release builds but is an
internal debugging tool and unsupported: its output in every format may change
in any release, and it is not snapshot tested --
`cmd/sngl/testdata/dump_every_stage_spew_json.txt` only checks that each stage
and format runs without error. Assert a compiler property with a golden or a
`sngl test`, not with a dump.

```bash
sngl dump --stage parsed  [file|dir]                              # after parse + merge
sngl dump --stage checked [file|dir]                              # after type check
sngl dump --stage optimized --platform html [file|dir]  # after optimization
sngl dump --stage analysis --target web [file|dir]   # CommonAnalysis as JSON, of the root `#web`
sngl dump --stage lowered --after none [file|dir]                 # pre-lower IR
```

The stage is a **flag**, not a positional argument — `sngl dump checked f.sngl`
fails with "accepts at most 1 arg(s)". `--format` selects `sngl` (default),
`spew`, or `json`; `--omit AST,Pos` trims noise. The analysis stage defaults to
`json` instead: it dumps facts *about* a program rather than a program, and
those have no source form — `--format sngl` on it is an error naming the two
that work.

In `json` and `spew` a declaration is written in full once, carrying an
`"(id)"`, and everywhere else it is a reference naming it by that id, its
kind, name and package (`cmd/sngl/dumpomit.go`). A declaration another
package makes -- the library, a directory import (`dir:widgets`) -- is only
referenced.

A positional argument may also be a package rather than a path:
`sngl dump --stage checked sngl:platform/gtk4`. It arrives already checked,
because a library package loads under the rules that permit its own
`sngl:internal/` imports and because a target synthesizes part of it with no
file on disk. `check` and `generate` take one too; `fmt` does not, since it
rewrites files and a package has none.
