# Process-level state and root effects on android (#335, revised)

## Intent

Core Go code in a program (cog-feed-sngl's `core/auth` first) needs Kotlin
to implement its interfaces on Android, and needs startup code to run with an
Android `Context` before any activity, service or worker. Android starts a
process for a service or a worker with no activity, so startup code that only
runs from `MainActivity` misses those cases.

#335 proposed an `#[android.onCreate]` mark on a bodyless `#[kt.native]` func.
The owner rejected that. Startup code is an ordinary `effect` written above
the windows, and its lifetime is the application. For that to mean the process
on android, android's program state has to move out of the activity and into
the process.

## Goals

1. **Root effects bracket the application, on every platform.** An `effect`
   whose position is above every window brackets the application. That
   position is the root of a file, or an artifact's or host's slot (beside
   the windows, e.g. `android.app { effect(…) ui.window {…} }`). Its `@mount`
   runs once the package vars are initialized and before any window is
   presented. Its `@unmount` runs at application teardown. `on`, `@update`
   and the list events mean what they mean anywhere. This is a spec change:
   a sentence in *Effects* and in *Programs*.
2. **Android's application is the process.** All page state lives in a
   process-level holder, so it survives activity recreation, and a service
   or worker started without an activity sees it.
3. **Root effects on android mount in a generated `Application.onCreate`**,
   after the platform runtimes are initialized and the state holder is
   built.
4. **`#[kt.source("<path>")]`** (from #335, unchanged). On a reached
   declaration, it compiles the Kotlin file into the app. The path is relative
   to the declaring `.sngl` and is resolved through the project FS, so it
   can't escape the project. The file is placed under the directory its
   `package` line names. Unreached means nothing is emitted. Two files on one
   path is a build error naming both marks.
5. **`android.Context`** in `sngl:platform/android`:
   `#[kt.native("android.content.Context")] struct Context {}`. It comes with
   a native function `android.appContext() android.Context`, which returns the
   application context the generated `Application` holds. It works from a root
   effect, a window or a test.
6. **Kotlin can implement a `go:`-imported package's interfaces.** Every
   reached, bindable `go:`-imported package is bound by `gomobile bind`
   beside the generated `golib` module, and `-javapkg` is passed so bound
   packages don't clash with app packages. Today only `golib` (`.`) is bound
   (`codegen/platform/android/gomobile.go:21`). gobind fails the whole bind
   on one export it can't express. Tested on 2026-12-08: adding `strings`
   fails on `strings.Cut`'s three results and `CutPrefix`'s non-error second
   result, with no AAR. So only bindable packages are bound.

The point of the whole effort is that cog-feed can drop its own Gradle
project: today it owns `shell/android` with its own `CogFeedApp`,
`bindgolib` (binding `./core/mobile` by hand) and hand-written Kotlin. This
work covers the Application, startup, state, Kotlin sources and binding. The
service, Gradle-dependency and intent-filter marks that follow complete it.

7. **A `kotlin:` importer** (`import ks "kotlin:./android/keystore.kt"`)
   writes the SNGL bindings for a Kotlin file's public declarations. An
   import generates plain SNGL, so every link it makes is one SNGL can
   write: each generated declaration carries `#[kt.native(…)]` and
   `#[kt.source("<the file>")]`. The mark, not the import, carries the file
   into the build, so an import whose declarations go unreached ships
   nothing. `#[kt.source]` stays hand-writable too.

   **How it reads a file, with no JVM of its own.** Spiked 2026-12-08 in
   `tmp/bindprobe/`. kotlinc 2.1's `-Xdump-declarations-to` is gone on both
   frontends, and a `kotlin-reflect` dumper works but needs a JVM.
   1. **Go types, only when the file uses them.** Run
      `gobind -lang=java -javapkg=<prefix>` on the program's bindable `go:`
      packages, then `javac` that Java (0.5 s). The native kotlinc cannot
      read Java source: its native image crashes in IntelliJ's PSI
      (`PicoInitializationException`). It does read the compiled classes.
      This needs a JDK, which `gomobile bind` already requires for any
      android program with `go:` imports. A file that uses no `go.*` type
      needs no JDK.
   2. **Compile.** Run the native kotlinc sngl already fetches
      (`native.go`) on the file, with `-no-jdk -no-stdlib`, against
      `android.jar`, `kotlin-stdlib.jar` and those classes. It took 0.14 s,
      with no JDK on `PATH`. `SNGL_ANDROID_TOOLS=jvm` falls back to the JVM
      kotlinc, as the build does.
   3. **Read the declarations in Go.** Read each class file's
      `@kotlin.Metadata` annotation, which holds `d1` (a protobuf message,
      bit-packed into strings) and `d2` (the string table). Decode it with
      `protowire` against the public `metadata.proto` /
      `jvm_metadata.proto`, covering only what the binding needs: class
      kind (`object`, class, interface), file facades (top-level
      functions), constructors, functions with the `suspend` flag,
      properties, value parameters with the declares-default flag, types
      with nullability and arguments, and supertypes. Refuse, naming the
      file, a metadata version (`mv`) newer than the decoder knows.
   4. Map the declarations to SNGL.

   **Caching.** The importer is a producer registered with
   `internal/gencache` (`design/performance.md`). The SNGL file it writes
   starts with a root `cache.inputs` directive (`sngl:x/gen/cache`) that
   lists what it read, so the store re-runs it only when one of these
   changes:
   - `cache.file` for the `.kt` file and `android.jar`;
   - `cache.setting` for the kotlinc version and the toolchain choice;
   - the `go:` packages' closure, as the `go.deps` entry consteval already
     uses.

   It is recorded where tests run it (`design/testing.md`).

   **The standard library never uses an importer**, for performance and
   reliability: `lib/` declares what it binds by hand (`android.Context`,
   `android.appContext`) as `#[kt.native]`.

## Non-goals

- `#[android.service]`, `#[android.gradle]`, intent-filter marks (#335's
  follow-on).
- Importing Maven or SDK classes (`kotlin:` names local files only for
  now). Hand-written `#[kt.native]` covers SDK types such as
  `android.Context`.
- Moving non-inlined components' state (their own composables' `remember`s)
  to the process. It stays per-activity, written down as a known gap in
  `design/instances.md`.
- Persisting state across process death (`rememberSaveable`, SavedState).

## Anti-goals

- A startup hook that runs only from `MainActivity`.
- Root effects running under `sngl test`. A component test builds its
  component, not the program's roots; this is already true in the
  interpreter (a test reading a var a root effect writes sees the
  initializer). Robolectric instantiates a manifest-declared `Application`,
  so the Kotlin test builds must not run root effects either. A root effect
  that touches Go would crash with `UnsatisfiedLinkError` on the host JVM.
- State leaking between tests. The agent runs every test in one JVM with a
  fresh `MainScreenState` per test, and that must stay.

## Approaches

- **A. `MainScreenState` is the holder in every build (chosen).** Test mode
  already emits every bind, computed and state-reaching func into a plain
  `MainScreenState` class and rewrites reads to `state.x`
  (`compiler_ir.go:577-602, 786-845`). The app gets one instance owned by
  the process, and tests keep building one per test. Normal and test output
  become one path, so `sharedPageState`, `composedCallees` and much of
  `stateScopedFuncs` / `pageTypeMethods` should go. Cost: about 230-300
  android goldens rerecord.
- **B. Every var at file top level** (extending today's "shared binds"
  path). Rejected: tests need a fresh state per test in one JVM, which would
  take a generated reset, and state would leak the way
  `clearCurrentTestModel` already patches around.
- **ViewModel.** Rejected: it survives rotation but is still tied to the
  activity, so a service never sees it.

## Design (decided)

### Android output

- A generated `SnglProcess` object (in the program's package, beside
  `MainScreen.kt`):
  - `fun start(context: Context)` is idempotent. It initializes `SnglSettings`,
    `SnglAssets`, `SnglSql` and `I18n` (moved from `MainActivity.onCreate`),
    builds `state = MainScreenState()`, then mounts the root effects in
    declaration order (files and packages in import order).
  - `lateinit var state: MainScreenState` and the application `Context`
    (what `android.appContext()` reads).
- A generated `SnglApplication : Application()` whose `onCreate` calls
  `SnglProcess.start(this)`. With `main=true` the manifest's `android:name`
  names it.
  - In sources-only `sngl generate` (how cog-feed generates into
    `shell/android/.../ui`), both files are written beside `MainScreen.kt`.
    The host project either names `SnglApplication` in its manifest or calls
    `SnglProcess.start` from its own `Application`.
- `MainScreen(state: MainScreenState = SnglProcess.state)`. `MainActivity`
  calls `setContent { AppTheme { MainScreen() } }`, and no longer initializes
  the runtimes.
- **Teardown.** On a device, nothing calls `__snglTeardown`: Android gives no
  process-end callback (`Application.onTerminate` never runs on devices). Root
  `@unmount`s are documented as not running on android outside tests. The
  test teardown is unchanged.
- **Window effects and timers stay in the composition.** These are an
  effect, a timer or a nav controller placed inside a window. Destroying an
  activity unmounts the window's tree (its `@unmount`s run, its timers stop),
  and recreating it mounts the tree again over the state, which persists.
  This matches how a hidden and re-shown window behaves elsewhere.
- **System back on the last screen moves the task to the back**
  (`moveTaskToBack(true)`), as Android 12+ does for a launcher activity. It
  does not run `@closed` or write `visible`, so reopening shows what was
  there. A window closes only when the program closes it (its `visible`, or an
  `if` around it). When the program closes the last window, the activity
  finishes, as today. Back on an inner screen (nav stack, `canGoBack`)
  behaves as today. This is a spec-visible change on android:
  `design/windows.md` and the spec's window section.
- **Root effects on android are lowered by android, not left as
  `DisposableEffect`s.** `@mount` runs in `SnglProcess.start`. A keyed root
  effect re-keys and reports `@update` the same way it does in a window.
- **Test builds.** `SnglProcess` is not started under a test, and no root
  effect mounts. The agent and native JUnit keep constructing
  `MainScreenState` per test and passing it to `MainScreen`.
  `android.appContext()` under Robolectric returns the test application's
  context.

### Which root effects, and in what order

- Only the program's own package has root effects, since a root is
  permitted only there. They mount in file order, then declaration order.
- A file-root effect belongs to every artifact the package builds, as
  file-root state does. Startup code that calls one platform's natives
  (`android.appContext()`) goes in that artifact's slot, so other targets
  never see it.
- `MainScreenState`'s members stay internal. Hand-written Kotlin (a
  `kt.source`) reaches SNGL state only through SNGL functions it is handed,
  never through the holder's member names, which may be compiler-mangled
  (`visible__instN`).

