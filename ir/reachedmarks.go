package ir

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
)

// AndroidIntentIntrinsic is the intrinsic id of `android.intent`, whose
// reach the build notes (ReachedMarks.Intents).
const AndroidIntentIntrinsic = "android:intent"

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
	// Services are the #[android.service] declarations, and the service
	// components (HostClass.Service) rendered.
	Services []AndroidService `json:",omitempty"`
	// Filters are the intent filters of the service components rendered
	// (HostClass.Filters), each with the class it is of.
	Filters []ClassFilter `json:",omitempty"`
	// Manifest are the manifest declarations reached (a node of a component
	// marked #[manifest.element]), each as written and in the order found:
	// merging the ones that name one entry is the build's.
	Manifest []ManifestElement `json:",omitempty"`
	// Selves are the manifest.self nodes reached, each with the class component
	// it is written in or shown in: what they say of its entry.
	Selves []ClassEntry `json:",omitempty"`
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
	// From is the Maven library that brought the declaration, as
	// group:module:version, or "" for one written by hand. A child's is its
	// parent's.
	From string `json:",omitempty"`
	// Pos is where the node is written.
	Pos ast.Pos `json:"-"`
}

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
	return e.Tag == o.Tag && e.From == o.From && e.Pos == o.Pos && slices.Equal(e.Attrs, o.Attrs) &&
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

// ClassFilter is an intent filter of a service component: Class is the
// service's, as AndroidService.Class spells it.
type ClassFilter struct {
	Class  string
	Filter ManifestElement
}

func (f ClassFilter) equal(o ClassFilter) bool {
	return f.Class == o.Class && f.Filter.equal(o.Filter)
}

