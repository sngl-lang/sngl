package android

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/androidtc"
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
	return libs, nil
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
