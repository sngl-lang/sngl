package android

import (
	"bytes"
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// appEntry is one thing the app holds beside its code and its manifest: a file
// of res/, of the assets or of jniLibs/, or a value in one of the
// res/values/*.xml.
type appEntry struct {
	// id is what makes two entries one: "raw/chime" for a resource with its
	// qualifiers after, and the path of any other file.
	id string
	// ref is the resource as `res.id` names it, "" for no resource.
	ref string
	// path is the file: the entry's own, or the values file it is an element
	// of.
	path string
	// data is what the file holds, or the element's XML.
	data []byte
	// value says data is an element of a values file.
	value bool
	// rank is whose it is, as manifestSaid.rank has it: the build's own is 0.
	rank int
	pos  string
}

// valueFiles is the file of res/values/ each value is written in.
var valueFiles = map[string]string{
	"color": "colors.xml", "string": "strings.xml", "dimen": "dimens.xml",
	"bool": "bools.xml", "integer": "integers.xml", "style": "themes.xml",
}

// resourceTypes are the directories of res/ that hold files.
var resourceTypes = []string{"anim", "animator", "color", "drawable", "font", "interpolator", "layout", "menu", "mipmap", "raw", "transition", "xml"}

var nativeABIs = []string{"arm64-v8a", "armeabi-v7a", "x86", "x86_64"}

var (
	resourceFileName  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	resourceValueName = regexp.MustCompile(`^[A-Za-z_][\w.]*$`)
	resourceQualifier = regexp.MustCompile(`^[A-Za-z0-9+]+(-[A-Za-z0-9+]+)*$`)
	xmlAttrName       = regexp.MustCompile(`^((android|app|tools):)?[A-Za-z_][\w.-]*$`)
)

// buildEntries are the resources the build writes for every app: the colors of
// the `color` option, and, where the theme follows the device, Theme.App, the
// platform's light theme and its dark one at night, which the window behind the
// first frame is drawn in.
func buildEntries(d scaffoldData) []appEntry {
	var out []appEntry
	add := func(tag, name, qualifiers, xml string) {
		out = append(out, valueEntry(tag, name, qualifiers, xml))
	}
	if d.Color != "" {
		for _, name := range []string{"ic_launcher_background", "theme_primary"} {
			add("color", name, "", fmt.Sprintf("<color name=%q>%s</color>", name, d.Color))
		}
	}
	if followsDevice(d.Theme) {
		const theme = `<style name="Theme.App" parent="%s" />`
		add("style", "Theme.App", "", fmt.Sprintf(theme, lightWindowTheme))
		add("style", "Theme.App", "night", fmt.Sprintf(theme, darkWindowTheme))
	}
	return out
}

func valueEntry(tag, name, qualifiers, xml string) appEntry {
	return appEntry{
		id: tag + "/" + name + "-" + qualifiers, ref: tag + "/" + name,
		path: qualified("res/values", qualifiers) + "/" + valueFiles[tag],
		data: []byte(xml), value: true,
	}
}

func qualified(dir, qualifiers string) string {
	if qualifiers == "" {
		return dir
	}
	return dir + "-" + qualifiers
}

// reachedFiles are the entries of the resources, assets and native libraries
// the program reaches, each once: of two that name one, the program's own
// stands over an imported package's, and any other two that do not hold the
// same are declined.
func reachedFiles(pkg *ir.Package) ([]appEntry, error) {
	var all []appEntry
	add := func(e ir.ManifestElement) error {
		entry, err := newAppEntry(e)
		if err != nil {
			return err
		}
		entry.pos, entry.rank = e.Pos.String(), 2
		if e.Imported {
			entry.rank = 1
		}
		all = append(all, entry)
		return nil
	}
	if len(pkg.Reached.Files) > 0 && pkg.Reached.UnreadManifest {
		return nil, unreadManifest()
	}
	_, marked := markedEntries(pkg)
	for _, e := range append(slices.Clone(pkg.Reached.Files), marked...) {
		if err := add(e); err != nil {
			return nil, err
		}
	}
	return mergeEntries(all)
}

// mergeEntries is els with the entries of one id one, in the order of their
// files and names.
func mergeEntries(els []appEntry) ([]appEntry, error) {
	els = slices.Clone(els)
	// The highest word of each first, so what follows it is the same or lower.
	slices.SortStableFunc(els, func(a, b appEntry) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.id, b.id), cmp.Compare(b.rank, a.rank))
	})
	at := map[string]int{}
	var out []appEntry
	for _, e := range els {
		i, ok := at[e.id]
		if !ok {
			at[e.id] = len(out)
			out = append(out, e)
			continue
		}
		have := out[i]
		switch {
		case have.rank > e.rank:
		case have.rank < e.rank:
			// The same resource in a file of another extension.
			out[i] = e
		case have.path != e.path || !bytes.Equal(have.data, e.data):
			return nil, ir.Decline("android", "%s and %s each say what %s is, and differently; the app holds one", have.pos, e.pos, cmp.Or(e.ref, e.path))
		}
	}
	return out, nil
}

