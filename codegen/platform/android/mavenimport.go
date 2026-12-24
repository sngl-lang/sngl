package android

import (
	"archive/zip"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenpkg"
	"duckfam.us/sngl/internal/androidtc/mavenresolve"
	"duckfam.us/sngl/internal/buildhost"
	"duckfam.us/sngl/internal/gencache"
	"duckfam.us/sngl/internal/interp"
	"duckfam.us/sngl/ir"
)

// The maven: scheme (lib/x/scheme/maven) is SNGL; resolving a Maven graph
// and reading an AAR is not. Its handler hands the import's path here, which
// resolves the library's closure against the default toolchain's
// (mavenresolve), reads what each AAR's manifest declares (mavenpkg) and
// answers the SNGL holding both. It runs where the store has no package for
// the import, and what it answers is stored.
func init() {
	buildhost.RegisterIntrinsic("maven.generate", mavenGenerateIntrinsic)
	gencache.RegisterSetting(mavenSetting, mavenSettingValue)
}

// mavenSetting is what a maven: import's output records: the toolchain its
// closure was resolved under, since a library that toolchain has is left
// out and its BOM versions the rest. A handler sees one import and no
// target, so it is the default combo, whichever one a build is built with;
// the build selects versions against its own.
const mavenSetting = "android.maven"

// mavenSettingValue is the form of the package written
// (mavenpkg.SourceForm), so one an older emitter stored is generated again
// rather than served and refused, then the default combo's name, its BOM and
// a digest of its libraries.
var mavenSettingValue = sync.OnceValue(func() string {
	combo := Config{}.withDefaults().combo()
	_, bom := combo.LibraryRoots()
	h := sha256.New()
	for _, l := range combo.Libs() {
		fmt.Fprintf(h, "%s:%s:%s %s\n", l.Group, l.Module, l.Version, l.SHA256)
	}
	return "form " + mavenpkg.SourceForm + " " + combo.Name + " " + bom + " " + hex.EncodeToString(h.Sum(nil))
})

// MavenRecords, when set, answers the network a maven: import asks, as
// KotlincRecords answers kotlinc: a test harness sets it, so CI replays what
// a run with a network recorded.
var MavenRecords ToolRecords

// mavenURI is what a maven: import's path says.
type mavenURI struct {
	Coord string // group:artifact:version
	JVM   bool   // ?jvm=true: the root's node asks for the JVM tools
	Hash  string // #<sha256> of the package's text, "" for none
}

// parseMavenURI reads "group:artifact:version[?jvm=true|false][#<sha256>]".
func parseMavenURI(uri string) (mavenURI, error) {
	fail := func(format string, args ...any) (mavenURI, error) {
		return mavenURI{}, fmt.Errorf("maven:%s: %s", uri, fmt.Sprintf(format, args...))
	}
	var u mavenURI
	rest, hash, pinned := strings.Cut(uri, "#")
	coord, query, _ := strings.Cut(rest, "?")
	parts := strings.Split(coord, ":")
	if len(parts) != 3 || !ir.IsMavenCoord(coord) {
		return fail("a coordinate is group:artifact:version")
	}
	// Each part is where the files are fetched from and kept, so none may be
	// a path: the check the build holds android.library to (selectLibraries).
	for i, what := range []string{"a group", "an artifact", "a version"} {
		if !libPart.MatchString(parts[i]) {
			return fail("%q is not %s", parts[i], what)
		}
	}
	u.Coord = coord
	if query != "" {
		for param := range strings.SplitSeq(query, "&") {
			name, value, _ := strings.Cut(param, "=")
			if name != "jvm" {
				return fail("unknown parameter %q; jvm is the only one", name)
			}
			switch value {
			case "true":
				u.JVM = true
			case "false":
				u.JVM = false
			default:
				return fail("jvm is true or false")
			}
		}
	}
	if pinned {
		// As mavenpkg.Pin writes one: a hash compared as text has one
		// spelling.
		if len(hash) != 64 || strings.Trim(hash, "0123456789abcdef") != "" {
			return fail("%q is not a SHA-256", hash)
		}
		u.Hash = hash
	}
	return u, nil
}

// unpinned is the uri without its hash, with a parameter only where it says
// something: what names the package, whatever pins it.
func (u mavenURI) unpinned() string {
	if u.JVM {
		return u.Coord + "?jvm=true"
	}
	return u.Coord
}

// mavenResult is the package a maven: import resolves to.
type mavenResult struct {
	Source string
	// Notes are what the import says: what a manifest holds that was left
	// out.
	Notes []string
	// Hash pins Source (mavenpkg.Pin): what it declares, not its text.
	Hash string
}

