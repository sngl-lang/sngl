// Package gostore is a Go package for golden fixtures to import with `go:`:
// android's bridge to it is the thing under test
// (testdata/android_go_import_bridge.txtar), and a golden resolves a `go:`
// import against this module.
package gostore

import "errors"

// Todo carries a json tag the bridge must not rely on.
type Todo struct {
	Text  string `json:"t"`
	Done  bool
	Tags  []string
	Owner User
}

// User is a struct held in another, whose Kotlin default is its own
// constructor.
type User struct {
	Name string
}

// Load returns no todos, or fails on a negative limit.
func Load(limit int32) ([]Todo, error) {
	if limit < 0 {
		return nil, errors.New("negative limit")
	}
	return nil, nil
}

// Save keeps nothing.
func Save(todos []Todo) {}

// Greet repeats nothing; its signature is the point.
func Greet(name string, times int) string { return name }

// Me answers a struct, whose Kotlin fallback is its constructor, not null.
func Me() User { return User{Name: "me"} }