// newAppEntry is the entry e, a node of sngl:platform/android/res or /apk or a
// mark, says.
func newAppEntry(e ir.ManifestElement) (appEntry, error) {
	fail := func(format string, args ...any) (appEntry, error) {
		return appEntry{}, ir.Decline("android", "%s: %s", e.Pos, fmt.Sprintf(format, args...))
	}
	name, src, qualifiers := e.Attr("name"), e.Attr("src"), e.Attr("qualifiers")
	if e.NoData != "" {
		return fail("src %q: %s", src, e.NoData)
	}
	if qualifiers != "" && !resourceQualifier.MatchString(qualifiers) {
		return fail("%q are no qualifiers of a resource; they are written as the directory is, night or sw600dp-land", qualifiers)
	}
	kind, tag, _ := strings.Cut(e.Tag, ":")
	switch {
	case e.Tag == "apk:asset":
		p := path.Clean(cmp.Or(e.Attr("path"), src))
		if path.IsAbs(p) || p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return fail("an asset's path is below the app's assets, and %q is not", p)
		}
		return appEntry{id: "assets/" + p, path: "assets/" + p, data: e.Data}, nil
	case e.Tag == "apk:nativeLib":
		abi, lib := e.Attr("abi"), path.Base(src)
		if !slices.Contains(nativeABIs, abi) {
			return fail("abi is %q, and is one of %s", abi, strings.Join(nativeABIs, ", "))
		}
		if !strings.HasPrefix(lib, "lib") || !strings.HasSuffix(lib, ".so") {
			return fail("%q is no native library Android loads; one is a lib….so", lib)
		}
		p := "jniLibs/" + abi + "/" + lib
		return appEntry{id: p, path: p, data: e.Data}, nil
	case kind == "res" && tag == "file":
		typ, base := e.Attr("type"), path.Base(src)
		stem, ext, _ := strings.Cut(base, ".")
		name = cmp.Or(name, stem)
		if !slices.Contains(resourceTypes, typ) {
			return fail("type is %q, and a resource file's is one of %s", typ, strings.Join(resourceTypes, ", "))
		}
		if ext != "" {
			ext = "." + ext
		}
		return fileEntry(e, typ, name, qualifiers, ext, e.Data)
	case kind == "res" && tag == "xml":
		if len(e.Children) != 1 || !e.Children[0].Raw {
			return fail("a res.xml holds the one xml.element that is its file")
		}
		var b strings.Builder
		b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
		if err := writeRawXML(&b, e.Children[0], "", true); err != nil {
			return appEntry{}, err
		}
		return fileEntry(e, "xml", name, qualifiers, ".xml", []byte(b.String()))
	}
	if !resourceValueName.MatchString(name) {
		return fail("%q is no name a resource has; one is letters, digits, _ and dots", name)
	}
	value := e.Attr("value")
	if tag == "value" {
		if tag = e.Attr("type"); valueFiles[tag] == "" || tag == "style" {
			return fail("type is %q, and a value's is string, dimen, color, bool or integer", tag)
		}
	}
	var xml string
	switch tag {
	case "style":
		var b strings.Builder
		fmt.Fprintf(&b, "<style name=%q", name)
		if parent := e.Attr("parent"); parent != "" {
			fmt.Fprintf(&b, ` parent="%s"`, manifestEscaper.Replace(parent))
		}
		for i, item := range e.Children {
			if item.Tag != "item" {
				return fail("a res.style holds each res.item of it, not a <%s>", item.Tag)
			}
			if i == 0 {
				b.WriteString(">")
			}
			fmt.Fprintf(&b, "\n        <item name=\"%s\">%s</item>", manifestEscaper.Replace(item.Attr("name")), manifestEscaper.Replace(item.Attr("value")))
		}
		if len(e.Children) > 0 {
			b.WriteString("\n    </style>")
		} else {
			b.WriteString(" />")
		}
		xml = b.String()
	case "string":
		// formatted="false": it is shown as written, a % and all.
		formatted := ""
		if strings.Contains(value, "%") {
			formatted = ` formatted="false"`
		}
		xml = fmt.Sprintf("<string name=%q%s>%s</string>", name, formatted, resourceString(value))
	default:
		if value == "" {
			return fail("%s has no value", name)
		}
		xml = fmt.Sprintf("<%s name=%q>%s</%s>", tag, name, manifestEscaper.Replace(value), tag)
	}
	return valueEntry(tag, name, qualifiers, xml), nil
}

