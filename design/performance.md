# Performance

What the compiler costs is measured in total work — CPU and bytes allocated —
not only wall time: it runs beside everything else on a developer's machine,
so a change that finishes sooner by doing the same work on more cores (running
targets in parallel) is not a saving.

- **Profile.** `SNGL_CPUPROFILE=f.prof` / `SNGL_MEMPROFILE=f.prof` on any
  command; env vars rather than flags so a tool driving a build need not
  thread one through. Set `SNGL_NO_PROXY=1` when timing the installed binary,
  or the first run measures `go tool` rebuilding it. A benchmark over
  `examples/` in a gitignored `tmp/` package (`build.ParsePackageFS` →
  `build.Check` → `build.Emit`, slog discarded) gives the warm per-phase
  numbers a one-shot CLI profile is too short to show.
- **An AST is immutable once parsed.** Nothing after the parser writes to one,
  which is what lets the embedded library tiers (`parseStdlibDocs`), target
  packages included, be parsed once per process and shared by every check.
  `TestGolden`, once it has built every fixture, compares
  each target package's shared document with a fresh parse; a phase that needs a modified tree
  builds IR or a new node, never an edit.
- **A library package is loaded against the targets it belongs to.**
  `CheckLibPackage` selects a target package's own target (`ownTarget`);
  selecting none loads every registered target's overrides, gtk4's GIR
  included.
- **The collector runs at Go's defaults, on purpose.** GC is a large share of
  a build's CPU, and the fix is allocating less: a `GOGC`/memory-limit value
  tuned against today's allocation profile goes stale as that profile shrinks,
  and is tuned to one machine besides.
- **The docs site (`go tool docsgen`) is the stress case**: one html build
  writing ~1200 files, where per-page costs dominate. Its compile step is
  `sngl generate --allow-eval=go:duckfam.us/sngl/docs --allow-eval=go:duckfam.us/sngl/docs/lookup website.sngl` once `internal/playground/assets/sngl.wasm.gz` is
  staged.
- **What another process produces is SNGL, and it is stored.** A step
  whose output the compiler reads but did not write -- the compile-time
  evaluator's run, gtk4's GIR -- is a *producer* registered with
  `internal/gencache`, and what it hands back is a SNGL file whose root
  `cache.inputs` directive (`sngl:x/gen/cache`) lists every input it read,
  recorded before reading it. The store is separate from the file: keyed by
  the request and the compiler's identity (the executable's hash, since a
  producer's code is an input nothing in a file can record), it re-checks the
  recorded inputs and hands back the stored file when all still hold. Under
  `os.UserCacheDir()/sngl/gen`, `SNGL_GENCACHE_DIR` to move it,
  `SNGL_GENCACHE=off` to run every producer, 512MB and 30 days LRU. A
  producer written in SNGL adds its own identity to the key
  (`Request.Identity`, the digest of its package closure), since editing it
  changes every answer while every input it recorded still holds. `Default`
  is the store the environment names *when asked*, and `ResetDefault` forgets
  them: a store memoizes each input's verdict for its life, which is one
  build's, and the in-process script harness runs many.
  An `entry` input names another producer's output by digest, which is how a
  consteval value depends on the `go.deps` closure of the packages its
  program imported without restating hundreds of files, and on whatever of the
  compiler's own generated source the evaluator read (`codegen.GeneratedInputs`,
  reported as `//gencache` comment records in the results file). A batch
  producer uses `Lookup`/`Put` rather than `Get`: the evaluator looks each call
  up and runs its misses as one program. The docs site's warm compile answers
  every call from the store and runs no subprocess. js: calls are not stored
  yet, nor are go: import declarations -- both are producers still to move.
  A plugin's handler is the third producer, `sngl.scheme` (`internal/plugin`):
  what it records reading, plus each input a literal `cache.inputs` in what it
  *wrote* names -- what a process it ran read, which no recorder sees -- with
  any digest or value left out filled in by `Store.Complete` as it is stored.
- **A folded call reads the package env through a frame.** The optimizer
  interprets a const func against one env holding every const of the package
  (`interpEnv`), and runs each call in an `interp.Env.Frame` over it rather
  than a `Snapshot`, which copied all of them per call and again per lambda
  call inside it -- a `.filter(func…)` in a function folded per node. Safe
  because a pure body writes none of the package's bindings. `RebindFrom`
  walks what its source wrote, not what the destination binds.
  `BenchmarkFoldStyledPage` (`internal/optimize`) is the shape.
