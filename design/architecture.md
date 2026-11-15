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

**C is described as C spells it, and each language renders it (`codegen.CInterop`).** gtk4 and win32 are C APIs, and a platform that names C serves any language that can call it, where one naming cgo served Go alone. The checker parses a `#[cnative]` type name into an `ir.CType` on the declaration's `Foreign.C` -- a struct's type, or the target of a `#[cnative(…, cast)]` function -- and holds a function's name to a C identifier, so no `C.` or `unsafe.` reaches a declaration (`testdata/error_cnative_spelling.sngl`); a cast returns the struct declaring the type it names (`checkCCasts`). `lower.CMarshal` writes each argument's conversion, and each call of a cast, as an `ir.CConvert` -- a string copied to `char *`, a number as a C scalar, a pointer cast -- and `irwalk` hands one to the language's `CConvert`, beside `CType` and `CCall`. A language that calls no C implements none of it. Go's is `codegen/lang/golang/cinterop.go`: `C.` and the name, `unsafe.Pointer` for `void *`, `C.CString`, a pointer converted through `unsafe.Pointer` unless it is one already, and a C function's number converted back to `int` or `float64`. A cast keeps its argument's own conversion, so a number reaches a typedef'd enum as `C.cairo_line_cap_t(C.int(0))`, which cgo needs. A library body promoted after CMarshal ran is the library's own, frozen, and not rewritten -- `c.free`, which `ReleaseTemps` promotes -- so the Go renderer writes a cast call it meets as the conversion it declares. A `CConvert` is native to the compile-time folder, as a C call is: folding `lineCap("butt")` through one answered the C type's zero. No golden changed when Go moved behind the interface, which is what proves it. Since then the IR's C has grown what Win32 and GLib need, each described in `design/nodes.md`: a `#[cnative]` alias's typedef and a UTF-16 string (`CConvertNumber` by the alias, `CConvertUTF16`), a callback and the context and release C hands it (`CConvertCallback`, `CConvertContext`, `CConvertRelease`), and a C struct by value (`CConvertStruct`). `CCall` takes the call rather than its function, because what a call hands back is the call's type once `passRefParams` has made each `ref` a C function fills an out. What a language compiles beside the platform's files -- a link's C sources, Go's callback dispatchers -- is `CCompiler.CSources`, which `codegen.Generate` writes for a build, a test's launch and a dump alike.

**A generated file is written through its language's `FileEmitter`, and a scaffold file straight to its writer; neither goes through `text/template`.** The emitter owns the package clause, the cgo preamble and the import block, so a platform writes only a body and requires each import (`RequireImport`); gtk4's `model.go`/`callbacks.go` and Android's `MainScreen.kt`, `MainActivity.kt` and `Theme.kt` are written that way. Gradle files and the manifest, which no translator speaks, are `codegen.WriterFile`s. `text/template` looks names up with `reflect.Value.MethodByName`, and a binary that can reach that call keeps every exported method of every type it holds, since the linker can no longer tell which go unused. With Android's scaffold written as templates that was half the playground's wasm (100 MB, over GitHub's file limit for the pages deploy, to 52 MB without), most of it typescript-go's AST. `internal/playground`'s `TestWasmLinksNoTemplatePackage` holds the wasm to it.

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
html; a GtkBox under gtk4rt's custom layout (`sngl_grid_measure`), since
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

**A literal Style is translated at run time on bubbletea and android**
(`BoxLook(Style{…}, true)`, `styleModifier(Style(…), true)`), and stays so.
fyne's and gtk4's `lookOf` build a host record or CSS text in plain SNGL,
which the optimizer interprets and spells back as a literal; bubbletea's and
android's builders call `#[go.native]` and `#[kt.native]` const funcs, which
`interpretFunc` refuses, and the inliner splices a single `return` only and
never copies a native call read twice (`cheapToCopy`). Folding them would take
a value standing for a host call in the const interpreter, or an inliner that
folds a block body to one expression.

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

- **html** — two modes selected by `--lang`. Every element's `style` is the `list[Declaration]` `css` answers for a Style, so an override writes `style=css({…, ...style})` and a program writing a raw element writes `style=html.css({…})`; the fold reduces each declaration the build can read to text in the markup, and one only the page knows is a `setProperty`, grouped so a shorthand written empty clears no longhand set beside it (`_snglSetStyles`). A side is a longhand of its own, the first of its own field, its axis's and the whole's that is set, so a whole the page writes leaves a side the build wrote where it was (`cmd/sngl/testdata/style_side_zero_runs.txt`'s `kept`); written as the `padding` shorthand after the side's static attribute, each write reset it. A node's updaters run after a handler only where the lowering wrote none into it: NoReactivity writes every reader after each write, a node carrying the program's own `#id` included, which html once took for a node it had not lowered and updated twice (`inlineUpdated`, `testdata/html_handler_updates_named_node_once.txtar`). Its overrides of `ui.badge`, `ui.chip` and `ui.avatar` render what sngl:ui's bodies do and carry `sngl-<name>` classes, with a modifier per choice (`sngl-badge-success`, `sngl-avatar-large`), so a page's stylesheet reaches every one: A constant loop's copies of a node carrying an `#id` are elements of their own, each with its own variable (`nodeID`, `testdata/html_loop_node_id.txtar`). A window's `@key` is a `sngl-keys` element the override puts after its content, listening for a keydown in the capture phase on its `<dialog>` or, for the document, on the document, so it hears each key before the element with the focus does, and dispatching it as a cancelable `key` event whose fields are the KeyPress; `stop` cancels that event, and the element then prevents and stops the keydown and the keyup after it, since a button the space bar presses clicks as the key comes up and a card clicks in its own keydown listener (`TestWindow_HearsAKeyBeforeTheFocusedButton`). A key pressed in a `<dialog>` is that window's alone: html's dialogs are not modal, so the window with the focus hears the keyboard. A key composing in an input method, a modifier alone and a key lib/ui has no name for pass untouched, and a window whose call site handles none has the element pruned (`codegen/platform/html/keys.go`). A test's `c.<id>.key(press, stop)` hands the press to the element as written and, unstopped, dispatches it where the focus is as a keydown the element lets by. `focusable=false` is `tabindex="-1"` and a mousedown that prevents the focus a click gives (`window_key_browser_test.go`).
  - A style's `flex` is written with `min-width:0;min-height:0`: a flex item's minimum is its content's in CSS, so a box given a share grew with what it held, a scroll in it never scrolled, and a grid loading a page at its end loaded them all (`testdata/html_flex_child_bounded.txtar`).
  - JavaScript's `===` is an object's identity, so `==` between structs, colors included, payload enums and lists is written out field by field and element by element from the type (`jsEqualExpr`); written as `===`, two colors alike were unequal (`cmd/sngl/testdata/struct_equality_runs.txt`, `struct_list_equality_runs.txt`). A test runs in a module beside the page and finds the page's funcs and consts on window, where a test build publishes both -- except a name the window holds as its own (`javascript.WindowOwn`): `closed` and `top` have only a getter, so the page raised as it booted, and `status` took a func as a string. Those go on `window.__snglOwn`, the module binding each func to a lookup there and reading each const there where the test reads it (`cmd/sngl/testdata/window_own_names_runs.txt`).
  - `--lang none` (default): static site — one document per page of the `nav.stack` a window holds, written at the page's href with inline JS, or one `index.html` for a window that holds none (see *Navigation*). Every window after the first one that is always there is a `<dialog>` in its document, in every page's (see *html writes its document from a Window* in design/windows.md).
    Pages are written one at a time from what `documentsOf` decides, folded with `codegen.Request.Fold`, and a page's script is written from the package, which holds every page's component factories and render slots. So those are marked as they are written and `pruneDecls` keeps the ones the rest of the script names: written whole, a site of N pages carried N pages' factories in each and built in N² time.
  - any language whose translator implements `codegen.HTTPCompiler` (today: `--lang go`): route mode. html collects the pages of the stack a window holds -- or a window that holds none -- into `HTTPRoute`s and delegates code gen (mux syntax for dynamic paths, server entry, `main()`/ListenAndServe) to the language via `CompileHTTP`. The platform carries no language- or framework-specific logic. POST actions are emitted only for handlers that transitively call functions imported from the target language (e.g. `go:` funcs under `--lang go`); other handlers stay pure client-side JS. Static mode errors the build if any page's href is a pattern. Two pages whose route patterns conflict -- some path matches both and neither is more specific -- are a build error too, since net/http panics at startup on the second registration (`routesConflict`, held to ServeMux itself by its test).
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
  (`passOffLoopWrites`): a fetch's `mon = "b"` wrote the copy and nothing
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
  write-back handler (`ir.EventHandler.WriteBack`) does more than assign --
  the effect lowering's marks and settle for an effect keyed on the var -- the
  write-back is that handler, a `__<widget>_<prop>` method run when the value
  moved (`writeBack`). It was the assignment alone, so the var moved and no
  `@update` keyed on it ran, for a key as for a test
  (`cmd/sngl/testdata/bound_widget_effect_runs.txt`,
  `TestTypingIntoABoundInputRunsItsEffects`).
