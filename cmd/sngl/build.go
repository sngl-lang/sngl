package main

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
	"github.com/spf13/cobra"
)

var buildCmd = &cobra.Command{
	Use:   "build [flags] [file|dir...]",
	Short: "Build SNGL project into a runnable artifact",
	Args:  cobra.ArbitraryArgs,
	RunE:  runBuild,
}

func init() {
	buildCmd.Flags().String("lang", "", "target language")
	buildCmd.Flags().String("platform", "", "target platform")
	buildCmd.Flags().StringP("out", "o", ".", "directory to place built binaries")
	buildCmd.Flags().StringSlice("opt", nil, "generator options (key=value)")
	buildCmd.Flags().StringSlice("target", nil, "the roots to build, by #id (default: every one)")
	addReleaseFlag(buildCmd)
}

func runBuild(cmd *cobra.Command, args []string) error {
	cliLang, _ := cmd.Flags().GetString("lang")
	cliPlat, _ := cmd.Flags().GetString("platform")
	outDir, _ := cmd.Flags().GetString("out")
	optSlice, _ := cmd.Flags().GetStringSlice("opt")
	targetNames, _ := cmd.Flags().GetStringSlice("target")
	isRelease, _ := cmd.Flags().GetBool("release")

	// Stable, key-derived build directory so repeated invocations reuse
	// the Go build cache instead of relinking from scratch every time.
	// See codegen.BuildDir. A release build is a key of its own.
	key := append([]string{cliLang, cliPlat, strings.Join(optSlice, ",")}, args...)
	if isRelease {
		key = append(key, "--release")
	}
	tmpDir, release, err := codegen.BuildDir("build", key...)
	if err != nil {
		return fmt.Errorf("creating build directory: %w", err)
	}
	defer release()

	// Duplicates a parse+check, but keeps onTarget local; the alternative is a
	// post-resolve callback out of runPipeline, for one consumer.
	multiTarget := isMultiTarget(args, cliLang, cliPlat, optSlice, targetNames)

	return runPipeline(cmd, args, pipelineOpts{
		cliLang: cliLang,
		cliPlat: cliPlat,
		cliOpts: build.ParseCLIOpts(optSlice),
		targets: targetNames,
		outDir:  tmpDir,
		main:    true,
		quiet:   true, // suppress per-file print; only print artifact path
		onTarget: func(target build.Target, _ *ir.Package, _, srcDir string) error {
			target.Release = isRelease
			finalName := binaryName(target, multiTarget)
			finalPath, err := filepath.Abs(filepath.Join(outDir, finalName))
			if err != nil {
				return err
			}
			if err := os.MkdirAll(outDir, 0o755); err != nil {
				return err
			}
			if !build.HasCommand(target, ir.BuiltinGenBuild) {
				return fmt.Errorf("platform %q with language %q does not support building", target.Platform, target.Lang)
			}
			// The build answers the name of what it wrote: a build for
			// Windows names its program .exe whatever it was asked for, as
			// MinGW's compiler does, and only the language's build knows
			// what it built for (c.buildProgram).
			compile := func() (string, error) {
				if err := build.RunCommand(target, ir.BuiltinGenBuild, srcDir, finalPath); err != nil {
					return "", err
				}
				if _, err := os.Stat(finalPath); err != nil {
					if _, exeErr := os.Stat(finalPath + ".exe"); exeErr == nil {
						return finalName + ".exe", nil
					}
				}
				return finalName, nil
			}
			// A script's build is answered from its record, so verify
			// compiles nothing a record says built: the binary is there only
			// under -update and -verify, which `[toolchain]` says. The
			// record keeps the name, which is all the answer says.
			if testRuns != nil {
				run := compile
				compile = func() (string, error) {
					return testRuns.AnswerTool(toolKey("build", target, args), srcDir, releaseArgs(optSlice, isRelease), run)
				}
			}
			built, err := compile()
			if err != nil {
				return fmt.Errorf("build failed: %w", err)
			}
			finalPath = filepath.Join(filepath.Dir(finalPath), cmp.Or(built, finalName))
			fmt.Println(finalPath)
			return nil
		},
	})
}

// "-<platform>" is appended on a multi-target build so the targets don't
// overwrite each other's binary. A Windows build's ".exe" is its own.
//
// An artifact is named by its `name`, or by its `#id` where it says none: two
// of one package are told apart by what they wrote.
func binaryName(target build.Target, multiTarget bool) string {
	base := optionString(target.Options, "name")
	if base == "" && target.Name != "" {
		return sanitizeBinaryBase(target.Name)
	}
	if base == "" {
		base = "app"
	}
	base = sanitizeBinaryBase(base)
	if multiTarget && target.Output == nil {
		base = base + "-" + target.Platform
	}
	return base
}

func sanitizeBinaryBase(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteRune('-')
			prevDash = true
		}
	}
	out := b.String()
	return strings.TrimRight(out, "-")
}

func optionString(opts *ir.StructLit, name string) string {
	v, ok := codegen.OptionField(opts, name)
	if !ok {
		return ""
	}
	lit, ok := v.(*ir.Literal)
	if !ok {
		return ""
	}
	// Source-parsed string literals store Raw with surrounding quotes; CLI
	// --opt values store Raw verbatim. Trim a single pair of leading/
	// trailing quotes to normalize both.
	raw := lit.Value
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	return raw
}

func isMultiTarget(args []string, cliLang, cliPlat string, optSlice, names []string) bool {
	if cliLang != "" && cliPlat != "" {
		return false
	}
	units, err := resolveUnits(args)
	if err != nil || len(units) == 0 {
		return false
	}
	doc, err := units[0].doc()
	if err != nil {
		return false
	}
	pkg, err := checkDoc(doc, units[0].dir, true, build.ParseCLIOpts(optSlice))
	if err != nil {
		return false
	}
	targets, err := build.ResolveTargets(pkg, cliLang, cliPlat, build.ParseCLIOpts(optSlice))
	if err != nil {
		return false
	}
	if targets, err = build.SelectTargets(targets, names); err != nil {
		return false
	}
	return len(targets) > 1
}

func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}

// toolKey names a script's build or run of target in its records: the
// command, the target and the files it was handed.
// releaseArgs is what a record of a build is keyed on beside its program:
// the options, and --release where it was one, so a release build never
// replays a debug one's record or the reverse.
func releaseArgs(opts []string, release bool) []string {
	if !release {
		return opts
	}
	return append(slices.Clone(opts), "--release")
}

func toolKey(command string, target build.Target, files []string) string {
	// Two artifacts of one package may be one pair, told apart by name.
	return path.Join(command, target.Platform, target.Lang, target.Name, strings.Join(files, "+"))
}
