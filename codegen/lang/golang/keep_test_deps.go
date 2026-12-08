//go:build keep_test_deps

// This file is never built. Its purpose is to keep `go mod tidy` from removing
// go-keyring, which sngl:store/secret emits calls to directly (referenced only
// as a string literal in golang.go) but which a compiled program needs.
package golang

import (
	_ "github.com/zalando/go-keyring"
)
