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

- **A function value holding null is not null on a compiled target**
  (*reproduced*). `var cb func(n int) = null` then `cb == null` is true on the
  interpreter and false on html, bubbletea, fyne, gtk4 and android: each spells
  null of a func type as a function that does nothing
  (`ir.IsNullToFuncConv`), so that calling it is safe, and the comparison then
  meets a function. A null written where the comparison can see it, a call
  site's `report=null` on a spliced component included, is folded and right;
  a var, a struct's field and a prop of an instance built at run time are not.
  The interpreter's half is `testdata/func_null_call.sngl`. Holding a real null
  means guarding each call through a value that may be one.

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
       for var &item = items { ui.checkbox(checked=&item.done) }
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
   - Assigning `""` to a `value`-bound var doesn't clear the text input, and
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
- **Options are still declared twice.** A build reads the language's node and
  the platform's, and an artifact's props repeat the ones it lets a program
  write. The schema should be the artifact's and the host's own props, and the
  nodes then hold only capabilities and the identity.
- **A target node's override for the other tier has no reader.**
  `component platform[static.language](listen) { … }` (`addNodeOverride`)
  existed so html could serve a static site's directory; that command is
  `html.site`'s now, as every command is its artifact's, and no library
  package writes one. It can be removed from the language, or kept for what
  a node's body may come to hold.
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

# Open from the Cog Feed native app

What the branch that built SNGL's side of Cog Feed left open, carried from its
`TODO.md` as that file stood when the branch merged. Nothing here was
re-checked against the tree at that merge.

