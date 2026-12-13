// Package mavenresolve resolves the closure of a set of Maven libraries the
// way Gradle resolves it for an Android app: through each module's Gradle
// module metadata where it publishes one, taking its Android runtime variant
// (or the JVM one) and following a Kotlin multiplatform root to the module
// that variant is available at; through the POM where it does not; counting a
// BOM's versions and every module's dependency constraints; and taking the
// highest version a module is asked for. The Kotlin standard library is left
// out: the kotlinc distribution carries it.
//
// It talks to the repositories in Repos, so it is run where a result is kept:
// by hand, by resolvelibs when a combo changes and by a `maven:` import whose
// package the store does not hold (codegen/platform/android/mavenimport.go),
// which stores what it resolved. A build never runs it, and a test that would
// is answered from a record.
package mavenresolve

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"duckfam.us/sngl/internal/androidtc"
)

// CacheDir is where a file fetched from a repository is kept, by the
// repository's place in Repos and the file's path, and read from the next
// time it is asked for: a release never changes. Empty keeps nothing.
var CacheDir string

// UserCacheDir is the CacheDir a command sets: one under the user's cache
// directory, or "" where there is none.
func UserCacheDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "sngl", "maven")
}

// Repos are the repositories a module is looked for in, in order.
var Repos = []string{
	"https://dl.google.com/dl/android/maven2/",
	"https://repo1.maven.org/maven2/",
}

// Overlay is what all has that base does not have as it is: a library base
// lacks, and one all has at another version, which then stands in for
// base's. roots are the coordinates the caller asked for beside base's.
//
// A version only moves within its major: a library of base's that all has at
// another major, and a root that resolved to another major than it was asked
// at, are errors naming both. Gradle would take the higher and say nothing,
// and an app built against 1.x would run against 2.x.
func Overlay(base, all []androidtc.Lib, roots []string) ([]androidtc.Lib, error) {
	have := map[coord]string{}
	for _, l := range base {
		have[coord{l.Group, l.Module}] = l.Version
	}
	asked := map[coord]string{}
	for _, r := range roots {
		g, m, v := split3(r)
		asked[coord{g, m}] = v
	}
	var out []androidtc.Lib
	for _, l := range all {
		c := coord{l.Group, l.Module}
		if v, ok := asked[c]; ok && v != "" && Major(v) != Major(l.Version) {
			return nil, fmt.Errorf("%s asks for %s and resolves to %s: a different major version", c, v, l.Version)
		}
		v, ok := have[c]
		switch {
		case !ok:
			out = append(out, l)
		case v != l.Version:
			if Major(v) != Major(l.Version) && !StandIn(l.Version) {
				return nil, fmt.Errorf("%s is %s in the toolchain and %s with the project's libraries: a different major version", c, v, l.Version)
			}
			out = append(out, l)
		}
	}
	return out, nil
}

// StandIn reports whether version is one a library publishes to take
// another's place rather than to succeed it: guava's
// listenablefuture:9999.0-empty-to-avoid-conflict-with-guava, an empty jar
// numbered past every release so that a graph holding guava, which has the
// class itself, resolves the standalone library to nothing. Its number is no
// major version, and the move to it is the one its publisher means.
func StandIn(version string) bool {
	return strings.Contains(version, "empty-to-avoid-conflict")
}

// Major is the part of a version before its first dot.
func Major(version string) string {
	major, _, _ := strings.Cut(version, ".")
	return major
}

// ResolveProject is what coords add to combo c's libraries: the combo's roots
// and coords resolved as one graph under the combo's BOM, less what the
// combo's own table already has at the same version (Overlay). all is the
// whole graph's libraries, the combo's among them: a coordinate with no
// library there publishes no file of its own.
func ResolveProject(c androidtc.Combo, coords []string) (add, all []androidtc.Lib, err error) {
	roots, bom := c.LibraryRoots()
	all, err = resolve(append(roots, coords...), bom, true)
	if err != nil {
		return nil, nil, err
	}
	add, err = Overlay(c.Libs(), all, coords)
	return add, all, err
}

