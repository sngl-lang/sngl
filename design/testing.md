# Test infrastructure

- `testdata/` at project root contains `.sngl` fixture files (e.g., `test_arithmetic.sngl`, `component_simple.sngl`, `error_*.sngl`)
- `cmd/sngl/testdata/` contains CLI golden test files (`txtar` format)
- Test runners resolve testdata via relative paths from their package directory
- Error directive comments in test files (e.g., `// ERROR(check) "invalid color literal"` — phase is `parse`, `check`, etc.) drive expected-failure assertions via `internal/testutil`

**A fixture-first fixture the backends cannot emit yet carries `// SKIP(codegen) "reason"`.** Every platform harness compiles the *whole* of `testdata/` for its own target, so a fixture naming a construct no platform can lower does not fail one assertion — it takes that harness down. The directive is the fixture's own opt-out from codegen only: `TestFixtures` still parses, formats, checks and folds it, which is the point of writing the fixture before the implementation. The decision lives in one place, `testutil.CodegenSamples` (a `TestdataSamples` that drops the skipped) plus `RunComponentFixtures`; a platform harness walks testdata through those and never tests the flag itself. Remove the directive in the commit that makes the fixture emit.

**A platform harness builds a fixture from its roots** (`testutil.Roots`,
`RootAt`): the program where the package body renders something, and otherwise
each component nothing else in the fixture renders, rooted as a test build is
(`build.IsolateRootComponent`, each prop at its default or zero). A fixture of
components alone was generated with no root, every component an entry nothing
renders, which no build makes: a component binding a two-way prop of a generic
one reached Go with T unbound, and html refused an unbound prop no call site
would leave, so `settings_kept`, `json_generic` and `view_block_state` carried
`SKIP(codegen)`. A generic component is no root, since nothing binds its type
parameters. html's harness builds a static site, so a page served at a pattern
is a refusal by design it skips (`PatternPageError`), as android's and
bubbletea's skip a second window (`OneWindowError`).

**Txtar script tests** (`cmd/sngl/script_test.go`): each `.txt` file is a txtar archive with script commands at top and embedded files below `-- filename --` markers. The `sngl` command runs in-process. Use `stdout`, `stderr`, `exists`, `grep`, and `!` for assertions. A script gets `$WORK` (its directory), its own `XDG_CONFIG_HOME` so it never reads or writes the user's trust config, and `GOENV` pinned to the user's so the go command's own config survives the move. A script that builds a Go module against the checkout writes its go.mod with `exec sh -c` from `$SNGL_HOST_GO_MOD` (a `go` line included, or an offline `go mod tidy` needs the unpruned graph, the checkout's `require` blocks, or the pruned graph selects versions the module cache was never given, and its `replace` lines, or tidy looks up the version a replace stands in for) and runs `go mod tidy` under `GOPROXY=off GOFLAGS=-mod=mod`; `trust_eval.txt` is the pattern.

**Golden codegen fixtures** (`testdata/*.txtar`, run by `internal/goldentest`
from the root `TestGolden`): the archive's root-level files are one SNGL
package, `out/<lang>/<platform>/` is the generated code, and which targets run
is the source's own: each artifact it writes at its root, and a `ui.app` for
the platforms a `targets bubbletea gtk4 html` line in the archive's comment
names, as `--platform` names one on the command line (`parseTargets`; a line
of prose starting with the word is one whose other words are not all
platforms). Seed or
refresh with `go test . -run TestGolden -update`. A `written <import path>`
line in the archive's comment adds what that import's plugin wrote, as its
store holds it, under `written/<scheme>/` -- the package an `openapi:`
import resolves to -- with its notes in `written/<scheme>/notes`. The compile is
`internal/build`'s — the same code `sngl generate` runs, which is why that
package exists.

**An archive asserts the errors a check reports with `error` lines** in its
comment, `error <file>:<line> "<message>"`, matched as a `.sngl` fixture's
`// ERROR(check)` is, by line and substring; an imported package's file is
reported by its base name, which the line's path is held to. What a `.sngl`
fixture cannot say is why it exists: a diagnostic about one package reached
through another (`imported_override_placement_reported_once.txtar`), or two
packages' declarations colliding (`override_two_packages_collide.txtar`). An
archive carrying any is a program that does not check, so it has no `out/`,
record or `deny` line, and its errors are exactly the ones listed: one not
listed fails, and a line written twice wants the error twice, which is how
"reported once" is asserted.

Such an archive may declare a library package: the files of `sngl/<path>/`
are `sngl:<path>`, checked in the library's tier
(`library_judges_its_casts.txtar`). Only an archive that does not check may,
since a build reads the library through lib/ and the registry rather than
what the check was handed.

**A test outside a package's own tests holds what that package's tests
cannot import.** A package with an in-package test file gets a copy of every
package its test binary imports that imports it back, so a checker test
importing `internal/testtargets` compiled codegen and every platform again
for checker.test -- five such packages made 18MB of the 120MB deadcode
loads. A test needing the targets is a fixture, or a Go test in the package
whose test binary links them already (`internal/build`, `codegen/platform`,
the root), and a checker test needing a platform registers a stub
(`namedStubPlatform`).

**Assert on generated code with a golden, not a grep.** A substring assertion
cannot see the shape of what it matched or the order two statements came out
in. `passForElse` sets its flag as the loop body's first statement; moving it
to the last broke `break` and `continue` on every compiled target and passed
the whole suite, because the only assertion was `grep -count=1 '__ran0 = true'`. `testdata/for_else_imperative.txtar` is that fixture converted, and it
fails on all three targets under the same change.

**The two harnesses are split by what they assert, and must stay split.**
`cmd/sngl/testdata/*.txt` is the CLI's: flags, exit codes, `dump` stages,
error text, `--out` layout, and anything that compiles or *executes* generated
code (`sngl test --platform bubbletea`, a browser run, a gradle build). Those keep
their `[!node]`/`[gtk4]`/`[chromium]` skip conditions and their real
subprocesses; a golden runs nothing, so moving them would lose the assertion,
not reformat it. `testdata/*.txtar` is the language's: given this program,
this is the code every target generates. A claim about the CLI goes in the
first; a claim about codegen goes in the second.

**A `sngl test` a script launches is recorded, as a golden's toolchain run
is.** Each launch of a generated test program -- every target but `none` --
is answered from a `testrun/<platform>/<lang>/<file>/<component>/<n>` file in
the script's own archive: a digest of the generated program and the snapshots
it was compared against, then the results, the error, and any snapshots the
run wrote, which a replay writes back. An ordinary run only compares the
digest, so CI verifies a gtk4, Chromium or Robolectric run with none of them
installed, and a script needs no `[!display]`, `[!chromium]` or `[short]`
guard around one. A digest that moved, or a launch with no record, fails
naming `-update`; `go test ./cmd/sngl -run TestScript/<name> -update` reruns
those launches for real, refuses to record one the host cannot run, and
rewrites the records, while `-verify` reruns every launch whatever its record
says, as a golden's does -- a toolchain or browser upgrade moves no digest.
A rerun's PNG is held to its record within a snapshot assertion's tolerance
(`snapshot.PNGClose`), and the recorded picture is what it leaves on disk, since
a later launch asserting against it digests it: a marquee's frame and a font's
antialiasing move a few pixels between runs, which failed win32's controls
script one run in two.
The digest is of the launch's whole directory, which a launch of the same
test is handed again, so a launcher leaves nothing writing into it when it
returns: Robolectric's ends its test and waits for Gradle to finish the build
(`gradleSettle`) where it once killed Gradle's client, after which the daemon
went on writing results and lock files for seconds, and a script's second
launch of one test recorded a digest with some of them in it that no replay
reproduces (`test_android_robolectric_snapshot`, some `-update` runs under
load).
The digest does not cover `pkg/<lang>/` runtimes, which the generated program
imports from the checkout -- a change there wants a `-verify` the digest will
not ask for, the same gap a golden's record has.

