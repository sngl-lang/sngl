package android

import (
	"cmp"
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

// reached is what a build's scaffold is told about the program: the facts
// its declarations carry, collected from the ones it reaches.
type reached struct {
	// Elements are what the manifest declares beside its activities: the
	// permissions it asks for, its services and the manifest declarations
	// reached, merged (manifestElements).
	Elements []ir.ManifestElement
	// Dependencies are the Maven libraries a Gradle build file names beside
	// the toolchain's, as group:artifact:version.
	Dependencies []string
	// Files are the resources, assets and native libraries reached.
	Files []appEntry
}

// wrote reports whether the program says some of the file at path.
func (r reached) wrote(path string) bool {
	return slices.ContainsFunc(r.Files, func(e appEntry) bool { return e.path == path })
}

// maxVersionCode is the highest version the store takes.
const maxVersionCode = 2100000000

// reachedFacts are the facts of a build of pkg under cfg, with
// extraPermissions asked for beside the ones the program reaches. The error
// is an ir.Declined: a manifest no one build can write.
func reachedFacts(pkg *ir.Package, cfg Config, extraPermissions ...string) (reached, error) {
	if cfg.VersionCode < 0 || cfg.VersionCode > maxVersionCode {
		return reached{}, ir.Decline("android", "versionCode is %d, and an app's is from 1 to %d", cfg.VersionCode, maxVersionCode)
	}
	els, err := manifestElements(pkg, cfg, extraPermissions...)
	if err != nil {
		return reached{}, err
	}
	files, err := reachedFiles(pkg)
	if err != nil {
		return reached{}, err
	}
	return reached{Elements: els, Dependencies: coordinates(pkg), Files: files}, nil
}

// coordinates are the coordinates of the android.library nodes pkg reaches,
// each once, sorted: what a Gradle project names, and resolves itself.
func coordinates(pkg *ir.Package) []string {
	var out []string
	for _, l := range pkg.Reached.Libraries {
		if !slices.Contains(out, l.Coord) {
			out = append(out, l.Coord)
		}
	}
	slices.Sort(out)
	return out
}

// checkLibraries declines what no build of pkg can read: a library node
// whose coordinate, hash or jvm is no constant, and a coordinate that is not
// one.
func checkLibraries(pkg *ir.Package) error {
	if pkg.Reached.UnreadLibrary {
		return ir.Decline("android", "android.library: the coordinate, the sha256 and jvm are constants the build reads where the node is written; write them out, or name a const that does")
	}
	for _, l := range pkg.Reached.Libraries {
		if !ir.IsMavenCoord(l.Coord) {
			return ir.Decline("android", "android.library(coord=%q): a coordinate is group:artifact:version", l.Coord)
		}
	}
	return nil
}

// libPart is a group, a module or a version: what a coordinate is written
// in, none of which is a path -- they are where the file is fetched from and
// kept.
var libPart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)

var libSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// selectLibraries is what the libraries a program declares add to base, the
// toolchain's own: of each module the highest version declared, under the
// hash written beside that version, where base has none as high. Resolving
// is choosing among what is written -- nothing is asked of a repository --
// so the one chosen has a hash, and one that does not is declined naming the
// import that writes it. A version moves only within its major, between two
// declared and against base, as mavenresolve.Overlay holds a resolve to.
func selectLibraries(base []androidtc.Lib, declared []ir.AndroidLibrary) ([]androidtc.Lib, error) {
	type key struct{ group, module string }
	chosen := map[key]androidtc.Lib{}
	for _, d := range declared {
		parts := strings.Split(d.Coord, ":")
		if len(parts) != 3 || !ir.IsMavenCoord(d.Coord) {
			return nil, fmt.Errorf("android.library(coord=%q): a coordinate is group:artifact:version", d.Coord)
		}
		for i, what := range []string{"group", "module", "version"} {
			if !libPart.MatchString(parts[i]) {
				return nil, fmt.Errorf("android.library(coord=%q): %q is not a %s", d.Coord, parts[i], what)
			}
		}
		if d.SHA256 == ir.NoLibraryFile {
			continue
		}
		if d.SHA256 != "" && !libSHA256.MatchString(d.SHA256) {
			return nil, fmt.Errorf("android.library(coord=%q): %q is not a SHA-256", d.Coord, d.SHA256)
		}
		k := key{parts[0], parts[1]}
		lib := androidtc.Lib{Group: parts[0], Module: parts[1], Version: parts[2], SHA256: d.SHA256}
		have, ok := chosen[k]
		if !ok {
			chosen[k] = lib
			continue
		}
		switch c := mavenresolve.CompareVersions(lib.Version, have.Version); {
		case c == 0 && lib.SHA256 != "" && have.SHA256 != "" && lib.SHA256 != have.SHA256:
			return nil, fmt.Errorf("android.library(coord=%q) is written with two different sha256", d.Coord)
		case c == 0:
			// One written with its hash answers for one written without.
			if have.SHA256 == "" {
				chosen[k] = lib
			}
		default:
			lo, hi := have, lib
			if c < 0 {
				lo, hi = lib, have
			}
			if mavenresolve.Major(lo.Version) != mavenresolve.Major(hi.Version) && !mavenresolve.StandIn(hi.Version) {
				return nil, fmt.Errorf("%s:%s is declared at %s and at %s: a different major version", k.group, k.module, lo.Version, hi.Version)
			}
			chosen[k] = hi
		}
	}
	var out []androidtc.Lib
	for k, lib := range chosen {
		i := slices.IndexFunc(base, func(b androidtc.Lib) bool { return b.Group == k.group && b.Module == k.module })
		if i >= 0 {
			b := base[i]
			if mavenresolve.CompareVersions(lib.Version, b.Version) <= 0 {
				continue
			}
			if mavenresolve.Major(lib.Version) != mavenresolve.Major(b.Version) && !mavenresolve.StandIn(lib.Version) {
				return nil, fmt.Errorf("%s:%s is %s in the toolchain and declared at %s: a different major version", k.group, k.module, b.Version, lib.Version)
			}
		}
		if lib.SHA256 == "" {
			return nil, fmt.Errorf("android.library(coord=%q) has no sha256: import the library with maven:, which writes it, or write beside the coordinate the SHA-256 of the .aar or .jar the repository serves for it", lib.Group+":"+lib.Module+":"+lib.Version)
		}
		out = append(out, lib)
	}
	slices.SortFunc(out, func(a, b androidtc.Lib) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Module, b.Module))
	})
	return out, nil
}

// projectLibsFile is where a gradle-free output carries the libraries its
// program declares beyond the toolchain's, as selectLibraries chose them: a
// build is handed the output and its options, not the program, so what the
// program wrote has to be in the output, as its manifest is.
const projectLibsFile = "sngl-libs.json"