// mavenPackage is the package for u: resolve's libraries as android.library
// nodes, the root's first, and what the manifest of each AAR among them
// declares. resolve answers what the coordinate adds to the toolchain's
// libraries and the whole graph, and fetch the file of one; they are the
// network. Any failure is the import's and nothing is returned: a closure is
// whole or it is not a package.
func mavenPackage(u mavenURI,
	resolve func(coord string) (add, all []androidtc.Lib, err error),
	fetch func(lib androidtc.Lib) (path string, err error)) (mavenResult, error) {
	fail := func(err error) (mavenResult, error) {
		return mavenResult{}, fmt.Errorf("maven:%s: nothing is stored for it and it cannot be resolved: %v", u.unpinned(), err)
	}
	add, all, err := resolve(u.Coord)
	if err != nil {
		return fail(err)
	}
	// By coordinate, whatever order the graph was walked in: the notes
	// follow it, and the text is the hash.
	add = slices.Clone(add)
	slices.SortFunc(add, func(a, b androidtc.Lib) int { return cmp.Compare(libCoord(a), libCoord(b)) })

	pkg := mavenpkg.Package{
		By:        "the maven: scheme from " + u.unpinned(),
		Component: "library",
		Doc:       u.Coord + " and what it depends on.",
		Root:      u.Coord,
	}
	var notes []string
	parts := strings.Split(u.Coord, ":")
	isRoot := func(l androidtc.Lib) bool { return l.Group == parts[0] && l.Module == parts[1] }
	switch {
	case !slices.ContainsFunc(all, isRoot):
		// It publishes no file of its own -- a multiplatform library's
		// root -- and a Gradle build still names it.
		pkg.Libs = append(pkg.Libs, mavenpkg.Lib{Coord: u.Coord, SHA256: ir.NoLibraryFile, JVM: u.JVM})
	case !slices.ContainsFunc(add, isRoot) && u.JVM:
		notes = append(notes, u.Coord+": left out jvm=true: the toolchain has the library, so the import has no node of it to say so")
	}
	for _, l := range add {
		coord := libCoord(l)
		root := isRoot(l)
		if root {
			// The graph may have taken a higher version than the import
			// names; the node is the one built with.
			pkg.Root = coord
		}
		pkg.Libs = append(pkg.Libs, mavenpkg.Lib{Coord: coord, SHA256: l.SHA256, JVM: root && u.JVM})
		if filepath.Ext(l.File) != ".aar" {
			continue
		}
		path, err := fetch(l)
		if err != nil {
			return fail(fmt.Errorf("%s: %w", coord, err))
		}
		manifest, err := aarManifest(path)
		if err != nil {
			return fail(fmt.Errorf("%s: %w", coord, err))
		}
		elements, left, err := mavenpkg.Read(manifest, coord)
		if err != nil {
			return fail(err)
		}
		pkg.Elements = append(pkg.Elements, elements...)
		notes = append(notes, left...)
	}
	src, err := pkg.Source()
	if err != nil {
		return fail(err)
	}
	pin, err := mavenpkg.Pin(src)
	if err != nil {
		return fail(err)
	}
	return mavenResult{Source: src, Notes: notes, Hash: pin}, nil
}

func libCoord(l androidtc.Lib) string { return l.Group + ":" + l.Module + ":" + l.Version }

// aarManifest is the AndroidManifest.xml of the AAR at path.
func aarManifest(path string) ([]byte, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return fs.ReadFile(r, "AndroidManifest.xml")
}

// mavenNetwork holds one import at a time to the resolver, which remembers
// what it read in the process without a lock.
var mavenNetwork sync.Mutex

// mavenResolver and mavenFetcher are the network an import asks; a test
// swaps them for a fake repository's.
var (
	mavenResolver = resolveMaven
	mavenFetcher  = fetchMaven
)

// resolveMaven is what coord adds to the default toolchain's libraries, and
// the whole graph. Each file it reads is kept under the user's cache.
func resolveMaven(coord string) (add, all []androidtc.Lib, err error) {
	mavenresolve.CacheDir = mavenresolve.UserCacheDir()
	return mavenresolve.ResolveProject(Config{}.withDefaults().combo(), []string{coord})
}