### `kt.source` in sources-only output

The source root is inferred by stripping the program's package path from
`out`, and each file goes under that root at its own package path. If `out`
doesn't end in the program's package path, the build declines with an
`ir.Declined` naming the mark.

### Other platforms

Root effects already check on every platform. Each platform's generated
output must mount them before the first window is presented and unmount them
at application teardown: gtk4, fyne, win32 and bubbletea at their entry, html
at page load and `pagehide`, and the interpreter's `sngl run`. A platform that
does this already needs only a golden to pin it.

### `go:` binding

- **Bindability is decided by sngl's `go:` importer**, which already reads
  each package's exports. A package is bindable when every exported
  function, method, type and interface fits gomobile's rules: zero or one
  result, plus an optional trailing `error`; parameter and result types
  gomobile supports; and so on. These are gobind's rules restated in one
  place, with a test pinning them against gobind's actual verdict on a few
  packages (a recorded run, since it shells out).
- Each reached, bindable `go:` package's import path is appended to the
  `gomobile bind` call after `.`, with `-javapkg <prefix>`. It resolves
  through golib's module (the host module's `replace`, as today). The
  generated Kotlin that calls `golib.Golib` follows the prefix.
- **An unbindable package is not bound.** A debug log names the export that
  stopped it. If a `kt.source` fails to compile on an unresolved
  `go.<pkg>…` reference, the build error names that `go:` import and the
  export.