// projectLib is one library in projectLibsFile: a coordinate and the hash of
// its file, which is all a program writes of it.
type projectLib struct {
	Group   string `json:"group"`
	Module  string `json:"module"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// emitProjectLibs writes projectLibsFile for the libraries the program
// declares, or nothing where it declares none.
func emitProjectLibs(sink codegen.Sink, cfg Config, declared []ir.AndroidLibrary) error {
	if len(declared) == 0 {
		return nil
	}
	libs, err := selectLibraries(cfg.combo().Libs(), declared)
	if err != nil {
		return ir.Decline("android", "%v", err)
	}
	if len(libs) == 0 {
		return nil
	}
	listed := make([]projectLib, len(libs))
	for i, l := range libs {
		listed[i] = projectLib{l.Group, l.Module, l.Version, l.SHA256}
	}
	data, err := json.MarshalIndent(listed, "", "  ")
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
// none where it carries no list. The output is a directory anyone may have
// written into since, so each is held to what emitProjectLibs writes.
func readProjectLibs(dir string) ([]androidtc.Lib, error) {
	data, err := os.ReadFile(filepath.Join(dir, projectLibsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var listed []projectLib
	if err := json.Unmarshal(data, &listed); err != nil {
		return nil, ir.Decline("android", "%s: %v", projectLibsFile, err)
	}
	var libs []androidtc.Lib
	for _, l := range listed {
		if !libPart.MatchString(l.Group) || !libPart.MatchString(l.Module) || !libPart.MatchString(l.Version) || !libSHA256.MatchString(l.SHA256) {
			return nil, ir.Decline("android", "%s: %s:%s:%s is not a library as a build writes one", projectLibsFile, l.Group, l.Module, l.Version)
		}
		libs = append(libs, androidtc.Lib{Group: l.Group, Module: l.Module, Version: l.Version, SHA256: l.SHA256})
	}
	return libs, nil
}

// projectToolsFile is where a gradle-free output says which tools build it,
// for the reason projectLibsFile is there: the libraries the program reaches
// that the native kotlinc cannot build against (android.library's jvm), whose
// build runs the JVM tools. It is its own file because it is said of a node
// and not of what selectLibraries chose: a lower version than the one built
// with says it, and so does a root that has no file. An output with none has
// no such file.
const projectToolsFile = "sngl-tools.json"

// projectTools is projectToolsFile: the coordinates that ask for the JVM
// tools.
type projectTools struct {
	JVM []string `json:"jvm"`
}

// jvmLibraries are the coordinates, of the libraries declared, that need the
// JVM tools, each once, sorted. Any one makes the build a JVM one.
func jvmLibraries(declared []ir.AndroidLibrary) []string {
	var out []string
	for _, d := range declared {
		if d.JVM && !slices.Contains(out, d.Coord) {
			out = append(out, d.Coord)
		}
	}
	slices.Sort(out)
	return out
}

func projectToolsJSON(jvm []string) []byte {
	data, _ := json.MarshalIndent(projectTools{JVM: jvm}, "", "  ")
	return append(data, '\n')
}

// emitProjectTools writes projectToolsFile where a library the program
// declares needs the JVM tools.
func emitProjectTools(sink codegen.Sink, declared []ir.AndroidLibrary) error {
	jvm := jvmLibraries(declared)
	if len(jvm) == 0 {
		return nil
	}
	data := projectToolsJSON(jvm)
	if err := writeOutputFile(sink, codegen.WriterFile(projectToolsFile, func(w io.Writer) { w.Write(data) })); err != nil {
		return err
	}
	codegen.MarkBoilerplate(sink, projectToolsFile)
	return nil
}

// readProjectTools reads the libraries a gradle-free output in dir says need
// the JVM tools, none where it has no such file, each held to what
// emitProjectTools writes as readProjectLibs holds a library.
func readProjectTools(dir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, projectToolsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var tools projectTools
	if err := json.Unmarshal(data, &tools); err != nil {
		return nil, ir.Decline("android", "%s: %v", projectToolsFile, err)
	}
	for _, coord := range tools.JVM {
		if !ir.IsMavenCoord(coord) {
			return nil, ir.Decline("android", "%s: %q is not a library as a build writes one", projectToolsFile, coord)
		}
	}
	return tools.JVM, nil
}

// mergeLibs is base with project's libraries: one of a module base has
// stands where base's did -- the program raised its version -- and the rest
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

// locateLib is the file of lib in dir, fetched where it is not there. One of
// the toolchain's names its file and where it is; one a program declared is
// a coordinate and a hash, and its file is the aar or the jar, in whichever
// repository has it, that the hash is of.
func locateLib(lib androidtc.Lib, dir string) (string, error) {
	// Named by module and version: several artifacts publish their file
	// under the same name (ui-release.aar).
	base := filepath.Join(dir, lib.Group+"."+lib.Module+"-"+lib.Version)
	if lib.URL != "" {
		dest := base + filepath.Ext(lib.File)
		if fileExists(dest) {
			return dest, nil
		}
		return dest, fetchLib(lib.URL, lib.SHA256, dest)
	}
	for _, ext := range []string{".aar", ".jar"} {
		if fileExists(base + ext) {
			return base + ext, nil
		}
	}
	path := strings.ReplaceAll(lib.Group, ".", "/") + "/" + lib.Module + "/" + lib.Version + "/" + lib.Module + "-" + lib.Version
	var mismatch, last error
	for _, ext := range []string{".aar", ".jar"} {
		for _, repo := range mavenresolve.Repos {
			err := fetchLib(repo+path+ext, lib.SHA256, base+ext)
			if err == nil {
				return base + ext, nil
			}
			if errors.Is(err, errChecksum) {
				mismatch = err
			}
			last = err
		}
	}
	if mismatch != nil {
		return "", mismatch
	}
	return "", last
}
