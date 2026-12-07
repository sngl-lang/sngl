package checker

import (
	"slices"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// buildPkg declares the two tree kinds a build directive is written from:
// `output` hosts `build.language` members and a language node hosts
// `build.platform` ones.
const buildPkg = "build"

// buildFamilies are the families `sngl:build` declares, resolved once. Membership
// is compared against these declarations, so a package declaring its own
// `language` family declares a different one and its nodes do not pass.
func (c *checker) buildFamilies() (lang, platform *ir.Component) {
	if c.buildTreesSet {
		return c.langFamily, c.platformFamily
	}
	c.buildTreesSet = true
	pkg := c.libPkgOutsideDirective(buildPkg)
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

// targetNode is the build-directive node a target package declares under name.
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
// directive names targets that selection does not.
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
		pkg := c.libPkgOutsideDirective(uri)
		if pkg == nil || pkg.Symbols == nil {
			continue
		}
		// The name the directive wrote is the one #[gen.name] gives the node.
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

// libPkgOutsideDirective loads a library package with the directive's depth
// put aside. Loading one checks its bodies, and a body checked at depth 2
// resolves every bare node name as a platform -- fyne's own `Widget` was
// reported as an unknown build target.
func (c *checker) libPkgOutsideDirective(uri string) *ir.Package {
	saved := c.outputDepth
	c.outputDepth = 0
	defer func() { c.outputDepth = saved }()
	return c.libPkg(uri)
}

// checkOutputTree checks the package's build directive as the component tree
// it is, and projects the result into ir.Package.Outputs.
//
// It runs in pass2, unlike the registration that recorded the node: the tree
// instantiates declarations a target package carries, and resolving those in
// pass1 would read a scope still being built.
func (c *checker) checkOutputTree() {
	vn := c.outputDecl
	if vn == nil {
		return
	}
	c.pushScope()
	defer c.popScope()
	root, ok := c.checkVisualNodeIR(vn).(*ir.NodeInst)
	if !ok {
		return
	}
	c.collectOutputs(root)
}

// collectOutputs projects the checked tree into one ir.Output per
// language/platform pair. A node whose membership was already reported is
// skipped: the diagnostic is written, and reading past it would invent a
// target out of a mistake.
func (c *checker) collectOutputs(root *ir.NodeInst) {
	langTree, platTree := c.buildFamilies()
	for _, langStmt := range root.Children {
		langNode, ok := langStmt.(*ir.NodeInst)
		if !ok || langNode.Component.In(c.pkg) == nil || langNode.Component.In(c.pkg).Family.In(c.pkg) != langTree {
			continue
		}
		for _, platStmt := range langNode.Children {
			platNode, ok := platStmt.(*ir.NodeInst)
			if !ok || platNode.Component.In(c.pkg) == nil || platNode.Component.In(c.pkg).Family.In(c.pkg) != platTree {
				continue
			}
			out := &ir.Output{
				Lang:     targetName(langNode.Component.In(c.pkg)),
				Platform: targetName(platNode.Component.In(c.pkg)),
				LangComp: langNode.Component.In(c.pkg),
				PlatComp: platNode.Component.In(c.pkg),
				Options:  outputOptions(nil, root, langNode, platNode),
			}
			for i := range platNode.Handlers {
				if platNode.Handlers[i].Name == "run" {
					out.Run = &platNode.Handlers[i]
				}
			}
			if vn, ok := platNode.AST.(*ast.VisualNode); ok {
				out.AST = vn
			} else if vn, ok := root.AST.(*ast.VisualNode); ok {
				out.AST = vn
			}
			c.pkg.Outputs = append(c.pkg.Outputs, out)
		}
	}
}

// outputOptions is the one options record a build reads, gathered from the
// three levels that contribute to it: what every target shares on `output`,
// what the language accepts, and what the platform accepts. The nearer level
// wins a name the two share, which is the only order a reader would expect
// from `output(test = true) { go { bubbletea(tests = false) } }`.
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
		for _, p := range comp.Props {
			if findField(def, p.Name) == nil {
				def.Fields = append(def.Fields, &ir.StructField{Name: p.Name, Type: p.Type, Default: p.Default})
			}
		}
	}
	for _, comp := range schema {
		declare(comp)
	}
	for _, n := range nodes {
		declare(n.Component.Raw)
		for _, prop := range n.Props {
			set(prop.Name, prop.Value, prop.NamePos)
		}
	}
	// A declared default is part of the schema, so it lands in the record the
	// same as a written one. Merging the two by hand is what the props replaced.
	// One that asks the build -- `gen.release()` -- is not: only the build's
	// command can answer it (build.RunCommand), so it is left for that to read
	// off the node, as it is where no output block is written at all.
	memo := map[*ir.Func]bool{}
	for _, f := range def.Fields {
		if f.Default != nil && !written(f.Name) && !asksBuild(f.Default, memo) {
			set(f.Name, f.Default, ast.Pos{})
		}
	}
	return lit
}

