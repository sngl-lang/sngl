package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/spf13/cobra"

	"duckfam.us/sngl/codegen/platform/android"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenresolve"
	"duckfam.us/sngl/internal/build"
	"duckfam.us/sngl/ir"
)

var androidLibsCmd = &cobra.Command{
	Use:   "android-libs [file|dir]",
	Short: "Pin the Maven libraries a program's android build reaches",
	Long: `android-libs resolves the Maven libraries a program's android build
reaches -- each #[android.dependency] on a declaration it reaches, each
android.library it renders -- and writes what they add to the toolchain's
own libraries, each with its SHA-256, to android-libs.lock beside the
program. A gradle-free build compiles against exactly what the lock pins, so
commit it, and run this again when the program's libraries change.

The libraries are resolved as Gradle resolves them, as one graph with the
toolchain's, taking the highest version asked for. A library that would move
to another major version is an error naming both.

It talks to Google's Maven repository and Maven Central.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runAndroidLibs,
}

func init() {
	androidLibsCmd.Flags().StringSlice("target", nil, "the android roots to pin for, by #id (default: every one)")
	toolCmd.AddCommand(androidLibsCmd)
}

func runAndroidLibs(cmd *cobra.Command, args []string) error {
	targets, _ := cmd.Flags().GetStringSlice("target")
	scratch, err := os.MkdirTemp("", "sngl-android-libs-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)

	// What each combo's build reaches, by project directory.
	type key struct{ dir, combo string }
	roots := map[key][]string{}
	combos := map[string]androidtc.Combo{}
	p := pipelineOpts{
		// A Gradle project names its libraries itself, so generating one
		// asks nothing of the lock this is about to write.
		cliOpts: map[string]string{"gradle": "true", "main": "true"},
		targets: targets,
		outDir:  scratch,
		quiet:   true,
		onTarget: func(t build.Target, pkg *ir.Package, dir, _ string) error {
			if t.Platform != "android" {
				return nil
			}
			coords, combo, err := android.ProjectLibraries(pkg, t.Options)
			if err != nil {
				return err
			}
			k := key{dir, combo.Name}
			combos[combo.Name] = combo
			for _, c := range coords {
				if !slices.Contains(roots[k], c) {
					roots[k] = append(roots[k], c)
				}
			}
			if _, ok := roots[k]; !ok {
				roots[k] = nil
			}
			return nil
		},
	}
	if len(targets) == 0 {
		p.cliPlat = "android"
	}
	if err := runPipeline(cmd, args, p); err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	// A combo the program was built for is the combo the lock is rewritten
	// for; another's entry stays as it was resolved.
	locks := map[string]androidtc.Lock{}
	resolved := false
	for _, k := range slices.SortedFunc(maps.Keys(roots), func(a, b key) int {
		return cmp.Or(cmp.Compare(a.dir, b.dir), cmp.Compare(a.combo, b.combo))
	}) {
		lock, ok := locks[k.dir]
		if !ok {
			var err error
			if lock, err = androidtc.ReadLock(k.dir); err != nil {
				return err
			}
			if lock.Combos == nil {
				lock.Combos = map[string]androidtc.LockedCombo{}
			}
			locks[k.dir] = lock
		}
		coords := roots[k]
		if len(coords) == 0 {
			delete(lock.Combos, k.combo)
			continue
		}
		slices.Sort(coords)
		mavenresolve.CacheDir = mavenresolve.UserCacheDir()
		libs, err := mavenresolve.ResolveProject(combos[k.combo], coords)
		if err != nil {
			return fmt.Errorf("%s toolchain: %w", k.combo, err)
		}
		lock.Combos[k.combo] = androidtc.LockedCombo{Roots: coords, Libs: libs}
		resolved = true
		for _, l := range libs {
			fmt.Fprintf(out, "%s: %s:%s:%s\n", k.combo, l.Group, l.Module, l.Version)
		}
	}
	if !resolved {
		fmt.Fprintln(out, "no android libraries beyond the toolchain's")
	}
	for dir, lock := range locks {
		if len(lock.Combos) == 0 {
			if err := os.Remove(filepath.Join(dir, androidtc.LockName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if err := lock.Write(dir); err != nil {
			return err
		}
	}
	return nil
}
