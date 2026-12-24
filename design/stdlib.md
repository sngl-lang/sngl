# Stdlib, library loading and targets

## Stdlib

Stdlib source lives in `lib/<package>/*.sngl`, embedded via `//go:embed` in `lib/lib.go` (exported as `lib.FS`). **Each subdirectory is one importable package: `lib/<path>` is `sngl:<path>`.** Nothing in Go enumerates them — `lib.Packages()` reads the embedded directory, so adding a package is adding a directory.

A package is named for **what it does**, never for who ships it — `std` was a
name of the second kind, which is why everything drifted into it. Within a
package, files are organized by topic and not by declaration kind: a type and
its methods sit together (`lib/builtin/numbers.sngl`, `lib/ui/form.sngl`),
because grouping by kind splits every subject in two.

The tiers, and the split between them is the whole point of the system:

- **`lib/builtin/` → `sngl:builtin`** — the `#[builtin]` types and their methods, plus `host`, the options every build reads (`_options`), the error channel and `root`, the family a package body accepts; `error`, `error.raise` and the `boundary` that catches one are here because a boundary is generic over the tree it was placed in and so belongs to no family — it is the compiler's construct, not a widget. Ambient: dot-imported into every file implicitly, and importing it explicitly is an error. This is the *only* implicit import in the language.

  **A builder** (`lib/builtin/strings.sngl`, `ir/builder.go`) grows text in
  place: `b.add(x)`, `b.line(x)` and `b.string()`, and its `format` reads
  the same text, so `"{b}"` and `string(b)` do too. Every formattable type
  in `sngl:builtin` also declares `appendFormat(out ref[builder], …)`, which
  puts its format on the end of one (see *Formatting an interpolated field*
  in `design/language.md`). Adding to a string with `+`
  copies it, so a loop building one that way is quadratic; a builder is not.
  It is a value, copied by a store as a list is (`ir.HoldsValue`), and no
  state: a package or component var, a view block's `var`, a prop and a
  context may not hold one (`refuseBuilderState`), since a view shows the
  string. The interpreter holds a `[]byte` (`internal/interp/builder.go`), Go
  a `[]byte` and Kotlin a `StringBuilder`, each declaring
  `#[gen.can(stringBuilders)]` and answering the three intrinsics;
  everywhere else `passStringBuilders` writes the builder as a string, which
  is what html's script gets whatever serves the page, a JavaScript engine joining
  `+=` as a rope (`testdata/builder.sngl`, `builder.txtar`,
  `error_builder_state.sngl`). The optimizer does not rewrite a `s = s + x`
  loop into one.

  **`string.fromCodePoint(c)` answers U+FFFD for a number no character
  is** -- negative, past U+10FFFF, a surrogate half -- because the hosts
  disagree on it: Go's `string(rune(n))` replaces a half but keeps a wide
  int's low 32 bits, JavaScript's `String.fromCodePoint` throws past the
  range and answers a lone half, and Kotlin's `Character.toChars` does the
  same. Each language's intrinsic guards what its host gets wrong, C's is
  a function of the file writing the bytes, and the interpreter and the
  folder share `interp.FromCodePoint`. It is an `#[_intrinsic]` beside
  `int.parse`, found by that mark as every string method is
  (`testdata/string_from_code_point.sngl`, its FOLD lines and tests;
  `string_from_code_point_runs.txtar` in C, Go, Kotlin and JavaScript).

  **A string's bounds are clamped and count characters**, whatever the host
  does with one out of range: Kotlin's `substring` throws, Go's slice panics,
  and JavaScript's swaps two out of order. `startsWith` and `endsWith` are
  SNGL over `substring`, so they threw for text shorter than what they were
  asked about. `pkg/go/snglstring` is the rule for Go, the interpreter and the
  fold (`cmd/sngl/testdata/string_bounds_runs.txt`). JavaScript and Kotlin count
  UTF-16 units, so a character outside the BMP is still two there, and
  `indexOf` still counts bytes on Go, the interpreter and the fold.

  **`m.remove(k)` is the one map method that writes its receiver**,
  declared as a list's `remove` is: `#[_intrinsic("map.remove", mutates, mutatesReceiver)]` on `this ref[map[K, V]]`, so the checker, purity,
  reactivity and the value-copy pass treat it as they treat `push`, and a
  write a component observes is an update of the whole map (no per-entry
  effect event). An owned value it takes out is released after it
  (`takeOutOfMap` in `internal/lower/owned_state.go`), as an entry
  assignment releases what it replaces. The interpreter deletes in place, Go
  writes `delete`, JavaScript `Map.delete`, Kotlin reassigns the holder with
  `m - k` (up a data class path as an entry write does), and C copies the
  entries but the key's into arrays of their own rather than moving them
  along in place: a loop over a C map walks a copy of its struct, which
  shares the arrays, and an in-place shift skipped the entry after the one
  removed and read the last twice. So a loop that removes from the map it
  walks still reaches an entry removed ahead of it on C and Kotlin, which
  walk the map they began with, and does not on Go, JavaScript and the
  interpreter: the spec leaves that unspecified and promises only that the
  entry being visited may go (`testdata/map_remove.sngl`,
  `error_map_remove.sngl`, `owned_containers.sngl`;
  `map_remove_runs.txtar` in C, Go, Kotlin and JavaScript).

  **A write through a map's entry** -- `m[k].f = v`, `m[k].xs.push(x)` --
  is C's through the entry's slot and JavaScript's through the object the
  Map holds, which `#[gen.can(entryWrites)]` says. Go's map entry is no
  place and Kotlin's map a read-only `Map`, so for them `passEntryWrites`
  reads the entry into a local, writes the local and stores it back, root
  of the path first (`internal/lower/entry_writes.go`;
  `map_entry_writes_runs.txtar`). A key the map lacks reads as the value's
  zero, which the write makes the entry. Go's own zero of a map is nil and
  takes no write, so where the write is to a map further along the local is
  first made SNGL's zero (`map_missing_key_deep_writes_runs.txt`).
- **`lib/ui/` → `sngl:ui`** — the portable components most applications are built from, the `node` family they belong to, the `window` that is a member of `sngl:builtin`'s `root`, and the vocabulary every one of them refers to: `Style`, the style enums and `measurement`. Those sit here rather than in packages of their own precisely because every component in every package under `sngl:ui/` names them. Reaches user code only through `import <alias> "sngl:ui"` (qualifies) or `import . "sngl:ui"` (flattens).
- **`lib/ui/draw/` → `sngl:ui/draw`** — `canvas`, the `shape` tree it hosts, and the 2D shapes that are members of it. It is the first *specialized surface* under `sngl:ui/`: a program pays for a drawing canvas only by importing it.
- **`lib/ui/markup/` → `sngl:ui/markup`** — inline rich text: the `span` family, the `richText` node that shows one flow of it, and the bodied block components a document is written in. The second specialized surface; see **Markup and the `md:` scheme** below.
- **`lib/ui/nav/` → `sngl:ui/nav`** — navigation: `stack` (pages one on top of another, `current`/`go`/`back` as `#[intrinsic]` methods each target answers), `page` and the unexported family `_page` it is the one member of, and `link`. See **Navigation** below.
- **`lib/family/` → `sngl:family`** — the family *vocabulary* and no families: the `crosses` mark a placement writes to stand outside the family its position accepts, the `eventless` mark a family writes, and `one[T]` for a slot that takes exactly one. A family lives where its members do, which is why the widget family is `sngl:ui`'s `node` and not a `family.default` here. It was `sngl:tree`, whose `none` mark is gone: a component that takes the family it is placed in returns a type parameter (see *A wrapper whose family is whatever it was handed*).
- **`lib/build/` → `sngl:build`** — families, and the build-target tree: `family`, the family of families every family is a member of, and `language` and `platform`, the two families a target's option nodes are members of. `program` is the family of what an artifact holds, a host (`gtk4.app` in a `go.main`; design/windows.md). It is a package of its own rather than part of `sngl:ui` because `sngl:builtin` declares `host` and so has to import whatever holds its type; `sngl:ui` is what `sngl:builtin` would then be importing, and it loads before `sngl:builtin` is adopted into the ambient scope, so the load fails on `unknown type "color"`. The two target families double as the target identities: a target's node read as a value is a value of its family, and `host` is declared `build.platform`. `host` is a compile-time context whose root value is the unexported const `_platform`, which the compiler supplies (`#[_builtin(targetPlatform)]`); the context itself is declared in SNGL with nothing in the compiler knowing it (`lib/builtin/target.sngl`, `testdata/host_context.txtar`): ConstContext substitutes its default into each read and the optimizer folds that to the platform's name. An application names `sngl:build` to declare a family (`component block build.family`), and a target package names `build.language` or `build.platform` in its own node's return position.
- **`lib/time/` → `sngl:time`** — dates and the clock: `date`, `time`, `datetime`, the `duration` between two of them, a date's `year()`, `month()` and `day()` and `parseDate(s)` for text a program did not write (written in SNGL over `string(d)`, which every target spells as the literal), and the `timer` that fires every duration -- an ordinary component, not a builtin node, which is why it carries no `#[builtin]` mark. What it lowers to is each target's answer: html, fyne and gtk4 override it with an `effect` over a start/stop pair of host natives, since such a pair already is a lifetime with a thing to release; bubbletea, android and none still override it with an `#[intrinsic]` node, which stays where it was written -- `codegen.CollectTimers` reads the schedule off it and the platform's view emitter draws nothing for it, so the branch and the component boundary around it are answered by the tree rather than by a gate a pass folded. **An effect hands over a closure, and a closure is only a schedule where the host may run it against live state** — which is what the first two cannot offer, bubbletea because Elm lets nothing outside `Update` touch the model, android because `LaunchedEffect` already is the bracket. `none` is not that case: the interpreter honors `effect` itself, so an override would bracket correctly and schedule nothing, since it owns the clock and finds the node in the rendered tree. None of it is ambient — a program that never asks what time it is never names any of it — which is why all four types moved out of `sngl:builtin`. Loaded at startup even when nothing imports it, because its declarations carry kinds the compiler dispatches on.

  **The clock is `now`, and the `const` it does *not* carry is the
  load-bearing part.** A const call is a constant, so a clock reading declared
  `const func` would be accepted wherever a constant is demanded and the value
  a build ships would be the one the build machine read; a bodyless library
  function is not const unless it says so, and `now` keeps
  `#[marks.intrinsic("time.now", readonly)]` besides. `since` and `until` have
  SNGL bodies and inherit the impurity through the purity fixed point rather
  than restating it, while `add` and `between` are `const func`, being pure
  functions of their arguments.

  The instant is **`datetime` itself** rather than a type of its own: it
  already maps to the host's date type everywhere, and a second one would be
  two SNGL types over one host representation. What that costs is that Go
  carries it as a `time.Time` beside a `time.Duration` and converts nothing,
  while JavaScript and Kotlin carry an RFC3339 string and pay a parse per
  operation — and both have to normalize first, because a datetime *literal*
  may be written with no offset, which ES reads as local time and
  `Instant.parse` refuses outright.

  `between` is a **package function and not a `datetime` method**, which is
  forced rather than chosen: `resolve.go` reads a method's first parameter *as*
  the receiver when it carries the receiver's own type (what lets
  `int.ident(1)` mean `1.ident()`), so no `datetime` method can take a second
  instant — `d.since(x)` reports `too many arguments: expected 0`.

  It is **wall-clock** time and says so in `lib/time/doc.sngl`: what a date
  shown to someone is, and what an interval against a calendar deadline is. Not
  a scheduling primitive — a wall clock jumps on an NTP correction and on a
  daylight saving change, and an RFC3339 string cannot carry a monotonic
  reading at all.

  Duration arithmetic needed no declarations: `unit / unit` is the
  dimensionless `float` the checker has always typed it, and `unit / scalar` is
  still that unit. It had simply never compiled — Go divided two
  `time.Duration`s into a `float64` return and Kotlin two `Long`s into a
  `Double`, so a program could write the division and no Go or Kotlin target
  could build it. `ir.IsUnitRatio` is the shared answer, single-base only for
  the reason the checker already refuses *ordering* and *casting* a multi-base
  value: a magnitude per base has no one ratio to report.