// coord is a module without its version.
type coord struct{ group, module string }

func (c coord) String() string { return c.group + ":" + c.module }

// provided is what the build has without a download.
func provided(c coord) bool {
	return c.group == "org.jetbrains.kotlin" && strings.HasPrefix(c.module, "kotlin-stdlib")
}

// meta is what one version of a module says: what it depends on, what it
// constrains, the module its Android variant is available at, and its file.
type meta struct {
	deps        []req
	constraints []req
	redirect    *req
	file        string // name beside the module, "" for none
	url         string
	sha256      string
}

type req struct {
	coord
	version string
}

// Resolve is the closure of roots, each group:module[:version], with bom
// versioning the ones that name none.
func Resolve(roots []string, bom string) ([]androidtc.Lib, error) {
	return resolve(roots, bom, false)
}

// resolve is Resolve, and with withinMajor refuses a module asked for across
// a major version by any two of the graph, naming both versions: the rule
// Overlay holds a project's libraries to against the toolchain's, held
// between themselves.
func resolve(roots []string, bom string, withinMajor bool) ([]androidtc.Lib, error) {
	bomVersions := map[coord]string{}
	if bom != "" {
		g, m, v := split3(bom)
		managed, err := pomManaged(g, m, v)
		if err != nil {
			return nil, fmt.Errorf("BOM %s: %w", bom, err)
		}
		bomVersions = managed
	}
	var rootReqs []req
	for _, r := range roots {
		g, m, v := split3(r)
		rq := req{coord{g, m}, v}
		if rq.version == "" {
			rq.version = bomVersions[rq.coord]
			if rq.version == "" {
				return nil, fmt.Errorf("root %s has no version and the BOM names none", r)
			}
		}
		rootReqs = append(rootReqs, rq)
	}

	selected := map[coord]string{}
	for {
		asked := map[coord][]string{}
		for c, v := range bomVersions {
			asked[c] = append(asked[c], v)
		}
		seen := map[coord]bool{}
		queue := append([]req(nil), rootReqs...)
		for _, r := range rootReqs {
			asked[r.coord] = append(asked[r.coord], r.version)
		}
		for len(queue) > 0 {
			r := queue[0]
			queue = queue[1:]
			if seen[r.coord] || provided(r.coord) {
				continue
			}
			seen[r.coord] = true
			v := selected[r.coord]
			if v == "" {
				v = r.version
			}
			m, err := fetchMeta(r.group, r.module, v)
			if err != nil {
				return nil, fmt.Errorf("%s:%s: %w", r.coord, v, err)
			}
			for _, d := range m.constraints {
				asked[d.coord] = append(asked[d.coord], d.version)
			}
			next := m.deps
			if m.redirect != nil {
				next = append(next, *m.redirect)
			}
			for _, d := range next {
				asked[d.coord] = append(asked[d.coord], d.version)
				queue = append(queue, d)
			}
		}
		changed := false
		for c := range seen {
			best := selected[c]
			for _, v := range asked[c] {
				if best == "" || CompareVersions(v, best) > 0 {
					best = v
				}
			}
			if best != selected[c] {
				selected[c] = best
				changed = true
			}
		}
		if !changed {
			if withinMajor {
				if err := sameMajors(seen, asked, selected); err != nil {
					return nil, err
				}
			}
			var libs []androidtc.Lib
			for c := range seen {
				m, err := fetchMeta(c.group, c.module, selected[c])
				if err != nil {
					return nil, err
				}
				if m.file == "" {
					continue
				}
				libs = append(libs, androidtc.Lib{
					Group: c.group, Module: c.module, Version: selected[c],
					File: m.file, URL: m.url, SHA256: m.sha256,
				})
			}
			sort.Slice(libs, func(i, j int) bool {
				if libs[i].Group != libs[j].Group {
					return libs[i].Group < libs[j].Group
				}
				return libs[i].Module < libs[j].Module
			})
			return libs, nil
		}
	}
}

