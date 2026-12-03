package main

import (
	"os"
	"testing"
	"time"

	"duckfam.us/sngl/internal/testutil"
)

// TestMain re-execs the CLI tests inside a headless cage compositor so the
// gtk4 snapshot script test (which presents a real GtkWindow via
// `sngl test --platform=gtk4`) doesn't flash on the developer's desktop.
// No-op under `go tool verify` (already caged) or when cage is unavailable.
//
// Times print in UTC whatever the host's zone: a script compares a timestamp
// read back from a server as text, and `sngl` runs in this process too.
func TestMain(m *testing.M) {
	os.Setenv("TZ", "UTC")
	time.Local = time.UTC
	testutil.MaybeReexecUnderCage()
	os.Exit(m.Run())
}
