# Roots, windows and hosts

**`sngl:builtin`'s `root` is the family a package body accepts**, and its
members are what a build writes out: the artifacts (`go.main`, `go.library`,
`c.main`, `android.app`, `html.site`) and the generic `ui.app`. No syntactic
rule names the construct. So a `node` or a window at the root of a file is the
ordinary tree-membership error, and an `if` or a `for` there still works
(neither is a node).

It is **ambient** because it describes every package rather than widgets:
`lib/builtin/root.sngl` declares it, importing `sngl:family` for the mark, which
`sngl:builtin` already reached through `sngl:build`, and nothing in
`sngl:family` needs the ambient scope. `ir.Convert` spells it bare, as it spells
every ambient name.

What membership does *not* replace is a directive's own rule: `cache.inputs`
and `c.link` are diverted in `registerRootVisualNode` and read once, before
anything runs, so one written anywhere but the root of a file is its own error
rather than a family question.

**The package body is checked file by file.** `checkPackageBody` gathers
every file's root statements, and enters each one's own file (`fileOf`) before
checking it: checked in whatever file scope pass1 ended on, `time.timer` at the
root of one file was undefined because the file sorted after it imported no
`time` (`cmd/sngl/testdata/package_body_reads_its_own_imports.txt`).

**A window is an ordinary component**. `lib/ui/window.sngl`
declares `ui.window` with no body and no mark, a member of `ui.surface`, and every
platform overrides it with a primitive of its own: a Toplevel on gtk4 and
fyne, a `Screen` on bubbletea and android, html's `Window` and `none`'s.
Nothing in the compiler names a window -- there is no `ir.Window`,
`pkg.Windows`, `ir.AllWindows` or `IsWindowNode`, no `#[builtin("window")]`,
and no window arm in the checker, the lowering, the optimizer, the
interpreter or a platform. What a window needed, each had a general answer
(one each): the `root` family to stand at the root of a file, the
node ops to be created and destroyed with the tree, the primitive's own
codegen for its children, a `boundary` for `@error`, a two-way prop and an
event for `visible` and `@closed`, and `nav.page` for everything html once
needed a window to be a destination for.

What used to need the separate construct is said generally instead. A window
written at the root of a file is a statement of `pkg.Body`, in the order
written, so a gtk4 or fyne window is attached to the application where it
stands rather than ahead of every root statement. A window inside a window is
an ordinary membership error, the window's rest slot taking `ui.node`.
A window's `open` and `close` are written outside the declaration's block,
`func window.open(w window) { w.visible = true }`, since a bodyless
declaration has no block to hold them; such a method reads the component only
through the receiver it is passed, and `passHandleParams` inlines a call handing
it a node's handle, so the write lands on the var `visible` bound or on the
instance's cell (`internal/lower/handle_params.go`). A window's `@error` is a
`boundary(@error(e) { error(e) })` around the content in each override, so it
always catches: a window whose call site handles no `@error` catches a raise
and drops it (`testdata/window_error_unhandled.sngl`).

**A one-way prop read off a component instance's `#id` folds to the
expression its call site gave**, which is what the prop says for as long as the
node is rendered -- `home.title` off a window is the case that needed it, a
Select left standing being a dangling reference once the inliner has spliced
the instance away. `evalCtx.nodeForHandle` finds the node; a primitive's props
are `passNodePropReads`' and a two-way prop is a cell, so neither folds here.
It is folded again against the context the *read* sits in rather than the one
the prop was written in. That is not a detail: `window #page(title=it.title)`
inside a `for` puts the loop variable in the prop, and a read of `page.title`
from the window's body sits where the unroll has already passed -- returned as
written it stayed `it.title`, named nothing, and the page rendered an empty
span with no diagnostic. Which makes a prop that reads itself,
`window #h(title = h.title)`, a fold that re-enters on the same prop forever,
so `evalCtx.foldingProp` holds the pairs in flight and leaves the select
standing on re-entry -- the state a prop with no answer already reached codegen
in. Keyed by node *and* prop, so two nodes naming each other terminate on the
second key rather than looping on the first.

