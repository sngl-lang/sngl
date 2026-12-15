---
title: Getting Started
order: 20
description: Build a SNGL app from Hello World to a todo list
---

```sngl mode=package
import "sngl:ui"

var runPlatform = "html"
var generateTarget = "html"
var embedTarget = "html"

component whenSelected(selected string, value string, content option[component ui.node]) ui.node {
    if selected == value {
        ui.vbox(style={gap=12px}) {
            content
        }
    }
}
```

This tutorial walks through building a SNGL app from a one-line Hello World up
to a full todo list, then shows how to embed the generated code in a larger
project.

## Hello, World

A SNGL app is a tree of components. The smallest is `ui.app`, one window written
once for every platform, holding a single text node:

```sngl
import "sngl:ui"

ui.app(title="Hello") {
    ui.text(value="Hello, World!")
}
```

`import "sngl:ui"` brings in the UI library under the name `ui`. Save the
file as `hello.sngl` and run it in a browser:

```bash
sngl run hello.sngl --platform html
```

## Reactive state and binding

State is declared with `var` (mutable) or a zero-argument `func` (derived). The
`:value` prefix on a prop is two-way binding: changes flow both ways. Replace
the contents of `hello.sngl` with:

```sngl
import "sngl:ui"

ui.app(title="Hello") {
    var name = "World"
    func greeting() => "Hello, {name}!"
    ui.vbox(style={gap=8px, padding=16px}) {
        ui.text(value=greeting)
        ui.input(:value=name)
    }
}
```

When the user types in the input, `name` updates, `greeting` recomputes, and
the text re-renders. No subscriptions to wire up. `value=greeting` names the
function without calling it: a zero-argument function is called wherever its
value is read, so the prop always shows the current greeting.

## Run it on any platform

Pick a target. The same source compiles to all of them. The first run of a Go
target downloads and compiles its dependencies, which can take several minutes
with no output; later runs start in seconds.

```sngl mode=island
import "sngl:ui"

ui.hbox(style={gap=8px}) {
    ui.button(text="HTML", @click { runPlatform = "html" })
    ui.button(text="BubbleTea (TUI)", @click { runPlatform = "bubbletea" })
    ui.button(text="Fyne (Desktop)", @click { runPlatform = "fyne" })
    ui.button(text="GTK 4 (Desktop)", @click { runPlatform = "gtk4" })
    ui.button(text="Android", @click { runPlatform = "android" })
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=runPlatform, value="html") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl run hello.sngl --platform html")
        }
        markup.paragraph {
            markup.text(value="Builds a static page and serves it, printing the local URL to open. Pass ")
            markup.monospace {
                markup.text(value="--opt listen=:8080")
            }
            markup.text(value=" to pick the port. For live reload while you edit, use ")
            markup.monospace {
                markup.text(value="sngl preview hello.sngl")
            }
            markup.text(value=" instead.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=runPlatform, value="bubbletea") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl run hello.sngl --platform bubbletea")
        }
        markup.paragraph {
            markup.text(value="Compiles to a Bubble Tea program and runs it inline in your terminal. Tab moves between controls, Enter presses a button, Space toggles a checkbox, and typing goes to the focused input. Quit with Ctrl-C. Needs a Go toolchain.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=runPlatform, value="fyne") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl run hello.sngl --platform fyne")
        }
        markup.paragraph {
            markup.text(value="Builds and opens a native desktop window with Fyne. Needs a Go toolchain, a C compiler, and the OpenGL development headers Fyne builds against.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=runPlatform, value="gtk4") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl run hello.sngl --platform gtk4")
        }
        markup.paragraph {
            markup.text(value="Builds and opens a native GTK 4 window through cgo. Needs a Go toolchain, a C compiler, and the GTK 4 development files.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=runPlatform, value="android") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl run hello.sngl --platform android")
        }
        markup.paragraph {
            markup.text(value="Generates a Jetpack Compose project, builds the APK, and installs it on the connected device or emulator. Needs the Android SDK.")
        }
    }
}
```

## Generate code you can wrap

`sngl run` is for iteration. To produce source you can ship inside a larger
project, use `sngl generate`, which writes the code to a directory (`-o`) and
stops. Each target's options, passed as `--opt key=value`, are listed on its
page under [Platforms](/platforms/index.html), and offline by
`sngl doc <platform> platform` (`sngl doc android platform`). Pick a target:

