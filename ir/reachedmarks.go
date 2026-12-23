package ir

import (
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
)

// AndroidIntentIntrinsic is the intrinsic id of `android.intent`, whose
// reach the build notes (ReachedMarks.Intents).
const AndroidIntentIntrinsic = "android:intent"

// AndroidResIDIntrinsic is the intrinsic id of `res.id`, whose calls android's
// codegen holds to the app's resources: noted as an intent is.
const AndroidResIDIntrinsic = "android:resId"

// ReachedMarks are the facts the declarations a program reaches carry for a
// build to act on, read before anything folds or inlines: a component the
// lowering inlines into its caller, and a func the optimizer folds a call of
// away, leave no node naming them, and what they said the app needs went
// with them. A fact collected at emit time alone was true only of a native,
// which nothing inlines.
type ReachedMarks struct {
	// Libraries are the android.library nodes reached, each as written.
	Libraries []AndroidLibrary `json:",omitempty"`
	// UnreadLibrary says a reached android.library node names its
	// coordinate or its hash, or says whether it needs the JVM tools, in a
	// way nothing here reads -- a prop handed down, a call -- for the build
	// to decline rather than leave the library out.
	UnreadLibrary bool `json:",omitempty"`
	// Services are the #[android.service] declarations, and the class of each
	// service component rendered.
	Services []AndroidService `json:",omitempty"`
	// Manifest are the manifest declarations reached (a node of a component
	// marked #[manifest.element]), each as written and in the order found, a
	// portal's being what it holds: merging the ones that name one entry is the
	// build's.
	Manifest []ManifestElement `json:",omitempty"`
	// Selves are the manifest.self nodes reached, each with the class component
	// it is written in or shown in: what they say of its entry.
	Selves []ClassEntry `json:",omitempty"`
	// Receivers are the classes of the receiver components rendered.
	Receivers []string `json:",omitempty"`
	// UnreadClass is where a render names its class (HostClass.NameProp) by no
	// constant the build reads there, "" for nowhere. The lowering declines it.
	UnreadClass string `json:",omitempty"`
	// Files are the resources, assets and native libraries reached (a node of
	// sngl:platform/android/res or /apk, or a mark), each as written and in the
	// order found.
	Files []ManifestElement `json:",omitempty"`
	// ResIDs says a `res.id` was reached.
	ResIDs bool `json:",omitempty"`
	// UnreadManifest says a reached manifest declaration holds a prop that is
	// no constant read here, for the build to decline rather than leave it
	// out.
	UnreadManifest bool `json:",omitempty"`
	// UnheldManifestChild says a reached manifest declaration holds a child
	// that is no manifest declaration, which no manifest entry holds.
	UnheldManifestChild bool `json:",omitempty"`
	// Intents says a reached call is `android.intent`, so the build has
	// activities named by it to check.
	Intents bool `json:",omitempty"`
	// Permissions are the #[android.permission]s of the declarations
	// reached, and of the intrinsic a reached call's id names, in the order
	// found: a class component's node, which the lowering drops, among them.
	Permissions []string `json:",omitempty"`
	// KtSources are the Kotlin files #[kt.source] names on the declarations
	// reached, each once by Key, in the order found: a class component's
	// node, which the lowering splices or drops, among them.
	KtSources []KtSource `json:",omitempty"`
}

// ManifestAttr is one prop of a manifest declaration: Name is the prop's,
// and Value what the node gives it, a bool as "true" or "false" and an int
// in decimal.
type ManifestAttr struct{ Name, Value string }

// ManifestElement is one manifest declaration: what a node of a component
// marked #[manifest.element] says.
type ManifestElement struct {
	// Tag is the XML element: "provider", "meta-data", "uses-permission", ….
	Tag string
	// Attrs are every prop but `from`, in declaration order, defaults
	// included, bar a bool the node does not write: that one is left out, so
	// it says nothing, as an empty string does.
	Attrs []ManifestAttr `json:",omitempty"`
	// Children are the declarations written in the node.
	Children []ManifestElement `json:",omitempty"`
	// In is the portal a declaration of no parent was written in
	// (ManifestRoot, ManifestApplication), and "" for one written in none, or
	// that no node wrote.
	In string `json:",omitempty"`
	// Text is what an xml.element holds between its tags, beside its children.
	Text string `json:",omitempty"`
	// Data is the file a node of Files names in its src, and NoData why it
	// could not be read.
	Data   []byte `json:"-"`
	NoData string `json:",omitempty"`
	// Raw says an xml.element wrote it, or a portal's own attributes: its
	// attributes are named as the XML has them and not by a prop.
	Raw bool `json:",omitempty"`
	// From is the Maven library that brought the declaration, as
	// group:module:version, or "" for one written by hand. A child's is its
	// parent's.
	From string `json:",omitempty"`
	// Imported says a package the program imports wrote it, whose word the
	// program's own stands over.
	Imported bool `json:",omitempty"`
	// Pos is where the node is written.
	Pos ast.Pos `json:"-"`
}

