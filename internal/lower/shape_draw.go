package lower

import (
	"strconv"

	"duckfam.us/sngl/ir"
)

// A drawing is spliced where it was written, not lifted out of it.
//
// passCanvas used to walk every canvas, turn its shape children into a
// synthesized `_canvasDrawN` function, hang that off the node and strip the
// children. Nothing is synthesized now: the shapes become the statements that
// paint them, in place, and codegen emits those wherever its own backend
// paints. What a canvas is stays a fact about declarations, ir.IsShapeContainer.

var passShapeDraw = pass{
	name:    "Canvas",
	enabled: func(c Features) bool { return c.Canvas },
	apply:   lowerShapeDraw,
}

// canvasCtxName is the drawing context every spliced statement is written
// against: codegen binds the name once per drawing it emits, and two canvases
// in one program name the same context in their own scopes.
const canvasCtxName = "ctx"

func lowerShapeDraw(pkg *ir.Package, _ Features, _ Options) error {
	if pkg == nil || !pkg.UsesDrawShapes() {
		return nil
	}
	var failed error
	for _, o := range ir.Owners(pkg) {
		walkCanvases(pkg, o.Stmts(), &failed)
	}
	return failed
}

// walkCanvases finds the drawings in a statement list and splices each.
//
// It reaches through everything that says when or how many rather than what: a
// canvas is often one arm of a target test, and a boundary is how the nodes
// under it got there rather than a node. Stopping at NodeInsts left such a
// canvas unspliced and its shapes rendered as widgets. A context override is
// gone by now: passContext runs first on every target that draws.
func walkCanvases(pkg *ir.Package, stmts []ir.Stmt, failed *error) {
	for _, s := range stmts {
		switch v := s.(type) {
		case *ir.NodeInst:
			if ir.IsShapeContainer(v) {
				spliceCanvas(pkg, v, failed)
				continue
			}
			walkCanvases(pkg, v.Children, failed)
			// A window's favicon is a drawing in the slot an override fills,
			// android's Screen `icon`. Walking children alone left it unspliced
			// and the image drew nothing.
			for _, name := range ir.SlotNames(v.Slots) {
				if sc := v.Slots[name]; sc != nil {
					walkCanvases(pkg, sc.Body, failed)
				}
			}
		case *ir.If, *ir.For, *ir.Match:
			for _, b := range ir.TransparentBlocks(v) {
				walkCanvases(pkg, *b, failed)
			}
		case *ir.ErrorBoundary:
			// Children alone: passBoundaryFailed has already rewritten the
			// pair into a reactive `if` over its flag, so walking Failed would
			// find the fallback a second time.
			walkCanvases(pkg, v.Children, failed)
		}
	}
}

// spliceCanvas replaces a canvas's shape children with the statements that
// paint them.
//
// In place, and that is the whole of the design: they stay ordinary statements
// in the tree, so the optimize pass that runs after lowering folds them and
// keeps what they call, exactly as it does for any other body. A version that
// built a function here instead put the body somewhere nothing walked -- fyne's
// applyStyle and gtk4's paint were shaken away as unreferenced, and a
// zero-alpha stroke test that should have folded to false emitted a second
// drawRect on android.
func spliceCanvas(pkg *ir.Package, canvas *ir.NodeInst, failed *error) {
	var body []ir.Stmt
	// Typed by the first shape that is handed it: the platform's context,
	// which its draw payload declares (drawPayloadWith).
	emitShapes(pkg, canvas.Children, &body, drawEnv{
		ctx:      &ir.Param{Name: canvasCtxName},
		width:    canvas.CanvasPx("width"),
		height:   canvas.CanvasPx("height"),
		inFlight: map[*ir.Component]bool{},
		locals:   &drawLocals{taken: map[string]bool{}, names: renamer{}},
		failed:   failed,
	})
	canvas.Children = body
}

