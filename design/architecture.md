# Architecture

SNGL is a UI language that compiles to multiple platforms. The pipeline:

```
.sngl source → Parser → AST → Checker → Optimizer → Lower → Platform+Lang Codegen → Output
```

**Public API** is in `sngl.go`: `Parse`, `Format`, `FormatTo`, `FormatExpr`, `Check`, `Convert`. Keep this file intact as the stable surface.

## Codegen Plugin System

Every target is a `lib/` directory registered from the layout; its Go generator registers by key in `init()`, and both are looked up by name at runtime:

- **`codegen/codegen.go`** — defines `LangTranslator` and `PlatformGenerator` interfaces
- **`codegen/registry.go`** and **`codegen/declared.go`** — the registry: a `DeclaredPlatform`/`DeclaredLang` per lib target, resolved to the Go generator `RegisterNative` registered under the key its node names
- **`codegen/lang/`** — language translators (golang, javascript, kotlin), each registering with `RegisterNative` in `init()`
- **`codegen/platform/`** — platform generators (android, bubbletea, fyne, gtk4, html, win32), each registering with `RegisterNative` in `init()`; the packages are `lib/platform/<name>` -- see *A target is its library package*
- **`codegen/lang/languages.go`** and **`codegen/platform/platforms.go`** — blank-import all implementations; `cmd/sngl/main.go` imports these to trigger registration

`PlatformGenerator` optionally implements `TestRunner`, `PreviewStyler`, or `Snapshotter` interfaces (checked via type assertion).

**C is described as C spells it, and each language renders it (`codegen.CInterop`).** gtk4 and win32 are C APIs, and a platform that names C serves any language that can call it, where one naming cgo served Go alone. The checker parses a `#[c.native]` type name into an `ir.CType` on the declaration's `Foreign.C` -- a struct's type, or the target of a `#[c.native(…, cast)]` function -- and holds a function's name to a C identifier, so no `C.` or `unsafe.` reaches a declaration (`testdata/error_c_native_spelling.sngl`); a cast returns the struct declaring the type it names, or a node, which the platform holds as its handle (`checkCCasts`, which judges a library's declarations as it loads as well as a program's: a gtk4 cast answering an option passed and miscompiled in Go's wrapper mode, `TestLibPackageJudgesItsCasts`). `lower.CMarshal` writes each argument's conversion, and each call of a cast, as an `ir.CConvert` -- a string copied to `char *`, a number as a C scalar, a pointer cast -- and `irwalk` hands one to the language's `CConvert`, beside `CType` and `CCall`. A language that calls no C implements none of it. Python is the language each decision is checked against, though none renders it yet: it loads a library at run time rather than linking one, and has no compiler step of its own, so nothing here may assume a link step or a C compiler the language runs. Go's is `codegen/lang/golang/cinterop.go`: `C.` and the name, `unsafe.Pointer` for `void *`, `C.CString`, a pointer converted through `unsafe.Pointer` unless it is one already, and a C function's number converted back to `int` or `float64`. A cast keeps its argument's own conversion, so a number reaches a typedef'd enum as `C.cairo_line_cap_t(C.int(0))`, which cgo needs. A library body promoted after CMarshal ran is the library's own, frozen, and not rewritten -- `c.free`, which `ReleaseTemps` promotes -- so the Go renderer writes a cast call it meets as the conversion it declares. A `CConvert` is native to the compile-time folder, as a C call is: folding `lineCap("butt")` through one answered the C type's zero. No golden changed when Go moved behind the interface, which is what proves it. Since then the IR's C has grown what Win32 and GLib need, each described in `design/nodes.md`: a `#[c.native]` alias's typedef and a UTF-16 string (`CConvertNumber` by the alias, `CConvertUTF16`), a callback and the context and release C hands it (`CConvertCallback`, `CConvertContext`, `CConvertRelease`), and a C struct by value (`CConvertStruct`); a callback C calls with no context (`#[c.static]`), which each language defines a function for, and a variadic function, which Go calls through a C function of its one shape. `CCall` takes the call rather than its function, because what a call hands back is the call's type once `passRefParams` has made each `ref` a C function fills an out. What a language compiles beside the platform's files -- a link's C sources, Go's callback dispatchers -- is `CCompiler.CSources`, which `codegen.Generate` writes for a build, a test's launch and a dump alike.

**A generated file is written through its language's `FileEmitter`, and a scaffold file straight to its writer; neither goes through `text/template`.** The emitter owns the package clause, the cgo preamble and the import block, so a platform writes only a body and requires each import (`RequireImport`); gtk4's `model.go`/`callbacks.go` and Android's `MainScreen.kt`, `Theme.kt` and a batch snapshot's activities are written that way. Gradle files and the manifest, which no translator speaks, are `codegen.WriterFile`s. `text/template` looks names up with `reflect.Value.MethodByName`, and a binary that can reach that call keeps every exported method of every type it holds, since the linker can no longer tell which go unused. With Android's scaffold written as templates that was half the playground's wasm (100 MB, over GitHub's file limit for the pages deploy, to 52 MB without), most of it typescript-go's AST. `internal/playground`'s `TestWasmLinksNoTemplatePackage` holds the wasm to it.

**The release CLI reaches no reflective method call either**, and `cmd/sngl`'s `TestBinaryReachesNoReflectiveMethodCall` holds it to that by reading the linker's dependency dump (`-ldflags=-dumpdep`), which marks each reached call `<ReflectMethod>`. Whether `text/template` is linked is the wrong question for the CLI: cobra imports it and runs it only for a custom help template, which sngl never sets. glamour ran every style's `Format` through it, so `sngl doc`'s renderer cost a third of the binary (66.6 MB stripped, 44.8 MB without). sngl uses glamour from the fork `github.com/sngl-lang/glamour` (a `replace` in `go.mod`), where a `Format` substitutes `{{.text}}` and nothing else; every built-in style says no more.

**Two more forks trim what the CLI embeds.** `github.com/sngl-lang/typescript-go` (branch `sngl-rename`) carries no translated diagnostics, since SNGL reports in English and all thirteen catalogs were linked (1.1 MB). `github.com/sngl-lang/chroma` (branch `sngl-v2`, from v2.27.0) keeps only the lexers SNGL shows -- the repository's fences, its targets and import schemes, and the config formats beside them -- for 1.9 MB. A fence in any other language, in the docs or in a program's `md:` markdown, renders as plain text; a lexer comes back by restoring its file from upstream in the fork.

## Codegen Models

Platforms choose between two intermediate representations based on their rendering approach:

- **MutationModel** (`codegen/model.go`) — emit a static tree once, then generate targeted `Updater` functions to patch when state changes. Used by HTML and Fyne. Interfaces: `MutationModelEmitter`.
- **RenderModel** (`codegen/model.go`) — re-render the full view from state on every change; framework handles diffing. Used by BubbleTea and Android/Compose. Interfaces: `RenderModelEmitter`.

Both start from `codegen.AnalyzeCommon(doc)` which extracts model fields, computed deps, functions, structs, and timers into a platform-independent `CommonAnalysis`. That struct is read-only to a generator and holds no `*ir.Package`: what a generator *writes* as it emits — helper flags, registered CSS — is `codegen.Emission`, which a platform embeds beside the analysis. Keeping the two apart is what makes `dump --stage analysis` a dump of the analysis rather than of the whole IR graph plus the emitter's scratch space.

## Platform Details

**A platform translates a `ui.Style` in SNGL.** Each override passes its
`style` to a `const func` of its own package -- `lookOf` in
`lib/platform/<name>/style.sngl` on bubbletea, fyne and gtk4, `modifierOf`,
`textStyle` and the arrangements on android, `css` in `html.sngl` on html --
over the host declarations the package already has, and the Go generator
names no Style field. One function serves a literal Style and a held one: a
literal holds only the fields written (design/types.md), so a literal's
translation folds to what it sets. `flex` is read by the parent: a context
on android, the Layout on bubbletea, the Box on fyne, the box the widget lands
in on gtk4, CSS on html.

**A grid is a box each target lays out a row at a time**, its children the
box's own, so a loop's copies and a render slot's come and go as in an
`hbox`: CSS's grid of `minmax(0, 1fr)` tracks, or a wrapping flex row, on
html; a GtkBox under a custom layout of gtk4.sngl's (`_gridMeasure`), since
GtkFlowBox wraps each child in one of its own that a slot's anchor is no
sibling of; `fynelayout.Grid`; `SnglGrid` on android (`grid.kt`), since
FlowRow's equal columns are weights a short last row stretches across; and
`tui.Grid` on bubbletea, where a grid's Layout makes each node of a loop or
a branch a cell (`irViewContext.cells`) and the box it is in learns its
width as it does for a growing child (`gridded`). A flow's height is its
width's to say; GTK and Compose measure height for width, and fyne, which
asks a minimum before it gives one, takes the rows of the width it last laid
out at and refreshes where that changes. `cmd/sngl/testdata/grid_runs.txt`
pins every target.

**A literal Style is translated at build time on every target.** fyne's and
gtk4's `lookOf` build a host record or CSS text in plain SNGL, which the
optimizer interprets and spells back as a literal. bubbletea's `boxLook` and
android's `styleModifier` call `#[go.native]` and `#[kt.native]` const funcs,
which `interpretFunc` refuses, so `reducedCall` (`internal/optimize/reduce.go`)
runs the body on expressions instead: with the arguments bound, each branch is
settled and the builder comes to the one chain it returns,
`lipgloss.NewStyle().Foreground(…).PaddingTop(1)`. A branch the build cannot
settle leaves the call, and so does a computed value the chain would read
twice. A builder therefore holds what it tests and then uses in a local
(`var top = side(…); if top != 0 { l = l.paddingTop(top) }`), and does nothing
but declare locals, assign, branch and return. Only library functions that
reach a native call reduce: a program's own function stays the function it
wrote (`testdata/literal_style_is_the_chain_it_builds.txtar`).

**`ui.spacer` is `flex: 1` on every platform**, its own `flex` a share in
its place: each override writes `{flex=1, ...style}` (bubbletea, reading
the one field, `style.flex == null ? 1.0 : style.flex`). It grew unasked on
html, gtk4 and fyne and not at all on android and bubbletea, so a toolbar's
spacer pushed nothing there (`cmd/sngl/testdata/spacer_grows_runs.txt`).

**A field a platform cannot express is listed, with a reason**, in its
`const unstyled list[string]`, html's empty. `lib`'s
`TestEveryPlatformAnswersEveryStyleField` holds the fields each platform's
package reads off a Style, together with that list, to every field of
`ui.Style`, so a field added there fails each platform until it reads it or
says why not, and a listed field read is a stale reason. `none` draws
nothing and is not held to it. A program's write of a listed field does not
warn: only a literal shows the write, and a multi-target build would warn per
target with no way to say a field is meant for one.

- **html** — two modes: a static site (`html.site`, and what a `ui.app` builds) and a served one (`html.server` in a Go artifact). Every element's `style` is the `list[Declaration]` `css` answers for a Style, so an override writes `style=css({…, ...style})` and a program writing a raw element writes `style=html.css({…})`; the fold reduces each declaration the build can read to text in the markup, and one only the page knows is a `setProperty`, grouped so a shorthand written empty clears no longhand set beside it (`_snglSetStyles`). A side is a longhand of its own, the first of its own field, its axis's and the whole's that is set, so a whole the page writes leaves a side the build wrote where it was (`cmd/sngl/testdata/style_side_zero_runs.txt`'s `kept`); written as the `padding` shorthand after the side's static attribute, each write reset it. A node's updaters run after a handler only where the lowering wrote none into it: NoReactivity writes every reader after each write, a node carrying the program's own `#id` included, which html once took for a node it had not lowered and updated twice (`inlineUpdated`, `testdata/html_handler_updates_named_node_once.txtar`). Its overrides of `ui.badge`, `ui.chip` and `ui.avatar` render what sngl:ui's bodies do and carry `sngl-<name>` classes, with a modifier per choice (`sngl-badge-success`, `sngl-avatar-large`), so a page's stylesheet reaches every one: A constant loop's copies of a node carrying an `#id` are elements of their own, each with its own variable (`nodeID`, `testdata/html_loop_node_id.txtar`). What such copies share is written once: handlers alike but for the constants they hand a function are one listener over a table (`groupHandlers`, `testdata/html_unrolled_handlers_shared.txtar`), and a style three elements have is a class (`shareStyles`, `testdata/html_shared_styles.txtar`), unless the script writes that element's style or class or the page links a stylesheet, whose rules an attribute outranks and a class might not. So a rule of html's own that an inline style must beat is no more specific than one class. A window's `@key` is a `sngl-keys` element the override puts after its content, listening for a keydown in the capture phase on its `<dialog>` or, for the document, on the document, so it hears each key before the element with the focus does, and dispatching it as a cancelable `key` event whose fields are the KeyPress; `stop` cancels that event, and the element then prevents and stops the keydown and the keyup after it, since a button the space bar presses clicks as the key comes up and a card clicks in its own keydown listener (`TestWindow_HearsAKeyBeforeTheFocusedButton`). A key pressed in a `<dialog>` is that window's alone: html's dialogs are not modal, so the window with the focus hears the keyboard. A key composing in an input method, a modifier alone and a key lib/ui has no name for pass untouched, and a window whose call site handles none has the element pruned (`codegen/platform/html/keys.go`). A test's `c.<id>.key(press, stop)` hands the press to the element as written and, unstopped, dispatches it where the focus is as a keydown the element lets by. `focusable=false` is `tabindex="-1"` and a mousedown that prevents the focus a click gives (`window_key_browser_test.go`).
  - What the page shows before anything writes to it is in the markup: `htmlGen.firstRender` folds a text's or an attribute's read of state with each var at its initial value, and the script then writes neither at start. A property the markup has no attribute for (`value`), a text that varies with the reader's locale, and a test or preview build, which set state from outside the page, are still written by the script (`testdata/html_static_text_in_markup.txtar`).
  - A style's `flex` is written with `min-width:0;min-height:0`: a flex item's minimum is its content's in CSS, so a box given a share grew with what it held, a scroll in it never scrolled, and a grid loading a page at its end loaded them all (`testdata/html_flex_child_bounded.txtar`).
  - JavaScript's `===` is an object's identity, so `==` between structs, colors included, payload enums and lists is written out field by field and element by element from the type (`jsEqualExpr`); written as `===`, two colors alike were unequal (`cmd/sngl/testdata/struct_equality_runs.txt`, `struct_list_equality_runs.txt`). A test runs in a module beside the page and finds the page's funcs and consts on window, where a test build publishes both -- except a name the window holds as its own (`javascript.WindowOwn`): `closed` and `top` have only a getter, so the page raised as it booted, and `status` took a func as a string. Those go on `window.__snglOwn`, the module binding each func to a lookup there and reading each const there where the test reads it (`cmd/sngl/testdata/window_own_names_runs.txt`).
  - a static site (`html.site`, and what a `ui.app` builds): one document per page of the `nav.stack` a window holds, written at the page's href with inline JS, or one `index.html` for a window that holds none (see *Navigation*). Every window after the first one that is always there is a `<dialog>` in its document, in every page's (see *html writes its document from a Window* in design/windows.md).
    Pages are written one at a time from what `documentsOf` decides, folded with `codegen.Request.Fold`, and a page's script is written from the package, which holds every page's component factories and render slots. So those are marked as they are written and `pruneDecls` keeps the ones the rest of the script names: written whole, a site of N pages carried N pages' factories in each and built in N² time.
  - an `html.server` in an artifact of a language whose translator implements `codegen.HTTPCompiler` (today: Go, a `go.main`): route mode. html collects the pages of the stack a window holds -- or a window that holds none -- into `HTTPRoute`s and delegates code gen (mux syntax for dynamic paths, server entry, `main()`/ListenAndServe) to the language via `CompileHTTP`. The platform carries no language- or framework-specific logic. POST actions are emitted only for handlers that transitively call functions imported from the target language (e.g. `go:` funcs in a Go server); other handlers stay pure client-side JS. Static mode errors the build if any page's href is a pattern. Two pages whose route patterns conflict -- some path matches both and neither is more specific -- are a build error too, since net/http panics at startup on the second registration (`routesConflict`, held to ServeMux itself by its test).
    The server is a program of its own, with no Go platform to write it: `CompileHTTP` declares the package's types, helpers and consts as `WriteProgram` does, puts each function and type method on the route's State, and then keeps only what `Handler` reaches (`shakeDecls`). A session starts at the program's initial state, set by `new…State` from `StateVar.Init`. What the page's lowering added goes: `LogicalMutations` drops the DOM patches and the locals only they read (`testdata/route_server_declares_what_it_reaches.txtar`).
    Browser testing via CDP (go-rod) is gated behind `//go:build !js` so WASM playground builds exclude it. A `testing_js.go` stub satisfies the interface for WASM.
