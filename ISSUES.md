# Issues from the newcomer tutorial walk

Found by walking `docs/learn/getting-started.md`, the Tour (`docs/learn/_tour.md`)
and the pages they link to as a newcomer: fresh `claude -p` sessions reading
only `docs/`, in an empty directory outside the checkout, with a clean module
environment. Two passes completed; a third was killed for low memory. Items
marked *reproduced* were confirmed by hand; the rest are from the passes'
reports. Re-checked against d254ab750; what was fixed by then is gone.

## Compiler and runtime bugs

### Break a tutorial program

1. **The persistence program won't build as a Go server for html**
   (`go.main { html.server { … } }`): a window with a server-side action is
   rendered per request, and its `for` re-renders on the client, which route
   mode cannot emit for one window. html declines it, naming the window and
   the loop.

2. **Kotlin's default package** is `test.sngl.<output name>`, and a plain
   `ui.app` gets `test.sngl.app` for its package, namespace and applicationId.

3. **bubbletea layout.**
   - A vbox or hbox gives its text and buttons far too little width: long text
     wraps to about 8 cells in an 80-column terminal, a word per line in Tour
     23's stepper, and its "Reset" button is squeezed to a letter per row
     (Tour 23, 27).
   - Tour 36's 240×160 canvas fills the terminal (see bubbletea below).

4. **`sngl test` off the interpreter.**
   - html: `t.tick()` and `t.test(…)` throw (`t.tick is not a function`).
   - Go and android agents: `t.tick()` does not advance time, so a timer never
     fires; `t.test(…)` prints no subtest line
     (`cmd/sngl/testdata/time_clock_subtest.txt`).
   - Test names are mangled: `/Increments`, and `html//Ticks`,
     `bubbletea//Nesting` under `--platform all`, against the interpreter's
     `none/Counter/testIncrements`.

### Smaller

- android `--opt main=true` writes `gradlew` as a curl-download script with no
  wrapper jar.
- Unrelated parse errors (a `:` in a literal) list about fifty expected-token
  names.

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
- **`sngl generate` of several roots writes them into one directory.** Two
  that write the same file are refused, so the multi-root examples in
  getting-started and the Tour (lesson 05) are generated one `--target` at a
  time; a directory per root would make a bare `sngl generate` work.
- **android with a `go:` import.** Calls from handlers, effects and views go
  through the JSON bridge, but it refuses types it cannot carry (datetime, Go
  vars; `android_go_import_refused.txt`). An android library artifact, to
  embed the screen in another app, is `--opt main=false` for now.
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
- A map's `==` is the host's on every compiled target: html compares
  references and Go refuses to compile it. The interpreter compares
  structurally.
- gtk4 sets a box's `orientation` with `gtk_orientable_set_orientation`
  (`_set_GtkBox_orientation`), which an orientation written after the runtime
  has laid the box out would lose (every override writes it before the look
  today), and a widget's expand carries up to its ancestors as GTK carries it.
- A zero `borderWidth` drew a border on bubbletea while
  `TestReactiveStyleRunsInTheEmittedProgram` said so; it is fixed, but how
  `verify` passed over that test is not known.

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
  declared (`canvasutil.StructDeclsExcluding`), which then stood beside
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

What it would save, measured by withholding from lowering the library
functions a second build could take from a first, as the CPU of one compile:

| program       | now    | functions as they are | settle hooks apart |
|---------------|--------|-----------------------|--------------------|
| gtk4 hello    | 90 ms  | 71 ms                 | 24 ms              |
| gtk4 todo     | 111 ms | 92 ms                 | 37 ms              |
| gtk4 showcase | 357 ms | 321 ms                | 243 ms             |
| win32 hello   | 79 ms  | 71 ms                 | 22 ms              |
| win32 todo    | 92 ms  | 84 ms                 | 32 ms              |

