package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// Step 7 is `go tool deadcode -test`: a function no main and no test reaches
// fails the run. The tool sees only Go calling Go, built for this machine, so
// a package reached any other way is named in reachedElsewhere, and a single
// function in reachedFuncs.

const modulePath = "duckfam.us/sngl"

// reachedElsewhere is each package, by its path in the module, whose functions
// are called from outside what the tool can see, and how. A package under one
// of these is passed whole.
var reachedElsewhere = map[string]string{
	// A Go target's emitted program imports the runtimes, which is the only
	// code that calls most of what they export.
	"pkg/go": "the runtimes generated code imports",
	// The gtk4 wrappers (`sngl tool cgogen`) are one per GIR function, for
	// whichever a program's `gir:` import calls.
	"lib/platform/gtk4/cgo": "the cgo wrappers generated gtk4 code calls",
	// The website and the doc browser evaluate these through `go:` imports.
	"docs":        "called from SNGL through a go: import",
	"docs/lookup": "called from SNGL through a go: import",
	// An example's Go is there for its SNGL to import.
	"examples": "called from SNGL through a go: import",
	// Built for GOOS=js, which this run is not.
	"internal/playground": "built for GOOS=js",
	// An emitted program's run test hands it work through a `go.native`.
	"codegen/platform/bubbletea/internal/asynchook": "called by an emitted program's run test",
	// A producer a compile-time evaluation's program imports.
	"internal/optimize/testdata/storeprobe": "imported by a compile-time evaluation's program",
}

// reachedFuncs is each function, `<package path in the module>.<name>`, that
// is called from outside what the tool can see. One the tool stops reporting
// fails the run too, so the list holds only what it has to.
var reachedFuncs = map[string]string{
	".FormatTo":   "public API (sngl.go)",
	".FormatExpr": "public API (sngl.go)",
	".FormatType": "public API (sngl.go)",
	// The program the compile-time evaluator writes calls it after its calls.
	"codegen.GeneratedInputs": "called by the program a compile-time evaluation writes",
}

// deadPackage is one package of `deadcode -json`.
type deadPackage struct {
	Path  string
	Funcs []struct {
		Name     string
		Position struct {
			File string
			Line int
		}
	}
}

// deadcode runs the tool over pkgs and reports whether it found nothing
// beyond what is reached elsewhere.
func deadcode(pkgs []string) bool {
	args := append([]string{"tool", "deadcode", "-test", "-json"}, pkgs...)
	fmt.Printf(">>> go %s\n", strings.Join(args, " "))
	cmd := exec.Command("go", args...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		log.Printf("deadcode failed: %v", err)
		return false
	}
	var found []deadPackage
	if err := json.Unmarshal(out, &found); err != nil {
		log.Printf("deadcode: reading its output: %v", err)
		return false
	}
	dead, stale := unreached(found)
	for _, d := range dead {
		fmt.Println(d)
	}
	for _, f := range stale {
		fmt.Printf("verify/deadcode.go: %s is listed in reachedFuncs and deadcode no longer reports it\n", f)
	}
	if len(dead) > 0 {
		log.Printf("deadcode: %d functions nothing reaches; delete them, or say in internal/cmd/verify/deadcode.go what calls them", len(dead))
	}
	return len(dead) == 0 && len(stale) == 0
}

// unreached is what found reports that nothing listed accounts for, as
// compiler-style lines, and each listed function it did not report.
func unreached(found []deadPackage) (dead, stale []string) {
	reported := map[string]bool{}
	for _, p := range found {
		rel, ok := inModule(p.Path)
		if !ok || passedWhole(rel) {
			continue
		}
		for _, f := range p.Funcs {
			key := rel + "." + f.Name
			if _, ok := reachedFuncs[key]; ok {
				reported[key] = true
				continue
			}
			dead = append(dead, fmt.Sprintf("%s:%d: unreachable func: %s", relFile(f.Position.File), f.Position.Line, f.Name))
		}
	}
	for k := range reachedFuncs {
		if !reported[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(dead)
	sort.Strings(stale)
	return dead, stale
}

// inModule is path relative to the module, "" for its root package.
func inModule(path string) (string, bool) {
	if path == modulePath {
		return "", true
	}
	rel, ok := strings.CutPrefix(path, modulePath+"/")
	return rel, ok
}

// passedWhole reports whether rel is, or is under, a package reachedElsewhere
// names.
func passedWhole(rel string) bool {
	for p := range reachedElsewhere {
		if rel == p || strings.HasPrefix(rel, p+"/") {
			return true
		}
	}
	return false
}

// relFile is file relative to the working directory, when it is under it.
func relFile(file string) string {
	wd, err := os.Getwd()
	if err != nil {
		return file
	}
	if rel, ok := strings.CutPrefix(file, wd+string(os.PathSeparator)); ok {
		return rel
	}
	return file
}