// fetchMaven is lib's file where a gradle-free build looks for it, fetched
// and checked against its hash where it is not there: the build that follows
// the import downloads nothing the import already read.
func fetchMaven(lib androidtc.Lib) (string, error) {
	dir := filepath.Join(toolchainCacheDir(), "maven-libs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path, err := locateLib(lib, dir)
	if err != nil || lib.SHA256 == "" || lib.SHA256 == ir.NoLibraryFile {
		return path, err
	}
	// A file already there is used as found -- kept by an earlier build, cut
	// short, or put there by anyone -- and what is read of it is taken as the
	// library's: held to its hash, and fetched again where it is not.
	if err := checkSum(path, lib.SHA256); err != nil {
		if !errors.Is(err, errChecksum) {
			return "", err
		}
		// Another process may have removed it first.
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		return locateLib(lib, dir)
	}
	return path, nil
}

// mavenAnswer is what a record of an import holds.
type mavenAnswer struct {
	Source string
	Notes  []string `json:",omitempty"`
}

// answerMaven is the package for u, from MavenRecords where a harness set
// it and from the network otherwise.
func answerMaven(u mavenURI) (mavenResult, error) {
	run := func() (mavenResult, error) {
		mavenNetwork.Lock()
		defer mavenNetwork.Unlock()
		return mavenPackage(u, mavenResolver, mavenFetcher)
	}
	if MavenRecords == nil {
		return run()
	}
	// What a record is of: the import, and the toolchain it resolved under.
	dir, release, err := codegen.WorkDir("maven")
	if err != nil {
		return mavenResult{}, err
	}
	defer release()
	if err := os.WriteFile(filepath.Join(dir, "import"), []byte(u.unpinned()+"\n"), 0o644); err != nil {
		return mavenResult{}, err
	}
	out, err := MavenRecords.AnswerTool("maven", dir, []string{mavenSettingValue()}, func() (string, error) {
		res, err := run()
		if err != nil {
			return "", err
		}
		out, err := json.Marshal(mavenAnswer{Source: res.Source, Notes: res.Notes})
		return string(out), err
	})
	if err != nil {
		// A run's own failure names the import already; a record's -- none
		// of this import, one of another -- does not.
		if prefix := "maven:" + u.unpinned() + ": "; !strings.HasPrefix(err.Error(), prefix) {
			err = fmt.Errorf("%s%w", prefix, err)
		}
		return mavenResult{}, err
	}
	var a mavenAnswer
	if err := json.Unmarshal([]byte(out), &a); err != nil {
		return mavenResult{}, fmt.Errorf("maven:%s: the record of it: %w", u.unpinned(), err)
	}
	pin, err := mavenpkg.Pin(a.Source)
	if err != nil {
		return mavenResult{}, fmt.Errorf("maven:%s: the record of it: %w", u.unpinned(), err)
	}
	return mavenResult{Source: a.Source, Notes: a.Notes, Hash: pin}, nil
}

// pinnedMaven is the package for u, held to u's hash. It compares after
// generating, so a record or a store replay is held to the pin as a fresh
// resolve is; the record's inputs stay the unpinned uri. An import with no
// hash says what to write.
func pinnedMaven(u mavenURI) (mavenResult, error) {
	res, err := answerMaven(u)
	if err != nil {
		return mavenResult{}, err
	}
	switch {
	case u.Hash == "":
		res.Notes = append(slices.Clone(res.Notes),
			fmt.Sprintf("is not pinned: write #%s after it, or run sngl pkg update", res.Hash))
	case u.Hash != res.Hash:
		return mavenResult{}, fmt.Errorf("resolves to %s, and the import pins %s: a library under it moved, a repository served other bytes, or this sngl resolves it under another toolchain than the pin was written under (android.maven is %s); sngl pkg update writes the new hash",
			res.Hash, u.Hash, mavenSettingValue())
	}
	return res, nil
}

// MavenPin is importPath, "maven:group:artifact:version[?jvm=true]" with or
// without a hash, ending in the hash of what it resolves to now: what
// sngl pkg update writes after an import.
func MavenPin(importPath string) (pinned string, err error) {
	uri, ok := strings.CutPrefix(importPath, "maven:")
	if !ok {
		return "", fmt.Errorf("%s: not a maven: import", importPath)
	}
	u, err := parseMavenURI(uri)
	if err != nil {
		return "", err
	}
	// The hash is of the package, whatever the import pinned before.
	u.Hash = ""
	res, err := answerMaven(u)
	if err != nil {
		return "", err
	}
	base, _, _ := strings.Cut(importPath, "#")
	return base + "#" + res.Hash, nil
}

// mavenGenerateIntrinsic answers maven.generate(uri): a `maven.Package`
// holding the file to write, its source and the notes the import gives. The
// path is read first, so a malformed one asks no record and no network.
func mavenGenerateIntrinsic(rec *buildhost.Recorder, call *ir.Call, args []any) (any, error) {
	uri, _ := args[0].(string)
	def, ret, err := buildhost.ReturnStruct(call, "maven.generate")
	if err != nil {
		return nil, err
	}
	u, err := parseMavenURI(uri)
	if err != nil {
		return nil, err
	}
	res, err := pinnedMaven(u)
	if err != nil {
		return nil, err
	}
	if setting, err := gencache.Setting(mavenSetting); err == nil && rec != nil {
		rec.Add(setting)
	}
	notes := make([]any, len(res.Notes))
	for i, n := range res.Notes {
		notes[i] = n
	}
	pkg := interp.NewStruct(def, ret)
	pkg.Set("file", "library.sngl")
	pkg.Set("source", res.Source)
	pkg.Set("notes", notes)
	return pkg, nil
}