// File reports whether e is a resource, an asset or a native library, which no
// manifest holds.
func (e *ManifestElement) File() bool { return manifestFile(e.Tag) }

func manifestFile(tag string) bool {
	return strings.HasPrefix(tag, "res:") || strings.HasPrefix(tag, "apk:")
}

// portal reports whether e is a portal, which is no entry of its own.
func (e *ManifestElement) portal() bool { return manifestPortal(e.Tag) }

func manifestPortal(tag string) bool { return tag == ManifestRoot || tag == ManifestApplication }

// Attr is the value of the attribute name, or "" where e has none.
func (e ManifestElement) Attr(name string) string {
	for _, a := range e.Attrs {
		if a.Name == name {
			return a.Value
		}
	}
	return ""
}

func (e ManifestElement) equal(o ManifestElement) bool {
	return e.Tag == o.Tag && e.In == o.In && e.Raw == o.Raw && e.From == o.From && e.Imported == o.Imported && e.Text == o.Text && e.Pos == o.Pos && slices.Equal(e.Attrs, o.Attrs) &&
		slices.EqualFunc(e.Children, o.Children, ManifestElement.equal)
}

// LibraryProps names the props of a component whose instances each name a
// Maven library. JVM is the prop saying the library needs the JVM tools, or
// empty for a component that has none.
type LibraryProps struct{ Coord, SHA256, JVM string }

// NoLibraryFile is the sha256 of a coordinate that publishes no file of its
// own: a multiplatform library's root, whose android library is another
// coordinate, written beside it. A Gradle project still names it.
const NoLibraryFile = "none"

// AndroidLibrary is one android.library node: the coordinate and the hash it
// was written with, and where.
type AndroidLibrary struct {
	// Coord is group:artifact:version, as written: a build declines one
	// that is not.
	Coord string
	// SHA256 is the hash of the library's file, in hex, or empty where the
	// node left it out.
	SHA256 string `json:",omitempty"`
	// JVM says the native kotlinc cannot build against the library, so a
	// gradle-free build that reaches the node runs the JVM tools.
	JVM bool `json:",omitempty"`
	// Pos is where the node is written.
	Pos ast.Pos `json:"-"`
}

// AndroidService is a service an android app's manifest declares: what one
// #[android.service] says.
type AndroidService struct {
	// Class is the service's class, in the app's package where it starts
	// with a dot.
	Class string
	// ForegroundServiceType is the manifest's android:foregroundServiceType,
	// or empty for a service that is never a foreground one.
	ForegroundServiceType string `json:",omitempty"`
	// Action is the action of the service's intent filter, or empty for a
	// service that has none.
	Action string `json:",omitempty"`
	// Exported is whether another app may bind the service.
	Exported bool `json:",omitempty"`
}

// ManifestSelf is the tag of manifest.self, which is no XML element: it says
// more of the entry of the class component around it.
const ManifestSelf = "self"

// ManifestRoot and ManifestApplication are the tags of the portals
// manifest.root and manifest.application, which are no entries of their own:
// what one holds is an entry of the <manifest> or of the <application>.
// ManifestXML is the tag of xml.element, whose element's is its `tag` prop.
const (
	ManifestRoot        = "portal:root"
	ManifestApplication = "portal:application"
	ManifestXML         = "xml"
)

// ClassEntry is one manifest.self node. Kind and Class are the kind and the
// class of the nearest class component around it (HostClass), empty where the
// program writes none: the activity the app is shown in is then the build's
// to name.
type ClassEntry struct {
	Kind, Class string `json:",omitempty"`
	Entry       ManifestElement
}

func (e ClassEntry) equal(o ClassEntry) bool {
	return e.Kind == o.Kind && e.Class == o.Class && e.Entry.equal(o.Entry)
}