[cog-feed-sngl](https://git.duckfam.us/jj-software/cog-feed-sngl) is a
podcast / video / RSS client written in SNGL for gtk4, Android and bubbletea.
Its `DESIGN.md` and `design/mockups/` say what it looks like; this is what
SNGL needs for it, roughly in the order the app needs it.

The app keeps playback and background work out of SNGL on purpose: a Go
"core" and a native shell per platform own the player, downloads and sync,
and the SNGL program is a client of two gRPC services the core serves
in-process. So most of what follows is general-purpose — importing a
service, showing a native widget, a slider — not media-specific.

## Build and embedding

- **`go:` importer: constants and enums.** Exported Go constants aren't
  imported, so a program compares a facade's status field against bare
  literals (cog-feed-sngl `app/main.sngl`, `core/ui`'s `Session*`
  constants). Import typed and untyped constants of supported types. Also
  recognize a Go enum, a named integer type with a `const` block of that
  type (`type Status int; const ( StatusUnknown Status = iota; … )`), as an
  SNGL `enum`: struct fields and results of that type take it, and `match`
  and `==` read its members by name. Values crossing to android's golib
  stay integers. *Const import has coverage*
  (`internal/optimize/goimport_kotlin_const_test.go`); enum recognition and
  the `core/ui.Session*` use still to confirm.
- **A const func returning a spread struct folds to `null`.**
  `const func f(s ui.Style) ui.Style { return ui.Style{...s, padding = null} }`
  called with a literal style emitted `styleModifier(null, true)` on android,
  which did not compile. android's `withoutPadding` (`style.sngl`) copies
  and assigns instead.
- **android: a branch with a `var` loses the window inset.** A `var`
  declared inside an `if` at the window's root moves that branch into a
  helper composable (`screen.go`'s `sub.atRoot = false`), so its nodes skip
  the root's `safeDrawingPadding` and draw under the status bar.
  cog-feed-sngl `app/main.sngl` hoists `var tab` to the window to dodge it.
  The helper should carry the root's inset when it is the window's content.
- **A navigation bar.** `ui.tabs` draws a strip above its panels
  (Android: a `TabRow` at the top); an app whose tabs are its main
  navigation wants Material's bottom `NavigationBar` on Android, a sidebar
  or header switcher on gtk4, and a key-driven strip on bubbletea.
  cog-feed-sngl `app/main.sngl` stands in with a row of buttons. A
  `ui.tabs` variant (`navigation`) or a `nav.bar` would do.
- [X] **`go:` importer: keep Go field names.** Go writes a field of a struct
  a `go:` import declares by its `Foreign.Name`, so `URL` and `TLS` are no
  longer `Url` and `Tls` (`testdata/go_import_field_names.txtar`); the
  initialisms entry was the same bug. cog-feed-sngl's `core/ui.Reader.Link`
  and `core/ui.Login`'s `Page`/`Code` could take their names back.

## Calling Go and gRPC

- **`grpc:` scheme importer** (#86), built like `openapi:`: a struct per
  message, an enum per enum, a function per RPC, Go and Kotlin clients
  generated by a recorded `gen.exec`. *Base landed*: importer, `.proto`
  package import (`322e4b414`) with its imports (`3bf9bd049`), and streaming
  method calls (`9ec055a62`). Remaining is the host channel and full type
  coverage below.
  - [X] Read vs write from `option idempotency_level = NO_SIDE_EFFECTS` —
    a unary read method is also an `async.query` component
    (`cmd/sngl/testdata/grpc_runs.txt`).
  - **Server streaming as a live value** whose `inFlight` never latches
    (#86's comment). The app's `WatchState` (player position, 2 Hz) and
    `WatchDownloads` are the main consumers, so a value arriving should
    update only what reads it (#314, #315). *Streaming calls themselves
    landed* (`9ec055a62`, `ff63ab792`); the live-value binding (#314/#315)
    is the open part.
  - **Host-supplied channel.** The app's UI dials a service in its own
    process, not a URL: a context (like `openapi:`'s `server`) the host
    can fill with a Go `grpc.ClientConnInterface` / Connect `HTTPClient`,
    or a Kotlin `ManagedChannel`, before the root renders.
  - [X] Status codes onto `async.FailureKind` as #86 lists (`grpc.classify`).
  - oneof (`View`), `optional`, `map<string,string>`, `bytes`,
    `google.protobuf.Timestamp` → `time.datetime`.
- **Request timeout** on async calls (#310). A `Lifetime` ending already
  cancels the request on every target (`async_lifetime_cancels_runs.txt`);
  `lib/http/doc.sngl` lists a timeout under "Not yet".

## Widgets

- **`ui.slider`** — `value ref[float]`, `min`, `max`, `step`, `@change` on
  release and `@input` while dragging, and display-only `marks` (ranges
  with a variant) so a seek bar can show skip and mute ranges. html
  `<input type=range>`, gtk4 `GtkScale`, android `Slider`, fyne
  `widget.Slider`, bubbletea a bar moved with ←/→ when focused.
  *Basic widget landed* on every target (`lib/platform/*/…slider`; the app's
  seek bar uses it), `marks`/ranges still open (and needs Cog `GetRanges`).
- [X] **Program-declared native widgets.** A program (not only a platform
  package) declaring a component whose body is a host function per
  target: `#[kt.native]` on a program component
  (`testdata/android_native_composable.txtar`), and on gtk4 an override with
  gir widgets and `c.native`. Cog Feed's video surface is both. bubbletea
  has no raw `View` string form.
- **Lazily mounted lists** (#311) for item lists in the thousands, with
  `ui.scroll`'s `@reachEnd` for "load more". *`@reachEnd` landed*
  (`6af5f17b2`); the lazy mounting itself (#311) is still open — gtk4 and
  bubbletea still mount every row (see the `ui.list`/`ui.table` item under
  Language).
- **Bottom navigation.** A `ui.tabs` variant that is a Material
  `NavigationBar` on android (and a footer elsewhere).
- **Row gestures and context menus.** Swipe actions and long-press menu
  on android, secondary-click menu on gtk4 and html, a key on bubbletea.
  Only `ui.button`'s `@longPress` exists.
- **Adaptive layout.** The window's width as a reactive value (or
  breakpoints), so one program can be three panes on a desktop or tablet
  and a stack on a phone, on top of per-platform overrides.
- **Remote image cache** on every target: bounded memory, an on-disk
  cache, and `ui.file` for images already downloaded (#313 for android).
- **Markdown reader coverage.** `md.document` with links, images, lists,
  quotes and code for article bodies (Cog will send Markdown converted from
  sanitized HTML). It renders on gtk4, android and bubbletea, but tables
  render nothing on fyne or android and lists nest at most three deep.

## Window search

`ui.window`'s `searchable`, `searching`, `query`, `searchHint` and
`@search` (design/windows.md) left these:

- **A test's search presses the button only on android.** Elsewhere
  `c.main.search(text)` is a trigger override that writes `searching` and
  `query` and emits `@search`: gtk4's `Search` is under an `if`, which a
  trigger cannot read a node of, and html, fyne and win32 draw the button
  and the field as nodes no test names. Keys reach the real field on gtk4
  (Control+F, typing, Enter, Escape), bubbletea (`/`, typing, Enter, esc),
  html (Enter and Escape in the focused field) and fyne (Escape); html's
  typing is not reachable, a synthetic key typing nothing.
- **fyne and win32 do not focus the field as it opens**, so a person
  clicks into it after the Search button; neither has a way for an override
  to focus a `ui.input`.
- **win32 closes the field only with its Close button**: its window
  hears no key (no `@key` either).
- **android: an Escape closing the field is untested.** SnglWindowKeys
  passes an Escape on to the system's back while the field is open, as it
  does while the window can go back, but a test's key is handed to the decor
  view, past the system's translation of Escape into a back, so neither is
  pinned by a run.

## bubbletea

- [X] Assigning `""` to a `value`-bound var does not clear the input
  (`cmd/sngl/testdata/input_cleared_by_write_runs.txt`): the handler's resync
  of the widgets it writes asked `MutatedFields` with no tracker, which
  answers nothing, so no handler ever called `SetValue`.
- [X] `ui.checkbox` draws no checked/unchecked glyph (`cmd/sngl/testdata/checkbox_bubbletea_glyph_runs.txt`)
  (`lib/platform/bubbletea/bubbletea.sngl` ignores `checked`).
- A focused row in a list as the selection, moved with `j`/`k`, without
  a `ui.button` per row.
- An `hbox` row that overflows runs past the terminal width and widens
  the screen instead of wrapping or clipping.
- Bordered buttons draw three rows each and break their borders when two
  share a row in a narrow card; a compact one-line button style would suit a
  dense TUI.
- A canvas sized in px (Tour 36's 240×160) fills the terminal and pushes
  the buttons below it off screen.

## android

- A field written through a list held in a state struct,
  `t.kids[0].label = "z"`, is written in place on a `List` element with no
  copy, so Compose does not see it.
- [X] **A list local is typed by its first value** (6969bd5a5,
  `cmd/sngl/testdata/kotlin_list_local_assigned_runs.txt`). `var shown = todos`, a
  state list, is `todos.toMutableList()` (a value copy) and infers
  `MutableList<Todo>`, so `shown = gostore.Load(2)`, a `List`, does not
  compile; `var shown = gostore.Load(2)` infers `List` and has no `add` for a
  later `shown.push(x)`. `LocalVarText` declares a list local `mutableListOf`
  only for a list literal. Wants one rule: a list local is a `MutableList`,
  and every value written to it is copied into one.
- **A prop a handler reads is the drawn value only where an event
  carries it.** `ir.ReadsLiveLater` asks only an emit's arguments. A spliced
  row reading its prop in a handler for anything else still reads the call
  site's expression when pressed:

  ```sngl
  component row(index int) ui.node {
      ui.button(text="▶", @click { core.PlayQueued(index) })
  }
  for var i, _ = queue {
      row(index=queue[i].index)
  }
  ```

  So does `@click { log = "{n}" }`. A library wrapper (strict mode) and
  passNoInlineComponents' splice outside a reactive position are not asked
  at all. Asking every read kept the Pokédex's generic `cached` an instance,
  which on html never kept its answers -- an issue of its own. On the Go
  targets and html an instance's prop also moves under a handler that writes
  what it is bound to, since the write renders again at once
  (`design/language.md`, *An event's arguments are values*).
- **A box does not stretch across its column.** The rule
  `design/architecture.md` gives for bubbletea (`tui.Stretch`) -- as in CSS, a
  box stretches across the column it is in unless it has a width or its column
  aligns it -- is not android's: a Column's child Row or Column is as wide as
  its content. A tab bar with `justifyContent=spaceAround` had no room to
  space its tabs, and a video box was as wide as its label. Worked around with
  a flexed child, since a Row with a weight fills its width. Every android
  snapshot with a box in a column moves, so it wants its own change.
- **A centered row is shorter than a flexed column in it.** An hbox with
  `alignItems=center` holding a `flex=1` vbox of two one-line texts, beside
  glyphs that leave the texts ellipsized, is measured shorter than the vbox,
  so the second line draws over what follows (a mini player's "Next:" line
  under the tab bar's divider). Without `alignItems=center`, or with room for
  the texts, it is tall enough.
- **`ui.menu` and `ui.popover` are stubs**: the menu is an empty `Text`,
  the popover an inline Column that ignores `open`.

## gtk4

- **`ui.toggle` loses its label and stretches.** A GtkSwitch is made
  with no label beside it and fills the vbox's width, so Cog Feed's
  Settings shows bare full-width switches. A `ui.radio`'s choices draw as
  check boxes, not radio buttons, though they act as one.
- **`ui.stack` is a GtkStack.** It shows one layer, not one over another
  as android's Box does. A GtkOverlay is the stack's meaning; the mock's
  player draws its controls over the picture only on android.
- **libmpv's render API from SNGL alone.** Cog Feed's gtk4 video is a C
  header beside the program (`app/video.h`) because `#[c.native]` structs
  refuse a pointer field (`mpv_render_param.data`) and a function-pointer
  field (`mpv_opengl_init_params.get_proc_address`), and a callback can't
  take a C string (the name `get_proc_address` is asked for). With
  `c.pointer` fields, a way to hand C a C function's address, and a
  callback that takes a `const char *`, the header could go.
- **A program's `c.link` reaches every Go target**, not those that call
  its natives: Cog Feed's bubbletea package compiles the gtk4 video header
  and links gtk4 and libmpv, and a `.c` source in both packages defines
  its functions twice in the one binary they share. The header is all
  `static` to get by.
- **A slot re-renders on every write to what its conditions read**, not
  when a condition's answer changes. Cog Feed's main screen reads the
  player's state in its conditions, so each poll rebuilt the screen: focus
  was lost every second, and a widget holding a resource (a video picture)
  was rebuilt with it. Cog Feed now keeps vars that change only with the
  answer.
- [X] **A node whose own handler reads its handle is never lifted out of a
  slot** (2026-11-26): a handle read only inside the subtree now goes with
  it, the handlers reading it staying with the node and their writes raised
  to the site (`handleReaders`, `testdata/gtk4_slot_slider_lifted.txtar`).
  Cog Feed's seek slider was rebuilt on every player poll. A test's read of
  the handle still keeps the node in its slot.
- **An override's loop variable collides with a var bound to its prop
  in C.** `var k = 0` handed to gtk4's `ui.tabs` as `selected=&k` meets the
  override's `for var k, t = items`, whose handler writes `selected = k`:
  the C target captures both as `k` (`.k = s_k, .k = s_k`) and assigns the
  ref to its own value (`state.k->value = state.k`), which gcc refuses. Go
  builds it. Found writing `gtk4_layout_runs.txt`'s tabs case, which names
  its var `shown` instead.
- [X] **Bubbletea emits conditions `go vet` calls redundant.** A focus stop
  reached twice is asked once in a window's Editing, a timer's gates are
  anded once each (`ir.ExprKey`), and Go drops the zero return after a body
  whose last statement already terminates (`testdata/bubbletea_vet_clean.txtar`).
  Cog Feed's TUI vets clean.

## Language

- [X] **A bare enum member loses to a same-named declaration.** The
  declaration wins, as every name in scope does, and the error names it and
  the member to write instead (`testdata/error_enum_member_shadowed.sngl`).
- **`for … else` over a derived function** (`for var id = viewIds()`,
  which only reads) is refused as having side effects; the suggested fix,
  binding it to a `var`, makes it stop updating.
- [X] No list concatenation (`a + b` on two lists): decided against. The
  spread joins lists, `[...a, ...b]`, which the spec says and the error on
  `+` suggests (`testdata/error_list_add.sngl`).
- [X] `match` has no guard pattern (`var n if n > 10`): decided against. A
  match with no subject whose conditions read the value is the guard, as the
  spec now says.
- A generic component's type argument is inferred from an empty literal
  before a two-way prop: `settings.kept(name="todos", default=[], value=&todos)`
  over `var todos option[list[Todo]]` is "cannot bind :value: … target must be
  assignable"; `settings.kept[list[Todo]](…)` or `default=[Todo{}]` checks.
- A map's `==` is the host's on every target: html compares references
  and Go refuses to compile it. The interpreter compares structurally.
- **Go: a `var` in a page's body unqualifies a component's stack state
  in handlers.** A `nav.stack` in a component, one of whose pages declares a
  `var`, lowers a handler's `pages.go(about)` on bubbletea and gtk4 to
  `pages__history = append(pages__history, …)` rather than
  `m.pages__history__inst0`, and `go build` fails with `undefined: pages__history`; the render path reads the cells right. Moving the `var`
  to the component works. Repro: a component holding a stack whose home
  page has `var c = 0` and a button that goes to a second page, rendered
  from a window.
- **A test cannot reach a node of a table column's cell, nor of a
  library table's own body.** A cell is a population by name of a
  `ui.column`, a record, which renders nothing to reach it through
  (`c.col.name[1]` checks and finds no node), and `c.t.rows.heading`
  names a population inside a library body, which the checker does not
  reach into. `cmd/sngl/testdata/table_columns_runs.txt` reads what the
  cells' effects recorded instead; a table's sort and selection are
  pinned by goldens alone.
- **A test cannot reach a component with state in a `list[component …]`
  slot's population on the codegen targets** (`c.l.row[1].taps`): the
  Go targets' test agents name a field the Model has not, html throws.
  The interpreter answers it. A row's state written in the population
  itself is reached through its nodes (`cmd/sngl/testdata/list_runs.txt`).
- **html: a test's read answered with a spliced library node's bound
  prop is left standing.** `two_way_prop_read_through_id_runs.txt` expects
  html to fail its first test: `grid` holds `ui.table #t(selected=&sel)`
  beside `ui.text #shown(value="{t.selected}")`, and is built at run time
  under a loop. The optimizer splices the table's body into `grid` (its
  two-way prop is bound), so `t` is the body's `list` and no longer carries
  the binding; `answerTestPropRead` answers `c.grid[0].shown.value` with
  `"{t.selected}"` after that, `answerOwnHandleReads` finds no `selected` on
  the list, and the rebased `c.grid[0].t.selected` is a read through two
  instances `testNodeRef` does not follow. A direct `c.grid[0].t.selected`
  passes, answered at the splice (`resolveHandleVarReads`). The splice
  could leave the handle's bindings where the late pass can read them.
- **`ui.list` and `ui.table` mount every row on every target but
  android.** html could mount by IntersectionObserver, fyne and gtk4 by
  their list models, bubbletea by its viewport; a lazy `ui.grid` (#313)
  wants the same shape.
- **win32's `Table` primitive, a list view in report mode, is unused**
  since `ui.table` took component cells, with `pickRow` and
  `clickColumn` beside it. A table of text could be offered it again.
- [X] **C: two lists do not compare** (5acdf4b0a, element by element,
  `codegen/lang/c/testdata/run/equals.txtar`) (`picked == ["a", "b"]` is `==` on two
  `sngl_list_string` structs, which no C compiler accepts).
- **A row's `effect(@mount { … })` reading the row's item names the
  library's loop variable in its error** ("reads the loop variable
  \"item\""): the population is spliced under `ui.list`'s `for`, and the
  rule is the loop's. `effect(on=item.id, @mount(id) { … })` is the form.
- [X] **android: a timer under an `if` ticks past its gate**
  (`cmd/sngl/testdata/timer_gated_by_if_runs.txt`: the loop asks the branches
  around it again before each tick). Its
  LaunchedEffect loops until a recomposition drops it, so a handler that
  closes the gate (`if n < 5 { timer { n += 1 } }`) can run again first; a
  test's clock, moved in large steps, takes `n` well past 5. bubbletea asks
  the gate again on each tick; android's loop should too.
- [X] **android: an unselected tab's label is the selected color**
  (`onSurfaceVariant` now). The
  `TabRow` in `SnglTabs.kt` leaves `Tab`'s `unselectedContentColor` at its
  default, the selected one, so every bottom tab reads orange; it should be
  `onSurfaceVariant`.
- **android: a page's title must be a constant.** `nav.page`'s `title`
  is read off the route's declaration (`codegen/platform/android/nav.go`),
  so `title=id == 0 ? "New playlist" : "Edit playlist"` is refused; Cog
  Feed's editor is titled "Playlist" for now. The app bar should read the
  current page's title as it is now, as the other targets do.
- [X] **`ui.input`'s `@submit` fires on Enter on every target** (`bde6cb0b3`,
  committing only an edit): win32, html, fyne, gtk4 and the interpreter now
  wire it, not android alone, so the sign-in screen's `@submit` works
  (`cmd/sngl/testdata/input_submit_runs.txt`). Still open: android's
  `maxLength` counts UTF-16 units and Kotlin's `string.substring` does not
  clamp as the spec says.
- [X] **android: a `center` canvas draws in pixels in a box sized in dp**
  (scaled to the box now, `testdata/android_canvas_dp.txtar`):
  `draw.canvas` without a `scalingMode` is `Modifier.size(w.dp, h.dp)`, but
  its shapes are not scaled by the density, so on a phone the drawing fills
  only `1/density` of it. Robolectric's mdpi hides it.
- [X] **android: `ui.image`'s `fit` is not read** (a ContentScale now,
  `testdata/android_image_fit.txtar`): every source is
  contained, whatever `fit` says.
- **android: uint8 arithmetic doesn't reach Kotlin**: `uint8(n * 85)`
  emits an `Int` where a `UByte` is wanted, and the checker types a literal
  under `uint8(…)` as uint8 ("operator + not defined for int and uint8").
- No `alignSelf` in `ui.Style`: one child of a centered column can't
  stretch.

## Compiler and runtime bugs

- **A mount effect in a recursion's run-time level cannot write a prop up on
  html** (*reproduced*). `effect(@mount { *count = 7 })` in the level a
  recursion makes last, `step(depth=depth + 1, count=count)`, throws
  "Cannot read properties of undefined (reading '__set_count')": the write
  reports to a parent whose own instance is still being built, before it is in
  the parent's list. A write after the mount arrives
  (`cmd/sngl/testdata/recursion_two_way_runs.txt`), and fyne and android are
  right either way.
- **gtk4: a window's menu that reads the page through a func is not
  redrawn on a page change.** Cog Feed's menu was `if shownMenu() != 0 { … }`,
  `shownMenu()` a func of the app returning
  `menuFor(screens.canGoBack(), screens.current.title == "", searching, …)`.
  Picking Settings pushed the page and redrew slots 81, 82 and 85 but not
  the menu's, so Settings kept the home page's menu. The same condition
  written in the slot redraws it. A three-line repro (a func returning
  `screens.canGoBack()`, or passing it to a package func) redraws, so the
  trigger is something more in the app; `app/main.sngl` at `component menu`
  is the case.
- **interpreter: a timer gated by what it writes loses its writes beside
  another timer.** `if n < 5 { time.timer(@tick { n += 1 }) }` with a second
  timer mounted fires on schedule, but `n` stays 1: each tick writes into the
  scope of a mount the next `sched` replaces. Alone, or with an `if true`,
  it counts. `cmd/sngl/testdata/timer_gated_by_if_runs.txt` expects the
  interpreter to fail.

- **The getting-started persistence program won't build for
  `--language go --platform html`**: a window with a server-side action is
  rendered per request, and an `if` or `for` in it is drawn again on the
  client, which route mode cannot do for one page. html now declines it
  (`ir.Declined`, as the fuzzer wants) naming the window and the remedies,
  not `__renderSlot0`; the program itself still does not build.
- **`sngl test` off the interpreter.**
  - `t.tick()` throws on html and does not advance time on the Go and
    android agents; `t.test(…)` throws on html and prints no subtest line on
    Go and android.
  - Test names are mangled: `/Increments`, and `html//Ticks` under
    `--platform all`.
- Generated Go exports internal names (`Visible__inst0`,
  `SetVisible__inst0`, `Measurement`, `PxOf`, `LookOf`, `Side`).
- gtk4 sets a box's `orientation` with `gtk_orientable_set_orientation`,
  which a box the runtime has taken over answers as horizontal
  (`lib/platform/gtk4/rt/look.c`), and a widget's expand carries up to its
  ancestors as GTK carries it.
- **gtk4 draws a window's actions in a row over the content**, not in
  its header bar beside the menu button. The header bar's buttons are the
  runtime's own (rt's menu.c), so an action there wants a proxy kept in step
  with the `windowAction`'s icon, label and `disabled` as they change, as
  `Back` and `MenuEntry` are.
- **Only android swipes a `ui.pager`.** html could hear a swipe as its
  tabs' `sngl-swipe` does, and the desktop targets could turn a page by the
  arrow keys; the others show the selected page alone today.
- **Only android honours `ui.input`'s `autofocus`.** html's `autofocus`
  attribute is not reliably honoured on a field inserted after load, so it
  wants a `focus()` once the element mounts; the desktop targets ignore it.
- **A test can't fire a chip's events off android.** `c.x.remove()`
  reaches nothing on the interpreter and html (sngl:ui's chip body has no
  node that handles `remove`, only a button whose click emits it), and
  bubbletea, fyne, gtk4 and win32 generate no invoker for a chip's `click` or
  `remove` at all. android has a `remove` trigger
  (`cmd/sngl/testdata/chip_runs.txt`); the others want overrides of chip
  that a trigger can sit beside.
- Every lowering pass before LibFuncs never sees a library helper's body:
  NoStructSpread was moved after it, and nothing in `lib/` needs another yet.

## CLI

- [X] `sngl preview` lists the program's `output` as its targets, and every
  platform × language only for a program that declares none.