- **`lib/math/` → `sngl:math`** — mathematical constants and functions: `pi` and `tau`, `sqrt`, `pow` and the trigonometry. A package rather than methods on `float`, because a constant has no receiver and nothing to fold — a zero-parameter static method survived only where the optimizer ran. The functions moved here from `float`: each takes a float without being about one, so a call reads `math.sin(x)`, and their intrinsic ids are `math.<name>`.
- **`lib/seq/` → `sngl:seq`** — integer sequences: `count`, `range` and `step`, the `iter[int]` a counting loop iterates. Nothing else can produce one, since building a range in SNGL would need a loop and a loop needs a range; a sequence in a loop head lowers to the host's counting loop (`ir.IterCounted`), and anywhere else it is the pull sequence `iter[T]` is spelled as -- `func(func(T) bool)` in Go, a generator in JS, `Iterable<T>` in Kotlin -- so no list is built to iterate one. C writes no pull sequence: there an `iter[T]` held or passed is the `list[T]` of its elements (`listed` in `codegen/lang/c`), which a `sngl:seq` call outside a loop head builds; a loop head still counts. A list reaching an iter[T] position is wrapped by the conversion the checker already inserts there (`wrapIfNeeded`); a two-variable loop over one gets its ordinal from a counter (`passIndexedIter`), since a pull sequence hands out no index.
- **`lib/async/` → `sngl:async`** — `start`, lifetimes, queues and `query`. `start(f)` promises one thing, that the statement after it does not wait for `f`: `f` runs as an event handler does, where it is started up to its first wait, and all it does to the program's state is done on the drawing thread. So no target answers it with a thread. `passStartedValues` makes what it is handed a literal, `passAsyncOffload` splits one that waits as it splits a handler, and `passAsyncStart` leaves a plain call; a language that suspends calls its async function without awaiting it (JavaScript), or launches a coroutine undispatched on the main dispatcher (Kotlin, whose ordinary launch queued the body behind the statement after it). It was a goroutine, a declaration on the language's axis, with `do` on the platform's to come back by: a program that forgot `do` had a data race, a named function or one held in state raced on bubbletea whatever it wrote, and html and android refused both. **The way back has no declaration**, so neither a program nor a platform package can name it: `async.do` and `async.spawn` are ids lowering writes and an emitter answers, as `ir.NodeOps` are. A pure computation gains nothing from `start`: with no wait in it, it runs on the drawing thread (`cmd/sngl/testdata/async_start_runs.txt`). **`compute` is for one.** `passClosedComputes` leaves it a literal reading only its parameters, and copies of what it read as the arguments after it: a function and values, which is what every target can move. Go calls it on the goroutine the wait has already, Kotlin on `Dispatchers.Default`, JavaScript in a worker made from the source of the functions it reaches (`_snglCompute`; `String(f)` says the names a bundler left them, and a page whose policy refuses such a worker answers on its own thread), and C on a thread of its own (`sngl_compute.c`). C's runtime state is thread-local for it, and the thread's arena joins the waiting turn's. The function must be a declared `const func`, as an inferred purity promises nothing and a change to a body would move the error to its caller (`cmd/sngl/testdata/async_compute_runs.txt`). `query`, `Result` and `Failure` sit beside it (see *Queries* in `design/language.md`).
- **`lib/http/` → `sngl:http`** and **`lib/json/` → `sngl:json`** — a
  request while the program runs, and a declared type read from and written
  as JSON. Neither knows the other; see **HTTP and JSON** below.
- **`lib/grpc/` → `sngl:grpc`** — a unary call of a gRPC service, and the
  marks saying which protobuf message a struct is. See **gRPC** below.
- **`lib/sql/` → `sngl:sql`** — a statement run against a database while the
  program runs, its arguments and its rows as JSON, and `Connection`, the
  same two calls a host answers through a database it already holds open.
  See **SQL** below.
- **`lib/store/settings/` → `sngl:store/settings`** — values an app keeps from one run to the next: `kept`, which binds a var to a stored value, `load` and `save`, and the `store` context saying where. See **Settings** below.
- **`lib/store/secret/` → `sngl:store/secret`** — a named secret kept in the platform's secure store: `save`, `load` and `forget`, `available` saying whether one is reachable, and the `store` context saying where. See **Secret** below.
- **`lib/dialog/` → `sngl:dialog`** — `Alert` and `File`: host-native modal surfaces. Not components — a component is placed in a tree and rendered, whereas `Alert.confirm` hands control to the host and returns what the user chose. See **A question to the user** below.
- **`lib/test/` → `sngl:test`** — `Test`, the receiver a test function's first parameter carries.
- **`lib/test/browser/` → `sngl:test/browser`** — what a page shows, read in the browser a test runs in: an element's text, attribute, markup and computed style, how many elements a node renders, and a pixel it paints. Each takes the node a test reaches by its `#id` and is answered by html's JavaScript alone, so a fixture importing it builds for html only -- `sngl:test` stays portable, and a question about the document is asked where only a document answers it.
- **`lib/test/mobile/` → `sngl:test/mobile`** — what a person does to a phone, done by a test: `swipe` across a node, answered by android's Compose test and by html as a phone's browser has it, so a fixture importing it builds for those two. A gesture is not an event a component declares but the platform's to turn into one -- a swipe across a `ui.tabs`' panels chooses a tab -- and the system back, a relaunch and the lifecycle are what it is for next.
- **`lib/i18n/` → `sngl:i18n`** — the translation surface `$"..."` lowers to.
- **`lib/macro/` → `sngl:macro`** — the public mark vocabulary a package writes to describe its own declarations (`foreign`, `wildcard`, `construct`). Only the vocabulary: `sngl:platform/<name>` and `sngl:language/<name>` are not this vocabulary but targets, described below — under `lib/platform/` and `lib/language/` once moved.
- **`lib/x/gen/` → `sngl:x/gen`** — what a target package says about what it generates: `#[gen.can]` and `#[gen.cannot]` name the SNGL constructs it emits natively, `#[gen.wants]` the lowering passes it asks for. Written on the build-tree node the package already declares (`component go(…) build.language`), and read by `codegen.CapsFor` into `lower.Features` — there is no `Capabilities()` method, because a target that is a command rather than a linked-in package cannot answer one. **A capability not written is not held**: there is no base set to subtract from, so a target that says nothing gets every lowering pass. That is what lets the language grow — a new construct arrives with a lowering pass that converts it away, and every target that has not heard of it keeps working unedited, opting in only when its code generator can do better than the pass -- `navigation` is that shape: every target gets `passNavigation` until it says it renders `sngl:ui/nav` itself. Under the other polarity, silence would mean "I emit this" on every declaration written before the construct existed, so adding one would break every target at once. A plugin answering nothing, or answering a vocabulary older than the compiler asking, is the same argument with a version skew in place of a new construct. A platform overrules a language per capability, which is what lets html take back the `ternary` Go withdrew; naming one both ways on one declaration is an error. `#[gen.protocol(op)]` is what a platform writes on functions rather than the node: how it makes, fills, writes and connects an `#[intrinsic]` component's widget, as SNGL calling the host, so every call is one a pass sees (`design/nodes.md`). `#[gen.entry]` marks a target's bodied function, no method, native or protocol operation (`markGenEntry`), that no SNGL calls and the generated entry does by name -- gtk4's `_main`, the application's loop handed the program's build, and the `_init`, `_hold`, `_present`, `_run`, `_step`, `_reset` and `_capture…` an `@run` handler's entry, a test agent's and a snapshot's call. `passLibFuncs` promotes each of the build's platform's as a root of its own into `ir.Package.Entries` in every build, each entry calling the ones it needs; Go writes each under a name an entry can call (`snglEntryMain`, `golang.EntryName`), and gtk4's Go and C mains call them (`testdata/error_gen_entry.sngl`). An entry runs outside the application's lifetime -- before `sngl_init` sets the program's state, or after teardown -- so ReleaseTemps makes a constant temp in what one reaches where it is used, as it does after an `@run` handler's `run` (`runReach`). Not `sngl:build`, whose audience is the same: that package is the build-target *tree*, and what generating for a target involves is a different subject — `sngl:x/gen/cache`, the inputs a generated file records (see *Performance*), is the second member, and `sngl:x/gen/trust`, the user's grants (see *Trust*), the third. It also holds the host API a build-time function reads the machine through (`host.sngl`), and what a handler writes through (`scheme.sngl`): `out.file(name)` opens one file and hands back a `gen.File` handle whose `add` and `line` write into a buffer the build host owns (`buildhost.Output`), so a file built a line at a time costs its length; each file is written when the handler returns, and a name opened twice is an error at the open (`cmd/sngl/testdata/scheme_errors.txt`). Where a mark may be written is checked in `finishFamilyMarks` rather than in the handler, which measures it against the return position `bindFamily` read, beside the other rules about what a component's marks say of its tree.
  **`sngl run` and `sngl build` are commands an artifact writes**, not Go
  interfaces: a `gen.run(@run(dir, args))` or `gen.build(@build(dir, out))` in
  the body of the artifact's declaration (`lib/x/gen/command.sngl`), read off
  `ir.Output.Artifact` (`internal/build/command.go`). So `go run` is written
  once on `go.main`, whatever host it holds, and `html.site` serves its
  directory with `html.serve`; `go.library` writes none and cannot be run. A
  `ui.app`'s artifact is the one its platform's override writes. The handler
  runs in the interpreter with the artifact's props bound to the target's
  options; `gen.shell` runs a process on the user's terminal, and what only Go
  can do is a build intrinsic the target registers with
  `codegen.RegisterCommand` -- `go.buildModule` (the go.mod written against
  the host checkout, tidy, build), `html.serve`, `android.buildApk` and
  `android.install`. An artifact that writes none has no such command. A
  command written in a program is refused (`error_command_placement.sngl`):
  nothing would read it, and a repository may not choose what `sngl build`
  runs. An artifact is never rendered -- a build renders its host's content
  -- which is why its body is exempt from inserting its rest slot
  (`checkSlotInsertions`), and a build does not refuse the build-only calls
  its commands make (`refuseBuildOnlyCalls`).
  **A release build changes the defaults its target declares, nothing else.**
  `--release` on `build`, `run` and `test` sets `build.Target.Release`, which
  `gen.release()` (`lib/x/gen/command.sngl`) answers; an option whose default
  should differ in a release build reads it there, as C's `optimize` does,
  `gen.release() ? Optimization.o2 : Optimization.o0`, and one the program or
  the command line sets wins either way. The CLI names no option: what
  release means is each target's. Such a default is the build's to answer, so
  `outputOptions` leaves it out of the output's record and the command
  reads it off the node (`command.bind`); a test launcher, which compiles
  outside the command, is handed the language's scalar and enum options with
  their defaults resolved the same way (`build.ResolveOptions`). `--release`
  is part of the build directory's key and of a recorded build's or test's,
  so neither replays the other (`cmd/sngl/testdata/c_optimize_runs.txt`).
  **An option may be an enum.** The program writes a member as it writes any
  enum's, `c.main(optimize=size)`, and the checker refuses anything else; on the
  command line `--opt optimize=size` names one, which `enumOption` resolves
  against the type the node declares and refuses, naming the members, where
  it names none -- for `sngl test`, whose options no root types, in
  `ResolveOptions`, before a record could answer for the launch. A member's
  value is what the target passes on: C's `Optimization` writes each flag,
  `o2 = "-O2"`, which the checker records where it is a literal and
  `clang.OptimizeFlag` reads, so the enum is the one list of levels.
