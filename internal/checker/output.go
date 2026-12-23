package checker

import (
	"slices"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// buildPkg declares the families a build's nodes are members of: a
// language's node is a `build.language`, a platform's a `build.platform`,
// and a host a `build.program`.
const buildPkg = "build"

// buildFamilies are the families `sngl:build` declares, resolved once. Membership
// is compared against these declarations, so a package declaring its own
// `language` family declares a different one and its nodes do not pass.
func (c *checker) buildFamilies() (lang, platform *ir.Component) {
	if c.buildTreesSet {
		return c.langFamily, c.platformFamily
	}
	c.buildTreesSet = true
	pkg := c.libPkg(buildPkg)
	if pkg == nil {
		return nil, nil
	}
	for _, f := range pkg.Components {
		if !f.IsFamily() {
			continue
		}
		switch ir.TargetTier(f) {
		case ir.BuiltinFamilyLanguage:
			c.langFamily = f
		case ir.BuiltinFamilyPlatform:
			c.platformFamily = f
		}
	}
	return c.langFamily, c.platformFamily
}

// targetNode is the node a target package declares under name: the language's
// at depth 1, the platform's at depth 2. Its props are the options a build of
// that target reads.
//
// The tier this level of the tree accepts is tried first and the other second,
// so a language written where a platform belongs resolves to the language and
// is reported as a tree-membership error rather than as an unresolved name.
// The order matters because the two tiers share a namespace: `none` is both a
// language and a platform, and which one a bare `none` means is which level it
// is written at.
//
// The package is loaded on demand rather than read out of what a build already
// loaded: which targets load is decided by the caller's selection, and a
// root names targets that selection does not.
func (c *checker) targetNode(name string, depth int) *ir.Component {
	tiers := [2]ir.BuiltinKind{ir.BuiltinFamilyLanguage, ir.BuiltinFamilyPlatform}
	if depth != 1 {
		tiers = [2]ir.BuiltinKind{ir.BuiltinFamilyPlatform, ir.BuiltinFamilyLanguage}
	}
	for _, kind := range tiers {
		target := c.lookupTargetIn(name, kind)
		if target == nil || targetUnavailable(target) != nil {
			continue
		}
		uri := targetTierMember(kind) + "/" + name
		pkg := c.libPkg(uri)
		if pkg == nil || pkg.Symbols == nil {
			continue
		}
		// The name asked for is the one #[gen.name] gives the node.
		if comp := ir.TargetNodeOf(pkg, kind); comp != nil && comp.Gen.TargetName == name {
			return comp
		}
	}
	if c.judgesTargets(depth) {
		return nil
	}
	return c.unregisteredTargetNode(name, depth)
}

// judgesTargets reports whether this check is in a position to call a name at
// this level a misspelling. Only a caller holding the whole registry is: a
// platform's own test harness registers itself while its fixtures name five
// other targets, which is a build this check does not have rather than a name
// nobody serves.
func (c *checker) judgesTargets(depth int) bool {
	if !c.cfg.TargetsComplete {
		return false
	}
	if depth == 1 {
		return len(c.cfg.Languages) > 0
	}
	return len(c.cfg.Platforms) > 0
}

// unregisteredTargetNode stands in for a target this check has no registry
// for. It belongs to the right family, so the nesting is still enforced, and
// it declares no props and carries no AST, which is what turns off the schema
// checks a declaration it does not have could not support.
func (c *checker) unregisteredTargetNode(name string, depth int) *ir.Component {
	key := targetTierMember(ir.BuiltinFamilyPlatform) + "/" + name
	if depth == 1 {
		key = targetTierMember(ir.BuiltinFamilyLanguage) + "/" + name
	}
	if comp, ok := c.synthTargets[key]; ok {
		return comp
	}
	langTree, platTree := c.buildFamilies()
	comp := &ir.Component{Name: name, Family: ir.RefTo(platTree), Gen: &ir.GenCaps{TargetName: name}}
	if depth == 1 {
		comp.Family = ir.RefTo(langTree)
		comp.ChildrenType = &ir.Type{Kind: ir.TypeList, Elems: []*ir.Type{ir.TypInvalid}}
	}
	if c.synthTargets == nil {
		c.synthTargets = map[string]*ir.Component{}
	}
	c.synthTargets[key] = comp
	return comp
}

// outputOptions is the one options record a build reads, gathered from what
// the language accepts, what the platform accepts, and the artifact's and the
// host's own props. The nearer level wins a name two share, a host's prop over
// its artifact's, which is the only order a reader would expect.
//
// schema is declarations whose props are options too, though no node of
// theirs was written: an artifact's build reads the options its language and
// platform declare, at their defaults.
func outputOptions(schema []*ir.Component, nodes ...*ir.NodeInst) *ir.StructLit {
	def := &ir.StructDef{Name: "Options"}
	lit := &ir.StructLit{Def: ir.RefTo(def), Type: &ir.Type{Kind: ir.TypeStruct, Decl: ir.SymRef(def)}}
	set := func(name string, value ir.Expr, pos ast.Pos) {
		for i := range lit.Fields {
			if lit.Fields[i].Name == name {
				lit.Fields[i].Value = value
				return
			}
		}
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: name, NamePos: pos, Value: value})
	}
	written := func(name string) bool {
		for _, f := range lit.Fields {
			if f.Name == name {
				return true
			}
		}
		return false
	}
	declare := func(comp *ir.Component) {
		if comp == nil {
			return
		}
		for p := range comp.ValueProps() {
			if findField(def, p.Name) == nil {
				def.Fields = append(def.Fields, &ir.StructField{Name: p.Name, Type: p.Holds(), Default: p.Default})
			}
		}
	}
	for _, comp := range schema {
		declare(comp)
	}
	for _, n := range nodes {
		declare(n.Component.Raw)
		for prop := range n.ValueProps() {
			set(prop.Name, prop.Value, prop.NamePos)
		}
	}
	// A declared default is part of the schema, so it lands in the record the
	// same as a written one. Merging the two by hand is what the props replaced.
	// One that asks the build -- `gen.release()` -- is not: only the build's
	// command can answer it (build.RunCommand), so it is left for that to read
	// off the node, as it is where no root names the target at all.
	memo := map[*ir.Func]bool{}
	for _, f := range def.Fields {
		if f.Default != nil && !written(f.Name) && !asksBuild(f.Default, memo) {
			set(f.Name, f.Default, ast.Pos{})
		}
	}
	return lit
}

