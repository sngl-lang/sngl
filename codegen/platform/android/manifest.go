package android

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/androidtc"
	"duckfam.us/sngl/internal/androidtc/mavenpkg"
	"duckfam.us/sngl/ir"
)

// applicationID is what a manifest writes for the app's package, which a
// library's manifest names its authorities and permissions under.
const applicationID = "${applicationId}"

// buildLibraries are the libraries a gradle-free build of combo c is built
// against: the combo's own, its gRPC ones where the program calls gRPC, and
// project, the ones the program declares, each where the combo's library of
// that module was (mergeLibs).
func buildLibraries(c androidtc.Combo, grpc bool, project []androidtc.Lib) []androidtc.Lib {
	libs := c.Libs()
	if grpc {
		libs = append(slices.Clone(libs), c.GRPCLibs()...)
	}
	return mergeLibs(libs, project)
}

// selectedLibraries is what resolveToolchain builds against: the combo's
// libraries, its gRPC ones where cfg.GRPC, and selectLibraries' result merged
// in (mergeLibs).
func selectedLibraries(cfg Config, declared []ir.AndroidLibrary) ([]androidtc.Lib, error) {
	combo := cfg.combo()
	// cfg.GRPC must agree with what Build asks of the output, whether it
	// holds SnglGrpc.kt (build.go), or the two select different libraries.
	project, err := selectLibraries(combo.Libs(), declared)
	if err != nil {
		return nil, err
	}
	return buildLibraries(combo, cfg.GRPC, project), nil
}

// manifestUnset reports whether value says nothing of the prop a declaration
// of tag holds it in, as the table has it (mavenpkg.AttrSpec.Unset): a
// string left empty, and an int of 0. A bool always says something, so two
// that differ are two answers.
func manifestUnset(tag, prop, value string) bool {
	spec, _ := mavenpkg.Spec(tag)
	a, _ := spec.Attr(prop)
	return a.Unset(value)
}

// manifestWritten reports whether the attribute's value is written into the
// XML: exported always, another bool only where it is true, and anything
// else where it is set.
func manifestWritten(a mavenpkg.AttrSpec, value string) bool {
	switch {
	case a.Prop == "exported":
		return true
	case a.Kind == mavenpkg.Bool:
		return value == "true"
	}
	return !a.Unset(value)
}

// manifestIdentity is what makes two declarations one entry: the tag and the
// name, bar the application, which is one, and an intent filter, which has
// no name and is what it filters.
func manifestIdentity(e ir.ManifestElement) string {
	switch e.Tag {
	case "application":
		return e.Tag
	case "intent-filter":
		return e.Tag + "\x00" + e.Attr("action") + "\x00" + e.Attr("category")
	}
	return e.Tag + "\x00" + e.Attr("name")
}

// manifestEntry names an entry in a diagnostic, as the manifest writes it.
func manifestEntry(e ir.ManifestElement) string {
	if e.Tag == "application" || e.Tag == "intent-filter" {
		return "<" + e.Tag + ">"
	}
	return fmt.Sprintf("<%s android:name=%q>", e.Tag, e.Attr("name"))
}

// manifestWhere says where a side of a clash was declared: at the node, or,
// for one written at no node, by the mark that declares a service.
func manifestWhere(tag string, pos ast.Pos) string {
	if pos.Line == 0 && tag == "service" {
		return "declared by #[android.service]"
	}
	return "at " + pos.String()
}