// drawEnv is what a draw body is written against: the context, and the size of
// the coordinate space the shapes are placed in. The size is the node's own
// declared width and height, which is a compile-time property -- so a handler
// that asks for it gets a literal and no platform's draw-function signature
// has to grow.
type drawEnv struct {
	ctx           *ir.Param
	width, height int
	// inFlight is the shapes whose bodies this drawing is currently inside, so
	// a shape that renders itself is caught rather than expanded forever. A map
	// rather than a copied set because drawEnv is passed by value into every
	// nested call: a copy would forget what its caller was inside, which is the
	// whole question.
	inFlight map[*ir.Component]bool
	// locals is what the drawing's spliced bodies declare, shared by every
	// copy of drawEnv as inFlight is.
	locals *drawLocals
	// failed is the first recursion found. Held here rather than returned,
	// because the five functions between this and lowerShapeDraw have no error
	// in their signatures and a drawing is the only thing they can fail at.
	failed *error
}

// drawLocals is the names the bodies spliced into one drawing declare, and
// the renamer giving a later one's local a name of its own. Every shape's
// drawing is a statement of one paint function, so two paths each declaring
// `at` declared it twice in one scope, which C and Go refuse
// (testdata/canvas_shape_locals.txtar).
type drawLocals struct {
	taken map[string]bool
	names renamer
}

// own is a spliced body, its locals (and its lambdas' parameters) renamed
// where an earlier body in the drawing declared their names, which it then
// counts as declared.
func (env drawEnv) own(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	if env.locals == nil {
		return stmts
	}
	stmts = freshenShadowingParams(pkg, stmts, env.locals.taken, env.locals.names)
	_ = ir.Walk(stmts, func(n ir.Node) error {
		if v, ok := n.(*ir.LocalVar); ok {
			env.locals.taken[v.Name] = true
		}
		return nil
	})
	return stmts
}

func emitShapes(pkg *ir.Package, children []ir.Stmt, body *[]ir.Stmt, env drawEnv) {
	for _, s := range children {
		switch v := s.(type) {
		case *ir.NodeInst:
			emitShape(pkg, v, body, env)
		case *ir.If:
			// The draw function is imperative, so the conditional and the loop
			// a canvas body was written with survive into it. Skipping them --
			// which is what reading only NodeInsts did -- silently dropped
			// every shape a program drew from data.
			var then, otherwise []ir.Stmt
			emitShapes(pkg, v.Body, &then, env)
			emitShapes(pkg, v.Else, &otherwise, env)
			*body = append(*body, &ir.If{AST: v.AST, Cond: v.Cond, Body: then, Else: otherwise})
		case *ir.Match:
			*body = append(*body, v.Over(func(_ int, arm []ir.Stmt) []ir.Stmt {
				var out []ir.Stmt
				emitShapes(pkg, arm, &out, env)
				return out
			}))
		case *ir.For:
			var loop, empty []ir.Stmt
			emitShapes(pkg, v.Body, &loop, env)
			emitShapes(pkg, v.Else, &empty, env)
			*body = append(*body, &ir.For{
				AST:      v.AST,
				Key:      v.Key,
				Value:    v.Value,
				Iter:     v.Iter,
				Identity: v.Identity,
				ElemType: v.ElemType,
				Body:     loop,
				Else:     empty,
				KeySym:   v.KeySym,
				ValueSym: v.ValueSym,
			})
		case *ir.ErrorBoundary:
			// Flattened rather than kept: a draw function paints, and a
			// boundary has nothing to paint of its own. What it wrapped is
			// what the canvas draws, and dropping it here is what made a shape
			// under one disappear from every target's draw function while its
			// siblings drew normally.
			emitShapes(pkg, v.Children, body, env)
		}
	}
}