- **A pure function's folded answer is kept** in the compilation's
  `EvalCache` (`interpretCached`), by function, package and arguments --
  html folds one Style through `css` node after node. The arguments are keyed
  by `interp.AppendValueKey`, which spells each value with its type and
  refuses one that is no constant (a function, an owned handle); a key made
  with `%v` printed a struct's strings unquoted, so two different arguments
  shared one answer. A hit hands back a copy.
- **A build copies what its target reaches, once, and no more.** `ir.BuildOf`
  gives each target a view of the checked package holding its own copy of
  the declarations `ir.ReachedFrom` holds, bodies included; the rest of the
  library is read where it stands. It replaced a reflective deep copy per
  target (`ir.ClonePackageFor`): the passes still write a declaration where
  it stands, so a build must own what it might write.
- **Reach is the target's, or a build copies another target's library.** A
  program's outputs name every target's platform component, and the
  target's overlay overrides components of packages the program may never
  import. Reach followed all the outputs, and installing an override
  asked for its declaration: an html build copied gtk4's library, and every
  build the navigation, markup and canvas libraries, for the optimizer to
  drop. A build holds its own output (`target.builds`) and installs no
  override of what it does not reach. That was over a quarter of the golden
  suite's time (76s to 54s). It was found by comparing what each build copied with what it held
  when it ended, which is the measurement to repeat before guessing where a
  build's time goes.
- **By size, most of what a build copies it does change.** Four in five of
  the library declarations a build copies leave lowering as they entered
  it, but those are the small ones. Weighed by the size of their bodies,
  what leaves unchanged is 21-27% of the library a gtk4 or win32 build
  copies, about half for html, android and bubbletea, 71% for fyne, and 37%
  over the golden suite; a quarter of what is copied belongs to
  declarations the optimizer then drops. The copy is about a fifth of a
  build's CPU, so leaving an unread body shared is worth under a tenth of a
  build. What it would take: a reference in a shared body names the checked
  declaration, which is why every read of one asks the build (`ir.Ref.In`);
  and a pass that finds a node in a read-only walk and then rewrites under
  it (`passLoopIdentity` is the first met) would each have to say which
  declaration it is about to write. Tried behind a switch with `ir.Rewrite`
  visiting a shared body read-only and copying it at the first replacement;
  not pursued for that return.
- **A reference read under the build is a map lookup** (`Ref.In`, the
  build's shells by address), about 3% of the golden suite's CPU.
- **A library declaration lowers the same for every program of a target**,
  four known exceptions aside (`ISSUES.md`, *A library lowered once*), so a
  library lowered once per target is there to be built. Five to fifteen in
  a hundred used to differ between two programs: a component's
  `RuntimeInstance` and its unused events, whether a callee was inlined, a
  name moved out of a program's way (`plus__r0`), a counter (`__effect3`),
  and whether the optimizer had folded the declaration before lowering or
  after. Each was a fact about the program written on the library's
  declaration, or a moment the program chose (*A library declaration lowers
  the same for every program*, `design/stdlib.md`). Folding every target
  package in every program costs generated code about one part in a hundred
  over the golden suite: a helper is inlined into a target's function where
  it used to stay a call in the programs that did not import the platform.
  A build pays for it too: about three points of what `Emit` allocates in
  bytes, four of its allocations, and four seconds of the golden suite's
  sixty.
- **`ir.RewriteTypes` was a third of what a build allocated**, for the set of
  pointers it had visited, made afresh on each of half a dozen walks. The set
  and the per-type plans are kept between walks (`typeRewriters`), a type is
  looked up once per pointer, and a statement or an expression is not
  recorded at all: a node is held in one place, and what closes a cycle is a
  declaration.
- **What a build asks of a Go type it asks once.** Whether a struct is a
  node, a declaration, a package; where its `Frozen` mark is; which fields
  can hold IR: asked per value through `reflect` and shared tables, these
  were most of the build's own cost (`ir.tinfo`).
- **A derived function keeps its answer between writes** in the program a
  build writes, on the targets whose reactivity is lowered
  (`internal/lower/memo.go`). Every update reading `rows()` called it, and
  so did each derived function built on it: an answer of the Pokédex's Moves
  tab, 237 of Mew's moves, built them six times. One taking no parameter but
  the instance and scalars, reading only vars and what pure calls answer,
  and called by no var's initializer and no goroutine the offload begins (a
  goroutine in Go, which would write the cell beside the drawing thread)
  keeps its answer with the count of writes it was computed at, and each
  write of a var it reads moves the count. A parameter -- the locale
  passContext hands it -- is kept and compared too. It cut the page's CPU by
  about a tenth in Go and C (November 2026).
  `testdata/derived_kept_until_written.txtar`,
  `testdata/derived_kept_not_under_async_start.txtar` and
  `cmd/sngl/testdata/derived_kept_runs.txt` pin it.