**One command rerecords every package's.** Records live in the goldens, the
scripts and four packages beside them -- gtk4's `go_runs`, html's component
and browser runs, `internal/build`'s library-sites run, `internal/lower`'s
goldens -- and a codegen change moves them all, while the first two were the
only ones anyone remembered to `-update`: the rest went stale until a full
verify. `go tool verify -update` runs, under the headless compositor, the
tests of every package whose tests declare an `update` flag with `-update`
(`recordPackages`), and a stale record's failure names it.

**A failure while the tree changed says so.** Some suites build from the live
checkout -- `sngl` proxies to `./cmd/sngl`, `internal/optimize`'s evalstore
and the scripts' `trust_eval` build modules that replace `duckfam.us/sngl`
with it, the `serve` script command builds an out-of-tree `sngl` -- so an
edit made mid-run is what they build, half-written or not. verify reads the
size and time of every file git keeps before its test steps (`treeState`) and,
when one fails, names what changed since (`reportTreeChange`). Building from a
snapshot instead would cost every run a cold build cache, which keys on the
absolute source directory, and write records into the copy.

**Every Gradle build the compiler runs takes turns in one daemon**
(`internal/gradle`): a file lock lets one build run at a time across every
test binary, the first starts the daemon, and it exits five minutes after the
last. Kotlin compiles inside it. With `--no-daemon` each build was a Gradle
JVM and a Kotlin daemon of 2 GB each, the Kotlin one outliving the build, and
the script and golden harnesses running several at once ran the machine out of
memory.

**An android golden without tests is built without Gradle.** The harness
generates it as `sngl build` would, and with the `gradle` option unset that is
the gradle-free layout, so `internal/toolchain` verifies it through
`android.buildApk` -- native kotlinc and d8, Go signing -- rather than
`gradlew`, one at a time within a test binary, since each fills the shared
library cache as it goes; across binaries the cache's writes are atomic. The
harness has only what the program generated, not its options, so it builds
for the API level the manifest declares (`androidtc.ManifestMinSdk`), and
the build refuses a manifest declaring another level from the one it is
handed: every golden was built for 26 whatever its `minSdk`
(`testdata/android_min_sdk_21.txtar`). A
golden carrying tests is a Robolectric run and still goes through Gradle, and
`generate_android_i18n.txtar` sets `gradle=true` so a Gradle build of a plain
program stays covered.

**verify launches nothing a record answers.** It runs no `sngl test` of its
own: the examples are all `./...` reaches, and `examples_runs.txt` runs them
on every target from its records. Run unrecorded in verify, every launch
needed every toolchain and a display, so gtk4 failed in CI, where cage does
not start, and a slow fyne run timed out there.

**Nor does a check run a toolchain a record answers.** A `kotlin:` import
compiles its file with kotlinc while the program checks, which no build or
launch step wraps, so the archive holds a `testrun/kotlinc/<n>` record of
each: a digest of the file and the Kotlin version, and the declarations
kotlinc wrote (`android.KotlincRecords`, which both harnesses set). A plain
run replays it and resolves no toolchain; `-update` compiles and records.
Unrecorded, CI fetched the native kotlinc on every run, and on a runner
whose CPU the native image refuses, failed (`testdata/kotlin_import.txtar`,
`cmd/sngl/testdata/kotlin_import_store.txt`). A `maven:` import asks the
network the same way, and is answered the same way, from a
`testrun/maven/<n>` record of the import's uri and the toolchain's libraries
holding the package it wrote (`android.MavenRecords`,
`testdata/android_maven_import.txtar`). The golden harness writes
those records itself and keeps the rest of `testrun/`, which the component
harness writes. It also gives its resolver a store that keeps nothing
(`build.Resolver.Store`): a package a plugin wrote on an earlier run would
answer in the record's place, and `-update` would drop the record as one
nothing asked. A script importing `maven:` says `env SNGL_GENCACHE=off`, or
names a store of its own, for the same reason. `FuzzPipeline` sets records
that answer nothing, so a seed importing `maven:` stops at its check and is
skipped rather than resolving a mutated coordinate.