// emitShape emits save / applyStyle / primitive-draw / recurse / restore for
// one shape.
func emitShape(pkg *ir.Package, ni *ir.NodeInst, body *[]ir.Stmt, env drawEnv) {
	// A member of no tree is not a shape and paints nothing -- `effect` and
	// `timer` are placed in a drawing precisely because they render nothing.
	// Bracketing one emitted a save and a restore with no drawing between them.
	//
	// It is *kept* rather than dropped: its lifetime is the canvas's, so it
	// stays a child the way it would under a vbox, and passEffect finds it
	// there. A canvas that animates itself is exactly this case, and dropping
	// these is what made one compile clean and never move.
	if ir.IsFamilyGenericNode(ni) {
		*body = append(*body, ni)
		return
	}
	// Nothing is bracketed here. Every shape that draws brackets itself, in
	// the override that draws it -- `shapes.circle[language]` saves, applies
	// its style and restores -- and that is the bracket a hand-written
	// override has to be able to leave out to match native performance.
	//
	// The compiler used to wrap a *composed* shape in a CanvasSave/CanvasRestore
	// pair of its own, on the argument that a group's style is what its
	// children inherit. Two things were wrong with it. No program could reach
	// it: `passNoInlineComponents` composes a user shape away before this pass
	// is asked anything, which every target requests and which
	// `testdata/canvas_composed_user_shape.txtar` had already pinned. And the
	// `group(style=…)` it was for does not exist -- `sngl:ui/draw` declares no
	// composed shape at all. When one lands it brackets itself in SNGL, the way
	// every other shape does, and the lowering stays out of it.
	//
	// A platform primitive carries the drawing itself: its handler body is
	// what the target paints, written against the context the handler binds.
	// Spliced here with that parameter rebound to the draw function's own ctx,
	// which is the whole of what makes an override's `@draw` reach the output.
	//
	// Recognized by the marks rather than by a name: an #[intrinsic]
	// declaration that is a member of a segmented tree is a rendered
	// primitive, and any handler it declares is the render. The same shape
	// serves a markup or menu tree with no change here.
	if ir.IsImageSourceHost(ni.Component.In(pkg)) {
		emitSource(pkg, ni, ni.Children, body, env)
		return
	}
	if drawn, ok := primitiveDrawBody(pkg, ni, env); ok {
		*body = append(*body, drawn...)
		if len(ni.Children) > 0 {
			emitShapes(pkg, ni.Children, body, env)
		}
		return
	}

	// A component with a body renders from it: the override a target supplied,
	// expanded here with the call site's arguments substituted for its props.
	//
	// A *user*-declared shape does not reach this. A tree kind is deliberately
	// not on `isPrimitiveComponent`'s list -- a shape composed out of other
	// shapes is a wrapper like any other -- so passNoInlineComponents composes
	// one away before this pass runs. That is what
	// `testdata/canvas_composed_user_shape.txtar` pins, and it is why the
	// bracket this function used to put around a composed shape was
	// unreachable.
	//
	// A shape with no body and no override for this target draws nothing, and
	// says so where it is declared: that is what the bodyless-component rule
	// reports. What used to stand here was a switch over the seven stdlib
	// shape names, which rendered any shape it did not recognize as nothing at
	// all, silently.
	if ni.Component.In(pkg) != nil && len(ni.Component.In(pkg).Stmts) > 0 {
		// The checker refuses a shape that draws itself
		// (reportRecursiveShapes); this keeps the expansion finite regardless.
		if env.inFlight[ni.Component.In(pkg)] {
			if *env.failed == nil {
				*env.failed = ir.Decline("", "%s: shape %s draws itself: a drawing is the calls that paint it, so there is no depth to stop at",
					nodePos(ni), ni.Component.In(pkg).Name)
			}
			return
		}
		env.inFlight[ni.Component.In(pkg)] = true
		emitShapes(pkg, shapeBody(pkg, ni), body, env)
		delete(env.inFlight, ni.Component.In(pkg))
	}

	if len(ni.Children) > 0 {
		emitShapes(pkg, ni.Children, body, env)
	}
}

// primitiveDrawBody is the statements a platform drawing primitive paints,
// taken from the handlers its call site supplied and rebound to ctx.
//
// The handler's own parameter is the context it was written against, so the
// substitution is that name to the draw function's ctx. A primitive with no
// handler paints nothing and says so by returning true with no statements --
// which is different from not being a primitive at all.
func primitiveDrawBody(pkg *ir.Package, ni *ir.NodeInst, env drawEnv) ([]ir.Stmt, bool) {
	if ni.Component.In(pkg) == nil || ni.Component.In(pkg).Intrinsic == "" {
		return nil, false
	}
	if !ir.IsShapeFamily(ni.Component.In(pkg).Family.In(pkg)) {
		return nil, false
	}
	var out []ir.Stmt
	for _, h := range ni.Handlers {
		if h.Func == nil {
			continue
		}
		// One parameter, the event payload, as every other handler has. A
		// primitive whose payload is a struct gets the context and the
		// coordinate space in its fields; one whose payload is the context
		// itself gets that. Which it is comes from the declaration, so the
		// binding reads the parameter's own type rather than counting.
		bindings := map[string]ir.Expr{}
		for _, p := range h.Func.Params {
			bindings[p.Name] = drawPayload(pkg, p.Type, env)
		}
		out = append(out, env.own(pkg, foldPayloadReads(substituteParams(pkg, deepCloneStmts(h.Func.Block), bindings)))...)
	}
	return out, true
}