- **A prop setter handed the value it holds does nothing**
  (`lower.propSetter`). A render hands every instance it holds each of its
  props again, and the setter wrote the cell and ran every update reading it
  whether the value had changed or not: each of the Pokédex's 237 move rows
  re-rendered for every move's answer, though one row at most had changed. A
  value every target's == compares by value -- a scalar, a string, an enum
  without payloads, a single-base unit, and an option or a program's struct
  of those -- is compared first. A map and a function are written whatever
  they hold, and so is a list, or a struct holding one: the cell holds the
  caller's own list, so after `xs[0] += 1` the two are one list and compare
  equal (`testdata/prop_list_written_in_place.txtar`). Comparing one needs the
  cell to know the list was written, a count beside it say. With the derived function's cell
  above, Mew's Moves tab took 3.5 s of CPU on C rather than 10.6 s; with
  lists compared too it took 1.8 s. A test build's setter still stamps the
  copies of an `#id` its render started afresh before it returns
  (`lower.clearCopies`). `testdata/prop_setter_skips_an_equal_value.txtar`,
  `cmd/sngl/testdata/prop_setter_equal_value_stamps_its_copy_runs.txt` and
  `codegen/lang/c/testdata/run/equals.txtar` pin it.
- **A package's C links are asked for once per question, not once per call
  of it.** `ir.CalledCLinksExcept` answered each call of a C function with
  `ReachedCLinksExcept` of the callee's package -- a set and a walk of that
  package's imports -- and a gtk4 or win32 build calls into its platform's
  package thousands of times; `golang.CLinks` did the same per unwrapped
  call. The answer is the package's, so each of the two asks a package once
  -- for the one call of `CalledCLinksExcept` or `CLinks`, which keeps
  nothing afterwards: a build asks a few times, not thousands. Over the
  root package's tests (December 2026) that was 2.0 GB of 62 GB allocated and
  4.4 s of 357 s of CPU, and is 15 MB and 0.5 s.
- **The pipeline fuzzer's Go check reads export data once per process.**
  `checkGoFiles` made a gc importer per build, so every seed read the export
  data of the runtimes its output imports, and of everything they import,
  again: 5.3 GB of the 7.1 GB the check allocated over the root package's
  tests, a ninth of all of them. An imported package is complete and never
  written, so one importer, with a file set of its own, serves every check
  (`importExported`); the check is 1.7 GB and 4.5 s of CPU where it was
  11.1 s. A harness cost, not a build's: nothing a user runs changed.
- **A scope's snapshot shares what the scope binds until one of them
  writes.** The interpreter runs a function returning a value, and every
  lambda, in a `Snapshot` of the scope that called it, and a snapshot was a
  copy of the scope's map: every const, function and var of the package, for
  a call of two arguments, and again for each call that one made.
  `scopeCopy` alone was 52 GB of the 133 GB `cmd/sngl`'s tests allocated
  (December 2026), and copying the maps 8% of their CPU before the collector
  saw any of it. A scope's bindings are now layered (`interp.bindings`): a
  snapshot freezes what the scope has written since its last one into a map
  both sides read and neither writes, and each writes a map of its own over
  it, so a snapshot costs what the scope wrote, not what it holds. A layer
  no larger than twice the one going on top is merged into it, which keeps a
  chain's depth logarithmic in what the scope binds however many snapshots a
  loop takes. A binding removed over a layer that holds it is written as
  gone, since `delete` cannot reach into a shared map. It reads exactly as
  the copy did -- `TestBindingsSnapshotReadsAsACopy` holds a random history
  of writes, removals and snapshots to a model that copies -- with one
  difference a caller can see: `Snapshot` writes the scope it is taken of,
  so two goroutines may not snapshot one scope at once (the optimizer's
  package env is only ever read through a `Frame`). `cmd/sngl`'s tests
  allocate 87 GB and take 408 s of CPU where they took 549 s;
  `internal/optimize`'s take 21 s where they took 42 s.