- **fyne** — generates Go desktop code; supports `golang` lang only. Its Go emitter knows three `#[intrinsic]` primitives, which differ only in the children contract a declaration cannot express as data: `Widget` (none), `Container` (a default slot, children attach through a method) and `Wrapper` (a default slot bounded to one, the child is assigned to a field). *Which* Fyne widget one becomes is a `Spec` record passed as a prop — Go constructor, its arguments, the Go type, the import paths, the setter behind each value prop, the callback field and Go signature behind each event. `codegen/platform/fyne/spec.go` decodes it and nothing else in the platform names a Fyne type. Label, Button, VBox and the rest are ordinary components in `fyne.sngl` carrying a Spec, so wrapping a widget from a Go module the compiler never heard of is writing one more — `codegen/platform/fyne/third_party_widget_test.go` is that, done in SNGL alone. A prop an `Arg` hands the constructor and no `Setter` writes is the constructor's: its write, or a pass's copy of it, is answered there and any other is refused -- a `Grid`'s column count, which `ui.table` is built on (`cmd/sngl/testdata/table_rows_runs.txt`). A top-level const is a file-scope `var` on fyne, gtk4 and bubbletea alike, which a free function reads by name (`golang.PackageConstDecls`, `cmd/sngl/testdata/const_in_free_func_runs.txt`). A loop ranges over a pass's own list as the local it is; only a slot's list is the receiver's field (`OnIter`, `cmd/sngl/testdata/list_lambda_in_record_runs.txt`). A style's `width` and `height` are the node's Box's, which lays it out at that size in place of its own minimum, since Fyne asks no widget to be a size; a bold or italic label also gets that face as its TextStyle, which it measures itself in, beside the theme that draws it; and an instance whose body renders no node is `fynelayout.Nothing()`, hidden, where it was a blank label taking a row (`testdata/fyne_style_size_face_nothing.txtar`, which pins gtk4's hidden root too). A label's background is not painted: Fyne's theme colors no label's box, so a `ui.badge` reads as plain text there. fyne's driver hands a key to the focused widget alone, so a window's `@key` hears it first only because each widget this platform builds that takes focus -- button, check, select, entry, date entry, link -- is a fynelayout wrapper whose TypedKey, TypedRune, TypedShortcut and AcceptsTab ask the window before the widget it embeds, and drop a key the window stops; with nothing focused the canvas's typed-rune, typed-key and key-down handlers hear it (`fynelayout/key.go`, `focus.go`). A key is heard at the first of the driver's steps that names it as `@key` does -- a character at its rune, the space bar at its key, which presses a button before the rune arrives, Tab at the AcceptsTab the driver asks before it moves focus, a modified key at its shortcut -- and a later step follows that verdict unheard. A stopped Tab with nothing focused has every wrapper report itself disabled until it is released, so the focus the driver moves finds nowhere to go. The handler takes the program's own KeyPress, which fynelayout cannot name, so it is attached through `HearKeys`, generic over the struct's shape, and a test's key is heard as written and, unless stopped, delivered as the driver would, unheard (`PressKey`, `TypeKey`, `codegen/platform/fyne/window_key_run_test.go`). `focusable=false` is the wrapper's `noTab`, which reports itself disabled to the focus manager alone, so Tab and a tap pass over it while it draws and presses as the widget it embeds; a field keeps its focus, since a disabled report refuses its paste. A widget written in Go that takes focus, and the ones fyne builds inside its own -- a select's open menu, a date entry's calendar button, a rich text's links -- hand the window nothing.

  A value has to reach the emitter through a *declared* prop, since that is what lowering turns into the `node.prop = expr` assignment the translator sees. So the primitives declare a vocabulary of value props by type (`text`, `placeholder`, `number`, `flag`, `options`) and `Setter` binds one to a Go method — the vocabulary grows with the types a setter takes, not with the widget count. Same for `@click`/`@change`/`@input` and `Handler`. A node's Style is `lib/platform/fyne/style.sngl`'s to translate: `lookOf` builds the `look` a primitive takes, a `fynelayout.Look`, and a node whose look folds to nothing is not wrapped, while any other is shown in a `fynelayout.Box` that draws its margin, border, fill and padding and puts it under a theme of its own. A vbox or hbox is a `fynelayout.Weighted` layout, which reads each child's `flex` share off its Box (`testdata/fyne_style_fields.txtar`). A Style's `cursor` is shown over the node's Box by a pointer area drawing nothing, which a desktop driver asks, as it asks any `desktop.Cursorable`, walking down the tree under the pointer and taking the last it meets: the area sits over a widget the Box shows, so an entry gives its text cursor up to its Style's, and under a container's children, so a box inside one says over it. A widget a styled container holds keeps its own cursor, where CSS's would inherit the container's (`pkg/go/fynelayout/cursor_test.go`, `testdata/fyne_style_cursor.txtar`).

  **A child's `flex` is the child's own**, read off its Box, not a position in its box: a render slot's anchor and content land among the children the box was built with, and a weight read by position went to a hidden anchor while the scroll that asked for it packed at its minimum (`testdata/flex_after_slot.txtar`). A box built as Fyne's `VBox`/`HBox` -- a window's, a page a navigation stack shows -- is made a `Weighted` one by `fynelayout.Adopt` when a growing child is inserted (`InsertBefore`, `Toplevel.Add`). A render slot's `InsertBefore` lays its box out again and refreshes nothing it already held: a refresh reaches every child, and a theme override refreshed is a new theme scope, which Fyne's text-metrics cache is keyed by, so each row a slot inserted measured every themed label in the box again -- a table of fifteen moves, drawn again for each of its fifteen answers, took seconds (`TestInsertingRefreshesNoOtherChild`). What it inserts takes the theme override the box's other objects are under, since Fyne's `ThemeOverride` reaches what is added beneath it only when refreshed: a row a slot added under a styled vbox kept the app's theme until the Box's look next changed. The inserts wait in `themeLater` and a Box's draw walk (`boxRenderer.Objects`) applies them together, one override over each container's new objects and one layout of it (`applyThemes`): applying an override clears Fyne's text-metrics cache, so applied on each insert, every row measured its siblings again -- a fifteen-row table drawn again took 27 ms against 2.5 ms unthemed, and takes 6 ms applied together (`BenchmarkSlotRenderUnderABox`). Not as a Box is measured or laid out: a boxed cell of a row the render builds is measured before the row is inserted, and applied the rows before it one by one. A Box applies its theme again the first time it is laid out, since a build gives it its Look before adding what it holds and a render slot fills before the window shows: a styled vbox's own children were drawn in the app's theme (`TestRowsAddedBeforeTheBoxShowsTakeItsTheme`, `TestARenderSlotRowTakesItsBoxsThemeRuns`).