**A node may not read its own `#id` in its own arguments**, and that is a
positioned checker error, a recursive declaration. Resolution passes over
the node's handle while its props are checked (`lookupValue`), so a name it
would shadow reads the outer binding or the enum member
(`ui.scroll #both(direction=both)`, which was "cannot use scroll as
ScrollDirection" naming neither), and one nothing else declares is the error
(`testdata/node_id_not_in_own_args.sngl`). It was asked after resolution, of
the props alone, so the type error came first. A handler runs once the node is
built and reads it (`checkbox #box(@change { seen = box.checked })`), as the
node's content does (Jonathan's call: not Go's func-literal rule).
The id names the instance the argument list is building, so `window #h(title = h.title)` asks the title for the title. A node that carries an id is held to
it — a window and an element-ref call (`text #t(value = t.value)`). A context's
default is held the same way, its name *being* its own declaration, so
`component var depth = depth` is the same error rather than an `undefined`
naming the context on the line declaring it. Outside its own
props an id shadows an outer `foo` as any declaration does, and beside a var
of the component it is a redeclaration (see design/nodes.md); inside them
`text #foo(value=foo)` beside a package's `foo` reads the package's.

What it does not cover is a cycle through *other* declarations, which is the
checker's cycle rule (`reportDeclarativeCycles`, `internal/checker/cycles.go`):
a declaration that reads itself however many hops round has no value to be
read, and it is refused at the read that leaves the declaration written first,
naming each read on the way round. The graph's vertices are consts, the
functions a const calls -- evaluated where the const is folded -- and each
node's props, an edge running from a prop to each `x.p` it reads through a
handle and to every prop of a handle it reads whole. A cycle of functions
alone is recursion and is left alone. So `const a int = a`, `const a = b`
beside `const b = a`, `window #a(title = b.title)` beside
`window #b(title = a.title)` and two canvas shapes reading each other's radius
are all positioned errors (`testdata/error_declarative_cycle.sngl`,
`cmd/sngl/testdata/const_reads_itself.txt`, `node_prop_read_cycle.txt`,
`window_prop_reads_itself.txt`). Each used to reach the build: the const fold
recursed until a guard left the initializer standing (a page rendering
nothing, silently, and before the guard a stack overflow with no position),
and the props were refused by the lowering or left standing by the fold --
an empty `<title>` on html, a name nothing declared on fyne. Those guards
(`evalCtx.foldingProp`, the const fold's, `passNodePropReads`') remain for IR
the checker did not see.

**A window owns no state**: it is a node, so what its body declares belongs
to its container — the package, or the component that renders it: the checker
leaves a window's `var` as an `*ir.LocalVar` statement in the body and
`passHoistState` moves it there, as it does a `var` in any block of a view
(below), and a `func` in a window body is registered on the container
directly.

**A `var` written in a block of a view is state of that block**, as a
component's `var` is state of the component, and nothing about a window
decides it. The checker leaves one written anywhere but a component's or the
package's own top level as an `*ir.LocalVar` where it was written, which no
target implements: bubbletea and gtk4 emitted a local of the render function
reset on every frame with the handler writing a name the Model lacks, and
android and html declared it nowhere. `passHoistState`
(`internal/lower/hoist_state.go`) answers by what the block is. Rendered once
-- a window's top level, a vbox outside any loop -- its vars join its owner
(the component, or the package) under their own names, renamed `<n>__block<k>`
only where the owner already has the name. Under a `for`, an `if` over state, a
page or a slot's population, the block becomes an instance of a component
synthesized for it, `__block_state<N>`, which the inliner builds per copy as it
does any component with state: what the block reads of the loop, a slot's
parameter or the owner's props arrives as a prop, and what it reads of the
owner's state as a two-way prop bound to it, so a write in a copy is the
owner's. A block calling a function of the component around it from such a
position is refused, since a copy cannot reach it. A provider's own body is
left to passContext, which splices it up and promotes its vars with the
provided value in scope for their initializers. The interpreter mounts a list
declaring a `var` in a scope of its own (`blockEnv`), cached by the list's path
as a component instance's is and evicted with it, and a handler's write in it
is carried back through every loop snapshot above (`Env.writeBack`).
`testdata/view_block_state.sngl` runs it on the interpreter and
`view_block_state.txtar` is the code on all six targets. A test reading a prop
over such a var reads it off that instance (`design/testing.md`).

That made a two-way prop written inside a component built at run time reach
codegen, which it never had: passPropBindings names the write-back event for
the prop it reports, and passInstanceEvents skipped an event whose name a
prop already had, so the emit came out as a call to `emit` nothing declares --
on gtk4, fyne and html alike. Such an event's func prop is `__on_<prop>`
(`testdata/two_way_prop_runtime_instance.txtar`). And a struct with no fields
-- the empty `meta` a nav record carries, `struct Empty {}` -- is a Kotlin
class with value equality rather than a data class, which needs a field.
`Timers` is **gone**, and with it
`ir.Timer`: the record held an interval, a gate and a tick body, and every one
of those is readable off the timer-primitive node -- the `interval` and
`enabled` props and the `@tick` handler -- so it carried nothing the tree did
not, while costing a field on three owners and a timer arm in nineteen walks.
`codegen.CollectTimers` reads them, folding the enclosing `if` conditions onto
the gate as the pass did. #243 is untouched by that: bubbletea still cannot
lower a timer to an effect -- Elm lets nothing outside `Update` touch the model,
and `Init()` needs a period and a body, which the closure an `@mount` hands over
cannot carry -- and it still reads `CommonAnalysis.Timers`, which still carries
both.

**A surface component is an ordinary component**, and its state reaches a
backend the way every other component's does: something instantiates it,
`passNoInlineComponents` splices the body into the body that wrote the
instantiation, and the splice renames what the component declared per
instantiation. `component main ui.surface { var hits = 0; ui.window … }` with
`main()` in a host emits `hits__inst0`; `testdata/root_component_state.txtar`
is that on four targets.

**So a surface component nobody instantiates renders nothing**, and that is a
rule rather than an oversight. A program made of nothing but one is refused by
`internal/build.Emit`, which asks `ir.Package.IsProgram`: whether the package
body holds a root, not whether any body renders. Asked the other way, a file
carrying a spare component of windows built, and fyne and bubbletea then met a
window in the middle of a component method and panicked.

The alternative was a lowering pass that scanned `pkg.Components` for the
family, lifted the windows out of it and hoisted the vars and funcs
somewhere they would be emitted — the package, after #215 found that leaving
them on the emptied shell reached no backend at all. It had to strip the
receiver as it went, a component-body `func` being a method and a package-level
one not; the inliner does the same, in `dropReceiver`, because a clone hoisted
into a window or into the package body is no longer a method of anything and
route mode skips anything that still carries a receiver
(`s.Keep__inst0(…)` against a file declaring nothing of the name).

**Several windows each get it, and the platform says what that means.** One
surface component rendering two windows is spliced once, so both read the one
cell: a target whose windows are one process shares it — bubbletea, fyne and
gtk4 each put it in one Model, and html too, the second window being a
`<dialog>` in the first one's document -- and a target whose pages are
separate documents copies it, html writing its own `state` into each page of
a stack. That divergence is the point
rather than a gap: two pages *are* two states and one process *is* one, and
forcing either way round in the lowering would be the language overriding the
platform it compiled to. The author picks a target knowing it. Shared top-level
state is mainly a performance tool, not the default way to write an
application — a declaration belongs in the window that uses it unless there is
a reason it does not.

Two things that follow. **One Model, one cell:** the shared pointer reaches a
Model through two owners, so `CodegenCtx.ModelState` dedupes by the `*ir.Var`
— emitted per owner instead, the Go targets declared `hits int` twice and did
not compile. And **reading it needs a scope**, which is the package body's:
`CodegenCtx.ScopedExprCtx` scopes a single Model to the harness root where a
harness isolated one, and to the package body (`ExprCtx.App`) otherwise.
Without a scope every such read rendered as a bare identifier the emitted Go
never declared.

`testdata/root_component_state_two_windows.txtar` is the fixture, and it is
where the per-platform table is written down.

**A program writes a root**, checked by `internal/build.Emit` rather than by
the checker: `component c { … }` on its own is a perfectly good thing to
type-check, and it is only as something to *run* that it has nothing to show.
What a root's host holds need not be a window: a surface component's instance
and a generated family's host count, so a status bar with no window builds
(`cmd/sngl/testdata/program_without_window.txt`). **`component main` carries
no convention**: `CodegenCtx.RootDecl()` answers only for a harness that has
cleared the package body on purpose (the test launcher isolating a component),
and a `main` in an ordinary program is an ordinary component. Nothing else asks
for the name either, and each place that did was a behavior: the interpreter
mounted a `main` instead of the windows (`BuildProgramEnv` mounts the program
now), a directory of files each declaring one was read as a corpus of programs
rather than a package, a library declaring one could not be imported, and route
mode gave a `window #main` the index's `/` beside the first window's
(`route_window_named_main.txtar`). Route mode and html ask
`ir.Package.RootDecl()` for a harness root. Which destination a build opens at
is a stack's question -- the page at `/`, or its first.

A built-in is identified by its mark, and a kind classifies *one* declaration:
type identity is per-declaration, so two structs sharing a mark would be two
incompatible types (the checker rejects a duplicated node mark).

**A build's options are props.** An artifact and its host carry their own as
const props (`go.main(goVersion=…)`, `html.server(listen=…)`), and the record
a build reads, `ir.Output.Options`, is those written values over the schema
of four declarations (`outputOptions`): the artifact, the host, the
language's node (`go.language`) and the platform's (`html.platform`), the
last two found off their packages by tier and `#[gen.name]`
(`checker.targetNode`). So an option an artifact does not spell still has its
declared type and default, and `--opt` is checked against the same record. An
option no artifact declares is one its target does not take: `maps` is
`go.main`'s and `html.site`'s, not `c.main`'s. Every value must satisfy
`ir.IsConst`, the test `const(…)` uses: a root is read once, before the
program runs, so a `var` read would compile to a snapshot of whatever it held
first, while a `const func` call is a build-time value and passes. No walk
says so: the props are `const`, so it is the general const-argument rule (see
*The const prefix*; `testdata/error_artifact_reactive_option.sngl`).

**A host may declare `@run`, which wraps the process start** --
`gtk4.app(@run(args, run) { … })`. A handler is not a value, so the const rule
does not reach it, and its body is program code.
The event is what says a platform supports it: gtk4, fyne and win32 declare it, and
on html or android it is an event the host does not declare. The build
(`internal/build/run.go`) makes the handler a function of the program's,
`ir.Package.Run`, so every lowering pass reads it as it reads any other --
a handler reached only through `ir.Output` is in no body. Each host's `main`
builds the tree first, its first settle included, so a write in the handler
updates widgets that exist; then calls the function with the command line and
a `run` that presents the window and runs the loop. A handler that never calls
it gets the loop with no window presented (`RunWindows(false)` in
`fynelayout`, the platform's `_run` with the hold in place on gtk4), which is how a
status bar launched by i3 starts.
The application tears down before `run` returns, and a second `run` is
refused (design/ownership.md, *The application ends before the process
does*; `golang.EmitAppStart` writes both hosts' part of `main`).
`golang.ModelCallee` spells the call, since a handler that touches no state is
emitted free.
`testdata/platform_run_handler.txtar` is the code and
`testdata/platform_run_handler_runs.txtar` runs it. win32's C `main` is its
generator's (`appMain`): the runtime holds what the build attaches hidden,
telling each window's `visible` so, until the handler's `run` presents it,
and a loop started with nothing shown ends only as the program quits
(`testdata/win32_c_run_handler_runs.txtar`). gtk4's entries, C's and
Go's, are win32's over GTK (`codegen/platform/gtk4`'s `appMain` and
`goRunMain`), which call the platform's `#[gen.entry]` SNGL: `_init` makes
GTK ready, `sngl_init` sets the program's state and the platform's vars,
`_hold` holds the windows and the tree is built before the loop, the windows
attached with no GtkWindow made yet; the loop `_run` starts makes each one,
and a hold still in place as it does reports each window's `visible` false,
which `run`'s `_present` lifts first. The hold follows `sngl_init`, which
would set it false again. `gtk4.quit()` ends the loop
(`testdata/gtk4_run_handler_runs.txtar`).

**A window's `@key` on gtk4 takes nothing.** A key controller on the
window hears the key (gtk4.sngl's `_keysHear`, installed only where a `@key` is held), but C hands a callback no
function to call, so the Toplevel's `@key` passes no `stop`: the override
reads the key the package holds in a var while its handler runs
(`_rtKeyHeard`, `_rtKeyHeld`) and hands the program's handler a stop that is
the platform's (`_rtKeyStop`), which also calls a test's own. A test presses
a key through `_rtToplevelKey` (`cmd/sngl/testdata/gtk4_test_runs.txt`,
`keys.sngl`).

**A build's body is the application's view, and a window is a component.**
Every node at the root of a build's body (what its host holds) is `lower.AppendChild(__app, n)`
(`ir.AppParent`, written by passDeclarative), and a render slot there is
handed the application as its parent; what attaching to it means is each
platform translator's answer. On fyne `ui.window` is overridden by the
platform's `Toplevel` primitive (`title`, `visible`, `@closed`, a rest slot
of `ui.node`), and attaching a Toplevel creates its window: `fynelayout.App`
is what a slot is handed, and the box calls a slot makes (`InsertBefore`,
`Remove`, `SlotAnchor`) answer for the application when handed it. A
Toplevel's handle is the box its content is appended to, so a child and a slot
inside a window are ordinary box operations. BuildUI -- what a test and a
snapshot take -- shows the first Toplevel's content; `main` builds the tree,
its first settle included, and runs `RunWindows(show)`. A placed platform's
attach and detach are its `#[gen.protocol(attach)]` and `detach`.

**A test whose root component holds a window shows that window too.** A test
build roots at a component, not the package body, so the window is a node of
it rather than an application child; BuildUI used to append its box to a box
of the harness's own, in a window of its own -- on gtk4 a bare title bar over
content given no height, and on fyne nothing, a Toplevel being no container
fyne draws (#299). Now fyne's BuildUI returns the first Toplevel's
`Container` among the root's nodes, as an application root does.
`cmd/sngl/testdata/test_root_window_snapshot_runs.txt`.

On gtk4, placed, a root component renders its windows into the
container `#[gen.protocol(contents)]` makes (`Contents`), as it renders any
nodes at its top. A window is no child of a box: the runtime's
`_rtBoxAppend` and `_rtBoxInsertBefore` attach a toplevel they are
handed to the application, and the box keeps it, so the box's own attach --
a test's, or the package body's -- shows its windows in no wrapper, and its
remove and detach take them off screen. A snapshot draws the first window
attached (`cmd/sngl/testdata/gtk4_test_runs.txt`,
`windows.sngl`): the window itself, its header bar and all, made then where a
test's build attached it with no application to show it; a test's component
alone is drawn as a window's whole content. Each test starts with the last
one's windows taken down (the platform's `_reset`, the reset a platform hands
`WriteTests`): left attached, the second test's snapshot drew the first's
window.

What makes that reach the two platforms is generic: `ui.window` is an ordinary
component, composed through its override like any other, and a builtin node
whose declaration the target overrides is composed the same way
(`composeOverriddenBuiltins` in `internal/lower/platform_extension.go`, which
repoints each node at a per-build copy of the declaration with the mark off,
since library IR is shared between builds) -- sngl:ui/nav's stack and page on
html.

**html writes its document from a Window and shows every other as a
`<dialog>`**. html overrides `ui.window` once,
with `Window(title, favicon, visible=visible, @closed { closed() }) { boundary(@error(e) { error(e) }) { content } }`, around its
`#[gen.renders(surface)] #[intrinsic("html:window")] component Window(…) root`.
The mark is what says the primitive's nodes are surfaces (`ir.IsSurface`,
`ir.RenderedSurface`), and it is read twice. After inlining,
html's `documentsOf` writes its documents from the first Window that no `if`
over state and no `for` can take away (`documentSurface`), and writes what the
package body renders around it (`bodyAround`: nodes and render-slot calls)
into every document -- each page's, in static and route mode, and a
harness's -- so a dialog is the application's and not a page's, with a `state`
per document as each page has. Before inlining, `findSurfaces`
(`internal/lower/surfaces.go`) finds which `ui.window` will be that document,
a node being a surface when the primitive its component renders is one
(`ir.RenderedPrimitive`): a `nav.stack` in any other surface navigates in
place, so passNavigationHrefs leaves it alone, the composition leaves its nav
nodes the builtins they are, and passNavigation -- which runs on every target,
and on one holding `navigation` lowers nothing unless the package has
surfaces -- lowers exactly those. A program whose every window may be absent
has no document and is refused at its first (`window_dialog_refused.txt`).

The emitter answers a Window that is not the document, as gtk4's codegen
answers a Toplevel (`renderDialog`): a `<dialog>` with the title in its
`aria-label` and a header holding the title and a close button, which is a
window manager's close -- the `visible` write-back with false, then `@closed`
-- and the only thing that fires `@closed`: a close the program makes runs
nothing, as on gtk4. `visible` is the dialog's `open` property
(`domPropForProp`), written by the init and by the patches reactivity put in
every handler that writes it. One built at run time -- a window under an `if`
over state -- is `_snglDialog()`, whose close button runs the `__onVisible`
and `__onClosed` the attach ops assign, in that order whichever was attached
first. The document's own `visible` and `@closed` do nothing, since a page
cannot leave the screen and is told of no close, and its writes through its
`#id` are dropped (`respellWindowWrites`); its `open` and `close` write the
var `visible` bound or its cell as on every target. The lowering knows none of
that: the document's unbound `visible` is a cell like any window's, which the
page's `state` carries and nothing reads. A page's reset strips a
dialog's margin and padding, so a page holding one gives them back.
`testdata/window_several.txtar`, `window_visible.txtar`,
`window_under_if.txtar`, `window_dialog_pages.txtar` (static and route) and
`window_dialog_nav.txtar` are the code, and
`cmd/sngl/testdata/window_dialog_runs.txt` runs it in Chromium, on fyne, gtk4
and the interpreter.

A test may now take a root component and reach its windows. The interpreter
mounts a window as a node of its component, so its `#id` holds the cell
behind `visible`, and a method called through a node's handle runs in the
instance's scope. A test's `c.box.checked` -- a select of the handle through
the instance -- is repointed at the cell as `box.checked` is
(`handleThrough`), and the JS and Go test emitters spell the root
component's vars as the instance's state.

**bubbletea and android show one window, and a `Screen` is it.** Each
overrides `ui.window` with `Screen(visible=visible, …) { content(params) }`: a
hidden screen draws nothing, while what it holds stays mounted -- its timers
tick and its effects stay -- since hiding is not destroying. Both re-render
the whole view from state, so a window under `if details` is an ordinary
conditional and needs no slot. The view is the package body (`viewStmts`), and `codegen.SoleScreen`
finds the Screen in it and the conditions it is drawn under, following a
component built at run time into its body -- which is where android's window
under a reactive `if` lands, the implicit-state wrapper being a `remember`ing
composable there. A second window is refused at the second, one in the other
branch of an `if` and one under a `for` included; both targets used to take
`wins[0]` and drop the rest without a word
(`cmd/sngl/testdata/window_second_refused.txt`). On bubbletea the close is
ctrl+c: it runs the Screen's `@closed`, which the override answers with
`visible = false` and then the window's own handler, and the program quits
(`tea.Quit`) when the conditions say the window is off screen after it
(`Screen.Shown`: the conditions and the Screen's own `visible`). On android
the system back at the root closes nothing: android's application is the
process, whose state outlives the activity, so the back sends the app to the
background (`moveTaskToBack`, as Android 12 and later do for a launcher
activity) and reopening it shows what was there
(`testdata/android_back_last_screen.txtar`). Closing the window was the
default once, and with the state the process's, the `visible = false` it
wrote outlived the activity and reopened the app onto nothing. The program
closes the window, which finishes the activity; one that starts over a
window closed that way opens it, so reopening the app shows it
(`testdata/android_window_closed_by_program.txtar`). An activity another
app's task launched is not its task's root, and the back finishes it, as
before. `testdata/window_screen.txtar` and
`window_under_if_screen.txtar` are the code, and
`codegen/platform/bubbletea/window_close_run_test.go` drives ctrl+c through
Update and ticks a hidden window's timer. The fixture harnesses compile every
multi-window fixture in `testdata/` for these two as well, and skip one on
`codegen.OneWindowError` rather than fail it.

Two gaps composing the window there exposed are general. A library component
with no state of its own in a reactive position is spliced rather than
elected a runtime instance, since nothing emits a library body as one:
`ui.window` has methods, so passInlinePure leaves it to passNoInlineComponents,
and on bubbletea the implicit-state wrapper around it is spliced per copy,
leaving the window under the `if` with no declaration any backend writes. And
`ir.NodeInst.Site` is the node a program wrote where an override's body was
substituted for it (`ir.AttachNodeSite`, in both inliners, and in expandCall
for a library body), since the node's own AST is then the platform
package's; `ir.NodePos` reads it, and the second-window refusal is the first
diagnostic that needed it.

One divergence stays: bubbletea keeps no state of an instance's own, so the
`visible` cell of a window under `if details` is spliced into the Model and
survives the condition turning false, where every other target starts it
again.

**A window under an `if details` is a node in a render slot**: created with
the slot, destroyed with it, content and effects included. The slot's body is
lifted into a component built at run time (liftSlotBodies), so what the window
renders is an instance, and an instance's teardown destroys the instances its
own build made (`destroyBuiltInstances`) -- without that an effect in a
component the window rendered stayed mounted after the window was gone.
Nothing survives the condition turning false; hiding without destroying is
`visible`. `testdata/window_under_if.txtar` is the code and
`testdata/window_under_if_runs.txtar` runs it, including a counter
that starts again at zero the second time.

**`visible` is a two-way prop of `ui.window`, and `open`/`close` assign it.**
They are ordinary methods in the window's body (`func open() { visible = true }`), so `details.open()` writes the caller's var where `visible=&shown`
bound one and the window's own cell (passImplicitState) where nothing did; a
read `details.visible` names the same. A method called through a component's
`#id` is repointed at the clone the inliner made where it spliced the node
(`repointHandleCalls`, beside resolveHandleVarReads) -- before, `p.open()` came out
as `m.p.open()` and the method was shaken away. One no splice answered is
refused (`refuseUnsplicedHandleCalls`) once the components nothing renders are
dropped, since a test build rooted at one component leaves its siblings'
calls emitted nowhere
(`cmd/sngl/testdata/test_root_sibling_handle_call_runs.txt`) -- and the inliner now
substitutes a component's events into its hoisted methods too, which is how a
method's write of a bound prop reaches the caller. The override binds the prop
through (`Toplevel(visible=visible)`), which works because passPropBindings
also lowers the bindings of every library body the program renders. Every handle a component's body declares, other than the
one its call site carried onto it and one a component outside reads, is the
copy's own in each splice (`handlesReadAbroad`), as its state is: shared, a
read or a call in one copy could not say which copy's node it meant -- gtk4's
input asking its own entry for its text failed every component that rendered
an input twice -- and a test reaches the copy's through the splice's nodes,
never its vars (`recordInstance`). A clone is recorded with
the owner it was hoisted onto, and so is the copy a later splice makes of
it, where a component built at run time spliced the node into its own body
and is spliced whole elsewhere too: a call is pointed at the clone in its
own owner, and one a splice copied at that splice's own copy
(`pointSpliceCalls`). Each was the Pokédex's retries, an openapi adapter's
`refresh` calling its query's
(`cmd/sngl/testdata/handle_call_in_spliced_copies_runs.txt`). A node
passImplicitState moved into a wrapper is the body's still: the node standing
for the wrapper carries the handle (`ir.NodeInst.Wraps`), a splice of the body
copies it there, the wrapper's splice gives its node that copy, and the
wrapper's methods are its node's (`nodeMethods`). Read abroad, it was shared,
and bubbletea refused a query's `refresh` called by a card under a `for`
unless the card bound `pending` and `failure` too (that script's
`unbound.sngl`).

The host reports a window manager's close as `visible = false` and then fires
`@closed` -- renamed from `@close`, which clashed with the `close` method --
and the tree decides what exists: a handler writing `details = false`
destroys the window, one calling `open()` keeps it on screen. A close that
leaves no window on screen ends the program, unless it started with none; a
start with none on screen reports every window hidden, which is what makes a
later `open()` a change. Each setter ignores the value the window
already has, since the binding's write-back sets it again. gtk4 holds the
application (`g_application_hold`) and fyne keeps a window it never shows,
because both would otherwise end when the last window goes. On gtk4 `WAYLAND_DEBUG` is how a fixture tells a window
reached the screen (`testdata/window_open_runs.txtar`,
`window_several_runs.txtar`, `window_visible_runs.txtar`).

**A window draws a bar where it has a way back or a menu, and only then.**
`ui.window`'s `canGoBack` and `@back` are an up arrow and the system's back,
and its `menu` slot is the window's menu, each top-level entry holding its
submenu. A window whose call site binds no `canGoBack` -- the literal
`false`, its default -- and populates no menu draws as it did, so no program
written before moved (Jonathan's call): an empty slot is the empty list,
whose loop the inliners drop and whose length they read as its count
(`dropEmptyLoops`), settling an `if` its literals decide; and
passImplicitState hands an empty list straight to the window rather than
making it its wrapper's prop. Each target:

- android's Screen wraps the content in appbar.kt's `SnglAppBar`, a Material3
  Scaffold whose TopAppBar holds the favicon or the launcher icon, the title,
  the up arrow and one `SnglMenuAction` per top-level entry, opening a
  DropdownMenu of `SnglMenuEntry`s; a second BackHandler, added after the
  content and so asked first, runs `@back` while `canGoBack` holds, ahead of a
  NavHost's pop and of the close. Decided in the Screen's codegen, which sees
  the literal, as a node's `if` around the content could not: content is
  inserted once.
- gtk4 and fyne keep the entries as hidden nodes among the window's content
  (gtk4.sngl's `MenuEntry`, `_menuApply`, and fynelayout's), which a render
  slot inserts and removes like any node; the box's append, insert and remove
  (gtk4.sngl's `_rtBoxAppend` and its kin, fyne's `InsertBefore` and `Remove`) tell the
  window, which builds a GMenu behind a header bar's menu button, or fyne's
  main menu. A `ui.menuGroup` is an entry marked `group`, a GMenu section
  showing its label or fyne's separators around it. A gtk4 menu of one
  top-level entry holding entries is that entry, as android's ⋮ is: the
  button opens its entries rather than a submenu of them, which drew Cog
  Feed's whole menu behind a single "Menu" row. A `Back` node under `if canGoBack` is the way back: gtk4 puts its
  button in the header bar where the window has one -- made as the window is,
  since GTK warns setting a title bar on a realized window -- and over the
  content where it has none, as fyne does.
- html draws a `<header>` with the title, the menu as `ui.menubar` (a
  `<details>` per top-level entry) and an up arrow in a `sngl-back`, which
  keeps a history entry while it is there: the browser's back pops it and the
  element dispatches `back`; the arrow goes back through the history too.
- bubbletea draws a bold title line, `‹` before it while it can go back, and
  esc runs `@back`; a terminal has no place for a menu, so it draws none.

The menu is a population of the window's slot, drawn as nodes, and never
handed a primitive as a list of records. testdata/window_menu.txtar,
testdata/nav_can_go_back.txtar, cmd/sngl/testdata/window_app_bar_runs.txt.
A test picks an entry by pressing what the window drew for it, and reads one
as the entry its call site wrote rather than the menu rebuilt in the test:
nodes.md's *A menu entry is picked*.
A prop holding a record whose handler writes what the prop reads once put
the updater inside the handler it updated, and the lowering looped
(`MatchLate` overflowed); passReactivity now writes such a prop's update
once, as a function of its owner the handler calls (`propSetter`;
testdata/record_handler_prop.txtar,
cmd/sngl/testdata/record_handler_prop_runs.txt).

**An artifact is a node of the package body, and a build's body is what its
host holds.** `go.main #desktop { gtk4.app { Counter() } }` is checked as
the component tree it is -- `main` a member of `root` whose slot takes
`build.program`, `app` a member of that whose slot takes `ui.surface` -- so
the nesting rules are slot types and nothing names the construct. Which
target each is built by is its `#[gen.name]`, the mark a target's node
carries: on a `root` member it names the language, on a `build.program`
member the platform, and on a root whose slot takes surfaces the platform,
with `language=` beside it (`android.app`, `html.site`).
`collectArtifacts` (`internal/checker/output.go`) projects each into an
`ir.Output`, with `Name` the `#id`, `Node` and
`Host` the two nodes, and the options record the language's and platform's
own schemas under the props the two nodes wrote. The artifact stays in
`pkg.Body`, which is how every walk over the checked package reaches what a
host holds; `ir.BuildBody` is what a build renders -- the host's children
for an artifact (`ir.BuildOfOutput`), and the body less every artifact for a
build naming no root -- and reach starts from the
same statements, so one artifact's build copies nothing another's renders.
The build's own copy of an output drops the two nodes. `build.Target.Output`
carries the choice and `build.SelectTargets` is `--target`.

**What android's manifest says of the activity is the artifact's options, and
what the host tells the activity is state a scoped slot hands the content.**
`supportsPictureInPicture`, `configChanges` and `launchMode` are each
activity's own, arguments of its `#[android.component(activity, …)]` mark, and
`exported` with them (said, or true where the activity has an intent filter);
the manifest lists every activity so. The options of the same names on
`android.app` and on `platform` (so `--opt` reaches them) are the launcher's
defaults: every launcher activity takes android.app's defaults where its mark
left them unset, and each is written only where set
(`android_activity_manifest.txt`, `own.sngl`). A mark's
`supportsPictureInPicture=false` counts as unset, so it cannot override
`android.app`'s `true`. The
other direction -- the host calling `onPictureInPictureModeChanged` -- is not
an option and not a native a program writes: `android.pictureInPicture` holds
the value, overrides the method with `#[kt.override]` to hear it, and hands it
to `component content(pictureInPictureMode) { … }`, so what is shown in
picture-in-picture is decided in sngl and only the host's method is android's
(`testdata/android_activity_slot.txtar`). It holds state, so it does not say
`const`: a target package's component that does not is a body like a
program's, kept a component where it holds state, and only one that says
const is held to the strict inline (`TestTargetPackageComponentsAreConst`).
It is a node in the window, not part of the activity below, because a test
composes the window and never the activity: folded into the activity, the
slot would be out of every test's reach. It was `android.activity` until the
activity itself took the name.

**`softInput` is not built, and the launcher icon is declined, not
half-built.** Ruling: `android:windowSoftInputMode` is no option and no mark
argument. The window is edge to edge, and whether the keyboard then covers a focused
field is unknown until a device shows it (a field at the bottom of the
window); the Ruling builds it only if one does, and goal 3 is otherwise met
by that finding. Then it is one more
per-activity setting shaped as `launchMode` is (a mark argument, `android.app`'s
default for the launcher). `cleartext` is the other new `<application>`
attribute, a `Build` column like `class` and `theme`. An `icon` or
`iconMonochrome` that cannot be read or drawn declines the build naming its
file, as does an `iconMonochrome` with no SVG `icon`: the drawables the
manifest names would dangle and aapt fail late, far from the path written
(`TestAnIconThatCannotBeUsedDeclines`). A themed icon is the `iconMonochrome`
SVG where set, else the icon's own foreground tinted
(`TestAdaptiveIconHasAMonochromeLayer`).

**The app's Activity is a component of `sngl:platform/android`, and Go writes
none.** `activity` is marked `#[android.component(activity)]`, binds
`#[kt.self("MainActivity")] var self`, and is everything the scaffold's
MainActivity was: its `onCreate` func draws edge to edge and ensures the
process is started (`edgeToEdge`, `startProcess`, natives a program's own
activity calls too), and its body is `host(self) { theme { surfaces } }`, `theme` a
`#[kt.native]` component over the generated `AppTheme` (its module
`.ui.theme.AppTheme`, a leading dot being the app's package,
`KtIRContext.Package`, which every context derived from one keeps, so
`edgeToEdge`'s `barStyle`, a func over the generated `appBarStyle`, resolves
it too). `ui.app`'s override is
`app(…) { application() activity { ui.window(…) { content } } }`, the
application below. A program writing
`android.app #id(…) { … }` gets the same activity around what it holds unless
an activity of the
program's own is rendered anywhere in it (`android_host_activity.txtar`), which then
writes what the lib's does as it chooses. The lib's `activity` carries
`#[android.launcher]`; a program's own does not unless it says so, and an activity
with neither that mark nor a MAIN/LAUNCHER `#[android.intentFilter]` is no
launcher, so `sngl run` and a snapshot decline an app with none
(`launchComponent`). That cannot be said in `app`'s
declaration -- a root's body is never rendered, `ir.BuildBody` taking what its
host holds -- so the checker says it, once, as it collects the artifact
(`holdInActivity`): it finds the activity in the host's own package by its
mark and puts what the host holds inside it, before the analyses and the
family check read the body. The two are then the same program to every phase
after the check (`cmd/sngl/testdata/android_default_activity.txt`). "Anywhere"
is through what the host's nodes hold and the bodies of the components they
render (`holdsActivity`): looking at the host's own children only added the
library's around a program activity written inside a component of the
program's, two classes named MainActivity. One under an `if` or a `for`
counts, so the build declines it for being conditional rather than adding
the library's.

`ui.app` does not yield that way. Its override writes the library's activity
around its window, and a program's own activity rendered in a `ui.app` is in
that window, where it can hold nothing an activity holds; the build finds it
in the library's view and declines, naming both, the inner first
(`hostClasses`, `cmd/sngl/testdata/android_two_activities.txt`). The two ways
an app gets its activity are otherwise one program: a component reading
`android.host` is generated the same under each, byte for byte
(`cmd/sngl/testdata/android_host_read.txt`), which the slot table had to learn
for `ui.app` (`design/language.md`, Contexts).

An `android.app` shows as many activities as its slot holds side by side,
each a class and a composable of its own (`testdata/android_two_activities.txtar`).
A surface beside a program's activity, holding none, is in no activity, and
the checker says to write it inside one (`holdInActivity`). The lowering
splices each activity like any class component, and marks the roots of its
spliced body with the activity's class (`ir.ActivityRoot`), so android cuts
the body into one view per activity by `ir.ActivityOf` (`activityViews`). A
build reaching fewer than two has one view, the whole body, as before. With
more, a root effect of no activity is above every window, where the process
starts, and anything else of none is declined, nothing dropped (a component
with no view, one holding only a `#[kt.override]` func, leaves no statement
behind). Within a
view, a native composable of the surface family holds surfaces, so it stands
outside the window: those nodes are the activity's own (`activityContent`),
and what they hold is its composable's, in their place. So the composable is
the window and what is written beside it, as before -- a root effect in
`android.app`'s slot is still above the window -- and only the class composes
the activity's body, around a call of the composable (`activityBodyKt`). That
body is written in the class's onCreate, so a read of state there is
`state.<name>`, as in a composable, and of the class's own self var
`this@<Class>`, the instance the content is shown in (`classBodyKC`); it was
written with no rewrite, naming the state's members as if in scope
(`testdata/android_activity_body_reads_self.txtar`). The
launcher's (the first activity where none is one) is `MainScreen`; another is
`<Class>Screen`. Two launchers are declined, a launcher starting one
activity, and so is an activity whose composable has another's name -- the
launcher's, or a component's composed on its own -- naming both, rather than
leaving kotlinc two conflicting overloads. Each composable takes the one `MainScreenState`, the process's, and
holds one window (`codegen.SoleScreen`), which closing finishes its own
activity (`closeWithWindow`). A test, a
sources-only build and a batch snapshot draw MainScreen and never the
activity, as they never ran the scaffold's MainActivity: Robolectric hosts
MainScreen in an activity of its own, a sources-only build's host extends
`abstract class SnglMainActivity` and sets its own content
(`TestSourcesOnlyClassIsExtended` builds one), and a batch snapshot's
activities wrap each doc's MainScreen in the theme themselves
(`writeActivityKt`, the one activity Go still writes). The class is declared
in each all the same, and nothing launches it. Nothing about the manifest
moved: it names the class, with the artifact's options on it.
`startProcess` is not what starts the process: the
generated class reaches the process's state (`SnglProcess.started(this)`),
which starts it, before any func of its runs, because an override func is a
member of that state, and the app's Application has started it before that
in an app. `startProcess` is the idempotent start, there so the activity says
what it relies on.

**The app's Application is a component of `sngl:platform/android` too.**
`application` is marked `#[android.component(application)]` and binds
`#[kt.self("SnglApplication")] var self Application`; it has no funcs, so its
class is what Go's `SnglApplication.kt` was: `onCreate` gives the process its
context and starts it. Every app holds it: `ui.app`'s override writes
`#[family.crosses] application()` first in `app`'s slot, and the checker puts
the same node, `Crosses` set, first among what a bare `android.app` holds
(`holdApplication`, beside `holdInActivity`, found by its mark in the host's
package, so a host of any other platform is untouched). Neither root can know
whether the program renders an application of its own -- the override's body
is fixed before `collectApps` runs -- so the library's is always there and
yields in the build: of a library's application and a program's, android
drops the library's and declares nothing of it (`appApplication`), so one
rendered in `ui.app` is the app's (`testdata/android_application_in_ui_app.txtar`)
as one in `android.app` is. The manifest names whichever is left, and Go
writes no Application, there or sources only
(`cmd/sngl/testdata/android_application.txt`).

What the activity is as a class is `design/nodes.md`'s: how `#[kt.self]` and
`#[android.component]` make a component a host class, the `android.host`
context it provides to what it shows, the `#[kt.override]` rules, a service
as a class component that draws nothing, and one instance of each per
process.

Three things an artifact made visible. A program imports each platform whose
host it writes, so a build asks for the C links of its own platform's package
and no other's (`ir.anotherPlatform`): a win32 build of a program that also
wrote a `gtk4.app` included `sngl_gtk.h`. A platform's protocol functions
bind to its build-target node, found by tier (`bindPlatformOp`) rather than
as the first declaration carrying a target name, which a host declared ahead
of the node was. And a platform is configured before the check from a host's
literal options (`hostOptions`), with the language
of the artifact holding it.

**`ui.app` is a builtin every platform overrides as an artifact, and the
build takes the artifact apart.** The override's body is the shape a program
would write -- `go.main(name=name) { app { ui.window(title=title, …) { content } } }` on gtk4 -- so what the platform builds is said in SNGL and read
off it: `collectApps`, last in the check so every platform's overrides have
merged, projects the app into one `ir.Output` per platform the check was asked
for, with the language and platform the override's artifact and host name and
the options their props carry, each prop that names one of the app's own
answered with what the app was written with (`appArgs`). A check for no
platform projects nothing, and `build.Emit` refuses a build with no target by
naming the platforms. A build of the output has the app itself as its body
(`ir.BuildBody`); `SpecializeForTarget` swaps the override in and drops the
artifact and the host from it (`dissolveArtifacts`), leaving the window for a
backend that knows neither. A command line's pair selects an app's output by
platform alone (`ResolveTargets`), which is how gtk4 and win32 are built in C.
The interpreter's override is `none.program` around the window. Each override holds a `var shown` for the window's
`visible`: ImplicitState gives an unbound two-way prop a cell only in a
program's own bodies, and bubbletea's window writes `visible` when it closes
(`true = false` in the generated Go). `cmd/sngl/testdata/ui_app.txt`.

**A window is a member of `ui.surface`, and `root` takes none.** A window at
the root of a file, and in a component declared `root`, is the membership
error any misplaced node is: a host holds the program's surfaces, and a
component that renders windows is declared `ui.surface`
(`ir.IsSurfaceFamily`). The interpreter has a root of its own for that,
`none.program`, artifact and host in one, which its override of `ui.app` holds
the window in. A fixture that tests components and builds nothing writes no
root at all: the harness builds each component nothing renders as one
(`testutil.Roots`).

**A Go artifact with an entry is `go.main`; one another program links is
`go.library`.** A root the program writes is a program, so it builds with its
entry and `package main` under `sngl generate` too (`internal/build.emitTarget`
sets `main` for a written root that is no library, and `executable` only for
`build` and `run`). `go.library` (`#[gen.name("go", library=true)]`,
`ir.Output.Library`) names its `package` and has no entry; no host names a
package. `cmd/sngl/testdata/generate_go_library.txt`.

**A window's search field is chrome, and `searchable` is what draws it.**
`ui.window`'s `searchable`, two-way `searching` and `query`, `searchHint`
and `@search(text)` are a search button that opens a field among the
window's chrome. Whether a window searches is a prop rather than whether its
call site handles `@search`, as android's `@key` is decided: android, html
and fyne write the window in SNGL, which cannot ask whether a call site
handled an event, and a literal `false` folds the `if` away as `canGoBack`'s
does, so no window written before moved. Each target:

- android's Screen hands SnglAppBar `searchable`, `searching`, `query`, the
  hint and three callbacks; the bar shows a `Icons.Filled.Search` action
  (`<id>__search`), and while searching a one-line TextField (`<id>__query`)
  in place of the title and the actions, focused by a FocusRequester as it
  is composed, its IME action Search. The up arrow closes it, and a
  BackHandler written after the way back's -- asked first -- closes it on the
  system back. `onSearching` is a local written before the call, since the
  bar and the handler both call it (`screenSearch`).
- gtk4 writes a `Search` primitive, hidden among the window's content as
  `Back` is, under `if searchable`. The runtime (`rt/search.c`) prepends a
  GtkSearchBar holding a GtkSearchEntry to the content as the search
  arrives, and, once a GtkWindow is around it, a toggle bound both ways to
  the bar's search mode in the header bar and a Control+F shortcut. Escape
  in the entry is the bar's own stop-search, and an Escape nothing took
  closes an open bar before going back (`sngl_top_back`). A test builds the
  content with no GtkWindow, so it has no focus to ask: a key it presses
  while the bar is open is the entry's (`typeSearch`).
- html draws a button in the header that becomes an `<input type=search>` in
  a `sngl-search`, which focuses it as it connects and dispatches `submit`
  on Enter and `close` on Escape (`codegen/platform/html/search.go`).
- bubbletea writes a `SearchLine` under `if searchable` among the Screen's
  content, which draws nothing where it stands: the Screen's codegen finds
  it and opens a search line, a `textinput.Model` of the Model's, on `/`
  where focus takes no typing, drawn over the content; while it is open it
  takes every key the window's `@key` left (`emitScreenSearchKeys`). The
  config is a node rather than Screen props because bubbletea lowers a
  ternary in a prop into a statement of the view before the `if` folds,
  which a window that is not searchable would have kept.
- fyne and win32 draw a row of `ui.button`s and a `ui.input` over the
  content; fyne's Toplevel `@key` closes it on an Escape the window's own
  `@key` leaves, and win32's window hears no key, so a Close button is the
  way out on both.

A window that is not searchable keeps no cell for `searching` and `query`.
passImplicitState would give every unbound two-way prop one, and every
window would have grown two; `deadAtSite` (internal/lower/implicit_state.go)
leaves out a prop the override names only under an `if`, `&&` or `?:` whose
condition the call site's literal bool props, or their literal defaults, make
false, unless something reads the prop through the window's handle. So every
override names its search state only under `searchable`: android's Screen is
given `searchable && searching` and `searchable ? query : ""`, and its
callbacks write under `if searchable`.

A test's `c.main.search(text)` is a person's search on android -- kotlin's
test lowering presses the action, sets the field's text and runs its IME
action. Elsewhere it is a trigger override, `func ui.window.search[platform]`,
which opens the field, writes the text and submits it: gtk4's `Search` is
under an `if`, and a trigger cannot read a node an `if` renders, and the
other targets draw the field as nodes no test names. Each target's own keys
are how a test reaches the field there (`cmd/sngl/testdata/window_search_runs.txt`,
`testdata/window_search.txtar`, `testdata/window_search.sngl`).

**A selected platform that cannot be used here is refused before the check**
(`internal/build.Check`), by the platform's own `Unavailable()` -- gtk4 with
no introspection data serves no package, so every component it would
implement would otherwise be reported as one it has no implementation for
(`cmd/sngl/testdata/gtk4_unavailable.txt`).

Whether a target nothing registers is a *misspelling* is `Config.TargetsComplete`'s
answer, and only a caller holding the whole registry may claim it
(`internal/build.Check`, the fixture harness). A platform's own test harness
registers itself while its fixtures name five other targets: that is a build the
check does not have rather than a name nobody serves, and from a partial
registry the two are indistinguishable. Everyone else gets a stand-in node with
the right family and no schema.