// NoteReachedMarks records on pkg what the declarations its body reaches
// carry, following each call into the func it calls and each node into the
// component it instantiates. It adds to what is there, so a later phase may
// note again. platform and language are the target whose overrides are read.
func NoteReachedMarks(pkg *Package, platform, language string) {
	seen := map[Symbol]bool{}
	var visit func(n Node) error
	addService := func(s AndroidService) {
		if !slices.Contains(pkg.Reached.Services, s) {
			pkg.Reached.Services = append(pkg.Reached.Services, s)
		}
	}
	addPermissions := func(ps []string) {
		for _, p := range ps {
			if !slices.Contains(pkg.Reached.Permissions, p) {
				pkg.Reached.Permissions = append(pkg.Reached.Permissions, p)
			}
		}
	}
	note := func(info *DeclInfo) {
		for _, s := range info.Services {
			addService(s)
		}
		addPermissions(info.Permissions)
		for _, e := range info.MarkedManifest(pkg) {
			pkg.Reached.declare(e)
		}
		for _, src := range info.KtSources {
			if !slices.ContainsFunc(pkg.Reached.KtSources, func(o KtSource) bool { return o.Key == src.Key }) {
				pkg.Reached.KtSources = append(pkg.Reached.KtSources, src)
			}
		}
	}
	// Whether a node reached is a manifest declaration, which are then read an
	// instance at a time.
	declares := false
	classes := classNames{pkg: pkg}
	mr := manifestReach{pkg: pkg, platform: platform, language: language, holds: map[Symbol]bool{}, walked: map[Symbol]bool{}, called: map[*Func]bool{}, slots: map[*Component]map[string]*HostClass{}}
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(pkg); fn != nil && !seen[fn] {
				seen[fn] = true
				note(&fn.DeclInfo)
				switch fn.Intrinsic {
				case AndroidIntentIntrinsic:
					pkg.Reached.Intents = true
				case AndroidResIDIntrinsic:
					pkg.Reached.ResIDs = true
				}
				if def := LookupIntrinsic(fn.Intrinsic); def != nil {
					addPermissions(def.Permissions)
				}
				return Walk(fn.Block, visit)
			}
		case *NodeInst:
			c := x.Component.In(pkg)
			if c == nil {
				break
			}
			if c.LibraryProps != nil {
				// Kept as written where it is no coordinate, for the build
				// to decline naming it.
				lib := AndroidLibrary{}
				var ok, hashed bool
				lib.Coord, ok = constString(pkg, x.Prop(c.LibraryProps.Coord), nil)
				hashed = true
				if h := x.Prop(c.LibraryProps.SHA256); h != nil {
					lib.SHA256, hashed = constString(pkg, h, nil)
				}
				// The prop's default where the node leaves it out, which is a
				// constant as the prop is.
				forced := true
				if name := c.LibraryProps.JVM; name != "" {
					if p := c.PropNamed(name); p != nil {
						lib.JVM, forced = constBool(pkg, x.PropValue(p), nil)
					}
				}
				if x.AST != nil {
					if pos := x.AST.StmtPos(); pos != nil {
						lib.Pos = *pos
					}
				}
				switch {
				case !ok || !hashed || !forced:
					pkg.Reached.UnreadLibrary = true
				case !slices.Contains(pkg.Reached.Libraries, lib):
					pkg.Reached.Libraries = append(pkg.Reached.Libraries, lib)
				}
			}
			if c.HostClass != nil && c.HostClass.NameProp != "" {
				c = classes.name(x, c)
			}
			declares = declares || c.ManifestTag != ""
			if !seen[c] {
				seen[c] = true
				note(&c.DeclInfo)
				// A service component is its own manifest entry, where it is
				// rendered: it draws nothing, and the lowering drops the node.
				if c.HostClass != nil && c.HostClass.Kind == "service" {
					addService(AndroidService{Class: "." + c.HostClass.Name})
				}
				if c.HostClass != nil && c.HostClass.Kind == "receiver" && !slices.Contains(pkg.Reached.Receivers, c.HostClass.Name) {
					pkg.Reached.Receivers = append(pkg.Reached.Receivers, c.HostClass.Name)
				}
				// What a target's override calls is read once it is lowered: a
				// branch of it that folds away needs no permission. Only what it
				// declares, whose nodes lowering drops, is read here.
				declares = declares || len(c.Stmts) == 0 && mr.reaches(c)
				return Walk(c.Stmts, visit)
			}
		}
		return nil
	}
	from := func(visit func(Node) error) {
		_ = Walk(pkg.Body, visit)
		if root := pkg.RootDecl(); root != nil {
			_ = Walk(root.Stmts, visit)
		}
		for _, v := range pkg.Vars {
			_ = Walk(v.Init, visit)
		}
	}
	from(visit)
	classes.retype()
	if declares {
		from(mr.visit(nil, nil))
	}
}

// manifestReach reads the manifest declarations a program reaches, once per
// instance of the component each is written in: a component's props are what
// the node rendering it gives them, so one rendered twice may declare two
// entries.
type manifestReach struct {
	pkg *Package
	// platform and language are the target whose overrides are read.
	platform, language string
	// holds memoizes reaches, for the components and the funcs it walks, and
	// walked is what the walk under way has been through, kept to be reused.
	holds, walked map[Symbol]bool
	// called are the funcs walked: a call binds nothing a declaration reads.
	called map[*Func]bool
	// slots memoizes slotClasses.
	slots map[*Component]map[string]*HostClass
}