// mergeManifest merges by identity: two declarations of one tag and name are
// one element, holding the children of both, merged the same way. An
// attribute one left unset takes the other's value, and two that set it
// differently -- two different bools among them -- are declined naming both
// places: the error is an ir.Declined. The elements stay in the order each
// was first found in.
func mergeManifest(els []ir.ManifestElement) ([]ir.ManifestElement, error) {
	// at[i][j] is where the value of out[i].Attrs[j] was written.
	var out []ir.ManifestElement
	var at [][]ast.Pos
	index := map[string]int{}
	for _, e := range els {
		id := manifestIdentity(e)
		i, ok := index[id]
		if !ok {
			index[id] = len(out)
			first := e
			first.Attrs = slices.Clone(e.Attrs)
			first.Children = slices.Clone(e.Children)
			out = append(out, first)
			at = append(at, slices.Repeat([]ast.Pos{e.Pos}, len(e.Attrs)))
			continue
		}
		have := &out[i]
		for _, a := range e.Attrs {
			j := slices.IndexFunc(have.Attrs, func(h ir.ManifestAttr) bool { return h.Name == a.Name })
			switch {
			case j < 0:
				have.Attrs = append(have.Attrs, a)
				at[i] = append(at[i], e.Pos)
			case have.Attrs[j].Value == a.Value || manifestUnset(e.Tag, a.Name, a.Value):
			case manifestUnset(e.Tag, a.Name, have.Attrs[j].Value):
				have.Attrs[j].Value = a.Value
				at[i][j] = e.Pos
			default:
				return nil, ir.Decline("android", "%s: %s is %q %s and %q %s; a manifest entry says one", manifestEntry(*have), a.Name, have.Attrs[j].Value, manifestWhere(e.Tag, at[i][j]), a.Value, manifestWhere(e.Tag, e.Pos))
			}
		}
		have.Children = append(have.Children, e.Children...)
	}
	for i := range out {
		if len(out[i].Children) == 0 {
			continue
		}
		children, err := mergeManifest(out[i].Children)
		if err != nil {
			return nil, err
		}
		out[i].Children = children
	}
	return out, nil
}

// manifestTagOrder is where a tag is written among the others: manifest
// order, which is the table's.
func manifestTagOrder(tag string) int {
	return slices.IndexFunc(mavenpkg.Tags(), func(t mavenpkg.TagSpec) bool { return t.Tag == tag })
}

// sortManifest puts els, and the children of each, in the order they are
// written: by tag in manifest order, and by name within one, so the manifest
// does not depend on the order the declarations were found in.
func sortManifest(els []ir.ManifestElement) {
	slices.SortStableFunc(els, func(a, b ir.ManifestElement) int {
		return cmp.Or(
			cmp.Compare(manifestTagOrder(a.Tag), manifestTagOrder(b.Tag)),
			cmp.Compare(a.Attr("name"), b.Attr("name")),
			cmp.Compare(a.Attr("action"), b.Attr("action")),
			cmp.Compare(a.Attr("category"), b.Attr("category")),
		)
	})
	for _, e := range els {
		sortManifest(e.Children)
	}
}

// checkManifestShape declines what no manifest holds: an element the table
// does not know, an intent filter that is of nothing, and a child of an
// element that has none.
func checkManifestShape(els []ir.ManifestElement, parent string) error {
	for _, e := range els {
		if _, ok := mavenpkg.Spec(e.Tag); !ok {
			return ir.Decline("android", "%s: <%s> is no element a manifest declaration is written as", e.Pos, e.Tag)
		}
		holds := e.Tag == "service" || e.Tag == "provider" || e.Tag == "receiver"
		switch {
		case parent == "" && e.Tag == "intent-filter":
			return ir.Decline("android", "%s: an <intent-filter> is written in the provider, receiver or service it is of", e.Pos)
		case parent != "" && e.Tag != "intent-filter" && e.Tag != "meta-data":
			return ir.Decline("android", "%s: a <%s> holds a <meta-data> or an <intent-filter>, not a <%s>", e.Pos, parent, e.Tag)
		case len(e.Children) > 0 && !holds:
			return ir.Decline("android", "%s: a <%s> holds no other declaration", e.Pos, e.Tag)
		}
		if err := checkManifestShape(e.Children, e.Tag); err != nil {
			return err
		}
	}
	return nil
}