- `-javapkg` is passed only when some package is bound beside golib, so a
  program that imports only unbindable packages
  (`testdata/android_go_import.txtar`'s `go:strings`) keeps `golib.Golib`
  and its bind call unchanged.
- The bind runs where it runs today: in `Generator.Build`, Gradle and
  gradle-free alike (`build.go:27-29`). cog-feed moves to the gradle-free
  build, so nothing is written for a host's own bind.

## Testing

Each fixture or golden comes first and must be confirmed to fail without
the change.

- **Spec fixture or golden:** a root effect mounts before the window is
  presented and unmounts at teardown, on each desktop target and html (a
  recorded run where the target runs).
- **Android goldens:**
  - the state holder in a normal build;
  - `SnglProcess` and `SnglApplication`, plus the manifest `android:name`
    (main=true);
  - sources-only output with both files beside `MainScreen.kt` and no
    manifest;
  - root effects in order;
  - a keyed root effect;
  - `kt.source` copied to its package path;
  - an unreached `kt.source` is a `deny`;
  - bind args with the `go:` package and `-javapkg`.
- **Checker fixtures:** a `kt.source` naming a missing file, one escaping
  the project, and two on one path.
- **Robolectric script:** the `kt.source` class is compiled in, root effects
  don't run under test, and state is fresh per test.
- **Recorded android run:** state survives activity recreation (rotate or
  recreate), and back on the last screen then reopening shows the same
  window and state.
- **Android golden:** bind args unchanged for a program whose `go:` imports
  are all unbindable (a `deny` on `-javapkg`).
- **`kotlin:` importer:** a golden of the SNGL it writes for a file with an
  object, a class with a constructor, a nullable return, a default
  parameter, a `suspend` function and a top-level function. Also a fixture
  where an unreached imported declaration ships no file (`deny`), and a
  recorded run that compiles a file implementing a bound Go interface.
- **Bindability:** a test of the importer's verdict on a bindable and an
  unbindable package, checked against gobind (recorded).
- **Checker or build fixture:** `kt.source` in sources-only output whose
  `out` doesn't match the package path declines.
- **Device-runner recorded run:** Kotlin from a `kt.source` implements a
  bound Go interface and is installed from a root effect (the gomobile
  spike).
- `go tool verify -update` with `ANDROID_HOME=/home/claude/Android`.

## Docs

- `docs/reference/specification.md`: *Effects* and *Programs* (root effects
  bracket the application; android never unmounts them on a device).
- `design/ownership.md`'s android bullet: the process is the application,
  and teardown runs only under test.
- `design/architecture.md`'s android paragraph.
- `design/instances.md`: shared state and per-activity component state as
  the known gap.
- `design/windows.md`: android's window close and recreation.
- `design/nodes.md`: `kt.source` and `android.Context`.
- `design/import-schemes.md`: `go:` on android binds the package.
- Stale comments the map found: the `I18n.init` KDoc, `settings.kt:7-9`,
  `codegen.PackageStateFuncs`.

## Left to the builder

- The Kotlin-to-SNGL type map in the `kotlin:` importer: `String` to
  `string`, `T?` to `option[T]`, `suspend` to async, `Unit` to void, the
  sized numerics per `design/types.md`, a class or object to a
  `#[kt.native]` struct. It refuses with the declaration named what it
  can't map, rather than dropping it.
- Where the importer's tool runs live: a plugin scheme
  (`design/plugins.md`) or built in like `c:`. Follow whichever `c:` and
  `go:` use.
- Whether to vendor `metadata.proto` and generate Go from it, or decode by
  hand with `protowire`. Prefer hand-decoding if it stays small, since no
  protoc step is added to the build.

- Names: `SnglProcess`, `SnglApplication`, the `-javapkg` prefix. Whether
  `kt.source` is declared in `sngl:language/kotlin` (preferred) or the
  android platform.
- How the root effects reach android codegen as distinct from window effects
  (an IR flag, or not claiming the `effects` capability for them so
  `passEffect` builds settle functions), and how a keyed root effect observes
  its key off-composition (e.g. `snapshotFlow` on a process scope).
- Var initializers that can't run outside a composition (a `remember*`
  native). Test mode already constructs `MainScreenState` outside one, so
  follow whatever it does, and refuse with an `ir.Declined` if nothing fits.