// body is what c renders on the target: its own body, or for a component with
// none its override there, which it is handed only as it is lowered.
func (mr *manifestReach) body(c *Component) []Stmt {
	if len(c.Stmts) == 0 {
		if ov, ok := ComponentOverride(c, mr.platform, mr.language); ok {
			return ov.Stmts
		}
	}
	return c.Stmts
}

// visit is the callback of a walk of statements whose props in binds. A
// declaration holds its children, so the walk does not descend into one; a
// component is walked under what its node binds; and what a caller writes in
// a component's slot is the caller's, read under in. class is the nearest
// class component around the statements, nil for none: a class component's
// body is its own, and what a slot holds is the class's it is inserted in.
func (mr *manifestReach) visit(in *manifestScope, class *HostClass) func(Node) error {
	pkg := mr.pkg
	var visit func(n Node) error
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(pkg); fn != nil && !mr.called[fn] {
				mr.called[fn] = true
				return Walk(fn.Block, mr.visit(nil, class))
			}
		case *For:
			scopes, ok := in.iterations(pkg, x)
			if !ok {
				// Its body is read once, its variables unbound: a declaration
				// reading one is declined, and any other is what it says.
				return nil
			}
			_ = Walk(x.Iter, visit)
			for _, each := range scopes {
				_ = Walk(x.Body, mr.visit(each, class))
			}
			if len(scopes) == 0 {
				_ = Walk(x.Else, visit)
			}
			return SkipDir
		case *NodeInst:
			c := x.Component.In(pkg)
			switch {
			case c == nil:
			case c.ManifestTag != "":
				e := mr.element(x, c, nil, in)
				if e.Tag == ManifestSelf {
					self := ClassEntry{Entry: e}
					if class != nil {
						self.Kind, self.Class = class.Kind, class.Name
					}
					if !slices.ContainsFunc(pkg.Reached.Selves, self.equal) {
						pkg.Reached.Selves = append(pkg.Reached.Selves, self)
					}
					return SkipDir
				}
				mr.declare(e)
				return SkipDir
			default:
				if !in.expanding(c) && mr.reaches(c) {
					own := class
					if c.HostClass != nil {
						own = c.HostClass
					}
					_ = Walk(mr.body(c), mr.visit(in.bind(pkg, x, c), own))
				}
				shown := mr.slotClasses(c)
				if len(shown) == 0 {
					return nil
				}
				// What the node hands its slots stands in the class the
				// component inserts each in.
				for p := range x.ValueProps() {
					_ = Walk(p.Value, visit)
				}
				for h := range x.Handlers() {
					_ = Walk(h.Func().Block, visit)
				}
				under := func(slot string) func(Node) error {
					if hc := shown[slot]; hc != nil {
						return mr.visit(in, hc)
					}
					return visit
				}
				_ = Walk(x.Children, under(""))
				for _, name := range SlotNames(x.Slots) {
					if sc := x.Slots[name]; sc != nil {
						_ = Walk(sc.Body, under(name))
					}
				}
				return SkipDir
			}
		}
		return nil
	}
	return visit
}

// declare records e, or what e holds where it is a portal: each an entry of the
// level the portal is, and an application's own attributes an entry for the
// <application>.
func (mr *manifestReach) declare(e ManifestElement) {
	entries := []ManifestElement{e}
	if e.portal() {
		entries = e.Children
		for i := range entries {
			entries[i].In = e.Tag
		}
		if len(e.Attrs) > 0 {
			entries = append(entries, ManifestElement{Tag: "application", Attrs: e.Attrs, In: e.Tag, Raw: true, Imported: e.Imported, Pos: e.Pos})
		}
	}
	for _, e := range entries {
		mr.pkg.Reached.declare(e)
	}
}

// declare adds e to the entries or the files reached, once.
func (r *ReachedMarks) declare(e ManifestElement) {
	to := &r.Manifest
	if e.File() {
		to = &r.Files
	}
	if !slices.ContainsFunc(*to, e.equal) {
		*to = append(*to, e)
	}
}

// slotClasses is the class component each of c's slots is inserted in, by the
// slot's name, "" for the rest slot: c's own class, or that of a component
// its body renders around the insertion, the nearest. A slot in none has no
// entry, and is in whatever class c is.
func (mr *manifestReach) slotClasses(c *Component) map[string]*HostClass {
	if out, ok := mr.slots[c]; ok {
		return out
	}
	// A component holding itself in its own slot reads its table empty.
	mr.slots[c] = nil
	var out map[string]*HostClass
	var visit func(class *HostClass) func(Node) error
	visit = func(class *HostClass) func(Node) error {
		return func(n Node) error {
			switch x := n.(type) {
			case *SlotInst:
				name := x.Name
				if x.Rest {
					name = ""
				}
				if class != nil && out[name] == nil {
					if out == nil {
						out = map[string]*HostClass{}
					}
					out[name] = class
				}
			case *NodeInst:
				cc := x.Component.In(mr.pkg)
				if cc == nil {
					return nil
				}
				shown := mr.slotClasses(cc)
				under := func(slot string) *HostClass {
					if hc := shown[slot]; hc != nil {
						return hc
					}
					return class
				}
				_ = Walk(x.Children, visit(under("")))
				for _, name := range SlotNames(x.Slots) {
					if sc := x.Slots[name]; sc != nil {
						_ = Walk(sc.Body, visit(under(name)))
					}
				}
				return SkipDir
			}
			return nil
		}
	}
	_ = Walk(mr.body(c), visit(c.HostClass))
	mr.slots[c] = out
	return out
}

