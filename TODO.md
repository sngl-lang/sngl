# Build configuration redesign (#289)

The plan for the branch `build-options`. CI's `no-todo` job fails while this file exists; delete it in the commit that finishes the work, moving what is still open to `ISSUES.md`.

Declaration names below (`go.binary`, `gtk4.app`, `html.server`, `build.program`, `ui.surface`, `build.opt`) are working names.

## The design, as settled 2026-12-06

**`output` blocks go away**, and so do `--lang`, `PLATFORM` and `LANGUAGE`. A program either uses the generic `ui.app` or writes its targets itself.

### Four tiers, one family each

| Position           | Accepts         | Members                                                                                                                 |
|--------------------|-----------------|-------------------------------------------------------------------------------------------------------------------------|
| document root      | `root`          | artifacts: `go.binary`, `go.library`, `c.binary`, `android.app`, `html.site`; and `ui.app`                              |
| inside an artifact | `build.program` | hosts: `gtk4.app`, `html.server`, `fyne.app`, `bubbletea.program`, `win32.app`; later `cli.app` and a command's content |
| inside a host      | `ui.surface`    | `ui.window`, and a program's own surface components                                                                     |
| inside a window    | `ui.node`       | widgets                                                                                                                 |

- **A root is an artifact**: what a build writes out. It carries packaging options as const props, and the `#id` a `--target` names. A target is written at the document root, never inside a component.
- **A host runs inside an artifact** and shows surfaces. It provides the `host` compile-time context to its content and carries its own options (`listen`, `id`). It carries no chrome: no title, back or menu.
- **`android.app` and `html.site` are artifact and host in one**: `root` members whose slot takes `ui.surface`.
- **`ui.window` moves from `root` to `ui.surface`** and is otherwise what it is today, menu and all: windows are siblings, an additional one written beside the main one in the surface component that holds the state. Its override is chosen by `host`, so what it means is the platform's.
- Loose widgets under a host, a window at the document root and a host with no artifact are each an ordinary membership error.
- The compiler's `_application(windows ...component root)` is this shape already; a host is its public form.

```sngl
go.binary #desktop(name="pokedex") {
    gtk4.app(id="us.duckfam.sngl.pokedex") { Pokedex() }
}

go.binary #web(name="pokedex-web") {
    html.server(listen=":8080") { Pokedex() }
}

android.app #phone(package="us.duckfam.sngl.pokedex", color=#dc0a2d) {
    Pokedex()
}

component Pokedex ui.surface {
    var language option[string] = null
    i18n.locale(offered(language)) {
        ui.window #pokedex(title=pages.current.title, canGoBack=pages.canGoBack(), @back { pages.back() }) {
            component menu { … }
            nav.stack #pages { … }
        }
    }
}
```

One binary may hold two hosts, as subcommands, once `sngl:cli` exists:

```sngl
go.binary #pokedex(name="pokedex") {
    cli.app {
        cli.command(name="gui", default=true) { gtk4.app(id="…") { Pokedex() } }
        cli.command(name="serve") { html.server(listen=":8080") { Pokedex() } }
    }
}
```

### `ui.app`, the generic target

```sngl
ui.app #calculator(name="Calculator", icon="icon.svg", id="us.duckfam.sngl.calculator", color=#f59e0b,
    @key(e, stop) { … }) {
    var state calc.Calc
    ui.vbox { … }
}
```

- A `root` member whose content is `ui.node`s. Each platform overrides it as one artifact, one host and one main window, forwarding the window's props; on gtk4, `go.binary(name=name) { app(id=id) { ui.window(title=title, …) { content } } }`.
- The override built is the one for the `platform` build option, which nothing but `ui.app` reads. Each platform picks its own language (Go for gtk4 and win32, a static site for html); the other pairing is an explicit root.
- **No default platform**: a build of a `ui.app` with no `--platform` is an error naming the platforms.
- It holds what is portable and may grow for convenience: `name`, `icon`, `description`, `version`, `id`, `color`, and the main window's `title`, `menu`, `canGoBack`, `@back`, `@key`, `@error`.
- **It exposes no platform option and no second window.** A program that wants either writes the artifact and host. A `sngl:ui/desktop` package may later hold what does not apply to every platform; `ui.window` already fits html and android poorly.

### Build options

A mark on a `const` or a `component const` makes its value the command line's:

```sngl
enum Env { dev, stg, prod }

// Which backend and branding to build.
#[build.opt]
const env = Env.dev
```

- `--opt env=prod` is checked against the declaration's type; the default is what the declaration says.
- On a `const` it is one value for the build. On a `component const` the command line sets the root value and a provider may set another for a subtree.
- A value the command line can write: a scalar, an enum member by name, a list of those.
- Options are the program's. A platform's own are const props of its artifact and host.

### Command line

```
sngl build                              # every root in the package
sngl build --target desktop,web         # the roots named
sngl build --platform gtk4,html         # what a ui.app builds
sngl build --opt env=prod
```

## Steps

1. [X] **Build options** on a `const` (a `component const` and a list value are not done). The mark, the checker's rule for what may carry it, the build writing the command line's value, `--opt` routed to a declared option first and to today's generator options while those exist.
2. [X] **Artifacts and hosts** over today's backends, one host per artifact: the `build.program` and `ui.surface` families, `ui.window` in `ui.surface`, `--target` on `generate`, `build` and `run`. `go.binary`, `c.binary`, `android.app`, `html.site`; `gtk4.app`, `fyne.app`, `win32.app`, `bubbletea.program`, `html.server`. Left for the steps below:
   - `root` still takes a surface (`checker.familyAccepts`, `ir.HoldsSurfaces`), for the programs `output` builds; step 5 removes both.
   - An artifact's props repeat the options of `output` and of its language's and platform's nodes, which stay the schema until step 5 moves them.
   - `android.app`'s `color` is the platform's hex string, not a `color`.
   - `go.library`; `main` is still the command's (`sngl build` sets it), not the artifact's.
   - A node's `#id` at the root of a file is the package's, so two artifacts each writing `ui.window #main` directly are a duplicate id; state and ids belong in the surface component.
   - gtk4 and win32 are configured for one language per check (the first host's artifact), as with two `output` pairs.
   - `sngl generate` of several targets writes them into one directory, as it does for an `output` block.
3. [X] **`ui.app`**, bodyless in `sngl:ui`, overridden by every platform as an artifact, a host and a window; a build with no `--platform` is an error naming the platforms. Left:
   - `--platform` takes one platform, not a list.
   - `menu` is not forwarded: a slot of `menuItem` data cannot be handed on to another component's slot. Needs a way to pass a data slot through.
   - `id` reaches android's `package` only (no other artifact has an id option), and `color` is android's hex string.
   - Content cannot hold state the app's own props read (`title="Count {count}"` with `var count` in the block): a node's arguments do not see its block, as for `ui.window`. The design's calculator example assumes they do.
   - A `ui.app` beside explicit roots: `--platform` builds the app, a build with no flags the roots; unspecified.
4. [X] **`host`**, a compile-time context `sngl:builtin` declares as `component const host build.platform = PLATFORM`; the examples, the website and the docs read it in place of `PLATFORM`. The library read neither. Left:
   - Its values are the platforms' nodes, `host == gtk4.platform`, not the design's `gtk4.host`: renaming the node renames every `[platform]` override and belongs with step 5's sweep, if the name is wanted.
   - No host provides it: with one host to a build the root value is the host's. `gtk4.app` providing `host(gtk4.platform)` to its content is for several hosts in one binary.
   - `PLATFORM` and `LANGUAGE` are still declared, for the fixtures step 5 migrates. What replaces `LANGUAGE` is not designed: nothing in the library or the examples reads it, and the language is the artifact's rather than the host's.
5. [ ] **Migrate** every fixture, golden, script, example and doc off `output`; remove `output`, `ir.Output`, `--lang`, `PLATFORM`/`LANGUAGE` and the spec's section; `root` stops taking a window (`checker.familyAccepts`, `ir.HoldsSurfaces`). Full rerecord. Decided with the owner 2026-12-06/07:
   - **Not mechanical.** Read what each fixture asserts and adapt it; drop one whose subject is gone. Expect a dozen patterns; ask about a pattern that is unclear.
   - **Fixtures use `ui.app`.** No generic root that takes surfaces (a `ui.surfaces` prototype was rejected).
   - **Goldens name platforms on a `targets` line** in the archive comment, beside `deny`: `targets bubbletea gtk4 html`. It is what a `ui.app` is built for; explicit roots in the fixture are built as well. Scripts pass `--platform`.
   - **`--lang` goes.** A platform's second language (c/gtk4, c/win32, go/html, go/android) is an explicit artifact. A fixture with one body in both languages keeps one file: `ui.app` for the default pair and an explicit root around the same content component beside it. So an app and explicit roots may share a package: `--platform` builds the app, a build with no flags the explicit roots.
   - **Only the window moved.** `c.link`, `time.timer`, `effect` and a root `if` stay at the root of a file where they are.
   - **A fixture that needs a real window** (several windows, `open`/`close`, `visible`, `@closed`, `menu`, `favicon`, a root component holding windows) writes explicit artifacts and hosts around a surface component.
   - **Scripts in `cmd/sngl/testdata` that test compilation rather than the CLI** are migrated in place first; list the ones to move to `testdata/` here as they are met.
   - Survey (`output` in 803 fixture programs): one plain window 613; window `#id` nothing reads ~97 (drop the id); second-language pairs ~115 (c/gtk4 49, c/win32 29, go/html 34, go/android 3); options in `output` ~90 (platform 67, language 13, output 5, `@run` 20); root siblings ~65; real windows ~40; `PLATFORM`/`LANGUAGE`/`output` rules themselves ~10.
   - **Done so far:** the `targets` line; 528 plain one-window goldens are `ui.app` (486 with generated code unchanged, 35 rerecorded for a dropped window `#id` or a renumbered name). `tmp/migrate_plain.py` did it and is not kept. Reverted for a hand: `window_under_if`, `window_under_if_runs`, `image_sources` (favicon), `nav_stack_html_menu_const` (menu).
   - 59 second-language goldens are done the same way (`canvas_under_branch` is the exemplar): 52 unchanged, 7 rerecorded -- six C builds lost an `_rtSignalEmit` nothing called, which a build of one root no longer reaches.
   - **`sngl:x/c` is merged into `sngl:language/c`** (owner: it predates C codegen), so a fixture importing both has one `c`.
   - **android built with Go** (5 fixtures) is not an artifact of its own. Owner: it should be shaped like an Android app -- `android.activity` declarations, permissions, intent handlers -- and importing Go implicitly adds the library. Not designed further; those fixtures wait.
   - **`sngl test --target <id>`** (owner, 2026-12-07) runs the tests in the language, on the platform and with the options of the root of that `#id` (`build.NamedTarget`, read from the AST before the check); the test still mounts the component it takes. `--language` goes with `--lang` once the ~45 scripts that pass it name a root instead. `cmd/sngl/testdata/test_target.txt`.
   - **Goldens: done but the three that build android in Go.** A fixture with real windows writes them in a surface component each artifact's host holds; a timer or func reading a node by `#id` moves in beside it. `html.site` gained `maps` and `bubbletea.program` `reservedNames`. The pinned archives in `testdata/pipeline` name their platforms on a `targets` line as goldens do (two android-in-Go ones wait).
   - **Scripts: 113 of 118 `output` scripts done**, by `tmp/migrate_script.py` and a hand for 25. A bare `generate`/`build`/`run` of a one-pair file gained `--platform`; one of several pairs writes explicit roots. `output_once_per_package` is dropped: its subject is gone. Met on the way and fixed: an unknown `--opt` was accepted on a `ui.app` build (`ResolveTargets` validated only the no-flag path); `ir.BuildOf` now builds the root the program writes for the target (`ir.OutputFor`), which `sngl test --target` of a whole-program test, `sngl snapshot` and `sngl dump` need.
   - **The `.sngl` fixtures are off `output`.** Seventeen wrote it in passing and are `ui.app`. Dropped, their subject being the block's own shape: `error_output_entry_removed`, `error_output_language_under_language`, `error_output_platform_under_output`, `error_output_unknown_target`, `output_group` (`error_artifact.sngl` holds the artifact's membership errors). Rewritten against a root: the const-option pair (`error_artifact_impure_option`, `error_artifact_reactive_option`), `error_run_undeclared_platform`, `error_time_now_is_not_constant`.
   - **Left in scripts:** `c_win32_layout_runs`, `check_js_import` (js/html), `generate` (bad output blocks, its subject), `html_attrs_choice_runs` and `list_tag_from_state_runs` (no root window), `markup_interpreted`, `scope_rules` (reads `PLATFORM`); about 80 commands naming a second language (41 `generate` of go/html, C `generate`/`build`/`run`, android in Go, `dump`).
   - **A root `ui.window` in a file with no `output` is swept to `ui.app`** where it is the file's one plain window: 663 `.sngl` fixtures and 784 script files (`tmp/sweep.py`). A script file that tests C through a stub root holds the app's window in it (84 files), since a whole-program test in C builds that root. Left as windows for the flip: a file of several windows or one read by `#id`, and a root window in an imported package (a dozen scripts), which `ui.app` refuses. The five plain examples (`hello`, `canvas`, `todo`, `hello-i18n`, `showcase`) are `ui.app`. Still to do: the examples with options or a root component (`calculator`, `pokedex`, `i3blocks`; `bookshelf` is a `ui.app` with its name and description, `http-session` a `go.binary` holding an `html.server`, which `sngl generate` writes no `main()` for), `website.sngl`, the doc browser and the docs. The Go tests' embedded programs are done (107 files): a helper names the platform, so the `output` line each carried is dropped and its window is `ui.app`; `internal/build`'s write explicit roots. Flip `familyAccepts` to find the rest.
   - **Owner, 2026-12-07, on what was left:**
     - *go/html from a `ui.app`* means editing the source to write `go.binary { html.server { … } }`; that is intended. The ~40 `generate --platform html --lang go` commands get the root in their source and name it with `--target`.
     - *`calculator` and `pokedex`* keep their tests, which need a real window (`c.calculator.key(…)` on the window's `#id`; pokedex's `menu`, `canGoBack` and `@back`). `Calculator` and `Pokedex` become `ui.surface` components an explicit root per platform holds.
     - *A root window in an imported package* is not used: the ~25 in the scripts are empty `window {}` placeholders. Delete them; one with content is exposed as a component.
     - *`main()`*: a root the program writes is a program, so it builds with its entry and `package main` under `sngl generate` too (`internal/build.emitTarget`). Go another program links is `go.library` (`#[gen.name("go", library=true)]`), which names its `package` and has no entry: `examples/todo` and the doc browser are one each, and `generate_go_library.txt` pins both. So `sngl generate` of an android app writes the Gradle project. Still to do: take `package` off the Go hosts (`gtk4.app`, `fyne.app`, `bubbletea.program`, `html.server`), and say so in the spec and `getting-started.md` (`--opt main=true`). Renaming `go.binary` to `main` was floated, not decided.
   - **`root` takes no window** (2026-12-07). `checker.familyAccepts` is gone. A fixture, script or Go test that wrote several windows, or a `root` component of them, writes a `ui.surface` component (`shell` where it had no name); one whose command builds it names a root that holds it; one that only tests components has no root at all. `none.program` is the interpreter's root, which `ui.app`'s override there needs. Dropped, their subject being a window at the root of a file: `error_window_id_collision`, `internal/checker/window_handle_test.go`, `scope_rules`' `PLATFORM` shadow. The five Go-on-android fixtures are `ui.app` beside the `output { go { android } }` they still write.
   - **Open with the owner:** Go on android (those five fixtures, five script commands) is the last real user of `--lang` and of `output`; interpreting under a platform's host (`sngl run --lang none --platform fyne --opt host=mem`, four commands) needs a spelling without `--lang`. Until both are settled `output`, `--lang`, `PLATFORM`/`LANGUAGE` and `ir.HoldsSurfaces` stay.
   - **Still to write:** `design/windows.md` reads as if the root of a file held windows; `package` on the Go hosts; an android library artifact (`--opt main=false` stands in); the spec's remaining mentions of `output` (lines 41, 409, 1046, 1074, 3315) and of `PLATFORM`/`LANGUAGE`.
   - Order: the golden harness's `targets` line; the plain-window goldens; second-language and option fixtures; real-window fixtures; scripts; examples, website and docs; then the removals and the full rerecord.
6. [ ] Before merge: `go tool verify` green, MR description, this file deleted.

Later, each its own change: `sngl:cli` and several hosts in one binary (whether they share one settle loop is open); `nav`, which was fitted to the window as it is; `sngl:ui/desktop`. `sngl tool rf`, AST refactoring commands in the manner of rsc.io/rf (owner, 2026-12-07): this migration ran on throwaway regex scripts, which misread a second window under a root provider, a window in an imported package and a prop named like an `#id`.

## Open

- The names above.
- What `sngl run`, `sngl test`, `sngl snapshot` and `sngl dump` take: `--platform` as the option, and `--target` where a package has roots of its own.