// manifestElements is everything the manifest declares but its activities,
// merged and in written order: the permissions the program reaches and
// extraPermissions, the services its marks declare, and the manifest
// declarations it reaches. A declaration a library brought (From) is written
// only where the build is built with that library at that version, and never
// by a Gradle build, whose libraries say their own.
func manifestElements(pkg *ir.Package, cfg Config, extraPermissions ...string) ([]ir.ManifestElement, error) {
	if pkg.Reached.UnheldManifestChild {
		return nil, ir.Decline("android", "a manifest declaration holds only other manifest declarations, each written out where it stands: a <meta-data> or an <intent-filter>")
	}
	if pkg.Reached.UnreadManifest {
		return nil, ir.Decline("android", "a manifest declaration's props are constants the build reads where the node is written; write them out, or name a const that does")
	}
	var els []ir.ManifestElement
	for _, p := range append(permissions(pkg), extraPermissions...) {
		els = append(els, ir.ManifestElement{Tag: "uses-permission", Attrs: []ir.ManifestAttr{{Name: "name", Value: p}}})
	}
	svcs, _ := services(pkg)
	for _, s := range svcs {
		e := ir.ManifestElement{Tag: "service", Attrs: []ir.ManifestAttr{
			{Name: "name", Value: s.Class},
			{Name: "exported", Value: strconv.FormatBool(s.Exported)},
			{Name: "foregroundServiceType", Value: s.ForegroundServiceType},
		}}
		if s.Action != "" {
			e.Children = []ir.ManifestElement{{Tag: "intent-filter", Attrs: []ir.ManifestAttr{{Name: "action", Value: s.Action}, {Name: "category", Value: ""}}}}
		}
		els = append(els, e)
	}
	// Asked only where a declaration names a library: one that names none is
	// written whatever the program is built with.
	var selected []string
	asked := false
	for _, e := range pkg.Reached.Manifest {
		if e.From != "" {
			if cfg.UseGradle() {
				continue
			}
			if !asked {
				asked = true
				libs, err := selectedLibraries(cfg, pkg.Reached.Libraries)
				if err != nil {
					return nil, ir.Decline("android", "%v", err)
				}
				for _, l := range libs {
					selected = append(selected, l.Group+":"+l.Module+":"+l.Version)
				}
			}
			if !slices.Contains(selected, e.From) {
				continue
			}
		}
		els = append(els, e)
	}
	if err := checkManifestShape(els, ""); err != nil {
		return nil, err
	}
	els, err := mergeManifest(els)
	if err != nil {
		return nil, err
	}
	sortManifest(els)
	return els, nil
}

var manifestEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

// manifestValue is a prop's value as the XML holds it: ${applicationId} is
// the app's package, and the rest is escaped.
func manifestValue(value, appPackage string) string {
	return manifestEscaper.Replace(strings.ReplaceAll(value, applicationID, appPackage))
}

// writeManifestElement writes e a line below what is written, at indent. A
// provider, a receiver and a service are an attribute to a line, as an
// activity is; a <meta-data> and a permission are one line; an intent filter
// is its action and its category, each an element; and the application's
// declaration is an attribute of the <application> being written. exported
// is always written, another bool only where true, a string only where set
// and maxSdk only where not 0.
func writeManifestElement(w io.Writer, e ir.ManifestElement, appPackage, indent string) {
	spec, _ := mavenpkg.Spec(e.Tag)
	switch e.Tag {
	case "application":
		for _, a := range spec.Attrs {
			if v := e.Attr(a.Prop); manifestWritten(a, v) {
				fmt.Fprintf(w, "\n%s%s=\"%s\"", indent, a.XML, manifestValue(v, appPackage))
			}
		}
		return
	case "intent-filter":
		fmt.Fprintf(w, "\n%s<%s>", indent, e.Tag)
		for _, a := range spec.Attrs {
			if v := e.Attr(a.Prop); v != "" {
				fmt.Fprintf(w, "\n%s    <%s android:name=\"%s\" />", indent, a.XML, manifestValue(v, appPackage))
			}
		}
		fmt.Fprintf(w, "\n%s</%s>", indent, e.Tag)
		return
	}
	// One line where it is a leaf by nature, and an attribute to a line
	// where it is a component.
	sep := " "
	if e.Tag == "service" || e.Tag == "provider" || e.Tag == "receiver" {
		sep = "\n" + indent + "    "
	}
	fmt.Fprintf(w, "\n%s<%s", indent, e.Tag)
	for _, a := range spec.Attrs {
		v := e.Attr(a.Prop)
		if a.Prop == "exported" && v == "" {
			v = "false"
		}
		if manifestWritten(a, v) {
			fmt.Fprintf(w, "%s%s=\"%s\"", sep, a.XML, manifestValue(v, appPackage))
		}
	}
	if len(e.Children) == 0 {
		io.WriteString(w, " />")
		return
	}
	io.WriteString(w, ">")
	for _, c := range e.Children {
		writeManifestElement(w, c, appPackage, indent+"    ")
	}
	fmt.Fprintf(w, "\n%s</%s>", indent, e.Tag)
}