// DeclaresOnly reports whether each of stmts is a node that draws nothing and
// only says what the app is built with or declares: a library, a manifest
// declaration, or a component or a loop holding only those.
func DeclaresOnly(pkg *Package, stmts []Stmt) bool {
	return declaresOnly(pkg, stmts, map[*Component]bool{})
}

func declaresOnly(pkg *Package, stmts []Stmt, within map[*Component]bool) bool {
	for _, s := range stmts {
		if loop, ok := s.(*For); ok {
			if !declaresOnly(pkg, loop.Body, within) || !declaresOnly(pkg, loop.Else, within) {
				return false
			}
			continue
		}
		x, ok := s.(*NodeInst)
		if !ok {
			return false
		}
		c := x.Component.In(pkg)
		switch {
		case c == nil || within[c]:
			return false
		case c.ManifestTag != "" || c.LibraryProps != nil:
			continue
		case len(c.Stmts) == 0 || c.HostClass != nil || len(c.Vars) > 0:
			return false
		}
		within[c] = true
		if !declaresOnly(pkg, c.Stmts, within) {
			return false
		}
		delete(within, c)
	}
	return true
}

// reaches reports whether c's body reaches a manifest declaration, through
// the components it renders and the funcs it calls.
func (mr *manifestReach) reaches(c *Component) bool {
	if held, ok := mr.holds[c]; ok {
		return held
	}
	// A component met again on the way answers nothing of itself: what the
	// walk found is c's alone, and only a walk that found nothing says as much
	// of every component it went through.
	walked := mr.walked
	clear(walked)
	walked[c] = true
	found := false
	var visit func(n Node) error
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			fn := x.Func.In(mr.pkg)
			if fn == nil || len(fn.Block) == 0 || walked[fn] {
				break
			}
			if _, known := mr.holds[fn]; !known {
				walked[fn] = true
				return Walk(fn.Block, visit)
			}
		case *NodeInst:
			cc := x.Component.In(mr.pkg)
			if cc == nil {
				break
			}
			held, known := mr.holds[cc]
			if cc.ManifestTag != "" || held {
				found = true
				return SkipAll
			}
			if !known && !walked[cc] {
				walked[cc] = true
				return Walk(mr.body(cc), visit)
			}
		}
		return nil
	}
	_ = Walk(mr.body(c), visit)
	mr.holds[c] = found
	if !found {
		for sym := range walked {
			mr.holds[sym] = false
		}
	}
	return found
}

// held appends to e the declarations of the nodes in stmts, read under in:
// a declaration's own children, or the body of a wrapper among them.
func (mr *manifestReach) held(e *ManifestElement, stmts []Stmt, in *manifestScope) {
	pkg := mr.pkg
	// A portal is no declaration, so what it holds says its own `from`.
	parent := e
	if e.portal() {
		parent = nil
	}
	for _, s := range stmts {
		if loop, ok := s.(*For); ok {
			scopes, ok := in.iterations(pkg, loop)
			if !ok {
				// How many children the declaration has is not known here.
				pkg.Reached.UnreadManifest = true
				mr.held(e, loop.Body, in)
				continue
			}
			for _, each := range scopes {
				mr.held(e, loop.Body, each)
			}
			if len(scopes) == 0 {
				mr.held(e, loop.Else, in)
			}
			continue
		}
		child, ok := s.(*NodeInst)
		var cc *Component
		if ok {
			cc = child.Component.In(pkg)
		}
		switch {
		case cc != nil && (manifestPortal(cc.ManifestTag) || manifestFile(cc.ManifestTag)):
			// A portal lifts what it holds out of whatever it stands in, and a
			// file is of no declaration.
			mr.declare(mr.element(child, cc, nil, in))
		case cc != nil && cc.ManifestTag != "":
			e.Children = append(e.Children, mr.element(child, cc, parent, in))
		case cc != nil && !in.expanding(cc) && manifestWrapper(pkg, cc, nil):
			// What the wrapper holds is e's, its props what child gives them.
			mr.held(e, cc.Stmts, in.bind(pkg, child, cc))
		default:
			// A wrapper already being read, written in itself, is a cycle:
			// no manifest holds it.
			pkg.Reached.UnheldManifestChild = true
		}
	}
}

