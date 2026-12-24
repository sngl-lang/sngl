package mavenpkg

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/internal/parser"
)

// pinForm leads what Pin hashes: a change to the form is a change to every
// pin, and is made by changing this too.
const pinForm = "sngl maven pin 2\n"

// Pin is what pins a package's source: the lower-case hex SHA-256 of what it
// declares, in one canonical form -- each library's coordinate, hash and
// whether it needs the JVM tools, and each manifest declaration's tag, the
// bools it writes, false among them, the other props it says that are not at
// their default, the library it is from and its children -- and of nothing
// else. The text's layout, its comments, the order anything is written in
// and whether a string's or an int's default is written out are not in it,
// so a sngl whose formatter or emitter writes the same package differently
// pins it the same, and two people on two versions share a pin (the
// toolchain the import resolves under still moves it: what the closure adds
// to the default combo's libraries is the package). source is a package
// Source wrote: a node of anything else is an error.
func Pin(source string) (string, error) {
	doc, err := parser.Parse("library.sngl", []byte(source))
	if err != nil {
		return "", fmt.Errorf("mavenpkg: the package does not parse: %w", err)
	}
	var p pinned
	for _, s := range doc.Stmts {
		d, ok := s.(*ast.ComponentDecl)
		if !ok {
			continue
		}
		for _, s := range d.Body.Stmts {
			if err := p.add(s); err != nil {
				return "", err
			}
		}
	}
	slices.SortFunc(p.Libs, func(a, b pinLib) int {
		return cmp.Or(cmp.Compare(a.Coord, b.Coord), cmp.Compare(a.SHA256, b.SHA256), cmp.Compare(btoi(a.JVM), btoi(b.JVM)))
	})
	sortPinned(p.Elements)
	data, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(pinForm), data...))
	return hex.EncodeToString(sum[:]), nil
}

type pinned struct {
	Libs     []pinLib `json:",omitempty"`
	Elements []pinEl  `json:",omitempty"`
}

type pinLib struct {
	Coord, SHA256 string
	JVM           bool `json:",omitempty"`
}

type pinEl struct {
	Tag string
	// Attrs are the props said, each [name, value], by name.
	Attrs    [][2]string `json:",omitempty"`
	From     string      `json:",omitempty"`
	Children []pinEl     `json:",omitempty"`
}

// sortPinned puts els, and the children of each, in one order whatever order
// they were written in: by what each is, all of it.
func sortPinned(els []pinEl) {
	for i := range els {
		sortPinned(els[i].Children)
	}
	slices.SortFunc(els, func(a, b pinEl) int {
		ka, _ := json.Marshal(a)
		kb, _ := json.Marshal(b)
		return bytes.Compare(ka, kb)
	})
}

// add reads s, one statement of the package's component.
func (p *pinned) add(s ast.Stmt) error {
	target, args, body, err := pinNode(s)
	if err != nil {
		return err
	}
	if target == "manifest.root" || target == "manifest.application" {
		// A portal says where what it holds goes, which each tag says too: a
		// package written before there were any has the same pin.
		if len(args) > 0 {
			return fmt.Errorf("mavenpkg: a package's %s says nothing of its own", target)
		}
		for _, s := range body {
			if err := p.add(s); err != nil {
				return err
			}
		}
		return nil
	}
	if target == "android.library" {
		if len(body) > 0 {
			return fmt.Errorf("mavenpkg: an android.library holds nothing")
		}
		var l pinLib
		for _, a := range args {
			v, err := pinValue(a)
			if err != nil {
				return err
			}
			switch a.Name {
			case "coord":
				l.Coord = v
			case "sha256":
				l.SHA256 = v
			case "jvm":
				l.JVM = v == "true"
			default:
				return fmt.Errorf("mavenpkg: an android.library has no %s", a.Name)
			}
		}
		p.Libs = append(p.Libs, l)
		return nil
	}
	e, err := pinElement(target, args, body)
	if err != nil {
		return err
	}
	p.Elements = append(p.Elements, e)
	return nil
}

// pinElement is the manifest declaration a node of target, written with args
// and holding body, says.
func pinElement(target string, args []ast.Arg, body []ast.Stmt) (pinEl, error) {
	name, ok := strings.CutPrefix(target, "manifest.")
	i := slices.IndexFunc(tags, func(t TagSpec) bool { return t.Component == name })
	if !ok || i < 0 {
		return pinEl{}, fmt.Errorf("mavenpkg: %s is no node a package holds", target)
	}
	spec := tags[i]
	e := pinEl{Tag: spec.Tag}
	for _, a := range args {
		v, err := pinValue(a)
		if err != nil {
			return pinEl{}, err
		}
		if a.Name == "from" {
			e.From = v
			continue
		}
		at, ok := spec.Attr(a.Name)
		if !ok {
			return pinEl{}, fmt.Errorf("mavenpkg: a <%s> has no %s", spec.Tag, a.Name)
		}
		if at.Kind == Int {
			n, err := strconv.Atoi(v)
			if err != nil {
				return pinEl{}, fmt.Errorf("mavenpkg: a <%s>'s %s is %q, not an int", spec.Tag, a.Name, v)
			}
			v = strconv.Itoa(n)
		}
		// A bool written is said, false included: one left out says
		// nothing, and the two merge differently (ir.ManifestElement.Attrs).
		if at.Kind != Bool && at.Default(v) {
			continue
		}
		e.Attrs = append(e.Attrs, [2]string{a.Name, v})
	}
	slices.SortFunc(e.Attrs, func(a, b [2]string) int { return cmp.Compare(a[0], b[0]) })
	for _, s := range body {
		target, args, body, err := pinNode(s)
		if err != nil {
			return pinEl{}, err
		}
		child, err := pinElement(target, args, body)
		if err != nil {
			return pinEl{}, err
		}
		e.Children = append(e.Children, child)
	}
	return e, nil
}

// pinNode is the target, the arguments and the body of s, a node.
func pinNode(s ast.Stmt) (target string, args []ast.Arg, body []ast.Stmt, err error) {
	var list ast.ArgList
	switch x := s.(type) {
	case *ast.VisualNode:
		target, list, body = x.TargetName(), x.Args, x.Block.Stmts
	case *ast.CallStmt:
		sel, ok := x.Call.Func.(*ast.SelectExpr)
		if !ok {
			return "", nil, nil, fmt.Errorf("mavenpkg: a package holds only nodes")
		}
		if id, ok := sel.Operand.(*ast.IdentExpr); ok {
			target = id.Name + "." + sel.Field
		}
		list = x.Call.Args
	default:
		return "", nil, nil, fmt.Errorf("mavenpkg: a package holds only nodes, not a %T", s)
	}
	for _, a := range list.Args {
		arg, ok := a.(ast.Arg)
		if !ok || arg.Name == "" {
			return "", nil, nil, fmt.Errorf("mavenpkg: %s is written with each prop named", target)
		}
		args = append(args, arg)
	}
	return target, args, body, nil
}

// pinValue is the constant a is given, as ir.ManifestAttr spells one.
func pinValue(a ast.Arg) (string, error) {
	switch x := a.Value.(type) {
	case *ast.LiteralExpr:
		if v, ok := x.StringValue(); ok {
			return v, nil
		}
		if x.Kind == ast.LiteralInt || x.Kind == ast.LiteralBool {
			return x.Raw, nil
		}
	case *ast.IdentExpr:
		if x.Name == "true" || x.Name == "false" {
			return x.Name, nil
		}
	}
	return "", fmt.Errorf("mavenpkg: %s is no constant a package writes", a.Name)
}