These are bounds: they count no cost of keeping or checking what is reused.
android and bubbletea gain nothing, and neither does one `sngl generate`,
which builds a library once whatever is kept. What stands between the last two
columns is that a library function writing state calls the program's own
`__after_…` hook, so its body is the program's; it would have to call
something the program fills in. And a suite taking its library from an earlier
build tests a path no user's build runs, so what is reused needs a check that
it is what the build would have made.

Smaller, from the same work:

- `ir.ClonePackage` has one caller left, the optimizer's probe fold
  (`evalNativeRounds`), which forks a build's own state.
- A check merging overrides into an open target package while a build reads
  it: the clone had the same window, shorter.
- A function lowering first reaches at a late pass has not been through the
  earlier ones; nothing in `lib/` differs for it today.

## Docs gaps still open

- **gtk4 embedding** has no host API: a program's build attaches its windows
  to the application it runs, and has no `BuildUI` as fyne's has.

# Open from native app work

What SNGL lacked for a podcast / video / RSS client on gtk4, Android and
bubbletea, re-checked against d254ab750.

## Build and embedding

- **`go:` importer: constants and enums.** Exported Go constants aren't
  imported (`{math.Pi}` is "undefined: math.Pi"; the importer has no
  `*types.Const` case), so a program compares a Go status field against bare
  literals. Import typed and untyped constants of supported types. Also
  recognize a Go enum, a named integer type with a `const` block of that
  type (`type Status int; const ( StatusUnknown Status = iota; … )`), as an
  SNGL `enum`: struct fields and results of that type take it, and `match`
  and `==` read its members by name. Values crossing to android's golib
  stay integers.
- **A const func returning a spread struct folds to `null`.**
  `const func f(s ui.Style) ui.Style { return ui.Style{...s, padding = null} }`
  called with a literal style emitted `styleModifier(null, true)` on android,
  which did not compile. In a program it now folds right; android's
  `withoutPadding` (`style.sngl`) still copies and assigns, and putting the
  spread back there is the test.