- **`lib/x/scheme/<name>/` → `sngl:x/scheme/<name>`** — the library's own import-scheme plugins, each serving `<name>:` with no import (see *Import schemes*). `c` runs pkg-config and writes a `c.link`; `gir` writes gtk4's widget declarations from GIR through a build intrinsic gtk4's Go answers (`buildhost.RegisterIntrinsic`); `openapi` writes a package from an OpenAPI 3 document (see *The `openapi:` scheme* in `design/import-schemes.md`). Checked as a package of its own when its scheme is first asked for -- against no target, since it is a build tool -- and left out of the merged stdlib documents. It may import `sngl:internal/`, and what it writes is library source in all but origin (`Config.byLibrary`): it may too. A check with no build resolver -- `sngl doc`, the LSP's library path, `CapsFor` -- still resolves one, through the runner `internal/plugin` registers with `checker.RegisterLibraryRunner`, which is what lets library source import a library scheme.
- **`lib/x/c/` → `sngl:language/c`** — `link`, the directive a package writes to say which C header its `#[c.native]` declarations come from and the flags compiling and linking against it need; read onto `ir.Package.CLinks`, from which a Go target writes its cgo preamble (`ir.ReachedCLinks`). Also the conversions a C call's arguments cross through, `#[builtin]` functions `lower.CMarshal` finds by kind (`cString`, `cInt`, `cDouble`, `cBool`), and the owned `str` with its `free`. And the marks a `#[c.native]` function's parameters carry -- `context`, `release`, `type`, `static`, `outs` -- the `held` alias, and `NativeFlag`'s `cast` and `variadic`, each described in `design/nodes.md`.
- **`lib/internal/` → `sngl:internal/<name>`** — the compiler's own tier, importable only from lib source.

A package documents itself with a **package comment**: a run of line comments
at the top of its `doc.sngl`, separated from what follows by a blank line
(without the blank line it documents the declaration below it instead). The
text is markdown, and `sngl doc` renders it as the package description — so
adding a `lib/` directory with a package comment needs no code change.

**A parameter documents itself the same way**: a prop, event, slot or function
parameter written in a list across lines carries the line comments directly
above it, or with none the comment after it on its line (`ast.CommentDoc`, read
as `ast.Param.Doc()` and onto `ir.Prop.Doc`,
`ir.SlotDecl.Doc` and `ir.Param.Doc`). A comment opening with `TODO` documents
nothing. `sngl doc`, the docs site, the doc browser and hover all print it
beside the name, so a declaration's own comment says what the component is and
each parameter says what it takes.

**Only `doc.sngl` answers** (`checker.PackageDocFile`, enforced in
`checker.PackageDoc`), which is where Go's semantics are dropped: every file's
comment counting, in a load order nothing guarantees, published whichever file
header a directory listed first. It is also what keeps a stored file's
`// Code generated … DO NOT EDIT.` header -- what the `gir:` scheme writes for
gtk4 opens with one -- out of that package's description. A leading comment in any other
file is an ordinary comment about that file. Target packages
follow the same rule, each with a `doc.sngl` beside its source.

Packages import each other — `lib/ui/draw` is written against `lib/ui`, and `lib/ui` in turn against `sngl:time` and `sngl:family` — so they load lazily and memoized (`libPkg`), not in directory order. A lib package qualifies its dependencies rather than dot-importing them: lib source is registered into the checker's own symbol table, so a name it lifted would be indistinguishable from one it declared and would be re-lifted by a dot import of it. User packages do not re-export a dot import; lib packages must not either.

**A library load owns what it records.** Each `libCache` carries the
`ir.Builtins` its loads registered -- sngl:builtin's `list` and `map`, the
datetime and duration types, every intrinsic -- and the `declTables` its loads
wrote (type parameter symbols, body owners, nested funcs, interned anonymous
structs, inherited family props), and a check reads its own library's.
`ir.Published` is the process-wide copy every load also writes, for the phases
that hold no checker. A target package's own overrides are checked as part of
loading it (`mergeTargetExtensions`), so what one declares is the target
package's, and they are merged as the package loads, whoever loaded it, so
nothing writes a package another check can reach; what the merge reports is
a check's only where it builds for the target or imports it. What a load made
is frozen as the load lets go of the cache:
`ir.Freeze` sets `Frozen` on its packages, their root scopes and their
declarations, and the known writers -- a package root's bindings,
`AttachMethod`, `specializeComp`, an overlay install, a `Builtins`
registration -- panic on one (`ir.MustWriteDecl`). They ask the declaration
rather than its package, since a build's copy of a library declaration names
the package it came from; the cloner leaves the flag behind.

**The library is checked once per process** (`libhold.go`). A check finds
the cache for its targets in `processLibs`, keyed by each registered target,
whether it is available, and its `LibraryState` -- gtk4's GIR setting, which
decides the widgets it declares. A check substituting library source
(`LibSources`) or asking for a library of its own (`PrivateLibrary`, which a
test that strips what it checked takes) gets a fresh one, and
`EjectLibraries` drops the lot. A check holds its cache for reading from the
moment its checker is built, a nested check sharing the hold (`libHold`), so
the cache's tables need no lock of their own; a load trades that for the
write lock, looks again for what it was about to load, and before it lets go
resolves every macro's signature and mints every prop's symbol, which a
later check would otherwise write. A load that panics drops the cache from
the process, since it is half-written, and a check that panics lets go of its
hold (`TestCheckAfterAPanickingLoadFinishes`). What a load reported is replayed to each later check that reaches the
package (`replayLoad`), and a context a library declares is on that package
and adopted by the program (`adoptLibContexts`), as each check that loaded
its own library used to report and append them.
`TestConcurrentChecksAndBuildsShareTheLibrary` runs checks and builds at once
from a cold cache under `-race`; the writes it found were a program's check
storing a library macro's signature, an override's check re-storing a
library prop's type, and a build's sweep marking the library it was the first
to reach, which is why a load into a shared cache sweeps what it froze
before it lets go
(`ir.FreezeShared`, `design/architecture.md`). A library loaded part-way through a program's pass2 --
a root naming a target the build is not for -- is loaded with no
file of the program's current, or a file switch inside the load set the
package's import scope to the program's file
(`TestTargetLoadedByAnOutputBlockKeepsItsImports`).

**A directory import and a scheme's package are kept beside the library**
(`dircache.go`), keyed by the import root, the path or URI, the replace map
and the targets, and holding the digest of the source they were checked from
(`ast.Document.Digest`, which `parser.Parse` records). A later check reusing
one asks that its source is unchanged and that each directory package it
imported is still the one kept, read again and recursively; storing a new
version drops the old one and every kept package checked against it, which is
how an edit reaches the LSP's next check (`TestImportedPackagesAreKept`). Only
a package whose check is a function of those things is kept: one importing a
`go:` package, a plugin's output, a fetch or a directory under a scheme's FS
is checked every time, and so is one whose check reported anything of its
own. A hit does for the build what checking each package it reaches would
have: it memoizes them, adopts their contexts and replays the library loads
they reached (`useEntry`), since the build that kept one may have done all
three through another import. And a directory this build has already checked
into a package of its own -- under another replace map, so another key --
fails every kept package that imported a different one, or two versions of a
type meet in the program (`TestKeptPackageAgreesWithTheBuildsOwn`). A kept
package is settled and frozen as a library load is, which is why two imports
under one alias no longer chain the first package's scope onto the second's:
that wrote into whatever package the first import found. The resolvers parse with `parser.ParseShared`, which hands two reads of
the same bytes one tree while either is held: a hit still resolves the
package's source, and the `md:` site's was most of what a warm check of the
docs site parsed.

**An override belongs to the package that declares it.** A target package's
override of `sngl:ui`'s `text` goes in that package's `Overlay`, as a
program's does (`overrideMap`), and the cache publishes every library
overlay as one merged overlay it replaces rather than writes
(`libCache.targets`, `ir.Overlay.Merged`). A check reads it through
`overridesOf`, and records the one it saw on its package as `Targets`, which
`ir.InstallOverlay` installs on a build's copy ahead of the program's own and
`ir.Package.OverridesOf` reads off a checked package. So a later check may
load a target an earlier one never did without writing the declaration both
read, and the earlier check does not see it
(`TestFrozenLibraryTakesANewTarget`).

