package build_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	_ "duckfam.us/sngl/codegen/lang"
	_ "duckfam.us/sngl/codegen/platform"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

// The file TestAllocBudget holds each compile to, and writes when asked.
const allocBudgetFile = "testdata/alloc_budget.txt"

// A compile may allocate this much over its recorded ceiling before the test
// fails, and must not fall this far under it without the ceiling following.
// The first absorbs what is not the compiler's doing: a Go release moving a
// map's layout, a library package gaining a declaration. The second keeps a
// saving: a ceiling left a third above what a build needs lets that third
// come back unseen.
const (
	allocBudgetOver  = 0.05
	allocBudgetUnder = 0.15
)

// allocBudgetPrograms is what is compiled: each directory of
// testdata/budget, for each target named. `hello` is what every build pays
// whatever it compiles -- the library its target reaches, copied, folded and
// lowered -- which is most of a test suite's cost, since most of what a suite
// builds is that small. `todo` adds a program's own: state, a loop with an
// else, a component with an event, a derived function, a folded const call.
var allocBudgetPrograms = []struct {
	dir       string
	platforms []string
}{
	{"hello", []string{"html", "android", "gtk4"}},
	{"todo", []string{"html", "android", "gtk4"}},
}

type allocCost struct{ bytes, allocs uint64 }