// emitSource paints the image source a host primitive holds. A URL is one
// handler, handed the URL; a drawing is painted in place rather than as a
// picture -- its shapes between the two handlers bracketing them, which are
// handed the drawing's own size to map onto the box -- so it needs no surface
// of its own and repaints with the canvas around it.
func emitSource(pkg *ir.Package, host *ir.NodeInst, stmts []ir.Stmt, body *[]ir.Stmt, env drawEnv) {
	for _, s := range stmts {
		switch v := s.(type) {
		case *ir.If:
			var then, otherwise []ir.Stmt
			emitSource(pkg, host, v.Body, &then, env)
			emitSource(pkg, host, v.Else, &otherwise, env)
			*body = append(*body, &ir.If{AST: v.AST, Cond: v.Cond, Body: then, Else: otherwise})
		case *ir.Match:
			*body = append(*body, v.Over(func(_ int, arm []ir.Stmt) []ir.Stmt {
				var out []ir.Stmt
				emitSource(pkg, host, arm, &out, env)
				return out
			}))
		case *ir.ErrorBoundary:
			emitSource(pkg, host, v.Children, body, env)
		case *ir.NodeInst:
			if ir.IsShapeContainer(v) {
				inner := env
				inner.width, inner.height = v.CanvasPx("width"), v.CanvasPx("height")
				*body = append(*body, handlerDrawBody(pkg, host, ir.DrawSourceEnter, inner, nil)...)
				emitShapes(pkg, v.Children, body, inner)
				*body = append(*body, handlerDrawBody(pkg, host, ir.DrawSourceLeave, inner, nil)...)
			} else if v.Prop(ir.ImageSourceURL) != nil {
				*body = append(*body, handlerDrawBody(pkg, host, ir.DrawSourceURL, env, v)...)
			}
		}
	}
}

// handlerDrawBody is the body of the primitive's handler of that name, rebound
// as primitiveDrawBody rebinds one, with src the source node whose props fill
// the payload's fields of their names: its `url`, and what a target's source
// carries beside it (gtk4's `picture`).
func handlerDrawBody(pkg *ir.Package, ni *ir.NodeInst, name string, env drawEnv, src *ir.NodeInst) []ir.Stmt {
	for _, h := range ni.Handlers {
		if h.Name != name || h.Func == nil {
			continue
		}
		bindings := map[string]ir.Expr{}
		for _, p := range h.Func.Params {
			bindings[p.Name] = drawPayloadWith(pkg, p.Type, env, src)
		}
		return env.own(pkg, foldPayloadReads(substituteParams(pkg, deepCloneStmts(h.Func.Block), bindings)))
	}
	return nil
}

// shapeBody is a composed shape's declaration body with the call site's
// arguments substituted for its props, ready to be emitted where the call
// stands. A prop the call site leaves out takes its declared default.
//
// The body is cloned: one declaration is drawn once per call site, and each
// gets its own arguments.
func shapeBody(pkg *ir.Package, ni *ir.NodeInst) []ir.Stmt {
	if ni.Component.In(pkg) == nil || len(ni.Component.In(pkg).Stmts) == 0 {
		return nil
	}
	bindings := map[string]ir.Expr{}
	for p := range ni.Component.In(pkg).ValueProps() {
		switch {
		case p.Default != nil:
			bindings[p.Name] = p.Default
		default:
			// A stdlib prop with no declared default renders as its type's
			// zero value, which is what the declaration means by leaving one
			// out. Binding nothing left the name standing in the spliced body,
			// so an override reading a prop the call site omitted -- `style`
			// on a `rect(x, y, w, h)` -- emitted an identifier nothing
			// declares and the generated code did not compile.
			if z := ir.ZeroExpr(p.Holds()); z != nil {
				bindings[p.Name] = z
			}
		}
	}
	for i := range ni.Props {
		bindings[ni.Props[i].Name] = ni.Props[i].Value
	}
	return substituteParams(pkg, deepCloneStmts(ni.Component.In(pkg).Stmts), bindings)
}

