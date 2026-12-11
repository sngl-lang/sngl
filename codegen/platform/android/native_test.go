package android

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/ir"
)

// tarGz is a gzipped tar of files, each with its mode.
func tarGz(t *testing.T, files map[string]int64, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, name := range names {
		body := "contents of " + name
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: files[name], Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(body))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func serve(t *testing.T, body []byte) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(body) }))
	t.Cleanup(srv.Close)
	return srv.URL + "/kotlinc-2.1.0-linux-amd64.tar.gz"
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// TestFetchArchiveUnpacksExecutable keeps a binary's execute bit, which is
// what lets the build run it.
func TestFetchArchiveUnpacksExecutable(t *testing.T) {
	archive := tarGz(t, map[string]int64{"./bin/kotlinc": 0o755, "./lib/kotlin-stdlib.jar": 0o644}, "./bin/kotlinc", "./lib/kotlin-stdlib.jar")
	dest := filepath.Join(t.TempDir(), "kotlinc-2.1.0")
	if err := fetchArchive(serve(t, archive), sum(archive), dest); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dest, "bin", "kotlinc"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o100 == 0 {
		t.Errorf("bin/kotlinc lost its execute bit: %v", info.Mode())
	}
	if !fileExists(filepath.Join(dest, "lib", "kotlin-stdlib.jar")) {
		t.Error("lib/kotlin-stdlib.jar was not unpacked")
	}
	if left, _ := os.ReadDir(filepath.Dir(dest)); len(left) != 1 {
		t.Errorf("staging files were left behind: %d entries beside the tool", len(left))
	}
}

// TestFetchArchiveRefusesWrongSum leaves nothing a later build would read as
// a complete download.
func TestFetchArchiveRefusesWrongSum(t *testing.T) {
	archive := tarGz(t, map[string]int64{"bin/d8": 0o755}, "bin/d8")
	dest := filepath.Join(t.TempDir(), "d8")
	err := fetchArchive(serve(t, archive), sum([]byte("something else")), dest)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("err = %v, want a checksum mismatch", err)
	}
	if left, _ := os.ReadDir(filepath.Dir(dest)); len(left) != 0 {
		t.Error("a download that failed its checksum left files behind")
	}
}

// TestExtractTarGzStaysInside refuses an entry naming a path outside the
// directory it unpacks into.
func TestExtractTarGzStaysInside(t *testing.T) {
	archive := tarGz(t, map[string]int64{"../escaped": 0o644}, "../escaped")
	path := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(path, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "out")
	if err := extractTarGz(path, dest); err == nil {
		t.Fatal("extractTarGz accepted ../escaped")
	}
	if fileExists(filepath.Join(filepath.Dir(dest), "escaped")) {
		t.Error("../escaped was written")
	}
}

