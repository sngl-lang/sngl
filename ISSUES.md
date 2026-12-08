# Issues from the newcomer tutorial walk

Found by walking `docs/learn/getting-started.md`, the Tour (`docs/learn/_tour.md`)
and the pages they link to as a newcomer: fresh `claude -p` sessions reading
only `docs/`, in an empty directory outside the checkout, with a clean module
environment. Two passes completed; a third was killed for low memory. Items
marked *reproduced* were confirmed by hand; the rest are from the passes'
reports.

## Decisions needed

- **No documented way to save a list when it changes.** The persistence
  section of getting-started, effective-sngl's "Reacting to a change" and the
  spec's "Variable handlers" all teach `var … @change { … }`, which has been
  replaced by `effect(on=)` but still checks. `effect(on=todos)` over a
  `list[Todo]` is refused: "an effect's `on` is the identity of its lifetime,
  so it must compare alike on every target, and list[string] does not".
  Wrapping it in an anonymous struct literal, `on={todos=todos}`, is refused
  the same way, naming the field: `list[string] (field todos of struct __anon_todos_fc0e38) does not`. A key like `{n=todos.length}` would
  check but misses a toggle that changes no length.

  *Decided:* an effect reports writes. `effect(on=todos, @update(t) { … })`
  runs after a write to what `on` reads, whatever its type; a list held in a
  cell also reports `@insert`, `@set`, `@remove` and `@clear`, and a key that
  does not compare may not handle `@mount`/`@unmount`
  (`lib/builtin/effect.sngl`, `testdata/effect_update.sngl`,
  `testdata/error_effect_changes.sngl`). Both are lowered by passEffect on
  every compiled target, android included, where DisposableEffect keeps
  `@mount`/`@unmount` (`testdata/effect_update.txtar`,
  `testdata/effect_changes.txtar`, `cmd/sngl/testdata/effect_update_runs.txt`,
  `cmd/sngl/testdata/effect_changes_runs.txt`). Under a loop, an element bound
  with `&` is a cell per copy (`testdata/effect_per_copy.txtar`); one bound by
  copy is refused as a key, since nothing writes it. getting-started,
  effective-sngl and the spec teach it, and `var … @change` is refused naming
  the effect that replaces it (`testdata/error_var_handler.sngl`).
- **Clone URL.** `installation.md` says
  `git clone https://github.com/sngl-lang/sngl.git`, but the module is
  `duckfam.us/sngl` and origin is `git.duckfam.us`. Which is canonical?

## Compiler and runtime bugs

### Break a tutorial program

1. **html: a checkbox in a `for` can't be checked** (*reproduced*; a
   concurrent session is fixing it). The handler is handed the DOM `Event` and
   reads `__event.checked`, so `done` becomes `undefined` and the re-render
   unchecks the box. Breaks the getting-started todo app, Tour lesson 15
   "Lists" and effective-sngl's todo pattern (`checked=… @change { …!! }` hits
   the same listener).

   ```sngl
   struct Item { done bool = false }
   ui.window {
       var items list[Item] = [Item{}]
       for var &item = items { ui.checkbox(:checked=item.done) }
   }
   ```

2. **`var … @change` never fires on assignment** (*reproduced*). Superseded by
   `effect(on=)` but not removed: it checks, and on Go it is wired only into
   the exported `SetX()` setter, never into the program's own writes; gtk4
   emits it nowhere; the interpreter does not run it
   (`testdata/test_data_events.sngl` says so). It should be refused, or
   removed with the docs above.

3. **`sngl run` can't build a program with a local `go:` import.** It builds in
   `~/.cache/sngl/build/run/<hash>` with `module tmp` and no `replace`, so the
   import `sngl check` resolved fails: `package myapp/store is not in std`.
   With a dotted module path it goes to the proxy and 404s. May interact with
   `SNGL_HOST_GO_MOD=` (empty) in the test environment; check under a normal
   one. Repro: the persistence section of getting-started.

4. **The persistence program won't build as a Go server for html** (`go.main { html.server { … } }`):
   `route / has a server-side action, so window "" is rendered per request — but a conditional or loop in it re-renders on the client (__renderSlot0), and route mode cannot emit both`.
   The message also leaks `__renderSlot0` and names the window `""` though it
   has a title.

5. **Kotlin miscompiles a `go:` import instead of refusing it.**
   An android build of the persistence program exits 0 and emits
   `remember { Load().toMutableStateList() }` with no import and no `Save`.
   The html static site refuses the same program with a clear error.

6. **Bare `sngl generate` loses a build** (*reproduced*). With
   `output { go { bubbletea fyne } }`, both write `model.go` to the same
   directory and fyne's silently replaces bubbletea's; the output lists
   `model.go` twice. There is no per-target output directory option. The
   tutorial's own `output` example and Tour lesson 05 trigger it.