// element is the declaration x, a node of c, says. parent is the declaration
// x is written in, whose `from` is x's whatever x says of its own; nil for
// one written on its own. in binds the props of the wrappers x is written
// in; nil outside one.
func (mr *manifestReach) element(x *NodeInst, c *Component, parent *ManifestElement, in *manifestScope) ManifestElement {
	pkg := mr.pkg
	by, writer := in.writer(x)
	e := ManifestElement{Tag: c.ManifestTag, Raw: c.ManifestTag == ManifestXML, Imported: writer != nil && writer != pkg}
	if parent != nil {
		e.From = parent.From
	}
	if by.AST != nil {
		if pos := by.AST.StmtPos(); pos != nil {
			e.Pos = *pos
		}
	}
	for p := range c.ValueProps() {
		// A bool the node leaves out says nothing, as an empty string does:
		// its default, false, is no answer to a library's true. So does one a
		// wrapper's prop hands it that the wrapper's node leaves out.
		v := x.PropValue(p)
		if p.Holds() != nil && p.Holds().Kind == TypeBool && (!propWritten(x, p.Name) || !in.written(pkg, v)) {
			continue
		}
		if p.Holds() != nil && p.Holds().Kind == TypeMap {
			attrs, ok := constAttrs(pkg, v, in)
			if !ok {
				pkg.Reached.UnreadManifest = true
			}
			e.Attrs = append(e.Attrs, attrs...)
			continue
		}
		var value string
		var ok bool
		switch {
		case p.Holds() == nil:
		case p.Holds().Kind == TypeBool:
			var b bool
			b, ok = constBool(pkg, v, in)
			value = strconv.FormatBool(b)
		case p.Holds().Kind == TypeInt:
			var i int
			i, ok = constIntOf(pkg, v, in)
			value = strconv.Itoa(i)
		default:
			value, ok = constString(pkg, v, in)
		}
		switch {
		case !ok:
			pkg.Reached.UnreadManifest = true
		case p.Name == "tag" && e.Raw:
			e.Tag = value
		case p.Name == "text" && e.Raw:
			e.Text = value
		case p.Name == "src" && e.File():
			e.Attrs = append(e.Attrs, ManifestAttr{Name: p.Name, Value: value})
			// Beside whoever wrote the name, not the wrapper that handed it on.
			_, from := in.resolve(pkg, v)
			e.Data, e.NoData = readBeside(from.source(pkg), value)
		case p.Name == "from":
			if parent == nil {
				e.From = value
			}
		default:
			e.Attrs = append(e.Attrs, ManifestAttr{Name: p.Name, Value: value})
		}
	}
	mr.held(&e, x.Children, in)
	return e
}

// propWritten reports whether the node was written giving the prop name a
// value. The checker supplies a value for every prop the node left out
// (NodeInst.Props), so only the source tells, and one written with a positional
// argument is read as writing every prop.
func propWritten(x *NodeInst, name string) bool {
	var args []ast.ArgOrEventHandler
	switch a := x.AST.(type) {
	case *ast.VisualNode:
		args = a.Args.Args
	case *ast.CallStmt:
		if a.Call == nil {
			return true
		}
		args = a.Call.Args.Args
	default:
		// One the checker makes itself, the activity around a bare
		// android.app's window, holds only what it says.
		return x.Prop(name) != nil
	}
	for _, arg := range args {
		if arg, ok := arg.(ast.Arg); ok && (arg.Name == "" || arg.Name == name) {
			return true
		}
	}
	return false
}

// manifestScope binds what a manifest declaration may read of where it is
// written: the props of a component it is in, a wrapper of one or any other,
// to what the component's node gives them, or the variables of a loop it is in
// to one iteration's. nil is outside any.
type manifestScope struct {
	// wrapper is the component whose props are bound, nil for a loop's scope.
	wrapper *Component
	bound   map[Symbol]boundValue
	// outer is what the component's node is itself written in, or what is
	// around the loop.
	outer *manifestScope
	// node is the one rendering wrapper.
	node *NodeInst
	// pkg is the package a const read here was declared in, on a scope that
	// binds nothing.
	pkg *Package
}

// boundValue is what a prop or a loop variable is bound to: the value, a
// prop's default where the node leaves it out, the scope the value is read in,
// and whether the node wrote it.
type boundValue struct {
	value   Expr
	in      *manifestScope
	written bool
}