```sngl mode=island
import "sngl:ui"

ui.hbox(style={gap=8px}) {
    ui.button(text="Static HTML", @click { generateTarget = "html" })
    ui.button(text="Go web server", @click { generateTarget = "gohtml" })
    ui.button(text="Go desktop / TUI", @click { generateTarget = "go" })
    ui.button(text="Kotlin (Android)", @click { generateTarget = "kotlin" })
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=generateTarget, value="html") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate hello.sngl --platform html -o ./site")
        }
        markup.paragraph {
            markup.text(value="Emits an ")
            markup.monospace {
                markup.text(value="index.html")
            }
            markup.text(value=" per window with its script inline. Host it on any static server.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=generateTarget, value="gohtml") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate hello.sngl -o ./ui")
        }
        markup.paragraph {
            markup.text(value="Emits a Go package ")
            markup.monospace {
                markup.text(value="ui")
            }
            markup.text(value=" whose ")
            markup.monospace {
                markup.text(value="Handler()")
            }
            markup.text(value=" returns an ")
            markup.monospace {
                markup.text(value="http.Handler")
            }
            markup.text(value=" serving one route per page. Event handlers that call into Go run on the server; the rest stay in the browser.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=generateTarget, value="go") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate hello.sngl -o ./ui")
        }
        markup.paragraph {
            markup.text(value="Emits a Go package ")
            markup.monospace {
                markup.text(value="ui")
            }
            markup.text(value=" with a ")
            markup.monospace {
                markup.text(value="Model")
            }
            markup.text(value=" and a ")
            markup.monospace {
                markup.text(value="New()")
            }
            markup.text(value=" constructor, for a program that writes its window in a ")
            markup.monospace {
                markup.text(value="go.library")
            }
            markup.text(value=" (see below). The same works with ")
            markup.monospace {
                markup.text(value="fyne.app")
            }
            markup.text(value=" or ")
            markup.monospace {
                markup.text(value="gtk4.app")
            }
            markup.text(value=". A ")
            markup.monospace {
                markup.text(value="go.main")
            }
            markup.text(value=" is a runnable package main instead; build it from a Go module, after ")
            markup.monospace {
                markup.text(value="go mod init")
            }
            markup.text(value=" and ")
            markup.monospace {
                markup.text(value="go mod tidy")
            }
            markup.text(value=". The package is the one the library's ")
            markup.monospace {
                markup.text(value="package")
            }
            markup.text(value=" names.")
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=generateTarget, value="kotlin") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate hello.sngl --platform android --opt main=false --opt package=com.example.app -o ./app/src/main/java/com/example/app")
        }
        markup.paragraph {
            markup.text(value="Emits Kotlin source with a ")
            markup.monospace {
                markup.text(value="MainScreen")
            }
            markup.text(value=" composable you can call from any Compose ")
            markup.monospace {
                markup.text(value="setContent")
            }
            markup.text(value=" block. ")
            markup.monospace {
                markup.text(value="--opt package")
            }
            markup.text(value=" sets the Kotlin package; make it match the directory you generate into.")
        }
    }
}
```

## Write the roots yourself

`ui.app` is built for whichever platform `--platform` names. A program that
wants more than one window, an option of one platform, or a platform's other
language says what it builds instead: each root of the file is an *artifact*,
holding the *host* that runs in it, holding the windows.

```sngl
import "sngl:language/go"
import "sngl:platform/bubbletea"
import "sngl:platform/fyne"
import "sngl:platform/html"
import "sngl:ui"

component Hello ui.surface {
    ui.window(title="Hello") {
        ui.text(value="Hello, World!")
    }
}

html.site #web {
    Hello
}

go.main #tui {
    bubbletea.program {
        Hello
    }
}

go.main #desktop(name="hello") {
    fyne.app {
        Hello
    }
}
```

Each root becomes one build, named by its `#id`. `html.site` is a static page,
artifact and host in one; a `go.main` is a Go program. Same source, three
outputs.

`sngl generate` writes every build into the current directory, or into `-o`.
The two Go builds here would both write `model.go` there, so `sngl generate`
refuses to and asks for one root at a time, each in a directory of its own:
`sngl generate --target tui -o tui` builds only that root. `sngl run` runs the
builds one after another in the order written, each starting when the one
before exits; a served page never exits, and Ctrl-C stops `sngl run`
altogether, so pass `--target` to run just one.

`sngl build`, `sngl run` and `sngl test` build for debugging unless told
otherwise: a C program compiles at `-O0`. `--release` changes the default of
each option a target gives a release default to, C's `optimize` becoming
`o2`, and an option the program or `--opt` sets keeps its value either way:
`sngl build --release --opt optimize=size` builds for size.

## Build a todo app

Now the full thing: a list of todos with an input field, an add button, and a
checkbox per item. Save it as `todo.sngl`; every line is part of the running
app, and the paragraphs after it explain the pieces.

