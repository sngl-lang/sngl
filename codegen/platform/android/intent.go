package android

import (
	"sync"

	"duckfam.us/sngl/internal/parser"
	"slices"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// intentIntrinsic is `android.intent(p)`: the Intent that starts the activity
// component the node `#p` is, `android.content.Intent(SnglProcess.context,
// Player::class.java)`. The argument is read by its type, the component, whose
// host class names the Kotlin class; a bare component name is no value, so the
// activity is named by the `#id` of the node that renders it. checkIntents
// declines the calls that name no class this build declares.
const intentIntrinsic = intrinsicNS + "intent"

func init() {
	codegen.RegisterPlatformIntrinsic("android", intentIntrinsic, emitIntent)
}

// intentComponent is the component the argument of an intent call is.
func intentComponent(pkg *ir.Package, arg ir.Expr) *ir.Component {
	t := arg.ExprType()
	if t == nil || t.Decl.IsNil() {
		return nil
	}
	c, _ := t.Decl.In(pkg).(*ir.Component)
	return c
}

// intentCalls are the arguments of the `android.intent` calls a build has
// emitted, by package, which checkIntents reads and clears: a build that
// reaches no such call makes none of this, and walks nothing.
var intentCalls sync.Map // *ir.Package -> []ir.Expr

func emitIntent(pkg *ir.Package, args []ir.Expr, _ func(ir.Expr) string) (string, []string) {
	if len(args) != 1 {
		return "", nil
	}
	calls, _ := intentCalls.Load(pkg)
	list, _ := calls.([]ir.Expr)
	intentCalls.Store(pkg, append(list, args[0]))
	c := intentComponent(pkg, args[0])
	if notActivity(c, args[0]) != nil {
		// An expression has no error to return: checkIntents declines it.
		return "android.content.Intent()", nil
	}
	return "android.content.Intent(SnglProcess.context, " + c.HostClass.Name + "::class.java)", nil
}

// checkIntents declines an `android.intent` call that names no activity class
// of this build: a component that is no activity, one the app does not render
// beside the others, or any in a sources-only build, whose activities are the
// host's classes.
func checkIntents(pkg *ir.Package, classes []hostClass, cfg Config) error {
	calls, ok := intentCalls.LoadAndDelete(pkg)
	if !ok {
		return nil
	}
	for _, arg := range calls.([]ir.Expr) {
		name := intentArg(arg)
		comp := intentComponent(pkg, arg)
		if err := notActivity(comp, arg); err != nil {
			return err
		}
		if !cfg.Main {
			return ir.Decline("android", "android.intent(%s): a sources-only build's activities are the host's classes; start it from the host", name)
		}
		if !slices.ContainsFunc(classes, func(hc hostClass) bool { return hc.Decl.Component == comp.HostClass.Component }) {
			return ir.Decline("android", "android.intent(%s): the activity %s is not rendered in this app; render it in android.app beside the others", name, comp.Name)
		}
	}
	return nil
}

// intentArg is the argument as the program wrote it: the `#id`, a literal's
// text, and otherwise its type.
func intentArg(arg ir.Expr) string {
	switch a := arg.(type) {
	case *ir.Ident:
		return a.Name
	case *ir.Literal:
		if a.AST != nil {
			return parser.FormatExpr(a.AST)
		}
		if a.Type != nil && a.Type.Kind != ir.TypeString {
			return a.Value + a.Suffix
		}
	}
	if t := arg.ExprType(); t != nil {
		return t.String()
	}
	return "?"
}

// notActivity declines a component that is no activity class.
func notActivity(c *ir.Component, arg ir.Expr) error {
	if c != nil && c.HostClass != nil && c.HostClass.Kind == "activity" {
		return nil
	}
	who := intentTypeName(arg)
	if c != nil {
		who = c.Name
	}
	return ir.Decline("android", "android.intent(%s): %s is no activity component (#[android.component(activity)])", intentArg(arg), who)
}

// intentTypeName is the type of the argument, what it is where it is no
// component.
func intentTypeName(arg ir.Expr) string {
	if t := arg.ExprType(); t != nil {
		return t.String()
	}
	return "?"
}
