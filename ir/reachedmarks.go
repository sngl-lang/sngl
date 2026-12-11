package ir

import (
	"slices"
	"strconv"

	"duckfam.us/sngl/ast"
)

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
	// Manifest are the manifest declarations reached (a node of a component
	// marked #[manifest.element]), each as written and in the order found:
	// merging the ones that name one entry is the build's.
	Manifest []ManifestElement `json:",omitempty"`
	// UnreadManifest says a reached manifest declaration holds a prop that is
	// no constant read here, for the build to decline rather than leave it
	// out.
	UnreadManifest bool `json:",omitempty"`
	// UnheldManifestChild says a reached manifest declaration holds a child
	// that is no manifest declaration, which no manifest entry holds.
	UnheldManifestChild bool `json:",omitempty"`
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
	note := func(info *DeclInfo) {
		for _, s := range info.Services {
			addService(s)
		}
	}
	// The manifest declarations written in another: each is its parent's
	// child, and not an entry of its own when the walk comes to it.
	// Made at the first, as most programs write none.
	var nested map[*NodeInst]bool
	// parent is the declaration x is written in, whose `from` is x's
	// whatever x says of its own; nil for one written on its own.
	var element func(x *NodeInst, c *Component, parent *ManifestElement) ManifestElement
	element = func(x *NodeInst, c *Component, parent *ManifestElement) ManifestElement {
		e := ManifestElement{Tag: c.ManifestTag}
		if parent != nil {
			e.From = parent.From
		}
		if x.AST != nil {
			if pos := x.AST.StmtPos(); pos != nil {
				e.Pos = *pos
			}
		}
		for _, p := range c.Props {
			// A bool the node leaves out says nothing, as an empty string
			// does: its default, false, is no answer to a library's true.
			if p.Type != nil && p.Type.Kind == TypeBool && !propWritten(x, p.Name) {
				continue
			}
			var value string
			var ok bool
			switch v := x.PropValue(p); {
			case p.Type == nil:
			case p.Type.Kind == TypeBool:
				var b bool
				b, ok = constBool(pkg, v)
				value = strconv.FormatBool(b)
			case p.Type.Kind == TypeInt:
				var i int
				i, ok = constIntOf(pkg, v)
				value = strconv.Itoa(i)
			default:
				value, ok = constString(pkg, v)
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
		for _, s := range x.Children {
			child, ok := s.(*NodeInst)
			var cc *Component
			if ok {
				cc = child.Component.In(pkg)
			}
			if cc == nil || cc.ManifestTag == "" {
				pkg.Reached.UnheldManifestChild = true
				continue
			}
			if nested == nil {
				nested = map[*NodeInst]bool{}
			}
			nested[child] = true
			e.Children = append(e.Children, element(child, cc, &e))
		}
		return e
	}
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(pkg); fn != nil && !seen[fn] {
				seen[fn] = true
				note(&fn.DeclInfo)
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
				lib.Coord, ok = constString(pkg, x.Prop(c.LibraryProps.Coord))
				hashed = true
				if h := x.Prop(c.LibraryProps.SHA256); h != nil {
					lib.SHA256, hashed = constString(pkg, h)
				}
				// The prop's default where the node leaves it out, which is a
				// constant as the prop is.
				forced := true
				if name := c.LibraryProps.JVM; name != "" {
					if i := slices.IndexFunc(c.Props, func(p *Prop) bool { return p.Name == name }); i >= 0 {
						lib.JVM, forced = constBool(pkg, x.PropValue(c.Props[i]))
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
			if c.ManifestTag != "" && !nested[x] {
				e := element(x, c, nil)
				if !slices.ContainsFunc(pkg.Reached.Manifest, e.equal) {
					pkg.Reached.Manifest = append(pkg.Reached.Manifest, e)
				}
			}
			if !seen[c] {
				seen[c] = true
				note(&c.DeclInfo)
				// A service component is its own manifest entry, where it is
				// rendered: it draws nothing, and the lowering drops the node.
				if c.HostClass != nil && c.HostClass.Kind == "service" {
					addService(c.HostClass.Service)
				}
				return Walk(c.Stmts, visit)
			}
		}
		return nil
	}
	_ = Walk(pkg.Body, visit)
	if root := pkg.RootDecl(); root != nil {
		_ = Walk(root.Stmts, visit)
	}
	for _, v := range pkg.Vars {
		_ = Walk(v.Init, visit)
	}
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

// constBool is the bool e is where it is a literal or a const one stands
// behind, `true` and `false` among them: each is declared as a comparison of
// two literals, and nothing has folded it yet.
func constBool(pkg *Package, e Expr) (value, ok bool) {
	switch x := e.(type) {
	case *Literal:
		if x.Type != nil && x.Type.Kind == TypeBool {
			return x.Value == "true", true
		}
	case *Ident:
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			return constBool(pkg, v.Init)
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
// one stands behind.
func constIntOf(pkg *Package, e Expr) (int, bool) {
	if x, ok := e.(*Ident); ok {
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			return constIntOf(pkg, v.Init)
		}
		return 0, false
	}
	return constInt(e)
}

// constString is the string e is where it is a literal or a const one
// stands behind.
func constString(pkg *Package, e Expr) (string, bool) {
	switch x := e.(type) {
	case *Literal:
		if x.Type != nil && x.Type.Kind == TypeString {
			return x.Value, true
		}
	case *Ident:
		if v, ok := x.Sym.In(pkg).(*Var); ok && v.IsConst && v.Init != nil {
			return constString(pkg, v.Init)
		}
	case *Binary:
		// What an interpolation is, and a concatenation written out.
		if x.Op != ast.BinAdd {
			break
		}
		l, lok := constString(pkg, x.Left)
		r, rok := constString(pkg, x.Right)
		return l + r, lok && rok
	}
	return "", false
}