**Every phase after the check works on a build** (`ir.BuildOf`), since the
checked package and the library it reaches are what every later build reads:
`build.Emit` takes one for every target, `interp.Prepare` returns the one a
session or a test run uses, and the CLI's `dump` stages, the playground's
compile and generate, the docs preview, every snapshot path, the LSP's color
fold, the fixture fold and the test launcher each take one before the first
phase that writes. A build is a view of the checked package, not a copy of it
(`ir.Build`, `design/architecture.md`): it holds its own copy of each
declaration the target reaches and reads the rest where it stands. A
declaration the target does not reach (`ir.ReachedFrom`) stays the checked
one in the build's lists, and a pass that comes to need one copies it first
(`thaw`). TestGolden fingerprints the checked package, and the library it
reaches, around `Emit`; `-golden.fingerprint=each` names the build and the
objects it wrote. A build holds its own target's override entry on its
declarations and no other (`pickOverrides`): which targets a program's
packages override a library declaration for is the program's, and a key per
target, even an empty one, had the declaration read differently for two
programs of one target.

**A library declaration lowers the same for every program of a target**, or
is meant to: a target will hold more than one platform, and a library lowered
once is then shared by programs that do not know of each other. So a fact
about the program is not written on a library declaration. Whether a
component is built at run time is a set the build's package holds
(`ir.Package.RuntimeInstances`, asked as `ir.RuntimeInstance(pkg, c)`), where
a field on the component had a library component read differently in a
program that put it under a loop. A temp is numbered within the declaration
it is made in (`declCounter`), not across the build. A library function that
writes state calls a hook named for the function alone after the write, and
the hook's body is the program's (*Settle hooks*, `design/instances.md`). A
library function's local is renamed away from a top-level name only when its
own body reads that name (`reservedRenamer.readsOutside`): renamed away from
every top-level name the build holds, `height` was `height__l0` in the one
program that declared a `height`. A component built at run time numbers its
effects within itself (`effectState.number`), its state and functions being
the instance's own.

When a library declaration is folded is no program's to decide either. The
optimizer folds one where it stands once, when the build comes to hold it:
the target's packages are folded with the program's imports
(`ir.TargetPackages`), whether or not the program imports one, and a
declaration lowering reaches later is folded as the build takes its copy of
it (`ir.NoteReached`, which the build calls as it makes a shell and
`passLibFuncs` as it thaws a function; `optimize.foldReached`). A call folded
ahead of lowering is inlined from the callee's body as the build first held
it, not as its own fold left it (`evalCtx.inlinedBody`, `Config.pristine`):
`n.format()` settles against the call's `base` of 10 only while `_intText`
is still a call in `format`'s body, and which of two functions a build had
folded first was the program's. After lowering the callee is folded before
the call is. Lowering's own inliner of a builtin method reads the checked
body for the same reason (`inlineSettled`, `ir.Checked`). A library struct's
defaults are never folded: a literal that leaves a field out is written from
them (`unfoldedDefaults`), and a struct folded in the programs that reached
it early wrote that literal two ways. A declaration the build reaches by now
and did not when it was made is still the shared one, and is not folded
where it stands (`DeclInfo.Shared`): a test build reaches more, and wrote
the library every later build in the process read.

What is left is in `ISSUES.md` (*A library lowered once*).
A package var names the package that declares it (`Var.Pkg`), and
`promoteVars` takes each top-level var of another package a body names --
an import's, or a target package's, which the program imports none of --
into the program's `Vars`. As a promoted function stands for every
declaration of its name (`repointPromoted`), so does a promoted var
(`libVarKey`): a body thawed from the frozen library -- a placed node's
protocol function, a `#[gen.entry]` -- names the library's declaration where
the program's copy names the build's, and ReleaseTemps' second run of
LibFuncs meets one already promoted. Each reference is repointed at one
declaration, the build's copy, or a copy of the frozen one where the build
made none; two had C declare the var twice and write a thawed body's write
to an undeclared local, since C matches a package var by pointer
(`testdata/gtk4_keys_runs.txtar`, whose `@key` state is a gtk4 package var
that every gtk4 golden's program, importing no gtk4, also reaches).
A library struct the build declares (`promoteForeignStructs`) is treated the same
way when it is renamed. Every backend emits a struct by its name, so one
whose name the program also declares is renamed on the build's copy, taking
its package's last segment (gtk4's `Look` is `Look__gtk4`), and the program's
keeps its name. A promoted enum or unit shares that namespace and is renamed
the same way, on the build's copy (`ir.Of`): a program's own `measurement`
beside sngl:ui's had Go declare `Measurement` twice
(`testdata/bubbletea_unit_named_like_library.txtar`). Then every type naming any copy of that declaration is
repointed at the one the build declares, a copy of the frozen one where
that was all it had (`canonicalStructs`). gtk4's `_LookState`, frozen, held
the original `Look`, so C defined both and Go compared one with the other
(`cmd/sngl/testdata/struct_name_collides_with_promoted_runs.txt`). A frozen
foreign function's parameter still names the original, so C's release for a
held value reads the argument's type rather than the parameter's.
A library declaration is folded only where the build reached it as it copied
the library, and a protocol function lowering splices in later reaches a
struct whose declaration nothing folded: frozen, or copied and not folded for
this target. Its defaults name `false` and `null`, builtin consts, which a
backend spelling a field left out read as identifiers: C's `false_`, and "C
does not yet write a null" for an `option[Widget] = null`. So a field whose
default names a const (`ir.StructField.DefaultFolded`, false) is written out
folded by the literal leaving it out (`unfoldedDefaults`), and kept by one
the fold evaluates whole (`StructLit.HoldsOmitted`); the optimizer folds a
package's struct defaults before its bodies, so the program's own read as
folded (`testdata/select_under_tabs.txtar`, `gtk4_tabs_runs.txtar`).

A `#[builtin("kind")]` mark says which IR construct a declaration dispatches to, **not** which tier it lives in nor what the declaration is called — the builtin visual nodes are spread across tiers, `sngl:ui/nav`'s three in `ui/nav`, and `effect`, `context` and `boundary` in `builtin`. `boundary` is the case that makes the second half plain: it carries the `errorBoundary` kind, because the kind names the role and `ir.ErrorBoundary` is the construct it dispatches to, while the name a program writes is the declaration's own.

What compiler code reads *off* a marked declaration -- a nav page's `href`,
`gen.emit`'s `render`, a stack's `nav.current` method -- is the declaration's
own vocabulary, written once in `ir/builtinprops.go` and listed per kind in
`ir.BuiltinVocabulary`. `lib/builtin_vocabulary_test.go` holds each marked
declaration to declaring it, so a rename in `lib/` fails there rather than
leaving every reader finding nothing. A method is found by its intrinsic id
(`Component.MethodByIntrinsic`) and a rest slot's population by the slot's
declaration (`NodeInst.RestPopulation`), never by the name either is written
under.

`internal/checker/stdlib.go` parses the library at startup. User declarations shadow stdlib ones. Platform-specific component implementations live in that platform's own package; its source imports the stdlib under an alias and overrides through it (`import ui "sngl:ui"` + `component ui.vbox`), and the prefix is that alias, not a fixed name. The override names the target it implements by the package's own build-target node, unqualified — `component ui.vbox[platform]`, not `[android.platform]`: inside the package that declares it, saying the package name would say it twice. A program outside the package writes the qualified form, `[html.platform]`, because that is how the node reaches it.

**A target is its build-target node.** A platform package declares `#[gen.name("html")] component platform(…) build.platform`, a language package `component language(…) build.language`: the node is named for its tier by convention only -- it is found by its family and its mark (`ir.TargetNodeOf`) -- and `#[gen.name]` is the string the CLI and the Go registry match on (`ir.TargetNode`, `GenCaps.TargetName`). The same declaration is the option schema, carries the `#[gen.can]` marks and is the identity: `[platform]` and `[html.platform]` resolve to it (`resolveTargetIndex`), and read as a value it is a value of its family, `build.platform` -- the type `host` is declared with (`targetValueType`) -- folding to its name in the optimizer and the interpreter, so `host == html.platform` folds. There used to be a generated `const platform = "html"` mounted into every target package (`identityDoc`, `#[macro.identity]`), a second declaration that could disagree with the first. A build-target node without the mark is an error, as is the mark anywhere else, and so is a name another node of the same tier carries (`reportTargetNames`, run last over every loaded package, library nodes ahead of the program's so the program's is the one reported) or a target package's node naming anything but its own package: `none` may be both a language and a platform, and nothing else may be two things. Diagnostics name a node by `Component.DisplayName`, its target name, since every platform's node is called `platform`.

