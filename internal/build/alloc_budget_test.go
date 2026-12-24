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
	"time"

	_ "duckfam.us/sngl/codegen/lang"
	_ "duckfam.us/sngl/codegen/platform"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

// The file TestAllocBudget holds each compile to, and writes when asked.
const allocBudgetFile = "testdata/alloc_budget.txt"

// A compile may cost this much over its recorded ceiling before the test
// fails, and must not fall this far under it without the ceiling following.
// Runs differ by a part in ten thousand, so neither is for noise. The first is
// for what is not worth a decision, a library package gaining a declaration;
// the second keeps a saving, which a ceiling left above it lets come back
// unseen.
//
// budgetCreep is how far a ceiling may be raised above the least ever
// recorded, however many raises it takes and however good each one's reason:
// what a build costs crept up by raises that were each a few percent and each
// explained.
const (
	budgetOver  = 0.01
	budgetUnder = 0.03
	budgetCreep = 0.05
)

const (
	recordCommand = "SNGL_ALLOC_BUDGET=record go test ./internal/build -run TestAllocBudget"
	raiseCommand  = "SNGL_ALLOC_BUDGET='raise: <why>' go test ./internal/build -run TestAllocBudget"
)

// allocBudgetPrograms is what is compiled: each directory of
// testdata/budget, for each target named. `hello` is what every build pays
// whatever it compiles -- the library its target reaches, copied, folded and
// lowered -- which is most of a test suite's cost, since most of what a suite
// builds is that small. `todo` adds a program's own: state, a loop with an
// else, a component with an event, a derived function, a folded const call.
// `tree` is a component calling itself twice, which the optimizer once wrote
// out to its depth limit, 255 copies, before leaving the call alone.
var allocBudgetPrograms = []struct {
	dir       string
	platforms []string
}{
	{"hello", []string{"html", "android", "gtk4"}},
	{"todo", []string{"html", "android", "gtk4"}},
	{"tree", []string{"android", "bubbletea"}},
}

// cost is what a compile is held to: the bytes and the allocations the
// runtime counted, and the IR nodes its walks visited (ir.NodeVisits), which
// is most of what a build's CPU goes on and, unlike CPU, is the same however
// loaded the machine.
type cost [3]uint64

var costNames = [3]string{"bytes", "allocations", "node visits"}

// budget is one program's row: what a compile is held to now, and the least
// it has been held to.
type budget struct{ ceiling, least cost }

// TestAllocBudget fails when compiling a fixed program for a fixed target
// costs more than was recorded for it. See design/performance.md, "The
// allocation budget".
//
// What it counts is the whole compile of a warm process -- parse, check and
// Emit, the library already loaded and every table already made. No
// collection moves any of the three. It is the least of several runs, since
// what else the process does only ever adds.
func TestAllocBudget(t *testing.T) {
	if allocBudgetSanitized {
		t.Skip("the ceilings are of an uninstrumented build: under -race, -asan or -msan a compile allocates more, and by an amount that is the sanitizer's")
	}
	if strconv.IntSize != 64 {
		t.Skip("the ceilings are of a 64-bit build, where a pointer and an int are eight bytes")
	}
	mode, why, _ := strings.Cut(os.Getenv("SNGL_ALLOC_BUDGET"), ":")
	why = strings.TrimSpace(why)
	switch {
	case mode != "" && mode != "record" && mode != "raise":
		t.Fatalf("SNGL_ALLOC_BUDGET=%s: want record, or raise with a reason", mode)
	case mode == "raise" && why == "":
		t.Fatalf("a raise says why:\n\t%s", raiseCommand)
	}
	rows, raises, err := readBudget()
	if err != nil && (mode != "record" || !os.IsNotExist(err)) {
		t.Fatal(err)
	}
	was := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(was)

	today := time.Now().UTC().Format(time.DateOnly)
	var names []string
	next := map[string]budget{}
	for _, p := range allocBudgetPrograms {
		for _, plat := range p.platforms {
			name := p.dir + " " + plat
			names = append(names, name)
			got, err := measureCompile(os.DirFS("testdata/budget/"+p.dir), plat)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			t.Logf("%s: %d", name, got)
			row, ok := rows[name]
			if !ok {
				if mode != "record" {
					t.Errorf("%s: no ceiling in %s; record one:\n\t%s", name, allocBudgetFile, recordCommand)
				}
				next[name] = budget{got, got}
				continue
			}
			if mode == "" {
				if msg := row.check(name, got); msg != "" {
					t.Error(msg)
				}
				continue
			}
			row, raised, err := row.moved(got, mode == "raise")
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			for _, r := range raised {
				raises = append(raises, fmt.Sprintf("raised %s %s %s: %s", today, name, r, why))
			}
			next[name] = row
		}
	}
	for _, name := range slices.Sorted(maps.Keys(rows)) {
		if mode == "" && !slices.Contains(names, name) {
			t.Errorf("%s holds a ceiling for %s, which allocBudgetPrograms does not compile: record again, or name the program", allocBudgetFile, name)
		}
	}
	if mode == "" {
		return
	}
	// Not over a program that did not compile, which would lose its row, nor
	// where one ceiling was refused.
	if t.Failed() {
		t.Fatalf("%s is left as it was", allocBudgetFile)
	}
	if err := os.WriteFile(allocBudgetFile, writeBudget(names, next, raises), 0o644); err != nil {
		t.Fatal(err)
	}
}