- **What a document's script asks of the package, it asks once per
  compilation.** A static site is one html build writing a document per
  page, and each document's script ended by walking the whole package five
  times to learn whether it writes each helper's element anywhere
  (`rendersReachEnd`, `rendersSwipe`, `rendersBack`, `rendersKeys`,
  `rendersTag`), once for what a test reads through an instance
  (`codegen.InstanceReads`, kept per window where its comment said per
  build) and once for the elements a lowered write names (`inlineUpdated`);
  and each page of a stack walked every page of it for the handles its own
  document does not hold (`otherPagesNodes`). None of the answers is the
  document's: the first seven are the package's, kept on the compilation's
  `windowShared` beside the analysis it already shares, and the last is the
  stack's (`stackNodes`). An answer stands for as long as the package does.
  What a compilation edits of it before any document (`dropUnheardKeys`, the
  one slot retarget) comes before the first ask; what a document can edit
  -- `respellWindowWrites` drops its surface id's writes from the package's
  funcs, once per distinct id -- forgets the answers (`forgetPackage`), so
  a compilation with a second surface id asks again, as it would have
  walked again. Any other per-document edit of the package has to do the
  same (`TestWindowSharedForgetsThePackageWhenADocumentEditsIt`). On the docs site -- 1,762 files -- they were 257 s
  of the build's 371 s of CPU, and it builds in 53 s of CPU and 43 s on the
  clock where it took 355 s, writing the same bytes. `ir.Walk` allocates
  nothing, so this is the one saving here that the allocation profile could
  not show: the build's 17 GB is unchanged, and it is its CPU profile, taken
  with `SNGL_CPUPROFILE` on the `sngl generate` the docsgen test runs, that
  names it.
- **The type walk asks about a Go type once per field, not once per
  value.** `ir.RewriteTypes` looked each pointer and struct it visited up in
  its table of types, keyed by `reflect.Type`: 12 s of the 22 s the walk
  took over the root package's tests, and three in ten of the lookups were
  for a node's syntax and positions, which it then stepped over. A field
  declared as a pointer or a struct holds one type, so its answer is kept
  on the struct's plan (`planField`); one declared as an interface keeps
  the answer for the type it last held, which for a node's `AST` is the
  only one it ever holds; a struct that is not the IR's -- a position -- is
  left out of the plan. The tables that are still asked per value, the
  walk's and the build's (`Build.info`), are keyed by the type's address
  (`typeID`). The lookups are 4 s and the walk 19 s. It is still half a
  dozen walks of everything a build owns, and that, not the lookup, is what
  is left to take out of it.
- **The type walk steps through memory, not through reflect.** What
  `ir.RewriteTypes` visits of a struct is worked out by reflect once per Go
  type, as a list of field offsets (`typeSlot`), and the walk reads those: it
  still reaches a field the IR gains without being told of it, and each value
  costs a load rather than a `reflect.Value`. A map's values are read into one
  value kept per type, where `MapIter.Value` allocated each. The walkers are
  kept on a list and not in a `sync.Pool`, whose every collection threw the
  plans away. `TestRewriteTypesVisitsAsReflectDoes` holds it to the walk it
  replaced, which is kept for that test alone. A build of `hello` allocates 2%
  less for html, gtk4 and win32 and 5% less for android, and takes about a
  tenth less time.
- **A build's copy steps through memory too.** `Build.fixAt` reads a list of
  field offsets per struct (`fixStep`), the same as the type walk and for the
  same reason, and a build keeps one record of each struct it copied
  (`ownCopy`) where it kept three maps over the same addresses.