- **android** — generates Android app code; supports `kotlin` and `golang`. Declares `navigation`: `sngl:ui/nav` is a Compose `NavHost` with typed routes (see *Navigation*), Kotlin only. A window's content that reaches its Screen through a slot -- a window under a reactive `if`, an instance of its own -- is wrapped in a `Column` carrying `safeDrawingPadding`, the inset the direct route puts on each root node (`testdata/android_window_slot_inset.txtar`). Each Column the generated code writes rather than a vbox -- that one, a window's several nodes, a nav page's -- provides the share a flexing child takes there through Compose (`LocalFlexShare`, in the `flexshare.kt` the platform ships), and flexShare's default, `snglFlexShare`, reads it, else the screen: a slot's content is composed where the slot is invoked, which no closure its caller wrote could name, and a child there read the screen's share and filled it (`testdata/android_flex_in_written_column.txtar`, `cmd/sngl/testdata/android_flex_written_column_runs.txt`). A component built at run time types a slot it inserts directly in a Column, a Row, a Box or a scroll with that layout's scope as the lambda's receiver, and hands its own at the insertion, as Compose's layouts type their content (`slotReceivers`): the flexShare the context lowering hands the content is the layout's `Modifier.weight`, a member of ColumnScope and RowScope, and without the receiver the caller's lambda did not compile (`cmd/sngl/testdata/android_flex_slot_in_instance_runs.txt`). A method on a type that reads the page's state is a function of the page taking its receiver first (`pageTypeMethods`, `Pt_sum(p)`), since that state is MainScreen's locals or its test state class's members; one that reads none is an extension (`testdata/type_method_receiver.txtar`). A table is a Column of Rows whose cells each take an equal `weight` of their row, declared as a `Modifier` native in `android.sngl`; a Style's `flex` in a Row is `weight` with `fillMaxHeight`, which stretched each row down the whole column (`cmd/sngl/testdata/table_rows_runs.txt`). A Row or Column's `gap`, `justifyContent` and `alignItems` are its Arrangement and Alignment arguments (`columnArrangement` and the rest in `lib/platform/android/style.sngl`), and a flex child fills the cross axis only where `alignItems` leaves it stretched: `fillMaxHeight` fills the most a row may be, which made a stats bar the whole screen (`testdata/android_box_layout.txtar`, `testdata/android_flex_aligned.txtar`). Where it does stretch, the row is as tall as its content: a marked row given only a bound by its column -- not a height of its own, not a weight, which are exact -- is bounded by its content's intrinsic height, since a row of flexed tabs under a flexing scroll filled all the column had left and the scroll got none (`flexible.kt`, `cmd/sngl/testdata/android_flex_row_height_runs.txt`). A weight in an unbounded axis -- a Row in a horizontal scroll, a Column in a vertical one -- measures to nothing in Compose where html's flex takes the content's size, which left the Pokédex's move names no width and each row a letter per line: a vbox's, hbox's and scroll's line carries `snglFlexible` and a share `snglFlexed`, which marks the nearest line as it attaches, and a marked line with no bound along it is bounded by its content's intrinsic size (`flexible.kt`). A marked line marks the line it sits in across it too, so a column with no bound across it is as wide as its widest row and each row fills it, as html's stretched rows do: bounded each by its own content, the Pokédex's move table's columns did not line up. A parent's `onAttach` runs after its children's, so a line finds the one it sits in after it may have been marked. Only a marked line asks, since an intrinsic pass costs the subtree, and one holding a pager or a lazy list, which refuse to be asked, measures as Compose would. An `option` argument a call hands null is left out, so Compose's default stands. A Style's `maxLines` and `whiteSpace` are Text's `maxLines`, `overflow` (an ellipsis) and `softWrap`: each answers the prop's declared default where the field is unset -- a host const, `wrapsLines` rather than `true`, since an argument is left to Compose only where it names the host value the default names -- so a text that sets neither passes neither (`testdata/android_text_lines.txtar`). The select is an override holding whether its menu is open; the semantics a test chooses through is `snglChooses`, a Kotlin modifier the platform ships (`chooses.kt`), since Compose spells it as a lambda with a receiver. A `color` the program sets is the theme's primary, and with none the device's dynamic colors stand; the theme is always light, so the system bars' icons are always dark (`testdata/android_theme_accent.txtar`). A window's `@key` is a hardware keyboard's key, heard before any view: `SnglWindowKeys` (`keys.kt`) sits in front of the activity's window callback, which the decor view hands a key to first, and asks the handler at the key's press; a stopped key is consumed, its release with it, so no field types it, no focused button clicks on its Enter, and Compose moves no focus on its Tab. An Escape the handler leaves and nothing takes is the system's back while the window can go back, and ends there while it cannot; the back key itself is `@back`'s and never reported. `editing` is asked of the focused composition's semantics, a focused node that `IsEditable`, since a Compose field is no view of its own, and `currentFocus` is null under Robolectric while a composition holds the focus. An input method has a key before any view and the on-screen keyboard sends none, so neither reaches the window; nor does a key pressed while a `Dialog`, a window of its own, is open. A test's `c.main.key(press, stop)` hands the handler its own KeyPress, and a key it leaves is pressed into the decor view with the handler muted, after leaving touch mode as the system does for a hardware key, without which Compose lets no button take the focus Tab moves (`cmd/sngl/testdata/android_window_key_runs.txt`). `focusable=false` is `focusProperties { canFocus = false }` (`focus.kt`), folded away for the literal default; a field keeps its focus, since unfocusable it takes no typing. A `ui.input` is `singleLine`, so a hardware keyboard's Enter is its IME action rather than a line break, and the action -- Search for a search, Go for a url, Done otherwise -- is `snglSubmitActions` (`submit.kt`), which reports @change and then @submit, gtk4's order, before the action's default, since Compose says it in a lambda with a receiver; without it Enter typed a newline into a sign-in screen's address and submitted nothing. Its `type` is the KeyboardType, a password masked; its placeholder is Compose's `placeholder` slot, shown in the empty field alone, not the floating `label` that stayed above the text as a caption; and @focus and @blur are `snglFocusReport` (`focusreport.kt`), which remembers whether the field held the focus, since Compose tells a new `onFocusChanged` the unfocused state it attaches in (`testdata/android_input_one_line.txtar`, `cmd/sngl/testdata/android_input_enter_submits_runs.txt`). @change still fires on each edit as well, which a test's `change` trigger, a SetText, relies on.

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
  and a Go program, whose `golib.aar` the gradle-free build does not bind,
  still use Gradle. The gradle-free layout keeps everything at its root: the
  `.kt` files it compiles, `res/`, and `assets/` (pictures and the i18n
  manifest), which it hands to `aapt2 link -A`.

  **The gradle-free build runs no JVM.** Its kotlinc and d8 are GraalVM
  native images from `github.com/sngl-lang/android-tools`, one release
  (`androidtc.NativeRelease`) carrying both for each host, downloaded on
  first use into `android-toolchain/native/` and checked against the
  release's `SHA256SUMS`, which `androidtc.nativeSums` holds. The kotlinc
  asset carries the compose and serialization plugins and the stdlib, and
  runs with the flags `nativeKotlincFlags` names; the d8 is the r8 the
  combo's AGP ships (`Combo.R8`), so its dex matches Gradle's. A combo or
  host with no build, or `SNGL_ANDROID_TOOLS=jvm`, uses the JVM tools, and
  only then is a JDK looked for. The libraries it builds against are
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
- **gtk4** — generates GTK4 desktop code over `pkg/go/gtk4rt`, or inline cgo where a program needs it (*Which file a program gets*, below), and C (*gtk4 in C*, below); supports `golang` and `c`. Widget metadata is parsed at compile time from a `Gtk-4.0.gir`, resolved by `girRegistry` in one place because the code generator used to resolve its own and the two could disagree: `--opt gir=builtin` selects the bundled subset, any other value is that path and a failure to load it is an error, and an empty value probes the system locations (`/usr/share/gir-1.0/` etc.) and falls back to the bundled subset. A window's `@key` is heard by a key controller on the GtkWindow in the capture phase, before the focused widget: the handler's `stop` is the controller returning TRUE, so a stopped key types nothing into a focused entry, activates no focused button and moves no focus by Tab. A key pressed while the focused field's input method holds preedit text is the input method's and is not reported, and `editing` is focus on or inside a GtkEditable or GtkTextView. Escape goes back from a second controller in the bubble phase, so only when neither the handler nor a focused widget took it. A test's `c.<id>.key(e, stop)` runs the handler on the press it is given and, unless stopped, plays the key's own effect on the focused widget through its binding signals, since GTK makes no key event a program can send. The Toplevel intrinsic takes the press's fields rather than a `ui.KeyPress`, which the override builds, so a window that hears no key names no struct for the shake to promote. `focusable=false` is `can-focus` false, since an entry's focus is on the GtkText inside it and `focusable` alone left it reachable (`pkg/go/gtk4rt/keys_test.go`).

  The GIR reaches the platform as two producer outputs in the generated-file store (`girstore.go`, and see *Performance*): `gtk4.registry`, the parsed registry as SNGL data -- everything the code generator reads back per class, recorded against the GIR file and the probe locations before it that were absent -- and `gtk4.widgets`, the declarations derived from it, whose one input is the registry entry. The second is what the `gir:` scheme's package is -- `lib/x/scheme/gir`'s handler calls the build intrinsic `gir.widgets`, which gtk4 registers (`girwidgets.go`) and which hands it the entry, directive included, recording it and the `gtk4.gir` setting -- and what `Unavailable` answers from, because the checker asks every platform on every build; the first is decoded only by a build that targets gtk4. `lib/platform/gtk4/gtk4.sngl` imports `gtk "gir:Gtk-4.0"` and writes `gtk.GtkLabel`, as a program naming a widget does. A gob cache of the parsed registry used to do the first job on its own, keyed by the GIR's stat and a reflected schema fingerprint -- the compiler's identity in the store's key is what replaced the fingerprint.

  `codegen/platform/gtk4/gir/minimal/Gtk-4.0.gir` is that subset: the ~19 classes `lib/platform/gtk4/gtk4.sngl` wraps, embedded so a host with no GTK 4 development files can still check, document and generate the stdlib overrides — the generated code needs GTK to *build*, which is a separate matter. It is also what the platform's tests read, and **no test reads the host's GIR** (the package's tests empty `girAutoPaths`). Which classes and setter links a system GIR records varies by GTK version, so a test naming host vocabulary asserts GTK's catalog rather than this platform's behavior and fails on the wrong machine; the tests assert the parse and merge *rules* over every entry of the fixture instead, each with a guard that the rule was exercised. A rule about a class the platform does not wrap -- a setterless property, a construct-only one, a signal the trampoline cannot connect -- is asserted over `codegen/platform/gtk4/testdata/rules.gir`, GTK 4.8's own entries for those classes, which `rulesGIR` splices in after the bundled ones. Adding an override that names a new widget means extending that file, which `TestBundledGIRCoversTheWrappedWidgets` reports. **The C gtk4rt and the scaffold write is held to GTK 4.8**, Debian bookworm's, which CI builds on: a call a later GTK added sits behind `GTK_CHECK_VERSION` with the 4.8 call beside it (`gtk_css_provider_load_from_string`, 4.12's, is `load_from_data` before it), since a host's newer headers compile it and CI's link fails. The headers' `GDK_AVAILABLE_IN_4_*` marks say which.

  A GIR class is made by what `declgen` declares beside it: a `#[gen.protocol(create)]` function (`_create_GtkLabel`), which `passDeclarative` splices into the `createNode` op (`design/nodes.md`). By default it calls `gtk4rt.New` with the class's name, as a `#[go.native]` (`_rtNew_GtkLabel`): `g_object_new` on the type GTK registers under that name, which is what a GTK 4 constructor given no arguments does, the props being written once it returns. Under the `cgo` option it calls the class's primary constructor as a `#[cnative]` (`_gtk_label_new`) with a zero per parameter, so the constructor's arguments are IR `CMarshal` and `ReleaseTemps` saw. A string GTK refuses NULL for is `""` -- `gtk_link_button_new` makes no widget for NULL -- and lives for the application, made once and freed at teardown; a nullable string is an `option[string]` handed `null`, any other pointer an `option[c.pointer]`; a number crosses as cgo's `int` or `double` where its C type is that and through a cast to its own C type otherwise (`_to_GtkOrientation`, struct `_c_GtkOrientation`, prefixed because GTK has a `float` parameter whose struct would shadow SNGL's), since cgo converts no named C number to another. A class whose constructor has a parameter none of those spells gets no create, and rendering it is the build error `unconstructible` words (`TestUnconstructibleClass_FailsTheBuild`), whichever protocol is written; the translator builds no constructor of its own, and keeps where the handle lives (`testdata/gtk4_declared_create.txtar`).

  A child is added through the call GIR names for the container: a subclass inherits its parent's adder (`gir.ChildAdder.Owner`). By default the `#[gen.protocol(append)]` and `#[gen.protocol(remove)]` `declgen` writes call gtk4rt's wrapper of that call where it has one (`rtChildWrappers`: `BoxAppend`, `BoxRemove`, the window's, a scrolled window's and a frame's `SetChild`) and otherwise `gtk4rt.ChildCall`, which is handed the call's name and finds it in the GTK the program links: every adder and remover GIR names takes the container and the child and nothing else. Under the `cgo` option, its receiver is cast to the class that declares the call, and `declgen` writes the call as a `#[cnative]` taking the C pointers GIR declares (`_gtk_box_append`) and a `#[gen.protocol(append)]` function (`_append_GtkBox`) handing it the two nodes through casts it declares too -- `_as_GtkButton(_ptr_GtkLinkButton(parent))` is `(*C.GtkButton)(unsafe.Pointer(…))`, since cgo converts no C pointer to another, and `_ptr_` takes the class itself because a family value would reach Go boxed in an `any` -- and a `#[gen.protocol(remove)]` beside it where GIR names a `remove` taking one widget and the class holds more than one child (`gir.ClassInfo.ChildRemove`; the bundled subset carries `gtk_box_remove` for it). Lowering splices both (`design/nodes.md`, `testdata/gtk4_declared_append.txtar`), and the translator emits the call with each node put where its scope holds it. It keeps the application's attach, the window icon, and a render slot's parent: a slot renders into a GtkBox whatever its container is declared as, since a single-child container holds the slot's box, so the slot's insert is the preamble's `sngl_insert_before` and a remove with no call spliced is `gtk_box_remove`. The tags no GIR class is behind declare theirs in `gtk4.sngl`: a scroll's child goes in through `gtk4rt.ScrolledWindowSetChild`, an image's source in and out through `gtk4rt.BoxAppend` and `BoxRemove`, and a window's content the same, each a `#[go.native]` so that both modes make the same calls, while a flow's spans are no widgets and the canvas takes no child (`testdata/gtk4_declared_scroll.txtar`, `testdata/gtk4_declared_image.txtar`). A GIR *window* class written as a node is refused: GTK places a window in no container, and `ui.window` is how a program makes one (`cmd/sngl/testdata/gtk4_window_class_refused.txt`).

  A handler is connected by the `#[gen.protocol(connect)]` `gtk4.sngl` declares once, which lowering splices into every `attachHandler` on a widget a declared create made (`design/nodes.md`): the widget package's `signalConnect`, handed the node, the signal under the name GTK knows it -- declgen writes `#[gen.connects("notify::active")]` on `@notifyActive`, and on any signal SNGL spells otherwise -- and the handler. The splice follows the delegation, since a protocol body calling a function of one call is that function's body (`lower.protocolSplice`). declgen writes `signalConnect` per mode (`writeConnect`). By default it is `gtk4rt.Connect` as a `#[go.native]`: gtk4rt registers the handler through `cbind` and copies the signal into C itself, so a wrapped build calls no C to connect one. With `cgo=true` it is GLib's `g_signal_connect_data`, the handler crossing as a C callback (`#[c.context]`, `design/nodes.md`) that GLib releases through `destroy` (`#[c.release]`) when the handler is disconnected, since that program is cgo already; a property notification hands its handler the GParamSpec before the context, so each `notify::` event is connected by an `#[gen.protocol(on)]` of its own (`writeNotifyOn`; `testdata/gtk4_cgo_connect.txtar`, `cmd/sngl/testdata/gtk4_cgo_connect_runs.txt`). Lowering takes the connect from the program's load of the platform (`programConnect`, `ir.TargetPackages`), not from `codegen.CapsFor`'s, which is the library loaded with no program's options: its body's `sngl:x/c` was a second load, and the program emitted `free` twice. The translator puts the node where its scope holds it, as a `Handle`, and the handler in the parameter lowering left for it (`connectCall`), and keeps `recordInvoker` and the signal lambda's `self`, which only the op and the scope know (`testdata/gtk4_declared_connect.txtar`). A connect marshaled in IR -- a `c.str` a pass made and freed -- was the plan, and would have left a `C.` in every program with a handler, sending all of them down the cgo path and wrapped mode's cached build with them: 145 goldens recorded wrapped output with a `gtk4rt.Connect`. `snglCallbacks` stays Go rather than becoming a `gtk4.sngl` package var: `callbacks.go` is fixed text, and could read such a var only under a name the translator spelled for it, while the registry wrapped mode already used serves both modes. It now holds only the canvas's click (`sngl_connect_click`), which goes with the canvas's create and draw function when #294 retires `passShapeDraw`: `draw.canvas` is `sngl:ui/draw`'s own component, not a gtk4 `#[intrinsic]`, so it has no protocol to declare. An event GTK raises no signal for is connected by its component's own `#[gen.protocol(on)]` instead: a scroll's `@reachEnd` is gtk4rt's `ScrollOnReachEnd`, which watches the vertical adjustment, an image's `@click`, `@load` and `@failed` are gtk4rt's `ImageFrameOn*`, and a window's `@closed` and the host's report of `visible` are gtk4rt's `ToplevelOn*`. An image's `fit` and a URL source's `picture` are written by sets `gtk4.sngl` declares over gtk4rt; a source's `url` is what it says it shows, which a test reads and no widget takes, and a drawing's size is read off the drawing where it is painted, so neither has a set and the translator answers both with nothing. A window is gtk4rt's toplevel in both modes, its title and `visible` written by sets over gtk4rt; the inline-cgo scaffold, which has no runtime loop and makes its one window in BuildUI, gives that window the title the set stored through `gtk4rt.ToplevelTitleWindow`, so the title's C copy is gtk4rt's (`testdata/gtk4_declared_toplevel.txtar`). What the scaffold still refuses -- a second window, `@closed`, `visible` written while it runs -- it refuses for want of the loop, not of the calls. A flow of rich text is one label made by `gtk4rt.FlowNew` and written by its `markup` prop's set, `gtk4rt.LabelSetMarkup`; the translator still assembles that markup from the span tree, and calls the set with it wherever the label is written. A span is no widget and declares no protocol, so lowering puts nothing into the flow for it (`isNoWidget`, `testdata/gtk4_declared_flow.txtar`).

  A prop is written by the `#[gen.protocol(set)]` declgen writes for it, which lowering splices into every write of it (`design/nodes.md`). By default it is gtk4rt's: where `gtk4rt` wraps the setter GIR names (`rtSetterTable` -- a label's or a button's text, a check button's state, a box's spacing and orientation, an entry's text, an image's file) the set calls the wrapper as a `#[go.native]`, as the connect does, and otherwise `gtk4rt.SetString`, `SetBool`, `SetInt` or `SetFloat` with the property's GIR name, which GObject converts to the type its `GParamSpec` declares -- an enumeration's member reaches it as its value, through `SetInt`. gtk4rt copies a string into C itself, and on the cgo path the node is handed over as a `Handle` (`setThrough`). Under the `cgo` option it is GIR's setter as a `#[cnative]`, its receiver cast to the class or interface declaring it (`girSetter`), and where GTK ships no setter the preamble's `sngl_set_prop_*` by the property's GIR name, which GObject converts to the type the property's `GParamSpec` declares. A string is a `string` to the native, which `CMarshal` converts and `ReleaseTemps` frees -- an `option[string]` where GIR marks the setter's parameter nullable -- a number crosses as the create's do, a bool as `v ? 1 : 0` through `gboolean`, and an enumeration's member, which a program writes as its name, is a `match` over the names GIR lists to the member's value through the enum's cast, folded where the set is spliced; a name no arm holds is refused there (`TestEnumProp_RejectsUnknownMember`). The translator keeps `look`, a copy's and an instance root's writes, the props no widget takes (an image source's `url`, a drawing's and a canvas's size), and the refusals of a write no set answers: a prop GIR describes none of, a construct-only one, and one whose type no SNGL value produces (`testdata/gtk4_declared_set.txtar`). An entry's quiet write is `gtk4rt.EditableSetTextQuiet` declared as `setEntryText`, and `readWidgets` hands any gtk4rt native taking a widget the widget as a `Handle`. No golden flipped to cgo with the sets declared, and one handler closure in a `for` row (`testdata/indexed_trigger_nested.txtar`) now writes the label it used to drop: the translator answered that write only in a scope that knew the node's C type.

  **Which file a program gets.** Every build emits wrapped first -- gtk4rt calls over a `Handle`, no `import "C"` -- and re-emits as inline cgo when a `C.` is left (`emitIR`). With the declared protocol calling gtk4rt, what leaves one is the program's own: a canvas or a drawing image, whose paint is cairo `#[cnative]`s, and a `#[cnative]` it calls, a GIR action (`bar.pulse()`) among them. Of 254 gtk4 goldens, 223 record wrapped output and the 31 that do not do one of those. `gtk4(cgo=true)` is the opt-out: `declgen` writes the per-class `#[cnative]` protocol instead and the file is cgo whatever it renders, so every string handed to GTK is a `CMarshal` temp `ReleaseTemps` frees, which the interpreter's tracker follows under `--simulate gtk4`, where it runs the same protocol functions (`design/ownership.md`); by default the strings the generic calls take are gtk4rt's to copy and free. The option is the widget package's as `gir` is: it is in the `gtk4.widgets` entry's key, the `gtk4.cgo` setting the `gir:` scheme records and `LibraryState`.

  Wrapped mode was kept against retiring it with `wrapped.go` and the `rt*` tables on what it was written to save, measured on 2026-10-24 as a fresh `go build` of the generated program (go1.27.2, 12 cores, median of three; cold is an empty `GOCACHE`, warm the cache a build of the same program left, with one line of `model.go` changed):

  | Program                             | Path                   | Cold  | Warm  |
  |-------------------------------------|------------------------|-------|-------|
  | A label and a button that writes it | wrapped                | 13.9s | 0.85s |
  | The same                            | cgo                    | 16.1s | 3.1s  |
  | `examples/pokedex`                  | cgo, before the change | 19.4s | 6.0s  |
  | `examples/pokedex`                  | wrapped                | 13.7s | 1.6s  |

  The difference is cgo running over the gtk.h preamble, which wrapped mode pays once, in gtk4rt: 3.4s of pokedex's warm 6.2s was its `cgo run`. Pokedex was on the cgo path for 46 lines -- a progress bar's, a spinner's and a separator's create and sets, a tooltip, `sensitive`, a button's child -- which gtk4rt wrapped none of; the generic calls cover every class GIR describes, so a wrapped build no longer depends on what someone wrapped by hand. Retiring the mode would also have taken what only its scaffold has: `@run`, a second window, `@closed`, `visible` written while the program runs. It is the default protocol rather than a second one beside it, so there is one switch, the option, and not a check of each op; `rtCtorForCType`, which put gtk4rt's constructors over the declared create in wrapped mode, went with the change.

  A `style` is `lib/platform/gtk4/style.sngl`'s to translate: `lookOf` builds the `gtk4rt.Look` a primitive takes, and `gtk4rt`'s `look.go` applies it -- a width and a height a size request, a box's `alignItems` where it puts its children, the rest CSS on a provider of the widget's own -- and gives back what a later Look leaves unset. A size request is only the least a widget is, so a label is exactly its look's size by a custom layout that asks GtkLabel's own measure at that width and wraps its words, as html's do: a size request let a long name widen its card (`sngl_look_size_label`). A GtkLabel centers its words in its room, so `ui.text` sets `xalign` 0, starting a line at the left as html does, and a style's `textAlign` moves it (`cmd/sngl/testdata/style_gtk4_aligned_runs.txt`, `cmd/sngl/testdata/style_gtk4_rendered_runs.txt`). The look's rule is at application priority, so it outranks the theme's in every state: a button given a `background` was the same color hovered and pressed, and its rule now shades the background itself under `:hover` and `:active` with a translucent `currentColor` image over it, as libadwaita's buttons do (`pkg/go/gtk4rt/paint_test.go`, which paints the widget it asks about; gtk4rt's tests draw with GSK's cairo renderer, since GL under cage aborted in epoxy once a second window was shown). A provider reaches the nodes of its own widget and no other's, and a popover draws its body on its contents, a widget of its own, and its arrow on a node of the popover's: the rule naming `popover > contents` sat on the popover, so a popover's `background` painted neither. Its rule is on both widgets and names both nodes now, as the theme's does. A card is a GtkFrame, whose theme border GTK 4 draws on the frame's own node, so a look's border replaces it; a clickable card is that frame inside a frameless button carrying the look, and there the frame drew the theme's border inside the look's, so it is given `border-style: none` where the Style says anything of its border (`innerFrameLookOf`, `testdata/gtk4_card_border.txtar`).

  Of `flex`: a widget whose literal style flexes calls `gtk4rt.Flex`, which expands it along the axis of the box it lands in, read on `notify::parent` since a render slot builds its content before inserting it. Without it a `ui.scroll` was the few pixels its scrollbar needs. An expand on both axes would have been simpler, but GTK carries an expand up to the parent, so a flexing child of an hbox would have stretched the hbox down its column (`testdata/flex_after_slot.txtar`). A GtkBox splits its spare room evenly between the children that expand and packs them from the start, so a box whose look justifies, or whose growing children ask for unequal shares, is laid out by gtk4rt's own layout manager (`sngl_flex_measure`, `sngl_flex_allocate` in `look.go`): each child its minimum, then up to its natural size as GTK gives it, then the spare room by weight, and what no child takes placed as `justifyContent` says. A child's weight is its look's `flex`, else one share where it expands itself, a GIR widget given `hexpand`; an expand GTK carries up from something the child holds is none, since a CSS flex item grows by its own flex and never by what is inside it -- a scroll holding an expanding widget took a share beside the weighted children. The box is gtk4rt's to lay out where such a child sits beside a weighted one, as GTK's would give it a share; a box with no weight at all is left to GTK's. There a carried expand still took a share, a box holding a widget given `hexpand` taking its row's spare room, so a widget `gtk4rt.New` makes sets its own expand, false, and GTK carries none up through it: it grows by its own expand or a look's `flex`, as a CSS flex item does (`TestABoxGrowsNotForWhatItHolds`). A native is left alone, since a window allocates its child all of itself; the `cgo` option makes widgets with GIR's constructors, which carry expands as GTK does. GtkBox keeps its orientation in its layout manager, so a box gtk4rt lays out is asked its axis through the GtkBoxLayout it kept aside (`sngl_box_axis`): asked directly, it answered horizontal with a critical on stderr, and a column was laid out as a row. It gives the box GTK's `GtkBoxLayout` back when the box asks for neither. GtkBox also sets its orientation on its layout manager, so an `orientation` written on a box gtk4rt lays out reached a layout that is no `GtkBoxLayout` and was lost: `gtk4rt.OrientableSetOrientation` puts GTK's layout back for the turn, takes it again if the box still asks, and has the children's shares run along the new axis (`sngl_set_orientation`). Under the `cgo` option the set is GIR's setter and still meets it. The layout asks its children as GtkBoxLayout does -- of constant size where they all are, else as most of them trade one length for the other -- where it always said height for width (`sngl_flex_mode`). A box's spacing is then the layout's, and GtkBox's own setter would reach a layout that is not a `GtkBoxLayout`, so the overrides hand a box's spacing to its look (`boxLookOf`) and gtk4rt sets it (`pkg/go/gtk4rt/flex_test.go`, `cmd/sngl/testdata/style_gtk4_justified_runs.txt`). The box a component's instance holds its widgets in -- its several top-level nodes, or the `__root` a reactive slot renders into -- is no box the program wrote, so it is `gtk4rt.ContentsNew()`: it grows by the most any child growing in it asks, in the box it sits in, as CSS's `display: contents` makes its children that box's items (`sngl_contents_update`). A plain box held a growing child at its size, so the Pokédex's grid, a `flex=1` page whose component also renders a reactive slot, was cut off below its first row (`TestContentsGrowsByWhatItHolds`, `testdata/gtk4_instance_root_box.txtar`).

  A scroll lays its content out at its natural length along each axis its `direction` moves (`gtk4rt.ScrollSetDirection` sets the scrolled window's policies and the viewport's scroll policies), as CSS does, and at the viewport's size along one it does not, where what is wider than a vertical scroll is cut off at its edge (`GTK_POLICY_EXTERNAL`, its natural width still the content's, so a row gives it that where it has room); `GTK_POLICY_NEVER` asked for the content's whole width, so a vertical scroll was as wide as its content's minimum where html and android cut it off, and fynelayout's `ReachScroll` reports Fyne's least scroll, 32, across a vertical one for the same reason -- Fyne has no natural size, so a vertical scroll in a row without `flex` is that narrow there (`TestAVerticalScrollIsNotAsWideAsItsContent` in both); @reachEnd is read along x in a scroll moving sideways alone (`pkg/go/gtk4rt/reach_across_test.go`). GTK's default is the content's minimum, and a GtkPicture's minimum is nothing, so once the text in a scroll alone was taller than it every picture there was drawn at no height, a grid of cards none of whose pictures showed (`pkg/go/gtk4rt/scroll_test.go`). gtk4rt keys a picture by its widget's address, and a fetch arriving asks whether its own source still holds that address rather than whether any does: a page drawn again while its pictures were on their way frees the old ones, GTK gives the new ones the same memory, and a gallery's pictures landed under one another's labels (`pkg/go/gtk4rt/image_test.go`).

  Snapshot testing uses `gtk_widget_paintable` + `cairo` (CGo); gated behind `//go:build !js`.

  **gtk4 in C.** `c_emit.go` is a second emitter beside the Go one, over the same lowered tree, which `codegen/lang/c` renders: the program's state and widgets are the file's statics, and a component built at run time is a record (`c_record.go`) whose functions take it as `__self`. What gtk4rt is for Go, `lib/platform/gtk4/rt/` is for C, each call of a `gtk4rt` native mapped to its C in `native`, and one with none refused by name. Its files are written beside the program. The look (`look.c`), a window's keys (`keys.c`) and a calendar's and a drop-down's choice (`choose.c`) are the one copy both runtimes use, which `pkg/go/gtk4rt` includes; so none of them includes `sngl.h`, and a string crosses as `const char *`. A window and its application (`sngl_gtk.c`), a scroll, tabs, a window's menu and way back, and an image are C's own (`scroll.c`, `tabs.c`, `menu.c`, `image.c`), each holding its state on the widget as gtk4rt holds it in Go maps, and a box's append, insert and remove route to them as `BoxAppend` does. A file the program carries is `sngl_assets.c`, its bytes by the path the build gave it; a remote one is fetched through GIO, so it arrives where the host's GVfs fetches http. The flow's markup is built by the expression the Go emitter builds (`markupTrees.markupExpr`), and set again wherever a span's prop is written. A widget the file holds is held through a GLib weak pointer (`sngl_hold`), so it reads NULL once GTK let it go; and since GTK may hold a widget a while after its box let it go, a slot's render first lets go of each widget of the file's it makes (`forget`), as the Go emitter clears its fields. A test reaches one copy of a node a loop renders by its key, through the table `sngl_copy_put` keeps per id, read and fired alike: the render empties the table of each node it copies, a record's destroy takes its copies out, and a widget finalized leaves every table, so no table holds a stale pointer. A slot renders into a box: in a container of one child -- a card's frame, a button, a scroll -- the box is that child, made the first time (`sngl_slot_host`), as Go's `boxedSlotRenderCall` does; a record whose body renders a slot at its top makes its root a contents box first and puts the widgets written ahead of the slot into it (`rootRenders`). A slot's anchor is held weakly, and a record's is a field of its own, since each instance renders into a box of its own. The test agent's main fails the test running on any critical GLib logs (`cTestMain`): a widget misused is one GTK survives, so a test reading the program's state alone passed over an append into a frame and a tab read after the notebook freed it. `async.start` and `async.do` queue their work on the loop through `sngl_post` (`pkg/c/runtime/sngl.h`), which C writes for every platform since the C runtime has no thread of its own, and which gtk4's runtime defines as a GLib idle. A test that reaches a runtime instance's state, or holds the component it takes in anything but the component itself, is refused (`unreached`), since those are the record's and C names none of them.
- **win32** — classic Windows controls over a C runtime of its own (`lib/platform/win32/rt`: the window procedure, a box's layout and the message loop), linked in by the platform's `c.link`; `sngl:platform/win32/api` is the Win32 API, generated by `internal/cmd/win32gen` from win32json with MinGW's header spellings, and the runtime lays out every box itself (both in `design/win32.md`). The platform asks for placement (`design/nodes.md`), so every node op is a call of `win32.sngl`'s protocol functions and `codegen/platform/win32` writes only `main` and the manifest, whose `target windows/<arch>` line (the `arch` option, `amd64` or `386`) has the C build pick MinGW's compiler for it (`clang.ForTarget`); `sngl build` writes `app.exe`, and `sngl run` runs it under Wine off Windows (`clang.Launch`). C is its only language so far (`testdata/win32_c_counter.txtar`, `testdata/win32_c_386.txtar`, `cmd/sngl/testdata/c_win32_build.txt`). Its tests run in the C test agent under Wine, over TCP (`design/testing.md`), each trigger the platform's `#[gen.fires]` for the event (`design/nodes.md`). The runtime runs posted work (`sngl_post`) from a message to the window every control is parked in, which is how win32 grants `asyncPost`. It activates Common Controls 6 from a manifest it writes to a temporary file at start-up, since an activation context is made from a file or a resource only and a resource is a step in every language's build. It is per-monitor DPI aware where Windows has the calls for it, found at run time, and system aware where not: each length a look gives is a SNGL px, a 96th of an inch, scaled to the window's DPI where layout uses it, and a toplevel gives every control in it the fonts for its DPI as it lays out and on `WM_DPICHANGED`. `sngl snapshot` builds the program with an entry of its own (the `snapshot` option), which shows it, sizes the window it shows to the size asked for and writes the pixels `PrintWindow` draws, as the test agent's capture does (`sngl_win32_snapshot`); Go encodes the PNG (`codegen/platform/win32/snapshot.go`, recorded in `testdata/snapshot_runs`). It runs in the test agent's Wine prefix. A canvas is a window of the runtime's that GDI+ paints, double-buffered, placed through its protocol as any node is (`design/nodes.md`): `win32.sngl`'s shape overrides call a drawing context whose calls are cairo's (`sngl_win32_gfx`: a path built, then filled or stroked in the color, line and font last set, which save and restore keep), so they read as gtk4's. An arc is written as cubic segments of a quarter turn or less, as cairo's is: Wine's `GdipAddPathArc` ends one with a segment of no length, after which its stroke drops the rest of the figure (`TestSnapshotCanvas`). Text names CSS's generic families as GDI+'s, and falls back to its sans-serif where the system knows no family of the name. `canvasImage` and a `draw.image` source have no override yet, so a program drawing either is refused for win32 by the bodyless-component rule. A flow of rich text (`sngl:ui/markup`) is a runtime window that wraps and draws its spans' words in GDI's fonts, the cascade resolved as it walks them, a link drawn as one and opened as it is clicked (`design/markup.md`), each character drawn at the advance its piece was measured with, since Wine draws its fonts tighter than `GetTextExtentPoint32` says and every piece placed by its width ended in a gap; what a flow asks for across is no more than 240 px, since that is the least a window holding it is sized to, and a box down the page gives it its whole width anyway. A `markup.image` is its description in brackets, as on gtk4.
- **none** — no codegen and no Go package: `lib/platform/none` and `lib/language/none` are the whole target, registered by `codegen/declared.go` from the layout as a `DeclaredPlatform` and a `DeclaredLang`. The interpreter is the none language's and the none platform's: `sngl test` runs a program through `internal/interp/testrunner` on `none` alone (`testRunnerFor` in `cmd/sngl/test.go`, `codegen.GeneratesNothing`), and a platform with a generator given `--lang none` has no tests to run (`test_interpreter_none_only.txt`). `sngl run` drives an interpreted pair through `interprun` (`build.IsInterpreted`), which is also how fyne's worker host runs `--lang none` -- and the interpreter's claim on `sngl:ui/nav` is declared beside the registration.

## Key Internal Packages

- **`ir/`** — typed IR produced by the checker. `ir.Package`, `ir.Component`, `ir.NodeInst`, `ir.Expr`, `ir.Stmt`. Phases after the checker work from IR rather than re-reading the source, but IR is not AST-free: an operator is still an `ast.BinaryOp`/`ast.AssignOp`, and `ir.NodeInst` and `ir.VarDecl` keep the `ast.Stmt` they came from for positions and diagnostics. That is why `internal/lower`, `internal/optimize` and every platform import `ast`.

  The AST and the IR divide a literal between them: `ast.LiteralExpr.Raw` is
  the source spelling — a backslash and an `n` — and
  `ir.Literal.Value` is what it stands for (a newline). The formatter reprints
  the spelling verbatim, so the checker decodes on the way in
  (`ast.LiteralExpr.StringValue`) and `ir.Convert` re-spells on the way out
  (`ast.EscapeString`). Decoding in the lexer instead is what let `sngl fmt`
  rewrite `"a\nb"` with a raw newline in it.
- **`internal/parser/`** — lexer, recursive-descent parser, formatter for `.sngl` syntax
- **`internal/checker/`** — two-pass type checker (pass1: register declarations, pass2: validate expressions). Both passes run over a *package*: `CheckPackage` takes its documents together, so a type annotated in one file may name a type declared in a sibling, and `Check` is that function for a single document. One set of registrars serves every tier, and one checker checks every package: `loadStdlibPackage` runs the same `pass1`, then the same two declaration halves `pass2` runs -- `checkDeclarationBodies` (every func, component and var-handler body) and `finishDeclarations` (nested-func names, membership, `analyzeEffects` and the purity fixpoint, and the rules judged against it) -- with nothing between them. What `pass2` puts between them is what only a program has: tests, the package body, `output`, schemes, c links, and family inference (a library names its family). A `sngl:` package and a user package otherwise differ in which package a declaration lands in (`declPkg`) and in a few `inLibSource()` policies (internal imports, overrides resolved by the target machinery, a bodyless func answered per target), not in how a declaration is checked. A library loads part-way through a program's check on the same checker, so `enterDeclSet` puts the program's deferred work aside while the library's is done.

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
`[null]`, `{a=null}`, `context #who(null)` -- as an empty list is refused:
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
`empty[int]()`, `xs.map[string](f)`, `tagged[int](v=1)`, `Box[int]{v=1}`,
`context[option[User]] #who(null)`. A bracket after a name is a postfix index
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
- **`internal/optimize/`** — constant folding, dead code elimination with platform/language awareness. The optimizer unrolls no loop, for any target: a language target emits the loop and its own compiler decides whether to unroll one whose bounds it can see — three copies of a Compose `RadioButton` were what the loop is. A target whose view is markup (html, which withholds `viewStatements`) has nowhere to run one, and a **`Fold`** (`optimize.NewFold`, handed to a platform as `codegen.Fold` on `Request.Fold`) unrolls its loops after lowering, one document at a time as the platform decides them -- html's `documentsOf`: each is a clone of the lowered window with the loops around it bound for its iteration and its constant view loops unrolled, so a site of a thousand pages holds one page's expanded tree at a time (the docs site peaked at 9 GB holding all of them). A loop in a handler or other script stays a JS loop. A const only such a view loop reads is a build value rather than the page's, and shake keeps it on `ir.Package.BuildConsts`, where the Fold evaluates it and no backend declares it. A static unroll is bounded (`maxStaticUnroll`) and reports rather than writing a page nobody asked for. A read of a root-package list or map const stays a reference to the declaration (`sharedAggregateConsts`) and folds through it where the value is needed; it is copied only where it becomes storage the program may write (`foldOwned`), so every backend must declare its package consts. html's static mode writes such a const once to `assets/consts/` when it emits more than one page. A body the optimizer splices into its caller (`inlineComponentCall`) answers its emits with the call site's handlers, as the lowering's inliners do (`lower.SubstituteEvents`): left standing, a handler the call site wrote never ran, and an event it did not handle became one of the caller's own -- `emit("change", k)` in a build rooted at a component declaring none (`cmd/sngl/testdata/optimizer_splice_events_runs.txt`). Such a body's assignment is copied target and all (`stmtCloner`), since a shared target took the first splice's prop into the declaration and every later copy's write (`cmd/sngl/testdata/assign_target_in_spliced_handler_runs.txt`), and its target's index folds with the value (`foldTarget`), since `names["b/{slug}"]` spliced with a literal `slug` kept naming a parameter nothing declared any more (`cmd/sngl/testdata/assign_index_of_literal_prop_runs.txt`). The shake (`shakeUnused`) reads a component named as a type -- a node handle's, a test parameter's -- as its props' types alone (`componentType`): what instantiates a component walks its body, and walked through the type, an unread `#d` on an inlined `ui.datepicker` kept every gtk4 style helper the body calls, and html's `css`, with no call left to any of them (`testdata/gtk4_handle_type_shakes_body.txtar`).
- **`internal/lower/`** — capability-driven IR→IR transformation passes, running between optimizer and codegen. Each pass is gated by a `lower.Features` flag. Languages declare their native capabilities via `Capabilities() lower.Features`; platforms combine that with their own restrictions. Passes include: PropBindings, RefLoop, NoTernary, NoLambda, NoReactivity, etc. Several run always and are not capability-gated because they answer for every target: `ValueCopy` (a store of a struct, list or map -- an assignment, an initializer, a push or insert, a literal's element -- copies what it stores, and a function that modifies such a named parameter binds its own copy at entry while one that only reads it copies nothing, written out by each language from the value's type, since Go shares a slice's storage and JavaScript and Kotlin every object; `ir/valuecopy.go`, `testdata/value_copy.txtar`, `cmd/sngl/testdata/value_copy_runs.txt`), `RefParams` (a method's ambient `this` and a `ref[T]` parameter are passed by reference, copy-in and copy-out: a function writing one hands back what it wrote, in a record beside its own result where it has one, and each call assigns it to the place it passed, so `q.add(1)` is `q = add(q, 1)` -- a pointer would not reach Compose, which recomposes on a reassignment to a value that differs; the interpreter runs it in `Prepare`; `testdata/ref_params.txtar`, `cmd/sngl/testdata/ref_params_runs.txt`), `Effect` (an effect's `@update` and list change events, which every target reports the same way, android's `DisposableEffect` keeping only `@mount`/`@unmount`), `HandleParams` (a program's write of a node's two-way prop lands where the host's report does: through the `#id`, `bound.checked = false` writes the var `:checked` bound, and a call handing the `#id` to a function that writes one through the parameter, `details.open()`, is inlined so its writes are such writes -- a test's `c.b.reset()` too, the bound var, or the unbound prop's cell, read through the test's instance), `ImplicitState` (a two-way prop the call site left unbound, which is a cell of the instance), `DirectCalls` (a call through a name the inliner bound to a declared function -- a func-typed prop given `render=encode` -- becomes a call of that function, since every analysis following the call graph reads `Call.Func`, and an effect keyed on one was settled by no write), `RecordArgs` (an i18n call's struct of arguments, which every runtime takes as a string-keyed map; see *i18n*), `SpreadOnce` (a spread's computed operand, which every field read would otherwise evaluate again), `IndexedIter` (a two-variable loop over a pull sequence, which hands out no ordinal), `ReceiverParam` (the implicit `this` of a method on a generic built-in, which the checker keeps off the parameters for the inliner and which every call already passes first), `CallDefaults` (an omitted argument, whose default no emitted function declares), `StringBuilders` (gated, early: a builder on a target not claiming `stringBuilders` is the string it builds, each add a `+=`; see *A builder* in `design/stdlib.md`), `ForElse` (an imperative for-else, which no host loop expresses), `ViewForElse` (the same construct in a view body, which no platform emitter rendered), `BoundaryFailed` (a boundary's fallback slot, which no platform emitter rendered either), `CSE` (a pure call a statement makes twice), `HoistBodyTypes` (a body-local type whose name another body claims — a component body is not a function scope on any host, so Go and Kotlin need it as much as JavaScript does), `UnprovidedContext` (a context nothing provides, whose constant default is folded into every read — lowered as state instead it is a field nothing writes, and a platform override reading `markup.palette` handed each token a runtime value where a literal was there to be had), `ErrorScope` (a raise resolved against the render tree once each component is spliced where it is rendered) `ErrorCatch` (the catch block a handler body resolved to a boundary becomes, so the raise ends the handler), `NavigationValues` (a `nav.page` read as a value is its record whichever target shows it; see *Navigation*) and `Navigation` (the structure half, which on a target holding `navigation` lowers only the stacks in a surface other than the document). A nineteenth runs always and late: `BoundaryPassthrough`, which splices a boundary with no fallback into what it holds once every pass that reaches a handler through it has run -- a boundary's meaning does not turn on its `@error`, but one with no fallback has nothing left to say once each raise is a catch block, and spliced earlier a handler survived only as a catch block's alias, which no walk follows. `StampUsage` runs after it, so a boundary that only forwarded a raise declares no `ErrorEvent`; `ReservedNames` runs after that, last of all, renaming what every pass above declared (see *A target reserves names*), and its node-ID half `ReservedNodeIDs` right after `NoInlineComponents`. After it a catch block is the only route to the boundary's handler, so an edit codegen makes in every handler walks one (html's `walkThroughCatch`): its slot retargets missed it, and a fallback a runtime instance's mount raised into rendered at the wrong parent. `CSE` is statement-local and imperative-only on purpose — the temp it binds has to be a statement the target can hold, and a view body on `--lang none` cannot hold one. Entry point: `lower.Lower(pkg, caps, opts)`.
- **`internal/lsp/`** + **`internal/lspcore/`** — Language Server Protocol implementation (hover, completion, diagnostics, definition, references, semantic tokens). A file is checked beside the other `.sngl` files of its directory, as a build reads them, an open buffer standing in for its file; a sibling's diagnostics are its own, and every position-matching feature keeps to the file's (`lspcore.FileOf`), since the package holds all of theirs. **Definition, references and semantic tokens read one index** (`lspcore.BuildIndex`): every name the package writes and the declaration it names, keyed by the declaration's pointer, which one check shares with the library. It indexes the checked package only -- a lowered or cloned one holds copies that answer to nothing written. Most declarations record their keyword or a mark rather than their name, a select its dot, a loop variable or `#id` nothing, so the indexer finds the name in the source after them and keeps a position only where the text there is the name, which also drops what the checker synthesized (an elided `this`). A library declaration's definition is its file from `lib.FS`, written read-only under the user cache dir, which the LSP then declines to check (`navigation_fixture_test.go`, `testdata/lsp_definition/`). Semantic tokens carry what only a declaration knows -- a call that is a function, not a component -- and leave keywords, strings and comments to the editor's grammar, whose finer groups a token would cover.

## Runtime packages for generated code

SNGL ships per-target-language runtime packages under `pkg/<lang>/<name>/`. These contain Go/Kotlin/JS code that generated programs import. Examples:

- `pkg/go/i18n/` — Go runtime backing the `i18n` SNGL stdlib package (manifest loader, ICU formatter, date/number formatters wrapping `golang.org/x/text` and `github.com/goodsign/monday`).
- `pkg/js/i18n/` — JavaScript runtime: ICU template parser plus `Intl.NumberFormat`/`DateTimeFormat`/`PluralRules`. Manifest inlined as `globalThis.__SNGL_I18N_MANIFEST__` by the html platform.
- `pkg/c/runtime/` — C runtime every C program ships beside it (`sngl.h`, `sngl.c`): strings, the arena and the turn (`design/ownership.md`, *What the C target builds*), catch points, async lifetimes, and the test agent (`sngl_test.c`). What C leaves undefined the runtime answers as the other targets do: signed arithmetic wraps (`-fwrapv`), a division by zero raises (`sngl_div`), and `int(f)` of a float past an int's range is the nearest end and of NaN 0 (`sngl_float_int`), as Kotlin's `toLong` answers. `codegen/lang/c`'s `TestRun` builds each program again under AddressSanitizer and UBSan.
- `pkg/kotlin/i18n/` — Kotlin/Android runtime: ICU parser plus `android.icu.text.*`. Manifest loaded from `assets/i18n.manifest.json` via `I18n.init(context)` in `Application.onCreate` (currently injected into `MainActivity.onCreate` since the scaffold has no custom Application).

The `lib/` directory holds **SNGL stdlib declarations** (language-agnostic `.sngl` files embedded into the compiler). The `pkg/` directory holds **runtime implementations** (per-target-language packages emitted into generated code's import graph).

When adding a new stdlib package that needs runtime support:
1. Declare the SNGL surface in `lib/<name>/`, one directory per importable package.
2. For each target language that needs runtime support, create `pkg/<lang>/<name>/`.
3. The codegen for that language emits `import "duckfam.us/sngl/pkg/<lang>/<name>"` and translates stdlib calls to that package's API.

## AST

- **`ast/ast.go`** — top-level declarations and structural types: `Document`, `ComponentDecl`, `VisualNode`, `FuncDef`, `VarDecl`, `ConstDecl`, `StructDef`, `EnumDef`, `UnitDef`, `Param`, `Import`, `IfStmt`, `ForStmt`
- **`ast/expr.go`** — expression nodes and statements: `BinaryExpr`, `UnaryExpr`, `CallExpr`, `SelectExpr`, `IndexExpr`, `TernaryExpr`, `LiteralExpr`, `IdentExpr`, `ListExpr`, `StructExpr`, `LambdaExpr`, `InterpolationExpr`, plus `AssignStmt`, `EmitStmt`, `StmtBlock`, etc.