- **android: a branch with a `var` loses the window inset.** A `var`
  declared inside an `if` at the window's root moves that branch into a
  helper composable (`screen.go`'s `sub.atRoot = false`), so its nodes skip
  the root's `safeDrawingPadding` and draw under the status bar.
  Hoisting the `var` to the window dodges it.
  The helper should carry the root's inset when it is the window's content.
- **A navigation bar.** `ui.tabs(placement=bottom)` moves the strip below
  its panels on android and html, but android's is still a `TabRow`; an app
  whose tabs are its main navigation wants Material's `NavigationBar` on
  Android, a sidebar or header switcher on gtk4, and a key-driven strip on
  bubbletea. A `ui.tabs` variant (`navigation`) or a `nav.bar` would do.

## Calling Go and gRPC

- **`grpc:` scheme importer** (#86): the importer, package imports, streaming
  calls, read methods as `async.query` and status classification have landed.
  - **Server streaming as a live value** whose `inFlight` never latches
    (#86's comment). A value arriving (a player's position at 2 Hz)
    should update only what reads it (#314, #315). A stream today hands each
    message to an `each` callback.
  - **Host-supplied channel.** A UI dialing a service in its own
    process wants, not a URL: a context (like `openapi:`'s `server`) the host
    can fill with a Go `grpc.ClientConnInterface` / Connect `HTTPClient`,
    or a Kotlin `ManagedChannel`, before the root renders. `server` is a
    `host:port` string today.
  - `google.protobuf.Timestamp` is a `Timestamp{seconds, nanos}` struct, not
    `time.datetime`; a map keyed by other than a string is dropped with a
    warning; a oneof is options, not a sum type.
- **Request timeout** on async calls (#310). A `Lifetime` ending already
  cancels the request on every target (`async_lifetime_cancels_runs.txt`);
  `lib/http/doc.sngl` lists a timeout under "Not yet", and `lib/grpc/doc.sngl`
  says deadlines are not set.

## Widgets

- **`ui.slider`** has `value`, `min`, `max`, `step` and `@change` on every
  target. Missing: `@input` while dragging, and display-only `marks` (ranges
  with a variant) so a seek bar can show skip and mute ranges.
- **Lazily mounted lists** (#311) for item lists in the thousands. `ui.scroll`'s
  `@reachEnd` landed; only android mounts lazily (see the `ui.list`/`ui.table`
  item under Language).
- **Row gestures and context menus.** Swipe actions and long-press menu
  on android, secondary-click menu on gtk4 and html, a key on bubbletea.
  Only `ui.button`'s `@longPress` exists.
- **Adaptive layout.** The window's width as a reactive value (or
  breakpoints), so one program can be three panes on a desktop or tablet
  and a stack on a phone, on top of per-platform overrides.
- **Remote image cache** on every target: bounded memory and an on-disk
  cache (#313 for android). `pkg/go/snglimage` keeps unbounded maps, and
  android keeps every image it loads.
- **Markdown reader coverage.** `md.document` draws a table as rows of text,
  since `ui.table` renders nothing on fyne, android or gtk4, and lists nest at
  most three deep.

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
  to focus a `ui.input` (`autofocus` is android's alone).
- **win32 closes the field only with its Close button**: its window
  hears no key (no `@key` either).
- **android: an Escape closing the field is untested.** SnglWindowKeys
  passes an Escape on to the system's back while the field is open, as it
  does while the window can go back, but a test's key is handed to the decor
  view, past the system's translation of Escape into a back, so neither is
  pinned by a run.

## bubbletea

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
  copy, so Compose does not see it (`t.r.label` copies; b0b8839ee fixed a
  component's own list member only).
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
- Parts of an APK no node writes yet (#342): a baseline profile compiled from
  its `.txt`, the Compose compiler's stability config, files at the root of the
  zip (`META-INF/services`), and a func that brings a Maven library. A
  `<provider>` inside `<queries>` cannot be written, and a Maven library's own
  `<uses-feature>` and `<queries>` are not declared by its `maven:` package,
  since that would move every pin.
- `ui.input`'s `maxLength` counts UTF-16 units (#343).
- **A page's title must be a constant.** `nav.page`'s `title`
  is read off the route's declaration (`codegen/platform/android/nav.go`),
  so `title=id == 0 ? "New playlist" : "Edit playlist"` is refused
  (`android_nav_record_not_constant_declined.txtar`). The app bar should read the current page's title
  as it is now, as the other targets do.

## gtk4

- **`ui.toggle` loses its label and stretches.** A GtkSwitch is made
  with no label beside it and fills the vbox's width: a settings page
  shows bare full-width switches. A `ui.radio`'s choices draw as
  check boxes, not radio buttons, though they act as one.
- **`ui.stack` is a GtkStack.** It shows one layer, not one over another
  as android's Box does. A GtkOverlay is the stack's meaning: controls drawn
  over a video picture show only on android.
- **libmpv's render API from SNGL alone** wants a C header beside the
  program today. `#[c.native]` structs take
  `c.pointer` fields now, but there is no way to hand C a C function's
  address (`mpv_opengl_init_params.get_proc_address`), and a callback can't
  take a C string (`testdata/error_c_callback.sngl`). With both, the header
  would not be needed.
- **A program's `c.link` reaches every Go target**, not those that call
  its natives (`ir.ReachedCLinksExcept` always adds the root package's):
  a bubbletea package compiles a gtk4 program's video header and links gtk4
  and libmpv, and a `.c` source in both packages defines its functions twice
  in one binary they share.
- **A slot re-renders on every write to what its conditions read**, not
  when a condition's answer changes: a screen whose conditions read a
  polled player state is rebuilt on each poll, losing focus every second and
  rebuilding a widget holding a resource (a video picture) with it. Plain
  widgets are recreated; component instances are reused.
- **A window's actions draw in a row over the content**, not in
  its header bar beside the menu button. The header bar's buttons are the
  runtime's own (rt's menu.c), so an action there wants a proxy kept in step
  with the `windowAction`'s icon, label and `disabled` as they change, as
  `Back` and `MenuEntry` are.

## Language

- **`for … else` over a derived function** (`for var id = viewIds()`,
  which only reads) is refused as having side effects; the suggested fix,
  binding it to a `var`, makes it stop updating.
- A generic component's type argument is inferred from an empty literal
  before a two-way prop: `settings.kept(name="todos", default=[], value=&todos)`
  over `var todos option[list[Todo]]` is "cannot bind :value: … target must be
  assignable"; `settings.kept[list[Todo]](…)` or `default=[Todo{}]` checks.
- **android: a page block cannot see its stack's controller.** A page holding
  a `var` is its own composable (`__block_state0`), which calls
  `pages__nav.navigate(...)`, a local of `MainScreen`
  (`codegen/platform/android/nav.go`); kotlinc refuses it.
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
- **A test cannot read a library control's own state in a loop on the codegen
  targets.** `for var r = own { ui.checkbox #mine(checked=r) }` and
  `c.mine[0].checked`: fyne names a field the Model has not, gtk4 selects `Checked` on a `Widget`, and html throws. The interpreter
  answers it, bubbletea does too, and outside a loop html does.
- **A sibling cannot read a looped instance's state through its `#id` where the
  copy is built at run time.** `for var w = words { counter #q() \n ui.text(value="{w} {q.n}") }`: the build declines it
  (`refuseBuiltInstanceReads`), since nothing redraws the text when the
  instance writes `n`, and the text, lifted into a component of its own, has no
  name for `q`. The instance has to be handed to the text, and tell it when `n`
  changes. bubbletea, which splices, answers it
  (`testdata/bubbletea_handle_read_by_copy.txtar`).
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
- **A row's `effect(@mount { … })` reading the row's item names the
  library's loop variable in its error** ("reads the loop variable
  \"item\""): the population is spliced under `ui.list`'s `for`, and the
  rule is the loop's. `effect(on=item.id, @mount(id) { … })` is the form.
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
- **interpreter: a timer gated by what it writes loses its writes beside
  another timer.** `if n < 5 { time.timer(@tick { n += 1 }) }` with a second
  timer mounted fires on schedule, but `n` stays 1: each tick writes into the
  scope of a mount the next `sched` replaces. Alone, or with an `if true`,
  it counts. `cmd/sngl/testdata/timer_gated_by_if_runs.txt` expects the
  interpreter to fail.
- **Only android swipes a `ui.pager`.** html could hear a swipe as its
  tabs' `sngl-swipe` does, and the desktop targets could turn a page by the
  arrow keys; the others show the selected page alone today.
- **Only android honours `ui.input`'s `autofocus`.** html's `autofocus`
  attribute is not reliably honoured on a field inserted after load, so it
  wants a `focus()` once the element mounts; the desktop targets ignore it.
- **gtk4's and win32's `ui.input` read few of its props.** `placeholder`,
  `readonly`, `disabled`, `type` and `maxLength` are declared and dropped with
  no word: a password shows as typed. GtkEntry has a setter for each
  (`gtk_entry_set_placeholder_text`, `gtk_editable_set_editable`,
  `gtk_entry_set_visibility`), and an Edit a message (`EM_SETCUEBANNER`,
  `EM_SETREADONLY`, `EM_SETPASSWORDCHAR`).
- **A test can't fire a chip's events off android.** `c.x.remove()`
  reaches nothing on the interpreter and html (sngl:ui's chip body has no
  node that handles `remove`, only a button whose click emits it), and
  bubbletea, fyne, gtk4 and win32 generate no invoker for a chip's `click` or
  `remove` at all. android has a `remove` trigger
  (`cmd/sngl/testdata/chip_runs.txt`); the others want overrides of chip
  that a trigger can sit beside.
- **html's and fyne's `ui.drawer` is always open.** Neither override reads
  `open`, nor `side` and `size`: showcase's drawer covers the left of the page
  from the start, and its Close does nothing. gtk4 and win32 bind `open`.
- **A test cannot read an unbound two-way prop of a node under an `if`.**
  With `if shown { ui.input #field }`, `*c.field.value` inside
  `if c.field != null` runs on the interpreter; bubbletea calls a
  `fieldReadValue` nothing writes, fyne names a bare `value`, and html reads
  `value` off undefined. The same read of an input that is always there works.

# Left over from the backlog sweep (!330)

Found while closing issues there and not fixed. Strings are #343.

## Text

- Go writes some JavaScript strings with `%q`, whose escapes are Go's.
- **interpreter:** `i18n {n, number}` prints a `float32` in full.
- An overflowing `float32` literal is written `+Inf.0` on every compiled
  target.

## Tests on compiled targets

- A program's own context that a test reaches reads its default.
- `t.setContext` after mounting is ignored on html and C, as is a second one
  for the same context on html and android.
- A test calling a `js:` import, or holding a local named like a component
  member, fails.

## Functions kept as values

- **html, Go:** a raise through a function value does not reach its boundary.
- **html, C:** a list of functions in `&` rows loses its second write.
- **C:** a function made in a handler keeps an old value where only a test
  writes the provider's variable, and a lambda in a var keeps a plain prop's
  first value. A list of functions beside a bound place does not compile.
- **bubbletea:** a function kept in a list row keeps the row's old index after
  an insert. A list of optional functions does not compile.
- **fyne:** a plain function var that waits, called from a view, stays blank.
- **android:** a waiting function in a list field of a struct may not be waited
  for (reported by a review, not reproduced).
- A struct field's default lambda that reads a context under a provider fails
  to lower on every compiled target.
- **checker:** a view may still call a waiting function that arrives when a
  whole struct is replaced, where calling one out of a container is refused. A
  component's own waiting function called from a view is reported by an older
  message, twice. Long chains of functions handing one on are slow to check:
  about 1 s at 100 deep, 84 s at 400.

## Order of evaluation and lost writes

- **html:** overlapping `out += get()` loses one.
- **html, C:** `*v += f(3)` where `f` writes `*v` adds to the old value.
- **Go:** `"{n}{bump()}"` and `xs[n] + val(0)` read `n` in the wrong order. A
  request's first reads run on the loop's next turn, where the other targets
  make them at once.
- A separate list and index prop read past the end after a removal.

## Does not compile

- **android:** `grid[1][i] = 9` on a list of lists; `m[k].push`; `go` from a
  page holding a `var`; `stop()` in a key handler that waits; two functions of
  a recursive component that call each other.
- **Go:** a `map[K, option[int]]` literal; a program's struct named `request`,
  which clashes with http's.
- **C:** `name == null ? "z" : null` on an option.

## Elsewhere

- **interpreter:** toggling `flags[1]!!` fails.
- **fyne:** `ui.link` drops `disabled`, `focusable` and `@click`.
- **gtk4, win32:** a confirm of 90 lines pushes its buttons off the screen.
- **C:** a page that is only loops logs a `g_object_ref` critical on gtk4.
- `sngl fmt` moves trailing comments in struct methods.
- `docs/lookup.Index` is unused.
- #309 looks stale, and #129 needs a new scope.

# Left over from units with a typed base (!332)

Found by its review. The first three were reproduced, each on `main` as well.

- **Go:** a `unit Size` of the program and one of a package it imports are both
  declared in one file, and the build fails with Go's "redeclared". A struct
  there is declined by name (`promoteForeignStructs`), which units cannot copy
  as it stands: html declares neither, and builds.
- **html:** a map keyed by a struct, or by a unit of several bases, never finds
  its key. A JavaScript `Map` compares an object by identity.
- **android:** a struct field's non-empty list or map default is dropped:
  `xs list[int] = [1]` starts as `listOf()`, and `r.xs[0]` crashes.
- **android:** a struct named `r` does not build, perhaps clashing with
  Android's `R`. Seen once, on that branch only, and not looked into.
