# Build configuration redesign (#289)

The plan for the branch `build-options`. CI's `no-todo` job fails while this file exists; delete it in the commit that finishes the work, moving what is still open to `ISSUES.md`.

## The design, as settled 2026-12-06

**`output` blocks go away.** A program either uses the generic `ui.app` or writes a platform's own root and sets options on it.

**`ui.app` is the main surface.** It is a member of `root` and its content is `ui.node`s, not windows:

```sngl
ui.app(name="Todo") {
    ui.vbox { … }
}
```

- It takes over what `output` holds for every target (`name`, `icon`, `description`, `version`) and what the first window holds today (`title`, `menu`, `canGoBack`, `@back`, `@key`, `@error`).
- Each platform overrides it in its own package. The override built is the one for the `platform` and `language` build options, and nothing but `ui.app` reads those two.
- There is no default platform: a build of a program whose root is `ui.app` with no `--platform` is an error naming the platforms that override it. `--lang` left out takes the platform's own default.
- A platform's options are not exposed through `ui.app`. A program that wants one writes what the override uses under the hood, a root the platform declares (`html.site`, say, of which `ui.app` on html is the one-page case). The platform roots are where today's per-target options go, and they expose more than `output` did.

**`ui.window` is an additional surface, and a `ui.node`.** It is written inside the app, out of flow as `ui.modal` is, so `if details { ui.window(…) { … } }` is ordinary tree membership. `root` then holds only what a build outputs. On html the app is the document and every window a dialog; on bubbletea and android the app is the one screen.

**A build option is a declaration of the program.** A mark on a `const` or a `component const` makes its value the command line's:

```sngl
enum Env { dev, stg, prod }

// Which backend and branding to build.
#[build.opt]
const env = Env.dev
```

- `--opt env=prod` is checked against the declaration's type; the default is what the declaration says.
- On a `const` it is one value for the build. On a `component const` the command line sets the root value and a provider may set another for a subtree.
- A value the command line can write: a scalar, an enum member by name, a list of those.

**`--target name` names the roots to build**; with none named, a build builds every root the package body reaches.

**`PLATFORM` and `LANGUAGE` go.** Code that asks where it runs reads the `host` compile-time context, which a platform's `ui.app` override (or its own root) provides to its content.

## Steps

1. [ ] **Build options.** The mark, the checker's rule for what may carry it, the fold reading the command line's value, `--opt` routed to a declared option first and to today's generator options otherwise. Fixtures and a script test for a typed refusal.
2. [ ] **`ui.app`**, bodyless in `sngl:ui`, overridden by every platform over today's backend entry and first-window primitive. `platform` and `language` as the options it reads; the no-platform error.
3. [ ] **`ui.window` as a node** inside the app, on every platform.
4. [ ] **Platform roots** (`html.site` and the others), each carrying the options its `output` node carries today.
5. [ ] **`host`** replaces `PLATFORM` and `LANGUAGE`.
6. [ ] **Migrate** every fixture, golden, script, example and doc off `output`; remove `output`, `ir.Output`, `--lang`/`--platform` as flags of their own, and the spec's section. Full rerecord.
7. [ ] Before merge: `go tool verify` green, MR description, this file deleted.

## Open

- The mark's name and package (`build.opt` above is a placeholder).
- What `sngl run`, `sngl test`, `sngl snapshot` and `sngl dump` take once `--platform` is an option: the same spelling, read as the option.
- What an additional `ui.window` is on bubbletea and android: an overlay, or declined.
- Names of the platform roots, and whether #289's `go.binary` / surface split lands here or after.