// TestAPKDigestFollowsTheProgram reuses an APK only for the same program:
// a changed source moves the digest, and what the build itself writes into
// the directory (out/, _rkt/) does not.
func TestAPKDigestFollowsTheProgram(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(t.TempDir(), "key.pem")
	os.WriteFile(key, []byte("key"), 0o644)
	os.WriteFile(filepath.Join(dir, "MainScreen.kt"), []byte("fun a() {}"), 0o644)
	tc := &toolchain{Kotlinc: "kotlinc", D8: "d8"}
	digest := func() string {
		t.Helper()
		d, err := apkDigest(dir, tc, 26, key)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	first := digest()
	os.MkdirAll(filepath.Join(dir, "out"), 0o755)
	os.WriteFile(filepath.Join(dir, "out", "app.apk"), []byte("built"), 0o644)
	os.MkdirAll(filepath.Join(dir, "_rkt"), 0o755)
	os.WriteFile(filepath.Join(dir, "_rkt", "R.kt"), []byte("object R"), 0o644)
	if digest() != first {
		t.Error("the build's own output moved the digest")
	}
	os.WriteFile(filepath.Join(dir, "MainScreen.kt"), []byte("fun b() {}"), 0o644)
	if digest() == first {
		t.Error("a changed source kept the digest")
	}
	changed := digest()
	if d, _ := apkDigest(dir, tc, 21, key); d == changed {
		t.Error("another minSdk kept the digest")
	}
	// The native tools and the JVM ones are different compilers at different
	// paths, the native kotlinc with flags of its own: an APK one pair built
	// is not the other's.
	native := &toolchain{Kotlinc: "native/bin/kotlinc", D8: "native/bin/d8", kotlincFlags: nativeKotlincFlags("native"), nativeD8: true}
	if d, _ := apkDigest(dir, native, 26, key); d == changed {
		t.Error("the native tools kept the JVM tools' digest")
	}
}

// TestLibraryForcesJVMTools builds with the JVM tools where a library the
// program reaches says the native kotlinc cannot build against it
// (android.library's jvm), for that build alone: the environment is not
// written, so the next target the process builds chooses for itself.
func TestLibraryForcesJVMTools(t *testing.T) {
	t.Setenv("SNGL_ANDROID_TOOLS", "")
	kotlin := Config{}.withDefaults().combo().Kotlin
	arch := nativeArch()
	if _, _, ok := androidtc.NativeAsset("kotlinc", kotlin, runtime.GOOS, arch); !ok {
		t.Skip("no native kotlinc is published for this host")
	}
	// A native kotlinc already unpacked, so nothing is fetched.
	cache := t.TempDir()
	unpacked := filepath.Join(cache, "native", androidtc.NativeRelease, "kotlinc-"+kotlin+strings.TrimPrefix(arch, runtime.GOARCH))
	if err := os.MkdirAll(unpacked, 0o755); err != nil {
		t.Fatal(err)
	}
	native := func(libs ...ir.AndroidLibrary) bool {
		t.Helper()
		tc := &toolchain{CacheDir: cache, cKotlin: kotlin, jvmTools: len(jvmLibraries(libs)) > 0}
		ok, err := tc.findNativeKotlinc()
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	plain := ir.AndroidLibrary{Coord: "g:plain:1.0", SHA256: sumA}
	if !native(plain) {
		t.Fatal("a build whose libraries ask nothing left the native kotlinc")
	}
	// Any instance reached asks for the build, whichever version is built with.
	if native(plain, ir.AndroidLibrary{Coord: "g:x:1.0", JVM: true}, ir.AndroidLibrary{Coord: "g:x:1.1", SHA256: sumA}) {
		t.Error("a library that needs the JVM tools was built with the native kotlinc")
	}
	if os.Getenv("SNGL_ANDROID_TOOLS") != "" {
		t.Error("the choice was written into the environment, where the next build reads it")
	}
	if !native(plain) {
		t.Error("the build after one forced to the JVM tools did not get the native kotlinc back")
	}
}

// TestProjectToolsRoundTrip carries which libraries asked for the JVM tools
// from generate to build in the output, each once and sorted, and holds what
// it reads back to what a generate writes.
func TestProjectToolsRoundTrip(t *testing.T) {
	got := jvmLibraries([]ir.AndroidLibrary{
		{Coord: "g:b:1.0", JVM: true},
		{Coord: "g:plain:1.0"},
		{Coord: "g:a:1.0", JVM: true},
		{Coord: "g:b:1.0", SHA256: sumA, JVM: true},
	})
	if want := "g:a:1.0 g:b:1.0"; strings.Join(got, " ") != want {
		t.Fatalf("jvmLibraries = %q, want %q", got, want)
	}
	dir := t.TempDir()
	if jvm, err := readProjectTools(dir); err != nil || jvm != nil {
		t.Fatalf("an output with no %s: %v, %v", projectToolsFile, jvm, err)
	}
	os.WriteFile(filepath.Join(dir, projectToolsFile), projectToolsJSON(got), 0o644)
	jvm, err := readProjectTools(dir)
	if err != nil || strings.Join(jvm, " ") != "g:a:1.0 g:b:1.0" {
		t.Fatalf("read back %q, %v", jvm, err)
	}
	os.WriteFile(filepath.Join(dir, projectToolsFile), []byte(`{"jvm": ["not a coordinate"]}`), 0o644)
	if _, err := readProjectTools(dir); err == nil || !strings.Contains(err.Error(), "is not a library as a build writes one") {
		t.Fatalf("a coordinate no generate writes: %v", err)
	}
}

// TestTargetChoosesTheTools has the target's jvm option decide which tools a
// build runs where it is set, as gradle decides whether Gradle runs: true is
// the JVM tools whatever the libraries say, false the native ones though a
// library or the environment asks for the JVM, and unset leaves it to them.
// What is said of the choice names who made it, and nothing is said where
// the environment already had.
func TestTargetChoosesTheTools(t *testing.T) {
	kotlin := Config{}.withDefaults().combo().Kotlin
	arch := nativeArch()
	if _, _, ok := androidtc.NativeAsset("kotlinc", kotlin, runtime.GOOS, arch); !ok {
		t.Skip("no native kotlinc is published for this host")
	}
	cache := t.TempDir()
	unpacked := filepath.Join(cache, "native", androidtc.NativeRelease, "kotlinc-"+kotlin+strings.TrimPrefix(arch, runtime.GOARCH))
	if err := os.MkdirAll(unpacked, 0o755); err != nil {
		t.Fatal(err)
	}
	yes, no := true, false
	asks := jvmLibraries([]ir.AndroidLibrary{{Coord: "g:x:1.0", JVM: true}, {Coord: "g:y:1.0", JVM: true}})
	plain := jvmLibraries([]ir.AndroidLibrary{{Coord: "g:plain:1.0", SHA256: sumA}})
	const byTarget = "the target's jvm option"
	for _, c := range []struct {
		name   string
		env    string
		opt    *bool
		libs   []string
		native bool
		asked  string
	}{
		{"unset, no library asks", "", nil, plain, true, ""},
		{"unset, a library asks", "", nil, asks, false, "g:x:1.0 and 1 more"},
		{"unset, the environment asks", "jvm", nil, plain, false, ""},
		{"true, no library asks", "", &yes, plain, false, byTarget},
		{"true, a library asks", "", &yes, asks, false, byTarget},
		{"true, the environment asks", "jvm", &yes, plain, false, ""},
		{"false, no library asks", "", &no, plain, true, ""},
		{"false, a library asks", "", &no, asks, true, ""},
		{"false, the environment asks", "jvm", &no, asks, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("SNGL_ANDROID_TOOLS", c.env)
			jvm, asked := Config{Jvm: c.opt}.jvmTools(c.libs)
			if asked != c.asked {
				t.Errorf("asked for by %q, want %q", asked, c.asked)
			}
			tc := &toolchain{CacheDir: cache, cKotlin: kotlin, jvmTools: jvm}
			native, err := tc.findNativeKotlinc()
			if err != nil {
				t.Fatal(err)
			}
			if native != c.native {
				t.Errorf("native kotlinc = %v, want %v", native, c.native)
			}
		})
	}

	// The option is read as gradle is: from the options a build is handed.
	var cfg Config
	if err := codegen.ApplyOptions(&cfg, codegen.OptionsFromMap(map[string]any{"jvm": false})); err != nil {
		t.Fatal(err)
	}
	if cfg.Jvm == nil || *cfg.Jvm {
		t.Fatalf("jvm=false read as %v", cfg.Jvm)
	}

	// An APK the native tools built is not the one the JVM tools would: the
	// same program over a library that asks, with the option false and unset.
	t.Setenv("SNGL_ANDROID_TOOLS", "")
	dir := t.TempDir()
	key := filepath.Join(t.TempDir(), "key.pem")
	os.WriteFile(key, []byte("key"), 0o644)
	os.WriteFile(filepath.Join(dir, "MainScreen.kt"), []byte("fun a() {}"), 0o644)
	digest := func(opt *bool) string {
		t.Helper()
		jvm, _ := Config{Jvm: opt}.jvmTools(asks)
		tc := &toolchain{CacheDir: cache, cKotlin: kotlin, cR8: "0", jvmTools: jvm}
		native, err := tc.findNativeKotlinc()
		if err != nil {
			t.Fatal(err)
		}
		if !native {
			// As findKotlinc and findD8 leave them.
			tc.Kotlinc, tc.D8 = "kotlinc", "d8.jar"
		}
		d, err := apkDigest(dir, tc, 26, key)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if digest(&no) == digest(nil) {
		t.Error("jvm=false kept the digest of the build the library sent to the JVM tools")
	}
	if digest(&yes) != digest(nil) {
		t.Error("jvm=true and a library that asks are one build, and their digests differ")
	}
}