// declaredOutputTargets reads the language/platform pairs an `output` node
// names. It reads only the two names -- options are the checker's business
// later, and getting them wrong here would only mean loading a package that
// was going to load anyway.
func declaredOutputTargets(vn *ast.VisualNode) []ir.StaticTarget {
	var out []ir.StaticTarget
	for _, stmt := range vn.Block.Stmts {
		langNode, ok := stmt.(*ast.VisualNode)
		if !ok {
			continue
		}
		lang := visualNodeTarget(langNode)
		if len(langNode.Block.Stmts) == 0 {
			out = append(out, ir.StaticTarget{Language: lang})
			continue
		}
		for _, langStmt := range langNode.Block.Stmts {
			// A platform carrying options parses as a call, not a visual node.
			// Reading only the node form here dropped every optioned platform
			// from the target set, so its overrides never merged.
			switch s := langStmt.(type) {
			case *ast.VisualNode:
				out = append(out, ir.StaticTarget{Language: lang, Platform: visualNodeTarget(s)})
			case *ast.CallStmt:
				if ident, ok := s.Call.Func.(*ast.IdentExpr); ok {
					out = append(out, ir.StaticTarget{Language: lang, Platform: ident.Name})
				}
			}
		}
	}
	return out
}

// reportUnknownTarget reports a name no target package declares, at the level
// it was written: a build directive names languages under `output` and
// platforms under a language, so the set it could have named is known.
func (c *checker) reportUnknownTarget(pos ast.Pos, name string, depth int) {
	var names []string
	what := "platform"
	if depth == 1 {
		what = "language"
		for _, l := range c.cfg.Languages {
			names = append(names, l.LanguageIdentifier())
		}
	} else {
		for _, p := range c.cfg.Platforms {
			names = append(names, p.PlatformIdentifier())
		}
	}
	slices.Sort(names)
	c.error(pos, "unknown %s %q in output (available: %s)", what, name, strings.Join(names, ", "))
}

// targetName is the name a build reads a target node by, which is its
// #[gen.name] rather than the component's own: every platform's node is
// called `platform`.
func targetName(node *ir.Component) string {
	if _, name, ok := ir.TargetNode(node); ok {
		return name
	}
	return node.Name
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
// ir.Output, as an output block's pairs are, and returns the body unchanged:
// an artifact stays a node of it, which is how every walk over the checked
// package reaches what its host holds. A build takes that content as its
// body (ir.BuildBody).
//
// An artifact is a member of `root` a language's package names itself on
// (`go.binary`, #[gen.name("go")]), and the host in it a member of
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
			LangComp: langComp,
			PlatComp: platComp,
			Options:  outputOptions([]*ir.Component{OutputNode(), langComp, platComp}, nodes...),
			Node:     node,
			Host:     host,
			Library:  comp.Gen.Library,
		}
		for i := range host.Handlers {
			if host.Handlers[i].Name == "run" {
				out.Run = &host.Handlers[i]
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
			if artifact != nil {
				ac := artifact.Component.In(c.pkg)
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
				LangComp: langComp,
				PlatComp: platComp,
				Options:  outputOptions([]*ir.Component{OutputNode(), langComp, platComp}, nodes...),
				Node:     node,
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
	cp.Props = nil
	for _, prop := range n.Props {
		id, ok := prop.Value.(*ir.Ident)
		if !ok || comp.PropNamed(id.Name) == nil {
			cp.Props = append(cp.Props, prop)
			continue
		}
		written := false
		for _, arg := range app.Props {
			if arg.Name == id.Name {
				prop.Value, written = arg.Value, true
			}
		}
		if written {
			cp.Props = append(cp.Props, prop)
		}
	}
	return &cp
}
