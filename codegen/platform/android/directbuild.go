package android

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/apksign"
	"duckfam.us/sngl/internal/jdk"
)

// directBuild compiles Kotlin sources to a signed debug APK without Gradle.
// Pipeline: aapt2 (resources) → kotlinc (with R.java) → d8 → APK assembly →
// align and sign (internal/apksign)
func directBuild(dir string, tc *toolchain, minSdk int) (string, error) {
	// Compose runs from API 21; apksign adds a v1 signature below 24, which
	// is what a device before Nougat reads.
	if minSdk < composeMinSdk {
		return "", fmt.Errorf("android build: minSdk %d is below %d, the lowest Compose runs on", minSdk, composeMinSdk)
	}
	// The manifest says which devices install the app, and minSdk which
	// ones the dex and the signature work on; a build given a different
	// level from the one it generated made an APK a device it admits could
	// not run.
	if declared, err := androidtc.ManifestMinSdk(filepath.Join(dir, "AndroidManifest.xml")); err == nil && declared != 0 && declared != minSdk {
		return "", fmt.Errorf("android build: the manifest declares minSdk %d, but the build is for %d", declared, minSdk)
	}

	// The debug key is part of what the APK is, so it exists before the
	// digest is taken.
	keyPath := filepath.Join(tc.CacheDir, "debug-key.pem")
	key, err := apksign.DebugKey(keyPath)
	if err != nil {
		return "", fmt.Errorf("debug signing key: %w", err)
	}
	outDir := filepath.Join(dir, "out")
	os.MkdirAll(outDir, 0o755)
	signedApk := filepath.Join(outDir, "app.apk")

	// Taken before the build writes into dir.
	digest, err := apkDigest(dir, tc, minSdk, keyPath)
	if err != nil {
		return "", err
	}
	cached := filepath.Join(tc.CacheDir, "apk", digest+".apk")
	if fileExists(cached) {
		fmt.Fprintln(os.Stderr, "sngl: unchanged since the last build, reusing its APK")
		now := time.Now()
		os.Chtimes(cached, now, now)
		if err := copyFile(cached, signedApk); err != nil {
			return "", err
		}
		return signedApk, nil
	}

	// Where kotlinc or d8 is still a JVM tool, point JAVA_HOME + PATH at a
	// version-compatible JDK so it runs on that -- never the ambient
	// (possibly too-new) JDK. With both native, and signing in Go, the build
	// runs no JVM.
	if tc.needsJDK() {
		home, reason := jdk.CompatibleHome(tc.jdkMin, tc.jdkMax)
		if reason != "" {
			return "", fmt.Errorf("android build: %s", reason)
		}
		os.Setenv("JAVA_HOME", home)
		jdkBin := filepath.Join(home, "bin")
		if !strings.Contains(os.Getenv("PATH"), jdkBin) {
			os.Setenv("PATH", jdkBin+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
	}

	// Step 1: Extract library resources from AARs and compile with aapt2.
	// This generates real R.java with correct resource IDs.
	fmt.Fprintln(os.Stderr, "sngl: processing resources...")
	libRes, err := extractLibraryResources(tc.libAARs, filepath.Join(outDir, "libres"))
	if err != nil {
		return "", fmt.Errorf("library resources: %w", err)
	}
	generateLibraryIds(tc, dir)

	manifest := filepath.Join(dir, "AndroidManifest.xml")
	baseApk := filepath.Join(outDir, "base.apk")
	rJavaDir := filepath.Join(outDir, "r-java")
	os.MkdirAll(rJavaDir, 0o755)

	resDir := filepath.Join(dir, "res")
	// Collect library package names for --extra-packages so aapt2 generates
	// R.java for each library (not just the app package).
	libPackages := collectLibraryPackages(tc)

	idsFile := filepath.Join(outDir, "resource-ids.txt")
	linkArgs := []string{"link",
		"-o", baseApk,
		"-I", tc.AndroidJar,
		"--manifest", manifest,
		"--auto-add-overlay",
		"--java", rJavaDir,
		"--emit-ids", idsFile,
	}
	if len(libPackages) > 0 {
		linkArgs = append(linkArgs, "--extra-packages", strings.Join(libPackages, ":"))
	}
	// The program's pictures and the i18n manifest, at the paths it reads.
	if assets := filepath.Join(dir, assetsDirFor(false)); dirExists(assets) {
		linkArgs = append(linkArgs, "-A", assets)
	}
	// Each library's resources are an overlay, and the program's own the
	// last of them, so what the program defines is what the APK holds.
	for _, d := range libRes {
		compiled := d + ".zip"
		if err := runTool("aapt2 compile", exec.Command(tc.Aapt2, "compile", "--dir", d, "-o", compiled)); err != nil {
			return "", err
		}
		linkArgs = append(linkArgs, "-R", compiled)
	}
	if dirExists(resDir) {
		compiledRes := filepath.Join(outDir, "compiled_res.zip")
		slog.Info("exec", "cmd", "aapt2 compile", "dir", resDir)
		if err := runTool("aapt2 compile", exec.Command(tc.Aapt2, "compile", "--dir", resDir, "-o", compiledRes)); err != nil {
			return "", err
		}
		linkArgs = append(linkArgs, "-R", compiledRes)
	}
	slog.Info("exec", "cmd", "aapt2 link")
	if err := runTool("aapt2 link", exec.Command(tc.Aapt2, linkArgs...)); err != nil {
		// If linking fails (broken cross-references from library styles),
		// remove versioned values dirs and retry with base values only.
		if dirExists(resDir) {
			entries, _ := os.ReadDir(resDir)
			for _, e := range entries {
				if e.IsDir() && strings.HasPrefix(e.Name(), "values-") {
					os.RemoveAll(filepath.Join(resDir, e.Name()))
				}
			}
			// Re-compile and re-link
			compiledRes := filepath.Join(outDir, "compiled_res.zip")
			os.Remove(compiledRes)
			os.Remove(baseApk)
			if err := runTool("aapt2 compile", exec.Command(tc.Aapt2, "compile", "--dir", resDir, "-o", compiledRes)); err != nil {
				return "", err
			}
			if err := runTool("aapt2 link", exec.Command(tc.Aapt2, linkArgs...)); err != nil {
				return "", err
			}
		} else {
			return "", err
		}
	}

	// Collect R.java files generated by aapt2
	var rJavaFiles []string
	filepath.Walk(rJavaDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(path, ".java") {
			rJavaFiles = append(rJavaFiles, path)
		}
		return nil
	})

	// Read the resource ID map from aapt2 and generate R.kt stubs with
	// the real resource IDs for all library packages.
	resourceIDs := readResourceIDs(idsFile)
	rKtDir := filepath.Join(dir, "_rkt")
	os.MkdirAll(rKtDir, 0o755)
	generateLibraryRKotlinWithIDs(tc, rKtDir, resourceIDs)

	// Step 2: Compile app Kotlin + R.kt stubs with Compose plugin
	fmt.Fprintln(os.Stderr, "sngl: compiling Kotlin...")
	classesDir := filepath.Join(outDir, "classes")
	os.MkdirAll(classesDir, 0o755)

	ktFiles, err := filepath.Glob(filepath.Join(dir, "*.kt"))
	if err != nil || len(ktFiles) == 0 {
		return "", fmt.Errorf("no .kt files found in %s", dir)
	}
	rKtFiles, _ := filepath.Glob(filepath.Join(rKtDir, "*.kt"))
	ktFiles = append(ktFiles, rKtFiles...)

	// A program that imports a Go package calls it through golib.aar, which
	// gomobile bound: its classes are compiled against and dexed with the
	// app's, and its native library ships in the APK.
	cp := tc.classpath()
	golibAAR := filepath.Join(dir, "golib.aar")
	var golibJar string
	if fileExists(golibAAR) {
		golibJar = filepath.Join(outDir, "golib-classes.jar")
		if err := extractClassesJar(golibAAR, golibJar); err != nil {
			return "", err
		}
		cp += string(os.PathListSeparator) + golibJar
	}
	kotlincArgs := []string{
		"-Xplugin=" + tc.ComposePlugin,
		"-Xplugin=" + tc.SerializationPlugin,
		"-cp", cp,
		"-d", classesDir,
		"-jvm-target", "17",
		"-no-reflect",
		"-no-stdlib",
	}
	kotlincArgs = append(kotlincArgs, tc.kotlincFlags...)
	kotlincArgs = append(kotlincArgs, ktFiles...)

	slog.Info("exec", "cmd", "kotlinc", "dir", dir)
	kotlinc := exec.Command(tc.Kotlinc, kotlincArgs...)
	kotlinc.Dir = dir
	if err := runTool("kotlinc", kotlinc); err != nil {
		return "", err
	}

	// Step 3: Convert to DEX with d8.
	// Library JARs are pre-dexed and cached so only app classes are processed
	// on each build. This cuts d8 time from ~60s to ~3s.
	fmt.Fprintln(os.Stderr, "sngl: converting to DEX...")
	dexDir := filepath.Join(outDir, "dex")
	os.MkdirAll(dexDir, 0o755)

	var classFiles []string
	filepath.Walk(classesDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && strings.HasSuffix(path, ".class") {
			classFiles = append(classFiles, path)
		}
		return nil
	})

	// Pre-dex library JARs (cached)
	// A dex is written for an API level, so the cache keeps one per minSdk.
	libDexDir := filepath.Join(tc.CacheDir, "lib-dex", tc.d8Key(), "api"+strconv.Itoa(minSdk))
	libDexes, err := preDexLibraries(tc, libDexDir, minSdk)
	if err != nil {
		return "", err
	}

	// Dex app classes only
	appDexDir := filepath.Join(outDir, "app-dex")
	os.MkdirAll(appDexDir, 0o755)

	appD8Args := []string{
		"--lib", tc.AndroidJar,
		"--output", appDexDir,
		"--min-api", strconv.Itoa(minSdk),
	}
	// The libraries' classes, not their dex: below API 24 d8 desugars a
	// default interface method into each class implementing it, and reads
	// the interface from the classpath to do so.
	appD8Args = append(appD8Args, libClasspath(tc, "")...)
	appD8Args = append(appD8Args, classFiles...)
	if golibJar != "" {
		appD8Args = append(appD8Args, golibJar)
	}

	if err := runD8(tc, appD8Args); err != nil {
		return "", err
	}

	// Merge all dex files into the output directory
	appDexFiles, _ := filepath.Glob(filepath.Join(appDexDir, "*.dex"))
	dexIndex := 0
	for _, df := range appDexFiles {
		dest := filepath.Join(dexDir, fmt.Sprintf("classes%s.dex", dexSuffix(dexIndex)))
		copyFile(df, dest)
		dexIndex++
	}
	for _, ld := range libDexes {
		ldFiles, _ := filepath.Glob(filepath.Join(ld, "*.dex"))
		for _, df := range ldFiles {
			dest := filepath.Join(dexDir, fmt.Sprintf("classes%s.dex", dexSuffix(dexIndex)))
			copyFile(df, dest)
			dexIndex++
		}
	}

	// Add DEX files to the APK (it's a zip)
	dexFiles, _ := filepath.Glob(filepath.Join(dexDir, "*.dex"))
	if len(dexFiles) == 0 {
		return "", fmt.Errorf("no DEX files produced")
	}

	entries := make([]zipEntry, 0, len(dexFiles))
	for _, df := range dexFiles {
		entries = append(entries, zipEntry{name: filepath.Base(df), path: df})
	}
	if golibJar != "" {
		libs, err := extractNativeLibs(golibAAR, filepath.Join(outDir, "golib-jni"))
		if err != nil {
			return "", err
		}
		entries = append(entries, libs...)
	}
	if err := addFilesToZip(baseApk, entries); err != nil {
		return "", fmt.Errorf("adding dex files to APK: %w", err)
	}

	// Step 4: Align and sign with the debug key.
	fmt.Fprintln(os.Stderr, "sngl: signing APK...")
	if err := apksign.SignFile(baseApk, signedApk, key, minSdk); err != nil {
		return "", err
	}
	storeAPK(cached, signedApk)
	return signedApk, nil
}