// sameMajors is an error naming the first module, by coordinate, that was
// asked for at a major version other than the one selected.
func sameMajors(seen map[coord]bool, asked map[coord][]string, selected map[coord]string) error {
	var cs []coord
	for c := range seen {
		cs = append(cs, c)
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].String() < cs[j].String() })
	for _, c := range cs {
		sel := selected[c]
		if StandIn(sel) {
			continue
		}
		for _, v := range asked[c] {
			if v != "" && Major(v) != Major(sel) {
				return fmt.Errorf("%s is asked for at %s and at %s: a different major version", c, v, sel)
			}
		}
	}
	return nil
}

var metaCache = map[string]*meta{}

// failure is a module that did not resolve, and when.
type failure struct {
	err error
	at  time.Time
}

// metaFailed is each module, by coordinate, that did not resolve, and
// failedFor how long that is taken as the answer without asking again. A
// maven: import is checked again on every edit of the file holding it, and a
// version half typed is asked for at every one; but a network comes back and
// a release is published, so a failure is not kept as a release is.
var (
	metaFailed = map[string]failure{}
	failedFor  = time.Minute
)

// Forget drops what this process has read of every module, and which did
// not resolve. A release never changes, so nothing but a test that serves
// another repository under the same coordinates needs it.
func Forget() {
	metaCache = map[string]*meta{}
	metaFailed = map[string]failure{}
}

// coordPart is a group, a module or a version, and a file's name beside its
// module: each is part of the path a file is fetched from and kept at, so
// none may be a path of its own.
var coordPart = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]*$`)

// checkCoord is an error where a part of group:module:version is no part of
// a coordinate (coordPart), which the caller names. Every module is held to
// it before a path is made of it: a root, and each one fetched metadata
// names.
func checkCoord(group, module, version string) error {
	for i, p := range [...]string{group, module, version} {
		if !coordPart.MatchString(p) {
			return fmt.Errorf("%q is not a %s", p, [...]string{"group", "module", "version"}[i])
		}
	}
	return nil
}

func fetchMeta(group, module, version string) (*meta, error) {
	if err := checkCoord(group, module, version); err != nil {
		return nil, err
	}
	key := group + ":" + module + ":" + version
	if m, ok := metaCache[key]; ok {
		return m, nil
	}
	if f, ok := metaFailed[key]; ok {
		if time.Since(f.at) < failedFor {
			return nil, f.err
		}
		delete(metaFailed, key)
	}
	base := strings.ReplaceAll(group, ".", "/") + "/" + module + "/" + version + "/"
	stem := module + "-" + version
	var m *meta
	data, repo, err := get(base + stem + ".module")
	if err == nil {
		m, err = fromModule(data, repo+base)
	} else if errors.Is(err, errNotFound) {
		m, err = fromPOM(group, module, version)
	}
	if err != nil {
		metaFailed[key] = failure{err: err, at: time.Now()}
		return nil, err
	}
	metaCache[key] = m
	return m, nil
}

// moduleFile is the subset of Gradle module metadata this reads.
type moduleFile struct {
	Variants []struct {
		Name        string             `json:"name"`
		Attributes  map[string]any     `json:"attributes"`
		AvailableAt *availableAt       `json:"available-at"`
		Deps        []moduleDependency `json:"dependencies"`
		Constraints []moduleDependency `json:"dependencyConstraints"`
		Files       []struct {
			Name   string `json:"name"`
			URL    string `json:"url"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	} `json:"variants"`
}

type moduleDependency struct {
	Group      string         `json:"group"`
	Module     string         `json:"module"`
	URL        string         `json:"url"`
	Attributes map[string]any `json:"attributes"`
	Version    struct {
		Requires string `json:"requires"`
		Strictly string `json:"strictly"`
		Prefers  string `json:"prefers"`
	} `json:"version"`
}

func (d moduleDependency) req() req {
	v := d.Version.Strictly
	if v == "" {
		v = d.Version.Requires
	}
	if v == "" {
		v = d.Version.Prefers
	}
	return req{coord{d.Group, d.Module}, v}
}