// TestAllocBudget fails when compiling a fixed program for a fixed target
// allocates more than was recorded for it. See design/performance.md, "The
// allocation budget".
//
// What it counts is the whole compile of a warm process -- parse, check and
// Emit, the library already loaded and every table already made -- in bytes
// and in allocations, read off the runtime's own counters, which no
// collection moves. It is the least of several runs, since what else the
// process does only ever adds.
func TestAllocBudget(t *testing.T) {
	if allocBudgetSanitized {
		t.Skip("the ceilings are of an uninstrumented build: under -race, -asan or -msan a compile allocates more, and by an amount that is the sanitizer's")
	}
	if strconv.IntSize != 64 {
		t.Skip("the ceilings are of a 64-bit build, where a pointer and an int are eight bytes")
	}
	record := os.Getenv("SNGL_ALLOC_BUDGET") == "record"
	ceilings, err := readAllocBudget()
	if err != nil && !record {
		t.Fatal(err)
	}
	was := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(was)

	var out bytes.Buffer
	out.WriteString("# What a warm compile of testdata/budget/<program> for <platform> allocates:\n")
	out.WriteString("# the ceilings TestAllocBudget holds it to (design/performance.md).\n")
	out.WriteString("# Rewritten by: SNGL_ALLOC_BUDGET=record go test ./internal/build -run TestAllocBudget\n")
	out.WriteString("#\n# program platform bytes allocations\n")
	measured := map[string]bool{}
	for _, p := range allocBudgetPrograms {
		for _, plat := range p.platforms {
			name := p.dir + "/" + plat
			measured[name] = true
			got, err := measureCompile(os.DirFS("testdata/budget/"+p.dir), plat)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			fmt.Fprintf(&out, "%s %s %d %d\n", p.dir, plat, got.bytes, got.allocs)
			if record {
				t.Logf("%s: %d bytes, %d allocations", name, got.bytes, got.allocs)
				continue
			}
			want, ok := ceilings[name]
			if !ok {
				t.Errorf("%s: no ceiling in %s; record one:\n\tSNGL_ALLOC_BUDGET=record go test ./internal/build -run TestAllocBudget", name, allocBudgetFile)
				continue
			}
			checkAllocBudget(t, name, "bytes", got.bytes, want.bytes)
			checkAllocBudget(t, name, "allocations", got.allocs, want.allocs)
		}
	}
	if record {
		// Not over a program that did not compile: the file would lose its
		// row, and the next run would ask for one to be recorded.
		if t.Failed() {
			t.Fatalf("%s is left as it was: record again once every program compiles", allocBudgetFile)
		}
		if err := os.WriteFile(allocBudgetFile, out.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	for _, name := range slices.Sorted(maps.Keys(ceilings)) {
		if !measured[name] {
			t.Errorf("%s holds a ceiling for %s, which allocBudgetPrograms does not compile: record again, or name the program", allocBudgetFile, name)
		}
	}
}

func checkAllocBudget(t *testing.T, name, what string, got, ceiling uint64) {
	t.Helper()
	if ceiling == 0 {
		t.Errorf("%s: the ceiling for %s is 0, which holds nothing; record one:\n\tSNGL_ALLOC_BUDGET=record go test ./internal/build -run TestAllocBudget", name, what)
		return
	}
	change := (float64(got) - float64(ceiling)) / float64(ceiling) * 100
	prog, plat, _ := strings.Cut(name, "/")
	switch {
	case float64(got) > float64(ceiling)*(1+allocBudgetOver):
		t.Errorf(`compiling testdata/budget/%s for %s allocates %d %s, %.0f%% over its ceiling of %d (more than %.0f%% over fails).

Every build pays this, and a test suite makes thousands of them. To see where it went:

	go test ./internal/build -run TestAllocBudget -memprofile mem.prof -memprofilerate 4096
	go tool pprof -sample_index=alloc_space -top -cum build.test mem.prof    # or alloc_objects

and compare with the same on the commit before (SNGL_MEMPROFILE=mem.prof does the same for one
`+"`sngl generate --platform=%s`"+` of the program). If the build has to cost this now, raise the
ceiling on purpose, and say why in the commit:

	SNGL_ALLOC_BUDGET=record go test ./internal/build -run TestAllocBudget`,
			prog, plat, got, what, change, ceiling, allocBudgetOver*100, plat)
	case float64(got) < float64(ceiling)*(1-allocBudgetUnder):
		t.Errorf(`compiling testdata/budget/%s for %s allocates %d %s, %.0f%% under its ceiling of %d.

A saving is kept by lowering the ceiling to it, or what was saved can come back unseen. If
nothing in the compiler changed, a Go release may have: either way, record it again:

	SNGL_ALLOC_BUDGET=record go test ./internal/build -run TestAllocBudget`,
			prog, plat, got, what, -change, ceiling)
	}
}

// measureCompile is the least a compile of fsys for plat allocated over a few
// runs, after one that is not counted: the first compile for a target loads
// its library and makes the tables every later one reads.
func measureCompile(fsys fs.FS, plat string) (allocCost, error) {
	lang, plat, err := build.ResolveLangPlat("", plat)
	if err != nil {
		return allocCost{}, err
	}
	compile := func() error {
		doc, err := build.ParsePackageFS(fsys)
		if err != nil {
			return err
		}
		pkg, err := build.Check(doc, build.CheckConfig{
			Dir: ".", FS: fsys, Resolver: build.NewFSResolver(fsys), IsMain: true,
			Targets: []ir.StaticTarget{{Platform: plat, Language: lang}},
		})
		if err != nil {
			return err
		}
		_, err = build.Emit(pkg, build.Options{Name: "app.sngl", Dir: ".", OutDir: ".", ProjectFS: fsys, Lang: lang, Platform: plat, Main: true})
		return err
	}
	if err := compile(); err != nil {
		return allocCost{}, err
	}
	// One thread, as testing.AllocsPerRun measures: nothing else of the
	// process allocates beside the compile while it is counted.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	var least allocCost
	for i := range 5 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		if err := compile(); err != nil {
			return allocCost{}, err
		}
		runtime.ReadMemStats(&after)
		got := allocCost{after.TotalAlloc - before.TotalAlloc, after.Mallocs - before.Mallocs}
		if i == 0 || got.bytes < least.bytes {
			least.bytes = got.bytes
		}
		if i == 0 || got.allocs < least.allocs {
			least.allocs = got.allocs
		}
	}
	return least, nil
}

func readAllocBudget() (map[string]allocCost, error) {
	data, err := os.ReadFile(allocBudgetFile)
	if err != nil {
		return nil, err
	}
	out := map[string]allocCost{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var prog, plat string
		var c allocCost
		if _, err := fmt.Sscan(line, &prog, &plat, &c.bytes, &c.allocs); err != nil {
			return nil, fmt.Errorf("%s: %q: %w", allocBudgetFile, line, err)
		}
		out[prog+"/"+plat] = c
	}
	return out, nil
}