7. **Wrong default packages** (*reproduced*).
   - gtk4 generates `package main` with no `main()` into `-o ./ui`: neither
     importable nor buildable (`function main is undeclared in the main package`).
     `--opt package=ui` works. bubbletea, fyne and html default to `ui`.
   - Kotlin defaults to `package test.sngl.app`; so does android's
     `--opt main=true` project (namespace and applicationId too).

8. **bubbletea layout and widgets.**
   - An `input` in an `hbox` is padded to the terminal width, so the sibling
     button is off-screen (todo app "Add", Tour 10, 15). Tab+Enter still
     presses it.
   - Assigning `""` to a `:value`-bound var doesn't clear the text input, and
     the stale text writes back on refocus.
   - A checkbox draws no checked/unchecked glyph; Space toggles state that is
     never shown.
   - `hbox` gap is ignored: Tour 23 renders `> -1 + Reset`.
   - Long text is clipped, not wrapped (Tour 27).
   - Tour 36's 240×160 canvas fills the terminal with background and hides the
     buttons.

9. **`sngl test` off the interpreter.** effective-sngl's Testing examples pass
   on the default `none` runner and fail elsewhere:
   - element refs: html `Cannot read properties of undefined (reading 'value')`;
     Go `c.displayValue undefined (type *Model has no field or method displayValue)`;
   - `t.tick()`, `t.test(…)`, `t.must`: html `t is not a function`; Go
     `cannot call t (variable of type *testagent.T)`;
   - text output hides the failure reason on html (only `--format json` or
     `-v` shows it), and names are mangled: `/Increments`, `html//Ticks`;
   - `--platform all` summary counts don't add up (`2 tests, 4 failures`).

10. **Refs in a `for`.** On the default runner a ref in a loop over a list that
    started empty is nil after a push (`cannot select field "value" on <nil>`);
    starting non-empty works. `c.row.length` is refused
    (`no member "length" on component checkbox`) although effective-sngl says
    such a ref is a list.

    ```sngl
    component L ui.node {
        var names list[string] = []
        for var n = names { ui.text #item(value=n) }
    }
    func testRef(t test.Test, c L) {
        c.names.push("c")
        t.assert(c.item[0].value == "c")
    }
    ```

11. **Android Compose state**: the todo app's checkbox writes
    `todos[i].done = on` on a `data class` with `var` fields inside a
    `mutableStateListOf`, which Compose does not observe. Judged from the
    generated code; not run.

12. **html `ui.modal` is always visible**: the overlay's inline
    `display:flex` overrides the `hidden` attribute it is toggled with
    (effective-sngl "Modal open/close").

### Smaller

- `sngl lint` is listed in `--help` and fails `lint: not yet implemented`.
- Bare `sngl doc` opens a TUI and fails without a TTY, though its help says
  "Show stdlib component index"; `sngl doc fyne` falls back to text.
- `sngl preview` stops reloading after a rename-style save (`sed -i`, most
  editors) and stays stale after later in-place writes. Its sidebar says "No
  app state defined" for a window with a `var`, and lists a `fyne (none)`
  target.
- android `--opt main=true` writes `gradlew` mode 0644, as a curl-download
  script with no wrapper jar.
- `cannot initialize list[Todo] with list[Todo]` when a SNGL `Todo` meets
  `store.Todo`: the two names should be qualified.
- A missing closing brace reports `unexpected "EOF"` at the wrong line with
  about fifty expected-token names.
- `sngl run` reports `Error: go: exit status -1` when the built app is killed,
  blaming `go`.
- Errors print twice (`Error: X` then `X`).
- Generated Go exports internal names (`Visible__inst0`, `SetVisible__inst0`,
  `Measurement`).