// fromModule picks the runtime variant an Android app's build takes: the
// androidJvm one where there is one, else the JVM one.
func fromModule(data []byte, dir string) (*meta, error) {
	var mf moduleFile
	if err := json.Unmarshal(data, &mf); err != nil {
		return nil, err
	}
	best, bestRank := -1, 0
	for i, v := range mf.Variants {
		a := v.Attributes
		if a["org.gradle.usage"] != "java-runtime" || a["org.gradle.category"] != "library" {
			continue
		}
		if a["org.gradle.jvm.environment"] == "non-jvm" {
			continue
		}
		rank := 1
		switch a["org.jetbrains.kotlin.platform.type"] {
		case "androidJvm":
			rank = 3
		case "jvm", nil:
			rank = 2
			if a["org.gradle.jvm.environment"] == "android" {
				rank = 3
			}
		default:
			continue
		}
		if rank > bestRank {
			best, bestRank = i, rank
		}
	}
	if best < 0 {
		return nil, fmt.Errorf("no runtime variant for an android app")
	}
	v := mf.Variants[best]
	m := &meta{}
	if v.AvailableAt != nil {
		a := v.AvailableAt
		m.redirect = &req{coord{a.Group, a.Module}, a.Version}
		return m, nil
	}
	for _, d := range v.Deps {
		// A platform (a BOM) is not a library: what it contributes is its
		// constraints, which Gradle applies to the graph as any other.
		if d.Attributes["org.gradle.category"] == "platform" {
			cs, err := platformConstraints(d.req())
			if err != nil {
				return nil, fmt.Errorf("platform %s: %w", d.req().coord, err)
			}
			m.constraints = append(m.constraints, cs...)
			continue
		}
		m.deps = append(m.deps, d.req())
	}
	for _, d := range v.Constraints {
		m.constraints = append(m.constraints, d.req())
	}
	for _, f := range v.Files {
		if strings.HasSuffix(f.Name, ".aar") || strings.HasSuffix(f.Name, ".jar") {
			// Both are a name beside the module, never a path elsewhere.
			if !coordPart.MatchString(f.Name) || !coordPart.MatchString(f.URL) {
				return nil, fmt.Errorf("file %q at %q is not a name beside the module", f.Name, f.URL)
			}
			m.file, m.url, m.sha256 = f.Name, dir+f.URL, f.SHA256
			// Metadata written by hand (guava's) names a file and no
			// checksum, and a file nothing pins is one a build cannot take.
			if m.sha256 == "" {
				sum, err := hashOf(m.url)
				if err != nil {
					return nil, err
				}
				m.sha256 = sum
			}
			break
		}
	}
	return m, nil
}

type pom struct {
	Packaging string `xml:"packaging"`
	Deps      []struct {
		Group    string `xml:"groupId"`
		Artifact string `xml:"artifactId"`
		Version  string `xml:"version"`
		Scope    string `xml:"scope"`
		Optional string `xml:"optional"`
		Type     string `xml:"type"`
	} `xml:"dependencies>dependency"`
	Managed []struct {
		Group    string `xml:"groupId"`
		Artifact string `xml:"artifactId"`
		Version  string `xml:"version"`
	} `xml:"dependencyManagement>dependencies>dependency"`
}

func readPOM(group, module, version string) (*pom, string, error) {
	if err := checkCoord(group, module, version); err != nil {
		return nil, "", err
	}
	base := strings.ReplaceAll(group, ".", "/") + "/" + module + "/" + version + "/"
	data, repo, err := get(base + module + "-" + version + ".pom")
	if err != nil {
		return nil, "", err
	}
	var p pom
	if err := xml.Unmarshal(data, &p); err != nil {
		return nil, "", err
	}
	return &p, repo + base, nil
}