// asksBuild reports whether e calls what only the build answers.
func asksBuild(e ir.Expr, memo map[*ir.Func]bool) bool {
	found := false
	ir.Walk(e, func(n ir.Node) error {
		if c, ok := n.(*ir.Call); ok && ir.IsBuildCall(c.Func.Raw, memo) {
			found = true
			return ir.SkipAll
		}
		return nil
	})
	return found
}

// collectArtifacts projects each artifact the package body holds into an
// ir.Output and leaves the body unchanged:
// an artifact stays a node of it, which is how every walk over the checked
// package reaches what its host holds. A build takes that content as its
// body (ir.BuildBody).
//
// An artifact is a member of `root` a language's package names itself on
// (`go.main`, #[gen.name("go")]), and the host in it a member of
// `build.program` a platform's package does (`gtk4.app`). Which is which is
// the family, so a host written at the root of a file and a window written in
// an artifact are the membership errors they would be anywhere.
func (c *checker) collectArtifacts(body []ir.Stmt) {
	for _, st := range body {
		node, ok := st.(*ir.NodeInst)
		if !ok {
			continue
		}
		comp := node.Component.In(c.pkg)
		if comp != nil && comp.Builtin == ir.BuiltinApp {
			c.apps = append(c.apps, node)
			continue
		}
		lang := ir.ArtifactTarget(comp)
		if lang == "" || comp.Family.In(c.pkg) != c.rootFamily {
			continue
		}
		at := c.nodePos(node)
		if !c.cfg.IsMain {
			c.error(at, "%s is only permitted in the program's own package", comp.Name)
			continue
		}
		var host *ir.NodeInst
		plat := ""
		// A root whose slot takes surfaces is its own host, named for its
		// platform and the language that builds it.
		if slotFamily(comp, comp.RestSlot()) == c.surfaceFamily && c.surfaceFamily != nil {
			host, plat, lang = node, lang, comp.Gen.TargetLanguage
		}
		for _, child := range node.Children {
			if host == node {
				break
			}
			h, ok := child.(*ir.NodeInst)
			if !ok || ir.ArtifactTarget(h.Component.In(c.pkg)) == "" || h.Component.In(c.pkg).Family.In(c.pkg) != c.programFamily {
				continue
			}
			if host != nil {
				// With the membership errors, which say more where both apply.
				c.deferFamilyCheck(func() {
					c.error(c.nodePos(h), "%s holds a second host; an artifact runs one", comp.Name)
				})
				continue
			}
			host = h
		}
		// A node that is no host is the membership error it is anywhere, and
		// says more than this would.
		if host == nil && hasNode(node.Children) {
			continue
		}
		if host == nil {
			c.deferFamilyCheck(func() {
				c.error(at, "%s holds no host: an artifact holds the host that runs in it", comp.Name)
			})
			continue
		}
		c.holdInActivity(host)
		c.holdApplication(host)
		nodes := []*ir.NodeInst{node}
		if host != node {
			plat = ir.ArtifactTarget(host.Component.In(c.pkg))
			nodes = append(nodes, host)
		}
		langComp, platComp := c.targetNode(lang, 1), c.targetNode(plat, 2)
		out := &ir.Output{
			Name:     node.ID,
			Lang:     lang,
			Platform: plat,
			Options:  outputOptions([]*ir.Component{langComp, platComp}, nodes...),
			Node:     node,
			Host:     host,
			Artifact: comp,
			Library:  comp.Gen.Library,
		}
		for h := range host.Handlers() {
			if h.Name == "run" {
				out.Run, out.RunPos = h.Func(), h.NamePos
			}
		}
		if vn, ok := node.AST.(*ast.VisualNode); ok {
			out.AST = vn
		}
		if out.Name != "" {
			for _, prev := range c.pkg.Outputs {
				if prev.Name == out.Name {
					c.error(at, "target %q is already declared", out.Name)
				}
			}
		}
		c.pkg.Outputs = append(c.pkg.Outputs, out)
	}
}