- Go: a program declaring its own `unit measurement { … }` beside `sngl:ui`
  emits two `type Measurement` declarations ("Measurement redeclared in this
  block"), and ui's fields then read `.Rem` off the program's.
- Go: a directory package's `func ping() {}`, called as `base.ping()` from a
  handler, is called and never declared ("undefined: ping"); written in the
  program itself, the call and the declaration both go.
- html emits `<input type="">`.
- html: a local named like a var of its component reads the var: `var b = bumped(p)` in a method of a component declaring `b` emits `state2.b` for the
  local. design/plugins.md records the same gap on the Go mutation targets.
- android: an empty map literal as a state var's initializer, `var mm map[string, Row] = {}`, comes
  out as `mutableStateOf(mapOf())`, which Kotlin cannot type.
- android: a field written through a list held in a state struct,
  `t.kids[0].label = "z"`, is written in place on a read-only `List` element
  and does not compile ("actual type is 'kotlin.Unit'").

## Left over from the build configuration redesign (#289)

A program says what it builds with roots: `ui.app`, or artifacts (`go.main`,
`go.library`, `c.main`, `android.app`, `html.site`) holding hosts
(`gtk4.app`, `fyne.app`, `win32.app`, `bubbletea.program`, `html.server`).
`output`, `--lang`, `PLATFORM` and `LANGUAGE` are gone. What the series left:

- **Names.** A platform's identity is `gtk4.platform`, where the design said
  `gtk4.host`.
- **Options are still declared in three places.** A build reads the unexported
  `_options` of `sngl:builtin`, the language's node and the platform's, and an
  artifact's props repeat the ones it lets a program write. The schema should
  be the artifact's and the host's own props, and the nodes then hold only
  capabilities and the identity.
- **`ui.app`.** `menu` is not forwarded: a slot of `menuItem` data cannot be
  handed on to another component's slot. `id` reaches android's `package` only,
  and `color` is android's hex string, not a `color`. Its content cannot hold
  state its own props read (`title="Count {count}"` with `var count` in the
  block), as for `ui.window`. A `ui.app` beside explicit roots builds the app
  under `--platform` and the roots with no flags, which nothing specifies.
- **`--platform` takes one platform**, not a list.
- **`build.opt`** marks a `const`; a `component const` and a list value are not
  done.
- **`host`** is provided by no host: with one host to a build the root value is
  the host's. A host providing it to its content is for several hosts in one
  binary, which wants `sngl:cli` (`cli.app`, `cli.command`) first.
- **gtk4 and win32 are configured for one language per check**, the first
  host's artifact's.
- **`sngl generate` of several roots writes them into one directory.**
- **android.** A program that imports a Go package is built with a gomobile
  library (`codegen.LanguageChooser`), which holds only its funcs with basic
  signatures: a call into the package from a handler or a view is refused, and
  so are a canvas and `sngl:ui/nav` beside the import. Nothing builds the
  library in a test (`gomobile bind` is not run at generation). The intent
  beyond that is an Android-shaped app (activities, permissions, intent
  handlers). An android library artifact, to embed the screen in another app,
  is `--opt main=false` for now.
- **`sngl run --interpret`** takes `--platform` and no `--target`, and only
  fyne has a worker for it.
- **`sngl tool rf`**, AST refactoring commands in the manner of rsc.io/rf: the
  migration ran on throwaway regex scripts, which misread a second window under
  a root provider, a window in an imported package and a prop named like an
  `#id`.
- **`nav`** was fitted to the window as it was, and a `sngl:ui/desktop` package
  may hold what does not apply to every platform (`ui.window` fits html and
  android poorly).
- Scripts in `cmd/sngl/testdata` that test compilation rather than the CLI
  belong in `testdata/`.

## Unreachable Go

`go run golang.org/x/tools/cmd/deadcode@latest -test ./cmd/... ./internal/... ./codegen/... ./ir/... ./lib/... ./docs/... .`
reports 732 functions no `main` or test reaches (2026-12-07, linux/amd64).
Most are not dead:

- **Called by generated code, which the tool cannot see** (669): the gtk4 cgo
  wrappers (`lib/platform/gtk4/cgo`, 485) and the runtimes under `pkg/go`
  (`tui` 110, `i18n`, `fynelayout`, `snglgrpc`, `sngljson`, `cbind`, …).
- **Called from SNGL through a `go:` import or built for another target**:
  `docs` and `docs/lookup` (the website and the doc browser evaluate them),
  `internal/playground` (`GOOS=js`), and the public API in `sngl.go`
  (`FormatTo`, `FormatExpr`, `FormatType`).

Worth reading one by one, about 30: `cmd/sngl` `moveFile`; `codegen`
`GeneratedInputs`, `ModelFieldRef`; `codegen/lang/c` `FuncName`;
`codegen/lang/kotlin` `KtIRContext.pkg`; bubbletea's `loopVarUsed` and its
`internal/asynchook`; fyne's `windowPascal`, `windowBuildFunc`, `listElems`;
`codegen/scheme/golang`'s `TypeMapper`; `checker.componentOfIdent`;
`internal/docsite` `Highlight`, `HighlightSNGL`; `internal/interp`
`VarKey.String`, `restOf`, `SetComponentVar`; `lspcore.AnalyzePackage`;
`internal/optimize` `walkAllExprs`, `cloneStmt`;
`formatter.writeStructBodyItem`; `testutil.GUIRenderSkipReason`; `ir.Own`.
Adding `deadcode` as a `go tool` and a list of the reached-from-elsewhere
packages would let `verify` hold the count.

## Left over from the Style series

- Every lowering pass before LibFuncs never sees a library helper's body:
  NoStructSpread was moved after it, and nothing in `lib/` needs another yet.
- A map's `==` is the host's on every target, and the interpreter does not
  answer it either.
- gtk4 sets a box's `orientation` through GIR's own call, which an
  orientation written after the runtime has laid the box out would lose (every
  override writes it before the look today), and a widget's expand carries up
  to its ancestors as GTK carries it.
- A zero `borderWidth` drew a border on bubbletea while
  `TestReactiveStyleRunsInTheEmittedProgram` said so; it is fixed, but how
  `verify` passed over that test is not known.
- `match` has no guard pattern (`var n if n > 10`), and no option-unwrapping
  syntax of its own beyond `match var v = o`.

## A library lowered once

A library declaration a build writes out reads the same in every golden
build of one target, measured by hashing each library function and component
on a build's own lists after its second optimize and comparing across the
suite's builds of that target. Two builds made under other options
(`gtk4_go_direct_runs`, `reserved_names_output_option`) are another
configuration and not counted. What still differs:

- **A struct renamed on a collision** (three: bubbletea `applyStyle`, win32
  `paint` in both languages). `promoteForeignStructs` renames `draw.Style` to
  `Style__draw` only in a program that also declares `ui.Style`. Renaming it
  whenever the library holds both was tried: win32's fell to none, but the
  name is written only when the struct is promoted, and fyne, bubbletea and
  android each write a canvas `Style` of their own by name when none is
  declared (`canvasutil.StructDecls`), which then stood beside
  `Style__draw`. What settles it is a library struct spelled by its package
  in every program, as C spells one (`s_ui_draw__Style`), and those three
  declarations gone; that renames types in every Go, Kotlin and JavaScript
  output.
- **A constant handed to C** (one: gtk4/c `setEntryText`) is the
  application's, made once, unless the function is reached from an `@run`
  handler, which may run after teardown (`releaseTemps.local`). Left alone:
  `@run` is to be replaced.
- **A function made per instance** (`choose__inst0`, `commit__inst0`,
  `__drawing0_paint_handler`: seven) carries its library's package and is
  the program's: an override's helper spliced for one instance.
- Not written out, so not counted, but true of the declarations a build
  holds and does not emit: an unprovided context folded into each read
  (`UnprovidedContext`; android `ui.button`, `ui.text`), an event nothing
  hears pruned (bubbletea `Widget`), a component specialized for its
  override (`ui.avatar`), a method left under its declared name where every
  call of it was inlined (`int.format`). A library lowered once gives each
  up or leaves it to a step that runs per program.

Smaller, from the same work:

- `ir.ClonePackage` has one caller left, the optimizer's probe fold
  (`evalNativeRounds`), which forks a build's own state.
- A check merging overrides into an open target package while a build reads
  it: the clone had the same window, shorter.
- A function lowering first reaches at a late pass has not been through the
  earlier ones; nothing in `lib/` differs for it today.

## Docs gaps still open

- **Platform options offline.** getting-started now points `--opt` at
  `/platforms/index.html`, which only the site build generates;
  `sngl generate --help` lists no keys, and `sngl doc <platform> platform`
  (which lists some) is mentioned nowhere.
- **Android embedding** has no Gradle snippet or versions (material3 ≥ 1.3
  for `PullToRefreshBox`, activity-compose, the Compose compiler plugin), and
  `--opt main=true` producing a whole project is undocumented for android.
- **gtk4 embedding** has no host API: a program's build attaches its windows
  to the application it runs, and has no `BuildUI` as fyne's has.
- **Tour lesson 34** never says where translations come from, so the `es-MX`
  block shows English.
- **"Use a persistence package for that platform"** (getting-started) has no
  pointer to one.
- `installation.md` gives no expected `sngl version` output; a source build
  prints `sngl dev (commit none, built unknown)`.
- The "module proxy cannot serve … builds against the latest sngl runtime"
  warning a source install from a dirty tree prints is explained nowhere.
- `sngl test --platform android` runs Gradle; nothing says what each test
  platform needs.
- effective-sngl uses `email.length()` while the tutorial and Tour use
  `todos.length`; nothing says both work.
- The getting-started and Tour Go snippets in islands are indented with
  spaces, not gofmt tabs.

## Environment only

- No Android device; an emulator run in the killed pass did build, install
  and launch the hello and todo apps.
- Wayland: `grim` and `x11grab` give no screenshot and `xdotool` sees no
  windows, so fyne and gtk4 were judged by starting and staying up.
- The `Gdk-WARNING … org.freedesktop.portal.Inhibit` line comes from the
  session.
- The proxy warning above came from a binary built from a dirty tree.