```sngl
import "sngl:ui"

struct Todo {
    text string = ""
    done bool = false
}

ui.app(title="Todos") {
    var (
        newTodo = ""
        todos list[Todo] = []
    )
    func status() => "Todo List ({todos.length} items)"

    ui.vbox(style={gap=12px, padding=16px}) {
        ui.text(value=status, style={fontWeight=bold, fontSize=24px})
        ui.hbox(style={gap=8px, alignItems=center}) {
            ui.input(:value=newTodo, placeholder="Buy eggs", style={flex=1})
            ui.button(text="Add", @click {
                todos.push(Todo{text=newTodo})
                newTodo = ""
            })
        }
        ui.vbox(style={gap=4px}) {
            for var &item = todos {
                ui.checkbox(:checked=item.done, label=item.text)
            } else {
                ui.text(value="Nothing to do.", style={color=#888888})
            }
        }
    }
}
```

`struct Todo` is the data shape. `var todos list[Todo] = []` starts empty and
is what the UI iterates. `func status()` is derived — the count updates
whenever `todos` changes. The state is scoped to the window's body; nothing
outside it can touch it.

`@click` is an event handler running a statement block; `todos.push(...)`
mutates the list, which updates what is rendered. `for var &item` binds each
element by reference, so the checkbox's `:checked` binding writes straight back
into the list. The loop's `else` renders when the list is empty.

## Persist state with a Go import

The todo list lives in memory. To save it across runs, import a Go package:
its exported functions become SNGL functions with the same signature, and its
exported types become SNGL types.

A `go:` import resolves through the Go module in the current directory, so
make the directory holding `todo.sngl` a module and put the package in it:

```
go.mod           module myapp
store/store.go
todo.sngl
```

```go
package store

import (
	"encoding/json"
	"os"
)

type Todo struct {
	Text string
	Done bool
}

const file = "todos.json"

func Load() []Todo {
	var todos []Todo
	if b, err := os.ReadFile(file); err == nil {
		json.Unmarshal(b, &todos)
	}
	return todos
}

func Save(todos []Todo) {
	if b, err := json.Marshal(todos); err == nil {
		os.WriteFile(file, b, 0o644)
	}
}
```

The list now holds the Go package's `Todo` rather than one declared in SNGL,
since that is the type `Load` returns and `Save` takes. Its fields keep their Go
names with the first letter lowercased: `Text` is `text`.

<!-- SNGL-nocheck -->

```sngl
import "go:myapp/store"
import "sngl:ui"

ui.app(title="Todos") {
    var newTodo = ""
    var todos list[store.Todo] = store.Load()

    effect(on=todos, @update(t) {
        store.Save(t)
    })

    ui.vbox(style={gap=12px, padding=16px}) {
        ui.hbox(style={gap=8px, alignItems=center}) {
            ui.input(:value=newTodo, placeholder="Buy eggs", style={flex=1})
            ui.button(text="Add", @click {
                todos.push(store.Todo{text=newTodo})
                newTodo = ""
            })
        }
        for var &item = todos {
            ui.checkbox(:checked=item.done, label=item.text)
        }
    }
}
```

An `effect` keyed on `todos` reports every write to it: `@update` runs after
the handler that wrote it -- the push, a checkbox toggling an item, a
replacement -- and is handed the list as it now is. So `store.Load` and
`store.Save` are ordinary calls at the two ends of its life. A `go:` import
compiles for a Go target and for android, which binds the package with
gomobile (it needs the Android NDK; gomobile is your module's `tool`, the
version your `go.mod` requires, the one on your `PATH`, or else fetched) and passes
its values across as JSON: strings, numbers, bools, and lists and structs of
them. On html, or to keep a value without a `go:` import, use `sngl:store/settings`,
which keeps it from one run to the next on every target (`localStorage` on
html): `settings.kept(name="language", default="English", :value=language)`
loads into, and saves from, a `var language option[string] = null`.

## Embed generated code in a host app

