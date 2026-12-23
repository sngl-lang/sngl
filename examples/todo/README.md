# SNGL Todo Example

A todo app with JSON persistence, written in SNGL and compiled to
Go/Bubbletea. `todo.sngl` is the UI; `main.go` wraps the generated model in a
Go program that loads the list from `~/.sngl-todo.json` and saves it on exit.

## Run

```
go run ./examples/todo/
```

## Regenerate the model

`ui/model.go` is generated from `todo.sngl` and checked in:

```
go generate ./examples/todo/
```

## SNGL check (validates the source)

```
sngl check examples/todo/todo.sngl
```

`todo.sngl` writes its window in a `go.library`: Go another program links,
which is the package it names and has no `main()` of its own. `main.go` is the
program, and starts it. `#[go.export("Todos")]` on the list is what
gives it `Todos()` and `SetTodos()` to load and save with.