// holdInActivity puts what host holds inside the activity its platform's
// package declares -- the component marked `#[android.component(activity)]`,
// found by the mark -- with the node that makes it the launcher's
// (`#[android.launches]`), unless something it holds is an activity of the
// program's own; then a surface it holds beside them, holding none, is an
// error, since only an activity shows one. Every android app has an
// activity: `ui.app`'s override writes the lib's, and a program writing
// `android.app #id { … }` gets it without writing it, as its app always had
// a MainActivity. The
// host's own body is never rendered (ir.BuildBody takes what it holds), so
// its declaration cannot say this, and it is said here, once, before the
// analyses and the family check that follow read the body as written.
func (c *checker) holdInActivity(host *ir.NodeInst) {
	hc := host.Component.In(c.pkg)
	if hc == nil || hc.Pkg == nil {
		return
	}
	isActivity := func(comp *ir.Component) bool {
		return comp != nil && comp.HostClass != nil && comp.HostClass.Kind == "activity"
	}
	i := slices.IndexFunc(hc.Pkg.Components, isActivity)
	if i < 0 {
		return
	}
	if c.holdsActivity(host.Children, isActivity) {
		// Activities are siblings, each showing its own surfaces: a surface
		// beside them is shown by none.
		for _, s := range host.Children {
			n, ok := s.(*ir.NodeInst)
			if !ok {
				continue
			}
			comp := n.Component.In(c.pkg)
			if comp == nil || isActivity(comp) || !ir.IsSurfaceFamily(comp.Family.In(c.pkg)) || c.holdsActivity([]ir.Stmt{n}, isActivity) {
				continue
			}
			c.error(c.nodePos(n), "%s is beside an activity of the program's; an activity shows a surface, so write it inside one", n.Name)
		}
		return
	}
	act := hc.Pkg.Components[i]
	held := host.Children
	if i := slices.IndexFunc(hc.Pkg.Components, func(comp *ir.Component) bool { return comp.Launches }); i >= 0 {
		launcher := hc.Pkg.Components[i]
		held = append([]ir.Stmt{&ir.NodeInst{Name: launcher.Name, Component: ir.RefTo(launcher), Site: host.AST}}, held...)
	}
	host.Children = []ir.Stmt{&ir.NodeInst{Name: act.Name, Component: ir.RefTo(act), Children: held, Site: host.AST}}
}