// bind is the scope c's body is read in where x, a node of c read under in,
// renders it.
func (in *manifestScope) bind(pkg *Package, x *NodeInst, c *Component) *manifestScope {
	bound := make(map[Symbol]boundValue, len(c.Props))
	for p := range c.ValueProps() {
		if p.Sym != nil {
			bound[p.Sym] = boundValue{value: x.PropValue(p), in: in, written: propWritten(x, p.Name)}
		}
	}
	return &manifestScope{wrapper: c, node: x, bound: bound, outer: in}
}

// source is the package whose source is read under in, pkg's own outside any
// other's.
func (in *manifestScope) source(pkg *Package) *Package {
	for ; in != nil; in = in.outer {
		switch {
		case in.pkg != nil:
			return in.pkg
		case in.wrapper != nil && in.wrapper.Pkg != nil:
			return in.wrapper.Pkg
		}
	}
	return pkg
}

// readBeside is the file name of pkg's directory, or why there is none.
func readBeside(pkg *Package, name string) (data []byte, failed string) {
	if pkg.ReadBeside == nil {
		return nil, "the package naming it has no directory"
	}
	data, err := pkg.ReadBeside(name)
	if err != nil {
		return nil, err.Error()
	}
	return data, ""
}

// writer is the node the declaration x, read under in, was written as, and the
// package of the component it stands in, nil for none. A library component is
// spelling for whoever renders it (res.color, android.launcher), so what one
// holds was written where the node rendering it is.
func (in *manifestScope) writer(x *NodeInst) (*NodeInst, *Package) {
	for ; in != nil; in = in.outer {
		switch {
		case in.wrapper == nil:
		case in.wrapper.Pkg == nil || !in.wrapper.Pkg.Library:
			return x, in.wrapper.Pkg
		default:
			x = in.node
		}
	}
	return x, nil
}

// MarkedManifest are the manifest entries d's marks say, as a program
// building pkg holds them.
func (d *DeclInfo) MarkedManifest(pkg *Package) []ManifestElement {
	if len(d.Manifest) == 0 || d.Pkg == pkg {
		return d.Manifest
	}
	out := slices.Clone(d.Manifest)
	for i := range out {
		out[i].Imported = true
	}
	return out
}

// iterations are the scopes x's body is read in, one for each iteration, where
// x, read under in, is over a list written out or a const one stands behind; ok
// is false for any other loop.
func (in *manifestScope) iterations(pkg *Package, x *For) (scopes []*manifestScope, ok bool) {
	if x.Iter == nil || x.RefElem {
		return nil, false
	}
	iter, from := in.resolve(pkg, x.Iter)
	list, ok := iter.(*ListLit)
	if !ok {
		return nil, false
	}
	elems, ok := from.elements(pkg, list)
	if !ok {
		return nil, false
	}
	for i, el := range elems {
		el.written = true
		bound := map[Symbol]boundValue{}
		elem := x.KeySym
		if x.ValueSym != nil {
			elem = x.ValueSym
			if x.KeySym != nil {
				at := &Literal{Type: &Type{Kind: TypeInt}, Value: strconv.Itoa(i)}
				bound[Of(pkg, x.KeySym)] = boundValue{value: at, written: true}
			}
		}
		if elem != nil {
			bound[Of(pkg, elem)] = el
		}
		scopes = append(scopes, &manifestScope{bound: bound, outer: in})
	}
	return scopes, true
}

// elements are the elements of list, read under in, those of a list spread in
// it among them; ok is false where one spread is not written out.
func (in *manifestScope) elements(pkg *Package, list *ListLit) (elems []boundValue, ok bool) {
	for _, el := range list.Elems {
		sp, spread := el.(*Spread)
		if !spread {
			elems = append(elems, boundValue{value: el, in: in})
			continue
		}
		inner, from := in.resolve(pkg, sp.Operand)
		il, ok := inner.(*ListLit)
		if !ok {
			return nil, false
		}
		more, ok := from.elements(pkg, il)
		if !ok {
			return nil, false
		}
		elems = append(elems, more...)
	}
	return elems, true
}

// expanding reports whether c is a wrapper being read, in or around in: a
// wrapper written, through declarations, in itself.
func (in *manifestScope) expanding(c *Component) bool {
	for ; in != nil; in = in.outer {
		if in.wrapper == c {
			return true
		}
	}
	return false
}

// wrapperPath is the wrappers manifestWrapper is asking about, innermost
// first.
type wrapperPath struct {
	c  *Component
	up *wrapperPath
}

// lookup is what e, a read of a wrapper's prop or of a loop's variable, is
// bound to. A loop's body reads what is around the loop too; a component's
// reads only its own props.
func (in *manifestScope) lookup(pkg *Package, e Expr) (boundValue, bool) {
	x, ok := e.(*Ident)
	if !ok || in == nil {
		return boundValue{}, false
	}
	sym := x.Sym.In(pkg)
	if sym == nil {
		return boundValue{}, false
	}
	for ; in != nil; in = in.outer {
		if b, ok := in.bound[sym]; ok {
			return b, true
		}
		if in.wrapper != nil {
			break
		}
	}
	return boundValue{}, false
}

