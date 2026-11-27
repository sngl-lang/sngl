# TODO

## Cog Feed native app

[cog-feed-sngl](https://git.duckfam.us/jj-software/cog-feed-sngl) is a
podcast / video / RSS client written in SNGL for gtk4, Android and bubbletea.
Its `DESIGN.md` and `design/mockups/` say what it looks like; this is what
SNGL needs for it, roughly in the order the app needs it.

The app keeps playback and background work out of SNGL on purpose: a Go
"core" and a native shell per platform own the player, downloads and sync,
and the SNGL program is a client of two gRPC services the core serves
in-process. So most of what follows is general-purpose — importing a
service, showing a native widget, a slider — not media-specific.

### Build and embedding

- [ ] **gtk4 embedding.** gtk4 generates `package main` with a `main()`
  whatever `--opt package=` says (`codegen/platform/gtk4/gtk4.go` hardcodes
  it), so its output can be built but not imported. Default to an importable
  package as fyne, bubbletea and html do, and document the host side: a Go
  `main` that owns the `GtkApplication`, builds the generated UI into its
  window, and keeps running when the window is hidden. getting-started says
  fyne's `New()` story works for gtk4 too; it does not.
- [ ] **Android: a native's Gradle dependency and manifest entries.** The
  app keeps sngl's Gradle project rather than ejecting, and reaches Media3,
  WorkManager, credentials and the share sheet through `#[kt.native]`
  wrappers. A wrapper has to carry what it needs into the scaffold the way
  `#[android.permission]` does: a Gradle dependency, and manifest entries
  (a `<service>` with its foreground-service type, an intent filter on the
  activity). Media3's `MediaSessionService` also needs a Service subclass
  the program can name.
- [ ] **bubbletea embedding.** The generated `package ui` model already has
  `New`, `Init`, `Update` and `View`, but it returns `tea.Quit` on ctrl+c
  itself; the host has to own quitting so it can quit to the background.
- [ ] **Android: natives carried by marks (parked).** The app now owns its
  Gradle project: sngl generated it once, and the app adds its own Kotlin,
  `Application` and a single `gomobile bind` of the generated `golib` plus
  the core packages its Kotlin implements. What would let a sngl-owned
  project do the same is marks on a reached declaration, the way
  `#[android.permission]` works: `#[android.goBind]` (bind a package beside
  `golib`, under a `-javapkg` prefix), `#[kt.source]` (ship a `.kt` file),
  `#[android.onCreate]` (a hook from a generated `Application`, with a
  `Context`, before any service or worker), a Gradle dependency, and manifest
  entries (a `<service>` with its foreground-service type, an intent filter),
  and later a `kt:` importer that writes `kt.native` bindings. Some may be
  omitted. The design is
  `cog-feed-sngl/docs/superpowers/specs/2026-11-13-android-natives-design.md`.
- [ ] **A `sngl:secret` package (idea).** A `settings`-style `kept` component
  plus `load`/`save`/`forget` with typed failures (unavailable, locked,
  denied, corrupt kept apart from "nothing stored"), over Secret Service,
  Keystore and so on. It suits an app with no Go core; Cog Feed keeps
  credentials in core instead.
- [ ] **`go:` importer: constants and enums.** Exported Go constants aren't
  imported, so a program compares a facade's status field against bare
  literals (cog-feed-sngl `app/main.sngl`, `core/ui`'s `Session*`
  constants). Import typed and untyped constants of supported types. Also
  recognize a Go enum, a named integer type with a `const` block of that
  type (`type Status int; const ( StatusUnknown Status = iota; … )`), as an
  SNGL `enum`: struct fields and results of that type take it, and `match`
  and `==` read its members by name. Values crossing to android's golib
  stay integers.
- [ ] **`go:` importer: initialisms.** A Go field `URL` reaches the Go
  targets as `Url` (`c.__prop_reading.Url undefined ... but does have field URL`), so a facade struct with an initialism field doesn't build on
  gtk4 or bubbletea. cog-feed-sngl's `core/ui.Reader` names its field
  `Link` to dodge it. The generated Go should use the Go field's own name.
- [ ] **A const func returning a spread struct folds to `null`.**
  `const func f(s ui.Style) ui.Style { return ui.Style{...s, padding = null} }`
  called with a literal style emitted `styleModifier(null, true)` on android,
  which did not compile. android's `withoutPadding` (`style.sngl`) copies
  and assigns instead.
- [ ] **android: a branch with a `var` loses the window inset.** A `var`
  declared inside an `if` at the window's root moves that branch into a
  helper composable (`screen.go`'s `sub.atRoot = false`), so its nodes skip
  the root's `safeDrawingPadding` and draw under the status bar.
  cog-feed-sngl `app/main.sngl` hoists `var tab` to the window to dodge it.
  The helper should carry the root's inset when it is the window's content.
- [ ] **A navigation bar.** `ui.tabs` draws a strip above its panels
  (Android: a `TabRow` at the top); an app whose tabs are its main
  navigation wants Material's bottom `NavigationBar` on Android, a sidebar
  or header switcher on gtk4, and a key-driven strip on bubbletea.
  cog-feed-sngl `app/main.sngl` stands in with a row of buttons. A
  `ui.tabs` variant (`navigation`) or a `nav.bar` would do.
- [ ] **`go:` importer: keep Go field names.** A field is imported as
  `lowerFirst` of its Go name (`URL` → `url`) and emitted back to Go as
  `ExportName` of that (`Url`), so a field with an initialism doesn't
  compile (cog-feed-sngl `core/ui.Login` renamed `URL`/`QR` to
  `Page`/`Code`). The IR already has the slot: record the Go name in the
  field's `Foreign.Name` (`codegen/scheme/golang/importer.go`
  `populateStructFields`) and have the Go emitter prefer it.

### Calling Go and gRPC

- [ ] **`grpc:` scheme importer** (#86), built like `openapi:`: a struct per
  message, an enum per enum, a function per RPC, Go and Kotlin clients
  generated by a recorded `gen.exec`.
  - [X] Read vs write from `option idempotency_level = NO_SIDE_EFFECTS` —
    a unary read method is also an `async.query` component
    (`cmd/sngl/testdata/grpc_runs.txt`).
  - [ ] **Server streaming as a live value** whose `inFlight` never latches
    (#86's comment). The app's `WatchState` (player position, 2 Hz) and
    `WatchDownloads` are the main consumers, so a value arriving should
    update only what reads it (#314, #315).
  - [ ] **Host-supplied channel.** The app's UI dials a service in its own
    process, not a URL: a context (like `openapi:`'s `server`) the host
    can fill with a Go `grpc.ClientConnInterface` / Connect `HTTPClient`,
    or a Kotlin `ManagedChannel`, before the root renders.
  - [X] Status codes onto `async.FailureKind` as #86 lists (`grpc.classify`).
  - [ ] oneof (`View`), `optional`, `map<string,string>`, `bytes`,
    `google.protobuf.Timestamp` → `time.datetime`.
- [ ] **Request timeout** on async calls (#310). A `Lifetime` ending already
  cancels the request on every target (`async_lifetime_cancels_runs.txt`);
  `lib/http/doc.sngl` lists a timeout under "Not yet".

### Widgets

- [ ] **`ui.slider`** — `:value float`, `min`, `max`, `step`, `@change` on
  release and `@input` while dragging, and display-only `marks` (ranges
  with a variant) so a seek bar can show skip and mute ranges. html
  `<input type=range>`, gtk4 `GtkScale`, android `Slider`, fyne
  `widget.Slider`, bubbletea a bar moved with ←/→ when focused.
- [X] **Program-declared native widgets.** A program (not only a platform
  package) declaring a component whose body is a host function per
  target: `#[kt.native]` on a program component
  (`testdata/android_native_composable.txtar`), and on gtk4 an override with
  gir widgets and `c.native`. Cog Feed's video surface is both. bubbletea
  has no raw `View` string form.
- [ ] **Lazily mounted lists** (#311) for item lists in the thousands, with
  `ui.scroll`'s `@reachEnd` for "load more".
- [ ] **Bottom navigation.** A `ui.tabs` variant that is a Material
  `NavigationBar` on android (and a footer elsewhere).
- [ ] **Row gestures and context menus.** Swipe actions and long-press menu
  on android, secondary-click menu on gtk4 and html, a key on bubbletea.
  Only `ui.button`'s `@longPress` exists.
- [ ] **Adaptive layout.** The window's width as a reactive value (or
  breakpoints), so one program can be three panes on a desktop or tablet
  and a stack on a phone, on top of per-platform overrides.
- [ ] **Remote image cache** on every target: bounded memory, an on-disk
  cache, and `ui.file` for images already downloaded (#313 for android).
- [ ] **Markdown reader coverage.** `md.document` with links, images, lists,
  quotes and code for article bodies (Cog will send Markdown converted from
  sanitized HTML). It renders on gtk4, android and bubbletea, but tables
  render nothing on fyne or android and lists nest at most three deep.

### Window search

`ui.window`'s `searchable`, `:searching`, `:query`, `searchHint` and
`@search` (design/windows.md) left these:

- [ ] **A test's search presses the button only on android.** Elsewhere
  `c.main.search(text)` is a trigger override that writes `searching` and
  `query` and emits `@search`: gtk4's `Search` is under an `if`, which a
  trigger cannot read a node of, and html, fyne and win32 draw the button
  and the field as nodes no test names. Keys reach the real field on gtk4
  (Control+F, typing, Enter, Escape), bubbletea (`/`, typing, Enter, esc),
  html (Enter and Escape in the focused field) and fyne (Escape); html's
  typing is not reachable, a synthetic key typing nothing.
- [ ] **fyne and win32 do not focus the field as it opens**, so a person
  clicks into it after the Search button; neither has a way for an override
  to focus a `ui.input`.
- [ ] **win32 closes the field only with its Close button**: its window
  hears no key (no `@key` either).
- [ ] **android: an Escape closing the field is untested.** SnglWindowKeys
  passes an Escape on to the system's back while the field is open, as it
  does while the window can go back, but a test's key is handed to the decor
  view, past the system's translation of Escape into a back, so neither is
  pinned by a run.

### bubbletea

- [ ] Assigning `""` to a `:value`-bound var does not clear the input: the
  handler writes only the var, never `SetValue`, and `Update` copies the
  focused input's stale text back.
- [X] `ui.checkbox` draws no checked/unchecked glyph (`cmd/sngl/testdata/checkbox_bubbletea_glyph_runs.txt`)
  (`lib/platform/bubbletea/bubbletea.sngl` ignores `checked`).
- [ ] A focused row in a list as the selection, moved with `j`/`k`, without
  a `ui.button` per row.
- [ ] An `hbox` row that overflows runs past the terminal width and widens
  the screen instead of wrapping or clipping.
- [ ] Bordered buttons draw three rows each and break their borders when two
  share a row in a narrow card; a compact one-line button style would suit a
  dense TUI.
- [ ] A canvas sized in px (Tour 36's 240×160) fills the terminal and pushes
  the buttons below it off screen.

### android

- [ ] A field written through a list held in a state struct,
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
- [ ] **A prop a handler reads is the drawn value only where an event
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
- [ ] **A box does not stretch across its column.** The rule
  `design/architecture.md` gives for bubbletea (`tui.Stretch`) -- as in CSS, a
  box stretches across the column it is in unless it has a width or its column
  aligns it -- is not android's: a Column's child Row or Column is as wide as
  its content. A tab bar with `justifyContent=spaceAround` had no room to
  space its tabs, and a video box was as wide as its label. Worked around with
  a flexed child, since a Row with a weight fills its width. Every android
  snapshot with a box in a column moves, so it wants its own change.
- [ ] **A centered row is shorter than a flexed column in it.** An hbox with
  `alignItems=center` holding a `flex=1` vbox of two one-line texts, beside
  glyphs that leave the texts ellipsized, is measured shorter than the vbox,
  so the second line draws over what follows (a mini player's "Next:" line
  under the tab bar's divider). Without `alignItems=center`, or with room for
  the texts, it is tall enough.
- [ ] **`ui.menu` and `ui.popover` are stubs**: the menu is an empty `Text`,
  the popover an inline Column that ignores `open`.

### gtk4

- [ ] **`ui.stack` is a GtkStack.** It shows one layer, not one over another
  as android's Box does. A GtkOverlay is the stack's meaning; the mock's
  player draws its controls over the picture only on android.
- [ ] **libmpv's render API from SNGL alone.** Cog Feed's gtk4 video is a C
  header beside the program (`app/video.h`) because `#[c.native]` structs
  refuse a pointer field (`mpv_render_param.data`) and a function-pointer
  field (`mpv_opengl_init_params.get_proc_address`), and a callback can't
  take a C string (the name `get_proc_address` is asked for). With
  `c.pointer` fields, a way to hand C a C function's address, and a
  callback that takes a `const char *`, the header could go.
- [ ] **A program's `c.link` reaches every Go target**, not those that call
  its natives: Cog Feed's bubbletea package compiles the gtk4 video header
  and links gtk4 and libmpv, and a `.c` source in both packages defines
  its functions twice in the one binary they share. The header is all
  `static` to get by.
- [ ] **A slot re-renders on every write to what its conditions read**, not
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
- [ ] **An override's loop variable collides with a var bound to its prop
  in C.** `var k = 0` handed to gtk4's `ui.tabs` as `:selected=k` meets the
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

### Language

- [X] **A bare enum member loses to a same-named declaration.** The
  declaration wins, as every name in scope does, and the error names it and
  the member to write instead (`testdata/error_enum_member_shadowed.sngl`).
- [ ] **`for … else` over a derived function** (`for var id = viewIds()`,
  which only reads) is refused as having side effects; the suggested fix,
  binding it to a `var`, makes it stop updating.
- [X] No list concatenation (`a + b` on two lists): decided against. The
  spread joins lists, `[...a, ...b]`, which the spec says and the error on
  `+` suggests (`testdata/error_list_add.sngl`).
- [X] `match` has no guard pattern (`var n if n > 10`): decided against. A
  match with no subject whose conditions read the value is the guard, as the
  spec now says.
- [ ] A generic component's type argument is inferred from an empty literal
  before a two-way prop: `settings.kept(name="todos", default=[], :value=todos)`
  over `var todos option[list[Todo]]` is "cannot bind :value: … target must be
  assignable"; `settings.kept[list[Todo]](…)` or `default=[Todo{}]` checks.
- [ ] A map's `==` is the host's on every target: html compares references
  and Go refuses to compile it. The interpreter compares structurally.
- [ ] **Go: a `var` in a page's body unqualifies a component's stack state
  in handlers.** A `nav.stack` in a component, one of whose pages declares a
  `var`, lowers a handler's `pages.go(about)` on bubbletea and gtk4 to
  `pages__history = append(pages__history, …)` rather than
  `m.pages__history__inst0`, and `go build` fails with `undefined: pages__history`; the render path reads the cells right. Moving the `var`
  to the component works. Repro: a component holding a stack whose home
  page has `var c = 0` and a button that goes to a second page, rendered
  from a window.
- [ ] **android: `ui.button`'s `@longPress` is dropped**, as on bubbletea;
  Cog Feed's speed button reaches it through its own Kotlin instead.
- [ ] **A test cannot reach a node of a table column's cell, nor of a
  library table's own body.** A cell is a population by name of a
  `ui.column`, a record, which renders nothing to reach it through
  (`c.col.name[1]` checks and finds no node), and `c.t.rows.heading`
  names a population inside a library body, which the checker does not
  reach into. `cmd/sngl/testdata/table_columns_runs.txt` reads what the
  cells' effects recorded instead; a table's sort and selection are
  pinned by goldens alone.
- [ ] **A test cannot reach a component with state in a `list[component …]`
  slot's population on the codegen targets** (`c.l.row[1].taps`): the
  Go targets' test agents name a field the Model has not, html throws.
  The interpreter answers it. A row's state written in the population
  itself is reached through its nodes (`cmd/sngl/testdata/list_runs.txt`).
- [ ] **html: a test's read answered with a spliced library node's bound
  prop is left standing.** `two_way_prop_read_through_id_runs.txt` expects
  html to fail its first test: `grid` holds `ui.table #t(:selected=sel)`
  beside `ui.text #shown(value="{t.selected}")`, and is built at run time
  under a loop. The optimizer splices the table's body into `grid` (its
  two-way prop is bound), so `t` is the body's `list` and no longer carries
  the binding; `answerTestPropRead` answers `c.grid[0].shown.value` with
  `"{t.selected}"` after that, `answerOwnHandleReads` finds no `selected` on
  the list, and the rebased `c.grid[0].t.selected` is a read through two
  instances `testNodeRef` does not follow. A direct `c.grid[0].t.selected`
  passes, answered at the splice (`resolveHandleVarReads`). The splice
  could leave the handle's bindings where the late pass can read them.
- [ ] **`ui.list` and `ui.table` mount every row on every target but
  android.** html could mount by IntersectionObserver, fyne and gtk4 by
  their list models, bubbletea by its viewport; a lazy `ui.grid` (#313)
  wants the same shape.
- [ ] **win32's `Table` primitive, a list view in report mode, is unused**
  since `ui.table` took component cells, with `pickRow` and
  `clickColumn` beside it. A table of text could be offered it again.
- [X] **C: two lists do not compare** (5acdf4b0a, element by element,
  `codegen/lang/c/testdata/run/equals.txtar`) (`picked == ["a", "b"]` is `==` on two
  `sngl_list_string` structs, which no C compiler accepts).
- [ ] **A row's `effect(@mount { … })` reading the row's item names the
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
- [ ] **android: a page's title must be a constant.** `nav.page`'s `title`
  is read off the route's declaration (`codegen/platform/android/nav.go`),
  so `title=id == 0 ? "New playlist" : "Edit playlist"` is refused; Cog
  Feed's editor is titled "Playlist" for now. The app bar should read the
  current page's title as it is now, as the other targets do.
- [ ] **`ui.input`'s `@submit` runs only on android, gtk4, bubbletea and
  the interpreter.** win32, html and fyne report Enter as `@change` alone
  (win32's activate, fyne's submit) or not at all, so the sign-in screen's
  `@submit` does nothing there (`cmd/sngl/testdata/input_submit_runs.txt`
  wants a run for each as it lands). android's `maxLength` counts
  UTF-16 units, and Kotlin's `string.substring` does not clamp as the spec
  says.
- [X] **android: a `center` canvas draws in pixels in a box sized in dp**
  (scaled to the box now, `testdata/android_canvas_dp.txtar`):
  `draw.canvas` without a `scalingMode` is `Modifier.size(w.dp, h.dp)`, but
  its shapes are not scaled by the density, so on a phone the drawing fills
  only `1/density` of it. Robolectric's mdpi hides it.
- [X] **android: `ui.image`'s `fit` is not read** (a ContentScale now,
  `testdata/android_image_fit.txtar`): every source is
  contained, whatever `fit` says.
- [ ] **android: uint8 arithmetic doesn't reach Kotlin**: `uint8(n * 85)`
  emits an `Int` where a `UByte` is wanted, and the checker types a literal
  under `uint8(…)` as uint8 ("operator + not defined for int and uint8").
- [ ] No `alignSelf` in `ui.Style`: one child of a centered column can't
  stretch.

## Compiler and runtime bugs

- [ ] **interpreter: a timer gated by what it writes loses its writes beside
  another timer.** `if n < 5 { time.timer(@tick { n += 1 }) }` with a second
  timer mounted fires on schedule, but `n` stays 1: each tick writes into the
  scope of a mount the next `sched` replaces. Alone, or with an `if true`,
  it counts. `cmd/sngl/testdata/timer_gated_by_if_runs.txt` expects the
  interpreter to fail.

- [ ] **The getting-started persistence program won't build for
  `--language go --platform html`**: a window with a server-side action is
  rendered per request, and an `if` or `for` in it is drawn again on the
  client, which route mode cannot do for one page. html now declines it
  (`ir.Declined`, as the fuzzer wants) naming the window and the remedies,
  not `__renderSlot0`; the program itself still does not build.
- [ ] Under `--language go` on android, an effect's update function is moved into
  golib, where it reads the Model it does not have (`m.__effect0_key`).
- [ ] **`sngl test` off the interpreter.**
  - `t.tick()` throws on html and does not advance time on the Go and
    android agents; `t.test(…)` throws on html and prints no subtest line on
    Go and android.
  - Test names are mangled: `/Increments`, and `html//Ticks` under
    `--platform all`.
- [ ] Generated Go exports internal names (`Visible__inst0`,
  `SetVisible__inst0`, `Measurement`, `PxOf`, `LookOf`, `Side`).
- [ ] gtk4 sets a box's `orientation` with `gtk_orientable_set_orientation`,
  which a box the runtime has taken over answers as horizontal
  (`lib/platform/gtk4/rt/look.c`), and a widget's expand carries up to its
  ancestors as GTK carries it.
- [ ] **gtk4 draws a window's actions in a row over the content**, not in
  its header bar beside the menu button. The header bar's buttons are the
  runtime's own (rt's menu.c), so an action there wants a proxy kept in step
  with the `windowAction`'s icon, label and `disabled` as they change, as
  `Back` and `MenuEntry` are.
- [ ] **Only android swipes a `ui.pager`.** html could hear a swipe as its
  tabs' `sngl-swipe` does, and the desktop targets could turn a page by the
  arrow keys; the others show the selected page alone today.
- [ ] **Only android honours `ui.input`'s `autofocus`.** html's `autofocus`
  attribute is not reliably honoured on a field inserted after load, so it
  wants a `focus()` once the element mounts; the desktop targets ignore it.
- [ ] **A test can't fire a chip's events off android.** `c.x.remove()`
  reaches nothing on the interpreter and html (sngl:ui's chip body has no
  node that handles `remove`, only a button whose click emits it), and
  bubbletea, fyne, gtk4 and win32 generate no invoker for a chip's `click` or
  `remove` at all. android has a `remove` trigger
  (`cmd/sngl/testdata/chip_runs.txt`); the others want overrides of chip
  that a trigger can sit beside.
- [ ] Every lowering pass before LibFuncs never sees a library helper's body:
  NoStructSpread was moved after it, and nothing in `lib/` needs another yet.

## CLI

- [X] `sngl preview` lists the program's `output` as its targets, and every
  platform × language only for a program that declares none.
