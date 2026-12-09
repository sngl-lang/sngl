package main

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/internal/highlight"
	"duckfam.us/sngl/internal/lower"
	"duckfam.us/sngl/internal/optimize"
	"duckfam.us/sngl/ir"
	"github.com/spf13/cobra"
)

var dumpCmd = &cobra.Command{
	Use:   "dump [file|dir]",
	Short: "Dump compiler phase output",
	Long: `Dump compiler phase output in various formats.

Use --stage to control how far the compiler runs before dumping.

This is an internal debugging tool and is unsupported. Its output in every
format may change in any release, nothing tests what it prints, and nothing
should be built on it.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runDump,
}

func init() {
	dumpCmd.Flags().String("stage", "codegen", "pipeline stage (parsed, checked, optimized, analysis, lowered, codegen)")
	dumpCmd.Flags().String("format", "sngl", "output format for IR stages (spew, json, sngl)")
	dumpCmd.Flags().String("color", "auto", "colorize output (auto, on, off)")
	dumpCmd.Flags().String("input", "auto", "input source (auto, sngl, stdin, txtar, markdown)")
	dumpCmd.Flags().Bool("pointers", false, "write the address of each object read through a pointer as (addr), the same for a declaration and every reference to it")
	dumpCmd.Flags().Int("depth", 0, "maximum depth for spew output (default unlimited)")
	dumpCmd.Flags().StringSlice("omit", nil, "omit struct fields by name (comma-separated, e.g. --omit AST,Pos); Pos or At also drops the position a reference to a declaration carries")
	dumpCmd.Flags().String("language", "", "target language (alias --lang)")
	dumpCmd.Flags().String("platform", "", "target platform")
	dumpCmd.Flags().String("target", "", "the root to dump the build of, by #id")
	dumpCmd.Flags().StringSlice("opt", nil, "generator options (key=value): what a build with them lowers, and for the codegen stage what it generates")
	dumpCmd.Flags().String("after", "", "dump IR after named pass (lowered stage only; 'none' = pre-lower state)")
	dumpCmd.Flags().Bool("list", false, "print resolved feats and pass list, then exit (lowered stage only)")
}

var (
	dumpOmitSet  map[string]bool
	dumpPointers bool
)

func dumpResolveFlags(cmd *cobra.Command, args []string) (dumpFormat, dumpInput, error) {
	f, err := resolveDumpFormat(cmd)
	if err != nil {
		return "", "", err
	}
	if err := resolveColor(cmd); err != nil {
		return "", "", err
	}
	i, err := resolveDumpInput(cmd, args)
	if err != nil {
		return "", "", err
	}
	dumpPointers, _ = cmd.Flags().GetBool("pointers")
	dumpSpew.MaxDepth, _ = cmd.Flags().GetInt("depth")
	names, _ := cmd.Flags().GetStringSlice("omit")
	dumpOmitSet = make(map[string]bool, len(names))
	for _, name := range names {
		dumpOmitSet[name] = true
	}
	return f, i, nil
}

// A library package has no directory — its source is embedded, or synthesized
// by the target serving it — so its imports resolve through the checker.
func dumpParsed(args []string, inp dumpInput) (*ast.Document, string, error) {
	if inp == dumpInputSNGL && len(args) > 0 {
		in, err := resolveInput(args[0])
		if err != nil {
			return nil, "", err
		}
		if in != nil {
			return in.Document(), ".", nil
		}
	}
	return dumpParseInput(inp, args)
}

// A library package is handed back as the checker already built it: it loads
// under the lib-source rules that permit its own sngl:internal/ imports,
// which a fresh check of the same source would reject.
func dumpChecked(cmd *cobra.Command, args []string, inp dumpInput) (*ir.Package, string, error) {
	if inp == dumpInputSNGL && len(args) > 0 {
		in, err := resolveInput(args[0])
		if err != nil {
			return nil, "", err
		}
		if in != nil {
			if err := in.Err(); err != nil {
				return nil, "", fmt.Errorf("%s: %w", in.Path, err)
			}
			return in.Pkg, ".", nil
		}
	}
	doc, dir, err := dumpParseInput(inp, args)
	if err != nil {
		return nil, "", err
	}
	targets, err := dumpCLITargets(cmd, doc)
	if err != nil {
		return nil, "", err
	}
	optSlice, _ := cmd.Flags().GetStringSlice("opt")
	start := time.Now()
	pkg, err := checkDoc(doc, dir, true, build.ParseCLIOpts(optSlice), targets...)
	if err != nil {
		return nil, "", err
	}
	slog.Info("check", "dir", dir, "duration", time.Since(start))
	return pkg, dir, nil
}

func runDump(cmd *cobra.Command, args []string) error {
	stage, _ := cmd.Flags().GetString("stage")

	// codegen stage has its own output format; skip IR format resolution.
	if stage == "codegen" {
		if err := resolveColor(cmd); err != nil {
			return err
		}
		inp, err := resolveDumpInput(cmd, args)
		if err != nil {
			return err
		}
		return runDumpCodegen(cmd, args, inp)
	}

	f, inp, err := dumpResolveFlags(cmd, args)
	if err != nil {
		return err
	}
	f = dumpDefaultFormat(cmd, stage, f)

	switch stage {
	case "parsed":
		doc, _, err := dumpParsed(args, inp)
		if err != nil {
			return err
		}
		return dumpDocument(f, doc)

	case "checked":
		pkg, _, err := dumpChecked(cmd, args, inp)
		if err != nil {
			return err
		}
		return dumpDocument(f, pkg)

	case "optimized":
		pkg, dir, err := dumpChecked(cmd, args, inp)
		if err != nil {
			return err
		}
		target, err := dumpResolveTarget(cmd, pkg)
		if err != nil {
			return err
		}
		pkg = ir.BuildOfOutput(pkg, target.Platform, target.Lang, dumpOutput(pkg, target))
		if err := dumpPrepare(cmd, pkg, target); err != nil {
			return err
		}
		start := time.Now()
		if err := optimize.Optimize(pkg, &optimize.Config{
			Trust:    cliTrust,
			Platform: target.Platform,
			Language: target.Lang,
			Dir:      dir,
		}); err != nil {
			return err
		}
		slog.Info("optimize", "dir", dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))
		if plat := codegen.LookupPlatform(target.Platform); plat != nil {
			if lang := codegen.LookupLang(target.Lang); lang != nil {
				feats, err := codegen.CapsFor(lang.LanguageIdentifier(), plat.PlatformIdentifier())
				if err != nil {
					return err
				}
				if err := lower.Lower(pkg, feats, build.LowerOptions(pkg, target, plat)); err != nil {
					return err
				}
			}
		}
		return dumpDocument(f, ir.Convert(pkg))

	case "analysis":
		pkg, dir, err := dumpChecked(cmd, args, inp)
		if err != nil {
			return err
		}
		target, err := dumpResolveTarget(cmd, pkg)
		if err != nil {
			return err
		}
		pkg = ir.BuildOfOutput(pkg, target.Platform, target.Lang, dumpOutput(pkg, target))
		if err := dumpPrepare(cmd, pkg, target); err != nil {
			return err
		}
		start := time.Now()
		if err := optimize.Optimize(pkg, &optimize.Config{
			Trust:    cliTrust,
			Platform: target.Platform,
			Language: target.Lang,
			Dir:      dir,
		}); err != nil {
			return err
		}
		slog.Info("optimize", "dir", dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))
		if plat := codegen.LookupPlatform(target.Platform); plat != nil {
			if lang := codegen.LookupLang(target.Lang); lang != nil {
				feats, err := codegen.CapsFor(lang.LanguageIdentifier(), plat.PlatformIdentifier())
				if err != nil {
					return err
				}
				if err := lower.Lower(pkg, feats, build.LowerOptions(pkg, target, plat)); err != nil {
					return err
				}
			}
		}
		return dumpDocumentOf(f, codegen.AnalyzeCommon(pkg), pkg)

	case "lowered":
		return runDumpLowered(cmd, args, f, inp)

	default:
		return fmt.Errorf("unknown stage %q (valid: parsed, checked, optimized, analysis, lowered, codegen)", stage)
	}
}

func runDumpLowered(cmd *cobra.Command, args []string, f dumpFormat, inp dumpInput) error {
	pkg, dir, err := dumpChecked(cmd, args, inp)
	if err != nil {
		return err
	}

	target, err := dumpResolveTarget(cmd, pkg)
	if err != nil {
		return err
	}
	pkg = ir.BuildOfOutput(pkg, target.Platform, target.Lang, dumpOutput(pkg, target))
	if err := dumpPrepare(cmd, pkg, target); err != nil {
		return err
	}

	plat := codegen.LookupPlatform(target.Platform)
	lang := codegen.LookupLang(target.Lang)
	if plat == nil {
		return fmt.Errorf("unknown platform %q", target.Platform)
	}
	if lang == nil {
		return fmt.Errorf("unknown language %q", target.Lang)
	}
	feats, err := codegen.CapsFor(lang.LanguageIdentifier(), plat.PlatformIdentifier())
	if err != nil {
		return err
	}

	if listOnly, _ := cmd.Flags().GetBool("list"); listOnly {
		enabled := lower.EnabledPasses(feats)
		fmt.Printf("caps: %s\n", feats.String())
		if len(enabled) == 0 {
			fmt.Println("passes: (none)")
		} else {
			fmt.Printf("passes: %s\n", strings.Join(enabled, " → "))
		}
		return nil
	}

	start := time.Now()
	if err := optimize.Optimize(pkg, &optimize.Config{
		Trust:    cliTrust,
		Platform: target.Platform,
		Language: target.Lang,
		Dir:      dir,
	}); err != nil {
		return err
	}
	slog.Info("optimize", "dir", dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))

	stopAfter, _ := cmd.Flags().GetString("after")
	start = time.Now()
	opts := build.LowerOptions(pkg, target, plat)
	opts.StopAfter = stopAfter
	if err := lower.Lower(pkg, feats, opts); err != nil {
		return err
	}
	slog.Info("lower", "dir", dir, "caps", feats.String(), "stopAfter", stopAfter, "duration", time.Since(start))

	return dumpDocument(f, ir.Convert(pkg))
}

func runDumpCodegen(cmd *cobra.Command, args []string, inp dumpInput) error {
	pkg, dir, err := dumpChecked(cmd, args, inp)
	if err != nil {
		return err
	}

	target, err := dumpResolveTarget(cmd, pkg)
	if err != nil {
		return err
	}
	pkg = ir.BuildOfOutput(pkg, target.Platform, target.Lang, dumpOutput(pkg, target))
	if err := dumpPrepare(cmd, pkg, target); err != nil {
		return err
	}

	plat := codegen.LookupPlatform(target.Platform)
	lang := codegen.LookupLang(target.Lang)
	if plat == nil {
		return fmt.Errorf("unknown platform %q (available: %v)", target.Platform, codegen.Platforms())
	}
	if lang == nil {
		return fmt.Errorf("unknown language %q (available: %v)", target.Lang, codegen.Langs())
	}

	if _, ok := codegen.OptionField(target.Options, "projectDir"); !ok {
		codegen.SetOptionField(target.Options, "projectDir", dir)
	}

	optCfg := &optimize.Config{
		Trust:    cliTrust,
		Platform: target.Platform,
		Language: target.Lang,
		Dir:      dir,
	}
	start := time.Now()
	if err := optimize.Optimize(pkg, optCfg); err != nil {
		return err
	}
	slog.Info("optimize", "dir", dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))

	feats, err := codegen.CapsFor(lang.LanguageIdentifier(), plat.PlatformIdentifier())
	if err != nil {
		return err
	}
	start = time.Now()
	if err := lower.Lower(pkg, feats, build.LowerOptions(pkg, target, plat)); err != nil {
		return err
	}
	slog.Info("lower", "dir", dir, "caps", feats.String(), "duration", time.Since(start))

	// Unconditional. It used to run only when the target had capabilities to lower
	// for, on the reading that a build lowering nothing had nothing new to fold --
	// which is not so: an always-on lowering pass may synthesize code after the
	// optimizer has walked every declaration, and the calls inside it are calls
	// nothing has looked at.
	start = time.Now()
	if err := optimize.Optimize(pkg, optCfg); err != nil {
		return err
	}
	slog.Info("optimize2", "dir", dir, "duration", time.Since(start))

	var fileAssets []codegen.FileAsset
	for _, fa := range optCfg.FileAssets {
		fileAssets = append(fileAssets, codegen.FileAsset{SrcPath: fa.SrcPath, OutPath: fa.OutPath, Data: fa.Data})
	}

	req := &codegen.Request{
		Pkg:        pkg,
		Lang:       lang,
		Options:    target.Options,
		Source:     filepath.Base(dir),
		FileAssets: fileAssets,
		ProjectFS:  build.ProjectFS(dir),
	}
	req.Fold = func() codegen.Fold { return optimize.NewFold(pkg, optCfg) }
	mem := codegen.NewMemSink()
	start = time.Now()
	if err := codegen.Generate(plat, req, mem); err != nil {
		return err
	}
	slog.Info("codegen", "dir", dir, "lang", target.Lang, "platform", target.Platform, "duration", time.Since(start))

	files := mem.Files()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)

	return dumpCodegenOutput(names, files)
}

// A stage dump must check against the same target it then dumps for, or it
// reports a tree the build would never make.
func dumpCLITargets(cmd *cobra.Command, doc *ast.Document) ([]ir.StaticTarget, error) {
	// A root named by its #id is checked for the language and platform it
	// writes, read from the source since the check is what needs them.
	if name, _ := cmd.Flags().GetString("target"); name != "" {
		lang, plat, _, err := build.NamedTarget(doc, name)
		if err != nil {
			return nil, err
		}
		return build.SelectedTargets(lang, plat), nil
	}
	cliLang, _ := cmd.Flags().GetString("language")
	plat, _ := cmd.Flags().GetString("platform")
	lang, plat, err := build.ResolveLangPlat(cliLang, plat)
	if err != nil {
		// Returning no targets instead checks against every registered one and
		// dumps a tree for a target the caller never named.
		return nil, err
	}
	return build.SelectedTargets(lang, plat), nil
}

// dumpPrepare applies --opt to target and makes of pkg what a build with
// those options would before optimizing it (build.PrepareTarget): a test
// harness's root, and the tests a build that runs none drops.
func dumpPrepare(cmd *cobra.Command, pkg *ir.Package, target build.Target) error {
	optSlice, _ := cmd.Flags().GetStringSlice("opt")
	if err := build.ApplyCLIOpts(pkg, target.Options, build.ParseCLIOpts(optSlice)); err != nil {
		return err
	}
	build.PrepareTarget(pkg, target)
	return nil
}

func dumpResolveTarget(cmd *cobra.Command, pkg *ir.Package) (build.Target, error) {
	if name, _ := cmd.Flags().GetString("target"); name != "" {
		all, err := build.ResolveTargets(pkg, "", "", nil)
		if err != nil {
			return build.Target{}, err
		}
		named, err := build.SelectTargets(all, []string{name})
		if err != nil {
			return build.Target{}, err
		}
		return named[0], nil
	}
	cliLang, _ := cmd.Flags().GetString("language")
	plat, _ := cmd.Flags().GetString("platform")
	lang, plat, err := build.ResolveLangPlat(cliLang, plat)
	if err != nil {
		return build.Target{}, err
	}
	targets, err := build.ResolveTargets(pkg, lang, plat, nil)
	if err != nil {
		return build.Target{}, err
	}
	if len(targets) == 0 {
		return build.Target{}, fmt.Errorf("no target specified (name a platform with --platform, a root with --target, or add an output node)")
	}
	return targets[0], nil
}

func dumpCodegenOutput(names []string, files map[string][]byte) error {
	if len(names) == 1 {
		name := names[0]
		content := string(files[name])
		if dumpColor {
			if lex := highlight.LexerForFile(name); lex != "" {
				content = highlight.Terminal(content, lex, "dracula")
			}
		}
		fmt.Print(content)
		return nil
	}

	const headerReset = "\033[0m"
	const headerColor = "\033[1;36m" // bold cyan

	var sb strings.Builder
	for i, name := range names {
		if i > 0 {
			sb.WriteByte('\n')
		}
		if dumpColor {
			sb.WriteString(headerColor)
		}
		sb.WriteString("-- ")
		sb.WriteString(name)
		sb.WriteString(" --")
		if dumpColor {
			sb.WriteString(headerReset)
		}
		sb.WriteByte('\n')

		content := string(files[name])
		if dumpColor {
			if lex := highlight.LexerForFile(name); lex != "" {
				content = highlight.Terminal(content, lex, "dracula")
			}
		}
		sb.WriteString(content)
		if len(content) > 0 && content[len(content)-1] != '\n' {
			sb.WriteByte('\n')
		}
	}
	fmt.Print(sb.String())
	return nil
}

// dumpOutput is the root a dump builds: the one --target named, or the one
// the program writes for the language and platform.
func dumpOutput(pkg *ir.Package, target build.Target) *ir.Output {
	if target.Output != nil {
		return target.Output
	}
	return ir.OutputFor(pkg, target.Platform, target.Lang)
}