// apkCacheVersion changes when the build itself changes what an APK of the
// same inputs is.
const apkCacheVersion = "1"

// apkKeep is how many built APKs the cache keeps, the most recently used.
const apkKeep = 16

// apkDigest names what a gradle-free build of dir makes: every file the
// program generated, and everything the toolchain adds -- the tools, their
// flags, each library by its SHA-256, the API level and the signing key. An
// unchanged program rebuilt took 15s for pokedex, nearly all of it kotlinc
// and d8 redoing what they had done.
func apkDigest(dir string, tc *toolchain, minSdk int, keyPath string) (string, error) {
	h := sha256.New()
	field := func(s string) { fmt.Fprintf(h, "%d:%s\n", len(s), s) }
	field(apkCacheVersion)
	field(strconv.Itoa(minSdk))
	for _, p := range []string{tc.AndroidJar, tc.Aapt2, tc.Kotlinc, tc.D8, tc.ComposePlugin, tc.SerializationPlugin} {
		field(p)
		field(toolStamp(p))
	}
	for _, f := range tc.kotlincFlags {
		field(f)
	}
	for _, lib := range tc.cLibs {
		field(lib.SHA256)
	}
	for _, j := range tc.KotlinLibs {
		field(j)
		field(toolStamp(j))
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return "", err
	}
	field(string(keyPEM))
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if rel == "out" || rel == "_rkt" {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		field(filepath.ToSlash(rel))
		field(string(data))
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// storeAPK keeps a copy of apk at cached, and drops the least recently used
// beyond apkKeep. A failure only costs the next build its shortcut.
func storeAPK(cached, apk string) {
	dir := filepath.Dir(cached)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	err := writeFileAtomic(cached, func(f *os.File) error {
		src, err := os.Open(apk)
		if err != nil {
			return err
		}
		defer src.Close()
		_, err = io.Copy(f, src)
		return err
	})
	if err != nil {
		return
	}
	entries, _ := filepath.Glob(filepath.Join(dir, "*.apk"))
	if len(entries) <= apkKeep {
		return
	}
	sort.Slice(entries, func(i, j int) bool {
		a, _ := os.Stat(entries[i])
		b, _ := os.Stat(entries[j])
		return a != nil && b != nil && a.ModTime().After(b.ModTime())
	})
	for _, old := range entries[apkKeep:] {
		os.Remove(old)
	}
}

// collectLibraryPackages reads AndroidManifest.xml from each library AAR
// to get its package name. These are passed to aapt2 --extra-packages so
// R.java is generated for each library, not just the app.
func collectLibraryPackages(tc *toolchain) []string {
	aars := tc.libAARs

	seen := map[string]bool{}
	var packages []string
	for _, aarPath := range aars {
		pkg := readAARPackage(aarPath)
		if pkg != "" && !seen[pkg] {
			seen[pkg] = true
			packages = append(packages, pkg)
		}
	}
	return packages
}

func readAARPackage(aarPath string) string {
	r, err := zip.OpenReader(aarPath)
	if err != nil {
		return ""
	}
	defer r.Close()
	for _, f := range r.File {
		if f.Name == "AndroidManifest.xml" {
			rc, err := f.Open()
			if err != nil {
				return ""
			}
			data, _ := io.ReadAll(rc)
			rc.Close()
			s := string(data)
			if i := strings.Index(s, `package="`); i >= 0 {
				s = s[i+len(`package="`):]
				if before, _, ok := strings.Cut(s, `"`); ok {
					return before
				}
			}
		}
	}
	return ""
}

// generateLibraryIds reads R.txt from all library AARs and creates a
// values/lib_ids.xml declaring all id resources. This ensures aapt2 assigns
// real resource IDs for library id resources (like poolingcontainer tags).
func generateLibraryIds(tc *toolchain, dir string) {
	aars := tc.libAARs

	ids := map[string]bool{}
	for _, aarPath := range aars {
		_, entries := readRTxt(aarPath)
		for _, e := range entries {
			if e.rname == "id" && e.rtype == "int" {
				ids[e.name] = true
			}
		}
	}

	if len(ids) == 0 {
		return
	}

	resDir := filepath.Join(dir, "res", "values")
	os.MkdirAll(resDir, 0o755)

	var sb strings.Builder
	sb.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<resources>\n")
	for name := range ids {
		fmt.Fprintf(&sb, "    <item type=\"id\" name=\"%s\" />\n", name)
	}
	sb.WriteString("</resources>\n")
	os.WriteFile(filepath.Join(resDir, "lib_ids.xml"), []byte(sb.String()), 0o644)
}

// generateLibraryRKotlinWithIDs generates R.kt files for all library packages
// using real resource IDs from aapt2's --emit-ids output.
func generateLibraryRKotlinWithIDs(tc *toolchain, rKtDir string, resourceIDs map[string]int) {
	// Detect app package from resource IDs
	appPkg := ""
	for k := range resourceIDs {
		if before, _, ok := strings.Cut(k, ":"); ok {
			appPkg = before
			break
		}
	}

	// Build resource type→name→ID map from aapt2 output
	type resEntry struct {
		name string
		id   int
	}
	resTypes := map[string][]resEntry{} // e.g. "id" → [{name, id}, ...]
	for key, id := range resourceIDs {
		// key format: "test.sngl.app:type/name"
		_, after, ok := strings.Cut(key, ":")
		if !ok {
			continue
		}
		rest := after
		before, after, ok := strings.Cut(rest, "/")
		if !ok {
			continue
		}
		resType := before
		resName := after
		resTypes[resType] = append(resTypes[resType], resEntry{resName, id})
	}

	// Collect library packages that need R classes
	aars := tc.libAARs

	seen := map[string]bool{}
	for _, aarPath := range aars {
		pkg, entries := readRTxt(aarPath)
		if pkg == "" || len(entries) == 0 || seen[pkg] {
			continue
		}
		seen[pkg] = true

		// Group by resource type
		types := map[string][]rEntry{}
		for _, e := range entries {
			types[e.rname] = append(types[e.rname], e)
		}

		var sb strings.Builder
		fmt.Fprintf(&sb, "package %s\n\n", pkg)
		sb.WriteString("object R {\n")
		for typeName, typeEntries := range types {
			fmt.Fprintf(&sb, "    object %s {\n", typeName)
			for _, e := range typeEntries {
				// Look up real ID from aapt2 output
				key := appPkg + ":" + e.rname + "/" + e.name
				id := resourceIDs[key]
				if e.rtype == "int[]" {
					fmt.Fprintf(&sb, "        @JvmField val %s: IntArray = intArrayOf()\n", e.name)
				} else {
					fmt.Fprintf(&sb, "        @JvmField var %s: Int = 0x%08x\n", e.name, id)
				}
			}
			sb.WriteString("    }\n")
		}
		sb.WriteString("}\n")

		filename := strings.ReplaceAll(pkg, ".", "_") + "_R.kt"
		os.WriteFile(filepath.Join(rKtDir, filename), []byte(sb.String()), 0o644)
	}

	if appPkg == "" || seen[appPkg] {
		return
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "package %s\n\n", appPkg)
	sb.WriteString("object R {\n")
	for _, typeName := range slices.Sorted(maps.Keys(resTypes)) {
		entries := resTypes[typeName]
		slices.SortFunc(entries, func(a, b resEntry) int { return strings.Compare(a.name, b.name) })
		fmt.Fprintf(&sb, "    object %s {\n", typeName)
		for _, e := range entries {
			fmt.Fprintf(&sb, "        const val %s: Int = 0x%08x\n", strings.ReplaceAll(e.name, ".", "_"), e.id)
		}
		sb.WriteString("    }\n")
	}
	sb.WriteString("}\n")
	os.WriteFile(filepath.Join(rKtDir, strings.ReplaceAll(appPkg, ".", "_")+"_R.kt"), []byte(sb.String()), 0o644)
}

// readResourceIDs parses the --emit-ids output from aapt2 link.
// Format: "test.sngl.app:id/is_pooling_container_tag = 0x7f020001"
func readResourceIDs(path string) map[string]int {
	ids := map[string]int{}
	data, err := os.ReadFile(path)
	if err != nil {
		return ids
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		// Format: "pkg:type/name = 0xHHHHHHHH"
		parts := strings.SplitN(line, " = ", 2)
		if len(parts) != 2 {
			continue
		}
		var id int
		fmt.Sscanf(parts[1], "0x%x", &id)
		if id != 0 {
			ids[parts[0]] = id
		}
	}
	return ids
}

// extractLibraryResources writes each library AAR's res/ to a directory of
// its own under into, in the order of aars, and returns those directories:
// one per library that has resources. Each is compiled alone and linked as
// an overlay, as Gradle merges them: two libraries that define one resource
// (androidx.media and media3-session share their notification styles) are
// then the later over the earlier, where one table holding both is a
// definition aapt2 refuses, and a library's layouts and drawables are in
// the APK for its views to inflate.
func extractLibraryResources(aars []string, into string) ([]string, error) {
	if err := os.RemoveAll(into); err != nil {
		return nil, err
	}
	var dirs []string
	for i, aarPath := range aars {
		r, err := zip.OpenReader(aarPath)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(aarPath), err)
		}
		dir := filepath.Join(into, fmt.Sprintf("%03d-%s", i, strings.TrimSuffix(filepath.Base(aarPath), ".aar")))
		found := false
		for _, f := range r.File {
			rel, ok := strings.CutPrefix(f.Name, "res/")
			if !ok || f.FileInfo().IsDir() {
				continue
			}
			if !filepath.IsLocal(rel) {
				r.Close()
				return nil, fmt.Errorf("%s: %s is outside res/", filepath.Base(aarPath), f.Name)
			}
			if err := extractZipFile(f, filepath.Join(dir, filepath.FromSlash(rel))); err != nil {
				r.Close()
				return nil, fmt.Errorf("%s: %w", filepath.Base(aarPath), err)
			}
			found = true
		}
		r.Close()
		if found {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

// extractZipFile writes f to dest.
func extractZipFile(f *zip.File, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// readRTxt extracts the package name from AndroidManifest.xml and the resource
// entries from R.txt inside an AAR.
func readRTxt(aarPath string) (string, []rEntry) {
	r, err := zip.OpenReader(aarPath)
	if err != nil {
		return "", nil
	}
	defer r.Close()

	var pkg string
	var entries []rEntry

	for _, f := range r.File {
		switch f.Name {
		case "AndroidManifest.xml":
			rc, err := f.Open()
			if err != nil {
				continue
			}
			data, _ := io.ReadAll(rc)
			rc.Close()
			// Extract package from manifest — simple string search
			s := string(data)
			if i := strings.Index(s, `package="`); i >= 0 {
				s = s[i+len(`package="`):]
				if before, _, ok := strings.Cut(s, `"`); ok {
					pkg = before
				}
			}
		case "R.txt":
			rc, err := f.Open()
			if err != nil {
				continue
			}
			data, _ := io.ReadAll(rc)
			rc.Close()
			for line := range strings.SplitSeq(string(data), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 3 {
					entries = append(entries, rEntry{
						rtype: fields[0], // int, int[]
						rname: fields[1], // id, string, etc.
						name:  fields[2],
					})
				}
			}
		}
	}
	return pkg, entries
}

type rEntry struct {
	rtype string // "int" or "int[]"
	rname string // resource type: "id", "string", "style", etc.
	name  string // resource name
}

func dexSuffix(i int) string {
	if i == 0 {
		return ""
	}
	return fmt.Sprintf("%d", i+1)
}

// preDexLibraries dexes each library JAR individually and caches the result.
// Returns a list of directories containing dex files.
// preDexLibraries dexes each library JAR individually and caches the result.
// On subsequent builds, only JARs that changed are re-dexed.
func preDexLibraries(tc *toolchain, cacheDir string, minSdk int) ([]string, error) {
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return nil, err
	}
	type job struct{ jar, dir string }
	var dexDirs []string
	var toDex []job
	for _, jar := range append(append([]string{}, tc.ComposeJars...), tc.KotlinLibs...) {
		// Keyed by the jar's content: two combos' kotlin-stdlib.jar share a
		// name, and an mtime says nothing about which one was dexed.
		sum, err := fileSHA256(jar)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(cacheDir, filepath.Base(jar)+"-"+sum[:16]+".dex")
		switch {
		case fileExists(filepath.Join(dir, ".empty")):
			// A jar with no classes (metadata alone) dexes to nothing.
		case fileExists(filepath.Join(dir, "classes.dex")):
			dexDirs = append(dexDirs, dir)
		default:
			toDex = append(toDex, job{jar, dir})
		}
	}
	if len(toDex) == 0 {
		return dexDirs, nil
	}
	fmt.Fprintf(os.Stderr, "sngl: pre-dexing %d libraries (cached for future builds)...\n", len(toDex))
	for _, j := range toDex {
		// d8 writes into a directory of this build's own, renamed into place
		// once it has finished, so a killed or failed d8 leaves nothing a
		// later build would take for the library's dex.
		staging, err := os.MkdirTemp(cacheDir, ".dexing-*")
		if err != nil {
			return nil, err
		}
		args := []string{
			"--lib", tc.AndroidJar,
			"--output", staging,
			"--min-api", strconv.Itoa(minSdk),
		}
		args = append(args, libClasspath(tc, j.jar)...)
		args = append(args, j.jar)
		// A library left out of the APK fails only at launch, on the first
		// class the app reaches in it, so a failure stops the build.
		if err := runD8(tc, args); err != nil {
			os.RemoveAll(staging)
			return nil, fmt.Errorf("pre-dexing %s: %w", filepath.Base(j.jar), err)
		}
		empty := !fileExists(filepath.Join(staging, "classes.dex"))
		if empty {
			os.WriteFile(filepath.Join(staging, ".empty"), nil, 0o644)
		}
		if err := os.Rename(staging, j.dir); err != nil {
			os.RemoveAll(staging)
			if !dirExists(j.dir) {
				return nil, err
			}
			// Another build dexed it first.
		}
		if !empty {
			dexDirs = append(dexDirs, j.dir)
		}
	}
	return dexDirs, nil
}

// fileSHA256 is the hex SHA-256 of a file's content.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// libClasspath is d8's --classpath for every library jar but skip, which d8
// is dexing.
func libClasspath(tc *toolchain, skip string) []string {
	var args []string
	for _, jar := range append(append([]string{}, tc.ComposeJars...), tc.KotlinLibs...) {
		if jar != skip {
			args = append(args, "--classpath", jar)
		}
	}
	return args
}

// addFilesToZip appends the given files (flattened, no path) to an existing zip archive.
// zipEntry is a file added to a zip, under name.
type zipEntry struct{ name, path string }

// extractNativeLibs copies an AAR's jni/<abi>/*.so to dest, as the APK's
// lib/<abi>/ entries.
func extractNativeLibs(aarPath, dest string) ([]zipEntry, error) {
	r, err := zip.OpenReader(aarPath)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []zipEntry
	for _, f := range r.File {
		rest, ok := strings.CutPrefix(f.Name, "jni/")
		if !ok || !strings.HasSuffix(f.Name, ".so") {
			continue
		}
		path := filepath.Join(dest, filepath.FromSlash(rest))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, err
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		err = writeFileAtomic(path, func(out *os.File) error {
			_, err := io.Copy(out, rc)
			return err
		})
		rc.Close()
		if err != nil {
			return nil, err
		}
		out = append(out, zipEntry{name: "lib/" + rest, path: path})
	}
	return out, nil
}

func addFilesToZip(zipPath string, files []zipEntry) error {
	src, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	tmp := zipPath + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		src.Close()
		return err
	}
	w := zip.NewWriter(out)
	for _, f := range src.File {
		fw, err := w.CreateHeader(&zip.FileHeader{Name: f.Name, Method: f.Method})
		if err != nil {
			src.Close()
			out.Close()
			return err
		}
		rc, err := f.Open()
		if err != nil {
			src.Close()
			out.Close()
			return err
		}
		if _, err := io.Copy(fw, rc); err != nil {
			rc.Close()
			src.Close()
			out.Close()
			return err
		}
		rc.Close()
	}
	src.Close()
	for _, e := range files {
		data, err := os.ReadFile(e.path)
		if err != nil {
			out.Close()
			return err
		}
		fw, err := w.Create(e.name)
		if err != nil {
			out.Close()
			return err
		}
		if _, err := fw.Write(data); err != nil {
			out.Close()
			return err
		}
	}
	if err := w.Close(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, zipPath)
}

func runD8(tc *toolchain, args []string) error {
	slog.Info("exec", "cmd", "d8", "native", tc.nativeD8)
	if tc.nativeD8 {
		return runTool("d8", exec.Command(tc.D8, args...))
	}
	javaBin := javaPath(tc.jdkMin, tc.jdkMax)
	// d8 can be a jar or a wrapper script
	if strings.HasSuffix(tc.D8, ".jar") {
		return runTool("d8", exec.Command(javaBin, append([]string{"-jar", tc.D8}, args...)...))
	}
	cmd := exec.Command(tc.D8, args...)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(javaBin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	return runTool("d8", cmd)
}

// runTool runs one step of the build. What the tool printed is shown only
// with -v, or in the error when it fails: d8 reports on the libraries' debug
// info and aapt2 on theirs, neither of which a program's author can act on.
func runTool(name string, cmd *exec.Cmd) error {
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err != nil {
		return fmt.Errorf("%s failed: %w\n%s", name, err, bytes.TrimRight(out.Bytes(), "\n"))
	}
	if out.Len() > 0 && slog.Default().Enabled(context.Background(), slog.LevelInfo) {
		os.Stderr.Write(out.Bytes())
	}
	return nil
}

// javaPath returns the `java` binary of a JDK compatible with the [min, max]
// window (see jdk.CompatibleHome), or the sentinel "java" when none was found
// so callers that don't validate still produce a recognizable error.
func javaPath(minJDK, maxJDK int) string {
	home, reason := jdk.CompatibleHome(minJDK, maxJDK)
	if reason != "" {
		return "java"
	}
	return jdk.Bin(home)
}

func copyFile(src, dst string) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, 0o644)
}