// drawPayload is what a draw handler's parameter binds to.
//
// A struct payload is built field by field from the declaration: a field whose
// type is not a dimension gets the context, and `width`/`height` get the
// canvas's own declared size -- a compile-time property, so they arrive as
// literals and no platform's draw-function signature has to grow.
func drawPayload(pkg *ir.Package, t *ir.Type, env drawEnv) ir.Expr {
	return drawPayloadWith(pkg, t, env, nil)
}

// drawPayloadWith is drawPayload with each field named as a prop of src
// holding that prop's value.
func drawPayloadWith(pkg *ir.Package, t *ir.Type, env drawEnv, src *ir.NodeInst) ir.Expr {
	sd := payloadStruct(pkg, t)
	if sd == nil {
		return ctxExprAs(env.ctx, t)
	}
	lit := &ir.StructLit{Type: t, Def: ir.RefTo(sd)}
	for _, f := range sd.Fields {
		var v ir.Expr
		switch f.Name {
		case "width":
			v = dimLit(env.width)
		case "height":
			v = dimLit(env.height)
		default:
			if src != nil {
				if prop := src.Prop(f.Name); prop != nil {
					v = ir.CloneExprSharingDecls(prop)
				}
			}
			if v == nil {
				if f.Name == ir.ImageSourceURL {
					v = &ir.Literal{Type: ir.TypString, Value: ""}
				} else if ir.ReleaseOf(pkg, f.Type) != nil {
					v = ir.ZeroExpr(f.Type)
				} else {
					v = ctxExprAs(env.ctx, f.Type)
				}
			}
		}
		lit.Fields = append(lit.Fields, ir.FieldInit{Name: f.Name, Value: v})
	}
	return lit
}

// payloadStruct is the struct a payload type names, or nil when the payload is
// the context itself.
func payloadStruct(pkg *ir.Package, t *ir.Type) *ir.StructDef {
	if t == nil || t.Decl.In(pkg) == nil {
		return nil
	}
	sd, ok := t.Decl.In(pkg).(*ir.StructDef)
	if !ok || len(sd.Fields) == 0 {
		return nil
	}
	// A context described with native fields is not a payload record: its
	// fields are host properties, not values to fill in.
	if sd.Foreign.Name != "" {
		return nil
	}
	return sd
}

// foldPayloadReads replaces a read of the payload's field with the field's own
// value, so `e.ctx.save()` becomes a call on the context rather than one on a
// struct literal.
//
// Substituting the parameter puts the whole literal at every use, which is
// wrong twice over: it allocates a record per read, and in JavaScript a
// statement opening with `{` is a block, so `{ctx: …}.ctx.save()` does not
// parse.
func foldPayloadReads(stmts []ir.Stmt) []ir.Stmt {
	w := newExprWalker(func(e ir.Expr) ir.Expr {
		sel, ok := e.(*ir.Select)
		if !ok {
			return e
		}
		lit, ok := sel.Operand.(*ir.StructLit)
		if !ok {
			return e
		}
		for _, f := range lit.Fields {
			if f.Name == sel.Field {
				return f.Value
			}
		}
		return e
	})
	return w.stmts(stmts)
}

// ctxExpr returns an Ident for the ctx draw-function parameter.
func ctxExpr(ctx *ir.Param) *ir.Ident {
	return &ir.Ident{Name: ctx.Name, Type: ctx.Type, Sym: ir.SymRef(ctx), Synthesized: true}
}

// ctxExprAs is the context where a payload declares it as t: the platform's
// own context type, which the context is typed as from the first payload that
// names it.
func ctxExprAs(ctx *ir.Param, t *ir.Type) *ir.Ident {
	if ctx.Type == nil {
		ctx.Type = t
	}
	return ctxExpr(ctx)
}

// dimLit is a canvas dimension as the literal a handler parameter binds to.
func dimLit(v int) ir.Expr {
	return &ir.Literal{Type: ir.TypInt, Value: strconv.Itoa(v)}
}