// check is what is wrong with a compile of name costing got, or "".
func (b budget) check(name string, got cost) string {
	var over, under []string
	for i, c := range b.ceiling {
		change := (float64(got[i])/float64(c) - 1) * 100
		switch {
		case c == 0 || float64(got[i]) > float64(c)*(1+budgetOver):
			over = append(over, fmt.Sprintf("%d %s, %+.1f%% on its ceiling of %d", got[i], costNames[i], change, c))
		case float64(got[i]) < float64(c)*(1-budgetUnder):
			under = append(under, fmt.Sprintf("%d %s, %+.1f%% on its ceiling of %d", got[i], costNames[i], change, c))
		}
	}
	prog, plat, _ := strings.Cut(name, " ")
	switch {
	case len(over) > 0:
		return fmt.Sprintf(`compiling testdata/budget/%s for %s costs
	%s
(more than %.0f%% over fails).

Every build pays this, and a test suite makes thousands of them. To see where it went, compare
this with the same on the commit before:

	go test ./internal/build -run TestAllocBudget -memprofile mem.prof -memprofilerate 4096
	go tool pprof -sample_index=alloc_space -top -cum build.test mem.prof    # or alloc_objects

More node visits is a new walk of the program, or one made once per something: ask for what it
needs in a walk already made, or keep the answer (design/performance.md).

Find the cost and take it out. If the build has to cost this, whether it should is for whoever
asked for the change: tell them what it costs and why, and with their agreement
	%s`,
			prog, plat, strings.Join(over, "\n\t"), budgetOver*100, raiseCommand)
	case len(under) > 0:
		return fmt.Sprintf(`compiling testdata/budget/%s for %s costs
	%s

A saving is kept by lowering the ceiling to it, or what was saved can come back unseen:

	%s`,
			prog, plat, strings.Join(under, "\n\t"), recordCommand)
	}
	return ""
}

// moved is the row once got is recorded, and each ceiling a raise raised. A
// ceiling is lowered to what was measured, and raised only where raise says
// so and never past budgetCreep over the least. One within budgetOver of the
// measure stays, so that recording twice does not ratchet it upward.
func (b budget) moved(got cost, raise bool) (budget, []string, error) {
	var raised []string
	for i, c := range b.ceiling {
		switch {
		case got[i] <= c:
			b.ceiling[i] = got[i]
		case float64(got[i]) <= float64(c)*(1+budgetOver):
		case !raise:
			return b, nil, fmt.Errorf("%d %s is over the ceiling of %d, which recording only lowers", got[i], costNames[i], c)
		case float64(got[i]) > float64(b.least[i])*(1+budgetCreep):
			return b, nil, fmt.Errorf("%d %s is %.1f%% over the least recorded, %d, and no raise goes past %.0f%%: take the cost out, or have a maintainer edit the least by hand",
				got[i], costNames[i], (float64(got[i])/float64(b.least[i])-1)*100, b.least[i], budgetCreep*100)
		default:
			raised = append(raised, fmt.Sprintf("%s %d to %d", costNames[i], c, got[i]))
			b.ceiling[i] = got[i]
		}
		b.least[i] = min(b.least[i], b.ceiling[i])
	}
	return b, raised, nil
}