// NoteReachedMarks records on pkg what the declarations its body reaches
// carry, following each call into the func it calls and each node into the
// component it instantiates. It adds to what is there, so a later phase may
// note again.
func NoteReachedMarks(pkg *Package) {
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
		for _, src := range info.KtSources {
			if !slices.ContainsFunc(pkg.Reached.KtSources, func(o KtSource) bool { return o.Key == src.Key }) {
				pkg.Reached.KtSources = append(pkg.Reached.KtSources, src)
			}
		}
	}
	// Whether a node reached is a manifest declaration, which are then read an
	// instance at a time.
	declares := false
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(pkg); fn != nil && !seen[fn] {
				seen[fn] = true
				note(&fn.DeclInfo)
				if fn.Intrinsic == AndroidIntentIntrinsic {
					pkg.Reached.Intents = true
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
			declares = declares || c.ManifestTag != ""
			if !seen[c] {
				seen[c] = true
				note(&c.DeclInfo)
				// A service component is its own manifest entry, where it is
				// rendered: it draws nothing, and the lowering drops the node.
				if c.HostClass != nil && c.HostClass.Kind == "service" {
					addService(c.HostClass.Service)
					for _, f := range c.HostClass.Filters {
						cf := ClassFilter{Class: c.HostClass.Service.Class, Filter: f}
						if !slices.ContainsFunc(pkg.Reached.Filters, cf.equal) {
							pkg.Reached.Filters = append(pkg.Reached.Filters, cf)
						}
					}
				}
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
	if declares {
		mr := manifestReach{pkg: pkg, holds: map[*Component]bool{}, called: map[*Func]bool{}, slots: map[*Component]map[string]*HostClass{}}
		from(mr.visit(nil, nil))
	}
}

// manifestReach reads the manifest declarations a program reaches, once per
// instance of the component each is written in: a component's props are what
// the node rendering it gives them, so one rendered twice may declare two
// entries.
type manifestReach struct {
	pkg *Package
	// holds memoizes reaches; a component being asked about is there as
	// false, which ends a cycle.
	holds map[*Component]bool
	// called are the funcs walked: a call binds nothing a declaration reads.
	called map[*Func]bool
	// slots memoizes slotClasses.
	slots map[*Component]map[string]*HostClass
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
				if !slices.ContainsFunc(pkg.Reached.Manifest, e.equal) {
					pkg.Reached.Manifest = append(pkg.Reached.Manifest, e)
				}
				return SkipDir
			default:
				if !in.expanding(c) && mr.reaches(c) {
					own := class
					if c.HostClass != nil {
						own = c.HostClass
					}
					_ = Walk(c.Stmts, mr.visit(in.bind(pkg, x, c), own))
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
	_ = Walk(c.Stmts, visit(c.HostClass))
	mr.slots[c] = out
	return out
}

// DeclaresOnly reports whether each of stmts is a node that draws nothing and
// only says what the app is built with or declares: a library, a manifest
// declaration, or a component holding only those.
func DeclaresOnly(pkg *Package, stmts []Stmt) bool {
	return declaresOnly(pkg, stmts, map[*Component]bool{})
}

func declaresOnly(pkg *Package, stmts []Stmt, within map[*Component]bool) bool {
	for _, s := range stmts {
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
	mr.holds[c] = false
	called := map[*Func]bool{}
	var visit func(n Node) error
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(mr.pkg); fn != nil && !called[fn] {
				called[fn] = true
				return Walk(fn.Block, visit)
			}
		case *NodeInst:
			if cc := x.Component.In(mr.pkg); cc != nil && (cc.ManifestTag != "" || mr.reaches(cc)) {
				mr.holds[c] = true
				return SkipAll
			}
		}
		return nil
	}
	_ = Walk(c.Stmts, visit)
	return mr.holds[c]
}

// held appends to e the declarations of the nodes in stmts, read under in:
// a declaration's own children, or the body of a wrapper among them.
func (mr *manifestReach) held(e *ManifestElement, stmts []Stmt, in *manifestScope) {
	pkg := mr.pkg
	for _, s := range stmts {
		child, ok := s.(*NodeInst)
		var cc *Component
		if ok {
			cc = child.Component.In(pkg)
		}
		switch {
		case cc != nil && cc.ManifestTag != "":
			e.Children = append(e.Children, mr.element(child, cc, e, in))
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
	e := ManifestElement{Tag: c.ManifestTag}
	if parent != nil {
		e.From = parent.From
	}
	if x.AST != nil {
		if pos := x.AST.StmtPos(); pos != nil {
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
// (NodeInst.Props), so only the source tells: a node with no source, or
// written with a positional argument, is read as writing every prop.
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
		return true
	}
	for _, arg := range args {
		if arg, ok := arg.(ast.Arg); ok && (arg.Name == "" || arg.Name == name) {
			return true
		}
	}
	return false
}

// manifestScope binds the props of a component a manifest declaration is
// written in, a wrapper of one or any other, to what the component's node
// gives them, within the components that node is itself written in (outer).
// nil is outside any.
type manifestScope struct {
	// wrapper is the component whose props are bound.
	wrapper *Component
	bound   map[*Param]boundProp
	outer   *manifestScope
}

// bind is the scope c's body is read in where x, a node of c read under in,
// renders it.
func (in *manifestScope) bind(pkg *Package, x *NodeInst, c *Component) *manifestScope {
	bound := make(map[*Param]boundProp, len(c.Props))
	for p := range c.ValueProps() {
		if p.Sym != nil {
			bound[p.Sym] = boundProp{value: x.PropValue(p), written: propWritten(x, p.Name)}
		}
	}
	return &manifestScope{wrapper: c, bound: bound, outer: in}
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

// boundProp is what a wrapper's node gives one prop: the value, its default
// where the node leaves it out, and whether the node wrote it.
type boundProp struct {
	value   Expr
	written bool
}

// lookup is what e, a read of a wrapper's prop, is bound to, and the scope
// that value is read in.
func (in *manifestScope) lookup(pkg *Package, e Expr) (boundProp, *manifestScope, bool) {
	if in == nil {
		return boundProp{}, nil, false
	}
	x, ok := e.(*Ident)
	if !ok {
		return boundProp{}, nil, false
	}
	p, ok := x.Sym.In(pkg).(*Param)
	if !ok {
		return boundProp{}, nil, false
	}
	b, ok := in.bound[p]
	return b, in.outer, ok
}

// written reports whether e says something: false only where it reads a
// wrapper's prop the wrapper's node left out, through every wrapper between.
func (in *manifestScope) written(pkg *Package, e Expr) bool {
	b, outer, ok := in.lookup(pkg, e)
	if !ok {
		return true
	}
	return b.written && outer.written(pkg, b.value)
}

// manifestWrapper reports whether c stands in a manifest declaration as what
// it holds: a component whose body is one node or more, each of a
// declaration or of another such wrapper. path is the wrappers asked about
// around c: one that holds itself, through any others, is none.
func manifestWrapper(pkg *Package, c *Component, path *wrapperPath) bool {
	if len(c.Stmts) == 0 {
		return false
	}
	for p := path; p != nil; p = p.up {
		if p.c == c {
			return false
		}
	}
	here := wrapperPath{c: c, up: path}
	for _, s := range c.Stmts {
		x, ok := s.(*NodeInst)
		if !ok {
			return false
		}
		cc := x.Component.In(pkg)
		if cc == nil || cc.ManifestTag == "" && !manifestWrapper(pkg, cc, &here) {
			return false
		}
	}
	return true
}

// constBool is the bool e is where it is a literal or a const one stands
// behind, `true` and `false` among them: each is declared as a comparison of
// two literals, and nothing has folded it yet. A read of a wrapper's prop is
// what in binds it to.
func constBool(pkg *Package, e Expr, in *manifestScope) (value, ok bool) {
	if b, outer, ok := in.lookup(pkg, e); ok {
		return constBool(pkg, b.value, outer)
	}
	switch x := e.(type) {
	case *Literal:
		if x.Type != nil && x.Type.Kind == TypeBool {
			return x.Value == "true", true
		}
	case *Ident:
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			return constBool(pkg, v.Init, nil)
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

// constIntOf is the int e is where it is a literal (constInt) or a const
// one stands behind, or a wrapper's prop in binds to one.
func constIntOf(pkg *Package, e Expr, in *manifestScope) (int, bool) {
	if b, outer, ok := in.lookup(pkg, e); ok {
		return constIntOf(pkg, b.value, outer)
	}
	if x, ok := e.(*Ident); ok {
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			return constIntOf(pkg, v.Init, nil)
		}
		return 0, false
	}
	return constInt(e)
}

// constString is the string e is where it is a literal or a const one
// stands behind, or a wrapper's prop in binds to one.
func constString(pkg *Package, e Expr, in *manifestScope) (string, bool) {
	if b, outer, ok := in.lookup(pkg, e); ok {
		return constString(pkg, b.value, outer)
	}
	switch x := e.(type) {
	case *Literal:
		if x.Type != nil && x.Type.Kind == TypeString {
			return x.Value, true
		}
	case *Ident:
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			return constString(pkg, v.Init, nil)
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