func pomManaged(group, module, version string) (map[coord]string, error) {
	p, _, err := readPOM(group, module, version)
	if err != nil {
		return nil, err
	}
	out := map[coord]string{}
	for _, d := range p.Managed {
		out[coord{d.Group, d.Artifact}] = d.Version
	}
	return out, nil
}

func fromPOM(group, module, version string) (*meta, error) {
	p, dir, err := readPOM(group, module, version)
	if err != nil {
		return nil, err
	}
	m := &meta{}
	for _, d := range p.Deps {
		if d.Optional == "true" || (d.Scope != "" && d.Scope != "compile" && d.Scope != "runtime") {
			continue
		}
		if d.Version == "" || strings.Contains(d.Version, "${") {
			return nil, fmt.Errorf("dependency %s:%s names no version this reads", d.Group, d.Artifact)
		}
		m.deps = append(m.deps, req{coord{d.Group, d.Artifact}, strings.Trim(d.Version, "[]")})
	}
	ext := "jar"
	if p.Packaging == "aar" {
		ext = "aar"
	}
	if p.Packaging == "pom" {
		return m, nil
	}
	name := module + "-" + version + "." + ext
	sum, err := hashOf(dir + name)
	if err != nil {
		return nil, err
	}
	m.file, m.url, m.sha256 = name, dir+name, sum
	return m, nil
}

// hashOf is the SHA-256 of the file a repository serves at url.
func hashOf(url string) (string, error) {
	data, _, err := get(strings.TrimPrefix(url, repoOf(url)))
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:]), nil
}

// Fetch is the file of l, kept in CacheDir as every fetched file is, and an
// error where it is not the file l's SHA-256 names: a caller reads what the
// table pinned or nothing.
func Fetch(l androidtc.Lib) ([]byte, error) {
	repo := repoOf(l.URL)
	if repo == "" {
		return nil, fmt.Errorf("%s: no repository of Repos serves it", l.URL)
	}
	data, _, err := get(strings.TrimPrefix(l.URL, repo))
	if err != nil {
		return nil, err
	}
	s := sha256.Sum256(data)
	if got := hex.EncodeToString(s[:]); got != l.SHA256 {
		return nil, fmt.Errorf("%s: SHA-256 is %s, want %s", l.URL, got, l.SHA256)
	}
	return data, nil
}

func repoOf(url string) string {
	for _, r := range Repos {
		if strings.HasPrefix(url, r) {
			return r
		}
	}
	return ""
}

var errNotFound = errors.New("not found")

// retries is how often a request a repository refuses as one too many is
// made again, and retryWait how long the first wait is; each later one is
// twice the last.
const retries = 5

var retryWait = 2 * time.Second

// stall is how long a request may receive nothing -- no connection, no
// answer, no more of the body -- before it fails. It bounds silence and not
// the request, so a large file on a slow link still arrives.
var stall = 30 * time.Second

// get fetches path from the first repository that has it.
func get(path string) ([]byte, string, error) {
	for i, repo := range Repos {
		kept := ""
		if CacheDir != "" {
			kept = filepath.Join(CacheDir, strconv.Itoa(i), filepath.FromSlash(path))
			if data, err := os.ReadFile(kept); err == nil {
				return data, repo, nil
			}
		}
		var (
			resp *http.Response
			data []byte
			err  error
		)
		// Maven Central answers 429 partway through a closure; it means
		// later, not no.
		for try := 0; ; try++ {
			resp, data, err = fetch(repo + path)
			if err != nil {
				return nil, "", err
			}
			if resp.StatusCode != http.StatusTooManyRequests || try == retries {
				break
			}
			time.Sleep(retryWait << try)
		}
		if resp.StatusCode == http.StatusOK {
			if kept != "" {
				// Best effort: a file not kept is fetched again.
				keep(kept, data)
			}
			return data, repo, nil
		}
		if resp.StatusCode != http.StatusNotFound {
			return nil, "", fmt.Errorf("%s%s: HTTP %d", repo, path, resp.StatusCode)
		}
	}
	return nil, "", fmt.Errorf("%s: %w", path, errNotFound)
}