// TestBudgetMoves holds the ceilings to moving one way: down when recorded,
// up only when raised, and not past the limit in however many steps.
func TestBudgetMoves(t *testing.T) {
	flat := func(n uint64) cost { return cost{n, n, n} }
	b := budget{flat(1000), flat(1000)}
	for _, step := range []struct {
		got     uint64
		raise   bool
		ceiling uint64
		least   uint64
		raised  int
		refused bool
	}{
		{got: 1009, ceiling: 1000, least: 1000},
		{got: 1030, ceiling: 1000, least: 1000, refused: true},
		{got: 1030, raise: true, ceiling: 1030, least: 1000, raised: 3},
		{got: 1060, raise: true, ceiling: 1030, least: 1000, refused: true},
		{got: 900, ceiling: 900, least: 900},
		{got: 1000, raise: true, ceiling: 900, least: 900, refused: true},
		{got: 940, raise: true, ceiling: 940, least: 900, raised: 3},
	} {
		next, raised, err := b.moved(flat(step.got), step.raise)
		if (err != nil) != step.refused || len(raised) != step.raised {
			t.Fatalf("%+v: raised %q, %v", step, raised, err)
		}
		if err == nil {
			b = next
		}
		if b.ceiling != flat(step.ceiling) || b.least != flat(step.least) {
			t.Fatalf("%+v: left %+v", step, b)
		}
	}
	b = budget{flat(1000), flat(1000)}
	for got, fails := range map[uint64]bool{1000: false, 1010: false, 1011: true, 970: false, 969: true} {
		if msg := b.check("hello html", flat(got)); (msg != "") != fails {
			t.Errorf("%d against 1000: %q", got, msg)
		}
	}
}

// measureCompile is the least a compile of fsys for plat allocated over a few
// runs, after one that is not counted: the first compile for a target loads
// its library and makes the tables every later one reads.
func measureCompile(fsys fs.FS, plat string) (cost, error) {
	lang, plat, err := build.ResolveLangPlat("", plat)
	if err != nil {
		return cost{}, err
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
		return cost{}, err
	}
	// One thread, as testing.AllocsPerRun measures: nothing else of the
	// process allocates beside the compile while it is counted.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	var least cost
	for i := range 5 {
		var before, after runtime.MemStats
		visits := ir.NodeVisits()
		runtime.ReadMemStats(&before)
		if err := compile(); err != nil {
			return cost{}, err
		}
		runtime.ReadMemStats(&after)
		got := cost{after.TotalAlloc - before.TotalAlloc, after.Mallocs - before.Mallocs, uint64(ir.NodeVisits() - visits)}
		for j := range got {
			if i == 0 || got[j] < least[j] {
				least[j] = got[j]
			}
		}
	}
	return least, nil
}

const budgetHeader = `# What a warm compile of testdata/budget/<program> for <platform> costs: the
# ceilings TestAllocBudget holds it to, and the least each has been, which no
# raise goes far above (design/performance.md). Written by the test, not by hand:
#	` + recordCommand + `
# lowers them, and
#	` + raiseCommand + `
# raises them and says so below, which is a decision for whoever asked for the change.
#
# program platform | bytes allocations visits | least bytes allocations visits
`

func writeBudget(names []string, rows map[string]budget, raises []string) []byte {
	var out bytes.Buffer
	out.WriteString(budgetHeader)
	for _, name := range names {
		b := rows[name]
		fmt.Fprintf(&out, "%s | %d %d %d | %d %d %d\n", name, b.ceiling[0], b.ceiling[1], b.ceiling[2], b.least[0], b.least[1], b.least[2])
	}
	for _, r := range raises {
		out.WriteString(r + "\n")
	}
	return out.Bytes()
}

// readBudget is the rows of the file by "program platform", and its record of
// raises.
func readBudget() (map[string]budget, []string, error) {
	data, err := os.ReadFile(allocBudgetFile)
	if err != nil {
		return nil, nil, err
	}
	rows := map[string]budget{}
	var raises []string
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "raised ") {
			raises = append(raises, line)
			continue
		}
		var prog, plat string
		var b budget
		if _, err := fmt.Sscanf(line, "%s %s | %d %d %d | %d %d %d", &prog, &plat,
			&b.ceiling[0], &b.ceiling[1], &b.ceiling[2], &b.least[0], &b.least[1], &b.least[2]); err != nil {
			return nil, nil, fmt.Errorf("%s: %q: %w", allocBudgetFile, line, err)
		}
		rows[prog+" "+plat] = b
	}
	return rows, raises, nil
}