**A target reserves names in a const prop of its build-target node**: a
language its words in `reservedWords` -- Go's keywords and every predeclared
identifier, Kotlin's hard keywords, JavaScript's reserved words, written once
as `js.words` -- and a platform in `reservedNames` the identifiers its
generated code introduces beside a program's: a receiver (`m`, `c`), an import
alias (`fmt`, `tea`, `widget`), a field or method of a type it writes
(bubbletea's `width`), a local its `Update` declares (`cmd`, `msg`), and the
SNGL spelling of a name it capitalizes (`model` for Go's `Model`, `modifier`
for Compose's `Modifier`, which an explicit import outranks). Two names
because a build's options are one record, where a language's prop and a
platform's of one name would be one field. html's page script is JavaScript
whatever serves the page, so its default is `[...js.words, "state", …]`. A program
may set either on its artifact or host, which replaces that half for the build:
`passReservedNames` reads the target's merged options off `pkg.Outputs`
(`testdata/reserved_names_output_option.txtar`), and `FeaturesFrom` reads the
defaults into `Features.Reserved` for a build no root declares.

`passReservedNames` renames each declaration that took one, through the
per-build renamer (`range__r0`), and runs last; a node's `#id` cannot wait
that long, since passDeclarative turns a node into a local named by its ID
with no symbol behind it, so `passReservedNodeIDs` renames IDs right after
the inliners settle them. The rename follows the declaration: every Ident, a
LocalVar's and a loop's own name, a node's ID, a method's Receiver, and a
member selected off a component value -- which is how a test's `c.range` and
`c.go.click()` reach what they named. A struct field and an enum member keep
their names, being read by spelling (a route's path, a serialized record): Go
exports a field and JavaScript takes a keyword as a key, so only Kotlin escapes
one, in backticks, from its language's own default (`codegen.LanguageReserves`).
A prop keeps its name too, and html's factory for a component built at run
time binds each prop as a local, so one JavaScript reserves is bound under
another spelling (`javascript.SafeIdent`): `let default = props.default;` was
a page esbuild refused, `settings.kept` under a `for`
(`cmd/sngl/testdata/runtime_instance_reserved_prop_runs.txt`).
So does a host's declaration -- foreign, native, intrinsic, builtin -- and a
native's parameters, which Kotlin's `named` flag passes by name. Two more are
a harness's: a test function's parameters, which the test emitter spells in a
function of its own, and the component a test build is rooted at, which
`Options.RootComponent` names. `testdata/reserved_names.txtar` is the code and
`cmd/sngl/testdata/reserved_names_runs.txt` runs it on all six.

A component's own var or func that shadows a name the package declares at
its top level is renamed the same way, since a target holds both in one
namespace -- Android's test state class, html's state object -- where the
two were one member (`cmd/sngl/testdata/state_member_shares_a_name_runs.txt`).
A name the lowering synthesized (`__root`) is left to the lowering. And a
body's own local or loop variable named as one of its component's vars or
funcs, or as the package's top level, is renamed, since a target holds the
two in one scope there: a spliced override's `for var k, row = rows` read the
program's `row` it was handed, which a test build keeps as a Go package var
and a C closure captures by name
(`cmd/sngl/testdata/gtk4_test_runs.txt`).

**A target is its library package.** `sngl:platform/<name>` and `sngl:language/<name>` are `lib/platform/<name>` and `lib/language/<name>`, and the layout is the registration (`codegen/declared.go`), as `lib/x/scheme/<name>` is a scheme's: each directory is a `DeclaredPlatform` or `DeclaredLang`. Its Go, where it has any, is a generator registered by key (`codegen.RegisterNative`) and named by the node's `#[gen.native("html")]`; `LookupPlatform` and `LookupLang` resolve a declared target through that mark, once, and a node naming none generates nothing -- `none`, whose programs the interpreter runs. A package may import a library scheme, as a program may import `gir:`, whose package gtk4 declares from the host's introspection data.

The point is that the checker does not know where a package comes from: a lib/ directory or a scheme's handler. The last is how gtk4's widget set reaches it -- one component declaration per GTK widget class, generated from the host's introspection data -- and the first how the overrides written against it do. `nodeNative` reads `#[gen.native]` off the source rather than the checked package, since `Unavailable` is asked during a check and checking the target to answer would re-enter it.

A target that is unavailable contributes no package, which is a whole-package decision on purpose: `mergePlatformExtensions` walks *every* registered platform's source, so a platform loading overrides whose widgets it cannot also declare would report them as undefined in a build targeting something else. gtk4 is unavailable when its `gir` option names a file it cannot read; `DeclaredPlatform.Unavailable` asks the generator its node names.

**A build option is given its value as the check ends.** `#[build.opt]` sets `ir.Var.Option` on a const of the package, and `build.Check` writes what `--opt` said into the const's `Init` (`applyProgramOptions`) on the package the checker has just returned, before anything else holds it. So the interpreter, `sngl test` and every target read one value with nothing threaded to them, and an option folds as a const does. A value is parsed against the const's type there (`programOptionValue`); what type may carry the mark is `ir.OptionUnwritable`, asked once the initializer is checked, the type being the initializer's where none is written. `--opt` names a program's option ahead of a target's of the same name. `sngl test` configures no platform from `--opt`, so it hands them as `CheckConfig.ProgramOpts`. A mark on a const of a body was applied by nothing and is now applied (`registerConsts`), which is what lets the option written there be refused (`testdata/error_build_option.sngl`, `cmd/sngl/testdata/build_option.txt`).

**A platform is configured before the check, from the program's host as well as the command line.** gtk4's `gir` option decides what the `gir:` import declares, so it is a check-time option, and `build.Check` hands each `codegen.OptionConfigurable` the literal options the first host of it declares -- `true` and `false` read by name, since both are declared -- overlaid by `CheckConfig.Opts` (`--opt`). Only the command line configured it before, so a program whose host named a GIR was checked against the probed one and built against its own: a `#[moves]` the named GIR declared was not there to check, and its argument was freed (`testdata/gir_transfer_full.txtar`). A path is relative to the working directory, as `--opt`'s is.

The `#[builtin]` mark only stamps the kind on whichever IR the declaration
became. What a kind then *requires* — that a node kind names a component, that
a const kind names a const — is checked by `bindBuiltinRole`
(`internal/checker/builtins.go`), where the compiler stores the reference,
because that is where the requirement comes from. A duplicate mark is an error
there rather than a silent overwrite. Which declaration forms may carry a mark
at all is the AST's answer: a form implements `ast.Attributed`, and the parser
refuses a mark on one that does not.

**Built-ins are declared, not hardcoded.** The compiler identifies a built-in by
a `#[builtin("kind")]` mark on its `lib/` declaration, never by matching its
name — so every built-in is shadowable by a user declaration of the same name.
Type kinds (`int`, `color`, `datetime`, `list`, `option`, …) mark a struct;
node kinds (`errorBoundary`, `effect`, `context`, and
`sngl:ui/nav`'s `navStack`, `navPage`, `navLink`) mark a component, and the checker dispatches a visual node to the matching IR construct
off the mark. Six family kinds mark a *family* — itself a component, but one
that is never rendered: `familyOfFamilies` (the family of families), `familyRoot` (the
family a package body accepts), `familySpan` (the rich-text family), `familyShape`
(the drawing family), and `familyLanguage` and `familyPlatform` (`sngl:build`'s two
build-target tiers). Each is a family the compiler itself has to name — to
know what a family is, to check the body against, to know which node is a
rich-text flow, to know which node is a canvas, to know which node is a
target and of which tier (`ir.TargetTier`) — and every other family it
compares by declaration alone. Marking them is what keeps `ir.go` from holding
a package URI and a name for each: `ir.IsShapeFamily` and its siblings read
`Component.Builtin`, so a family may be renamed or moved and a program's own
`shape` family does not become the painted one. The widget family carries no
mark: no pass lowers it specially, and a family needs one only where a pass
does -- `ui.node` used to carry `treeNode` so that a span could be told by
elimination (a family, not the widgets, not the shapes), which every new family
would have been misread as.
The mark is declared in `lib/internal/marks` and implemented in
`internal/checker/marks_impl.go`; kinds are `ir.BuiltinKind`.

**sngl:builtin marks itself with private macros**, and imports nothing but
`sngl:build`. `lib/builtin/marks.sngl` declares `_builtin` and `_intrinsic`
-- the same implementations as `marks.builtin` and `marks.intrinsic`, returning the package's own `_Macro` -- so an ambient package
does not reach the compiler's tier, and its underscore names are no program's
to write. `_builtin` takes an enum member written bare, `#[_builtin(int)]`,
so its signature names none of the scalars its marks make; `_intrinsic(id string, …)` does name one, which resolves because a struct's kind is read off
its source as it registers (below).

**Marks run once the package is registered.** pass1 queues every mark it
meets (`afterMarks`, `internal/checker/marks.go`) and runs the queue after the
last declaration registers and before the initializers -- const, package var,
context default -- that may read what a mark said. So a mark may name a macro
its own package declares anywhere, with no registration order to arrange, and
a check that reads a mark is queued behind it: the intrinsic-with-a-body rule,
a const with no value, and what `finishFamilyMarks` asks of
`family.eventless` and the gen marks. Outside pass1's registration a mark runs
where it is met: a var of a view's block runs its own as it is declared
(`applyLocalMarks`), which refuses any but `#[macro.untracked]` where it used to
ignore them all. Two things registration cannot wait for, and both are read
off the source rather than by running a mark. A struct's or family's
`#[builtin]` **kind** (`writtenBuiltinKind`, stamped by `stampBuiltinKind`):
`list[T]` in sngl:builtin's own signatures resolves to the kind's
constructor, and a family's members, registered after it (`familiesFirst`),
are measured against the family of families (`bindFamily`). The mark then binds
the role and refuses a kind the stamp did not read. And **publishing**
sngl:builtin's `list` and `map` (`publishBuiltinStruct`): `ListOf` attaches
the published one to every list type, so published after the marks, the
package's own signatures attached the previous build's and chained every
build's library to the last. One more reader that is not a function: a scope
notes a wildcard symbol when it binds it, so a component's wildcard is noted
again once its mark has set the pattern (`Scope.NoteWildcard`).

**A mark's arguments are constants, in a form each parameter's type
says** (`markArgKind`, `readMarkArg`): a string (names of package consts
resolved, `ast.EvalStringWith`), an int, `true` or `false`, an enum member
written bare, a list of enum members -- a trailing rest of bare members, or a
list literal by name -- and a `list[string]`, a list literal of constant
strings by name or position (`argStrings`, read with `markArgs.Strings`;
anything else is "expected a list of strings"). The rest rule stays a list of
enum members': a `list[string]` is always a literal.

**A scalar's name is read off that source, not a table.** `bool`, `int`,
`string`, the sized numerics and the rest are each a `#[_builtin(kind)]`
struct, and `scalarUniverse` (`internal/checker/universe.go`) reads them off
sngl:builtin's parsed documents into the base scope `checker.NewSymbolTable`
builds, as the singleton `ir.ScalarType(kind)` stands for. That is what the
packages checked before sngl:builtin is in scope -- `sngl:build` and what it
imports -- resolve `string` against. Afterwards the name finds its
declaration, which `scalarOf` reads the same type off, and a program's own
declaration shadows both; a conversion `int16(x)` is any symbol `scalarOf`
answers. There is no list of scalar names in Go.

**Macros are not ambient.** A macro package is imported like any other:
`#[family.crosses]` needs `import "sngl:family"`, and `#[marks.builtin("...")]` and
`#[marks.intrinsic("...")]` need `import marks "sngl:internal/marks"` — which
is why every `lib/` file carrying a mark declares it. The alias is an
ordinary file-scope binding, so the mark follows it: `import t "sngl:family"`
means `#[t.crosses]`.

**Write the qualified form.** A dot import stays legal and supported — with
`import . "sngl:internal/marks"` the mark is the bare `#[builtin("...")]` —
but the repository's own source no longer uses one, so that what a reader
learns from is the qualified form. The alias is the package's last path
segment (`marks`, `ui`, `seq`, `draw` for `sngl:ui/draw`). `sngl:builtin` is
unaffected: it is ambient rather than dot-imported, and it is how `int`,
`string` and `color` are named.

A lib package may carry macros alongside its declarations — `sngl:family`
ships the `none` mark next to the `one` count — so the
`sngl` scheme is checked against the `lib/` layout alone: a directory is what
makes a package exist, macro-only ones included. `sngl:internal/<name>` is
the compiler's own tier: a package there may contribute macros, declarations,
or both. `internal/marks` declares only macros; `internal/ir` declares `Macro`,
the type a macro returns, and the flag enums the marks take.

Notable stdlib packages:

- **`i18n`** — translatable strings via `$"..."` syntax, lowered to `i18n.trInline(key, template, args)`. Supports ICU MessageFormat: plurals (`{n, plural, =0{...} one{...} other{...}}`), selects (`{x, select, key{...} other{...}}`). Manifest-backed translation; runtime locale from `LC_ALL`/`LC_MESSAGES`/`LANG`. Runtimes live in `pkg/{go,js,kotlin}/i18n/`, and C's in `pkg/c/runtime/sngl_i18n.c`: Go's template walk ported, so a placeholder, a quote and a plural's `#` read as Go reads them, over ICU for a plural's category, a number and a date -- ICU4C through pkg-config, and on Windows the `icu.dll` it has carried since 10 1903, whose C API MinGW links with no header (Jonathan's call over gettext, which formats no number). It ships with the manifest as an array of its bytes only where a program translates (`clang.I18nRuntime`); the `i18n_*_runs.txt` scripts run both C platforms. Go imports the runtime where an emitted spelling names it, as it does every package: `ir.Package.UsesI18n` counts a method of a component a test build rooted elsewhere never emits, and the import it raised was unused (`cmd/sngl/testdata/i18n_test_build_runs.txt`). Direct formatters: `i18n.numberInt`, `i18n.numberFloat`, `i18n.date`, `i18n.time`, `i18n.datetime`, `i18n.select`.

  **A translation's arguments are a struct**, a field per placeholder:
  `i18n.format(t, {name=n})`. `tr`, `trInline` and `format`
  take them as a type parameter constrained to a struct, `[A anyStruct]`,
  which an anonymous struct literal binds and which refuses anything else;
  `$"..."` builds
  the same literal. Every runtime takes a string-keyed map, which only the
  emitted code holds: the IR keeps the record, and each language spells its
  runtime's map from the literal's fields (`codegen.RegisterRecordSpeller`,
  reached through `codegen.EmitIntrinsicCall`). `lower.RecordArgs` -- at the
  start of `optimize.Optimize`, and as the always-on `RecordArgs` pass --
  makes the argument of each intrinsic `ir.RecordArg` names a literal: any
  operand that is not one is read a field at a time with a spread site, so
  passSpreadOnce evaluates a computed one once. Such a literal names no
  declaration for the shake (`walkNames`), since nothing declares a struct
  for it. The interpreter reads a struct as the map. An `option` argument is
  its value, or the empty string where it is null, which each runtime decides
  rather than the emitted code: Go's (and the interpreter's, which is Go's)
  `optionValues` dereferences a pointer and blanks a nil, JavaScript's
  `argGet` blanks a null, and Kotlin's `?: ""` already did
  (`testdata/i18n_option_arg.txtar`). A **unit or a color** is not left to them:
  RecordArgs makes the field the text `"{d}"` is (`ir.DisplayText`), and the
  literal the anonymous struct of the fields it then has, which C declares.
  Each runtime was given the target's own value and wrote it as the host
  does, `1.1s` for `1100ms`
  (`cmd/sngl/testdata/i18n_unit_text_runs.txt`), and a translucent color as
  CSS's `rgba(…)`, a struct or a map (`color_string_runs.txt`).
  **A template is written in backticks**, or with its braces escaped: a
  double-quoted string is interpolated where it is written, so `{name}` was
  gone before i18n read it and the arguments were read by nothing. An
  interpolated `tr` key or `format` template is a positioned error for that
  reason (`error_i18n_args.sngl`, `i18n_struct_args.txtar`,
  `cmd/sngl/testdata/i18n_struct_args_runs.txt`). `select` keeps a
  `map[string, string]` -- its keys are data matched at run time -- and
  `PluralKey` stays a declared type, so the predeclared keys and
  `i18n.exactly` are the only ways to write one. html publishes its i18n
  runtime on `window` in test mode, as it does the page's functions: a test
  module is bundled beside the page, and an i18n call the optimizer inlined
  into a test body named nothing there.

  **A test that sets the locale reads the program's words in it, on every
  target** (`cmd/sngl/testdata/i18n_test_locale_runs.txt`):
  - An entry point is an intrinsic with a body, and `passCallDefaults` fills
    its defaults as any function's, since its emitter stands in for the body
    and reads every parameter by position.
  - The interpreter runs an entry point's body, which reads the `locale`
    context and hands it to the primitive, and answers only the primitives
    by id. It translates against the `i18n.manifest.json` beside the
    package's source (`pkg.SourcePath`).
  - android's Robolectric test loads the manifest before it mounts the
    screen, as `MainActivity.onCreate` does, since the test never runs
    MainActivity.
  - JavaScript emits a test body's entry-point call with the locale NoContext
    threaded, as Go does.
  - Every Go target embeds the manifest beside the program it writes
    (`golang.EmitI18nManifestEmbed`): gtk4 and win32 wrote none, and a plural
    a fold could not answer read the source's words.
  - A manifest that does not parse as one is an error of the check
    (`build.Check`), read with the runtime's own `LoadManifest`: every target
    reads it, the C ones whether or not the program translates, and each
    generator used to report it as its own fault
    (`cmd/sngl/testdata/check_i18n_manifest_malformed.txt`).

## HTTP and JSON

**`sngl:json` reads text as a declared type and writes a value back**:
`json.decode[T](text) async.Result[T]` and `json.encode[T](v) string`. The
type is its own schema -- a struct an object of its fields, an `option` a key
that may be missing or `null`, a `list` an array, a `map[string, V]` an
object of any keys, an enum carrying nothing its member's name, `datetime`
and `time.date` RFC 3339 text. A key the type does not name is ignored, a
field that is no option and has no key fails, writing leaves an absent
option's key out and visits a map's keys in order. A failure is a `decode`
`async.Failure` whose message every target words alike: `not JSON`,
`$.genres[0].rank: want an integer`, `$.name: missing`
(`testdata/json.sngl`, `cmd/sngl/testdata/json_runs.txt` on all six).

**A name on the wire is a fact about the format**, so it is the format's
mark: `#[json.identifier("page_count")]` on a struct field or an enum
member, `#[http.identifier("page-size")]` on a query struct's field, landing
on `ir.StructField.JSON`/`.HTTP` and `ir.EnumMember.JSON` and read by an
encoder alone (`WireName`). An enum member takes marks as a struct field does
(`EnumBodyItem = { MacroAttr } EnumBodyDecl`), and a comment on a body item's
mark line stays on it, as a declaration's does.

**`sngl:http` makes a request**: `send(method, url, query, headers, body)`
and `get(url, query)`, both `#[intrinsic(…, async)]` and answering
`async.Result[Response]`, a failure only where no response arrived
(`transport`, `timeout`); a status is read off the `Response`, whose header
names are lowercased. `Response.checked()` is SNGL -- 2xx the response,
401/403 `auth`, other 4xx `request`, 5xx `server` -- so every target
classifies alike, and `pathEscape` is a `const func` the optimizer folds.
**A query is a struct**, a field per parameter: an absent option left off, a
list repeating its key, everything else written once, every byte but the
unreserved characters percent-encoded. `get` is an intrinsic rather than a
SNGL wrapper over `send` because a generic wrapper hands the intrinsic a `Q`
that names a type parameter on a target that emits generics, and the encoder
needs the struct.

**A test reaches no network unless it says so.** `send` and `get` take a
last parameter, `hook`, defaulting to the context `answer`
(`#[builtin("httpAnswer")]`), an `option[func(r Request) option[Response]]`:
where it holds a function, each language's codec hands it the request, the
url spelled with its query, and its answer is the response, a null failing
the request as `transport` ("no answer for <url>"). passCallDefaults writes
the default at each call, since a context is read where the call is, though
an intrinsic with no body is otherwise left as written
(`fillContextDefaults`). Nothing a program that ships does provides it, so it
folds to `null` and every codec emits what it did before. A test build starts
each test as if its first statement were `t.setContext(http.answer, _closed)`
(`lower.passTestAnswer`, the interpreter's `testAnswer`), `_closed` being the
`#[builtin("httpClosed")]` function answering null, and a test that means the
network sets `http.network`, which is `null`. Nothing in the program names
`_closed`, so `ir.Reached` follows it from `answer`; unreached, a build has no
shell of it and passContext wrote its body into the library. Getting there took a context's
marks applied (`registerRootContextDecl`), a library function taken as a
value promoted (passLibFuncs), and a library struct a function type or the
program's own signature names declared, once per declaration
(`promoteForeignStructs`). On html a test's setup runs before the page boots,
and a function it names is a lambda calling it once the page has
(`deferFuncRefs`). `cmd/sngl/testdata/http_answer_runs.txt` runs it on
every target.

**What has no wire form is refused at the call** (`checkCodecCall`,
`ir.CodecProblem`): a function, a unit, a payload enum (not yet), a map keyed
by anything but a string, two fields written under one name, a query field
holding a struct (`testdata/error_json.sngl`).

**A generic body may encode its own type parameter**, which `sngl:store/settings`
needs: `kept[T]` writes its `T`. The body is checked with the parameter open
(`ir.CodecProblemOpen`), and each call or node binding it is checked at the
type it binds, through the generics between (`ir.GenericCodecs`,
`checkGenericCodecs`). Every codec reads the type at the call, so no target
emits such a body once: `passMonomorphizeCodecs` copies a function per
binding on every target, JavaScript included, after the splice that binds
a generic component's calls, and `instantiateRuntime` copies a component built
at run time where a codec reaches its parameter. The interpreter has no
copies, so a frame holds its bindings (`Env.types`): a call reads them under
the caller's before its arguments run, and the callee's frame takes them,
since a function with no result runs in its caller's scope, where two
generics may each name a T (`testdata/json_generic.sngl`,
`testdata/json_generic.txtar`).

**Every language renders one plan** (`ir.PlanCodec`): the type's shape and
each field's and member's wire name, every struct and enum once so a type
holding itself points back at its own. Go hands it to `pkg/go/sngljson`,
which reads and writes the program's own types by reflection, and makes the
request with `pkg/go/snglhttp`; JavaScript to a page helper
(`javascript.CodecHelperJS`, published on `window` where a test calls it);
Kotlin to `SnglCodec`, written beside MainScreen.kt
(`codegen/platform/android/codec.kt`, org.json and `HttpURLConnection` on
`Dispatchers.IO`), whose descriptor also builds and reads each struct. A
Kotlin codec is typed by its value, `SnglCodec<T>`, built from a factory per
kind (`SnglCodec.list(SnglCodec.int())`), and a struct is built from
`a.at(i)`, which the constructor parameter types, so the generated code holds
no cast: it was `a[i] as List<T>`, unchecked, and a pokedex build warned
about it ninety times. Each integer width is its own factory, since a `Byte`
or `UInt` field decoded as an `Int` failed its cast; the
interpreter walks the plan over its own values (`internal/interp/codec.go`).
**A build declares each type's codec once** (`codegen.CodecsOf`), beside its
types and named after them (`codegen.CodecName`), and every call names it;
written at the call, a pokedex request built twenty-one descriptors each time it
was sent. A type JSON and a query both write has one for each, since a field's
name differs, and types that reach each other are declared together before any
is filled in. JavaScript keeps a generic's declaration, so the name carries the
type arguments, and an inline enum's carries a hash of its wire names where they
are not its members' (`testdata/codec_shared.txtar`). What a request's failure
becomes is one function too, `snglResponse`, generated because it answers the
program's own `Result`.
**C has no reflection to hand a descriptor to, so the plan is functions of
the file** (`codegen/lang/c/codec.go`): a decoder, an encoder and a query
writer per type, keyed by its type token and declared ahead, so a type
holding itself calls its own. They walk a tree `pkg/c/runtime/sngl_codec.c`
parses and write into its buffer, which word a failure as every target does
and write a float as Go's encoding/json does, and what they make is the
turn's. A request is a function of the file per call, its arguments its
parameters, so the IR built around the call (the hook, the Result) reads
them by name. It calls `sngl_http_fetch` (`lib/language/c/rt/sngl_fetch.c`),
which waits for the answer over whichever client answers
`sngl_http_start`. C has no thread to wait on, and its arena and kept
blocks are no thread's to share, so what a wait is moved to runs on the
loop's thread on a stack of its own (`sngl_work_start`,
`pkg/c/runtime/sngl_work.c`: ucontext, or a fiber on Windows), with its
own arena and catch points; a wait there gives the loop back until the
answer wakes it. The waits first nested instead, each running the loop
inside it, so a page asking for a request a row finished each only after
those begun inside it: the Pokédex's Moves tab, 237 moves of Mew's, saw
none until the last arrived. A wait off a work's stack -- a test, a
handler calling the request itself -- still runs the loop inside it. The
turn stays open while a work waits, as it did while a nested wait ran, so
what the work read before its wait is there after. C's own client is
libcurl's (`sngl_http.c`, every request on one thread driving one multi
handle, its answer posted back), which `clang.HTTPRuntime` ships where no
platform link ships the header; gtk4's link ships it, so its pictures are
fetched by it in either language, and win32 ships the header with its own
WinHTTP client (`design/win32.md`). A Go program links `sngl_http.c` for
its pictures and never the wait, which is why the wait is a file of its
own. `json_runs.txt`, `http_runs.txt` and
`http_answer_runs.txt` run both C platforms.
The `Result` the call answers is built by translating IR around the names
the runtime handed back (`codegen.ResultOK`, `ResultFailed`, `HostValue`), so
each language's own spelling names the Result, Failure and Response.

**A call that waits waits as an async function does.** Go runs it off the
drawing thread through passAsyncOffload (a test waits where it calls, being
entered by the harness), JavaScript awaits it, and **Kotlin suspends**: an
async function is a `suspend fun`, an async test body runs in `runBlocking`,
and a handler lambda or an effect's mount that waits is started on the main
dispatcher by `SnglCodec.start`, whose `return` leaves the coroutine; a
function literal that waits, called where it stands -- an adapter's
`fetch=func(k) => call(k.a, k.b)` spliced into the mount -- is written in
place as a `run` block binding its parameters (`waitingLiteralCall`), since a
Kotlin lambda is no suspend function; and a test build's wait for idle also
waits for what `start` began. A test
waits for what a handler's request writes with `t.wait`, which Go now lowers
too (gtk4 pumping its loop meanwhile and bubbletea running what was posted,
`golang.LowerTestFile` being handed the platform).
`cmd/sngl/testdata/http_runs.txt` runs requests, a waiting handler and an
`async.query` over a request on six targets against the
server the script harness runs at `127.0.0.1:47819`
(`internal/testhttp`), and `testdata/http_json.txtar` is the code.

Three general things it needed. A method a library declares on a struct of
its own is promoted into the program like a library helper (`passLibFuncs`),
and `ExprCtx.Resolve` never answers a bare name with a struct's or an enum's
method, which made a local `checked` a Model field. **A generic library body
spliced at bound types names enum instantiations Monomorphize never saw**,
so `MonomorphizeEnums` copies them after the inliners, finding a copy the
first run made through `EnumDef.InstanceOf`. And a generic call's arguments
are inferred from what they state rather than under the call's own expected
type, an argument whose parameter names no type parameter binding nothing
(`testdata/generic_call_argument_unexpected.sngl`).

### A question to the user

`Alert.confirm` was `true` on every target but html, so the action it guarded
ran unasked. It is an async intrinsic now, waited on as a request is, and a
target with no emitter for it declines the build at the call
(`RequireIntrinsicFallback`): nothing answers in the user's place.

- **fyne** `fynelayout.Confirm`, a `dialog.ShowConfirm` over the window in use,
  posted from the goroutine that then waits on a channel.
- **gtk4 and win32**, in both languages, the runtime's `sngl_ask`: a
  GtkAlertDialog (GtkMessageDialog before 4.10) or a `MessageBoxW`, whose own
  loop goes on handling the program's messages. Go waits on a channel
  (`snglConfirm`, the shim); C gives the loop back until it is answered
  (`sngl_work_ask`).
- **bubbletea** `tui.Questions`, a modal the program's View draws over the
  content and whose keys its Update hands over first, ctrl+c aside. The
  questions are the program's and not the Model's, since a handler waits
  holding a snapshot of the Model.
- **android** `SnglConfirm` (`confirm.kt`), questions every screen draws as an
  AlertDialog, `ask` suspending until one is answered.
- **html** `confirm()`, which blocks the page, as the browser means it to.

No window on screen to ask in answers no. A test answers through the context
`dialog.answer` (`#[builtin("dialogAnswer")]`), handed to each call as its
`hook` as `http.answer` is and set by the same pass (`ir.TestAnswers`): a test
starts out cancelling, so one of the confirmed path says so, and `dialog.ask`
puts the dialog up. `cmd/sngl/testdata/dialog_confirm_runs.txt` answers from a
test on every target, and `dialog_confirm_asks_runs.txt` presses the buttons of
the dialogs themselves.

### Telling the user

`Alert.toast`, `info`, `warn` and `error` answer nothing, so a handler goes on
past one. gtk4 and win32 printed them to stderr in Go and declined them in C;
both now call the runtime's `sngl_alert`, which copies the message and posts
itself, so work off the drawing thread may call it (`codegen.RegisterShimDialogs`).

- **A dialog is a window of the runtime's own, without a loop.** GtkAlertDialog
  shows no icon, and `MessageBoxW` runs a loop until it is answered, so a
  second one would hold the first open. gtk4's is a GtkWindow destroyed with
  the one it is over, win32's a dialog it owns, so neither outlives it.
- **A dialog is put over the program's window, never over another dialog**
  (`sngl_window_in_use`, `window_in_use`), which would take it along when it is
  answered. One whose window is hidden stands for no window: the next goes over
  another that is up.
- **A dialog fits the screen, its OK within it**, whatever the message: a word
  longer than a line breaks, and a message too tall scrolls. win32 asks for the
  work area; GTK has none to ask for, so gtk4 keeps to two thirds of the
  monitor.
- **A toast goes after three seconds**, as fyne's and html's do: a GtkPopover,
  or win32's tooltip control. Each is one of its own above the last. A popover
  that grew once mapped was taken down by GTK, and one left on a hidden window
  hung the program when the window was shown again, so it goes as its window is
  unmapped.
- **With no window on screen, and in a test, it is a line on stderr.** The
  build decides for a test (`codegen.BuildsTests`): a win32 test's window is
  shown, if on no display.

`cmd/sngl/testdata/dialog_alert_shows_runs.txt` reads each off the screen in
both languages, and `dialog_alert_long_runs.txt` the ones that would not fit.

`File.pick` and `File.pickFolder` answered `""` everywhere without asking, so
they have no emitter and decline the same way
(`cmd/sngl/testdata/file_pick_declined.txt`).

## gRPC

**The marks are the schema, and each language writes the bytes.**
`#[grpc.message]`, `#[grpc.field(number, kind)]` and `#[grpc.value]` land on
`ir.StructDef.Proto`, `ir.StructField.Proto` and `ir.EnumMember.Proto`, and
`ir.PlanCodec(t, ir.CodecProto)` is the plan a backend renders: each field's
number and resolved kind (`ir.ProtoKind`, a list's its element's), each
struct's message name. A payload enum a message holds is a oneof, a
`CodecOneof` node whose fields are its members, each carrying one numbered
by `#[grpc.field]` on the member (`ir.EnumMember.Oneof`); its first member
carries nothing and is the oneof unset, and a member set is written even
holding its zero. `grpc.call[Req, Resp]` reads two types, which
`ir.CodecUses` names for the checker and the generic reach, and
`ir.CodecProblem` refuses a field no mark numbers, a number twice, a kind
the type cannot be written as, a list of lists and a map keyed by anything
but a string (`testdata/error_grpc.sngl`). A backend wanting protoc's own
generation instead has `descriptor`, a constant at every call the importer
writes.

**Go writes code, not a descriptor** (`codegen/lang/golang/proto.go`): a
writer, a reader and a zero per message a call reaches, and a number and
member lookup per enum, each field a protowire call over the program's own
Go struct, emitted once as helpers (`HelperSet.Proto`) -- so a call costs
what protoc-gen-go's would, with no message object between and no
reflection (`testdata/grpc_go.txtar`). `pkg/go/snglgrpc` carries the bytes,
framed as gRPC over x/net's HTTP/2, one connection per server: grpc-go links
x/net/trace, whose html/template's reflective method call kept every
exported method in the CLI (`cmd/sngl/reflectmethod_test.go`); the interpreter walks the same plan over its own values
(`internal/interp/grpc.go`). proto3 is followed where it decides: a scalar
holding its zero is not written, a repeated scalar is written packed and
read either way, a map is written in key order, a field with no record reads
as its zero, and an enum number the type does not name is a `decode`
failure.

**Kotlin writes code too** (`codegen/lang/kotlin/proto.go`): `SnglProto`,
a writer and a reader per message over the program's own data classes and
a number and member lookup per enum, beside `SnglGrpc`
(`codegen/platform/android/grpc.kt`), the wire writer and reader and the
transport. The transport is OkHttp's HTTP/2 -- prior knowledge for
`host:port`, ALPN for `https://` -- framing the call itself, the status
read from the trailers or, for a call refused before answering, the
headers. grpc-java was the alternative, and brings protobuf-java and Guava
to carry bytes the program already writes; OkHttp and okio are two jars,
added only to a program that calls gRPC, in the Gradle scaffold
(`scaffoldData.HasGRPC`) and in the gradle-free build's closure
(`androidtc.Combo.GRPCLibs`, which `resolvelibs` resolves as what OkHttp
adds to the combo's own and refuses to let it move a version the combo
pins). A Kotlin integer narrower than the wire's -- an `int` is Kotlin's
32-bit `Int` -- is range-checked, and a value past it is a `decode`
failure, as sngl:json's is, never a different number; the import gives a
64-bit field an `int64` or a `uint64`, a `Long` or a `ULong` there, so it
reads whole. `testdata/grpc_android.txtar` builds the APK and
`cmd/sngl/testdata/grpc_runs.txt` runs the calls under Robolectric.

**A failure's kind is SNGL's**: the runtime hands back the status number as
the code, and `grpc.classify` turns it into the name and the kind, so every
target classifies alike. Go and Kotlin call; any other language is refused
before its generator runs (`build.refuseGRPC`,
`cmd/sngl/testdata/error_grpc_target.txt`), where the generator would have
panicked on an intrinsic it has nothing to write for. Not yet: metadata,
deadlines, credentials beyond `https://`, a test answer in the network's place
as `http.answer` is.

## SQL

**A statement is untyped at the runtime and typed by the codec.**
`sql.query(engine, source, text, args, columns, kinds)` and `sql.exec` are
`#[intrinsic(…, async)]`, their arguments a JSON array and a query's rows a
JSON array of objects keyed by `columns`, which `json.decode` reads as the
program's own struct. So each language's runtime is one call holding no type
of the program's -- `pkg/go/snglsql` for Go and the interpreter,
`codegen/platform/android/sql.kt` (`SnglSql`) for Kotlin -- and a row is
checked by the codec every target already holds rather than by a reader per
struct, as gRPC's are. `kinds` is the one thing a row's JSON cannot say: a
`bool` SQLite or MySQL stores as a number, and a `datetime` or `date` SQLite
stores as text in whatever form wrote it, each normalized to what the codec
reads. `argKinds` says the same of the arguments, for an engine wanting one
as something other than its JSON: MySQL refuses RFC 3339's `T` and offset in
a `DATETIME`, so its driver hands a `datetime` over as a time
(`snglsql.Driver.Arg`).

**The engine is a literal at the call, and picks the driver.** Go names the
engine's own package, `snglsqlite.Engine`, rather than importing it blank:
the driver registers itself there, so a program querying SQLite links no
PostgreSQL driver, and a blank import lost its blankness where a test's
imports are gathered (`testdata/sql_go.txtar`). The interpreter finds a driver by
the engine's name and links none itself: `sngl` links all three
(`cmd/sngl/sql_drivers.go`), as do the root's tests, so the dozens of other
test binaries that link the interpreter compile no SQLite. SQLite is
`modernc.org/sqlite`, PostgreSQL pgx and MySQL go-sql-driver; a SQLite pool
holds one connection, since each of several would open its own `:memory:`.
Android reaches SQLite alone, through the platform's `SQLiteDatabase`, and
`build.Refuse` refuses another engine there. `rawQuery` binds strings only,
so a query's arguments are bound by type in a `CursorFactory`, which is
handed the `SQLiteQuery` before it runs; an `exec` reads `changes()` and
`last_insert_rowid()` in the statement's own transaction, which holds one
connection. A lifetime ended before or while a statement runs answers
`cancelled`; the statement itself runs to its end, since `SnglCodec` keeps a
lifetime's aborts to itself.

**A source is opened once and kept.** `:memory:` and any name after it,
`:memory:books`, is a database of its own per name on every target, which is
what lets each test hold one; a relative path on android is under the app's
database directory once `MainActivity` hands `SnglSql` its context.

**A failure's kind is SNGL's**, as gRPC's is: the runtime hands back the
database's code -- the SQLSTATE where it has one, SQLite's primary result
code name (`SQLITE_CONSTRAINT`) where it does not, Android's exception class
read as that name -- and `sql.classify` turns it into the kind
(`testdata/sql_classify.sngl`). Go and Kotlin run a statement; any other
language is refused before its generator runs, a statement in an imported
package's function included (`reachedCalls`), and a test run skips the file
naming why (`build.Refused`, `cmd/sngl/testdata/error_sql_target.txt`).

## Settings

**A setting is an option var a component binds** (`lib/store/settings/settings.sngl`):
`settings.kept(name="language", default="English", value=&language)` leaves
the var null until the store answers, loads the stored value, or `default`
where none is, on mount, and saves from `@update` only what differs from what
it last loaded or saved (`held`), so loading writes nothing back and a reader
who never chose keeps following `default`. It took a plain var whose
initializer was the default and showed it for the first frame on every
target, as if it were the setting; null says "not yet", which a store that
answers late (DataStore, a server's cookie) can keep saying as long as it
takes, and the program chooses what to show meanwhile (Jonathan's call). `kept`, `load` and
`save` are SNGL over `sngl:json`, which needed a generic body to encode its
own T (*HTTP and JSON*).

**Whether a store keeps its values in memory is a compile-time fact, not a
runtime gate.** `sngl:internal/store` declares two build-only intrinsics
(`#[intrinsic(..., build)]`) the optimizer folds and no target emits:
`store._ephemeral` is true for a test build (`codegen.BuildsTests`) and the
interpreter and false for a shipped program, and `store._app` is the
application's name (or `sngl-app`), which a store that names a platform place reaches as a
literal. The fold is seeded in `optimize.newCtx` from the build's language and
platform, so each build's dead-code elimination drops the branch it does not
take: a shipped program carries no in-memory fallback, and a test carries no
platform call. This is what used to be a runtime "opened" bit a `main` flipped
and the library read; moving it to build time is what let the keyring go in
without a wrapper (below) and settled test-safety without one.

**Where a settings value lives is two intrinsics and a var.** `_read` and
`_write` are answered per language: Go by `pkg/go/snglsettings`, Kotlin by
`SnglSettings.kt` beside the screen, JavaScript by `localStorage` under
`sngl.settings/<scope>/<name>`. The memory store is `memory`, a package var of
`lib/store/settings`, which every target holds as the program's own state
(`lower.promoteVars`), and the interpreter at the program's root
(`importedVarOwner`): it read another package's var from its initializer on
every access, so a write went nowhere a later read looked. `load` and `save`
branch on `store.place == Place.memory || build.ephemeral()`, so a test and the
interpreter keep values in `memory` and never read `_read`/`_write`, and each
test starts with none.

**A shipped program's `main` installs the platform's place**, so the folded
`_read`/`_write` have one to reach: a Go `main` calls `snglsettings.Open` (gtk4,
win32 and bubbletea a JSON file in `os.UserConfigDir()/<app name>`, fyne its
Preferences, made with `app.NewWithID(<app name>)`), android's MainActivity
calls `SnglSettings.init`, and a C `main` calls `sngl_settings_open`
(`clang.OpenSettings`), whose file is Go's: settings.json in the same directory,
so a program built in either language reads what the other kept. A test build
never reaches these -- `build.ephemeral()` folds its guard away -- so no flag or
`__snglSettingsInMemory` says it is one. `codegen.UsesSettings` gates the Open
call, so a program keeping no settings emits what it did. `settings_kept.sngl`
and `settings_kept.txtar` are the memory side,
`cmd/sngl/testdata/settings_kept_runs.txt` runs gtk4 and fyne twice,
`TestSettings_AKeptValueOutlivesAReload` reloads a page in Chromium, and
`pkg/go/snglsettings`' tests hold the file. Nothing yet relaunches an android
activity.

## Secret

**A secret is a named value kept in the platform's secure store**
(`lib/store/secret/secret.sngl`): `secret.save("cog-app-password", pw)`,
`secret.load[string]("cog-app-password")` and `secret.forget(...)`, with
`secret.available()` saying whether a store is reachable. The shape is
`sngl:store/settings`' -- generic over the value `sngl:json` writes, scoped by
a `store` context -- without `kept`: a secret is read from a handler, not bound
into view state. A value stored by an older build that no longer reads as the
asked type is passed over, as a setting's is.

**Where a secret lives is four intrinsics**, `_available`, `_load`, `_save` and
`_forget`, each taking the service name (`store._app`, folded to a literal) so
the call needs no runtime state and no wrapper package. Go calls the OS keyring
directly -- `keyring.Get`/`Set`/`Delete` on `github.com/zalando/go-keyring`
(macOS Keychain, the freedesktop Secret Service, Windows Credential Manager),
inlined as a small IIFE with the app name baked in; `goAliasFor` maps the
import to `keyring`, since its path's last component is the keyword `go`, and
`keep_test_deps.go` keeps `go mod tidy` from dropping a dependency only emitted
code names. Kotlin keeps it in `SnglSecret.kt` beside the screen, a value
encrypted under an AES-256-GCM key held in the AndroidKeyStore with the
ciphertext in a SharedPreferences file named for the app.

**A test build keeps secrets in the `memory` var instead** (`build.ephemeral()`
folds true), so a test both reaches a working store -- `available()` is true and
a save round-trips -- and never touches the real keyring, each run starting with
none. The interpreter is ephemeral the same way, so `sngl run` and `sngl test`
keep secrets in memory. This is the one place secret differs from the earlier
design, which had a secret refuse under test rather than round-trip.

**Where no secure store is available, a shipped build refuses.** A browser has
no OS keyring, so JavaScript answers `false`/`""`/nothing; a C build has none,
so the codec folds `_available`/`_load`/`_save`/`_forget` to `false`/`""`/no-op
comma-expressions. The language layer gates `save`, `load` and `forget` on
`_available()`, so a refusing store keeps nothing and loads null rather than
falling back to a file -- the one guarantee a secret store owes that a settings
store does not. An app checks `available()` and tells the reader where it cannot
keep one. `codegen.UsesSecret` still gates android's `SnglSecret.kt` emission.
`secret_roundtrip.sngl` pins the in-memory round-trip on the interpreter and
`secret_store.txtar` the generated desktop (direct keyring) and html (refuse)
code. The on-device keyring round-trip -- a real OS keyring, an AndroidKeyStore
-- is recorded on a host that has one, as the gtk4 and android goldens are.