// keep writes data to path whole or not at all: a file kept is used as
// found ever after, so one cut short -- a process stopped, two resolving at
// once -- would fail every later resolve. Best effort.
func keep(path string, data []byte) {
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.part")
	if err != nil {
		return
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr != nil || cerr != nil || os.Rename(f.Name(), path) != nil {
		os.Remove(f.Name())
	}
}

// fetch asks for url and reads the whole answer, failing where nothing
// arrives for stall: before the answer, or partway through its body. A
// check runs this now, not only a tool run by hand, and a request with no
// bound on a network that accepts and says nothing never returned.
func fetch(url string) (*http.Response, []byte, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	silent := time.AfterFunc(stall, cancel)
	defer silent.Stop()
	fail := func(err error) (*http.Response, []byte, error) {
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("%s: nothing received for %s", url, stall)
		}
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, nil, err
	}
	// Maven Central answers Go's default User-Agent 429.
	req.Header.Set("User-Agent", "sngl")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	var data bytes.Buffer
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			silent.Reset(stall)
			data.Write(buf[:n])
		}
		if err == io.EOF {
			return resp, data.Bytes(), nil
		}
		if err != nil {
			return fail(err)
		}
	}
}

// compareVersions orders two Maven versions the way Gradle does for the
// versions these libraries publish: numerically by part, and a release after
// its alphas, betas and release candidates.
// CompareVersions orders two versions as Gradle does: negative where a is
// the lower.
func CompareVersions(a, b string) int {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y string
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if c := comparePart(x, y); c != 0 {
			return c
		}
	}
	return 0
}

func versionParts(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == '.' || r == '-' || r == '+' || r == '_' })
}

var qualifierRank = map[string]int{"dev": 0, "alpha": 1, "beta": 2, "rc": 3, "": 4}

func comparePart(x, y string) int {
	nx, ex := strconv.Atoi(x)
	ny, ey := strconv.Atoi(y)
	switch {
	case ex == nil && ey == nil:
		return cmpInt(nx, ny)
	case ex == nil && y == "":
		return cmpInt(nx, 0)
	case ey == nil && x == "":
		return cmpInt(0, ny)
	case ex == nil:
		return 1 // a number is newer than a qualifier
	case ey == nil:
		return -1
	}
	rx, okx := qualifierRank[strings.TrimRight(strings.ToLower(x), "0123456789")]
	ry, oky := qualifierRank[strings.TrimRight(strings.ToLower(y), "0123456789")]
	if okx && oky && rx != ry {
		return cmpInt(rx, ry)
	}
	return strings.Compare(x, y)
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// split3 splits group:module[:version].
func split3(s string) (group, module, version string) {
	parts := strings.SplitN(s, ":", 3)
	for len(parts) < 3 {
		parts = append(parts, "")
	}
	return parts[0], parts[1], parts[2]
}

type availableAt struct {
	Group   string `json:"group"`
	Module  string `json:"module"`
	Version string `json:"version"`
}

// platformConstraints are the versions a platform module (a BOM) sets: its
// platform variant's dependency constraints, or its POM's managed
// dependencies where it publishes no module metadata.
func platformConstraints(p req) ([]req, error) {
	base := strings.ReplaceAll(p.group, ".", "/") + "/" + p.module + "/" + p.version + "/"
	data, _, err := get(base + p.module + "-" + p.version + ".module")
	if errors.Is(err, errNotFound) {
		managed, err := pomManaged(p.group, p.module, p.version)
		if err != nil {
			return nil, err
		}
		var out []req
		for c, v := range managed {
			out = append(out, req{c, v})
		}
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var mf moduleFile
	if err := json.Unmarshal(data, &mf); err != nil {
		return nil, err
	}
	var out []req
	for _, v := range mf.Variants {
		if v.Attributes["org.gradle.category"] != "platform" || v.Attributes["org.gradle.usage"] != "java-runtime" {
			continue
		}
		for _, d := range v.Constraints {
			out = append(out, d.req())
		}
	}
	return out, nil
}
