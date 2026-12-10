package android

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenresolve"
	"duckfam.us/sngl/ir"
)

// projectLibsFile is where a gradle-free output carries the Maven libraries
// its program reaches beyond the toolchain's, as android-libs.lock pinned
// them: a build is handed the output and its options, not the program, so
// what the program reached has to be in the output.
const projectLibsFile = "sngl-libs.json"

// emitProjectLibs writes projectLibsFile for the libraries the program
// reaches, from the lock beside the program. A lock that does not pin exactly
// those declines the build, naming the command that writes it: the build
// downloads what is pinned and resolves nothing.
func emitProjectLibs(sink codegen.Sink, cfg Config, deps []string) error {
	if len(deps) == 0 {
		return nil
	}
	lock, err := androidtc.ReadLock(cfg.ProjectDir)
	if err != nil {
		return ir.Decline("android", "%v", err)
	}
	libs, err := lock.Libs(cfg.combo().Name, deps)
	if err != nil {
		return ir.Decline("android", "%v", err)
	}
	if err := checkProjectLibs(cfg.combo().Libs(), libs); err != nil {
		return ir.Decline("android", "%s: %v", androidtc.LockName, err)
	}
	data, err := json.MarshalIndent(libs, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := writeOutputFile(sink, codegen.WriterFile(projectLibsFile, func(w io.Writer) { w.Write(data) })); err != nil {
		return err
	}
	codegen.MarkBoilerplate(sink, projectLibsFile)
	return nil
}

// readProjectLibs reads the libraries a gradle-free output in dir carries,
// none where it carries no list.
func readProjectLibs(dir string) ([]androidtc.Lib, error) {
	data, err := os.ReadFile(filepath.Join(dir, projectLibsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var libs []androidtc.Lib
	if err := json.Unmarshal(data, &libs); err != nil {
		return nil, ir.Decline("android", "%s: %v", projectLibsFile, err)
	}
	// The output is a directory anyone may have written into since.
	if err := checkProjectLibs(nil, libs); err != nil {
		return nil, ir.Decline("android", "%s: %v", projectLibsFile, err)
	}
	return libs, nil
}

// libPart is a group, module or version, or the stem of a file: what a
// coordinate is written in, none of which is a path.
var libPart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)

var libSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkProjectLibs holds the libraries a lock pins to what a resolve writes,
// since a lock is a file of the repository's and the build fetches what it
// names without asking: each is a jar or an aar from a repository the
// resolver reads, named in coordinates that are no path -- they are where
// the file is cached -- and pinned by a whole SHA-256. Against base, the
// toolchain's own libraries, none is below the one it stands in for: that is
// a lock written against an older table.
func checkProjectLibs(base, libs []androidtc.Lib) error {
	for _, l := range libs {
		name := l.Group + ":" + l.Module + ":" + l.Version
		switch {
		case !libPart.MatchString(l.Group):
			return fmt.Errorf("%q is not a group", l.Group)
		case !libPart.MatchString(l.Module):
			return fmt.Errorf("%s: %q is not a module", l.Group, l.Module)
		case !libPart.MatchString(l.Version):
			return fmt.Errorf("%s:%s: %q is not a version", l.Group, l.Module, l.Version)
		case !libPart.MatchString(l.File):
			return fmt.Errorf("%s: %q is not a file", name, l.File)
		case !strings.HasSuffix(l.File, ".aar") && !strings.HasSuffix(l.File, ".jar"):
			return fmt.Errorf("%s: %q is not a file of a library, a jar or an aar", name, l.File)
		case !libSHA256.MatchString(l.SHA256):
			return fmt.Errorf("%s: %q is not a SHA-256", name, l.SHA256)
		case !slices.ContainsFunc(mavenresolve.Repos, func(r string) bool { return strings.HasPrefix(l.URL, r) }):
			return fmt.Errorf("%s: %s is not from a repository libraries are resolved from", name, l.URL)
		}
		for _, b := range base {
			if b.Group == l.Group && b.Module == l.Module && mavenresolve.CompareVersions(l.Version, b.Version) < 0 {
				return fmt.Errorf("%s is below the toolchain's %s; run sngl tool android-libs", name, b.Version)
			}
		}
	}
	return nil
}

// mergeLibs is base with project's libraries: one of a module base has
// stands where base's did -- the lock raised its version -- and the rest
// follow.
func mergeLibs(base, project []androidtc.Lib) []androidtc.Lib {
	out := slices.Clone(base)
	for _, p := range project {
		i := slices.IndexFunc(out, func(l androidtc.Lib) bool { return l.Group == p.Group && l.Module == p.Module })
		if i >= 0 {
			out[i] = p
			continue
		}
		out = append(out, p)
	}
	return out
}
