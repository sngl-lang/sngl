package ir

// A drawing is a tree, and what makes a canvas a canvas is the family its rest
// slot accepts. These are the facts both the lowering and codegen ask about
// one, which is why they are here and not in either.
//
// There used to be a lowering pass that answered them privately, lifted a
// canvas's shapes out of the tree into a synthesized function and hung it off
// the node. The shapes stay where they were written now; what reads them is
// codegen, the way it reads any other family it renders.
//
// A fourth used to live here: CrossesTreeFamily, which reported a component
// hosting a family other than its own -- a window over widgets, a canvas over
// shapes -- and was where a node id stopped carrying. Both halves of that have
// been answered since. A window *counts*, conferring `option[T]` on a handle
// read from outside it, because the surface may not be open. And a canvas no
// longer stops the hoist at all: the id is ordinary, and it is the *read* that
// passNodePropReads answers with the expression the prop was given, because a
// shape is spliced into the calls that paint it and there is nothing left to
// ask. Refusing the id said the same thing by saying nothing.

// RestSlotFamily is the family a component's rest slot accepts, whichever family
// that is, as v holds it, and nil for a component that declares no rest slot
// or whose slot names no tree.
func RestSlotFamily(v View, comp *Component) *Component {
	if comp == nil {
		return nil
	}
	for _, s := range comp.Slots {
		if !s.Rest {
			continue
		}
		if f := TypeFamily(v, s.Content); f != nil {
			return f
		}
	}
	return nil
}

// IsShapeContainer reports whether a NodeInst hosts shapes without being one:
// a canvas, not a rect. A shape's own children are drawn by the emitter that
// draws it, so only the outermost host is a drawing.
func IsShapeContainer(ni *NodeInst) bool {
	return ni != nil && ni.Component.Raw != nil &&
		!IsShapeFamily(ni.Component.Raw.Family.Raw) &&
		IsShapeFamily(RestSlotFamily(nil, ni.Component.Raw))
}

// IsFamilyGenericNode reports whether a node's declaration belongs to no family,
// which is what `#[tree.none]` says and what `effect` and `timer` carry.
//
// Such a node may be placed in any tree, so a drawing holds them beside its
// shapes: an `effect` written in a canvas is the bracket that animates it. It
// paints nothing, so the draw walk keeps it as a child rather than painting
// it, and it is not a shape, so the widget walks skip it too.
func IsFamilyGenericNode(n *NodeInst) bool {
	return n != nil && n.Component.Raw != nil && n.Component.Raw.Family.Raw == nil
}

// WidgetChildren is what a walk over the *widget* tree sees beneath a node.
//
// A canvas's children are shapes, and a shape is not a widget: it has no id to
// address, no prop to patch and nothing to create. The passes that flatten the
// tree into createNode calls, allocate `__nN` refs for it, and turn a branch in
// it into a render slot all stop here.
//
// They never had to before because a lowering pass lifted a canvas's shapes out
// of the tree before any of them ran. Nothing lifts them now, and with the
// shapes left standing html turned the `if` around them into a reactive slot
// and gave two of them widget refs -- which is the whole of what those three
// passes had to be told.
//
// One function rather than the predicate written at each site: this repository
// records three separate cases of a walk being copied per caller and each copy
// forgetting a different arm.
func WidgetChildren(n *NodeInst) []Stmt {
	if IsShapeContainer(n) {
		return nil
	}
	return n.Children
}

// What passShapeDraw reads off a shape primitive hosting an image source -- a
// target's `canvasImage` -- and off the source it hosts: the handler painting an
// image a URL names, the pair bracketing a drawing painted in place, and the
// prop a URL source carries.
const (
	DrawSourceURL   = "url"
	DrawSourceEnter = "enter"
	DrawSourceLeave = "leave"
	ImageSourceURL  = "url"
)

// IsImageSourceHost reports whether a shape primitive paints the image source
// its rest slot holds.
func IsImageSourceHost(comp *Component) bool {
	return comp != nil && comp.Intrinsic != "" && IsShapeFamily(comp.Family.Raw) && IsImageSourceFamily(RestSlotFamily(nil, comp))
}