// resolve is the expression e stands for, and the scope that is read in: what
// a prop or a loop variable is bound to, what a const holds, and the field of
// a struct literal any of those is. An expression that stands for nothing else
// is itself.
func (in *manifestScope) resolve(pkg *Package, e Expr) (Expr, *manifestScope) {
	if b, ok := in.lookup(pkg, e); ok {
		return b.in.resolve(pkg, b.value)
	}
	switch x := e.(type) {
	case *Ident:
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			from := v.Pkg
			if from == nil {
				from = in.source(pkg)
			}
			return (&manifestScope{pkg: from}).resolve(pkg, v.Init)
		}
	case *Select:
		of, from := in.resolve(pkg, x.Operand)
		if lit, ok := of.(*StructLit); ok {
			if f := lit.Field(x.Field); f != nil {
				return from.resolve(pkg, f)
			}
		}
	}
	return e, in
}

// written reports whether e says something: false only where it reads a
// wrapper's prop the wrapper's node left out, through every wrapper between.
func (in *manifestScope) written(pkg *Package, e Expr) bool {
	b, ok := in.lookup(pkg, e)
	if !ok {
		return true
	}
	return b.written && b.in.written(pkg, b.value)
}

// manifestWrapper reports whether c stands in a manifest declaration as what
// it holds: a component whose body is one node or more, each of a
// declaration or of another such wrapper, or a loop over those. path is the
// wrappers asked about around c: one that holds itself, through any others, is
// none.
func manifestWrapper(pkg *Package, c *Component, path *wrapperPath) bool {
	if len(c.Stmts) == 0 {
		return false
	}
	for p := path; p != nil; p = p.up {
		if p.c == c {
			return false
		}
	}
	return manifestWraps(pkg, c.Stmts, &wrapperPath{c: c, up: path})
}

func manifestWraps(pkg *Package, stmts []Stmt, path *wrapperPath) bool {
	for _, s := range stmts {
		switch x := s.(type) {
		case *For:
			if !manifestWraps(pkg, x.Body, path) || !manifestWraps(pkg, x.Else, path) {
				return false
			}
		case *NodeInst:
			cc := x.Component.In(pkg)
			if cc == nil || cc.ManifestTag == "" && !manifestWrapper(pkg, cc, path) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// constBool is the bool e, read under in, stands for (resolve) where that is a
// literal, `true` and `false` among them: each is declared as a comparison of
// two literals, and nothing has folded it yet.
func constBool(pkg *Package, e Expr, in *manifestScope) (value, ok bool) {
	e, _ = in.resolve(pkg, e)
	switch x := e.(type) {
	case *Literal:
		if x.Type != nil && x.Type.Kind == TypeBool {
			return x.Value == "true", true
		}
	case *Binary:
		l, lok := x.Left.(*Literal)
		r, rok := x.Right.(*Literal)
		if !lok || !rok {
			break
		}
		switch x.Op {
		case ast.BinEq:
			return l.Value == r.Value, true
		case ast.BinNeq:
			return l.Value != r.Value, true
		}
	}
	return false, false
}

// constIntOf is the int e, read under in, stands for (resolve) where that is a
// literal (constInt).
func constIntOf(pkg *Package, e Expr, in *manifestScope) (int, bool) {
	e, _ = in.resolve(pkg, e)
	return constInt(e)
}

// constString is the string e, read under in, stands for (resolve) where that
// is a literal, or several added together.
func constString(pkg *Package, e Expr, in *manifestScope) (string, bool) {
	e, in = in.resolve(pkg, e)
	switch x := e.(type) {
	case *Literal:
		if x.Type != nil && x.Type.Kind == TypeString {
			return x.Value, true
		}
	case *Binary:
		// What an interpolation is, and a concatenation written out.
		if x.Op != ast.BinAdd {
			break
		}
		l, lok := constString(pkg, x.Left, in)
		r, rok := constString(pkg, x.Right, in)
		return l + r, lok && rok
	}
	return "", false
}

// constAttrs are the entries of e, read under in, a map written out or a const
// one stands behind, in the order written.
func constAttrs(pkg *Package, e Expr, in *manifestScope) ([]ManifestAttr, bool) {
	e, in = in.resolve(pkg, e)
	m, ok := e.(*MapLitIR)
	if !ok {
		return nil, false
	}
	var out []ManifestAttr
	for _, en := range m.Entries {
		name, nok := constString(pkg, en.Key, in)
		value, vok := constString(pkg, en.Value, in)
		if !nok || !vok {
			return nil, false
		}
		out = append(out, ManifestAttr{Name: name, Value: value})
	}
	return out, true
}
