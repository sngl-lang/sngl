package golang

// PackageName is the Go package a target's files declare. A program -- an
// executable build (`sngl run`, `sngl build`), or one written with its entry
// -- is package main whatever it was named, since Go links func main()
// nowhere else. A library (`go.library`) is the package it names.
func PackageName(name string, main, executable bool) string {
	switch {
	case executable, main:
		return "main"
	case name != "":
		return name
	}
	return "ui"
}
