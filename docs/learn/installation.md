---
title: Installation
order: 1
description: How to install the SNGL CLI
---

## Download Prebuilt Binaries

Prebuilt binaries are available for common platforms. Download the `.gz` for
your system, decompress it (`gunzip sngl-*.gz`), make it executable
(`chmod +x sngl-*`), rename it to `sngl`, and place it on your `PATH`.

```sngl mode=body
import html "sngl:platform/html"

html.div(class="downloads", innerHTML="<!-- sngl:downloads -->")
```

## Install from Source

Building from source requires Go 1.27 or later.

```bash
go install duckfam.us/sngl/cmd/sngl@latest
```

Or from a checkout:

```bash
git clone https://github.com/sngl-lang/sngl.git
cd sngl
go install ./cmd/sngl
```

This puts `sngl` in `$(go env GOPATH)/bin`, which should be on your `PATH`.

A Go target's build writes a go.mod for the generated program. Run outside any
Go module, it pins the sngl runtime to the version the binary was built from,
and when that is not a version the module proxy can serve -- a checkout with
uncommitted changes, or one built without its VCS information -- it warns:

```text
this sngl was built from a version the module proxy cannot serve; the generated program builds against the latest sngl runtime instead
```

The program still builds, against a runtime that may not match the generated
code. To build against your checkout instead, run `sngl` from inside it, or
point `SNGL_HOST_GO_MOD` at its `go.mod`; run inside a Go module of your own, the
build uses that module's requirements and does not warn.

## Verify Installation

```bash
sngl version
```

A prebuilt binary prints the release it was built from (`git describe --tags`),
its commit and its build time:

```text
sngl <release> (commit <short hash>, built <RFC 3339 time>)
```

A binary built with `go install` prints `sngl dev (commit none, built unknown)`.

## What Each Target Needs

The `sngl` binary type-checks and generates code for every target on its own.
Building or running what it generates needs that target's toolchain:

| Platform    | Language             | Needs                                                                                     |
|-------------|----------------------|-------------------------------------------------------------------------------------------|
| `html`      | `none` (the default) | nothing: the output is static HTML and JavaScript                                         |
| `html`      | `go`                 | Go, to build the generated HTTP server                                                    |
| `bubbletea` | `go`                 | Go                                                                                        |
| `fyne`      | `go`                 | Go with cgo, a C compiler, and the OpenGL and X11 development headers                     |
| `gtk4`      | `go`                 | Go with cgo, a C compiler, and the GTK 4 development files                                |
| `gtk4`      | `c`                  | A C compiler and the GTK 4 development files                                              |
| `win32`     | `c`                  | MinGW-w64, which cross-compiles from any host; Wine to run or test it off Windows         |
| `android`   | `kotlin`             | The Android SDK (compileSdk 35); a `go:` import also uses gomobile, the NDK and JDK 17–23 |

On Debian or Ubuntu, the desktop targets need:

```bash
# fyne
sudo apt install gcc libgl-dev libx11-dev libxcursor-dev libxrandr-dev \
    libxinerama-dev libxi-dev libxxf86vm-dev
# gtk4
sudo apt install gcc libgtk-4-dev gir1.2-gtk-4.0
```

win32 cross-compiles with MinGW-w64, for `amd64` by default and `386` with the
platform's `arch` option, and `sngl run` and `sngl test` run the program under
Wine:

```bash
sudo apt install mingw-w64 wine
```

`sngl build` and `sngl run` build an android program without Gradle or a JVM.
A Go program or a `go:` import, `sngl test --platform android`, a project
generated with `--opt main=true`, and any build with `--opt gradle=true` go
through Gradle, which needs JDK 17–23.

The gtk4 platform reads its widget set from the system's `Gtk-4.0.gir`. Without
one it falls back to a bundled subset of the widgets SNGL wraps, which is enough
to check and generate a program; building it still needs GTK 4 installed.

## Files SNGL Writes

Beside what a command is asked to write, `sngl` keeps files in three places:

| Place                                        | Holds                                                                                                                                      |
|----------------------------------------------|--------------------------------------------------------------------------------------------------------------------------------------------|
| `$XDG_CACHE_HOME/sngl`, or `~/.cache/sngl`   | Fetched imports, downloaded toolchains and the directories programs are built in. `sngl pkg cache clear` removes it, and it is made again. |
| `$XDG_CONFIG_HOME/sngl`, or `~/.config/sngl` | What you have granted projects (`trust.sngl`).                                                                                             |
| `.tmp/sngl` in a project's module            | The program that evaluates a `go:` function at build time, which has to be in the module it imports. It holds a `.gitignore` of its own.   |

On macOS and Windows the configuration, and part of the cache, are in those
systems' own directories.

## Editor Support

An LSP server provides diagnostics, hover, and completion:

```bash
sngl lsp
```

The repository carries editor integrations that start it for `.sngl` files:

- `editors/vscode/` — a VS Code extension with syntax highlighting and LSP setup.
- `editors/neovim/` — a Neovim plugin with Tree-sitter highlighting and LSP setup.
- `editors/tree-sitter-sngl/` — the Tree-sitter grammar, for any editor that
  supports one.

For any other editor, configure `sngl lsp` as the language server for `.sngl`
files.
