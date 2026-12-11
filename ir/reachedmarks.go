package ir

import (
	"slices"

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
// was written with, and where, for the tool that writes a hash left out.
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
	visit = func(n Node) error {
		switch x := n.(type) {
		case *Call:
			if fn := x.Func.In(pkg); fn != nil && !seen[fn] {
				seen[fn] = true
				note(&fn.DeclInfo)
				return Walk(fn.Block, visit)
			}
		case *NodeInst:
			if c := x.Component.In(pkg); c != nil && c.LibraryProps != nil {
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
			if c := x.Component.In(pkg); c != nil && !seen[c] {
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