func fileEntry(e ir.ManifestElement, typ, name, qualifiers, ext string, data []byte) (appEntry, error) {
	if !resourceFileName.MatchString(name) {
		return appEntry{}, ir.Decline("android", "%s: %q is no name a resource file has; one is lower-case letters, digits and _, and name= gives it one", e.Pos, name)
	}
	ref := typ + "/" + name
	return appEntry{id: ref + "-" + qualifiers, ref: ref, path: qualified("res/"+typ, qualifiers) + "/" + name + ext, data: data}, nil
}

// resourceString is s as the text of a <string>, which aapt2 reads back as s:
// it collapses white space outside quotes, reads backslash escapes, and takes
// a leading @ or ? for a reference.
func resourceString(s string) string {
	s = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "'", `\'`, "\n", `\n`, "\t", `\t`, "&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
	if strings.HasPrefix(s, "@") || strings.HasPrefix(s, "?") {
		s = `\` + s
	}
	if strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") || strings.Contains(s, "  ") {
		s = `"` + s + `"`
	}
	return s
}

// writeRawXML writes e, an xml.element, and what it holds, its attributes in
// the order written. root declares the namespaces attributes are named in.
func writeRawXML(b *strings.Builder, e ir.ManifestElement, indent string, root bool) error {
	if !manifestTagName.MatchString(e.Tag) {
		return ir.Decline("android", "%s: %q is no name an element has", e.Pos, e.Tag)
	}
	fmt.Fprintf(b, "%s<%s", indent, e.Tag)
	if root {
		used := map[string]bool{}
		var visit func(e ir.ManifestElement)
		visit = func(e ir.ManifestElement) {
			for _, a := range e.Attrs {
				if ns, _, ok := strings.Cut(a.Name, ":"); ok {
					used[ns] = true
				}
			}
			for _, c := range e.Children {
				visit(c)
			}
		}
		visit(e)
		for _, ns := range [][2]string{
			{"android", "http://schemas.android.com/apk/res/android"},
			{"app", "http://schemas.android.com/apk/res-auto"},
			{"tools", "http://schemas.android.com/tools"},
		} {
			if used[ns[0]] {
				fmt.Fprintf(b, " xmlns:%s=%q", ns[0], ns[1])
			}
		}
	}
	for _, a := range e.Attrs {
		if !xmlAttrName.MatchString(a.Name) {
			return ir.Decline("android", "%s: %q is no attribute an element has; one is a name, or android:, app: or tools: and a name", e.Pos, a.Name)
		}
		fmt.Fprintf(b, " %s=\"%s\"", a.Name, manifestEscaper.Replace(a.Value))
	}
	switch {
	case len(e.Children) == 0 && e.Text == "":
		b.WriteString(" />\n")
		return nil
	case len(e.Children) == 0:
		fmt.Fprintf(b, ">%s</%s>\n", manifestEscaper.Replace(e.Text), e.Tag)
		return nil
	case e.Text != "":
		return ir.Decline("android", "%s: an xml.element holds text or elements, not both", e.Pos)
	}
	b.WriteString(">\n")
	for _, c := range e.Children {
		if err := writeRawXML(b, c, indent+"    ", false); err != nil {
			return err
		}
	}
	fmt.Fprintf(b, "%s</%s>\n", indent, e.Tag)
	return nil
}

// entryFiles are the files entries, already merged and in order, make: each its
// own, bar the values, which share the file of their kind.
func entryFiles(entries []appEntry) []*codegen.OutputFile {
	var out []*codegen.OutputFile
	for i := 0; i < len(entries); {
		e := entries[i]
		if !e.value {
			out = append(out, codegen.BytesFile(e.path, e.data))
			i++
			continue
		}
		var b bytes.Buffer
		b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n<resources>\n")
		for ; i < len(entries) && entries[i].path == e.path; i++ {
			fmt.Fprintf(&b, "    %s\n", entries[i].data)
		}
		b.WriteString("</resources>\n")
		out = append(out, codegen.BytesFile(e.path, b.Bytes()))
	}
	return out
}

// resIDIntrinsic is `res.id("raw/chime")`: `R.raw.chime`.
const resIDIntrinsic = intrinsicNS + "resId" // ir.AndroidResIDIntrinsic

func init() {
	codegen.RegisterPlatformIntrinsic("android", resIDIntrinsic, emitResID)
}

func emitResID(_ *ir.Package, args []ir.Expr, _ func(ir.Expr) string) (string, []string) {
	typ, name, ok := resourceRef(args)
	if !ok {
		// An expression has no error to return: checkResIDs declines it.
		return "0", nil
	}
	return "R." + typ + "." + strings.ReplaceAll(name, ".", "_"), nil
}

// resourceRef is the resource the one argument of a res.id names.
func resourceRef(args []ir.Expr) (typ, name string, ok bool) {
	if len(args) != 1 {
		return "", "", false
	}
	lit, ok := args[0].(*ir.Literal)
	if !ok {
		return "", "", false
	}
	typ, name, ok = strings.Cut(lit.Value, "/")
	_, value := valueFiles[typ]
	ok = ok && (value || slices.Contains(resourceTypes, typ)) && resourceValueName.MatchString(name)
	return typ, name, ok
}

// buildHolds reports whether the build itself writes the resource ref: an icon
// of an app that has one, or one of buildEntries.
func buildHolds(cfg Config, ref string) bool {
	switch ref {
	case "mipmap/ic_launcher", "mipmap/ic_launcher_round":
		return cfg.Icon != ""
	case "drawable/ic_launcher_foreground":
		return isSVGPath(cfg.Icon)
	}
	return slices.ContainsFunc(buildEntries(newScaffoldData(cfg)), func(e appEntry) bool { return e.ref == ref })
}

// checkResIDs declines a res.id that names no resource among files, the ones
// the program brings the app, or the build's own: R would not have it, and kotlinc would say so of a line the
// program did not write. A sources-only build's are the host's.
func checkResIDs(pkg *ir.Package, cfg Config, files []appEntry) error {
	if !pkg.Reached.ResIDs {
		return nil
	}
	return ir.WalkExprs(pkg, func(e ir.Expr) error {
		c, ok := e.(*ir.Call)
		if !ok || c.Func.IsNil() || c.Func.In(pkg).Intrinsic != ir.AndroidResIDIntrinsic || len(c.Args) != 1 {
			return nil
		}
		typ, name, ok := resourceRef([]ir.Expr{c.Args[0].Value})
		if !ok {
			written, _ := intentArg(c.Args[0].Value)
			return ir.Decline("android", "res.id(%s): a resource is named by its type and its name, \"raw/chime\"", written)
		}
		ref := typ + "/" + name
		if cfg.Main && !buildHolds(cfg, ref) && !slices.ContainsFunc(files, func(e appEntry) bool { return e.ref == ref }) {
			return ir.Decline("android", "res.id(\"%s/%s\"): the app holds no such resource; a node of sngl:platform/android/res the app renders, or a mark on a func it calls, brings one", typ, name)
		}
		return nil
	})
}
