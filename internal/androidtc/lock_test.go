package androidtc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sampleLock() Lock {
	return Lock{Version: 1, Combos: map[string]LockedCombo{
		"stable": {
			Roots: []string{"g:a:1.0", "g:b:2.0"},
			Libs: []Lib{
				{Group: "g", Module: "a", Version: "1.0", File: "a-1.0.aar", URL: "https://example.test/a-1.0.aar", SHA256: "aa"},
				{Group: "g", Module: "b", Version: "2.0", File: "b-2.0.jar", URL: "https://example.test/b-2.0.jar", SHA256: "bb"},
			},
		},
	}}
}

// TestLockRoundTrip writes a lock the same way twice and reads back what it
// wrote: the file is committed, so a rewrite of an unchanged lock is no diff.
func TestLockRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if err := sampleLock().Write(dir); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(filepath.Join(dir, LockName))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.Write(dir); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(filepath.Join(dir, LockName))
	if string(first) != string(second) {
		t.Fatalf("rewritten lock differs:\n%s\n---\n%s", first, second)
	}
	if !strings.HasSuffix(string(first), "}\n") {
		t.Errorf("lock does not end in a newline: %q", first[len(first)-5:])
	}
}

// TestReadLockMissing reads no file as a lock pinning nothing.
func TestReadLockMissing(t *testing.T) {
	l, err := ReadLock(t.TempDir())
	if err != nil || len(l.Combos) != 0 {
		t.Fatalf("got %+v, %v", l, err)
	}
}

func TestLockLibs(t *testing.T) {
	const run = "run sngl tool android-libs"
	tests := []struct {
		name    string
		lock    Lock
		combo   string
		roots   []string
		want    int
		wantErr []string
	}{
		{name: "the roots it pins, in any order", lock: sampleLock(), combo: "stable", roots: []string{"g:b:2.0", "g:a:1.0"}, want: 2},
		{name: "no roots asks for nothing", lock: Lock{}, combo: "stable"},
		{name: "a root it does not pin", lock: sampleLock(), combo: "stable", roots: []string{"g:a:1.0", "g:b:2.0", "g:c:3.0"}, wantErr: []string{"g:c:3.0", "stable", run}},
		{name: "a root the program no longer reaches", lock: sampleLock(), combo: "stable", roots: []string{"g:a:1.0"}, wantErr: []string{"g:b:2.0", run}},
		{name: "another toolchain", lock: sampleLock(), combo: "next", roots: []string{"g:a:1.0", "g:b:2.0"}, wantErr: []string{"g:a:1.0", "next", run}},
		{name: "no lock at all", lock: Lock{}, combo: "stable", roots: []string{"g:a:1.0"}, wantErr: []string{"g:a:1.0", run}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			libs, err := tt.lock.Libs(tt.combo, tt.roots)
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("no error, got %d libraries", len(libs))
				}
				for _, w := range tt.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not say %q", err, w)
					}
				}
				return
			}
			if err != nil || len(libs) != tt.want {
				t.Fatalf("got %d libraries, %v; want %d", len(libs), err, tt.want)
			}
		})
	}
}