- **A pass asks a package's types, not every slot that holds one.** A package
  holds ten or more slots for each type -- a gtk4 `hello` 12,104 of 1,199 --
  and the passes that copy a declaration per instantiation, and
  `AnonStructs`, each put one question to every slot, most often to change
  nothing. `typesOf` collects the types in one walk; `typeSet.rewrite` asks
  the set, and walks again only where an answer differs.
- **An answer about a body is kept for the pass that asks it.** What a view
  reads through a call is asked of every call in it, and walked the bodies of
  everything the callee calls each time: a quarter of the nodes a showcase html
  build visited. `bodyRefs` keeps what each body names and calls. `localUses`
  counts the uses of a block's locals in one walk where `UnreadLocals` walked
  the rest of the block twice for each, `declCounter` learns which block is
  whose only once a pass has a temp to number, and `StatementSpreads` walks an
  operand once rather than once per field the spread writes.
- **A kept answer does not outlive its pass.** Passes write the IR in place and
  tell nobody, so one kept from pass to pass goes stale silently. To add one,
  first have it recompute at every use and panic on a difference, run the
  goldens, the fixtures and `cmd/sngl`'s scripts, and then take the check out.
  The scripts are not optional: `localUses` first counted over the package,
  which is wrong where two functions name one symbol
  (`TestUnreadLocalNamedInAnotherFunc`), and only the pokedex example built for
  gtk4 said so.
- **A recursion the optimizer will not unroll is left at the first path to say
  so.** `inlineComponentCall` splices a recursive component until it folds to
  its base case, and where it does not -- a tree the program holds as state --
  throws the expansion away at `maxInlineDepth`. It built the whole of it
  first: 255 copies of a body calling itself twice, every node's style folded
  in each. One `TreeView` was three fifths of compiling the showcase for
  android and bubbletea, and `testdata/budget/tree` for android allocated
  75 MB where it allocates 6. Reaching the cap once now says the rest is not
  worth folding (`evalCtx.abandoned`), and what is left of each block stays as
  it was. The profile did not say so by itself: it named style folding, which
  was cheap and done 255 times. Counting the folds by the component they were
  under did.
- **A pass with nothing to do is not run.** A pass that acts on one construct
  walked the whole package to find there was none: ten times over in
  `NoAsyncCalls`, for a program that waits for nothing. It says what it
  `seeks`, and `lower.Lower` skips it where the package holds none, which one
  walk counts for all of them (`internal/lower/census.go`). The count is as
  hard to keep true as any other kept answer, so a pass that runs throws it
  away unless it says it `keeps` it and what it `adds`, and
  `TestCensusHoldsAcrossPasses` counts again after each that says so. A
  category has to be what the pass acts on and no wider: counting any loop
  with two variables, or any `async.start`, skipped nothing on gtk4, whose own
  library has both. A gtk4 `hello` visits 12% fewer nodes. Nothing is gained
  by seeking where the count would be taken for that pass alone, since it
  costs the walk it saves.
- **A type set is handed to the next pass, and to no other.**
  `MonomorphizeEnums` runs right before `AnonStructs`, and each listed the
  package's types. The first leaves its set (`heldTypes`) and `Lower` drops it
  once one more pass has run, so a pass put between the two costs the second
  walk and breaks nothing.
- **The Go formatter is 5% of a build, and stays.** `format.Source` parses
  what was emitted and prints it: 5% of the CPU of building `showcase` and
  `todo` for a mix of targets, four fifths of it the printer, which writing a
  `go/ast` directly would still run. The buffers it reads are 1.3% of what a
  build allocates.
- **`slotsAskedEmpty` reads a body once.** The checker asked each
  expression of a component's body whether it asks `.empty` of a slot by
  walking that expression's own subtree, from inside a walk that already
  reaches every expression: quadratic in a body's depth, with a closure
  made per expression. One walk asks each expression directly. It was
  1.9 GB and 4.4 s over the root package's tests and is 0.9 GB and 2.9 s;
  what is left is that the answer for a library component is worked out
  again by every check that reaches it, the memo being the checker's.
