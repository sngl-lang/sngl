package main

import (
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

// main=true sets the "main" option, so platforms emit a runnable entry point.
type pipelineOpts struct {
	cliLang string
	cliPlat string
	cliOpts map[string]string
	// targets are the artifacts `--target` names.
	targets []string
	outDir  string
	main    bool
	quiet   bool
	// library marks the input a library package the command line named, which
	// is exempt from the window rule -- see build.Options.Library.
	library bool
	// onTarget runs after generation, per target. Nil = generate-only.
	// For an interpreted target it runs instead of generation, against the
	// checked package.
	onTarget func(target build.Target, pkg *ir.Package, dir, outDir string) error
}

func runPipeline(cmd *cobra.Command, args []string, p pipelineOpts) error {
	cliLang, cliPlat, err := build.ResolveLangPlat(p.cliLang, p.cliPlat)
	if err != nil {
		return err
	}

	// What configures a platform is the options it is built with and the
	// language it is built in, which no target takes as an option.
	configOpts := p.cliOpts
	if cliLang != "" {
		configOpts = maps.Clone(p.cliOpts)
		if configOpts == nil {
			configOpts = map[string]string{}
		}
		configOpts[build.LangOption] = cliLang
	}
	for _, name := range codegen.Platforms() {
		pl := codegen.LookupPlatform(name)
		if cfg, ok := pl.(codegen.OptionConfigurable); ok {
			if err := cfg.Configure(configOpts); err != nil {
				return fmt.Errorf("configure platform %s: %w", name, err)
			}
		}
	}

	libs, paths, err := resolveInputs(args)
	if err != nil {
		return err
	}
	for _, in := range libs {
		if err := in.Err(); err != nil {
			return fmt.Errorf("%s: %w", in.Path, err)
		}
		// The package has no project directory of its own — its source is
		// embedded, or the target synthesized it — so "." means generating into
		// the working directory.
		libOpts := p
		libOpts.library = true
		if err := emitPackage(in.Pkg, in.Path, ".", cliLang, cliPlat, libOpts); err != nil {
			return err
		}
	}

	// A package named and no paths left is the whole input: only fall through
	// to the current directory when no argument was given at all.
	if len(paths) == 0 && len(args) > 0 {
		return nil
	}

	units, err := resolveUnits(paths)
	if err != nil {
		return err
	}
	if len(units) == 0 {
		return fmt.Errorf("no .sngl files found")
	}

	// A named library package is output the caller asked for, so it settles the
	// question below before the units are walked at all.
	emitted := len(libs) > 0
	var skipped []string

	for _, u := range units {
		start := time.Now()
		doc, err := u.doc()
		if err != nil {
			return fmt.Errorf("%s: %w", u.name, err)
		}
		slog.Info("parse", "unit", u.name, "duration", time.Since(start))

		start = time.Now()
		pkg, err := checkDoc(doc, u.dir, true, configOpts, build.SelectedTargets(cliLang, cliPlat)...)
		if err != nil {
			return fmt.Errorf("%s: %w", u.name, err)
		}
		slog.Info("check", "unit", u.name, "duration", time.Since(start))

		// A directory walk reaches a program's library packages too, and a
		// library has nothing to emit -- generating one wrote a second
		// index.html over the program's. A file named on the command line is
		// generated whether or not its body renders anything, since naming it
		// is the request.
		if !u.solo && !pkg.IsProgram() {
			slog.Info("skip: renders nothing", "unit", u.name)
			skipped = append(skipped, u.name)
			continue
		}

		if err := emitPackage(pkg, u.headline(), u.dir, cliLang, cliPlat, p); err != nil {
			return err
		}
		emitted = true
	}

	// Only a command line holds the whole set of units, which is why
	// internal/build, seeing one package at a time, cannot ask this.
	if !emitted && len(skipped) > 0 {
		return fmt.Errorf("nothing to generate: nothing rendered at the root of a file in %s: a program's package body is its view", strings.Join(skipped, ", "))
	}
	return nil
}

// Split out because a package addressed by `sngl:<uri>` arrives already
// checked, the checker having built it under the lib-source rules its own
// imports need: the two entry points share everything after the check and
// nothing before it.
//
// The compile itself is internal/build's, which is also what the golden test
// harness runs — see that package's doc comment. What stays here is what only
// a command line wants: files on disk, paths on stdout, and onTarget.
//
// name identifies the input in diagnostics — a file path, or the URI as
// written. dir is what imports and generated paths resolve against.
func emitPackage(pkg *ir.Package, name, dir, cliLang, cliPlat string, p pipelineOpts) error {
	results, err := build.Emit(pkg, build.Options{
		Name:     name,
		Dir:      dir,
		Lang:     cliLang,
		Platform: cliPlat,
		Opts:     p.cliOpts,
		Targets:  p.targets,
		Main:     p.main,
		OutDir:   p.outDir,
		Library:  p.library,
		Trust:    cliTrust,
	})
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, res := range results {
		printWarnings(res.Warnings, seen)
	}
	outs := make([]string, len(results))
	for i, res := range results {
		outs[i] = targetOutDir(res.Target, p, len(results))
	}
	if err := checkOverlap(results, outs); err != nil {
		return err
	}
	for i, res := range results {
		out := outs[i]
		if err := writeFiles(res.Files, out, p.quiet); err != nil {
			return err
		}
		if p.onTarget != nil {
			if err := p.onTarget(res.Target, res.Pkg, dir, out); err != nil {
				return err
			}
		}
	}
	return nil
}

// targetOutDir is the directory one target's files are written to.
//
// A command that builds what it generates -- run, build -- owns its output
// directory, and each target is a program of its own: written into one
// directory, the second target's build found the first's files beside its own
// and declared main twice. So it gives each target a directory of its own when
// there is more than one, and ignores the platform's `out`, which says where a
// program's sources belong, not where a throwaway build goes.
//
// `sngl generate` writes each target to its `out` under --out, or to --out
// itself when the target names none.
func targetOutDir(t build.Target, p pipelineOpts, n int) string {
	if p.onTarget != nil {
		if n > 1 {
			return filepath.Join(p.outDir, t.Dir())
		}
		return p.outDir
	}
	out := codegen.OptionString(t.Options, "out")
	if out == "" {
		return p.outDir
	}
	if filepath.IsAbs(out) {
		return filepath.Clean(out)
	}
	return filepath.Join(p.outDir, out)
}

// checkOverlap refuses two targets that would write the same file, before
// either writes anything: the second used to replace the first's silently.
func checkOverlap(results []build.Result, outs []string) error {
	seen := map[string]build.Target{}
	for i, res := range results {
		names := make([]string, 0, len(res.Files))
		for n := range res.Files {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, name := range names {
			path := filepath.Join(outs[i], name)
			if prev, ok := seen[path]; ok {
				return fmt.Errorf("%s/%s writes %s to %s, as %s/%s does; generate each with --target and an --out of its own",
					res.Target.Platform, res.Target.Lang, name, outs[i], prev.Platform, prev.Lang)
			}
			seen[path] = res.Target
		}
	}
	return nil
}

// writeFiles puts one target's generated files on disk.
func writeFiles(files map[string][]byte, outDir string, q bool) error {
	// Sorted so the write order, and the printed paths, are deterministic.
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(outDir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, files[name], codegen.FileMode(files[name])); err != nil {
			return err
		}
		slog.Info("wrote", "path", path)
		if !q {
			fmt.Println(path)
		}
	}
	return nil
}

func quiet(cmd *cobra.Command) bool {
	q, _ := cmd.Flags().GetBool("quiet")
	return q
}

// addReleaseFlag declares --release on a command that builds a program:
// build, run and test. What it changes is each target's to say, in the
// defaults its node declares (gen.release), so the command only carries it to
// the target (build.Target.Release).
func addReleaseFlag(c *cobra.Command) {
	c.Flags().Bool("release", false, "a release build: an option left unset takes the release default its target declares")
}
