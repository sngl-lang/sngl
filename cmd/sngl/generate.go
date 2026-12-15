package main

import (
	"duckfam.us/sngl/internal/build"
	"github.com/spf13/cobra"
)

var generateCmd = &cobra.Command{
	Use:   "generate [flags] [file|dir...]",
	Short: "Generate target-language source from SNGL files",
	Args:  cobra.ArbitraryArgs,
	RunE:  runGenerate,
}

func init() {
	generateCmd.Flags().String("language", "", "target language (alias --lang)")
	generateCmd.Flags().String("platform", "", "target platform")
	generateCmd.Flags().StringP("out", "o", ".", "output directory")
	generateCmd.Flags().StringSlice("opt", nil, optUsage)
	generateCmd.Flags().StringSlice("target", nil, "the roots to build, by #id (default: every one)")
}

func runGenerate(cmd *cobra.Command, args []string) error {
	cliLang, _ := cmd.Flags().GetString("language")
	cliPlat, _ := cmd.Flags().GetString("platform")
	outDir, _ := cmd.Flags().GetString("out")
	optSlice, _ := cmd.Flags().GetStringSlice("opt")
	targetNames, _ := cmd.Flags().GetStringSlice("target")

	return runPipeline(cmd, args, pipelineOpts{
		cliLang: cliLang,
		cliPlat: cliPlat,
		cliOpts: build.ParseCLIOpts(optSlice),
		targets: targetNames,
		outDir:  outDir,
		quiet:   quiet(cmd),
	})
}

const optUsage = "generator options (key=value); \"sngl doc <platform> platform\" lists a platform's"