- **A field a struct literal left out reads its zero from one literal per
  type.** The interpreter gives a literal every field it did not write
  (`fillOmittedFields`), and built the zero as an expression each time
  (`ir.ZeroExpr`): a `ui.Style` writing two of its fifty fields made
  forty-eight literals to read `null` out of, wherever one was evaluated.
  The literal is kept per type for the run (`Env.zeroExpr`, shared by every
  scope as the write log is). Only a literal: a list, a map or a struct is
  evaluated to a value of its own, and is still made per use. `ZeroExpr` was
  9.4 GB of what `cmd/sngl`'s tests allocated and is 4.1 GB, the rest being
  those and the spreads; `copyOf` no longer makes a map of a struct's fields
  per copy, which was time and not bytes (21 s to 16 s). What a store
  copies -- 14 GB there, a struct's fields per bind of an argument -- is
  the interpreter's largest cost left.
- **The allocation budget.** What a build costs has crept up more than once
  without any one change being to blame, and a suite that makes thousands of
  builds pays every bit of it thousands of times, so it is held to a recorded
  number. `TestAllocBudget` (`internal/build`) compiles each program under
  `internal/build/testdata/budget` for a few targets --
  `build.ParsePackageFS`, `build.Check`, `build.Emit`, the library loaded and
  every table made by a compile that is not counted, slog discarded -- and
  fails when one compile costs more than 1% over the ceiling
  `testdata/alloc_budget.txt` records for it. `hello` is what every build pays
  whatever it compiles, the library its target reaches being copied, folded
  and lowered; `todo` adds a program's own state, loop, component, derived
  function and folded call. Each is built for html, android and gtk4, the last
  being the target whose library is the largest. `tree` is a component calling
  itself twice, built for the two targets the optimizer once wrote it out for,
  255 copies.
  Three things are counted: bytes and allocations, the runtime's own
  `TotalAlloc` and `Mallocs` around a compile, on one thread, the least of
  five; and the nodes the build's walks visited (`ir.NodeVisits`), which
  stands for CPU, walks being the largest part of it that is not the
  collector's. No collection or loaded machine moves any of them, and repeated
  runs differ by about one part in ten thousand.
  A ceiling only comes down by itself. `SNGL_ALLOC_BUDGET=record` lowers it to
  what was measured and refuses to raise one, and a compile more than 3% under
  its ceiling fails until that is run. `SNGL_ALLOC_BUDGET='raise: <why>'`
  raises it, and writes the date, the change and the reason into the file. The
  file also holds the least each has ever been, and no raise goes more than 5%
  above that, by however many steps. Both limits answer how the first version
  failed: its margin was 5% of the last recording, so android rose 10% in
  twelve days over two recordings, each made in passing by a change about something else. Whether a build should cost more is for whoever asked for the change,
  not for whoever is making the test pass. `go tool verify -update` does not
  rewrite the file, since a ceiling that followed every rerecord would hold
  nothing. The test takes about five seconds, and skips under `-race`, `-asan`
  and `-msan`, whose builds allocate what theirs do -- the race detector
  empties a `sync.Pool` at random, and a gtk4 `hello` measured a third over --
  and off 64-bit.
- **Where the suite's time goes (December 2026, each package alone on one
  machine).** The root package takes 250 s, 317 s of CPU and 51 GB: the
  `FuzzPipeline` seed run is 123 s of it, `TestGolden` 66 s and
  `TestLibraryShared` 37 s, and seven tenths of its allocation is
  `build.Emit`, split about evenly between the build's copy
  (`ir.BuildOfOutput`), the optimizer, lowering and the generators; the
  collector is a fifth of its CPU. `cmd/sngl` takes 292 s, 370 s of CPU and
  82 GB: `sngl test` is most of it (`TestScript/examples_runs` alone is
  106 s), in the build each group of tests makes for each target
  (`testlaunch.Run`, lowering above all) and in the interpreter, whose
  copies of values are now its largest allocation. `internal/cmd/docsgen`
  takes 37 s, one build of the site. They took 276 s, 421 s and about 370 s
  before the changes above, which were found by profiling each package
  whole (`go test -cpuprofile -memprofile`, and `SNGL_CPUPROFILE` on the
  site's build) rather than one build: a build of `hello` allocates what it
  did, and what the suite pays is that build several thousand times over.
  That is where the next saving is -- a library copied, folded and lowered
  once per target rather than once per build, as above -- and it is what
  the budget's `hello` watches.