- Computeds as getters instead of `derivedStateOf` (test mode's choice) or
  memoized on the holder.
- Batch snapshot (several programs in one APK): one `SnglProcess` per doc
  package, with snapshots starting none of their root effects.
- How the Kotlin test builds keep the Application from starting
  (Robolectric `@Config(application=…)`, or a test-mode `SnglApplication` that
  skips `start`).

---

# Process effects and Kotlin interop: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use
> superpowers:subagent-driven-development (recommended) or
> superpowers:executing-plans to implement this plan task-by-task. Steps use
> checkbox (`- [ ]`) syntax for tracking.

**Goal:** Root effects bracket the application on every platform. Android's
state lives in the process and its root effects mount in a generated
`Application`. Kotlin files reach a program through `#[kt.source]` and a
`kotlin:` importer, and bound `go:` packages through gomobile.

**Architecture:** test mode's `MainScreenState` becomes android's only state
placement, with one instance owned by a generated `SnglProcess` object. Root
effects are marked in IR and emitted into `SnglProcess.start` instead of the
composition. `kt.source` is a reach-carried mark like `android.permission`.
The `kotlin:` scheme is a library plugin whose build intrinsic (answered in
android's Go) runs the native kotlinc and decodes `@kotlin.Metadata` in Go.

**Tech stack:** Go, Kotlin and Compose output, gomobile/gobind, the native
kotlinc (`codegen/platform/android/native.go`), `protowire`.

**Spec:** the design above, in this file.

## Global constraints

- Branch `process-effects`; update from `origin/main` by merging, never
  rebasing. Delete this `TODO.md` before merging (CI `no-todo`).
- Every fixture is written by `sngl fmt`. Assert generated code with a golden
  and absence with `deny`, never a grep.
- Confirm each new fixture or golden fails with the change reverted.
- Record android runs with `ANDROID_HOME=/home/claude/Android`. The full
  rerecord is `go tool verify -update`. Make no edits while the full suite
  runs.
- American spelling. Run `go tool mdox fmt --soft-wraps` on every markdown
  file touched. Keep `githooks/pre-commit` installed.
- `lib/` never imports through `kotlin:` (or any importer). It declares
  `#[kt.native]` by hand.
- A build of a program that checked clean succeeds or fails with an
  `ir.Declined`.
- Commit messages state the change and its reason, and carry the attribution
  lines.

## Review focus

1. **Activity recreation** (rotation, process kept): window state persists;
   window effects unmount and remount once; root effects do not run again.
   This is pinned in Task 4's recorded run.
2. **Two tests in one Robolectric JVM:** the second sees fresh state and no
   root effect. This is pinned in Task 3's script.
3. **A Kotlin file whose declarations go unreached:** nothing ships, and the
   build is unchanged. This is pinned in Task 7 (`deny`) and Task 10.
4. **A `go:` import of an unbindable package beside a bindable one:** the
   bind gets only the bindable one, and the build succeeds. This is pinned
   in Task 8's golden.
5. **A var initializer that can't run outside a composition**
   (`rememberScrollState`-style native): the build declines with the var
   named, and doesn't crash at run time. This is pinned in Task 2's fixture.

---

### Task 1: Root effects bracket the application (spec, interpreter, desktop, html)

**Files:**

- Modify: `docs/reference/specification.md` (*Effects*, *Programs*)
- Modify: `internal/interp/` (where `sngl run` mounts the root tree), only
  if the fixture fails
- Modify: the gtk4/fyne/win32/bubbletea/html entries, only where a golden
  shows a root effect mounting after the first window is presented
- Test: `testdata/root_effect_lifetime.txtar` (gtk4, html), and
  `cmd/sngl/testdata/root_effect_runs.txt` (interpreter `sngl run`)

**Interfaces:**

- Produces: `ir.Effect.Root bool` (or the equivalent field on the effect's IR
  node). It is true when the effect's position is the package body, or an
  artifact's or host's slot outside every window. It is set by the checker
  or by `passEffect` (`internal/lower/effect.go`), whichever first knows the
  position.

- [ ] **Step 1:** Write `root_effect_lifetime.txtar`: a program with
  `var order = ""`, a file-root `effect(@mount { order += "m" }, @unmount { … })`,
  and a window showing `order`. Assert on gtk4 and html that the mount is
  emitted before the first present, and the unmount in `__snglTeardown`.
  Write the script test: `sngl run` prints from `@mount` before the window
  and from `@unmount` after close.
- [ ] **Step 2:** Run `go test . -run TestGolden/root_effect_lifetime` and
  `go test ./cmd/sngl -run TestScript/root_effect_runs`. Record what fails;
  passing targets keep the golden as a pin.
- [ ] **Step 3:** Add `Root` and set it. Fix each failing target's entry.
- [ ] **Step 4:** Add the spec sentences: a root effect brackets the
  application, it mounts after package vars initialize and before any window
  is presented, it unmounts at teardown, and on android a device never
  unmounts it.
- [ ] **Step 5:** Run both tests and confirm they pass. Commit.

### Task 2: Android state in `MainScreenState` in every build

**Files:**

- Modify: `codegen/platform/android/compiler_ir.go` (the `!testMode`
  `remember` path at 888-951; `sharedPageState` 1575-1609; `composedCallees`
  1669-1696; `stateScopedFuncs` / `needsStateScope` 1506-1570;
  `pageTypeMethods` 1706-1736; teardown 953-965)
- Modify: `codegen/platform/android/nav.go` (nav stays in the composition;
  `state.s__nav = …` as test mode does)
- Create: `codegen/platform/android/process.go`. It writes `SnglProcess.kt`
  and `SnglApplication.kt`.
- Modify: `codegen/platform/android/scaffold_files.go` (`writeActivityKt`
  loses the runtime inits; `writeManifestXML` adds
  `android:name=".SnglApplication"`), `scaffold.go`, `android.go` (write the
  new files in sources-only output too)
- Modify: `codegen/platform/android/batchsnapshot.go` (one `SnglProcess` per
  doc package)
- Test: `testdata/android_process_state.txtar` (new), all android goldens
  rerecorded, and a fixture
  `testdata/android_state_initializer_composable.txtar` (declines)

**Interfaces:**

- Produces (Kotlin, in the program's package):
  `object SnglProcess { lateinit var state: MainScreenState; lateinit var context: Context; fun start(context: Context) }`
  and `class SnglApplication : Application()`.
  `fun MainScreen(state: MainScreenState = SnglProcess.state)`.
  `start` is idempotent and runs: `I18n.init`, `SnglAssets.init`,
  `SnglSettings.init`, `SnglSql.init` (each where its flag is set), then
  `state = MainScreenState()`, then the root effects (Task 3).

- [ ] **Step 1:** Write `android_process_state.txtar` for a program with a
  package var, a computed, a page func and an inlined component var. Assert
  that `MainScreen.kt` reads `state.x`, that `SnglProcess.kt` and
  `SnglApplication.kt` exist, that the manifest has
  `android:name=".SnglApplication"`, and add a `deny` on
  `remember { mutableStateOf` in `MainScreen.kt`. Write the declining
  fixture: a var initialized by a `remember*` native.
- [ ] **Step 2:** Run `go test . -run TestGolden/android_process_state` and
  confirm it fails.
- [ ] **Step 3:** Make the test-mode path the only path. Delete what only
  the `remember` path used. Move the inits. Drop the teardown
  `DisposableEffect`.
- [ ] **Step 4:** Rerecord the android goldens
  (`go test . -run 'TestGolden/android' -update`). Read a sample of the diffs
  (a nav program, a timer program, `application_teardown`,
  `instance_calls_page_func_app`). Each must change only by state
  placement.
- [ ] **Step 5:** Run `go test ./codegen/platform/android/...` and fix the
  Go tests that assert emitted Kotlin. Commit.

### Task 3: Root effects mount in `SnglProcess.start`; tests run none

**Files:**

- Modify: `codegen/platform/android/effect_ir.go` (skip `Root` effects in the
  composition), `process.go` (emit them into `start` in declaration order)
- Modify: `codegen/lang/kotlin/testlower.go` and
  `codegen/platform/android/android.go` (`robolectricAgentTestKotlin`). Test
  builds name no `android:name`, or set
  `@Config(application = android.app.Application::class)`.
- Test: `testdata/android_root_effects.txtar`;
  `cmd/sngl/testdata/android_root_effect_not_in_test.txt` (Robolectric,
  recorded)

**Interfaces:**

- Consumes: `ir.Effect.Root` (Task 1), `SnglProcess` (Task 2).
- Produces: a keyed root effect observes its key with
  `snapshotFlow { key }` on a process `MainScope()`, running `@unmount(old)`
  / `@mount(new)` on change and `@update` as in a window.

- [ ] **Step 1:** Write the golden. It needs two root effects in two files,
  a keyed one with `@update`, one effect in `android.app`'s slot, and one in
  a window. Assert that the first three are in `start` in file and
  declaration order, and the window's is a `DisposableEffect`. Write the
  script: two tests in one run, where the root effect writes a var; both
  tests see the initializer.
- [ ] **Step 2:** Run both and confirm they fail.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Run both and confirm they pass (`-verify` on the script to
  rerun Robolectric). Commit.

### Task 4: Back on the last screen moves the task to the back

**Files:**

- Modify: `codegen/platform/android/screen.go` or wherever `BackHandler`'s
  `__activity?.finish()` is emitted (see `application_teardown.txtar`)
- Modify: `design/windows.md` (android's window), and the spec's window
  section
- Test: `testdata/android_back_last_screen.txtar`;
  `cmd/sngl/testdata/android_state_survives_recreate.txt` (recorded: recreate
  the activity and assert the state and one window-effect remount; press
  back and relaunch, assert the same window and state)

- [ ] **Step 1:** Write the golden: the root `BackHandler` calls
  `moveTaskToBack(true)`, and `deny` `visible__inst0 = false` there. An
  inner nav back is unchanged. Write the recorded script.
- [ ] **Step 2:** Confirm both fail. **Step 3:** Implement.
  **Step 4:** Confirm they pass. Commit.

### Task 5: `android.Context` and `android.appContext()`

**Files:**

- Modify: `lib/platform/android/android.sngl`:
  `#[kt.native("android.content.Context")] struct Context {}` and
  `#[kt.native("SnglProcess.context")] func appContext() Context`, or
  whatever `kt.native` form reads a property. Mirror how an existing
  property-reading native is declared.
- Test: `testdata/android_app_context.txtar`

- [ ] **Step 1:** Write the golden: a root effect passes `android.appContext()`
  to a `#[kt.native]` func; assert the emitted call. **Step 2:** Confirm it
  fails. **Step 3:** Implement. **Step 4:** Confirm it passes. Commit.

### Task 6: `kotlin.source` mark (checker)

**Files:**

- Modify: `lib/language/kotlin/kotlin.sngl`:
  `func source(path string) ir.Macro`, documented beside `native`
- Modify: `internal/checker/marks_impl.go`. The path resolves relative to
  the declaring file through the project FS (`Resolver.FS`, as
  `Host.ReadThrough`). It is an error when the file is missing or escapes
  the project.
- Test: `testdata/error_kt_source_missing.sngl` (`// ERROR(check)`), and a
  `cmd/sngl/testdata/kt_source_escape.txt` script (a `../` path and a symlink
  out)

**Interfaces:**

- Produces: `ir.Func.KtSources []ir.KtSource` (and on structs), with
  `type KtSource struct { Path string; Abs string; Pos ast.Pos }`. Follow how
  permissions are carried on a declaration.

- [ ] Steps: write the fixture and script, confirm they fail, implement,
  confirm they pass, commit.

### Task 7: `kt.source` files ship by reach

**Files:**

- Create: `codegen/platform/android/ktsource.go`. It collects reached
  declarations' `KtSources`, following
  `codegen/platform/android/permissions.go`. It reads each file's `package`
  line and writes it under `app/src/main/java/<pkg path>/<name>.kt`; in
  sources-only output, under the root inferred by stripping the program's
  package path from `out`.
- Modify: `directbuild.go` (kotlinc gets the files), `android.go`
- Test: `testdata/android_kt_source.txtar` (reached: copied to its path;
  unreached: `deny`; two marks on one path: an `error` line naming both);
  `testdata/android_kt_source_sources_only.txtar` (inferred root, and an
  `out` not ending in the package path declines)

- [ ] Steps: goldens, confirm they fail, implement, confirm they pass,
  commit.

### Task 8: Bind bindable `go:` packages with `-javapkg`

**Files:**

- Modify: `codegen/scheme/golang/importer.go`. Compute
  `ir.NativeImport.Bindable bool` and `BindRefusal string` (the first export
  gomobile can't express, as `"strings.Cut: too many result values"`). The
  rules live in a new `codegen/scheme/golang/gomobile.go`, restating gobind's:
  at most one result plus a trailing `error`; parameter and result types
  among basic types, `[]byte`, `error`, and exported structs or interfaces
  of bound packages; no maps, chans, or slices other than `[]byte`. Read
  gobind's checks in `golang.org/x/mobile/bind` before writing them.
- Modify: `codegen/platform/android/gomobile.go`:
  `gomobileBind(goLibDir, aarPath string, pkgs []string, javapkg string, combo androidtc.Combo) error`
  appends `pkgs` after `.`, and `-javapkg` when `len(pkgs) > 0`. Also
  modify `build.go` and the Kotlin that names `golib.Golib` (follows the
  prefix).
- Test: `codegen/scheme/golang/testdata/` cases, plus a recorded check of
  the verdict against real gobind (`internal/testinputs`); and
  `testdata/android_go_bind.txtar`: a bindable package and `go:strings`,
  with the bind args holding only the bindable one, plus `-javapkg`. The
  existing `android_go_import.txtar` gets a `deny` on `-javapkg`.

**Interfaces:**

- Produces: `ir.NativeImport.Bindable`, the bind package list, and the
  javapkg prefix constant `androidGoPrefix = "go"`.

- [ ] Steps: tests, confirm they fail, implement, confirm they pass, commit.

### Task 9: Kotlin metadata decoder

**Files:**

- Create: `internal/ktmeta/classfile.go`. It reads a class file's constant
  pool and the `RuntimeVisibleAnnotations` attribute for `Lkotlin/Metadata;`
  (`k`, `mv`, `d1`, `d2`, `xs`).
- Create: `internal/ktmeta/decode.go`. It turns `d1` from 8-to-7-bit strings
  into bytes (`BitEncoding`), then decodes protobuf with `protowire`:
  `StringTableTypes`, `Class`, `Package` (file facade), `Function`,
  `Property`, `Constructor`, `ValueParameter`, `Type`, and the flags it
  needs.
- Create: `internal/ktmeta/model.go`.
- Test: exercised through Task 10's golden; plus
  `internal/ktmeta/decode_test.go` over the spike's three class files
  committed under `internal/ktmeta/testdata/` (a decoder is below anything a
  fixture reaches directly).

**Interfaces:**

- Produces:
  `func Read(classes fs.FS) ([]Decl, error)`;
  `type Decl struct { Kind DeclKind; FQName string; Supertypes []Type; Ctors []Func; Funcs []Func; Props []Prop }`;
  `type Func struct { Name string; Params []Param; Result Type; Suspend bool }`;
  `type Param struct { Name string; Type Type; HasDefault bool }`;
  `type Type struct { Class string; Nullable bool; Args []Type }`;
  `DeclKind` is `Class | Object | Interface | File`. An unknown `mv` major
  returns an error naming the class.

- [ ] **Step 1:** Commit the spike's classes (`tmp/bindprobe/nout`). Write
  the test asserting the decoded model for `KeystoreStore` (object;
  supertype `go.auth.Store`; `count(xs: List<String>, n: Int = default): Long`),
  `Widget` (constructor `name: String`; `suspend fetch(): String?`) and
  `KeystoreKt` (file; `topLevel(a: Double): Boolean`).
- [ ] **Steps 2-5:** confirm it fails, implement, confirm it passes, commit.

### Task 10: `kotlin:` scheme

**Files:**

- Create: `lib/x/scheme/kotlin/kotlin.sngl` and `doc.sngl`:
  `gen.scheme(name="kotlin", @generate(out, importPath) { out.file("decls.sngl").add(declarations(importPath)) })`
  and `#[marks.intrinsic("kotlin.declarations", build)] func declarations(path string) string`,
  as `lib/x/scheme/gir`.
- Create: `codegen/platform/android/ktimport.go`. It registers the intrinsic
  (`buildhost.RegisterIntrinsic`, as `codegen/platform/gtk4/girwidgets.go`)
  and the gencache producer. The producer runs:
  1. gobind `-lang=java` plus `javac` for the program's bindable `go:`
     packages, only when present;
  2. the native kotlinc with
     `-no-jdk -no-stdlib -no-reflect -cp android.jar:kotlin-stdlib.jar[:goclasses]`;
  3. `ktmeta.Read`;
  4. the type map.

  It writes `cache.inputs { cache.file(<kt>), cache.file(<android.jar>), cache.setting("android.kotlinc", …), cache.entry(<go deps>) }`
  first, then each declaration with `#[kt.native("<Name>", "<fq>")]` and
  `#[kt.source("<path>")]`. A declaration the map can't type is refused with
  `out.note` naming it.
- Modify: `design/import-schemes.md` (a `kotlin:` section).
- Test: `testdata/kotlin_import.txtar` (the generated SNGL for the spike's
  file); `cmd/sngl/testdata/kotlin_import_unreached.txt` (`deny` on the `.kt`
  in the APK sources); `cmd/sngl/testdata/kotlin_import_store.txt` (a second
  check replays from the store; editing the `.kt` reruns it).

- [ ] Steps: tests, confirm they fail, implement, confirm they pass, commit.

### Task 11: Go↔Kotlin end to end, and docs

**Files:**

- Test: `cmd/sngl/testdata/android_go_kotlin_device.txt`
  (`testRunner="device"`, recorded). A `kotlin:`-imported object implements
  a bound Go interface and is installed from a root effect; a window shows
  what Go read back through it.
- Modify: `design/ownership.md` (android bullet), `design/architecture.md`
  (android paragraph), `design/instances.md` (shared state, with
  per-activity component state as the known gap), `design/nodes.md`
  (`kt.source`, `android.Context`), `design/import-schemes.md` (`go:` on
  android binds). Fix the stale comments: the `I18n.init` KDoc,
  `settings.kt:7-9`, `codegen.PackageStateFuncs`.
- Update #335 with what shipped and close it; open the follow-on (service,
  gradle, intent-filter marks).

- [ ] **Step 1:** Write the device script; record on the phone.
- [ ] **Step 2:** Write the docs; run `go tool mdox fmt --soft-wraps` on
  each.
- [ ] **Step 3:** `go tool verify -update` with `ANDROID_HOME` set, then
  `go tool verify`. Read verify's own `exit=` and FAIL rows.
- [ ] **Step 4:** Delete `TODO.md`. Commit. Open the MR.