- **bubbletea** — generates Go TUI code (`model.go`); supports `golang` lang only.
  `Update` takes the Model by value and hands back the copy, so what the
  program holds lives in a `modelState` the Model embeds by pointer, which
  every copy shares: a closure captures the Model where it is made and writes
  the state a later `Update` hands back. The event loop owns that state, so a
  function literal written as the argument of a call that runs it off the
  loop (`lower.LeavesTheLoop`: `async.start`, a `schedules` native) closes
  over a snapshot taken where it is made instead -- a deep
  copy, through the language's value copy, that it reads and writes alone
  (`golang.OffLoopSnapshots`, `emitSnapshotMethods`). Only a literal written
  there: a named function or a func value handed instead runs on the shared
  state (#273), and so does a func value kept in state that such work calls
  (#274). What such work writes of the snapshot reaches nothing the program
  shows, so each write of the program's state it makes in place -- in its
  literal, or in a function literal it calls there, as a query's fetch is
  once spliced -- is posted back with what lowering put after it
  (`passOffLoopWrites`): a waiting handler's `mon = "b"` wrote the copy and nothing
  rekeyed, and fyne and gtk4 wrote the Model off the thread that draws it
  (`cmd/sngl/testdata/fetch_writes_the_page_runs.txt`). Work reaches the
  program by **posting back**: `async.do` is a closure sent on
  `__snglPosts`, which Init and every Update after one listen on with a
  `tea.Cmd` and Update runs as a `__snglPostMsg` (`bubbletea/post.go`). The
  closure carries the Model it writes: inside an off-loop literal that is the
  Model the literal was made from, kept beside the snapshot as `__live`
  (`GoIRContext.LiveModel`, `evalPost`), so a post writes the state the loop
  shows and never the copy the work read. A test's `t.wait` runs the posts as
  they arrive, on the goroutine that owns the Model as Update does, and a post
  a finished test left behind writes only that test's Model. Posting touches
  neither #273 nor #274: a post from such work carries the shared Model it
  already wrote. `codegen/platform/bubbletea/async_run_test.go` runs the
  snapshot halves under `-race`.

  A Layout joins its parts with `tui.Spaced` and `tui.Join`, which leave out
  a part that draws nothing and put the Layout's `spacing` between two that
  draw; a loop's copies and a branch's nodes are joined the same way, being
  parts of the Layout they are in (`irViewContext.join`), so a loop of badges
  is spaced as badges written out are, and the panels of the tabs not shown
  were each a blank line. A cell is one pixel wide and two tall, so a length
  across is `cellsOf` and a height or a column's gap is `rowsOf`, twice the
  pixels to the cell (`lib/platform/bubbletea/style.sngl`): a 192px image
  was 24 rows around a 12-row picture, and a picture fits the size its box's
  look gives (`tui.PictureBox`). A component whose body grows into a
  Layout's free space is handed the width it is placed in (`__availW`), and
  the view's own is the terminal's, 80 where it has said none (`tui.Avail`),
  so a table's columns after a flexing one line up row to row. A Layout's
  `alignItems` also places the joined block in a box wider or taller than it
  (`AlignHorizontal`), so a card's names sit in its middle
  (`cmd/sngl/testdata/layout_bubbletea_rendered_runs.txt`,
  `cmd/sngl/testdata/layout_bubbletea_aligned_runs.txt`). A growing child
  under an `if` or a `for` is a part of the Layout as one written directly
  is: the statement is written around the parts, each node it renders one of
  its own (`renderIfParts`, `renderForParts`), where joined as one part the
  grower took only its own size
  (`cmd/sngl/testdata/style_bubbletea_flex_under_if_runs.txt`). The closure
  a grower renders in runs once its later siblings have rendered, so where
  it holds a loop's focus stops or canvas copies they are counted where it
  stands, and the closure starts from the counts it had there
  (`countAhead`): counted in the closure, they came after its later
  siblings', and the copy drawn focused was not the one Tab had reached
  (`cmd/sngl/testdata/style_bubbletea_flex_focus_in_loop_runs.txt`,
  `TestAGrowingStopInALoopKeepsItsPlace`).

  What a lipgloss style cannot say is a `tui.Fit` beside the look, which
  `fitOf` builds from a Style's `whiteSpace`, `overflow` and `display` and
  each primitive renders through (`tui.Render`): `nowrap` and `pre` break no
  line and cut one wider than the box, since a terminal has nothing beyond the
  box to draw it on, where lipgloss's own Inline would also have dropped the
  box's padding, border and margin; an overflow that is not visible cuts what
  is taller than the box inside its frame, where lipgloss grows the box past
  its height; and `display=none` draws nothing and takes no line, nor a focus
  stop: each override's `Focus` record is enabled where its Style does not
  display it none, as CSS focuses no element displayed none. A component
  rendered by a method of its own may draw nothing as a node may, so its part
  is left out of its parent's where it is empty (`appendPart`): joined, the
  empty string was a blank line
  (`cmd/sngl/testdata/style_bubbletea_display_none_runs.txt`). A literal
  Style's Fit folds to `tui.Fit{}` and the primitive renders as it did. A
  Layout's `justifyContent` places its parts in what they leave of its extent
  (`tui.Join`), which it learns as it does for a growing child, and where a
  child grows the free space is the child's
  (`cmd/sngl/testdata/style_bubbletea_fit_runs.txt`).

  Bubble Tea draws the view again on every message, so what sends messages
  while nothing changes is what a program costs. A widget that ticks itself
  -- a spinner, whose init is its own Tick -- sleeps while the view does not
  draw it: the view marks what it drew, Update keeps a sleeper's next tick
  only while it was drawn, and a view drawing one asleep signals `__wake`,
  which a command waiting since Init turns into the message that ticks it
  again (`bubbletea/sleep.go`). The Pokédex's four spinners, on pages not
  shown, drew the whole view forty times a second. A post Update runs drains
  the ones queued behind it, so a thousand answers arriving together are one
  draw rather than a thousand (`__snglDrainPosts`). A picture is decoded once
  per URL (`snglimage.Load`) and drawn once per size (`tui.Picture`), its
  colors written where they change along a row; and a Layout whose Style asks
  for nothing lipgloss draws -- only a gap, a flex, where its children sit --
  says so in `boxed` (`drawsBox`, folded at build), and the view hands on the
  block it joined without rendering it again, as every box around it measures
  it anew (`bubbletea/redraw_run_test.go`).

  A handler's body is written into Update's switch, so one holding a
  `return` is a closure called there (`handlerLines`): inline, the return
  was Update's, which answers two values, and a timer's or a scroll's
  handler returning early skipped what follows it
  (`cmd/sngl/testdata/handler_return_runs.txt`).

  A window's `@key` runs before Update's switch, so it hears every key first
  -- ctrl+c, the close, aside (`tui.KeyName`) -- and a handler that calls
  `stop` leaves `msg` nil, which no case and no forwarded widget takes; the
  stop focus is on is `editing` where its `Focus.typing` says it takes what
  is typed. A click presses a stop by sending its key through Update with
  `__unheard` set, and the window does not hear that key, since none was
  pressed; a test's trigger hands the handler the test's own KeyPress, tells
  the test's `stop` where it stopped, and otherwise sends the key through
  Update the same way (`bubbletea/key_run_test.go`).

  A Layout given `press` marks its whole box as its first focus stop, so a
  click anywhere on a clickable card presses the `›` that is the card's stop;
  the loop's position is read before the card's children move it on
  (`markPress`, `bubbletea/click_run_test.go`). A Widget's `events` name the
  key a click presses, as a Styled's do: a select's is Enter, which opens it.

  The stop focus is on is marked `>` at its start, and where its box has an
  edge -- a button's, given a rounded one where its Style draws none
  (`tui.ButtonLook`), a tab's, a select's -- the edge is drawn bold
  (`tui.Focused`); a tab's corners on the panel's line turn bold only up the
  tab's side. A select drew only the bold edge and the rest only the mark.

  A card is Material's filled card: a dark surface (`tui.CardLook`) under
  all of what it holds, since a box's background ended at the reset the
  first block styled inside it ends with (`tui.Paint` sets it again after
  each). A clickable one is a stop drawn blank, `>` while focused, where it
  was a `›` beside the content. As in CSS, a box stretches across the column
  it is in unless it has a width of its own or its column aligns it
  (`tui.Stretch`), and across a grid's column (`stretches`): a card was as
  wide as its name and its names centered in that width. A gap, a padding
  or a margin is the nearest whole number of cells across (8px) or rows down
  (16px), none for a sliver; down, it was counted in cells, and a badge's
  2px above and below its name were a blank row each, and the moves
  table's 4px gap a third.

  A select is a button, and an open one's choices float below it over the
  view (`tui.Floats`, the Model's `__floats`): its view marks its block and
  hands over the popover, the view's scans take the marks out where they are
  drawn -- the content's and each overlay's box -- and `Draw` lays each
  popover last, above the button where there is no room below. While one is
  open, Update closes it on Esc, on Tab and on a click outside it, before
  anything else hears them, so Esc goes back no page; a click on it is the
  select's, forwarded, rather than a press of the stop it covers.

  A scroll is a Layout given a `scroll` axis, its content laid out unbounded
  down it and cut to the extent the box is given at the offset the Model's
  `tui.Scrolls` keeps, keyed by the node and the copy of each loop around it
  (`scroll.go`). Across, the content is given the scroll's width, as CSS
  gives a block: a column that grows fills it, so a table's lines line up,
  and what cannot shrink to it spills past it, where a scroll moving across
  shows it; a grid's column is never narrower than its widest part that does
  not grow. Laid out unbounded, each line of the Pokédex's moves table was
  its own width (`wrap_run_test.go`). A text breaks its lines at the width of
  the column it is in (`tui.Within`), which a column with a frame gives as
  the width inside it; a text run past it was broken again by the box around
  it, its padding on the first line only. Its block is marked as a click's is, so the wheel scrolls the
  smallest box under it moving along the wheel's axis; PgUp and PgDn page the
  one focus was drawn in, and Tab brings the stop it lands on into view,
  which the scroll finds in its content before cutting it
  (`tui.Clicks.Find`). A drag is the terminal's, which selects text with it.
  `@reachEnd` is the view's to notice and Update's to run: the view signals
  `__wake`, as one drawing a sleeping widget does, and Update runs the handler
  of each scroll whose end is in view at a size it has not reported. A scroll
  in a loop has no handler, since Update has no copy's loop variables
  (`bubbletea/scroll_run_test.go`).

  A widget bound two-way writes its value back where Update forwards a
  message to it and where a test's invoker puts one in, and where the bind's
  write-back handler (`ir.FuncLowering.WriteBack`) does more than assign --
  the effect lowering's marks and settle for an effect keyed on the var -- the
  write-back is that handler, a `__<widget>_<prop>` method run when the value
  moved (`writeBack`). It was the assignment alone, so the var moved and no
  `@update` keyed on it ran, for a key as for a test
  (`cmd/sngl/testdata/bound_widget_effect_runs.txt`,
  `TestTypingIntoABoundInputRunsItsEffects`).
- **fyne** — generates Go desktop code; supports `golang` lang only. Its Go emitter knows three `#[intrinsic]` primitives, which differ only in the children contract a declaration cannot express as data: `Widget` (none), `Container` (a default slot, children attach through a method) and `Wrapper` (a default slot bounded to one, the child is assigned to a field). *Which* Fyne widget one becomes is a `Spec` record passed as a prop — Go constructor, its arguments, the Go type, the import paths, the setter behind each value prop, the callback field and Go signature behind each event. `codegen/platform/fyne/spec.go` decodes it and nothing else in the platform names a Fyne type. Label, Button, VBox and the rest are ordinary components in `fyne.sngl` carrying a Spec, so wrapping a widget from a Go module the compiler never heard of is writing one more — `codegen/platform/fyne/third_party_widget_test.go` is that, done in SNGL alone. A prop an `Arg` hands the constructor and no `Setter` writes is the constructor's: its write, or a pass's copy of it, is answered there and any other is refused -- a `Grid`'s column count. A top-level const is a file-scope `var` on fyne, gtk4 and bubbletea alike, which a free function reads by name (`golang.PackageConstDecls`, `cmd/sngl/testdata/const_in_free_func_runs.txt`). A loop ranges over a pass's own list as the local it is; only a slot's list is the receiver's field (`OnIter`, `cmd/sngl/testdata/list_lambda_in_record_runs.txt`). A style's `width` and `height` are the node's Box's, which lays it out at that size in place of its own minimum, since Fyne asks no widget to be a size; a bold or italic label also gets that face as its TextStyle, which it measures itself in, beside the theme that draws it; and an instance whose body renders no node is `fynelayout.Nothing()`, hidden, where it was a blank label taking a row (`testdata/fyne_style_size_face_nothing.txtar`, which pins gtk4's hidden root too). A label's background is not painted: Fyne's theme colors no label's box, so a `ui.badge` reads as plain text there. fyne's driver hands a key to the focused widget alone, so a window's `@key` hears it first only because each widget this platform builds that takes focus -- button, check, select, entry, date entry, link -- is a fynelayout wrapper whose TypedKey, TypedRune, TypedShortcut and AcceptsTab ask the window before the widget it embeds, and drop a key the window stops; with nothing focused the canvas's typed-rune, typed-key and key-down handlers hear it (`fynelayout/key.go`, `focus.go`). A key is heard at the first of the driver's steps that names it as `@key` does -- a character at its rune, the space bar at its key, which presses a button before the rune arrives, Tab at the AcceptsTab the driver asks before it moves focus, a modified key at its shortcut -- and a later step follows that verdict unheard. A stopped Tab with nothing focused has every wrapper report itself disabled until it is released, so the focus the driver moves finds nowhere to go. The handler takes the program's own KeyPress, which fynelayout cannot name, so it is attached through `HearKeys`, generic over the struct's shape, and a test's key is heard as written and, unless stopped, delivered as the driver would, unheard (`PressKey`, `TypeKey`, `codegen/platform/fyne/window_key_run_test.go`). `focusable=false` is the wrapper's `noTab`, which reports itself disabled to the focus manager alone, so Tab and a tap pass over it while it draws and presses as the widget it embeds; a field keeps its focus, since a disabled report refuses its paste. A widget written in Go that takes focus, and the ones fyne builds inside its own -- a select's open menu, a date entry's calendar button, a rich text's links -- hand the window nothing.

  A value has to reach the emitter through a *declared* prop, since that is what lowering turns into the `node.prop = expr` assignment the translator sees. So the primitives declare a vocabulary of value props by type (`text`, `placeholder`, `number`, `flag`, `options`) and `Setter` binds one to a Go method — the vocabulary grows with the types a setter takes, not with the widget count. Same for `@click`/`@change`/`@input` and `Handler`. A node's Style is `lib/platform/fyne/style.sngl`'s to translate: `lookOf` builds the `look` a primitive takes, a `fynelayout.Look`, and a node whose look folds to nothing is not wrapped, while any other is shown in a `fynelayout.Box` that draws its margin, border, fill and padding and puts it under a theme of its own. A vbox or hbox is a `fynelayout.Weighted` layout, which reads each child's `flex` share off its Box (`testdata/fyne_style_fields.txtar`). A Style's `cursor` is shown over the node's Box by a pointer area drawing nothing, which a desktop driver asks, as it asks any `desktop.Cursorable`, walking down the tree under the pointer and taking the last it meets: the area sits over a widget the Box shows, so an entry gives its text cursor up to its Style's, and under a container's children, so a box inside one says over it. A widget a styled container holds keeps its own cursor, where CSS's would inherit the container's (`pkg/go/fynelayout/cursor_test.go`, `testdata/fyne_style_cursor.txtar`).

  **A child's `flex` is the child's own**, read off its Box, not a position in its box: a render slot's anchor and content land among the children the box was built with, and a weight read by position went to a hidden anchor while the scroll that asked for it packed at its minimum (`testdata/flex_after_slot.txtar`). A box built as Fyne's `VBox`/`HBox` -- a window's, a page a navigation stack shows -- is made a `Weighted` one by `fynelayout.Adopt` when a growing child is inserted (`InsertBefore`, `Toplevel.Add`). A render slot's `InsertBefore` lays its box out again and refreshes nothing it already held: a refresh reaches every child, and a theme override refreshed is a new theme scope, which Fyne's text-metrics cache is keyed by, so each row a slot inserted measured every themed label in the box again -- a table of fifteen moves, drawn again for each of its fifteen answers, took seconds (`TestInsertingRefreshesNoOtherChild`). What it inserts takes the theme override the box's other objects are under, since Fyne's `ThemeOverride` reaches what is added beneath it only when refreshed: a row a slot added under a styled vbox kept the app's theme until the Box's look next changed. The inserts wait in `themeLater` and a Box's draw walk (`boxRenderer.Objects`) applies them together, one override over each container's new objects and one layout of it (`applyThemes`): applying an override clears Fyne's text-metrics cache, so applied on each insert, every row measured its siblings again -- a fifteen-row table drawn again took 27 ms against 2.5 ms unthemed, and takes 6 ms applied together (`BenchmarkSlotRenderUnderABox`). Not as a Box is measured or laid out: a boxed cell of a row the render builds is measured before the row is inserted, and applied the rows before it one by one. A Box applies its theme again the first time it is laid out, since a build gives it its Look before adding what it holds and a render slot fills before the window shows: a styled vbox's own children were drawn in the app's theme (`TestRowsAddedBeforeTheBoxShowsTakeItsTheme`, `TestARenderSlotRowTakesItsBoxsThemeRuns`).
- **android** — generates Android app code in Kotlin. The screen is always Kotlin; a program that imports a Go package (`go:…`) reaches it through golib.aar with JSON across the two sides, each called function getting an exported wrapper in golib and the Kotlin side an object per package (`codegen/platform/android/gobridge.go`; see *Import schemes* in `design/import-schemes.md`). Each Go struct there is an `@Immutable` record of `val`s, and a write through one rebuilds it along its path with `copy()` (`testdata/android_go_bridge_writes.txtar`); a write through a parameter's is declined. A call into the package from anywhere else, or one whose signature the bridge cannot carry, is refused (`goCallOutsideLib`; `testdata/android_go_import_bridge.txtar`, `cmd/sngl/testdata/android_go_import_refused.txt`). The page's state is a `MainScreenState` the process holds (`SnglProcess`, started by the app's application component's `onCreate`: `sngl:platform/android`'s, which `ui.app` and a bare `android.app` hold, or the program's own `#[android.component(application)]` in its place), since android's application is the process; the effects above the window mount when it starts, and the system back at the root sends the app to the background (`design/ownership.md`, `design/windows.md`). Declares `navigation`: `sngl:ui/nav` is a Compose `NavHost` with typed routes (see *Navigation*), Kotlin only. A window's content that reaches its Screen through a slot -- a window under a reactive `if`, an instance of its own -- is wrapped in a `Column` carrying `safeDrawingPadding`, the inset the direct route puts on each root node (`testdata/android_window_slot_inset.txtar`). Each Column the generated code writes rather than a vbox -- that one, a window's several nodes, a nav page's -- provides the share a flexing child takes there through Compose (`LocalFlexShare`, in the `flexshare.kt` the platform ships), and flexShare's default, `snglFlexShare`, reads it, else the screen: a slot's content is composed where the slot is invoked, which no closure its caller wrote could name, and a child there read the screen's share and filled it (`testdata/android_flex_in_written_column.txtar`, `cmd/sngl/testdata/android_flex_written_column_runs.txt`). A component built at run time types a slot it inserts directly in a Column, a Row, a Box or a scroll with that layout's scope as the lambda's receiver, and hands its own at the insertion, as Compose's layouts type their content (`slotReceivers`): the flexShare the context lowering hands the content is the layout's `Modifier.weight`, a member of ColumnScope and RowScope, and without the receiver the caller's lambda did not compile (`cmd/sngl/testdata/android_flex_slot_in_instance_runs.txt`). A method on a type that reads the page's state is a function of the page taking its receiver first (`pageTypeMethods`, `Pt_sum(p)`), since that state is `MainScreenState`'s members; one that reads none is an extension (`testdata/type_method_receiver.txtar`). A table is a Column of Rows whose cells each take an equal `weight` of their row, declared as a `Modifier` native in `android.sngl`; a Style's `flex` in a Row is `weight` with `fillMaxHeight`, which stretched each row down the whole column. A Row or Column's `gap`, `justifyContent` and `alignItems` are its Arrangement and Alignment arguments (`columnArrangement` and the rest in `lib/platform/android/style.sngl`), and a flex child fills the cross axis only where `alignItems` leaves it stretched: `fillMaxHeight` fills the most a row may be, which made a stats bar the whole screen (`testdata/android_box_layout.txtar`, `testdata/android_flex_aligned.txtar`). A weight in an unbounded axis -- a Row in a horizontal scroll, a Column in a vertical one -- measures to nothing in Compose where html's flex takes the content's size, which left the Pokédex's move names no width and each row a letter per line: a vbox's, hbox's and scroll's line carries `snglFlexible` and a share `snglFlexed`, which marks the nearest line as it attaches, and a marked line with no bound along it is bounded by its content's intrinsic size (`flexible.kt`). A marked line marks the line it sits in across it too, so a column with no bound across it is as wide as its widest row and each row fills it, as html's stretched rows do: bounded each by its own content, the Pokédex's move table's columns did not line up. A parent's `onAttach` runs after its children's, so a line finds the one it sits in after it may have been marked. Only a marked line asks, since an intrinsic pass costs the subtree, and one holding a pager or a lazy list, which refuse to be asked, measures as Compose would. An `option` argument a call hands null is left out, so Compose's default stands. A Style's `maxLines` and `whiteSpace` are Text's `maxLines`, `overflow` (an ellipsis) and `softWrap`: each answers the prop's declared default where the field is unset -- a host const, `wrapsLines` rather than `true`, since an argument is left to Compose only where it names the host value the default names -- so a text that sets neither passes neither (`testdata/android_text_lines.txtar`). The select is an override holding whether its menu is open; the semantics a test chooses through is `snglChooses`, a Kotlin modifier the platform ships (`chooses.kt`), since Compose spells it as a lambda with a receiver. A `color` the program sets is the theme's primary, of the dark scheme as of the light, and with none the device's dynamic colors stand. The theme is light or dark as the device is, unless `theme` (`android.Theme`, on `app` and the platform) says `light` or `dark`; it was always light, and a dark phone opened the app white. The option is honoured in three places: `Theme.kt`, the system bars, and the window behind the first frame. `Theme.kt` declares `AppTheme(dark: Boolean? = null, …)`, its content in a `Box` on a full-window `Surface` of the scheme's background (`setContent`'s view wraps its content, so a `Surface` the content's size was a box of the scheme's color on the window's own, and the `Box` measures the content as it would with no `Surface`), and `appBarStyle(dark: Boolean? = null)`, the bars to match, `SystemBarStyle.auto` where the device decides; `dark == null` is what the option says. The library's `edgeToEdge` and `theme` take the option; the two activities Go writes, a batch snapshot's and a device test's launcher, pass `dark = false`, since a recorded picture does not follow the phone. For the same reason a test's build and a snapshot's are `light` whatever the program says (`configFromRequest`, `Snapshot`), as a batch snapshot's manifest and each doc's `Theme.kt` are: a doc is generated sources only in a sub-package of its own, where its `.ui.theme` imports resolve, so the batch writes a `Theme.kt` there beside the base package's (`TestBatchThemeImportsResolve`, `TestTestBuildsAreLight`). A sources-only host supplies `AppTheme` and `appBarStyle(dark: Boolean? = null)` in its `<package>.ui.theme`, since the generated screen and the library's `edgeToEdge` import them from there. The window is the application's `android:theme`, a `Build` column of the `application` row of `mavenpkg`'s table (last, after `cleartext`), which `applicationElement` always writes: the platform's `Theme.Material.Light.NoActionBar` or `Theme.Material.NoActionBar` where the app says light or dark, and `@style/Theme.App` where it follows the device, declared over the light one in `res/values/themes.xml` and over the dark one in `res/values-night/themes.xml`, so a dark phone does not flash white before Compose draws (`testdata/android_theme_accent.txtar`, `testdata/android_theme_dark.txtar`, `TestGoActivitiesPinLight`, `cmd/sngl/testdata/android_theme.txt`). A window's `@key` is a hardware keyboard's key, heard before any view: `SnglWindowKeys` (`keys.kt`) sits in front of the activity's window callback, which the decor view hands a key to first, and asks the handler at the key's press; a stopped key is consumed, its release with it, so no field types it, no focused button clicks on its Enter, and Compose moves no focus on its Tab. An Escape the handler leaves and nothing takes is the system's back while the window can go back, and ends there while it cannot; the back key itself is `@back`'s and never reported. `editing` is asked of the focused composition's semantics, a focused node that `IsEditable`, since a Compose field is no view of its own, and `currentFocus` is null under Robolectric while a composition holds the focus. An input method has a key before any view and the on-screen keyboard sends none, so neither reaches the window; nor does a key pressed while a `Dialog`, a window of its own, is open. A test's `c.main.key(press, stop)` hands the handler its own KeyPress, and a key it leaves is pressed into the decor view with the handler muted, after leaving touch mode as the system does for a hardware key, without which Compose lets no button take the focus Tab moves (`cmd/sngl/testdata/android_window_key_runs.txt`). `focusable=false` is `focusProperties { canFocus = false }` (`focus.kt`), folded away for the literal default; a field keeps its focus, since unfocusable it takes no typing. A `ui.input` is `singleLine`, so a hardware keyboard's Enter is its IME action rather than a line break, and the action -- Search for a search, Go for a url, Done otherwise -- is `snglSubmitActions` (`submit.kt`), which reports @change and then @submit, gtk4's order, before the action's default, since Compose says it in a lambda with a receiver; without it Enter typed a newline into a sign-in screen's address and submitted nothing. Its `type` is the KeyboardType, a password masked; its placeholder is Compose's `placeholder` slot, shown in the empty field alone, not the floating `label` that stayed above the text as a caption; and @focus and @blur are `snglFocusReport` (`focusreport.kt`), which remembers whether the field held the focus, since Compose tells a new `onFocusChanged` the unfocused state it attaches in (`testdata/android_input_one_line.txtar`, `cmd/sngl/testdata/android_input_enter_submits_runs.txt`). @change still fires on each edit as well, which a test's `change` trigger, a SetText, relies on.

  **The gradle-free build signs in Go.** `internal/apksign` re-lays the APK
  with each stored entry aligned and writes an APK Signature Scheme v2
  block, so signing needs no JDK (`keytool`, `apksigner`, `jarsigner`) and
  no `zipalign`. The debug key is a PEM file, `debug-key.pem` in the
  toolchain cache, made once and kept: a device replaces an app only with
  one signed by the same key. `adbInstall` uninstalls and retries an app a
  different key installed only when that key is a debug one (`CN=Android Debug`, Gradle's keystore or an earlier sngl key, read from the installed
  APK by `apksign.SignerCerts`): uninstalling loses the app's data, and an
  app signed otherwise may be the user's own release. v2 alone
  installs from API 24; below that it adds a v1 (JAR) signature first, with
  SHA-256 digests and a PKCS#7 block apksigner's shape, as apksigner does.
  The floor is Compose's API 21, and d8's `--min-api` and the pre-dex cache
  (`lib-dex/<d8>/api<N>/<jar>-<sha256>.dex`, keyed by the jar's content and
  the d8 that dexed it) follow `minSdk`. Every file the toolchain cache
  holds is written under a name of its own and renamed into place, so a
  killed build, or two building at once, never leaves a partial download,
  jar, dex or APK a later build takes for whole; Google's SDK archives are
  checked against the SHA-1 its manifest gives, and a linux host other than
  x86-64, which Google publishes no tools for, is refused with that reason. `internal/apksign`'s tests hold the
  output to `apksigner verify` at API 21 and 24, a recorded run that
  reruns apksigner only when the signed bytes move.

  **`gradle` unset chooses** (`Config.UseGradle`). A generated project is
  a Gradle one, to open in Android Studio. `sngl build` and `sngl run` (the
  `executable` option) build gradle-free. A test, which runs on Robolectric,
  still uses Gradle. The gradle-free layout keeps everything at its root: the
  `.kt` files it compiles, `res/`, and `assets/` (pictures and the i18n
  manifest), which it hands to `aapt2 link -A`.

  **The gradle-free build runs no JVM.** Its kotlinc and d8 are GraalVM
  native images from `github.com/sngl-lang/android-tools`, one release
  (`androidtc.NativeRelease`) carrying both for each host, downloaded on
  first use into `android-toolchain/native/` and checked against the
  release's `SHA256SUMS`, which `androidtc.nativeSums` holds. The kotlinc
  asset carries the compose and serialization plugins and the stdlib, and
  runs with the flags `nativeKotlincFlags` names; the d8 is the r8 the
  combo's AGP ships (`Combo.R8`), so its dex matches Gradle's. native-image
  builds amd64 for x86-64-v3, which a CPU without AVX2, BMI2 or FMA refuses
  at startup -- CI's runner did -- so each amd64 tool is also published for
  x86-64-v1 (`-amd64-v1`), and a CPU without v3 takes that one
  (`androidtc.NativeArch`); one with it keeps the faster default. A combo or
  host with no build, or `SNGL_ANDROID_TOOLS=jvm`, uses the JVM tools, and
  only then is a JDK looked for. So does one build that reaches a library
  declared `jvm=true` (`toolchain.jvmTools`; the `android.library` note in
  `design/nodes.md`). So, last, does one whose native kotlinc stopped on a
  compiler class its image lacks: the image's reflection config holds only
  the classes a traced compile reached, so a `ClassNotFoundException` or
  `NoClassDefFoundError` naming a compiler class, raised from the image's
  `ClassForNameSupport`, is a gap in the image and not the program's fault.
  The build says so once, asking for it to be reported to android-tools, and
  builds again with the JVM kotlinc and d8, as `jvm=true` would; an error
  in the program's Kotlin fails as before, and a JVM toolchain that cannot be
  set up fails naming both (`buildFallingBack`, `missingImageClass`,
  `TestNativeKotlincGapFallsBackToJVM`, `TestKotlincErrorDoesNotFallBack`).

  **The target's `jvm` option decides which tools where it is set**, as
  `gradle` decides whether Gradle runs (`Config.jvmTools`, the one place the
  choice is made). It is on `android.app` and on the platform's options, so
  `--opt jvm=true` says it too. Unset, the build chooses as above: native
  unless the environment or a reached library asks. `true` is the JVM tools
  for this build, as if a library had asked. `false` is the native tools
  though a library asks, which is the app's author overriding the
  component's, and though `SNGL_ANDROID_TOOLS=jvm` is set: a set `gradle` is
  not weighed against what `UseGradle` would have chosen, and the
  environment is one of the things the unset option chooses by, so whoever
  wants the JVM tools over a `jvm=false` written in the source says
  `--opt jvm=true`. What `false` cannot do is make a native build exist: a
  combo or host with none still takes the JVM tools (`fetchNative`). `Build`
  reads the option from the options it is handed, as it reads `gradle` and
  `minSdk`, so `sngl-tools.json` stays the libraries' alone; a build handed
  only the output (`directApk` in `internal/toolchain`) therefore chooses as an unset
  option does. The one line a build says names who asked -- "the target's
  jvm option" or the library -- and is not said where the environment
  already had. A Gradle build ignores the option as it ignores the
  library's. The two outcomes are different APKs to the cache, `apkDigest`
  hashing the tools' paths (`TestTargetChoosesTheTools`,
  `android_library_jvm.txt`, `build_android_library_jvm.txt`).

  The libraries a gradle-free build builds against are
  `androidtc.Combo.Libs`: the closure Gradle resolves for the scaffold's
  dependencies, which `go run ./internal/androidtc/resolvelibs` writes into
  `libs_gen.go` with each file's SHA-256, and nothing else -- a hand-kept
  list missed `lifecycle-livedata-core`, and a set seeded from `~/.gradle`
  varied by machine; both built and then failed at launch. A build whose
  inputs are unchanged -- the generated tree, the tools and flags, each
  library's SHA-256, minSdk, the debug key (`apkDigest`) -- reuses the APK it
  made, from `android-toolchain/apk/`, which keeps the 16 most recent. The
  tools' own output is shown with `-v` or in the error when one fails
  (`runTool`); a library d8 cannot dex stops the build, where it used to be
  left out of the APK. Gradle cannot use them: AGP runs D8 inside
  its daemon and every Kotlin Gradle plugin strategy compiles on a JVM.

  **What those libraries' manifests declare is a table the build reads.**
  AGP merges the manifest of every AAR into the app's; a gradle-free build
  has no merger, and without the entries androidx.startup's provider is not
  in the app, so no library's initializer runs (emoji2, the process
  lifecycle, the profile installer). `resolvelibs`, after it writes
  `libs_gen.go`, fetches each AAR of every combo's `Libs` and `GRPCLibs` once
  per coordinate (`mavenresolve.Fetch`, held to the table's SHA-256), reads
  its manifest (`mavenpkg.Read`, the reader a `maven:` import uses) and
  writes `internal/androidtc/manifest_gen.go`: `androidtc.LibManifests`, the
  `ir.ManifestElement`s of each library that declares any, by coordinate, in
  coordinate order, each element and child `From` its library. A note the
  reader makes is printed for whoever runs it. `manifestElements` adds, for a
  gradle-free build, the entries of the libraries the build is built with
  (`builtWith`, the `from` rule a program's declarations follow) before it
  merges and sorts, so `stable` gets `emoji2:1.3.0`'s and `next`
  `emoji2:1.4.0`'s, each once, and a program that raises a library gets its
  version's or none (`cmd/sngl/testdata/android_universal_manifest.txt`,
  `TestManifestHoldsTheToolchains`). A Gradle build adds none, and a batch
  snapshot's manifest, which is written from no reached fact, is unchanged.
  **It is a Go table and not a component the library renders**: written as
  `const component universal` rendered by `android.app`, its 27 nodes were
  walked by the checker, the optimizer and the lowering like any rendered
  node and cost every android build 3,400 allocations and 245 KB (8% and 5%
  of `hello`, over `TestAllocBudget`'s margin); the table costs the merge of
  five entries and the text they are. A component also had nowhere to be
  rendered from, an artifact's own body being read by no build.
  `TestUniversalNamesComboLibs` (`internal/androidtc`) holds the table to
  `libs_gen.go` -- every entry is a library of some combo, and every combo
  has the startup provider from its own startup-runtime -- so a combo moved
  without running `resolvelibs` fails there, and
  `TestToolchainManifestsAreManifests` holds it to `checkManifestShape` and
  the tag table, as a hand-written declaration is held.

  **`linkResources` links once, and a failure is reported as it is.** A
  failure aapt2 prints of the manifest -- a line beginning with the
  manifest's own path as it was given,
  `<manifest>:4: error: resource bool/missing (aka …) not found.`, or its
  closing `error: failed processing manifest.` -- is the manifest's, and is
  returned as `android build: aapt2 rejected <manifest>: <output>`
  (`TestLinkManifestErrorDeletesNothing`); a resource error that merely names
  a library's `AndroidManifest.xml` is not (`TestLinkLibraryManifestPathIsReported`),
  and any other failure is aapt2's error as it said it. Nothing is removed.
  A failed link was once retried without the program's `res/values-*`, to
  step around a broken cross-reference from a library's styles; but the
  program's `res/` holds only what the generator wrote (a library's
  resources are compiled from their own directories and linked as
  overlays), so there is no library style in it to step around, and every
  default app now links a generated `res/values-night/themes.xml`, which the
  retry would drop without a word (`TestLinkFailureDeletesNothing`).
  `apkCacheVersion` is 3: 2 because an APK cached before the manifest held a
  library's entries has none of them, and the digest of its inputs, which
  did not include them, would have reused it; 3 because one built through
  the retry may have lost its night resources. `cmd/sngl/testdata/build_android_maven_work.txt` builds
  against androidx.work, whose entries aapt2 links against the library's own
  `@bool/enable_system_job_service_default`.

  **An android app asks for what it reaches.** `#[android.permission("…")]`
  (`lib/platform/android/http.sngl`) is written on the native an override
  calls -- `SnglRemoteImage` for `ui.remote` -- and lands on
  `ir.DeclInfo.Permissions`; the manifest asks for each one on a function
  the program calls or a component it renders (`permissions`), so a program
  that reaches no network asks for no `INTERNET`
  (`cmd/sngl/testdata/android_internet_permission.txt`). A call the language
  answers by intrinsic id has no android declaration to mark, so android
  **restates the id** -- `#[permission(…)] #[marks.intrinsic("http.send")] func send(…)` -- which `ir.Builtins.RegisterIntrinsic` allows a target
  package alone, where the parameters agree by name: the declaring package's
  signature stays, and the restatement adds its permissions to the
  `IntrinsicDef` a call's id finds.

  **An android app ships the Kotlin it reaches.** `#[kt.source("…")]`
  (`lib/language/kotlin`) names the file a declaration is implemented by,
  read when it is checked (`readBesideFile`, c.link's read: a missing file,
  or one outside the package, is an error at the mark) and carried on
  `ir.DeclInfo.KtSources`. A build writes each file a function it calls, a
  component it renders or a struct it holds names (`reachedKtSources`): in
  a Gradle source set by the file's `package` line, flat for the
  gradle-free build, or beside MainScreen.kt in a sources-only one, which
  declines a package outside the program's; two on one name decline naming
  both (`testdata/android_kt_source.txtar`,
  `cmd/sngl/testdata/kt_source_declines.txt`). The `kotlin:` scheme writes
  the mark on everything it declares (*Import schemes*).
  `sngl:platform/android`'s `Context` is `android.content.Context`, and
  `appContext()` the application's, which `SnglProcess` declares where the
  program calls it (`testdata/android_app_context.txtar`).

  **Kotlin implements the program's Go.** Each `go:` import gomobile can
  bind (`ir.NativeImport.BindRefusal`, gobind's rule restated: an export of
  types it carries returns one value and an optional error) is bound beside
  golib, under the Java package `go` (`goBindPrefix`), so Kotlin calls
  `go.auth.Auth.install(store)` and implements `go.auth.Store`
  (`testdata/android_go_bind.txtar`). The build joins golib to the program's
  module with a workspace (`go work init`) and requires golang.org/x/mobile,
  without which gomobile refuses to bind; the gradle-free build compiles
  against golib.aar's classes, dexes them with the app's and ships its
  `libgojni.so`.

  **The screen imports every name explicitly, and never a star**
  (`kotlin.KtIRContext.Name`, the counterpart of Go's `AliasFor`). In Kotlin
  an explicit import outranks a declaration of the file's own package, which
  outranks a star import. So under `material3.*` a program component that
  became `fun Text` captured the emitter's own `Text(…)` calls. The obvious fix,
  an explicit import, would instead capture the program's calls. `Name` takes
  the fully-qualified name (`codegen/platform/android/ktnames.go`), imports it,
  and answers the spelling: the simple name, or `Text_2` imported `as` that
  where another import or a declaration the file makes (`Reserve`,
  `reserveDeclared`) already holds it (`testdata/android_import_alias.txtar`).
  `RequireImport` still spells a name bare and panics where the name is
  taken, as a forced Go alias does. `getValue`/`setValue` are imported as they
  are, a `by` delegate finding them by name, and so is `Toast`, which the
  language's Alert intrinsic writes with no import set to ask -- the one
  Compose-side name `reservedNames` still holds for that reason.

  **A string is quoted as Kotlin quotes one** (`kotlin.Quote`), never with
  Go's `%q`: that writes `\f` and `\x0c`, which Kotlin refuses, and leaves
  `$`, which begins a Kotlin template, so `"$cost"` named a variable
  (`cmd/sngl/testdata/string_escapes_runs.txt`).

  **Nothing the screen writes is Kotlin as text.** The emitter's own
  spellings go through `Name` -- `NameAs` where the file prefers another
  spelling, Compose's `Color` being `ComposeColor` beside the `Color` data
  class SNGL's `color` becomes -- and a fixed text block (the DrawScope
  shims, the NavType) has each name replaced with the file's spelling. A
  `#[kt.native(name, path)]` declaration is spelled by `KtIRContext.NativeName`,
  through `Name` where the path names the declaration or the name is reached
  through it (`Alignment.CenterVertically` beside `androidx.compose.ui.Alignment`).
  The composables' raw `chain` and `args` props are gone for the same reason:
  `then list[Modifier]` takes Modifier values built from the calls
  `android.sngl` declares (`modifier.verticalScroll(rememberScrollState())`),
  and a value SNGL had no way to write is a typed prop and a host const
  (`verticalAlignment=alignCenterVertically`, `color=primaryColor`,
  `shape=mediumShape`). `reserveDeclared` runs before any import, so a
  program's `component modifier` keeps its name and Compose's is
  `Modifier_2` (`testdata/android_compose_names_aliased.txtar`). A host const
  a program reads through its package (`android.modifier`) is the identifier
  it is unqualified (`inferSelect`), on every language.
- **gtk4** — GTK 4 desktop code, in Go and in C, placed as win32 is (`#[gen.wants(placement)]`, `design/nodes.md`): every node is a GTK widget and every operation on one a protocol function in `lib/platform/gtk4`, so `golang.WriteProgram` and `clang.WriteProgram` write the program whole, and `codegen/platform/gtk4` writes only the entry around it, per language, and the files beside it. The runtime is C, `lib/platform/gtk4/rt`, linked by the platform's `c.link`, which C compiles beside the program and Go calls through the wrappers `sngl tool cgogen` writes (`lib/platform/gtk4/cgo`), so a Go program has no `import "C"` of its own. A Go program whose output block names a `package` is a library: its files declare that package and its entry is `Run() int`, main's body returning the status main exits with, which a host calls from its own main once it has done what must precede the UI (a credential store, an opener); a test, a snapshot and an executable build are package main regardless. The placed generator first wrote `package main` and `func main()` whatever was named, which left a host that shares its binary with other commands nothing to call (`cmd/sngl/testdata/gtk4_library_entry_runs.txt`). What stays C is what SNGL cannot write, one file, `sngl_gtk.c`, each part saying why: of a widget's look, a CSS provider loaded on either side of a `GTK_CHECK_VERSION`, and a widget kept by a weak pointer; the deprecated `gtk_calendar_select_day`; the tables of files a program carries, arrays of C structs; the watch on SIGINT and SIGTERM, behind `G_OS_UNIX` and `glib-unix.h` (`sngl_signal_watch`); the drawing of a snapshot, whose renderer calls differ by `GTK_CHECK_VERSION` (`sngl_draw`, `sngl_draw_file`); the timer (`sngl_every`), whose go.native `schedules` flag AsyncOffload reads off the native the tick is handed to, which a SNGL body cannot carry; and the posted work and loop wait the C language runtime calls (`sngl_post`, `sngl_loop_wait`). Two widgets written in C before the port stay C until they are ported: a window's search field (`search.c`) and a slider (`slider.c`), which gtk4.sngl's bar, keys and moves call into. What C interop can write has moved to `gtk4.sngl`: a handler is connected by `g_signal_connect_data` itself, handed a callback taking the instance -- and a notification's GParamSpec -- before its context, which it drops (declgen's `connectPlaced`); a box's and a slot's children are gtk4.sngl's box calls, a widget that may be NULL, the application among them, held as one and asked `_isWidget` (`_boxPut`, `_boxInsert`, `_boxTake`, `_slotAnchor`, a box's windows a GListStore held on it, `_appAttach`), which a widget class's append reaches through `boxAppend`; a property with no setter is set by `g_object_set`, declared once for each C type GObject reads a value off its arguments as (`propSetShape`, `cmd/sngl/testdata/gtk4_prop_by_name_runs.txt`); and a window's `@key` handler is held on its toplevel's box and the key it is hearing in a package var (`_hear`, `gtk4.pressKey`, `testdata/gtk4_keys_runs.txtar`). A canvas is a GtkDrawingArea whose size, scaling and paint handler are a `c.held` `_CanvasState` its `#[c.static]` draw function reads (`_canvasDraw`), a press of a widget a GtkGestureClick running the handler held on it (`_rtOnClick`), a text and a flow labels, an entry's quiet write `setEntryText`, and a file beside the program is read through `g_file_get_contents`, its `GError **` a `ref[option[_Error]]` (`testdata/gtk4_widgets_runs.txtar`, `testdata/gtk4_image_runs.txtar`); and a scroll is a GtkScrolledWindow with what it says a `c.held` value on it, its probe a custom layout whose mode, measure and allocate are SNGL functions handed to `gtk_custom_layout_new` as `#[c.static]` callbacks, and its adjustments' changes a `#[c.static]` handler `g_signal_connect_object` hands the scroll (`_rtScrollNew`, `testdata/gtk4_scroll_runs.txtar`, `testdata/gtk4_scroll_reach_across_runs.txtar`); tabs are a GtkNotebook in a box, each page's title and handler held on it (`_rtTabsNew`); a window's menu entries and way back are hidden widgets among its content, what each says held on it, from which the window builds its header bar's GMenu and back button, the box calls telling the window of each that comes or goes (`_menuApply`, `testdata/gtk4_menu_runs.txtar`); a span of a flow's rich text is no GObject subclass but a `GListStore` of the spans in it, what it says a `c.held` value on it (`_SpanState`, `testdata/gtk4_markup_span_runs.txtar`); a window's toplevel is a box with what it says a `c.held` `_ToplevelState` on it and its GtkWindow kept on it, made once the application runs, whose close-request a `#[c.static]` handler answers (`_toplevelCreate`, `_closeRequest`); and the application -- a GtkApplication, GLib's default while it lives, and three package vars, the toplevels attached, whether it has started, and whether an `@run` handler holds the windows hidden -- is the platform's `#[gen.entry]` functions, which Go's and C's mains, test agents and snapshot builds call: `_main` with the program's build, `_init`, `_hold`, `_present` and `_run` around an `@run` handler, `_step` and `_reset` for a test, and `_captureWindow`, `_captureDone` and `_captureFile` around the C drawing, each promoted only into a build whose entry calls it (`Generator.CalledEntries`, `testdata/gtk4_entry_functions.txtar`), since every program once carried the capture and reset code of a test (`design/stdlib.md`, `testdata/gtk4_window_runs.txtar`, `testdata/gtk4_signal_runs.txtar`). A protocol function that calls a SNGL helper is spliced by `passPlacement`, after `passLibFuncs`, so LibFuncs walks each placed component's protocol functions as roots and the post-lowering shake drops what no splice called, finding the components through every node and expression of the package and the bodies of the library components those name, and the platform's contents protocol with the container it makes, and its connect, attach and detach, which placement splices for an instance holding several nodes, for every handler and for every root window though no node names any -- gtk4's `_rtContents` went undefined in C (`placedProtocols`), since a platform's override names nodes a later pass splices; a promoted helper stands for every declaration of its name, the frozen original a later splice names and a test build's copy of its package (`libFuncKey`).

  The widgets are `lib/platform/gtk4/widgets.sngl`, one component per class of the bundled GIR named as C names it (`GtkButton`), which `internal/cmd/gtk4gen` writes through `gtk4.WidgetSource` (`declgen.go`) and `go generate ./lib` runs before cgogen: each class's `#[gen.protocol(create)]` its primary constructor, each prop's `set` GIR's setter or `g_object_set` by name, a prop GIR types as an enumeration the SNGL enum of its members declared under its C name (`GtkOrientation`), which the set matches to GTK's value and `foldSplice` folds where the prop is written, a box's append gtk4.sngl's `boxAppend`, which aligns the child, an action a method casting its receiver (`bar.pulse()`), and each signal an event the runtime connects and a test fires (`#[gen.fires]`). A class made with another object (GtkApplicationWindow) is gtk4.sngl's to make (`_windowFor`) and is declared nowhere else. `codegen/platform/gtk4/gir/minimal/Gtk-4.0.gir` is that subset, embedded. A program may still import `gir:Gtk-4.0`: the gir: scheme's package (`lib/x/scheme/gir`, whose handler calls the build intrinsic `gir.widgets`, `girwidgets.go`) is the same declarations for the GIR the platform's `gir` option selects (`builtin`, a path, or the system's, probed), written against the platform's `Look` and `setLook`, and with no wrapper, so a Go program calls their C itself: a class the platform's wrappers cover through its wrapper, and one they do not directly, the program including the platform's headers and none of its C, which the wrapper package compiles (`golang.CLinks`, `cmd/sngl/testdata/gir_scheme.txt`'s GtkLevelBar). It is two producer outputs in the generated-file store (`girstore.go`): `gtk4.registry`, the parsed registry as SNGL data, recorded against the GIR file and the probe locations before it that were absent, and `gtk4.widgets`, the package derived from it. **The runtime is held to GTK 4.8**, Debian bookworm's, which CI builds on: a call a later GTK added sits behind `GTK_CHECK_VERSION` with the 4.8 call beside it, since a host's newer headers compile it and CI's link fails.

  A `style` is `lib/platform/gtk4/style.sngl`'s to translate: `lookOf` builds the `Look` every widget takes, and gtk4.sngl's `_setLook` applies it, what it set and found kept on the widget as a `c.held` `_LookState` -- a width and a height a size request, a box's `alignItems` where it puts its children, the rest CSS. A widget's CSS is rules naming its node and a class of its own, `sngl-look-N`, counted out on the default display, in a provider of its own added to the display (`_lookSetCss`): GTK 4.10 deprecated a provider on one widget's style context and left nothing per widget in its place. A rule names the widget's own node, so it reaches neither a node the widget draws inside itself nor a widget inside it, which no rule names as a descendant; a popover's names its contents and arrow, children of its node. A changed look loads over its provider; a look taken away, or the widget's going, takes the provider off the display, released through `_cssGone`, so the display holds a provider for each widget with a look and no more (`testdata/gtk4_look_css_runs.txtar`). One provider per widget rather than one shared sheet rebuilt on change, which would reparse every look's rules at each, where a widget's provider parses its own; either way a provider changed on the display has GTK restyle its widgets. A label is exactly its look's size by a custom layout that asks GtkLabel's own measure at that width and wraps its words (`_lookSizeLabel`, whose layout calls GtkLabel's class `measure` and `size_allocate` read through `field`), and starts a line at the left as html does, a style's `textAlign` moving it (`cmd/sngl/testdata/style_gtk4_aligned_runs.txt`). The look's provider is at application priority, so it outranks the theme's in every state, and a button given a `background` shades it under `:hover` and `:active`, which a test draws by putting it in either state with `gtk4.hover` and `gtk4.press` (`hover.sngl` in `cmd/sngl/testdata/gtk4_test_runs.txt`). A card is a GtkFrame, whose theme border a look's border replaces (`testdata/gtk4_card_border.txtar`). A toolbar is a GtkBox of the theme's `toolbar` class, whose own spacing its look takes back so its gap is the Style's (`testdata/gtk4_toolbar.txtar`). A box whose look justifies or sizes it, or whose children grow by unequal weights, is laid out by a custom layout of gtk4.sngl's (`_flexMeasure`, `_flexAllocate`), which `_boxUpdate` gives it (`testdata/gtk4_look_runs.txtar`): each child its minimum, then up to its natural size, then the spare room by weight, and what no child takes placed as `justifyContent` says (`cmd/sngl/testdata/style_gtk4_justified_runs.txt`). A sized box is naturally its look's size, and no smaller than what it holds can shrink to, as a grid is: a size request alone let a sidebar's notebook and an image's picture take their content's natural width (`testdata/gtk4_look_sized_box_runs.txtar`). The box a component's instance holds its widgets in is the contents protocol's (`_rtContents`), which grows by the most any child growing in it asks, as CSS's `display: contents` makes its children that box's items (`testdata/gtk4_instance_root_box.txtar`); what a look sets beside a box's layout is pinned by `testdata/gtk4_look_apply_runs.txtar`. A scroll lays its content out at its natural length along each axis its `direction` moves, and at the viewport's size along one it does not (`GTK_POLICY_EXTERNAL`).

  A window's `@key` is heard before the focused widget, by a key controller on the GtkWindow in the capture phase, and named as a browser names the key (`_keyName`); its handler takes nothing and reads the key the package holds in a var while it runs (`_heard`), since C hands a callback no function to call. A snapshot draws the first window shown, its bar and all, with GSK's cairo renderer (`_captureWindow`, rt's `sngl_draw`): a test's in the agent, and `sngl snapshot`'s through a program built for it (`cmd/sngl/testdata/gtk4_snapshot.txt`). A remote image is fetched by C's libcurl client, which the platform's link ships (`design/images.md`), since GIO's http is GVfs's, which a bare session lacks. `async.start` and `async.do` queue their work on the loop through `sngl_post`, a GLib idle. The test agent's main fails the test running on any critical GLib logs: a widget misused is one GTK survives, so a test reading the program's state alone passes over it.
- **win32** — classic Windows controls over a C runtime of its own (`lib/platform/win32/rt`: the window procedure, a box's layout and the message loop), linked in by the platform's `c.link`; `sngl:platform/win32/api` is the Win32 API, generated by `internal/cmd/win32gen` from win32json with MinGW's header spellings, and the runtime lays out every box itself (both in `design/win32.md`). The platform asks for placement (`design/nodes.md`), so every node op is a call of `win32.sngl`'s protocol functions and `codegen/platform/win32` writes only `main` and the manifest, whose `target windows/<arch>` line (the `arch` option, `amd64` or `386`) has the C build pick MinGW's compiler for it (`clang.ForTarget`); `sngl build` writes `app.exe`, and `sngl run` runs it under Wine off Windows (`clang.Launch`). C is its only language so far (`testdata/win32_c_counter.txtar`, `testdata/win32_c_386.txtar`, `cmd/sngl/testdata/c_win32_build.txt`). Its tests run in the C test agent under Wine, over TCP (`design/testing.md`), each trigger the platform's `#[gen.fires]` for the event (`design/nodes.md`). The runtime runs posted work (`sngl_post`) from a message to the window every control is parked in, which is how win32 grants `asyncPost`. It activates Common Controls 6 from a manifest it writes to a temporary file at start-up, since an activation context is made from a file or a resource only and a resource is a step in every language's build. It is per-monitor DPI aware where Windows has the calls for it, found at run time, and system aware where not: each length a look gives is a SNGL px, a 96th of an inch, scaled to the window's DPI where layout uses it, and a toplevel gives every control in it the fonts for its DPI as it lays out and on `WM_DPICHANGED`. `sngl snapshot` builds the program with an entry of its own (the `snapshot` option), which shows it, sizes the window it shows to the size asked for and writes the pixels `PrintWindow` draws, as the test agent's capture does (`sngl_win32_snapshot`); Go encodes the PNG (`codegen/platform/win32/snapshot.go`, recorded in `testdata/snapshot_runs`). It runs in the test agent's Wine prefix. A canvas is a window of the runtime's that GDI+ paints, double-buffered, placed through its protocol as any node is (`design/nodes.md`): `win32.sngl`'s shape overrides call a drawing context whose calls are cairo's (`Gfx`: a path built, then filled or stroked in the color, line and font last set, which save and restore keep), so they read as gtk4's; the context is SNGL over GDI+'s flat API (`gdiplus.sngl`, `design/win32.md`). An arc is written as cubic segments of a quarter turn or less, as cairo's is: Wine's `GdipAddPathArc` ends one with a segment of no length, after which its stroke drops the rest of the figure (`TestSnapshotCanvas`). Text names CSS's generic families as GDI+'s, and falls back to its sans-serif where the system knows no family of the name. A flow of rich text (`sngl:ui/markup`) is a runtime window that wraps and draws its spans' words in GDI's fonts, the cascade resolved as it walks them, a link drawn as one and opened as it is clicked (`design/markup.md`), each character drawn at the advance its piece was measured with, since Wine draws its fonts tighter than `GetTextExtentPoint32` says and every piece placed by its width ended in a gap; what a flow asks for across is no more than 240 px, since that is the least a window holding it is sized to, and a box down the page gives it its whole width anyway. A `markup.image` is its description in brackets, as on gtk4.
- **none** — no codegen and no Go package: `lib/platform/none` and `lib/language/none` are the whole target, registered by `codegen/declared.go` from the layout as a `DeclaredPlatform` and a `DeclaredLang`. The interpreter is the none language's and the none platform's: `sngl test` runs a program through `internal/interp/testrunner` on `none` alone (`testRunnerFor` in `cmd/sngl/test.go`, `codegen.GeneratesNothing`), and a platform with a generator built in the `none` language has no tests to run (`test_interpreter_none_only.txt`). `sngl run --interpret` drives an interpreted pair through `interprun` (`build.IsInterpreted`), which is also how fyne's worker host runs an interpreted program -- and the interpreter's claim on `sngl:ui/nav` is declared beside the registration.

## What a Go package exports

Nothing generated is API but what `#[go.export("Name")]` names. bubbletea and
fyne wrote a getter and a setter for every var the Model held -- 574 getters in
pokedex, bubbletea a `SetXCmd` and message beside each -- and those assigned
the field and stopped: no updater, no settle, no memo moved. An export is SNGL
instead: `internal/build/exports.go` adds the getter and setter as functions
ahead of the optimizer, so the lowerings that treat a handler's write treat the
setter's, and gives a marked func the name for its own rather than a wrapper.
`Package.Exports` holds them as roots of the shake.

- **bubbletea** pushes a written var back into its widget after a handler's
  body, not inside the functions it calls, so an exported func does it itself
  (`syncAfterExport`).
- **fyne** builds the tree first when an export that writes is called ahead of
  `BuildUI`, since the updaters in its body write widgets.
- A name the package declares already declines the build; the checker, which has
  no target, refuses only what no Go package could hold.

A type is unexported in a `go.library` build alone. Nothing imports a
`package main`, and a type in lower case meets the variables: `look Look` is how
a third of the goldens' packages read, each wanting a suffix. In a library
`SettleTypeNames` gives those a `Type` suffix and keeps the names on the build
(`Package.GoTypes`), a library's declaration being shared by every build. Every
generator spells a type through `golang.TypeName`; the fields keep their
capitals, since a host's `encoding/json` reads them. An unmarked struct is still
usable through a getter (`testdata/go_export_types.txtar`).

A function nothing names begins in lower case, which puts it where Go looks up
everything else: a func `layout` is shadowed by the package fyne's emitter
imports, `init` and `len` are Go's own, and a local `total` hides the func a
line beside it calls. Capitalized names met only types. `freeNames`
(`codegen/lang/golang/freenames.go`) suffixes a name any of those hold, and
names a method lifted off its type (`rowShown`) from the same set. What the
generators themselves write is a list, `emitterNames`, and
`TestEmitterNamesHoldsWhatTheGeneratorsWrite` reads their string literals to
keep it whole. `testdata/go_free_func_names.txtar` has one of each. An http
server and a library keep the exported spelling, having no `FreeFuncs`.

`testdata/go_export.txtar` is the shape, `testdata/error_go_export.sngl` where
the mark may stand, and `cmd/sngl/testdata/go_export_host_runs.txt` a host
using both before and after the UI is up.

## How a generated file is settled

A lowering pass, and an inlined const func, writes a statement where the source
had an expression, and a generator writes each statement without seeing its
neighbors. What that leaves a reader is settled once the file is whole, on the
target language's own syntax: `golang.formatFile` over Go's AST
(`gofile.go`, `gotemps.go`), `kotlin.Format` over Kotlin's brackets and tokens.
A Go temp that carries a ternary's value goes where the value does, and a
chain of "this if set, or else that" is `cmp.Or`
(`testdata/go_chosen_values.txtar`). `cmp.Or` evaluates every argument, so
only names, fields and literals become one, and a read of something the
function changes is moved only past statements that evaluate nothing.

Neither file has types. A rewrite that needs one takes it from the function's
own declarations and otherwise leaves the statement as it is.

What runs between the second optimize and the generator is `optimize.Finish`,
and every way of generating a program runs it: a build, a test's launch, a
snapshot, the playground and the docs. A test launch once kept a list of its
own, short by the pass that drops an empty synthesized func, and its Go called
one that was never written.

## Key Internal Packages

- **`ir/`** — typed IR produced by the checker. `ir.Package`, `ir.Component`, `ir.NodeInst`, `ir.Expr`, `ir.Stmt`. Phases after the checker work from IR rather than re-reading the source, but IR is not AST-free: an operator is still an `ast.BinaryOp`/`ast.AssignOp`, and `ir.NodeInst` and `ir.VarDecl` keep the `ast.Stmt` they came from for positions and diagnostics. That is why `internal/lower`, `internal/optimize` and every platform import `ast`.

  The AST and the IR divide a literal between them: `ast.LiteralExpr.Raw` is
  the source spelling — a backslash and an `n` — and
  `ir.Literal.Value` is what it stands for (a newline). The formatter reprints
  the spelling verbatim, so the checker decodes on the way in
  (`ast.LiteralExpr.StringValue`) and `ir.Convert` re-spells on the way out
  (`ast.EscapeString`). Decoding in the lexer instead is what let `sngl fmt`
  rewrite `"a\nb"` with a raw newline in it.

  **A walk that needs what a dynamic scope holds asks the scoped walk.**
  `ir.WalkScoped`, `ir.RewriteScoped` and `ir.RewriteExprScoped` are `Walk`
  and `Rewrite` with the binders turned on: the callback gets an `ir.DynScope`,
  a typed struct passed by value whose fields are the finite set of things a
  program passes down the tree rather than through parameters. Today that is
  the context environment, a persistent chain, so a binder pushes in O(1) and a
  scope captured at a call site stays valid while the walk goes on. The
  binders are written once, in the one traversal scaffold: a provider binds
  its context over its children to the value its visit left; a component
  instance's children and slot bodies stand under the caller's scope
  overridden by what the callee wraps that slot in, from the table
  `ir.RootDynScope` builds before a pass changes a body, each value copied and
  rewritten under the caller's scope before it is bound; and a test's
  `t.setContext` binds for what the test runs after it, until the walk leaves
  the provider's, slot's, handler's or declaration's region it was written in.
  SkipDir prunes the bindings a node would have made with its descent. A plain
  `Walk` or `Rewrite` pays for none of it, and the lockstep tests hold of the
  scoped pair as of the plain one (`ir/dynscope_test.go`). The context passes
  each kept a private copy of this -- an `active` map copied at every
  provider and slot, a subtree re-walked under it with SkipDir, a shadow set
  threaded beside it -- and the copies disagreed: the reachability scan's
  provider rule pruned everything beneath a provider, so a read of another
  context there was no read, and survived to codegen
  (`testdata/context_read_under_other_provider.txtar`). A key projected onto a
  set of contexts (`DynScope.Key`) is how `passConstContext` tells two tuples
  apart without copying any IR to do it. The struct grows by field as more of
  what passes thread by hand moves into it -- build options, async color, the
  version of a declaration a scope reads.
- **A build is a view of the checked package** (`ir.Build`, `ir/build.go`;
  `ir.BuildOf` makes one for a target). The checked package and the library
  are shared by every build and never written. What tells a build what it
  shares is the sweep's own mark (`ir.FreezeShared`): `Frozen` on a statement,
  an expression and each struct one holds by pointer; `DeclInfo.Shared` on a
  declaration; `Swept` on a package. A declaration's and a package's own
  `Frozen` stay the library load's, which says whether a check may still
  write them: a target's package is left open for the checks after the one
  that loaded it, and a sweep that froze win32's had the next program's check
  skip it and its Go build call C nothing declared (the pipeline's seed run
  found it; no one golden builds both). An open library package is swept
  again by each sweep, for what a check added since, and once more after the
  check that froze it.

  The marks are writes, so they are made where nothing else reads what is
  marked: a cache more than one check reads (`libCache.shared`) sweeps what a
  library load froze as the load lets go of it (`libCache.freezeLoaded`) and
  a directory package before it is kept, and a build sweeps its program,
  which is its check's alone, and a library its check had to itself. A sweep
  writes nothing into a declaration already marked. The first build to reach
  the library used to sweep it, under the checks reading it, and every later
  build stored each library declaration's mark again
  (`TestConcurrentChecksAndBuildsShareTheLibrary`,
  `TestSweepDoesNotWriteAMarkedDeclaration`). A test that optimizes a checked
  package rather than a build of it writes what it imports, so it takes a
  library of its own (`PrivateLibrary`).

  Not swept by a load: the packages `checker.CheckLibPackage` keeps for the
  process, which are a load of their own beside the one a program checks
  against, frozen (`ir.Freeze`) and unmarked. A build reads its capabilities
  off them (`codegen.CapsFor`) and nothing writes them: a build changes no object a target's package reaches
  (`TestBuildsDoNotWriteLibPackage`,
  `TestConcurrentBuildsShareLibPackage` under `-race`), since a pass asks
  `Frozen` before it promotes a library function and a splice copies the body
  it reads. They are marked by one thing, a build of the package itself
  (`sngl generate sngl:platform/gtk4`), which sweeps it as its program. So a
  build must not name their declarations: lowering took the platform's
  protocol from there -- the handle every node is held as, attach, contents --
  and a gtk4 build held that load's `Widget`, unmarked and so taken for its
  own, and once a build of the package had marked it, copied what it reaches,
  16% more bytes for a hello. `lower.Lower` finds the protocol again on the
  program's own load (`programProtocol`), as it did the connect alone, where
  an override of the target calls into the platform's package; where none
  does it keeps the other load's
  (`TestBuildNamesItsOwnTargetPackages`). Still theirs: `ir.ListOf` in a pass
  makes a list of the library published last (`ir.Published`), which is that
  load's `list` when it was the last to load.

  `ir.Of(pkg, sym)` is the build's copy of a declaration -- its *shell*, made
  on first use and stable after -- and the build reads the body with it:
  every statement and expression under it copied, each reference naming the
  build's shell and each type the build's (`Build.typeOf`). So a reader
  following a reference out of a body a build owns asks nothing. A shell is
  queued when it is made and its body read when the outermost call into the
  build returns (`Build.leave`), since a body names declarations whose shells
  may still be being made: owning one mid-copy wrote through the checked
  declaration's lists, which is how a build came to write the library's
  `option.or`.

  `Walk` and `Rewrite` carry the rest. `Rewrite` copies a shared node it
  meets where a pass spliced one in -- a default into a call, an override's
  body -- and resolves each visited node's references; handed a checked
  declaration, or a checked package, it visits and does not write, and
  refuses a callback that replaces a node there. What still asks `ir.Of` by
  hand is what did not come out of a body: a name the scope answered
  (`pkg.Symbols`, `ir.BoundCall`), which is always the checked declaration,
  and an analysis keyed by declaration that the checker filled
  (`Build.pointsTo`, a scheme import's `Native` lists).

  What a build does not copy is a library declaration its target does not
  reach, and anything of another target's: `ir.TargetPackages` reads only the
  build's own target out of the checked overlay. Reading all of them had a
  gtk4 build promote win32's protocol functions, and every temp numbered
  after them move.
- **A reference is read under a view** (`ir.Ref`, `ir/ref.go`). The edges that
  close every cycle in the IR -- `Call.Func`, `NodeInst.Component`,
  `Ident.Sym`, `StructLit.Def`, `Closure.Func`, a context's `Ref`,
  `CConvert.Via`, a component's `Family` and `Record` -- hold an `ir.Ref`
  rather than a pointer, so a read says whose declaration it wants:
  `ref.In(pkg)` is the build's copy under a build's package and the pointer
  as stored under a checked one. It looks a copy up and never makes one, since
  a declaration a build has no copy of is shared whole, with the parameters
  its body binds by pointer. A view that is not the build the body belongs to
  answers wrongly -- the interpreter, handed IR from wherever, reads `Raw` for
  that reason. A type's declaration (`Type.Decl`) is one too, and an `ir`
  helper that hands a declaration out takes the view first
  (`ir.PayloadEnum(pkg, t)`), so no caller after the check is handed the
  checked one unasked. An `ir.DynScope` is a view (`ref.In(scope)`), reading
  as the build its root scope was made for holds things, which is where a
  scope that picks a declaration's version will answer. What a body declares
  for itself (a local's `Sym`, a loop's variables) is still a pointer. After
  the check lowering, the optimizer and `internal/build` read nothing as
  stored, and codegen only where the interpreter runs it or no build exists
  yet (`TestRawReferenceReadsOnlyFall`). Three reads went wrong when they
  first asked the build, each a checked declaration met where the build's
  was expected: a platform's protocol function taken off the library as
  loaded (`protocolSplice` resolves it with `ir.Of`), a family read off a
  type in `DataFamilies`, and the tree-shake adopting the checked `Request`
  and `Response` of `sngl:http` into a build's struct list beside its own.
- **`internal/parser/`** — lexer, recursive-descent parser, formatter for `.sngl` syntax
- **`internal/checker/`** — two-pass type checker (pass1: register declarations, pass2: validate expressions). Both passes run over a *package*: `CheckPackage` takes its documents together, so a type annotated in one file may name a type declared in a sibling, and `Check` is that function for a single document. One set of registrars serves every tier, and one checker checks every package: `loadStdlibPackage` runs the same `pass1`, then the same two declaration halves `pass2` runs -- `checkDeclarationBodies` (every func, component and var-handler body) and `finishDeclarations` (nested-func names, membership, `analyzeEffects` and the purity fixpoint, and the rules judged against it) -- with nothing between them. What `pass2` puts between them is what only a program has: tests, the package body, the outputs its roots project, schemes, c links, and family inference (a library names its family). A `sngl:` package and a user package otherwise differ in which package a declaration lands in (`declPkg`) and in a few `inLibSource()` policies (internal imports, overrides resolved by the target machinery, a bodyless func answered per target), not in how a declaration is checked. A library loads part-way through a program's check on the same checker, so `enterDeclSet` puts the program's deferred work aside while the library's is done.

**A value written into a slot is held by one function.** An initializer, an
argument, a prop, a struct field, a return, an assignment, a default, a
context value and a spread field all go through `coerce` (`assign.go`), or
`checkExprAs`, which is `checkExprExpecting` followed by it; the expected type
may be nil. A value goes in when it is assignable, when it is the literal `0`
and a unit is wanted, or when it is a zero-argument function whose result is
assignable to what is wanted, which is then called (`var x int = five`; `var y = five` is the function). A color or date literal is validated wherever it
is written. A `slot` says only what is particular to a position -- the wording
and place of a mismatch, a struct field's kept shape, ref coercion for an
argument. Each position used to restate the rule, and each restatement had
drifted (`testdata/value_slots.sngl` is one line per position).

**A type taken from a value is taken by one function too**: `inferredType`
(`inferred.go`), which every declaration naming no type of its own goes
through -- a var or const (`typeFromInit`, the rule seven sites each restated:
the annotation, or the initializer's type unless it yields nothing), a
context's default, a prop's default, an expression-bodied function's or
lambda's result. It refuses a type that is or holds `null` -- `var x = null`,
`[null]`, `{a=null}`, `component var who = null` -- as an empty list is refused:
`null` says nothing about what it is the absence of, so the declaration would
hold a type only `null` is assignable to, a context no provider could set
(`error_null_inferred.sngl`). The literal keeps its type, which `x == null`,
a ternary and the option coercion read; only a declaration may not take it. A type parameter nothing in scope declares is refused the same way: a call
that bound none of its callee's parameters left one in its result, and
`var xs = empty()` held a `list[T]` naming nothing
(`error_type_param_unbound.sngl`). An enclosing generic's own parameter is in
scope and is a type like any other, and it is told from a callee's by
reference rather than by name: a type parameter's type carries the
`ir.TypeParamSym` that declared it as its `Decl`, and `pushTypeParams` binds
one symbol per declared parameter however often a declaration's parameters
are pushed (`typeParamSym`), so `empty()` inside `func shadow[T any]` is still
refused.

**A parameter's default is evaluated at the call**, as a component prop's
is: `passCallDefaults` writes it into every call that omits it, since no
emitted function declares one. So a default may not name a parameter of its
function (`refuseDefaultReadingParams`), a call through a handle must pass
any argument whose default reads the component's state, props or methods
(`reportHandleCallDefaults`), and a lambda's parameter takes none
(`error_func_default_reads_param.sngl`, `error_default_through_handle.sngl`).

**Every type parameter names a constraint**, `any` when it says nothing, and
type parameters and arguments are written in brackets, as Go writes them:
`func first[T any](xs list[T]) T`, `component page[T any = struct {}, M any = struct {}]`, `map[string, int]`. The grammar requires the constraint
(`TypeParam = ident Type [ assign Type ]`), because the bracket after a
declaration's name is also an override's target, and the constraint is what
tells `component box[T any]` from `component ui.vbox[platform]`. A target is
a name or a qualified one and nothing else (`TargetIndex`), so after
`[ ident` the next token decides: `.` or `]` is a target, a type is a type
parameter's constraint (`NameBracket`). So `func f[T]` and `component box[T]`
are overrides of an undefined target, and that error suggests `T any`
(`resolveTargetIndex`); a list the parser can tell is no target -- several
names, a default -- is a parse error naming `T any`
(`typeParamWithoutConstraint` in `internal/parser/parse.go`). Both are
`testdata/error_type_param_constraint_required_*.sngl`. A **receiver's** list
restates names, as Go's does -- `func list[T].map[U any](this list[T], …)` --
or names a constraint for each, narrowing one the declaration leaves `any`
and restating any other, `any` included (`inheritReceiverConstraints`,
`testdata/receiver_narrows_one_param.sngl`); in `FuncName` it is the `.`
after the bracket that says it is the receiver's (`FuncNameBracket`);
the target index lives inside `FuncName` too, which keeps `lbracket` out of its
FOLLOW set.

**A call site may write type arguments**, in the same brackets:
`empty[int]()`, `xs.map[string](f)`, `tagged[int](v=1)`, `Box[int]{v=1}`. A
bracket after a name is a postfix index
to the parser (`IndexList`, so `ast.IndexExpr.Indices` is a list), and the
checker says which it is (`internal/checker/typeargs.go`): on a name that
reads as a declaration -- a func, a component, a struct named as a type, a
method -- it holds type arguments, and on a value one index. A func that
takes nothing and binds nothing reads as its result (`counts[0]` for
`counts()`), which `namesItself` holds to. A bracket on a bare name on a line
of its own is split onto the node by the builder too, since `marker[string]`
and `xs[0]` are the same tokens, and the checker refuses the second as a value
that is no statement (`error_expression_statement_index.sngl`). `instantiatedCall` checks the call
without the bracket and leaves the written types for whichever path resolves
the callee (`takeCallTypeArgs`), which seeds `inferTypeParams` with them: they
bind a prefix of the callee's own parameters, inference the rest, a default
what neither reaches. A component's go to `bindComponentTypeParams`, a node
written with them is split by the builder (`ast.VisualNode.TypeArgs`), and a
struct literal after the bracket is `ast.StructExpr.TypeArgs`. **The bracket
holds a type or an expression** (`IndexElem`): a name-led type is parsed as the
expression it is spelled as and read back by `ast.TypeFromExpr`; a func literal
with no body is the `ast.FuncType` it spells, a struct declaration with no
literal after it the `ast.StructDef`, wherever an expression goes, and the
keyword-led types no expression begins with (`component …`, `...T`, `enum`,
`unit`) are the bracket's own alternatives -- each an `ast.TypeExpr` standing
where an `ast.Expr` does, which the formatter prints as a type and the checker
refuses as a value. So a func literal's list admits a parameter that is a type
and no name (`KeywordType`, a qualified or bracketed name), which a func type
lists and the builder refuses everywhere else. A written argument settles the
type of the argument it binds, which is then checked against it rather than
inferred from: `count[func(int) bool]([])`. Nothing after the checker sees them: they reach the IR as the
bindings inference produces, and are kept only so `ir.Convert` prints them
back (`ir.Call.TypeArgs`, `NodeInst.WrittenTypeArgs`, `ir.Context.TypeArgs`; a
generic struct literal always prints its arguments). A method whose receiver
its parameters do not list -- a `sngl:` method's, one on a generic type --
prints as it was written, `xs.map(f)`, which `ir.Call.ReceiverArg` says;
printed `list.map(xs, f)` the receiver went to the first parameter, and no
dump holding a `t.assert` checked again
(`cmd/sngl/testdata/generic_call_roundtrip.txt`).
`testdata/generic_call_site_args.sngl`, `error_generic_call_site_args.sngl`
and `generic_call_site_args.txtar` are the three halves. `any` is `#[_builtin(any)] struct any {}` in sngl:builtin, read like a scalar (`ir.TypAny`, in
`scalarUniverse`, since sngl:family's `one[T any]` is checked before
sngl:builtin is in scope), and it is a constraint only: written where a
value's type goes it is refused (`error_any_outside_constraint.sngl`).
The constraint lands on `ir.TypeParam.Constraint` and
`ir.TypeParamSym.Constraint`, and `ir.Convert` prints one for every parameter
of a declaration's own list, and a method's receiver list as names alone
(`receiverTypeParams`), without which `func Box.get()` named no type
(`cmd/sngl/testdata/type_param_constraint_roundtrip.txt`).

**A constraint is one sngl:builtin declares** (`resolveConstraint`,
`internal/checker/constraints.go`; `lib/builtin/constraints.sngl`), found in
scope by its `#[builtin]` kind (`ir.BuiltinKind.IsConstraint`) so a program's
own of the name shadows it. `any` stays `ir.TypAny`; the others are an
`ir.TypeConstraint` whose `Decl` is the builtin's declaration and whose
`Elems` hold `fieldsOf`'s or `methodsOf`'s S, so a diagnostic and `ir.Convert`
spell it as written. What one asks is read through `ir.ConstraintKind`,
`ConstraintFields` and `ConstraintMethods`, never off S directly: a
constraint on fields and one on methods were once one anonymous struct, and
`struct {}` asked for fields while a struct of functions alone did not.
`fieldsOf[struct { name string }]` is any type with at least a `name` that
is a `string`, matched by name at equal types (`Type.Equal`), a named struct
as readily as an anonymous one. S's field takes no default, and a satisfying
struct's own defaults play no part. `anyStruct` refuses a data component's
record (`StructDef.RecordOf`), which `anyFields` takes. A bare struct is no
constraint, and the error names the builtin that asks what it would have.
**Every binding is held to it by one function**,
`checkConstraint`: call inference (`inferTypeParams`, which written type
arguments flow into), a struct's or a component type's own arguments
(`applyStructTypeArgs`, `applyComponentTypeArgs` -- the latter is also a
family's arguments in a member's return position), a component's props
(`bindComponentTypeParams`), what the children bind (`bindFromChildren`, for
what the props left), and a default against its own constraint
(`resolveTypeParams`). A T bound to another type parameter is measured by that
parameter's constraint: a `T anyFields` is no `anyStruct`. **A constraint's field may name a parameter of its
list**, `[T any, U fieldsOf[struct { value T }]]`, or the one it constrains:
its S is never interned, its fields meaning that list's parameters and
no other. It is measured against the bindings substituted in
(`checkConstraint`), and a parameter nothing else bound is bound from
the field of the type bound to the one it constrains (`inferFromConstraints`,
which `checkConstraints` runs first and `inferTypeParams` runs before the
expected type binds); a default binds its list that way where it is declared,
and a receiver's renamed list renames what the constraint names. In a generic
body a select of a `T` reads the
constraint's fields (`paramFields`) and a spread binds them
(`spreadFieldsOf`); a receiver's restated names take their declaration's
constraints (`inheritReceiverConstraints`), before the signature is resolved,
since `func stack[M].current() _page[M]` hands M on. Nothing after the checker
learns of a constraint: Go and Kotlin read the field off each copy
`passMonomorphize` made, and JavaScript and the interpreter off the value. So
i18n's `tr`, `trInline` and `format` take `[A anyStruct]`, which is what
refuses a map of arguments, and nav's page, link, `go`, `href` and `_follow`
constrain their params and meta the same way
(`testdata/type_param_constraint.sngl`, `error_type_param_constraint.sngl`,
`type_param_constraint.txtar`).

**A generic function is copied per instantiation** where the language does not
claim `genericFuncs` (`passMonomorphize`), so Go and Kotlin see concrete types
only: Go puts a function reading state on the Model, where no method may take
a type parameter, and states no constraint for a body comparing two T's. Each
copy is named for its type arguments (`at__string`), read off the call's
arguments and its own type, so a parameter only the result names binds too
(`testdata/generic_func_instances.txtar`). **A generic struct is copied the
same way** (`monomorphizeStructs`): `Box[int]` is a declaration `Box__int` with
its fields at the bound types, a method's copy is reattached to the copy its
receiver parameter was bound to, and every `*ir.Type` naming the instantiation
is repointed by `ir.RewriteTypes`, a reflective walk that reaches whatever
holds a type and leaves a frozen library declaration alone. Before it Go
erased the field to `any`, so `box.value + 1` did not compile, and Kotlin
declared it `Any = null` (`testdata/generic_struct_instances.txtar`).

**A bodyless function's purity is its declaration's.** `analyzeEffects` and the fixpoint skip a func with no body (`hasDeclaredBody`): an empty block calls nothing, and read as a body it lifted an undeclared native from unknown to pure -- `error.raise` became foldable the moment library funcs joined the program's fixpoint. And **a write into a value the function built itself is no effect**: one field or element of a local initialized from a literal and never reassigned whole (`freshLocals`), which is how `color.lighten` fills its result. Deeper, or through a local that may share another value (a Go slice, a JavaScript object), stays a mutation.
- **`internal/optimize/`** — constant folding, dead code elimination with platform/language awareness. The optimizer unrolls no loop, for any target: a language target emits the loop and its own compiler decides whether to unroll one whose bounds it can see — three copies of a Compose `RadioButton` were what the loop is. A target whose view is markup (html, which withholds `viewStatements`) has nowhere to run one, and a **`Fold`** (`optimize.NewFold`, handed to a platform as `codegen.Fold` on `Request.Fold`) unrolls its loops after lowering, one document at a time as the platform decides them -- html's `documentsOf`: each is a clone of the lowered window with the loops around it bound for its iteration and its constant view loops unrolled, so a site of a thousand pages holds one page's expanded tree at a time (the docs site peaked at 9 GB holding all of them). A loop in a handler or other script stays a JS loop where its body declares a local or leaves the loop (`keepsLoop`): copies in the block around it declared the name once each, and a `continue` stood outside any loop. Likewise the arm a constant condition takes keeps a block of its own, on every target, where it declares a name the block around it does (`spliced`, `cmd/sngl/testdata/handler_block_scope_runs.txt`). A const only such a view loop reads is a build value rather than the page's, and shake keeps it on `ir.Package.BuildConsts`, where the Fold evaluates it and no backend declares it. A static unroll is bounded (`maxStaticUnroll`) and reports rather than writing a page nobody asked for. A read of a root-package list or map const stays a reference to the declaration (`sharedAggregateConsts`) and folds through it where the value is needed; it is copied only where it becomes storage the program may write (`foldOwned`), so every backend must declare its package consts. html's static mode writes such a const once to `assets/consts/` when it emits more than one page. A body the optimizer splices into its caller (`inlineComponentCall`) answers its emits with the call site's handlers, as the lowering's inliners do (`lower.SubstituteEvents`): left standing, a handler the call site wrote never ran, and an event it did not handle became one of the caller's own -- `emit("change", k)` in a build rooted at a component declaring none (`cmd/sngl/testdata/optimizer_splice_events_runs.txt`). Such a body's assignment is copied target and all (`stmtCloner`), since a shared target took the first splice's prop into the declaration and every later copy's write (`cmd/sngl/testdata/assign_target_in_spliced_handler_runs.txt`), and its target's index folds with the value (`foldTarget`), since `names["b/{slug}"]` spliced with a literal `slug` kept naming a parameter nothing declared any more (`cmd/sngl/testdata/assign_index_of_literal_prop_runs.txt`). The shake (`shakeUnused`) reads a component named as a type -- a node handle's, a test parameter's -- as its props' types alone (`componentType`): what instantiates a component walks its body, and walked through the type, an unread `#d` on an inlined `ui.datepicker` kept every gtk4 style helper the body calls, and html's `css`, with no call left to any of them (`testdata/gtk4_handle_type_shakes_body.txtar`).
- **`lower.ShareLiterals`** — after the build's last shake, a list or map literal the build writes twice becomes one const of the package. A function answering a constant list is spliced in at each call by the fold, so calculator built its twenty keys five times over on bubbletea, in `View` as much as in a handler. The const is named for that function (`ir.ListLit.From`), or for what the list holds. Sites then alias one value, so a literal holding a type some statement writes inside is left alone (`writtenTypes`): the question is the type's, asked of the whole build, because the value may be written after any number of bindings. A literal given to a node's prop is left too, since a platform's descriptor is read as a literal. A package const is no field of the Go targets' Model: it was both a file-scope `var` and an `m.rows` filled at mount. `testdata/constant_list_shared.txtar`
- **`lower.ShareUpdates`** — beside it, the updates a write of a state is followed by become one function (`updateName`) where the build writes the same run of them after two writes, or the same one update that computes something. Reactivity lowering writes them out at each write because it answers per write; what is the same is only visible once every pass has run, and `ir.ExprKeyBy` says so by the declarations two runs name, never by how they print. A run reading a node a slot or a loop made is left where it is, its handle being a local, and one reading a record takes the record. A lone `text.value = name` stays too, a call being no shorter. On html the page looks a node up for such a function only where it keeps the function. `testdata/view_updates_shared.txtar`.
- **`internal/lower/`** — capability-driven IR→IR transformation passes, running between optimizer and codegen. Each pass is gated by a `lower.Features` flag. Languages declare their native capabilities via `Capabilities() lower.Features`; platforms combine that with their own restrictions. Passes include: PropBindings, RefLoop, NoTernary, NoLambda, NoReactivity, etc. Several run always and are not capability-gated because they answer for every target: `ValueCopy` (a store of a struct, list or map -- an assignment, an initializer, a push or insert, a literal's element -- copies what it stores, and a function that modifies such a named parameter binds its own copy at entry while one that only reads it copies nothing, written out by each language from the value's type, since Go shares a slice's storage and JavaScript and Kotlin every object; `ir/valuecopy.go`, `testdata/value_copy.txtar`, `cmd/sngl/testdata/value_copy_runs.txt`), `RefParams` (a method's ambient `this` and a `ref[T]` parameter are passed by reference, copy-in and copy-out: a function writing one hands back what it wrote, in a record beside its own result where it has one, and each call assigns it to the place it passed, so `q.add(1)` is `q = add(q, 1)` -- a pointer would not reach Compose, which recomposes on a reassignment to a value that differs; the interpreter runs it in `Prepare`; `testdata/ref_params.txtar`, `cmd/sngl/testdata/ref_params_runs.txt`; and again after `LibFuncs` as `CRefCalls`, for the calls of C functions alone, since a library function promoted there still hands C `&x`), `Effect` (an effect's `@update` and list change events, which every target reports the same way, android's `DisposableEffect` keeping only `@mount`/`@unmount`), `HandleParams` (a program's write of a node's two-way prop lands where the host's report does: through the `#id`, `bound.checked = false` writes the var `checked` bound, and a call handing the `#id` to a function that writes one through the parameter, `details.open()`, is inlined so its writes are such writes -- a test's `c.b.reset()` too, the bound var, or the unbound prop's cell, read through the test's instance), `ImplicitState` (a two-way prop the call site left unbound, which is a cell of the instance), `DirectCalls` (a call through a name the inliner bound to a declared function -- a func-typed prop given `render=encode` -- becomes a call of that function, since every analysis following the call graph reads `Call.Func`, and an effect keyed on one was settled by no write), `Settle` (gated with `NoReactivity`: a test a splice decided, `true ? "quiet" : "heard{hits}"`, answered before reactivity reads what each prop turns on, since html wrote the constant it later folds to through an id the node no longer had and the click threw; a branch not taken that holds a `#id` stays, for a test asking whether the node is there; `cmd/sngl/testdata/decided_prop_text_runs.txt`), `RecordArgs` (an i18n call's struct of arguments, which every runtime takes as a string-keyed map; see *i18n*), `SpreadOnce` (a spread's computed operand, which every field read would otherwise evaluate again), `IndexedIter` (a two-variable loop over a pull sequence, which hands out no ordinal), `ReceiverParam` (the implicit `this` of a method on a generic built-in, which the checker keeps off the parameters for the inliner and which every call already passes first), `CallDefaults` (an omitted argument, whose default no emitted function declares), `StringBuilders` (gated, early: a builder on a target not claiming `stringBuilders` is the string it builds, each add a `+=`; see *A builder* in `design/stdlib.md`), `ForElse` (an imperative for-else, which no host loop expresses), `ViewForElse` (the same construct in a view body, which no platform emitter rendered), `BoundaryFailed` (a boundary's fallback slot, which no platform emitter rendered either), `CSE` (a pure call a statement makes twice), `HoistBodyTypes` (a body-local type whose name another body claims — a component body is not a function scope on any host, so Go and Kotlin need it as much as JavaScript does), `UnprovidedContext` (a context nothing provides, whose constant default is folded into every read — lowered as state instead it is a field nothing writes, and a platform override reading `markup.palette` handed each token a runtime value where a literal was there to be had), `ErrorScope` (a raise resolved against the render tree once each component is spliced where it is rendered) `ErrorCatch` (the catch block a handler body resolved to a boundary becomes, so the raise ends the handler), `NavigationValues` (a `nav.page` read as a value is its record whichever target shows it; see *Navigation*) and `Navigation` (the structure half, which on a target holding `navigation` lowers only the stacks in a surface other than the document). A nineteenth runs always and late: `BoundaryPassthrough`, which splices a boundary with no fallback into what it holds once every pass that reaches a handler through it has run -- a boundary's meaning does not turn on its `@error`, but one with no fallback has nothing left to say once each raise is a catch block, and spliced earlier a handler survived only as a catch block's alias, which no walk follows. `StampUsage` runs after it, so a boundary that only forwarded a raise declares no `ErrorEvent`; `ReservedNames` runs after that, last of all, renaming what every pass above declared (see *A target reserves names*), and its node-ID half `ReservedNodeIDs` right after `NoInlineComponents`. After it a catch block is the only route to the boundary's handler, so an edit codegen makes in every handler walks one (html's `walkThroughCatch`): its slot retargets missed it, and a fallback a runtime instance's mount raised into rendered at the wrong parent. `CSE` is statement-local and imperative-only on purpose — the temp it binds has to be a statement the target can hold, and a view body of a static site cannot hold one. Entry point: `lower.Lower(pkg, caps, opts)`.
- **`internal/lsp/`** + **`internal/lspcore/`** — Language Server Protocol implementation (hover, completion, diagnostics, definition, references, semantic tokens). A file is checked beside the other `.sngl` files of its directory, as a build reads them, an open buffer standing in for its file; a sibling's diagnostics are its own, and every position-matching feature keeps to the file's (`lspcore.FileOf`), since the package holds all of theirs. **Definition, references and semantic tokens read one index** (`lspcore.BuildIndex`): every name the package writes and the declaration it names, keyed by the declaration's pointer, which one check shares with the library. It indexes the checked package only -- a lowered or cloned one holds copies that answer to nothing written. Most declarations record their keyword or a mark rather than their name, a select its dot, a loop variable or `#id` nothing, so the indexer finds the name in the source after them and keeps a position only where the text there is the name, which also drops what the checker synthesized (an elided `this`). A library declaration's definition is its file from `lib.FS`, written read-only under the user cache dir, which the LSP then declines to check (`navigation_fixture_test.go`, `testdata/lsp_definition/`). Semantic tokens carry what only a declaration knows -- a call that is a function, not a component -- and leave keywords, strings and comments to the editor's grammar, whose finer groups a token would cover.

## Runtime packages for generated code

SNGL ships per-target-language runtime packages under `pkg/<lang>/<name>/`. These contain Go/Kotlin/JS code that generated programs import. Examples:

- `pkg/go/i18n/` — Go runtime backing the `i18n` SNGL stdlib package (manifest loader, ICU formatter, date/number formatters wrapping `golang.org/x/text` and `github.com/goodsign/monday`).
- `pkg/js/i18n/` — JavaScript runtime: ICU template parser plus `Intl.NumberFormat`/`DateTimeFormat`/`PluralRules`. A page that uses it imports it through the bundle, which keeps what it calls, and hands it the manifest with `setManifest`.
- `pkg/c/runtime/` — C runtime every C program ships beside it (`sngl.h`, `sngl.c`): strings, the arena and the turn (`design/ownership.md`, *What the C target builds*), catch points, async lifetimes, and the test agent (`sngl_test.c`). What C leaves undefined the runtime answers as the other targets do: signed arithmetic wraps (`-fwrapv`), a division by zero raises (`sngl_div`), and `int(f)` of a float past an int's range is the nearest end and of NaN 0 (`sngl_float_int`), as Kotlin's `toLong` answers. C evaluates a call's arguments in no order it promises, and gcc ran an interpolation's last part first: a concatenation either of whose parts calls something assigns each to a temporary, joined by the comma operator, which the statement declares ahead of itself (`Context.sequenced`, through irwalk's `Sequencer`; `codegen/lang/c/testdata/run/interpolation_order.txtar`). Other operators and a call's arguments are not sequenced yet. `codegen/lang/c`'s `TestRun` builds each program again under AddressSanitizer and UBSan. A program compiles at `-O0` unless its `optimize` option or a release build says otherwise (`clang.OptimizeFlag`, the flag C's `Optimization` member declares); every test harness, `TestRun` included, compiles at `-O0`, and the whole run matrix, sanitized builds with it, passed at `-O2` when the option arrived. A library's include directories pkg-config names are passed as `-isystem` (`systemIncludes`), so `-pedantic -Werror` judges the program and not GLib, whose `G_UNLIKELY` uses `__COUNTER__` under `-O2`. The Go target's cgo compile of the C a package ships is Go's own and reads none of this.
- `pkg/kotlin/i18n/` — Kotlin/Android runtime: ICU parser plus `android.icu.text.*`. Manifest loaded from `assets/i18n.manifest.json` via `I18n.init(context)` in `SnglProcess.start`, which `SnglApplication` runs as the process starts.
- `pkg/kotlin/snglcolor/` — the class SNGL's `color` is held in, and `hex()`, which every position that shows a color as text calls: the class has no `toString` of its own, since one that disagreed with `hex()` on a translucent color was what a translation printed. MainScreen.kt names it by a `typealias` in the program's package, so every file beside it spells `Color`. A sources-only build writes the runtime under the program's own package, since one host project may hold two.

The `lib/` directory holds **SNGL stdlib declarations** (language-agnostic `.sngl` files embedded into the compiler). The `pkg/` directory holds **runtime implementations** (per-target-language packages emitted into generated code's import graph).

When adding a new stdlib package that needs runtime support:
1. Declare the SNGL surface in `lib/<name>/`, one directory per importable package.
2. For each target language that needs runtime support, create `pkg/<lang>/<name>/`.
3. The codegen for that language emits `import "duckfam.us/sngl/pkg/<lang>/<name>"` and translates stdlib calls to that package's API.

## AST

- **`ast/ast.go`** — top-level declarations and structural types: `Document`, `ComponentDecl`, `VisualNode`, `FuncDef`, `VarDecl`, `ConstDecl`, `StructDef`, `EnumDef`, `UnitDef`, `Param`, `Import`, `IfStmt`, `ForStmt`
- **`ast/expr.go`** — expression nodes and statements: `BinaryExpr`, `UnaryExpr`, `CallExpr`, `SelectExpr`, `IndexExpr`, `TernaryExpr`, `LiteralExpr`, `IdentExpr`, `ListExpr`, `StructExpr`, `LambdaExpr`, `InterpolationExpr`, plus `AssignStmt`, `EmitStmt`, `StmtBlock`, etc.