A `go.library` is Go a program of your own links: the package it names, with
no `main`, so the generated code drops into a program you already have. These
use the in-memory `todo.sngl` from [Build a todo app](#build-a-todo-app), with
its window written in a library for each host in place of `ui.app`:

```
component Todos ui.surface {
    ui.window(title="Todos") {
        …
    }
}

go.library #web(package="ui") {
    html.server {
        Todos
    }
}

go.library #desktop(package="ui") {
    fyne.app {
        Todos
    }
}
```

Android has no library root yet, so `--opt main=false` asks for the Kotlin
alone. Pick a host:

```sngl mode=island
import "sngl:ui"

ui.hbox(style={gap=8px}) {
    ui.button(text="Go web server", @click { embedTarget = "html" })
    ui.button(text="Fyne", @click { embedTarget = "fyne" })
    ui.button(text="Android", @click { embedTarget = "kotlin" })
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=embedTarget, value="html") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate todo.sngl --target web -o ./ui")
        }
        markup.paragraph {
            markup.text(value="Your program is a Go module; the import path below assumes ")
            markup.monospace {
                markup.text(value="go mod init example.com/myapp")
            }
            markup.text(value=". Mount the handler in your own server, then run ")
            markup.monospace {
                markup.text(value="go mod tidy")
            }
            markup.text(value=" and ")
            markup.monospace {
                markup.text(value="go build")
            }
            markup.text(value=":")
        }
        markup.codeBlock {
            markup.text(value=`package main

import (
	"net/http"

	"example.com/myapp/ui"
)

func main() {
	http.Handle("/", ui.Handler())
	http.ListenAndServe(":8080", nil)
}`)
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=embedTarget, value="fyne") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate todo.sngl --target desktop -o ./ui")
        }
        markup.paragraph {
            markup.text(value="Your program is a Go module; the import path below assumes ")
            markup.monospace {
                markup.text(value="go mod init example.com/myapp")
            }
            markup.text(value=". Put the generated UI in a window of your own Fyne app, then run ")
            markup.monospace {
                markup.text(value="go mod tidy")
            }
            markup.text(value=", which adds Fyne and the SNGL runtime package the generated code imports, and ")
            markup.monospace {
                markup.text(value="go build")
            }
            markup.text(value=":")
        }
        markup.codeBlock {
            markup.text(value=`package main

import (
	"fyne.io/fyne/v2/app"

	"example.com/myapp/ui"
)

func main() {
	a := app.New()
	w := a.NewWindow("Todos")
	w.SetContent(ui.New().BuildUI())
	w.ShowAndRun()
}`)
        }
    }
}
```

```sngl mode=island
import "sngl:ui/markup"

whenSelected(selected=embedTarget, value="kotlin") {
    component content {
        markup.codeBlock {
            markup.text(value="sngl generate todo.sngl --platform android --opt main=false --opt package=com.example.app -o ./app/src/main/java/com/example/app")
        }
        markup.paragraph {
            markup.text(value="Then call the generated ")
            markup.monospace {
                markup.text(value="MainScreen")
            }
            markup.text(value=" composable from your Activity. The generated code uses Jetpack Compose with Material 3 and ")
            markup.monospace {
                markup.text(value="androidx.activity:activity-compose")
            }
            markup.text(value=", so the app module needs those dependencies and the Compose compiler plugin:")
        }
        markup.codeBlock {
            markup.text(value=`package com.example.app

import android.os.Bundle
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContent { MainScreen() }
    }
}`)
        }
        markup.paragraph {
            markup.text(value="These are the versions the generator itself builds with; Material 3 must be 1.3 or later, for ")
            markup.monospace {
                markup.text(value="PullToRefreshBox")
            }
            markup.text(value=". In the app module's ")
            markup.monospace {
                markup.text(value="build.gradle.kts")
            }
            markup.text(value=":")
        }
        markup.codeBlock {
            markup.text(value=`plugins {
    id("com.android.application") version "8.7.3"
    id("org.jetbrains.kotlin.android") version "2.1.0"
    id("org.jetbrains.kotlin.plugin.compose") version "2.1.0"
}

android {
    buildFeatures {
        compose = true
    }
}

dependencies {
    implementation(platform("androidx.compose:compose-bom:2025.03.00")) // Material 3 1.3.1
    implementation("androidx.compose.ui:ui")
    implementation("androidx.compose.material3:material3")
    implementation("androidx.activity:activity-compose:1.9.3")
}`)
        }
        markup.paragraph {
            markup.text(value="A program that imports ")
            markup.monospace {
                markup.text(value="sngl:ui/nav")
            }
            markup.text(value=" also needs ")
            markup.monospace {
                markup.text(value="androidx.navigation:navigation-compose:2.8.9")
            }
            markup.text(value=", and kotlinx-serialization-json 1.7.3 with the serialization plugin. To skip all of this, add ")
            markup.monospace {
                markup.text(value="--opt main=true")
            }
            markup.text(value=" and generate into an empty directory instead: it writes a whole Gradle project -- the settings and build scripts, a ")
            markup.monospace {
                markup.text(value="gradlew")
            }
            markup.text(value=" that downloads Gradle, the manifest, a ")
            markup.monospace {
                markup.text(value="MainActivity")
            }
            markup.text(value=" and a theme -- to open in Android Studio or build with ")
            markup.monospace {
                markup.text(value="./gradlew assembleDebug")
            }
            markup.text(value=", which needs a JDK.")
        }
    }
}
```

## Where next

That's a complete app touching every part of the language. To test it, move
the window's state into a component, since a component is what a test
instantiates: [Testing](/reference/effective-sngl.html#testing) shows how, and
`sngl test` runs the tests. Take the
interactive [Tour](/tutorial.html) for a guided walkthrough of more features,
read [Effective SNGL](/reference/effective-sngl.html) for the idioms, or jump to
the [Reference](/reference/index.html) for the full library, the language
specification, and the platform/language matrix.