// holdApplication puts the application its platform's package declares --
// the component marked `#[android.component(application)]`, found by the
// mark -- first among what host holds, crossing the host's family as
// `ui.app`'s override writes it. Every android app has an application, and
// a program writing `android.app #id { … }` gets the library's without
// writing it, as `ui.app` does. It is added whatever the program renders: a
// program's own application is the app's, and the build drops the library's
// beside it (hostClasses), which serves both roots. A host whose package
// declares none -- every target but android -- is left as it is.
func (c *checker) holdApplication(host *ir.NodeInst) {
	hc := host.Component.In(c.pkg)
	if hc == nil || hc.Pkg == nil {
		return
	}
	i := slices.IndexFunc(hc.Pkg.Components, func(comp *ir.Component) bool {
		return comp.HostClass != nil && comp.HostClass.Kind == "application"
	})
	if i < 0 {
		return
	}
	app := hc.Pkg.Components[i]
	host.Children = append([]ir.Stmt{&ir.NodeInst{Name: app.Name, Component: ir.RefTo(app), Crosses: true, Site: host.AST}}, host.Children...)
}

// holdsActivity reports whether an activity component is rendered anywhere
// in stmts: among them, in what they hold, or in the body of a component
// they render. A program's activity written inside a component of its own is
// still the app's, so finding only the host's own children added the
// library's around it and the program's silently stopped being one. One
// under an `if` or a `for` counts too: the library's is then not added, and
// the build declines the program's for being rendered conditionally, rather
// than dropping it.
func (c *checker) holdsActivity(stmts []ir.Stmt, isActivity func(*ir.Component) bool) bool {
	found := false
	entered := map[*ir.Component]bool{}
	var walk func([]ir.Stmt)
	walk = func(stmts []ir.Stmt) {
		ir.WalkView(stmts, func(s ir.Stmt) bool {
			n, ok := s.(*ir.NodeInst)
			if found || !ok {
				return !found
			}
			comp := n.Component.In(c.pkg)
			if isActivity(comp) {
				found = true
				return false
			}
			if comp != nil && !entered[comp] {
				entered[comp] = true
				walk(comp.Stmts)
			}
			return true
		})
	}
	walk(stmts)
	return found
}

// nodePos is where a node was written.
func (c *checker) nodePos(n *ir.NodeInst) ast.Pos {
	if p := stmtPos(n.AST); p != nil {
		return *p
	}
	return ast.Pos{}
}

// hasNode reports whether stmts holds a node at its top.
func hasNode(stmts []ir.Stmt) bool {
	for _, st := range stmts {
		if _, ok := st.(*ir.NodeInst); ok {
			return true
		}
	}
	return false
}