**Nor does it compile what a record answers.** A script's `sngl build` and
compiled `sngl run` are answered from a `testrun/build/…` or `testrun/run/…`
record of the generated program and the arguments (`Records.AnswerTool`; a
run's record holds what it printed, and a build's the name of the file it
wrote, so a Windows build's `app.exe` is printed with nothing built), and compile only under `-update` and
`-verify`, which the `[toolchain]` condition says: a step running the binary
they built is guarded by it. A script that only checks generated Go compiles
writes `gobuild <pkgs>` rather than `exec go build`, answered the same way
(`testrun/gobuild/…`, of the script's whole tree), and `gotest <pkgs>` runs
their tests under the race detector the same way; the go command's telemetry
is off in a script's config so its counters do not move that digest. What still
compiles in a plain run is sngl's own behavior: the `go://` const evaluator
`trust_eval` runs, and `serve`'s build of sngl. And a package keeping a `testdata/test_run` --
one whose tests link what CI lacks, as the host's GTK with a compositor -- is
left out of the test step while that digest of what its tests build stands
(`internal/cmd/verify/testrun.go`), `-update` running them and writing it
again. `go vet` still reads the C a cgo package compiles (gtk4's
`lib/platform/gtk4/cgo`), which preprocesses it with the host's headers but
links nothing.

**go test replays what CI ran before, so a test says what it read through
a subprocess.** A branch pipeline runs the suite without `-count=1` and
without coverage (verify's default; `-coverpkg` builds every package
into every binary, so any edit changed them all), and a package whose inputs
stand still is answered from the build cache. go test sees the package's
sources and what its binary opened; it does not see what a `go build` of a
generated program, `go tool sngl generate`, or an `exec cp` read. A test that
runs one calls `internal/testinputs` beside it: `Packages` lists what a build
compiles from the checkout, `Tree` records files that are not Go. A missing
call is a stale pass, not a failure, so add it with the subprocess.
`internal/cmd/stamp` sets each tracked file's time from its content before
the tests run, because a file a test opened is compared by size and time,
and a fresh clone gives every file the time it was checked out; testinputs
records only what git tracks for the same reason, which also keeps the
random name of a generated program's temporary package out of the record.
Inside the checkout, go test hashes a path a test opened by its name, even
once it is gone, and a directory by its time and its listing, which making
anything in it changes; outside, it hashes nothing. So what a test or the
compiler writes goes outside -- a generated program in `testinputs.Module`,
the JS const evaluator's bundle, made from memory -- or has a name that is the
same on every run, in a directory no other test reads: `testinputs.Beside` in
a package's own tracked `scratch` directory, whose time it puts back
(bubbletea's is under `internal/`, as its emitted code may import that
package's internal packages), and the Go const evaluator's program, named by
its source and the program compiling it, in the project's `.tmp/sngl`
(`buildhost.Scratch`), removed file by file because `os.RemoveAll` opens the
directory holding what it removes. A directory a test changes into is hashed by its path wherever it is, so a
script's work directory is `testinputs.TempDir`, named from the test. Git
counts too: stamp refreshes the index
its new times made stale, and CI sets `GIT_OPTIONAL_LOCKS=0`, or the
`git status` behind go build's revision stamp would change `.git`'s time
mid-run. So does the environment: a variable a test reads with `os.Getenv` or
`os.LookupEnv` is hashed by its value, and the headless session `go tool verify` runs the suite in picks a new D-Bus address and runtime directory each
run, so code that only compares or copies the environment reads `os.Environ`,
which go test does not count -- as the script harness does before an
in-process `sngl`. And the build cache: a test type-checking with go/packages
opens export data in it, so CI's test job reaches the `.tmp/gocache` GitLab
keeps through a link outside the checkout, where go test hashes nothing, since
restoring the cache's archive does not keep file times. Each was found by a
package that would not replay. The
CI cache's key covers the Dockerfile, the toolchains under every test.

**So is a component fixture's run in Chromium.** `TestComponentFixtures` in
`codegen/platform/html` runs every `testdata/component_*.txtar` declaring a
`func test…` through the same launcher (`internal/testlaunch`, in process),
answering each launch from a `testrun/html/none/<fixture>.sngl/<component>/<n>`
file at the end of the fixture's own archive, after the golden and its `run/`
record. A moved digest or a missing record fails naming `-update`, and
`go test ./codegen/platform/html -run TestComponentFixtures -update` reruns
those in a real browser, `-verify` all of them. On html the digest has no runtime gap: the
testagent and the i18n runtime are files of the generated page.
What a SNGL test cannot ask -- a DOM mutation count, a node's identity across
a render, a raise it has no way to expect -- is still a Go test driving
Chromium, through `inBrowser`, and recorded the same way in
`codegen/platform/html/testdata/browser_runs/<Test>`: a digest of the page it
serves and the test's own source file, so an edit to the assertions asks for a
run too.

**And so is each C compiler's build and run in `codegen/lang/c`'s
`TestRun`**, recorded in `codegen/lang/c/testdata/run_records/<archive>/<cc>-<variant>`:
a digest of the compiler, its flags, program.c, main.c, the runtime and what
the run must print. Its matrix (`clang.Matrix`) is gcc, clang (each also under
AddressSanitizer and UBSan) and both MinGW compilers, whose programs run
under Wine, so a plain run needs none of them and `-update` needs all of them.

**A win32 test runs under Wine in a prefix of the cache's**
(`codegen/platform/win32/launcher.go`). The agent is cross-compiled with
MinGW's compiler for the program's `arch` (`--opt arch=386` for 32-bit;
`sngl test` takes options from its flags, not the program's roots) and run with
the port of a loopback listener as its argument, which it connects back to
(`sngl_win32_agent.c`): Wine hands a Windows program none of the host's
pipes, so the C agent serves over whatever channel it is given
(`sngl_test_serve`), stdin and stdout for every other C program. The prefix
is made once, under a lock, with `wineboot -i` and the null graphics driver,
and reused: the null driver needs no display, so `DISPLAY` is cleared and no
window reaches a desktop, and with no window manager a window keeps the size
the program gives it, where cage's Xwayland kept one at its creation size
while Wine laid it out at another. `WINEDEBUG=-all` keeps Wine's diagnostics
out of a failure's text. The prefix pins the message font, which every text
and control measures by, to 8pt Tahoma: Wine 11.22 defaults to 9pt where the
Wine the records were first made under had 8pt, so the same program laid out
13px lines on one host and 14px on the other. The pin is for the snapshots,
whose pictures are compared within 0.5%: the scripts asserting geometry do not
need it, since each writes what text measures in the font's own metrics (a
line `L`, a string's width `[text]`) and a window's place as its gap past its
sibling, so any font passes them and only a change to what layout adds fails
them (`c_win32_layout_runs.txt`, its dumps held to templates by `peek_want`,
and `c_win32_procs_runs.txt`'s DPI change). A change to the prefix's steps
renames its directory (`wine-2`), so a branch with the old steps keeps its
own prefix rather than running in, or remaking, the new one. Each launch is recorded as any `sngl test` is
(`cmd/sngl/testdata/c_win32_test_runs.txt`, both architectures). Wine's Wayland
driver (`HKCU\Software\Wine\Drivers\Graphics=wayland`) hung under cage
until killed, and with no display and no null driver Wine hung too, which is
why the null driver is set. A prefix whose setup was killed fails with
`could not load kernel32.dll` until it is made again. Arch's `wine` is a
WoW64 build, which runs a 32-bit `.exe` without `[multilib]`.

**`--simulate` does not raise what the native runtime raises.** It runs a
target's overrides over stubbed natives (`design/ownership.md`), so a test's
trigger an override relays from the runtime -- `@input` from an edit's
change, a select's pick, a timer's tick -- reaches nothing on gtk4 or win32:
the stub neither keeps what the fire handed it nor calls a callback back. It
is the ownership debugging mode, and their tests run on the target.

**A C agent's snapshot is the platform's capture, sent as its pixels**
(`sngl_test_snapshot`). A platform that can draw its program sets
`sngl_test_capture` before it serves; the agent sends what it draws as raw
RGBA (`testlaunch.RawPixelsMime`, with its width and height) and waits for the
driver's answer to its `snapshotAssert` on the channel it serves on, which
carries nothing else while a test runs. The driver encodes the PNG with Go's
`image/png` and keeps it as it keeps any agent's, since C has no encoder to
hand; a raw frame is four bytes a pixel and a third again in base64, so
`testrpc`'s frame cap fits a 4K window. win32's capture is `PrintWindow` into
a DIB section, which the null driver draws as a screen would. The window it
draws is the toplevel shown last, and a test taking a component has one: a
placed build rooted at a component attaches what it renders to the
application, as the package body's nodes are (`lowerDeclarative`), and win32's attach shows
a node that is no window in a window of its own, which grows as what it holds
does. gtk4's capture is the platform's (`_captureWindow`, drawn by rt's
`sngl_draw`): what the test shows
in a window of 800 by 600, rendered by GSK's cairo renderer -- the one widget
a component's body makes and attaches nowhere (`sngl_test_root`), or the
content of the toplevel a test of the program attached last, which the agent
never shows, since it never starts the application.

**A C test's `t.setContext` writes the program's context var**
(`clang.SetContexts`). passContext already passes what the test set to each
call after it, the build's included, but a handler reads the program's
`__ctx_<name>` when it runs, so a click after the setContext read the
default (`cmd/sngl/testdata/c_set_context_runs.txt`). A context no var of the
program's holds is passed only, and its setContext writes nothing.

**A test program that goes away before it answers its run fails it**
(`exitedEarly`, `cmd/sngl/testdata/test_program_exits_runs.txt`): a Go
target's stack overflow ends the program where no recover reaches, and the
driver read the end of its output as the end of the run, `ok 0 tests`, which
a script's `stdout ok` accepted. The test that was running fails, naming the
exit, and is recorded as any failure is: the crash is the program's answer,
not the host's, so it is no launch error, which is never recorded. A program
that exits with no test running is still one.

A claim of *absence* is the one thing a golden cannot state — it makes
absence visible, but no reader notices that something is not there. Those are
written as `deny` lines in the archive comment, naming a golden file (or `*`
for all of them), a backquoted regex, and a reason:

```
deny out/go/bubbletea/model.go `held := \[\]int` -- the held sequence is a range func, not a slice
deny * `\.toList\(\)` -- no target copies a progression into a list
```

Deliberately not `! grep`: rsc.io/script's `grep` wants a pattern and a file,
one argument is a usage error, and a usage error under `!` is a *pass* — six
such lines had accumulated, three asserting the absence of the very thing
their change was about (`TestScriptGrepsNameAFile` is the lint against the
class). A `deny` that names no reason, no file, a file no target generates, or
a pattern that does not compile is a failure.

**What a program does when it runs is an `exec` line**, for a Go target or
one whose platform builds and runs its own program (`codegen.ProgramRunner`:
win32's C, run under Wine in the test agent's prefix, its CRLFs read as
newlines):

```
exec out/go/gtk4 --window x <clicks.txt -- shown.txt
exec out/go/gtk4 --show toplevels=2
exec out/go/gtk4 toplevels[Load]=2 -- want.txt
```

Its arguments, a standard input and the standard output it must print, each
file one of the archive's; `toplevels=N` counts gtk4's `set_title` requests in
its Wayland protocol log, of every toplevel or of the one titled, which is how
a run tells a window reached the screen. A run exits zero unless `exit=N`
names its status, and `2>file` is text its standard error must hold among
what the toolkit logs there (`platform_run_handler_twice_runs.txtar`). A verification builds the program
once its tests pass and runs each line inside the headless compositor the root
test binary re-execs under, and the target's `run/` digest covers the lines,
the files they name and the source of every package of this module the
program imports (`toolchain.HashModuleImports`), so the ordinary run replays
them as it does the build and an edit to a runtime package (`fynelayout`)
asks for a run. A program meant to be run carries the scenario that drives it -- a
timer, a `fmt.Println`, an `os.Exit` -- so it is a fixture of its own,
`<name>_runs.txtar` beside the `<name>.txtar` showing the plain code.

Neither harness fixes a fixture whose input never reaches the branch it means
to exercise: generated output is identical either way. Confirm a new fixture
*fails* when the behavior is reverted.

**Know which harness sees platforms.** `TestFixtures` (root package, `internal/fixtures`) is the one walk over `testdata/*.sngl`: each fixture is read, parsed, formatted, checked, folded and LSP-marked once, as its own directives ask. It checks against every registered language and platform via `internal/testtargets`, so a fixture *can* exercise platform element resolution and `component sngl.X` extension bodies. No fixture gets the real import resolver — directory imports resolve through the stub in `internal/fixtures/resolver.go`. For that, and for anything driven by CLI flags, use a txtar test in `cmd/sngl/testdata/`: it runs the real CLI. For generated output use a golden in `testdata/*.txtar`, described above.

**A test body is lowered by each language's own test emitter**
(`codegen/lang/{golang,javascript,kotlin}/testlower.go`), and the interpreter
is the reference every target is held to — `cmd/sngl/testdata/test_component_surface*.txt`
runs one program through every form of access a test body has on all six.
These rules keep them agreeing:

- **A failed `t.must` stops the test; a failed `t.assert` goes on.** Each
  emitter lowers the must itself, to its harness's fatal (Go's `Fatalf`, the
  agent T's `fatal` on Kotlin and JavaScript): Go and Kotlin wrote a comment
  in its place, so android ran on past it, and html's agent `assertTrue` was
  fatal, so html stopped at an assert too (`cmd/sngl/testdata/test_must_runs.txt`).
- **A failed assertion reports both sides**, in one wording:
  `internal/assertmsg` reads the comparison and hands the interpreter and each
  emitter the message as text and operands. An emitter reads an operand
  again only once the assertion failed; where one calls anything not pure,
  `passAssertOperands` binds both sides to locals first, in order, so the
  message holds what was compared and a call's writes happen once. It writes a string, int, float
  or bool; for any other type, and for a comparison lowering or folding
  rewrote, it reports the assertion's source
  (`cmd/sngl/testdata/test_assert_sides_runs.txt`).
- **Test bodies are checked last**, after every component and window body:
  an unannotated component var has no type until its body is read.
- **A call of an instance's method carries the instance in front of its
  arguments** on Kotlin, where the composable's own call leaves it implicit,
  so the emitter splits it off (`carriedReceiver`) wherever the call is
  spelled -- by the scope's name or as a component's method -- or it was
  handed to the method as an argument once the call sat inside another,
  `c.g.rows().length()` (`cmd/sngl/testdata/test_method_answer_receiver_runs.txt`).
  The imports what a test body spells requires -- the i18n runtime a
  context's default names -- are written into the Kotlin test file beside
  the fixed list it starts from (`i18n_test_state_class_runs.txt`).
- **A test holds its instance, not `m` or `state`**: package state and the
  funcs reading it are spelled through the instance (`ExprCtx.StateReceiver`
  on Go and JS; on android the state members MainScreen spells as `state.<x>`,
  rebound to the instance). Each test starts from a fresh one — a new Model on
  the Go targets, a page booted afresh on html. android disposes the last test's
  composition before it makes the next one's state (`clearCurrentTestModel`):
  a new `MainScreenState` is the file's `state`, which a component other than
  MainScreen reads, so the last test's `@unmount`, run as the next model
  replaced it, wrote into the next test's log
  (`cmd/sngl/testdata/test_unmount_stays_in_its_test_runs.txt`).
- **The component a test takes mounts on the first statement that needs it**
  (`ir.TestSetup`, `lower.passTestMount`). Leading `t.setContext` calls and
  plain writes of the component's own props and vars set it up: a write is
  the value it starts from, and a context the value its mount reads. At the
  first other statement, or at the end of a body that has none, the test
  mounts it: the initializers of what it did not set run, in order, and it
  builds and settles. passTestMount runs late, so it drops the redraws and
  settles lowering put after each setup write and puts one `test.mount` call,
  naming what was set, in their place. Each emitter spells that call: a bare
  Model `__init(preset)` initializes and `mountTestComponent` builds on the Go
  targets; html boots the page from what the test wrote into a plain object
  (`window.__snglPre`), its context vars included, where it booted as the
  page loaded; android makes `MainScreenState(__pre)`. The interpreter mounts
  before the first statement `ir.TestSetup` refuses, by the rule the targets
  follow, and initializes the instance only then (`interp.BuildTestEnv`): an
  initializer that ran at construction and again at the mount opened what it
  owns twice. It had a rule of its own, mounting on the first read through
  the instance or a `t` method, so a write after `var k = 5` was a preset
  there and a write after the mount on every target. A page that fetched on mount fetched
  before the body could say where from, so a test pointed at the recording
  server through a provider wrapped in a component of its own -- the Pokédex
  had 26 -- and a test checking a transition now reads the starting state
  before it writes (`testdata/test_mounts_where_first_needed.txtar`).
- **The component a test takes is rendered with no call site**, so each of its
  props holds its default, or its type's zero where it has none: a var of the
  component on a compiled target (`bindRootProps`), bound ahead of its own vars
  in the interpreter (`cmd/sngl/testdata/test_reads_root_prop_runs.txt`).
- **Tests taking no component build the program's window**, or nothing where
  the package body renders none (`ir.Package.IsProgram`): `testlaunch.Run`
  drops its components, each of which was otherwise an entry point emitted
  against a Model holding none of its state
  (`cmd/sngl/testdata/test_group_no_component_runs.txt`).
- **An event invoker takes the event's arguments**: `c.f.input("v")` hands
  the invoker `"v"`, which it puts in the widget before firing the one event,
  as android's `SetText` semantics action does.
- **Effects settle after every statement**: a compiled test settles after
  each write (`settleAfterWrites`), and the interpreter's runner after each
  statement as well as on each read through the instance, since a read of
  package state goes through none -- a click that unmounted and remounted a
  branch left `asked.length()` unsettled (`testdata/async_query_loop.sngl`).
- **A test's write redraws what reads it**, as a handler's does: a write of
  the page's state or its instance's -- `page = "q"`, `c.label = "b"`,
  `c.items.push(x)` -- is followed by a call of `__wrote_<v>`, a function
  of the page (the root component in a build rooted at one) whose body is
  the updates a handler's write of v runs there, and which the test calls
  through its instance as it calls a method (`testWriteUpdates` in
  passReactivity). The write alone landed on the Model's field or html's
  `state`, and nothing drew it on fyne, gtk4 or html; and the updates spliced
  into the test named nodes the test file has none of, so a test writing a
  page var a node reads did not build on fyne or gtk4
  (`cmd/sngl/testdata/test_write_redraws_runs.txt`). bubbletea and android
  draw from state and need no call. android runs a test's write, and its
  call of a package func that writes state, on the UI thread with a wait
  after it, so the effects keyed on what was written have run before the
  next assertion; the call ran straight from the test, and they had not
  (`cmd/sngl/testdata/page_write_through_func_runs.txt`).
- **A test waiting lets time pass as the program's loop would**: `t.wait`
  asks its predicate between turns of whatever runs the target's schedules.
  bubbletea's test build runs no program, so each turn settles the Model the
  test holds -- Update after what the test did, the commands it returns run
  off the test's goroutine and their messages posted back to it -- or its
  timers, tea.Tick commands, never ticked; android's moves Compose's test
  clock, where it lowered no wait at all
  (`cmd/sngl/testdata/timer_tab_loop_wait_runs.txt`). `t.tick` is the
  interpreter's alone.
- **A bubbletea test draws its view when the program would**: as the Model is
  made, after each invoker's Update, and after each settle's (`newTestComponent`,
  `drawAfterUpdate`, `__snglDeliver`). It drew only to snapshot, so what a view
  does as it draws had not happened when the test looked: a raise its render
  makes was heard by no boundary
  (`cmd/sngl/testdata/render_raise_reaches_its_boundary_runs.txt`), and a
  picture started its fetch only at the first snapshot, which showed it blank.
- **A member named `length` is a list's, a map's or a string's measure only
  on one of those** (`ir.HasLength`): read off an instance it is the
  program's var, which Go wrote as `len(c)`
  (`cmd/sngl/testdata/test_reads_var_named_length_runs.txt`).

**A test reaches into what its component renders** -- `c.b.hits`,
`c.b.btn.click()`, `c.b.row[0].click()`, `c.b.reset()`, `c.r[1].pressed(7)`
-- and reads a node's one-way prop, `c.t.value`, whether the instance is
spliced or built at run time. Each emitter reaches only the instance's own
members by name, so the lowering says the rest in those terms, first in
`passTestReach` (`internal/lower/test_reach_flatten.go`), before anything
moves a node out of the body that wrote it:

- **A one-way prop is the expression its call site gave**, and a two-way prop
  the call site bound what it bound (`c.p.a` is `c.x` after `pair #p(a=&x)`;
  one left unbound is the instance's cell, answered by passImplicitState;
  `cmd/sngl/testdata/two_way_one_bound_runs.txt`), read through the
  instance (`rewriteTestPropRead`), under the providers around the node on the
  way from the test's instance, each value read through the instance it is
  written in (`underProviders`): a test is a root, so it read a page's words in
  its own language where a select above the page chose another
  (`cmd/sngl/testdata/test_reach_prop_under_provider_runs.txt`). `"{hits}"`
  in `bar`'s body is `"{c.b.hits}"` in the test, and a loop's variable is the copy the test
  indexed was handed -- the loop's list at that index, the number a
  `sngl:seq` sequence counts there, or the index itself (`loopBindings`). An
  inner loop's list is read with the outer loops' bindings in it, so
  `for var cell = row` under `for var row = cells` hands `cells[i][j]`, never
  a `row` nothing in the test binds; a fire's handler read that and the Go
  targets did not build (`cmd/sngl/testdata/test_reach_nested_loop_fire_runs.txt`).
  A method of the component its own body calls with the instance left
  implicit, `for var row = rows()`, is called through the instance, as a
  test calls one (`test_reach_prop_through_method_runs.txt`). A `var` a block
  of the view declares is state of whatever instance passHoistState puts it
  in, which it decides after this, so the read is recorded
  (`blockReads.answer`) and placed there: off the instance it was read
  through where the block joined that component, renamed with it, or through
  the instance of the block's `__block_state<N>`, whose call site is given an
  id (`tap__state0`) and read with the node's indices into the loops around
  it. The Go targets had emitted the var bare and html threw on it; one
  inside another instance or another such block is refused
  (`cmd/sngl/testdata/test_reach_block_state_runs.txt`). A
  prop reading what a test cannot name -- a slot's parameter, a local, a pull
  sequence's element -- is left as written for a node of the test's own
  instance and refused with a position for one reached through another
  instance (`unnamedTestPropRead`). What a function literal in the
  expression binds is no such name: `names.map(func(n) => …)` reads `n`
  wherever it is read, a test included -- refused before, and so was any
  prop whose pure helper the optimizer inlined into one
  (`cmd/sngl/testdata/test_reach_prop_lambda_runs.txt`). The call has to
  still be there: the optimizer splices no node whose prop a test reads
  (`ir.PropReadIDs`), which left html's badge the `span` it draws one with
  and the read `""` (`test_reach_spliced_prop_runs.txt`).
- **A node is one of the test's instance's own**: `c.b.hit` becomes `c.hit`,
  and `c.r[1].tap` the copy of `c.tap` under key "1", the indices of each step
  kept outermost first -- the copy key a node inside an instance built at run
  time already carries (see *A test fires an event as the program would*). So
  a trigger, a null test and a node handed to sngl:test/browser are answered
  by every target's lookup by id and key. The id is renamed where another node
  carries it (`hit__reach0`), and a component rendered at more than one site
  is copied for the site a test reaches into (`badge__site0`), so its nodes
  are that site's alone (`testdata/test_reach_runtime_instance_sites.txtar`).
  A library component is copied the same way, on the build's copy of the
  package, so the declaration every other check reads is left alone
  (`internal/build/testdata/test_reach_library_sites.txtar`, run on all six
  by `TestTestReachLibrarySitesRun`, since only a Go test can hand a check
  library source).
- **A component whose root node is a component's shares its handle with it.**
  Splicing moves `#quiet` onto the root of what it renders, so `c.quiet.entry`
  finds two spliced instances under one handle: a wrapper and what it wraps,
  not two copies. `layerOf` takes the one that holds what the test names
  (`cmd/sngl/testdata/test_reach_wrapper_root_runs.txt`).
- **A program component's event a test fires runs the handler its call site
  wrote**, with the test's arguments: the component emits its events from the
  program's own code, and the test stands in for that emit. The handler
  becomes a function of the component the call site is written in
  (`__fire_r_tapped__t0`, taking an index per loop around the site), reached
  through the instance chain as a method is; the interpreter runs the call
  site's handler itself (`componentValue.callSite`), and an event no call site
  handles is an error there. A library component's event still enters at the
  widget its override renders. A handler on any component but a primitive --
  a library body's and an override's included -- that forwards
  (`@chose { picked() }`) hands on explicitly what it was handed, given the
  parameters it left unbound (`forwardedParams`), since spliced into the
  component it handles, or copied into a test, it has no event of its own to
  forward from. Each parameter is held to the one it is handed to, a mismatch
  refused at the emit (`error_emit_forward_type_mismatch.sngl`).
- **A spliced instance's members are what the splice made of them**
  (`internal/lower/test_reach.go`): the inliner records each splice of a node
  carrying an id by its handle, and a test's select through it becomes the
  var's clone, the node selected off the instance by the id it now carries,
  or a call of the method's clone. By handle rather than by node, because a
  spliced body may be cloned again -- a population is, where the body inserts
  it -- and every clone shares the handle, which a rename of the id renames
  too. A var of one copy of an instance spliced a cell per copy, bubbletea's
  `c.r[1].taps`, is that copy's cell (`cellRead`). One spliced more than once
  under one id names no one instance and is refused.
- **A member of an instance built at run time is read off the instance the
  target holds** (`codegen.InstanceReads`, lowered by
  `codegen.LowerInstanceReads` to `<id>Read<Member>`, `<id>Call<Member>` and
  their `At` variants on the test's surface, and an argument of one such call
  read through an instance is lowered too -- a read answered from a call site,
  `c.sCallLabel(c.s.rows[0][0])`, read the rows off nothing,
  `testdata/slot_row_calls_owner_func.sngl`): fyne's and gtk4's Model holds
  each such record where its root is bound (`golang.HoldInstance`,
  `__inst_<id>` or `__insts_<id>` by key) and lets go in its Destroy; html's
  factory hangs the instance off its root element; android's composable
  registers a closure per member in `SnglInstances` under the entry its call
  site hands it (`testdata/test_reach_runtime_instance.txtar`). bubbletea
  builds none of them but a recursion, which keeps no state and has only
  props, nodes and functions reading neither for a test to reach -- each
  answered as a spliced instance's is -- and an event a test fires on one is
  the handler chain its call sites wrote, inlined into the test up to its own
  instance (`inlineRecursiveFires`): a handler's parameter it never reads is
  bound to nothing, its argument still evaluated where it calls anything --
  as the program functions it calls, in order, or bound and read into `_`
  where a `&&`, a ternary or a host call decides that; the
  handler's own locals and loop variables are written in with it, each local
  under a name of its own per fire; and a `return` in it sets a flag the rest
  of the handler is guarded by (`endReturns`), since a return there would end
  the test
  (`cmd/sngl/testdata/test_reach_recursion_runs.txt`,
  `test_reach_review2_runs.txt`).
- **A build of the whole program reaches a test's instance where the program
  renders it**, which is how a golden whose tests take two components is
  compiled: each is spliced, and each test reaches what its splice made of it
  (`testdata/test_reach_two_roots.txtar`). Nothing is refused there, since a
  build that roots at none emits no test. A node the splice put in the
  package body is no member of its component, so passReservedNodeIDs renames
  a test's select of a reserved id off its own instance itself
  (`test_reach_reserved_id_whole_program.txtar`).
- **A test reaches its instance through its own parameter**, which is all an
  emitter spells a member off: a local holding the instance, `var held = c`,
  or a node reached through it, `var t = c.p.t`, is replaced by what it holds, and a function the test hands an instance to
  is inlined into the test, as a statement or, where its body is one
  `return`, as a value (`passTestInstanceReach`,
  `testdata/test_instance_reach.txtar`). One that cannot be inlined -- a
  return from the middle, a call of itself, a local assigned again -- is
  refused where it is written (`cmd/sngl/testdata/test_instance_refused.txt`).
  A local holding a ref a conditional or a loop wraps -- an option or a list
  of the node -- reads the ref live where it is read, so one read after a
  trigger, an event fired, a method called or a write through the instance is
  refused at the read (`refuseMovedRefLocals`), where the interpreter's local
  keeps what it was handed. After is evaluation order: an expression's
  operands in the order they run, a call's arguments before the call, a
  write's value before the write. Each branch of an `if` or a ternary, the
  right operand of a `&&` or `||`, and a for-else's else start from the state
  before them, and what follows is moved where any path moved it. A loop
  whose body moves anything has moved it for the whole body and for a
  condition asked again, and a function literal that moves anything has moved
  it from where it is written, since it may be called anywhere after. One
  read before anything moves is allowed.
- **A looped `#id` read whole is counted, not held**: no target keeps the
  copies as a list, so `c.title.length()`, and an inner loop's
  `c.cells[1].length()`, is the loop's own count -- its list's length or what
  a sngl:seq sequence counts -- read through the instance with the outer
  loops' bindings in (`answerTestCopyCount`, `ir.CopyCount`;
  `cmd/sngl/testdata/test_reach_looped_id_whole_runs.txt`). Only where
  nothing but loops, a node's always-rendered children, a provider or a
  fallback-less boundary stands between them (`countedLoops`): an `if`
  around the loop would want its condition in the count. Any other whole
  read, a guarded count or a `for` over the copies, is refused at the read
  (`wholeLoopedRef`, `test_reach_looped_id_whole_refused.txt`), where it
  stopped in the target's compiler before. A test's write re-rendering a
  page slot calls it with the slot's anchor, which html publishes beside the
  slot's function for a test that calls it (`exportTestCalled`); the
  function alone was `__slotAnchor_2 is not defined`.
- **A trigger is an event of the receiver's type**, so the checker tags one
  through a nested instance (`elementEvent`), and `c.row[1]` types as
  the node's component. html's `At` invoker indexes a constant loop's unrolled
  copies as it does the copies built at run time, and the interpreter takes
  `[0]` of a loop that rendered one copy as that copy. Fired through a local
  holding the handle, `var b = c.b` and `b.click()`, the trigger's receiver
  is a copy of the read that initialized the local (`throughHandleLocal`),
  since every invoker finds the node by the path the read takes and a local
  is none (`cmd/sngl/testdata/handle_local_trigger_runs.txt`).

`cmd/sngl/testdata/test_reach_nested_runs.txt` and
`test_reach_runtime_instance_runs.txt` run it on all six.

**A target says how a test raises an event by overriding it**,
`func ui.select[T].change[platform](value) { … }`, and a trigger of an event
a target overrides runs that override instead of an invoker the target's
generator wrote. What a trigger does is then SNGL the checker reads -- its
parameters are the event's, selected by name (`collectTrigger`), and its body
is checked as a method of the target's override of the component, so it reads
the props and nodes that override has -- rather than a per-target generator
the first test to reach it finds wrong.

The override is a method of the component override for its target:
`checkOverride` registers it among that override's funcs under
`<event>__trigger` (never the event's own name, which the body calls to
emit) with `ir.Func.Trigger` naming the event, so `ir.SpecializeForTarget`
hands it to every phase after the check with the rest of the body. An
override of an event for a target with no override of its component is
refused (`reportUntakenTriggers`): its body would read nothing that exists.
`lower.passEventTriggers` rewrites `c.d.change(3)` into a call of the method
on the instance, which the test-reach passes then point at the instance's
splice as for any method a test calls; the interpreter runs it in the
instance's scope (`runTrigger`). An event no target overrides keeps its
invoker. `testdata/trigger_override.sngl` and `error_trigger_override.sngl`
are the check, `cmd/sngl/testdata/trigger_override_runs.txt` runs it on all
six.

A library component's override is swapped in only by
`passPlatformExtensionBody`, after the test passes, so `passEventTriggers`
finds the trigger through `Component.FuncsFor`, the funcs the swap will
install. The swap then drops every trigger no call reaches
(`ir.DropUncalledTriggers`), and with it a node id only a dropped trigger
read: a method keeps a const override from splicing, and an id costs a
field, so an app build rendered every select differently for having a test
half. In a test build the override is a runtime splice (`expandCall`), which
carries the call site's `#id` onto a library component's root wherever a
handle is read (`handleRead`), as `passInlinePure` does for every one, and
in a placed build onto the root of a program's component with methods of its
own that renders one node and whose handle the program reads nowhere, which
placement holds by that node alone: a test's `c.always != null` read a var no
node made (`indexed_ref_null_test_spliced_runs.txt`). One rendering branches,
or whose handle the program calls a method through, keeps its id off its
root, since the root is no instance a method can be called on (pokedex's
`#detail`); a
component method generic in its component's parameters alone is bound by
each splice rather than copied per call (`boundByItsComponent`); and a
method's parameter of a prop's name is the method's, never the prop
substituted for it (`shadowsAProp`). `select_change_runs.txt` and
`radio_change_runs.txt` are the selects and radios.

A trigger is copied onto the owner of each splice, by `passInlinePure`
(`copyTriggers`) as by `expandCall`, and a component whose only methods are
triggers splices as it would without them (`ownMethods`), so a test build
renders what the app does. A test's call follows the copies through every
splice, `c.inner.pick.change` included (`repointCall`, `copies`). A copy
that is a method of a component built at run time -- the wrapper gtk4 puts
around a select under a reactive `if` or in a tab's panel, its effects being
state -- is called through the instance the Model holds, as a test's
`c.b.reset()` is (`codegen.LowerInstanceReads`). passImplicitState moved the
select's `#id` onto the select, so the wrapper's node takes one of its own,
`<id>__state`, which the call is read through (`nameInstance`), at the copy
a loop's index names, `c.pick__state[1]`. Restored to the event instead, the
invoker was handed the value where it takes a label, and an int did not
compile (`cmd/sngl/testdata/typed_select_in_built_block_runs.txt`). Each copy
names the trigger it was copied from (`FuncLowering.CopyOf`), so a test's
call reaches the root's copy through splices that recorded none by the handle
it reads: the wrapper around a select with no `value` is spliced with a
fresh handle (`keptCopies`). A trigger still unreached -- a copy bubbletea
spliced into each element of a loop, taking the loop's variables, or a node
inside an instance a loop builds -- is refused, naming #318
(`restoreUnreachedTriggers`, and `verifyTriggersReached` at the end of
Lower): the invoker restoring the event reached is the target's own, and
took a label where the override takes a value, so the test did not compile
or chose nothing. A target whose test raises the event with the value itself
(`valueTriggers`, android's semantics actions) keeps the event, and is refused
only through one copy of a loop's, which its raise did not reach
(`cmd/sngl/testdata/typed_select_reach_runs.txt`).

`internal/testtargets` is a separate package from `internal/testutil` on purpose — the platform tests are *internal* test packages (`package html`) that import testutil, so putting the codegen/platform dependency in testutil would close an import cycle.

**A Go type crossing into SNGL is tested with `sngltest/`.** A `go:` value
crosses in two halves — `pkg/go/consteval` encodes it, `codegen/scheme/golang`
types it — and nothing in the compiler forces them to agree.
`sngltest.CheckMarshal(t, v)` runs both over one value and reports which half
is wrong. It is a test helper, not a runtime package, which is why it sits
beside `sngl.go` rather than under `pkg/go/`: `pkg/<lang>/` is what generated
code imports, and the compiler must not be in that graph.

**Nothing typed invalid reaches a package that checked clean.**
`ir.TypInvalid` is the type of what the checker reported an error about, and
of a host declaration it marked unusable; anywhere else it is a type the
checker gave up on without saying so, which `IsAssignableTo` then lets any
misuse through. `TestFixtures` holds every clean fixture to it, override
bodies included, and `TestLibraryHoldsNoInvalidType` every library package
(`internal/fixtures/invalid.go`). A library function with no return
annotation infers its type from its body on demand, as a program's does
(`ensureReturnType`).

`TestFixtures` refuses a diagnostic reported twice: a declaration read twice
-- a component's var registered before its body and checked with it, a body's
declarations bound again for every body in their scope -- reports once, the
other read resolving quietly (`resolveTypeQuietly`, `declareBodyDecls`).

**A program that checked clean either builds to code its language accepts, or
a target declines it with an `ir.Declined`.** Nothing else from codegen is a
legitimate answer: any other error is a compiler fault, and so is a panic. A
target may decline what it cannot express -- a component it has no
implementation for (`ir.UnimplementedComponent`), a second window
(`codegen.OneWindowError`), a closure it has nowhere to run, a `go:` function
called from C -- and declines with `ir.Decline` where no more particular type
says why. A lowering pass that refuses without a target in hand declines with
an empty target, and `lower.Lower` (or `optimize.Optimize`) names the
build's. A refusal written as `fmt.Errorf` is a bug the fuzzer reports, which is
the point of drawing the line in a type rather than in a message.

**What a target cannot call or name, it declines where the program asks.**
A call of a `#[c.native]` function on a build whose handlers reach no C --
`cCalls`, a grant Go and C hold and html and android withdraw -- is declined
by passCMarshal. A `go:` or `js:` function a build cannot call at run time,
called or handed on as a value once folding is done, by the optimizer
(`declineUnrunnableNative`); html runs JavaScript handlers whatever the
language and bridges `go:` to wasm. A call only a component the build renders
nowhere makes is none of the build's -- the lowering drops the component: one
whose only node was under a branch the host folded away, or a class component
of another language (`ir.UnrenderedNodes`), so an android application calling a
`#[kt.native]` in its onCreate leaves a Go artifact of the same file building
(`cmd/sngl/testdata/kotlin_native_unrendered_on_go.txt`). It is asked only once
a decline is found, so a program with none walks nothing more.
passForeignPrimitive asks the same of a node another platform renders and a
call of another platform's function: an android activity a Go artifact never
renders holds `android.theme`. A function or a component of another
platform's package -- `gtk4.quit()` or `html.div` on win32 -- by
passForeignPrimitive, as it does another platform's primitive. A bodiless
intrinsic the language a call is written in has no implementation of --
`time.now` in C, `grpc.call` in the JavaScript of a Go build's page -- by the
generator, at the call it was about to write (`codegen.UnemittedIntrinsic`):
only the generator knows what its own name-keyed dispatch answers, and a
translator with no error to return unwinds from `RequireIntrinsicFallback` to
`codegen.Generate`. Each of these
was code the target's own compiler refused: `fetchHello` emitted bare into Go,
a C conversion handed to the Kotlin translator, which panicked.

`FuzzPipeline` (`fuzz_pipeline_test.go`) holds every build to that. Its input
is a txtar archive, so a seed carries a `go:` module or an OpenAPI document
beside its SNGL, and a target byte: 0 is the archive's own targets -- the
roots it writes, and its `ui.app` on the platforms its `targets` line names --
anything else one supported language/platform pair (`pipelineTargets`, in a
stable order so a corpus entry means the same build next run). Each input runs
as far as it goes, and coverage of each later stage is what the fuzzer keeps an
input for:

1. parse, then check with no target -- a failure is the input's, a skip;
2. not a program, no root of its own to build and no target: a skip;
3. check for the chosen target -- what its library rejects is that target
   declining, at check time, a skip;
4. `build.Emit` under a nil `trust.Policy`, so a fuzzed program runs, reads and
   fetches nothing -- `ir.Declined` and `trust.Refusal` are skips, anything else
   fails;
5. the generated files, boilerplate included, through the checks that run in
   process.

**The in-process checks are the ones that keep a run in milliseconds.** Go is
type-checked a package at a time (`checkGoFiles`, `fuzz_gocheck_test.go`): a
package the output holds is checked from its source, one from this module or a
dependency from the export data `go list -export` builds once per process and
one importer shared by every check reads once (`importExported`), and
anything else -- a project's own `go:` module, a cgo package the host cannot
build -- is an empty stand-in whose selectors pass. Build constraints are
evaluated for the target's OS, windows for win32. JavaScript is parsed by
esbuild. Because the type checker is linked into the fuzz binary, its own
coverage counts: an input that makes a generator emit Go `go/types` has not
seen is kept, which is what pushes the corpus toward varied Go. C and Kotlin
have no in-process check yet; the host toolchains, and running a program's
tests against the interpreter's answer, belong to an offline replay of the
corpus, never to the fuzz loop.

**The seeds are every fixture and every golden**: a fixture as its one file,
a golden with `out/`, `run/`, `testrun/` and `written/` taken out and its
`targets` line kept. Each is added
on its own targets and on one rotating other target, which reaches every
generator without multiplying the corpus by all of them. The seed run is part
of the ordinary suite. A seed's rotating target moves when a fixture is added,
so a bug the seeds found is pinned by a golden or a script of its own, not by
the seed -- or, where the fix is a target declining the program, which neither
can tell from a fault, by an archive in `testdata/pipeline/` whose `targets`
line or own roots name the targets. `TestPipelinePinned` builds each on those
and fails one that stops at the parse or the check, since it pins nothing; the
fuzzer seeds them too. A `declines: <text>` line in an archive's prose names
the decline it pins, and the archive must decline with that text: without one,
any decline passed, and an archive drifted to declining for another reason
unnoticed. `SNGL_FUZZ_SEEDS` is a regexp the seeds' file names are held to, for
rerunning the ones a fix is about, and `SNGL_FUZZ_TARGETS=all` adds every seed
on every target.

```bash
SNGL_FUZZ_SEEDS=radio go test -run FuzzPipeline .   # the seeds whose name matches
SNGL_FUZZ_TARGETS=all go test -run FuzzPipeline .   # every seed on every target
go test -run '^$' -fuzz FuzzPipeline .              # fuzz
```

**An external definition is trusted, as a TypeScript declaration file is.**
A binding -- `#[go.native]`, `#[c.native]`, `#[c.type]`, a fyne `Spec`, a `go:`
import -- claims a symbol, and the build believes it: checking each against
the real package would put the host toolchain and its dependencies in every
build, and the time they take. The Go check's stand-ins -- `import "C"` under
`FakeImportC`, a project's `go:` module, a cgo package the host cannot build --
let any selector on them through for the same reason. So **the fuzzer does not
mutate a macro**: there is no safe change to one, and a mutated
`#[go.native("time", "time.DuratLon")]` names a symbol that is not there, which
is the program's claim and not a fault of the build. An input carrying a macro
(`#[...]`) that no seed writes verbatim is skipped (`archiveMacros`), so the
seeds' own bindings are still lowered under every mutation of the code around
them. A binding macro -- `go.native`, `c.native`, `kt.native`, `gen.native`,
`c.type`, `foreign` -- claims the declaration it annotates too, since a
mutated field of a `#[go.native]` struct names a Go field that is not there, so
its text runs through that declaration (`bindingMacro`). A mark the compiler
checks and lowers, `#[family.crosses]` or `#[macro.owned]`, holds only itself:
the code under it is what the fuzzer is for. A fyne widget binding is the same claim written as a value -- a
`Setter{call="SeyText"}` names a method the widget does not have -- so an input
writing a binding literal (`Spec{`, `Native{`, `Setter{`, `Handler{`, `Arg{`)
with a string no such seed writes is skipped too (`archiveBindingStrings`).
What a Spec splices in as Go is still held to its shape -- an import
path, an identifier, an expression -- since that check costs nothing
(`checkSpecGo`).

**What a build costs is held to a budget.** `TestAllocBudget`
(`internal/build`) compiles the programs under
`internal/build/testdata/budget` for html, android and gtk4 and fails when one
compile's bytes, allocations or IR node visits are more than 1% over the
ceiling `testdata/alloc_budget.txt` records, or more than 3% under it
(`design/performance.md`, *The allocation budget*). It takes the least of five
warm compiles on one thread: no counter is moved by a collection or by how long
the compile took, so a loaded machine does not change them, though a goroutine
another test left allocating would add to all five. It skips under `-race`,
`-asan` and `-msan`, whose builds allocate what theirs do, and off 64-bit. It
runs in the ordinary suite in about five seconds. Its programs are fixtures
like any other, written by `sngl fmt`; a change to one moves its ceiling, so
they change only when the budget is meant to. Recording lowers a ceiling;
raising one is a separate command that takes a reason and is asked for first.
Neither is `-update`: a rerecord of goldens after a codegen change is routine,
and a budget that followed it would hold nothing.

**The heavy tests are heavy because of how many builds they make**, not
because of what any one costs, so what a build allocates is their cost too
(December 2026, one machine, each package alone): the root package's
`FuzzPipeline` seed run compiles each of some 1,670 fixtures and goldens
twice and is half of that package's time; `TestGolden` is the same compiles
again with their output compared; `TestLibraryShared` fingerprints the whole
library once per fixture, which is CPU and no allocation. `cmd/sngl`'s
`TestScript/examples_runs` builds every example once per group of tests per
target and is a third of that package. `internal/cmd/docsgen`'s
`TestWebsiteProducesContent` is one build of the docs site. A test added to
one of these multiplies; a profile of the package (`-cpuprofile`,
`-memprofile`) says by what.

When adding a fixture or directive, confirm it *fails* when the behavior is reverted. Several directives in this repo assert conditions that no test actually evaluates.

Two ways that check passes for the wrong reason. `go test ./internal/checker/`
does not evaluate a new `// ERROR(check)` fixture; the root package's
`TestFixtures` does. And the `sngl` on `PATH` is a proxy that resolves
`./cmd/sngl` against the current directory, so a binary built out of tree has
to be *run* out of tree too, or "does this fail when reverted?" compares HEAD
with itself and says ok.