// collectApps projects each generic root, a `ui.app`, into one ir.Output per
// platform this check was asked for. What the output is -- its language, its
// platform, its options -- is what the platform's override of the app says:
// the artifact the override's body is, and the host in it. The override's
// artifact and host take the app's own const props or literals, so their
// values are read here, off the app as it was written, and the build takes
// the two apart once the override is the app's body.
//
// Last in the check, since a platform's package may load, and its overrides
// merge, after the program's body is checked. A check for no platform
// projects nothing, and a build of one is refused for having no target
// (build.Emit), which names the platforms.
func (c *checker) collectApps() {
	for _, node := range c.apps {
		comp := node.Component.In(c.pkg)
		at := c.nodePos(node)
		if !c.cfg.IsMain {
			c.error(at, "%s is only permitted in the program's own package", comp.Name)
			continue
		}
		seen := map[string]bool{}
		for _, t := range c.cfg.Targets {
			if t.Platform == "" || seen[t.Platform] {
				continue
			}
			seen[t.Platform] = true
			ov, ok := c.overridesOf(comp).Platform[t.Platform]
			if !ok {
				c.error(at, "platform %s has no %s: write the artifact and its host for it", t.Platform, comp.Name)
				continue
			}
			var artifact, host *ir.NodeInst
			for _, st := range ov.Stmts {
				if n, ok := st.(*ir.NodeInst); ok && ir.ArtifactTarget(n.Component.In(c.pkg)) != "" {
					artifact = n
					break
				}
			}
			// A platform that builds nothing, the interpreter, overrides the
			// app as its window alone, in whichever language was chosen.
			lang, plat := t.Language, t.Platform
			var nodes []*ir.NodeInst
			var ac *ir.Component
			if artifact != nil {
				ac = artifact.Component.In(c.pkg)
				lang, plat = ir.ArtifactTarget(ac), ""
				nodes = append(nodes, c.appArgs(node, comp, artifact))
				if slotFamily(ac, ac.RestSlot()) == c.surfaceFamily && c.surfaceFamily != nil {
					host, plat, lang = artifact, lang, ac.Gen.TargetLanguage
				}
				for _, child := range artifact.Children {
					if h, ok := child.(*ir.NodeInst); ok && host == nil && ir.ArtifactTarget(h.Component.In(c.pkg)) != "" {
						host, plat = h, ir.ArtifactTarget(h.Component.In(c.pkg))
						nodes = append(nodes, c.appArgs(node, comp, h))
					}
				}
				if host == nil {
					c.error(at, "platform %s's %s holds no host", t.Platform, comp.Name)
					continue
				}
			}
			langComp, platComp := c.targetNode(lang, 1), c.targetNode(plat, 2)
			out := &ir.Output{
				Name:     node.ID,
				Lang:     lang,
				Platform: plat,
				Options:  outputOptions([]*ir.Component{langComp, platComp}, nodes...),
				Node:     node,
				Artifact: ac,
			}
			if vn, ok := node.AST.(*ast.VisualNode); ok {
				out.AST = vn
			}
			c.pkg.Outputs = append(c.pkg.Outputs, out)
		}
	}
}

// appArgs is a node of a platform's app override -- its artifact or its host
// -- with each prop that names one of the app's own given the value the app
// was written with. A prop the app leaves unwritten is left out, as an
// artifact's own unwritten prop is, and takes the artifact's default.
func (c *checker) appArgs(app *ir.NodeInst, comp *ir.Component, n *ir.NodeInst) *ir.NodeInst {
	cp := *n
	var props []ir.Arg
	for prop := range n.ValueProps() {
		id, ok := prop.Value.(*ir.Ident)
		if !ok || comp.PropNamed(id.Name) == nil {
			props = append(props, *prop)
			continue
		}
		if arg := app.PropArg(id.Name); arg != nil {
			given := *prop
			given.Value = arg.Value
			props = append(props, given)
		}
	}
	cp.SetValueProps(props...)
	return &cp
}
