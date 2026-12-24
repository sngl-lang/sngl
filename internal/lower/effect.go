package lower

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"duckfam.us/sngl/ast"
	"duckfam.us/sngl/ir"
)

// passEffect turns each `effect` node into the calls that run its bracket.
//
// Placed before passReactivity, which is the whole reason the box a fetch
// answers into needs no machinery of its own: a mount handler that writes state
// becomes an ordinary assignment in the owner's body, so the ordinary updater
// injection sees it and patches whatever reads it. Lowered after that pass the
// assignment would be invisible and every backend would need telling that the
// value had changed.
//
// A platform that emits the node itself gets only the reports. Compose
// brackets a keyed lifetime natively, and DisposableEffect says what @mount and
// @unmount mean more directly than the calls this pass builds; Features.Effects
// is how it asks. It knows nothing of writes, so `@update` and a list's change
// events are lowered here on every target, and the node is left standing with
// the two handlers the platform answers.
var passEffect = pass{
	name:    "Effect",
	enabled: func(Features) bool { return true },
	apply:   lowerEffects,
}

// TeardownFunc is the name of the handler a platform calls when the program is
// going away. Nothing guarantees it runs -- a killed process and a closed tab
// both skip it -- so what belongs in it is what a healthy exit should release,
// never what correctness depends on.
const TeardownFunc = "__snglTeardown"

// lowerEffects replaces every `effect` node with a settle function.
//
// The node leaves the tree entirely. An effect renders nothing, so the only
// thing its position gave it was a lifetime -- and a lifetime is expressible as
// data: the list of keys the position describes right now. One `effect` written
// at component top level describes one key always; one inside an `if` describes
// one key or none; one inside a `for` describes a key per element; one in that
// `for`'s `else` describes one key when the iterable is empty and none
// otherwise, since that is what `else` means. Reconciling that list against the
// list the running brackets hold is mount and unmount, and it is the same three
// statements for all four positions. That is why
// there is no case here for "an effect inside reactive control flow": the
// position is read off the enclosing `if`/`for` when the settle function is
// built, and never asked about again.
func lowerEffects(pkg *ir.Package, feats Features, _ Options) error {
	if pkg == nil {
		return nil
	}
	st := &effectState{pkg: pkg, native: feats.Effects, reactive: collectReactiveVars(pkg), byVar: map[*ir.Var][]*loweredEffect{}, dirtyBy: map[*ir.Var][]*loweredEffect{}, rekeyBy: map[*ir.Var][]*loweredEffect{}, cellBy: map[*ir.Var][]*loweredEffect{}}
	for _, o := range ir.Owners(pkg) {
		dropUnreadCopyKeys(pkg, o.Stmts())
		if err := st.owner(o); err != nil {
			return err
		}
	}
	st.buildGroups()
	st.injectSettles()
	st.buildSettles()
	st.colorAsync()
	return st.finishTeardown()
}

type effectState struct {
	bodies bodyRefs
	pkg    *ir.Package
	// native is a platform that brackets a lifetime itself: only the reports
	// are lowered, and the node keeps @mount and @unmount.
	native   bool
	reactive map[*ir.Var]bool
	counter  int
	counters map[*ir.Component]int
	// effects is every bracket the program placed, in the order it wrote
	// them. Teardown runs in reverse of it.
	effects []*loweredEffect
	// byVar is the settle each state var triggers: writing it may change the
	// list of keys some position describes.
	byVar map[*ir.Var][]*loweredEffect
	// dirtyBy is the brackets with an `@update` a write to each state var
	// marks owed one: those whose `on` reads it.
	dirtyBy map[*ir.Var][]*loweredEffect
	// rekeyBy is the brackets under a loop whose key reads the loop's
	// variable, by the list the loop walks: a write to it reaches every copy
	// whose key it changed.
	rekeyBy map[*ir.Var][]*loweredEffect
	// cellBy is the brackets with an `@update` keyed on a cell of each state
	// var, which a write reaches by where it landed rather than by the var
	// alone (notesFor).
	cellBy map[*ir.Var][]*loweredEffect
	// temps numbers the index temps a noted write binds.
	temps int
	// groups is one settle entry point per scope holding effects, in the
	// order the scopes were walked.
	groups []*effectGroup
}

// effectGroup is every bracket one scope holds, and the single function that
// settles all of them.
//
// One function rather than one per bracket because the order across brackets
// is part of the contract: the interpreter ends every dying lifetime before it
// begins any new one, so calling two per-bracket settles in a row -- which is
// what this pass used to emit -- gives -A,+A,-B,+B where the language says
// -B,-A,+A,+B. A program that hands a resource from one bracket to the next
// held two of it for the length of that window.
type effectGroup struct {
	comp   *ir.Component
	prefix string
	fxs    []*loweredEffect
	// settling and pending are the re-entrancy guard: a settle reached
	// from inside a running one records that another pass is owed instead of
	// starting one, and the running pass takes it. The test this replaces was
	// on the callee's *name*, so it saw only the immediate call and one hop
	// through an ordinary helper recursed until the stack gave out.
	settling *ir.Var
	pending  *ir.Var
	// torn is set by the teardown, and a settle after it does nothing. An
	// answer reaching a torn-down instance is stale, since the teardown
	// ended its attempt, but a stale answer still settles, and a settle
	// there found every bracket the teardown had let go of still wanted and
	// mounted it again: it asked a second time, and rendered into a box the
	// destroy had freed (cmd/sngl/testdata/async_query_destroyed_instance_runs.txt).
	torn   *ir.Var
	settle *ir.Func
	// called says something beside the body's end settles the scope: a write,
	// or the setter of a prop. One nothing calls runs once, begins what its
	// brackets describe, and has nothing to compare, guard or repeat.
	called bool
}

// call settles g from a write or a setter.
func (g *effectGroup) call() ir.Stmt {
	g.called = true
	return callOf(g.settle)
}

// maxEffectSettleSteps bounds the settle loop: an effect that rekeys itself
// describes a different tree every pass and never settles.
//
// A pass here is the whole group -- every bracket's down and up -- so the
// number bounds how many times the handlers may make more work for themselves,
// and not how many brackets a scope may hold. That distinction is the one this
// used to get wrong on the other side: interp counted handlers run, so a scope
// with more brackets than the bound was told an effect was rekeying itself.
// interp's maxEffectRestarts is the same question asked per bracket.
//
// Reaching the bound raises, in buildGroups. It used to stop silently, which
// left a program running with brackets that did not describe its tree while the
// interpreter refused that same program.
const maxEffectSettleSteps = 512

// loweredEffect is one `effect` node after lowering: the state that says which
// lifetimes are running, the two handler bodies, and the functions that move
// the one to match what the program now describes.
type loweredEffect struct {
	// comp names the scope the effect was written in; nil is the package. Held rather than the *ir.Owner it came from, because Owners
	// hands out a fresh value per call and two of them for one component must
	// compare equal.
	comp *ir.Component
	// prefix is what every name this bracket synthesizes starts with.
	prefix string
	// live is `list[T]`: the key each running lifetime is keyed on, in mount
	// order. Its length is how many brackets this position currently holds.
	live *ir.Var
	// keyVar holds the key of the lifetime a handler is being run for, or is
	// nil where the call site wrote no `on`. Set immediately before each call,
	// which is what lets a handler be passed the key ITS OWN lifetime had:
	// teardown needs the outgoing value, and by then `on` reads the next one.
	keyVar *ir.Var
	// constKey is a key no write can move, which a handler reads as itself: the
	// bracket is one without a key otherwise.
	constKey ir.Expr
	// elem is live's element type -- the `on` expression's type, or bool where
	// there is no `on` and only presence distinguishes two states.
	elem *ir.Type
	// desired is the key list the position describes right now. A scope var
	// rather than a local, because the two halves of a settle are two
	// functions: down computes it and ends every lifetime it no longer names,
	// up begins every one it newly names.
	desired *ir.Var
	// paths and livePaths are desired's and live's copies, under a loop: the
	// loops' indices of the copy each key is the bracket of
	// (copyPaths). The copy is a bracket's identity, as its mounted path is
	// the interpreter's, so one dropping out under an `if` leaves the copies
	// after it running; matched by place in the list, each was ended and
	// begun again.
	paths, livePaths *ir.Var
	// pathAt and liveAt are where each path is in paths and livePaths, so a
	// settle finds a copy's bracket in one step rather than a walk of the
	// list per copy.
	pathAt, liveAt *ir.Var
	pathLoops      []*ir.For
	mount          *ir.Func
	unmount        *ir.Func
	// update is the `@update` handler, and dirty the flag every write to what
	// `on` reads sets and the settle clears as it runs the handler: a report
	// of writes, so one of the value the key already held counts, and any
	// number before a settle are one report. key and frames are what the
	// settle evaluates the key and the position from when it does.
	update *ir.Func
	dirty  *ir.Var
	// absent says the position described no key at the last report, for a
	// bracket under an `if` but no loop: one it describes now began its
	// lifetime in this pass, after every write that set dirty. False to start,
	// since an instance may never settle before its first write. A loop's
	// copies would need keys, so it keeps none.
	absent *ir.Var
	// keys is each copy's key at the last pass, by the copy, for a computed
	// key under a loop: an `@update` is owed to a copy the last pass
	// described, and after a write to the list the loop walks (rekey) only
	// to one whose key changed. A copy the last pass did not describe was
	// made with its key and is owed nothing; a position of `if`s keeps the
	// same with absent.
	keys, rekey *ir.Var
	loops       []*ir.For
	// mark sets dirty, for a test body: a test reaches the instance's state
	// through the instance, and html keeps a synthesized var where only the
	// page's script can name it. Built the first time a test needs it.
	mark      *ir.Func
	rekeyMark *ir.Func
	key       ir.Expr
	frames    []effectFrame
	// cell is the cell `on` names, or nil for a computed key, whose writes
	// mark it by the vars it reads.
	cell *effectCell
	// changes is the list change handlers the call site wrote, by event;
	// kinds, ats and items the queue of writes they are owed; atVar and
	// itemVar what a handler's parameters read; length the list's length
	// before an insert, which its note compares; notes the note functions
	// built so far.
	changes map[string]*ir.Func
	// copies is the queue's fourth column under a loop that steps into the
	// key -- which copy each write reached -- and dirtyAt the copies owed an
	// `@update`, dirty then meaning every copy.
	copies, dirtyAt *ir.Var
	kinds, ats      *ir.Var
	items           *ir.Var
	atVar, itemVar  *ir.Var
	length          *ir.Var
	notes           map[string]*ir.Func
	// on is the key the bracket holds a lifetime per, nil for one it holds
	// without.
	on ir.Expr
	// down and up are nil for a bracket with neither @mount nor @unmount,
	// which reports writes and holds no lifetime.
	down *ir.Func
	up   *ir.Func
	// enter is an Enter bracket's one function (lowerEnter), which has no
	// down or up.
	enter *ir.Func
	// forget drops the cells of the copies enter saw leave, nil where it keeps
	// them.
	forget *ir.Func
	// group is the scope's settle entry point, which calls this bracket's two
	// halves in their place among the others.
	group *effectGroup
	// single is a bracket no loop repeats, so one or none: live is then a flag
	// rather than a list, and keyVar the key it runs under (singleHalves).
	single bool
	// ends and begins are a single bracket's halves of a settle, which stand in
	// the settle itself.
	ends, begins []ir.Stmt
	// tear unmounts everything still running, for the program's way out. Nil
	// when the bracket has no `@unmount` to run.
	tear *ir.Func
}

// effectFrame is one enclosing `if` or `for` between the owner's body and the
// effect. The chain of them is the position, and the settle function rebuilds
// it around a single push to say which keys that position describes.
type effectFrame struct {
	// cond is the condition of an enclosing `if`, with neg set when the effect
	// sits in its `else`.
	cond ir.Expr
	neg  bool
	// loop is the enclosing `for`, or nil when this frame is an `if`.
	loop *ir.For
	// loopElse marks the frame as that `for`'s `else` rather than its body.
	// The two are opposite positions over the same iterable -- the body
	// describes a key per element, the else exactly one when there are none --
	// so a frame that recorded only the loop rebuilt the else as the loop and
	// mounted the bracket once per element.
	loopElse bool
}

func (st *effectState) owner(o ir.Owner) error {
	from := len(st.effects)
	body, err := st.stmts(o.Stmts(), &o, nil)
	if err != nil {
		return err
	}
	*o.Body = body
	st.remountOnBuild(&o, st.effects[from:])
	return nil
}

// stmts rewrites one statement list, dropping every effect in it and recording
// the position it was written at.
//
// frames is that position: the `if`/`for` chain from the owner's body down to
// here. An `if` or `for` left with nothing in it is dropped, because it only
// ever held the effect and passReactivity would otherwise synthesize a slot to
// re-render an empty body.
func (st *effectState) stmts(stmts []ir.Stmt, o *ir.Owner, frames []effectFrame) ([]ir.Stmt, error) {
	stmts = joinEnters(st.pkg, stmts)
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.NodeInst:
			if isEffectNode(st.pkg, n) {
				if err := st.lowerOne(n, o, frames); err != nil {
					return nil, err
				}
				if kept := st.nativeHalf(n); kept != nil {
					out = append(out, kept)
				}
				continue
			}
			kids, err := st.stmts(n.Children, o, frames)
			if err != nil {
				return nil, err
			}
			n.Children = kids
			out = append(out, n)
		case *ir.If:
			b, err := st.stmts(n.Body, o, pushFrame(frames, effectFrame{cond: n.Cond}))
			if err != nil {
				return nil, err
			}
			e, err := st.stmts(n.Else, o, pushFrame(frames, effectFrame{cond: n.Cond, neg: true}))
			if err != nil {
				return nil, err
			}
			n.Body, n.Else = b, e
			if len(n.Body) == 0 && len(n.Else) == 0 {
				continue
			}
			out = append(out, n)
		case *ir.Match:
			empty := true
			for i, arm := range n.Arms {
				b, err := st.stmts(arm.Body, o, pushFrame(frames, effectFrame{cond: n.Taken(i)}))
				if err != nil {
					return nil, err
				}
				arm.Body = b
				empty = empty && len(b) == 0
			}
			if empty {
				continue
			}
			out = append(out, n)
		case *ir.For:
			b, err := st.stmts(n.Body, o, pushFrame(frames, effectFrame{loop: n}))
			if err != nil {
				return nil, err
			}
			e, err := st.stmts(n.Else, o, pushFrame(frames, effectFrame{loop: n, loopElse: true}))
			if err != nil {
				return nil, err
			}
			n.Body, n.Else = b, e
			if len(n.Body) == 0 && len(n.Else) == 0 {
				continue
			}
			out = append(out, n)
		case *ir.SlotInst:
			kids, err := st.stmts(n.Children, o, frames)
			if err != nil {
				return nil, err
			}
			n.Children = kids
			out = append(out, n)
		case *ir.ErrorBoundary:
			kids, err := st.stmts(n.Children, o, frames)
			if err != nil {
				return nil, err
			}
			n.Children = kids
			out = append(out, n)
		default:
			out = append(out, s)
		}
	}
	return out, nil
}

// joinEnters makes one bracket of the Enter brackets written at one position
// under one key, which a splice writes one of per component it splices. Every
// Enter of a scope runs ahead of its other brackets, so nothing between two of
// them can tell.
func joinEnters(pkg *ir.Package, stmts []ir.Stmt) []ir.Stmt {
	var firsts []*ir.NodeInst
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		n, ok := s.(*ir.NodeInst)
		if !ok || !n.Enter {
			out = append(out, s)
			continue
		}
		at := slices.IndexFunc(firsts, func(f *ir.NodeInst) bool {
			return sameKey(pkg, effectKeyExpr(f), effectKeyExpr(n))
		})
		if at >= 0 {
			into := firsts[at].Handler(ir.EffectMount)
			into.Block = append(into.Block, n.Handler(ir.EffectMount).Block...)
			firsts[at].CopyCells = append(firsts[at].CopyCells, n.CopyCells...)
			continue
		}
		firsts = append(firsts, n)
		out = append(out, s)
	}
	return out
}

// sameKey reports whether a and b are one key, of the forms CopyIdentity
// writes; a loop identity of another form is not known to be the same.
func sameKey(pkg *ir.Package, a, b ir.Expr) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	switch x := a.(type) {
	case *ir.Ident:
		y, ok := b.(*ir.Ident)
		return ok && x.Sym != (ir.Ref[ir.Symbol]{}) && x.Sym == y.Sym && x.Member == y.Member
	case *ir.Conversion:
		y, ok := b.(*ir.Conversion)
		return ok && x.Type.Equal(y.Type) && sameKey(pkg, x.Operand, y.Operand)
	case *ir.Binary:
		y, ok := b.(*ir.Binary)
		return ok && x.Op == y.Op && sameKey(pkg, x.Left, y.Left) && sameKey(pkg, x.Right, y.Right)
	case *ir.Select:
		y, ok := b.(*ir.Select)
		return ok && x.Field == y.Field && sameKey(pkg, x.Operand, y.Operand)
	case *ir.Call:
		y, ok := b.(*ir.Call)
		return ok && !x.Func.IsNil() && x.Func == y.Func && x.Func.In(pkg).Purity == ir.PurityPure &&
			x.Receiver == nil && y.Receiver == nil &&
			slices.EqualFunc(x.Args, y.Args, func(a, b ir.CallArg) bool {
				return a.Name == b.Name && sameKey(pkg, a.Value, b.Value)
			})
	case *ir.StructLit:
		y, ok := b.(*ir.StructLit)
		return ok && x.Type.Equal(y.Type) && len(x.Fields) == 0 && len(y.Fields) == 0
	}
	return ir.SameConstant(a, b)
}

// lowerOne replaces one effect with the state and the functions that run it.
//
// The handler bodies become funcs rather than being spliced, because a bracket
// has more than one call site -- the settle, and the program's way out -- and
// inlining would copy the body to each.
func (st *effectState) lowerOne(n *ir.NodeInst, o *ir.Owner, frames []effectFrame) error {
	prefix := "__effect" + strconv.Itoa(st.number(o.Comp))
	if n.Enter {
		if !st.native {
			st.lowerEnter(n, o, frames, prefix)
		}
		return nil
	}

	key := effectKeyExpr(n)
	fx := &loweredEffect{comp: o.Comp, elem: ir.TypBool, prefix: prefix}
	if n.Handler(ir.EffectUpdate) == nil && ir.SameConstant(key, deepCloneExpr(key)) {
		fx.constKey = key
		key = nil
	}
	if key != nil {
		fx.elem = key.ExprType()
		fx.keyVar = &ir.Var{
			Name:        prefix + "_key",
			Type:        fx.elem,
			Init:        ir.ZeroExpr(fx.elem),
			Synthesized: true,
		}
	}
	if err := st.checkHandlerScope(n, frames); err != nil {
		return err
	}
	if !st.native {
		fx.mount = st.handlerFunc(n, ir.EffectMount, prefix+"_mount", o, fx)
		fx.unmount = st.handlerFunc(n, ir.EffectUnmount, prefix+"_unmount", o, fx)
	}
	fx.update = st.handlerFunc(n, ir.EffectUpdate, prefix+"_update", o, fx)
	if fx.mount == nil && fx.unmount == nil && fx.update == nil {
		return nil
	}
	if key != nil {
		fx.cell = cellOfKey(st.pkg, key, frames)
	}
	if err := st.lowerChanges(n, o, fx, key); err != nil {
		return err
	}
	if fx.keyVar != nil {
		st.addVar(o, fx.keyVar)
	}
	if fx.update != nil {
		fx.key, fx.frames = key, frames
		fx.dirty = &ir.Var{
			Name:        prefix + "_dirty",
			Type:        ir.TypBool,
			Init:        &ir.Literal{Type: ir.TypBool, Value: "false"},
			Synthesized: true,
		}
		st.addVar(o, fx.dirty)
		if fx.cell != nil && fx.cell.loop != nil {
			fx.dirtyAt = &ir.Var{Name: prefix + "_dirtyAt", Type: ir.ListOf(ir.TypInt), Init: &ir.ListLit{Type: ir.ListOf(ir.TypInt)}, Synthesized: true}
			st.addVar(o, fx.dirtyAt)
		} else if len(frames) > 0 && !slices.ContainsFunc(frames, func(f effectFrame) bool { return f.loop != nil && !f.loopElse }) {
			fx.absent = &ir.Var{Name: prefix + "_absent", Type: ir.TypBool, Init: &ir.Literal{Type: ir.TypBool, Value: "false"}, Synthesized: true}
			st.addVar(o, fx.absent)
		}
		if fx.cell != nil {
			st.cellBy[fx.cell.root] = append(st.cellBy[fx.cell.root], fx)
		} else {
			direct := st.reactiveVarsIn(key)
			for _, v := range direct {
				st.dirtyBy[v] = append(st.dirtyBy[v], fx)
			}
			if loops := positionLoops(frames); key != nil && len(loops) > 0 {
				keysT := ir.MapOf(ir.TypString, key.ExprType())
				fx.keys = &ir.Var{Name: prefix + "_keys", Type: keysT, Init: &ir.MapLitIR{Type: keysT}, Synthesized: true}
				fx.rekey = &ir.Var{Name: prefix + "_rekey", Type: ir.TypBool, Init: &ir.Literal{Type: ir.TypBool, Value: "false"}, Synthesized: true}
				fx.loops = loops
				st.addVar(o, fx.keys)
				st.addVar(o, fx.rekey)
				for _, v := range st.loopIterableVars(key, frames) {
					if !slices.Contains(direct, v) {
						st.rekeyBy[v] = append(st.rekeyBy[v], fx)
					}
				}
			}
		}
	}
	if fx.mount == nil && fx.unmount == nil {
		// Reports only: no lifetime to hold, so nothing to keep the keys of.
		st.track(fx, key, frames)
		return nil
	}
	fx.on = key
	if fx.update == nil && len(positionLoops(frames)) == 0 {
		fx.single, fx.frames = true, frames
		fx.live = st.flagVar(o, prefix+"_live")
		if fx.unmount != nil {
			fx.tear = st.singleTear(fx)
			st.addFunc(o, fx.tear)
		}
		st.track(fx, key, frames)
		return nil
	}
	fx.live = &ir.Var{
		Name:        prefix + "_live",
		Type:        ir.ListOf(fx.elem),
		Init:        &ir.ListLit{Type: ir.ListOf(fx.elem)},
		Synthesized: true,
	}
	st.addVar(o, fx.live)
	fx.desired = &ir.Var{
		Name:        prefix + "_desired",
		Type:        ir.ListOf(fx.elem),
		Init:        &ir.ListLit{Type: ir.ListOf(fx.elem)},
		Synthesized: true,
	}
	st.addVar(o, fx.desired)
	st.copyPaths(o, fx, frames)

	fx.down = st.downFunc(prefix, fx, key, frames)
	st.addFunc(o, fx.down)
	fx.up = st.upFunc(prefix, fx)
	st.addFunc(o, fx.up)
	if fx.unmount != nil {
		fx.tear = st.tearFunc(prefix, fx)
		st.addFunc(o, fx.tear)
	}
	st.track(fx, key, frames)
	return nil
}

// track adds fx to the program's brackets. A write to any state the position
// reads may change the list of keys it describes -- the `on` expression's own
// dependencies, and those of every condition and iteration between it and the
// body. A position that reads nothing reactive describes one list forever.
func (st *effectState) track(fx *loweredEffect, key ir.Expr, frames []effectFrame) {
	st.effects = append(st.effects, fx)
	for _, v := range st.positionVars(key, frames, fx.comp) {
		st.byVar[v] = append(st.byVar[v], fx)
	}
}

// lowerEnter lowers an Enter bracket to one function the settle runs ahead of
// every other bracket of the scope, so a key or an @mount written after it
// already reads what it set. Its @mount is run inside the rebuilt position, a
// loop's variables in scope, for each key the position describes that it did
// not at the last pass, and never from outside it: it has no @unmount.
//
//	func __effectN_enter() {
//	    __effectN_desired = []
//	    <the if/for chain> {
//	        __effectN_fresh := true
//	        if __effectN_desired.length() < __effectN_live.length() {
//	            __effectN_fresh = __effectN_live[__effectN_desired.length()] != <on>
//	        }
//	        if __effectN_fresh { <@mount> }
//	        __effectN_desired.push(<on>)
//	    }
//	    __effectN_live = __effectN_desired
//	}
func (st *effectState) lowerEnter(n *ir.NodeInst, o *ir.Owner, frames []effectFrame, prefix string) {
	var mount []ir.Stmt
	if h := n.Handler(ir.EffectMount); h != nil {
		mount = h.Block
	}
	key := effectKeyExpr(n)
	fx := &loweredEffect{comp: o.Comp, elem: ir.TypBool, prefix: prefix}
	if key != nil {
		fx.elem = key.ExprType()
	}
	listT := ir.ListOf(fx.elem)
	fx.live = &ir.Var{Name: prefix + "_live", Type: listT, Init: &ir.ListLit{Type: listT}, Synthesized: true}
	fx.desired = &ir.Var{Name: prefix + "_desired", Type: listT, Init: &ir.ListLit{Type: listT}, Synthesized: true}
	st.addVar(o, fx.live)
	st.addVar(o, fx.desired)
	paths := st.copyPaths(o, fx, frames)

	at := func() ir.Expr { return callListLength(st.varIdent(fx.desired)) }
	push := func() ir.Expr {
		if key == nil {
			return &ir.Literal{Type: ir.TypBool, Value: "true"}
		}
		return deepCloneExpr(key)
	}
	freshSym := &ir.Var{Name: prefix + "_fresh", Type: ir.TypBool, Synthesized: true}
	fresh := func() *ir.Ident {
		return &ir.Ident{Name: freshSym.Name, Type: ir.TypBool, Sym: ir.SymRef(freshSym), Synthesized: true}
	}
	leaf := []ir.Stmt{
		&ir.LocalVar{Name: freshSym.Name, Type: ir.TypBool, Sym: freshSym, Init: &ir.Literal{Type: ir.TypBool, Value: "true"}},
	}
	if paths != nil {
		// The copy's own, wherever the last pass held it.
		atSym := &ir.Var{Name: prefix + "_at", Type: ir.TypInt, Synthesized: true}
		atRef := func() *ir.Ident {
			return &ir.Ident{Name: atSym.Name, Type: ir.TypInt, Sym: ir.SymRef(atSym), Synthesized: true}
		}
		leaf = append(leaf,
			&ir.LocalVar{Name: atSym.Name, Type: ir.TypInt, Sym: atSym, Init: st.pathIndex(fx.liveAt, paths())},
			&ir.If{
				Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinGte, Left: atRef(), Right: intLiteralLit(0)},
				Body: []ir.Stmt{&ir.Assign{Target: fresh(), Op: ast.AssignSet, Value: rebuildDiffers(st.pkg,
					&ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: atRef()},
					push(),
					fx.elem,
				)}},
			},
		)
		leaf = append(leaf, st.pushPath(fx, paths())...)
	} else {
		leaf = append(leaf, &ir.If{
			Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: at(), Right: callListLength(st.varIdent(fx.live))},
			Body: []ir.Stmt{&ir.Assign{Target: fresh(), Op: ast.AssignSet, Value: rebuildDiffers(st.pkg,
				&ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: at()},
				push(),
				fx.elem,
			)}},
		})
	}
	leaf = append(leaf,
		&ir.If{Cond: fresh(), Body: mount},
		callListPush(st.varIdent(fx.desired), push(), fx.elem),
	)
	block := []ir.Stmt{&ir.Assign{Target: st.varIdent(fx.desired), Op: ast.AssignSet, Value: &ir.ListLit{Type: listT}}}
	block = append(block, st.resetPaths(fx)...)
	block = append(block, st.positionBlock(prefix, frames, leaf)...)
	block = append(block, st.forgetCells(o, fx, n.CopyCells)...)
	block = append(block, &ir.Assign{Target: st.varIdent(fx.live), Op: ast.AssignSet, Value: st.varIdent(fx.desired)})
	block = append(block, st.keepPaths(fx)...)
	fx.enter = &ir.Func{
		Name:        prefix + "_enter",
		Return:      ir.TypVoid,
		Purity:      ir.PurityMutates,
		Synthesized: true,
		Block:       block,
	}
	st.addFunc(o, fx.enter)
	st.track(fx, key, frames)
}

// forgetCells drops the cells of a copy that left its loop, which the enter
// alone sees go: it lists the copies the position no longer describes, and a
// function the settle runs last, once the brackets inside them have read their
// cells to unmount, removes each. Nothing is built for a loop keyed by
// position, whose cells number no more than its longest list.
//
//	for __path = __effectN_livePaths {
//	    if !__effectN_pathAt.contains(__path) { __effectN_left.push(__path) }
//	}
//
//	func __effectN_forget() {
//	    for __key = __effectN_left { <cell>.remove(__key) ... }
//	    __effectN_left = []
//	}
func (st *effectState) forgetCells(o *ir.Owner, fx *loweredEffect, cells []*ir.Var) []ir.Stmt {
	cells = slices.DeleteFunc(slices.Clone(cells), func(v *ir.Var) bool { return !slices.Contains(o.Vars, v) })
	if len(cells) == 0 || !Keyed(fx.pathLoops) {
		return nil
	}
	listT := ir.ListOf(ir.TypString)
	left := &ir.Var{Name: fx.prefix + "_left", Type: listT, Init: &ir.ListLit{Type: listT}, Synthesized: true}
	st.addVar(o, left)
	ident := func(v *ir.LoopVar) ir.Expr {
		return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true}
	}
	key := &ir.LoopVar{Name: fx.prefix + "_gone", Type: ir.TypString}
	var remove []ir.Stmt
	for _, v := range cells {
		remove = append(remove, &ir.CallStmt{Call: &ir.Call{
			Type: ir.TypVoid,
			Func: ir.RefTo(ir.IntrinsicMethod("remove", "map.remove", v.Type, ir.TypVoid)),
			Args: []ir.CallArg{{Value: st.varIdent(v)}, {Value: ident(key)}},
		}})
	}
	fx.forget = &ir.Func{
		Name:        fx.prefix + "_forget",
		Return:      ir.TypVoid,
		Purity:      ir.PurityMutates,
		Synthesized: true,
		Block: []ir.Stmt{
			&ir.For{Key: key.Name, KeySym: key, Iter: st.varIdent(left), ElemType: ir.TypString, Body: remove},
			&ir.Assign{Target: st.varIdent(left), Op: ast.AssignSet, Value: &ir.ListLit{Type: listT}},
		},
	}
	st.addFunc(o, fx.forget)

	path := &ir.LoopVar{Name: fx.prefix + "_path", Type: ir.TypString}
	return []ir.Stmt{&ir.For{
		Key: path.Name, KeySym: path, Iter: st.varIdent(fx.livePaths), ElemType: ir.TypString,
		Body: []ir.Stmt{&ir.If{
			Cond: &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: callMapContains(st.varIdent(fx.pathAt), ident(path), ir.TypInt)},
			Body: []ir.Stmt{callListPush(st.varIdent(left), ident(path), ir.TypString)},
		}},
	}}
}

// nativeHalf is what a platform bracketing a lifetime itself is left of an
// effect node: the node with its @mount and @unmount, or nil where it has
// neither or the platform brackets nothing.
func (st *effectState) nativeHalf(n *ir.NodeInst) *ir.NodeInst {
	if !st.native {
		return nil
	}
	n.Props = slices.DeleteFunc(n.Props, func(a ir.Arg) bool {
		return a.Event && a.Name != ir.EffectMount && a.Name != ir.EffectUnmount
	})
	if !n.HasHandlers() {
		return nil
	}
	return n
}

// downFunc builds the first half of a settle: what the position describes now,
// and the end of every lifetime that description no longer names.
//
//	func __effectN_down() {
//	    __effectN_desired = []
//	    <the if/for chain> { __effectN_desired.push(<on>) }
//	    for __i, _ = __effectN_live {                    // teardown, newest first
//	        __j = __effectN_live.length() - 1 - __i
//	        if __j >= __effectN_desired.length()               { __effectN_key = __effectN_live[__j]; __effectN_unmount() }
//	        else if __effectN_desired[__j] != __effectN_live[__j] { ... same ... }
//	    }
//	}
//
// The index is the identity: two renders describe the same bracket at the same
// position, and `on` then says whether that bracket's lifetime continues. This
// is the mounted path the interpreter keys on, written as a list because a
// position under a `for` has as many as the iteration has elements.
//
// The comparison is rebuildDiffers', not a bare `!=`: a struct key compares
// field by field so that it means the same thing on every target. The checker
// has already refused an `on` no walk can compare.
func (st *effectState) downFunc(prefix string, fx *loweredEffect, key ir.Expr, frames []effectFrame) *ir.Func {
	listT := ir.ListOf(fx.elem)
	desired := func() *ir.Ident { return st.varIdent(fx.desired) }

	// The key this position describes. Without an `on` every bracket carries
	// the same value, so only how many there are can differ -- which is
	// exactly what an effect with no key means.
	push := deepCloneExpr(key)
	if push == nil {
		push = &ir.Literal{Type: ir.TypBool, Value: "true"}
	}

	block := []ir.Stmt{
		&ir.Assign{Target: desired(), Op: ast.AssignSet, Value: &ir.ListLit{Type: listT}},
	}
	block = append(block, st.resetPaths(fx)...)
	leaf := []ir.Stmt{callListPush(desired(), push, fx.elem)}
	if fx.paths != nil {
		leaf = append(leaf, st.pushPath(fx, CopyIdentity(fx.pathLoops))...)
	}
	block = append(block, st.positionBlock(prefix, frames, leaf)...)

	if fx.unmount != nil {
		idx := &ir.LoopVar{Name: prefix + "_i", Type: ir.TypInt}
		jSym := &ir.Var{Name: prefix + "_j", Type: ir.TypInt, Synthesized: true}
		j := func() *ir.Ident {
			return &ir.Ident{Name: jSym.Name, Type: ir.TypInt, Sym: ir.SymRef(jSym), Synthesized: true}
		}
		run := []ir.Stmt{
			&ir.Assign{Target: st.varIdent(fx.keyVar), Op: ast.AssignSet, Value: &ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: j()}},
			startOf(fx.unmount),
		}
		if fx.keyVar == nil {
			run = run[1:]
		}
		decide := []ir.Stmt{&ir.If{
			Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinGte, Left: j(), Right: callListLength(desired())},
			Body: run,
			Else: []ir.Stmt{&ir.If{
				Cond: rebuildDiffers(st.pkg,
					&ir.Index{Type: fx.elem, Operand: desired(), Idx: j()},
					&ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: j()},
					fx.elem,
				),
				Body: cloneStmts(run),
			}},
		}}
		if fx.paths != nil {
			// The copy the live key is the bracket of, wherever it is now.
			atSym := &ir.Var{Name: prefix + "_at", Type: ir.TypInt, Synthesized: true}
			atRef := func() *ir.Ident {
				return &ir.Ident{Name: atSym.Name, Type: ir.TypInt, Sym: ir.SymRef(atSym), Synthesized: true}
			}
			decide = []ir.Stmt{
				&ir.LocalVar{Name: atSym.Name, Type: ir.TypInt, Sym: atSym, Init: st.pathIndex(
					fx.pathAt,
					&ir.Index{Type: ir.TypString, Operand: st.varIdent(fx.livePaths), Idx: j()},
				)},
				&ir.If{
					Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: atRef(), Right: intLiteralLit(0)},
					Body: run,
					Else: []ir.Stmt{&ir.If{
						Cond: rebuildDiffers(st.pkg,
							&ir.Index{Type: fx.elem, Operand: desired(), Idx: atRef()},
							&ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: j()},
							fx.elem,
						),
						Body: cloneStmts(run),
					}},
				},
			}
		}
		block = append(block, &ir.For{
			Key:      idx.Name,
			KeySym:   idx,
			Value:    "_",
			Iter:     st.varIdent(fx.live),
			ElemType: fx.elem,
			Body: append([]ir.Stmt{
				// Mirrored, because the iteration goes forwards and teardown
				// has to go backwards.
				&ir.LocalVar{Name: jSym.Name, Type: ir.TypInt, Sym: jSym, Init: &ir.Binary{
					Type: ir.TypInt, Op: ast.BinSub,
					Left: &ir.Binary{
						Type: ir.TypInt, Op: ast.BinSub,
						Left:  callListLength(st.varIdent(fx.live)),
						Right: intLiteralLit(1),
					},
					Right: &ir.Ident{Name: idx.Name, Type: ir.TypInt, Sym: ir.SymRef(idx), Synthesized: true},
				}},
			}, decide...),
		})
	}

	return &ir.Func{
		Name:        prefix + "_down",
		Return:      ir.TypVoid,
		Purity:      ir.PurityMutates,
		Synthesized: true,
		Block:       block,
	}
}

// upFunc builds the second half: the beginning of every lifetime the position
// newly names, in the order the tree wrote them, and the record of what is now
// running.
//
//	func __effectN_up() {
//	    for __i, __k = __effectN_desired {
//	        if __i >= __effectN_live.length()  { __effectN_key = __k; __effectN_mount() }
//	        else if __effectN_live[__i] != __k { ... same ... }
//	    }
//	    __effectN_live = __effectN_desired
//	}
func (st *effectState) upFunc(prefix string, fx *loweredEffect) *ir.Func {
	var block []ir.Stmt
	if fx.mount != nil {
		idx := &ir.LoopVar{Name: prefix + "_i", Type: ir.TypInt}
		elem := &ir.LoopVar{Name: prefix + "_k", Type: fx.elem}
		elemRef := func() *ir.Ident {
			return &ir.Ident{Name: elem.Name, Type: fx.elem, Sym: ir.SymRef(elem), Synthesized: true}
		}
		run := []ir.Stmt{
			&ir.Assign{Target: st.varIdent(fx.keyVar), Op: ast.AssignSet, Value: elemRef()},
			startOf(fx.mount),
		}
		if fx.keyVar == nil {
			run = run[1:]
		}
		idxRef := func() *ir.Ident {
			return &ir.Ident{Name: idx.Name, Type: ir.TypInt, Sym: ir.SymRef(idx), Synthesized: true}
		}
		decide := []ir.Stmt{&ir.If{
			Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinGte, Left: idxRef(), Right: callListLength(st.varIdent(fx.live))},
			Body: run,
			Else: []ir.Stmt{&ir.If{
				Cond: rebuildDiffers(st.pkg,
					&ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: idxRef()},
					elemRef(),
					fx.elem,
				),
				Body: cloneStmts(run),
			}},
		}}
		if fx.paths != nil {
			// Where the last pass held this key's copy, if it held it.
			atSym := &ir.Var{Name: prefix + "_at", Type: ir.TypInt, Synthesized: true}
			atRef := func() *ir.Ident {
				return &ir.Ident{Name: atSym.Name, Type: ir.TypInt, Sym: ir.SymRef(atSym), Synthesized: true}
			}
			decide = []ir.Stmt{
				&ir.LocalVar{Name: atSym.Name, Type: ir.TypInt, Sym: atSym, Init: st.pathIndex(
					fx.liveAt,
					&ir.Index{Type: ir.TypString, Operand: st.varIdent(fx.paths), Idx: idxRef()},
				)},
				&ir.If{
					Cond: &ir.Binary{Type: ir.TypBool, Op: ast.BinLt, Left: atRef(), Right: intLiteralLit(0)},
					Body: run,
					Else: []ir.Stmt{&ir.If{
						Cond: rebuildDiffers(st.pkg,
							&ir.Index{Type: fx.elem, Operand: st.varIdent(fx.live), Idx: atRef()},
							elemRef(),
							fx.elem,
						),
						Body: cloneStmts(run),
					}},
				},
			}
		}
		block = append(block, &ir.For{
			Key:      idx.Name,
			KeySym:   idx,
			Value:    elem.Name,
			ValueSym: elem,
			Iter:     st.varIdent(fx.desired),
			ElemType: fx.elem,
			Body:     decide,
		})
	}
	block = append(block, &ir.Assign{Target: st.varIdent(fx.live), Op: ast.AssignSet, Value: st.varIdent(fx.desired)})
	block = append(block, st.keepPaths(fx)...)
	return &ir.Func{
		Name:        prefix + "_up",
		Return:      ir.TypVoid,
		Purity:      ir.PurityMutates,
		Synthesized: true,
		Block:       block,
	}
}

// tearFunc ends every lifetime this position still holds, newest first. Only
// built when there is an `@unmount` to run.
func (st *effectState) tearFunc(prefix string, fx *loweredEffect) *ir.Func {
	idx := &ir.LoopVar{Name: prefix + "_ti", Type: ir.TypInt}
	run := []ir.Stmt{
		&ir.Assign{Target: st.varIdent(fx.keyVar), Op: ast.AssignSet, Value: &ir.Index{
			Type:    fx.elem,
			Operand: st.varIdent(fx.live),
			Idx: &ir.Binary{
				Type: ir.TypInt, Op: ast.BinSub,
				Left: &ir.Binary{
					Type: ir.TypInt, Op: ast.BinSub,
					Left:  callListLength(st.varIdent(fx.live)),
					Right: intLiteralLit(1),
				},
				Right: &ir.Ident{Name: idx.Name, Type: ir.TypInt, Sym: ir.SymRef(idx), Synthesized: true},
			},
		}},
		startOf(fx.unmount),
	}
	loop := &ir.For{Key: idx.Name, KeySym: idx, Value: "_", Iter: st.varIdent(fx.live), ElemType: fx.elem}
	if fx.keyVar == nil {
		// The ordinal exists only to index the key out of the live list, so a
		// position with no key has nothing to read it. The loop has to stop
		// binding it too, not just stop using it: a host that declares an
		// index no statement mentions is a compile error in Go.
		run = run[1:]
		loop.Key, loop.KeySym, loop.Value = "", nil, ""
	}
	loop.Body = run
	return &ir.Func{
		Name:        prefix + "_teardown",
		Return:      ir.TypVoid,
		Purity:      ir.PurityMutates,
		Synthesized: true,
		Block: append([]ir.Stmt{
			loop,
			&ir.Assign{Target: st.varIdent(fx.live), Op: ast.AssignSet, Value: &ir.ListLit{Type: ir.ListOf(fx.elem)}},
		}, st.forgetPaths(fx)...),
	}
}

// copyPaths gives fx the copies its keys are the brackets of, where frames hold
// a loop, and answers the path of the copy the position is on as a fresh
// expression each call; nil where they hold none, and the bracket is the one
// place, matched by its place in the list.
func (st *effectState) copyPaths(o *ir.Owner, fx *loweredEffect, frames []effectFrame) func() ir.Expr {
	loops := positionLoops(frames)
	if len(loops) == 0 {
		return nil
	}
	fx.pathLoops = loops
	listT := ir.ListOf(ir.TypString)
	fx.paths = &ir.Var{Name: fx.prefix + "_paths", Type: listT, Init: &ir.ListLit{Type: listT}, Synthesized: true}
	fx.livePaths = &ir.Var{Name: fx.prefix + "_livePaths", Type: listT, Init: &ir.ListLit{Type: listT}, Synthesized: true}
	mapT := ir.MapOf(ir.TypString, ir.TypInt)
	fx.pathAt = &ir.Var{Name: fx.prefix + "_pathAt", Type: mapT, Init: &ir.MapLitIR{Type: mapT}, Synthesized: true}
	fx.liveAt = &ir.Var{Name: fx.prefix + "_liveAt", Type: mapT, Init: &ir.MapLitIR{Type: mapT}, Synthesized: true}
	for _, v := range []*ir.Var{fx.paths, fx.livePaths, fx.pathAt, fx.liveAt} {
		st.addVar(o, v)
	}
	// Bound now, so the loops positionBlock rebuilds bind the indices the
	// path reads.
	_ = CopyIdentity(loops)
	return func() ir.Expr { return CopyIdentity(loops) }
}

// resetPaths starts the paths a pass describes, beside desired.
func (st *effectState) resetPaths(fx *loweredEffect) []ir.Stmt {
	if fx.paths == nil {
		return nil
	}
	return []ir.Stmt{
		&ir.Assign{Target: st.varIdent(fx.paths), Op: ast.AssignSet, Value: &ir.ListLit{Type: ir.ListOf(ir.TypString)}},
		&ir.Assign{Target: st.varIdent(fx.pathAt), Op: ast.AssignSet, Value: &ir.MapLitIR{Type: fx.pathAt.Type}},
	}
}

// pushPath records path as the copy of the key a pass just described.
func (st *effectState) pushPath(fx *loweredEffect, path ir.Expr) []ir.Stmt {
	return []ir.Stmt{
		&ir.Assign{
			Target: &ir.Index{Type: ir.TypInt, Operand: st.varIdent(fx.pathAt), Idx: deepCloneExpr(path)},
			Op:     ast.AssignSet,
			Value:  callListLength(st.varIdent(fx.paths)),
		},
		callListPush(st.varIdent(fx.paths), path, ir.TypString),
	}
}

// pathIndex is where path is in the list at indexes, -1 where it is not.
func (st *effectState) pathIndex(at *ir.Var, path ir.Expr) ir.Expr {
	return callMapGet(st.varIdent(at), path, intLiteralLit(-1), ir.TypInt)
}

// keepPaths records the paths a pass described as live, beside live.
func (st *effectState) keepPaths(fx *loweredEffect) []ir.Stmt {
	if fx.paths == nil {
		return nil
	}
	return []ir.Stmt{
		&ir.Assign{Target: st.varIdent(fx.livePaths), Op: ast.AssignSet, Value: st.varIdent(fx.paths)},
		&ir.Assign{Target: st.varIdent(fx.liveAt), Op: ast.AssignSet, Value: st.varIdent(fx.pathAt)},
	}
}

// forgetPaths empties livePaths, beside live.
func (st *effectState) forgetPaths(fx *loweredEffect) []ir.Stmt {
	if fx.livePaths == nil {
		return nil
	}
	return []ir.Stmt{
		&ir.Assign{Target: st.varIdent(fx.livePaths), Op: ast.AssignSet, Value: &ir.ListLit{Type: ir.ListOf(ir.TypString)}},
		&ir.Assign{Target: st.varIdent(fx.liveAt), Op: ast.AssignSet, Value: &ir.MapLitIR{Type: fx.liveAt.Type}},
	}
}

// positionBlock rebuilds the `if`/`for` chain the effect was written under,
// around leaf. What comes out says which keys the position describes, in the
// order the tree writes them.
//
// The loops reuse the original loop's variable symbols rather than fresh ones,
// so the `on` expression cloned into the leaf resolves to the element this
// iteration binds.
func (st *effectState) positionBlock(prefix string, frames []effectFrame, leaf []ir.Stmt) []ir.Stmt {
	for i, f := range slices.Backward(frames) {
		if f.loop != nil && f.loopElse {
			leaf = st.emptyLoopBlock(prefix+"_ran"+strconv.Itoa(i), f.loop, leaf)
			continue
		}
		if f.loop != nil {
			leaf = []ir.Stmt{&ir.For{
				Key:      f.loop.Key,
				Value:    f.loop.Value,
				KeySym:   f.loop.KeySym,
				ValueSym: f.loop.ValueSym,
				Iter:     deepCloneExpr(f.loop.Iter),
				Identity: deepCloneExpr(f.loop.Identity),
				ElemType: f.loop.ElemType,
				AST:      f.loop.AST,
				Body:     leaf,
			}}
			continue
		}
		cond := deepCloneExpr(f.cond)
		if f.neg {
			cond = &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: cond}
		}
		leaf = []ir.Stmt{&ir.If{Cond: cond, Body: leaf}}
	}
	return leaf
}

// emptyLoopBlock runs leaf exactly when loop's iterable yields nothing, which
// is what an effect in a `for … else` is placed under.
//
//	__effectN_ranK := false
//	for <the loop's iterable> { __effectN_ranK = true }
//	if !__effectN_ranK { <leaf> }
//
// The same three statements passForElse writes, and deliberately spelled the
// same way, because they answer the same question about the same loop.
//
// A walk rather than a length: the iterable may be a map or a pull sequence,
// neither of which has one, and `iter[T]` hands out no count at all. The walk
// binds nothing, so the element does not have to be nameable here either --
// which matters, since an `else` body is the one place a loop's variables are
// out of scope. It carries no `break`, because passForElse has not run yet and
// the escape would be the only one in a block this pass builds.
func (st *effectState) emptyLoopBlock(name string, loop *ir.For, leaf []ir.Stmt) []ir.Stmt {
	sym := &ir.Var{Name: name, Type: ir.TypBool, Synthesized: true}
	ref := func() *ir.Ident {
		return &ir.Ident{Name: name, Type: ir.TypBool, Sym: ir.SymRef(sym), Synthesized: true}
	}
	return []ir.Stmt{
		&ir.LocalVar{Name: name, Type: ir.TypBool, Sym: sym, Init: &ir.Literal{Type: ir.TypBool, Value: "false"}},
		&ir.For{
			Iter:     deepCloneExpr(loop.Iter),
			ElemType: loop.ElemType,
			AST:      loop.AST,
			Body: []ir.Stmt{&ir.Assign{
				Target: ref(), Op: ast.AssignSet,
				Value: &ir.Literal{Type: ir.TypBool, Value: "true"},
			}},
		},
		&ir.If{Cond: &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: ref()}, Body: leaf},
	}
}

// reportBlock is what a settle pass runs for one bracket's `@update` before any
// lifetime moves: the handler, once, if a write has reached the key since the
// last pass and the position still describes the bracket. Under an `if`, a
// bracket the position did not describe at the last pass is owed nothing: the
// interpreter reports to a bracket only the writes made while it ran.
//
//	if __effectN_dirty {
//	    __effectN_dirty = false
//	    <the if chain> { __effectN_key = <on>; __effectN_update() }
//	}
//
// or, under an `if`:
//
//	__effectN_seen := false
//	<the if chain> {
//	    if __effectN_dirty {
//	        __effectN_dirty = false
//	        if !__effectN_absent { __effectN_key = <on>; __effectN_update() }
//	    }
//	    __effectN_seen = true
//	}
//	__effectN_absent = !__effectN_seen
//	if __effectN_absent { __effectN_dirty = false }
func (st *effectState) reportBlock(prefix string, fx *loweredEffect) []ir.Stmt {
	if fx.dirtyAt != nil {
		return st.copyReportBlock(prefix, fx)
	}
	if fx.keys != nil {
		return st.keysReportBlock(prefix, fx)
	}
	var out []ir.Stmt
	if fx.kinds != nil {
		out = st.drainBlock(fx)
	}
	run := []ir.Stmt{
		&ir.Assign{Target: st.varIdent(fx.keyVar), Op: ast.AssignSet, Value: deepCloneExpr(fx.key)},
	}
	run = append(run, callHandler(fx.update)...)
	if fx.absent == nil {
		return append(out, &ir.If{
			Cond: st.varIdent(fx.dirty),
			Body: append([]ir.Stmt{st.setFlag(fx.dirty, false)}, st.positionBlock(prefix, fx.frames, run)...),
		})
	}
	not := func(e ir.Expr) ir.Expr { return &ir.Unary{Type: ir.TypBool, Op: ast.UnaryNot, Operand: e} }
	seen := &ir.Var{Name: fx.prefix + "_seen", Type: ir.TypBool, Synthesized: true}
	ref := &ir.Ident{Name: seen.Name, Type: seen.Type, Sym: ir.SymRef(seen), Synthesized: true}
	leaf := []ir.Stmt{
		&ir.If{
			Cond: st.varIdent(fx.dirty),
			Body: []ir.Stmt{
				st.setFlag(fx.dirty, false),
				&ir.If{Cond: not(st.varIdent(fx.absent)), Body: run},
			},
		},
		&ir.Assign{Target: deepCloneExpr(ref), Op: ast.AssignSet, Value: &ir.Literal{Type: ir.TypBool, Value: "true"}},
	}
	out = append(out, &ir.LocalVar{Name: seen.Name, Type: ir.TypBool, Sym: seen, Init: &ir.Literal{Type: ir.TypBool, Value: "false"}})
	out = append(out, st.positionBlock(prefix, fx.frames, leaf)...)
	return append(out,
		&ir.Assign{Target: st.varIdent(fx.absent), Op: ast.AssignSet, Value: not(deepCloneExpr(ref))},
		&ir.If{Cond: st.varIdent(fx.absent), Body: []ir.Stmt{st.setFlag(fx.dirty, false)}},
	)
}

// keysReportBlock is reportBlock for a computed key under a loop, where the
// copies the position describes come and go: each copy's key at the last
// pass is kept by the copy, so a copy the last pass described runs its
// `@update` on a write to what the key reads, or on one to the list the loop
// walks where its key changed, and a copy that entered since -- made with its
// key -- is owed nothing.
//
//	__effectN_next := {}
//	<the position> {
//	    __effectN_key = <on>
//	    __effectN_copy := <the copy>
//	    if __effectN_keys.contains(__effectN_copy) {
//	        __effectN_prev := __effectN_keys.get(__effectN_copy)
//	        if __effectN_dirty || __effectN_rekey && __effectN_prev != __effectN_key { __effectN_update() }
//	    }
//	    __effectN_next[__effectN_copy] = __effectN_key
//	}
//	__effectN_keys = __effectN_next
//	__effectN_dirty = false; __effectN_rekey = false
//
// Every pass, flagged or not, since the copies a pass describes are what the
// next one compares against.
func (st *effectState) keysReportBlock(prefix string, fx *loweredEffect) []ir.Stmt {
	keyT := fx.keyVar.Type
	next := &ir.Var{Name: fx.prefix + "_next", Type: fx.keys.Type, Synthesized: true}
	copyVar := &ir.Var{Name: fx.prefix + "_copy", Type: ir.TypString, Synthesized: true}
	or := func(a, b ir.Expr) ir.Expr { return &ir.Binary{Type: ir.TypBool, Op: ast.BinOr, Left: a, Right: b} }
	and := func(a, b ir.Expr) ir.Expr { return &ir.Binary{Type: ir.TypBool, Op: ast.BinAnd, Left: a, Right: b} }
	prev := &ir.Var{Name: fx.prefix + "_prev", Type: keyT, Synthesized: true}
	owed := or(st.varIdent(fx.dirty), and(st.varIdent(fx.rekey), rebuildDiffers(st.pkg, st.varIdent(prev), st.varIdent(fx.keyVar), keyT)))
	leaf := []ir.Stmt{
		&ir.Assign{Target: st.varIdent(fx.keyVar), Op: ast.AssignSet, Value: deepCloneExpr(fx.key)},
		&ir.LocalVar{Name: copyVar.Name, Type: copyVar.Type, Sym: copyVar, Init: CopyIdentity(fx.loops)},
		&ir.If{
			Cond: callMapContains(st.varIdent(fx.keys), st.varIdent(copyVar), keyT),
			Body: []ir.Stmt{
				&ir.LocalVar{Name: prev.Name, Type: keyT, Sym: prev, Init: callMapGet(st.varIdent(fx.keys), st.varIdent(copyVar), st.varIdent(fx.keyVar), keyT)},
				&ir.If{Cond: owed, Body: callHandler(fx.update)},
			},
		},
		&ir.Assign{Target: &ir.Index{Type: keyT, Operand: st.varIdent(next), Idx: st.varIdent(copyVar)}, Op: ast.AssignSet, Value: st.varIdent(fx.keyVar)},
	}
	out := []ir.Stmt{&ir.LocalVar{Name: next.Name, Type: next.Type, Sym: next, Init: &ir.MapLitIR{Type: next.Type}}}
	out = append(out, st.positionBlock(prefix, fx.frames, leaf)...)
	return append(out,
		&ir.Assign{Target: st.varIdent(fx.keys), Op: ast.AssignSet, Value: st.varIdent(next)},
		st.setFlag(fx.dirty, false),
		st.setFlag(fx.rekey, false),
	)
}

// positionLoops is the loops a position holds copies of, outermost first.
func positionLoops(frames []effectFrame) []*ir.For {
	var out []*ir.For
	for _, f := range frames {
		if f.loop != nil && !f.loopElse {
			out = append(out, f.loop)
		}
	}
	return out
}

// loopIterableVars is the reactive vars read by the iterable of each enclosing
// loop whose variable key names: a copy's key `{copy, on: k}` reads `k` off
// the list the loop walks, so replacing the list may rekey any copy.
func (st *effectState) loopIterableVars(key ir.Expr, frames []effectFrame) []*ir.Var {
	named := map[*ir.LoopVar]bool{}
	_ = ir.WalkExprs(key, func(x ir.Expr) error {
		if id, ok := x.(*ir.Ident); ok {
			if lv, ok := id.Sym.In(st.pkg).(*ir.LoopVar); ok {
				named[lv] = true
			}
		}
		return nil
	})
	var out []*ir.Var
	for _, f := range frames {
		if f.loop == nil || f.loopElse || !(named[f.loop.KeySym] || named[f.loop.ValueSym]) {
			continue
		}
		for _, v := range st.reactiveVarsIn(f.loop.Iter) {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	return out
}

// checkHandlerScope refuses a handler body that reads a loop variable of an
// enclosing `for`.
//
// The bracket's handlers run from the settle, outside that loop, and the only
// thing carried across is the key -- which is what `on` is for. Reading the
// element directly would compile to a name nothing declares, so it is a
// diagnostic rather than a lowering.
func (st *effectState) checkHandlerScope(n *ir.NodeInst, frames []effectFrame) error {
	loopVars := map[*ir.LoopVar]string{}
	for _, f := range frames {
		// An `else` body is outside its own loop's bindings already, so a
		// frame for one contributes none: naming the element there is an
		// unresolved name in the checker, not this diagnostic.
		if f.loop == nil || f.loopElse {
			continue
		}
		if f.loop.KeySym != nil {
			loopVars[f.loop.KeySym] = f.loop.Key
		}
		if f.loop.ValueSym != nil {
			loopVars[f.loop.ValueSym] = f.loop.Value
		}
	}
	if len(loopVars) == 0 {
		return nil
	}
	for h := range n.Handlers() {
		// The platform's own bracket runs these where the node stands.
		if st.native && (h.Name == ir.EffectMount || h.Name == ir.EffectUnmount) {
			continue
		}
		var found string
		for _, s := range h.Func().Block {
			_ = ir.WalkExprs(s, func(e ir.Expr) error {
				if id, isIdent := e.(*ir.Ident); isIdent {
					if lv, isLoop := id.Sym.In(st.pkg).(*ir.LoopVar); isLoop && found == "" {
						if name, enclosing := loopVars[lv]; enclosing {
							found = name
						}
					}
				}
				return nil
			})
		}
		if found != "" {
			return fmt.Errorf("%s: an effect's @%s reads the loop variable %q, which its handler does not run inside; pass it through `on` and take it as the handler's parameter", nodePos(n), h.Name, found)
		}
	}
	return nil
}

// handlerFunc lifts one side of the bracket into a func on the owner, or nil
// when the call site wrote none.
//
// The declared parameter is substituted away rather than passed. The key var
// already holds the value each call site wants -- the beginning key at setup
// and the ending one at teardown, because the settle assigns it immediately
// before each call -- so a parameter would carry what is already in scope, and
// every backend would have to agree on how to spell the argument.
func (st *effectState) handlerFunc(n *ir.NodeInst, event, name string, o *ir.Owner, fx *loweredEffect) *ir.Func {
	for h := range n.Handlers() {
		if h.Name != event {
			continue
		}
		block := h.Func().Block
		// An empty handler is still declared -- `@update {}` decides which
		// handler a write reaches -- but a function with no statements is a
		// signature to the Go emitter, which wrote no method for the call
		// the effect makes, and the Go targets did not build.
		if len(block) == 0 {
			block = []ir.Stmt{&ir.Return{}}
		}
		if len(h.Func().Params) > 0 {
			p := h.Func().Params[0]
			// Without an `on` the parameter can only ever hold the default the
			// declaration gives it, so the value is substituted rather than a
			// cell read. With one it is the key var, the bracket's latest; a
			// handler that waits binds it at entry instead, since a settle
			// overwrites the var while it waits, and `k` read after the wait
			// was the next lifetime's.
			replacement := func() ir.Expr { return ir.ZeroExpr(p.Type) }
			if fx.constKey != nil {
				replacement = func() ir.Expr { return deepCloneExpr(fx.constKey) }
			}
			if fx.keyVar != nil {
				replacement = func() ir.Expr { return st.varIdent(fx.keyVar) }
			}
			var bind *ir.LocalVar
			if fx.keyVar != nil && (h.Func().IsAsync || ir.BlockHasAsyncCall(block)) {
				sym := &ir.Var{Name: name + "_key", Type: p.Type, Synthesized: true}
				bind = &ir.LocalVar{Name: sym.Name, Type: p.Type, Sym: sym, Init: st.varIdent(fx.keyVar)}
				replacement = func() ir.Expr {
					return &ir.Ident{Name: sym.Name, Type: p.Type, Sym: ir.SymRef(sym), Synthesized: true}
				}
			}
			read := false
			block = newExprWalker(func(e ir.Expr) ir.Expr {
				if id, isIdent := e.(*ir.Ident); isIdent && id.Sym.In(st.pkg) == ir.Symbol(p) {
					read = true
					return replacement()
				}
				return e
			}).stmts(block)
			if bind != nil && read {
				block = append([]ir.Stmt{bind}, block...)
			}
		}
		fn := &ir.Func{
			Name:   name,
			Block:  block,
			Return: ir.TypVoid,
			Purity: ir.PurityMutates,
		}
		st.addFunc(o, fn)
		return fn
	}
	return nil
}

// colorAsync re-runs the async fixpoint over the functions this pass built.
//
// The checker colored the program it was given; the settle chain did not exist
// then. A handler that awaits is lifted into __effectN_mount, which
// __effectN_up calls, which the group settle calls, which the body and every
// injected settle call -- and one link left uncolored is an `await` in a
// function nothing marked async, which is text no bundler accepts.
func (st *effectState) colorAsync() {
	funcs := st.allOwnerFuncs()
	for {
		changed := false
		for _, fn := range funcs {
			if fn.IsAsync {
				continue
			}
			if ir.BlockHasFuncvarAsyncCall(fn.Block, st.pkg.PointsTo) {
				fn.IsAsync = true
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

func (st *effectState) allOwnerFuncs() []*ir.Func {
	funcs := append([]*ir.Func(nil), st.pkg.Funcs...)
	for _, c := range st.pkg.Components {
		funcs = append(funcs, c.Funcs...)
	}
	// Plus the func behind every lambda they hold: html's `timer` is
	// `setInterval(func() { tick() }, d)`, so an awaiting tick is spliced into
	// that closure and the arrow itself is what needs `async`.
	seen := make(map[*ir.Func]bool, len(funcs))
	for _, fn := range funcs {
		seen[fn] = true
	}
	roots := make([]any, 0, len(funcs)+len(st.pkg.Components))
	for _, fn := range funcs {
		roots = append(roots, fn.Block)
	}
	for _, o := range ir.Owners(st.pkg) {
		roots = append(roots, o.Stmts())
	}
	for _, root := range roots {
		_ = ir.Walk(root, func(node ir.Node) error {
			var fn *ir.Func
			switch x := node.(type) {
			case *ir.Lambda:
				fn = x.Func
			case *ir.Closure:
				fn = x.Func.In(st.pkg)
			}
			if fn != nil && !seen[fn] {
				seen[fn] = true
				funcs = append(funcs, fn)
			}
			return nil
		})
	}
	return funcs
}

// addFunc and addVar exist only to supply the package to an ir.Owner this
// pass built by hand -- one from Owners already carries it.
func (st *effectState) addFunc(o *ir.Owner, fn *ir.Func) {
	o.Pkg = st.pkg
	o.AddFuncs(fn)
}

func (st *effectState) addVar(o *ir.Owner, v *ir.Var) {
	o.Pkg = st.pkg
	o.AddVars(v)
}

// varIdent is a fresh reference to a var this pass synthesized. Fresh rather
// than shared, so two statements never alias one expression node -- passTernary
// lowers such a node in place and leaves the other site naming an undeclared
// temp.
func (st *effectState) varIdent(v *ir.Var) *ir.Ident {
	if v == nil {
		return nil
	}
	return &ir.Ident{Name: v.Name, Type: v.Type, Sym: ir.SymRef(v), Synthesized: true}
}

// positionVars is the state the position reads: the `on` expression's
// dependencies plus those of every condition and iteration enclosing it.
// Writing any of them may change the list of keys the position describes.
func (st *effectState) positionVars(key ir.Expr, frames []effectFrame, comp *ir.Component) []*ir.Var {
	var out []*ir.Var
	seen := map[*ir.Var]bool{}
	take := func(v *ir.Var) {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add := func(e ir.Expr) {
		for _, v := range st.reactiveVarsIn(e) {
			take(v)
		}
	}
	add(key)
	for _, f := range frames {
		if f.loop != nil {
			add(f.loop.Iter)
			continue
		}
		add(f.cond)
	}
	// A key reading a node names what a render built, and any write the
	// owner's view reads may build it afresh, which lets go of the keys the
	// bracket held (remountOnBuild). So every reactive var of the owner
	// settles it, or a click that rendered gtk4's select again left the new
	// drop-down offered nothing until some write `on` reads; a settle whose
	// keys did not move does nothing.
	if readsElementRef(st.pkg, key) {
		vars := st.pkg.Vars
		if comp != nil {
			vars = comp.Vars
		}
		for _, v := range vars {
			if st.reactive[v] {
				take(v)
			}
		}
	}
	return out
}

// elementRefsIn is the nodes e reads by their #id -- a node handle a program
// wrote, or one a lowering synthesized -- each by its handle where it has one
// and by its id where it has not.
func elementRefsIn(pkg *ir.Package, e ir.Expr) (handles map[*ir.Var]bool, ids map[string]bool) {
	handles, ids = map[*ir.Var]bool{}, map[string]bool{}
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		id, ok := x.(*ir.Ident)
		if !ok {
			return nil
		}
		if v, isVar := id.Sym.In(pkg).(*ir.Var); isVar && v.NodeHandle {
			handles[v] = true
		} else if id.IsElementRef {
			ids[id.Name] = true
		}
		return nil
	})
	return handles, ids
}

// readsElementRef reports whether e reads a node by its #id.
func readsElementRef(pkg *ir.Package, e ir.Expr) bool {
	handles, ids := elementRefsIn(pkg, e)
	return len(handles) > 0 || len(ids) > 0
}

// remountOnBuild has each bracket whose key reads a node mount again wherever
// that node is built: a call after the node, in the view, of a function that
// lets go of every key the bracket holds -- unmounting them, where it has an
// @unmount. A key holding the node cannot say so itself. A render that builds
// the node afresh frees the old one, and the new one may be handed the old
// one's address, which then compares equal: gtk4's select offered a
// drop-down a re-rendered panel built nothing, since its key, the labels and
// the drop-down, had not moved.
func (st *effectState) remountOnBuild(o *ir.Owner, fxs []*loweredEffect) {
	type rebuilt struct {
		handles map[*ir.Var]bool
		ids     map[string]bool
		call    *ir.Func
	}
	var all []rebuilt
	for _, fx := range fxs {
		if fx.live == nil || fx.on == nil {
			continue
		}
		handles, ids := elementRefsIn(st.pkg, fx.on)
		if len(handles) == 0 && len(ids) == 0 {
			continue
		}
		body := append([]ir.Stmt{&ir.Assign{Target: st.varIdent(fx.live), Op: ast.AssignSet, Value: &ir.ListLit{Type: ir.ListOf(fx.elem)}}}, st.forgetPaths(fx)...)
		if fx.single {
			body = []ir.Stmt{st.setFlag(fx.live, false)}
		}
		if fx.tear != nil {
			body = []ir.Stmt{callOf(fx.tear)}
		}
		fn := &ir.Func{
			Name:        fx.prefix + "_rebuilt",
			Return:      ir.TypVoid,
			Purity:      ir.PurityMutates,
			Synthesized: true,
			Block:       body,
		}
		st.addFunc(o, fn)
		all = append(all, rebuilt{handles: handles, ids: ids, call: fn})
	}
	if len(all) == 0 {
		return
	}
	var walk func(block *[]ir.Stmt)
	walk = func(block *[]ir.Stmt) {
		out := make([]ir.Stmt, 0, len(*block))
		for _, s := range *block {
			for _, b := range ir.ViewBlocks(s) {
				walk(b)
			}
			out = append(out, s)
			n, ok := s.(*ir.NodeInst)
			if !ok {
				continue
			}
			for _, r := range all {
				if n.Handle != nil && r.handles[n.Handle] || n.ID != "" && r.ids[n.ID] {
					out = append(out, callOf(r.call))
				}
			}
		}
		*block = out
	}
	walk(o.Body)
}

// reactiveVarsIn is the state an expression reads, directly or through what it
// calls. The base walk does not follow Call.Func -- the callee is owned by
// pkg.Funcs -- so the call graph is followed by gatherFuncReads, the same
// answer passReactivity gives a slot whose condition is a derived func.
func (st *effectState) reactiveVarsIn(e ir.Expr) []*ir.Var {
	if e == nil {
		return nil
	}
	var out []*ir.Var
	seen := map[*ir.Var]bool{}
	take := func(v *ir.Var) {
		if !seen[v] && st.reactive[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	_ = ir.WalkExprs(e, func(x ir.Expr) error {
		switch n := x.(type) {
		case *ir.Ident:
			if v, isVar := n.Sym.In(st.pkg).(*ir.Var); isVar {
				take(v)
			}
		case *ir.Call:
			reads := map[*ir.Var]bool{}
			st.bodies.pkg = st.pkg
			gatherFuncReads(&st.bodies, n.Func.In(st.pkg), st.reactive, reads, nil)
			for v := range reads {
				take(v)
			}
		}
		return nil
	})
	return out
}

// finishTeardown builds the exit handlers: one per owner holding an @unmount.
//
// A component built at run time releases its own, from the destroy each target
// calls wherever it tears the instance down -- the teardown destroyHeld also
// hangs a registry's instances on. Everything else was spliced into the page,
// and the page's is the one a platform calls at exit.
func (st *effectState) finishTeardown() error {
	type owner struct {
		comp *ir.Component
	}
	var order []owner
	tears := map[owner][]*loweredEffect{}
	for _, fx := range st.effects {
		if fx.tear == nil {
			continue
		}
		o := owner{fx.comp}
		if _, ok := tears[o]; !ok {
			order = append(order, o)
		}
		tears[o] = append(tears[o], fx)
	}
	// Every page scope -- the package and each window -- shares the one exit
	// handler the platform calls, since a window owns nothing and what it
	// holds is its container's. Reversed across scopes as within one, so the
	// scope set up last is released first.
	var page []ir.Stmt
	// Where the exit handler lives: the page scope's own owner when there is
	// one -- a harness root component's teardown is one of its methods -- and
	// the package, which every window's declarations belong to, when there
	// are several.
	var pageOwner *owner
	for _, o := range slices.Backward(order) {
		// Reverse the order the program wrote them in: an effect set up later
		// may hold something an earlier one handed it, so releasing in
		// acquisition order can release a thing still in use.
		body := make([]ir.Stmt, 0, len(tears[o])+1)
		if torn := tears[o][0].group.torn; torn != nil {
			body = append(body, st.setFlag(torn, true))
		}
		for _, fx := range slices.Backward(tears[o]) {
			body = append(body, callOf(fx.tear))
		}
		if o.comp != nil && ir.RuntimeInstance(st.pkg, o.comp) {
			if fn := funcNamed(o.comp.Funcs, TeardownFunc); fn != nil {
				fn.Block = append(fn.Block, body...)
				continue
			}
			st.addFunc(&ir.Owner{Comp: o.comp}, &ir.Func{
				Name:   TeardownFunc,
				Return: ir.TypVoid,
				Purity: ir.PurityMutates,
				Block:  body,
			})
			continue
		}
		page = append(page, body...)
		if pageOwner == nil {
			pageOwner = &o
		} else if *pageOwner != o {
			pageOwner = &owner{}
		}
	}
	if page != nil {
		fn := &ir.Func{
			Name:   TeardownFunc,
			Return: ir.TypVoid,
			Purity: ir.PurityMutates,
			Block:  page,
		}
		st.addFunc(&ir.Owner{Comp: pageOwner.comp}, fn)
		st.pkg.Teardown = fn
	}
	return nil
}

// buildGroups gives every scope holding brackets its one settle entry point,
// its body yet to be written (buildSettles), calls it once at the end of that scope's body, and hands it to the platform
// as a mount.
func (st *effectState) buildGroups() {
	for _, fx := range st.effects {
		g := st.groupFor(fx.comp)
		g.fxs = append(g.fxs, fx)
		fx.group = g
	}
	program := 0
	for _, g := range st.groups {
		// A library component's one group is its own first, as its brackets
		// are (number).
		i := 0
		if !st.ownNumbers(g.comp) {
			i = program
			program++
		}
		g.prefix = "__effects" + strconv.Itoa(i)
		// A setter of a prop settles as a write does (settleOnSet).
		g.called = g.comp != nil && len(g.comp.Props) > 0 && ir.RuntimeInstance(st.pkg, g.comp)
		g.settle = &ir.Func{
			Name:        g.prefix + "_settle",
			Return:      ir.TypVoid,
			Purity:      ir.PurityMutates,
			Synthesized: true,
		}
		st.addFunc(&ir.Owner{Comp: g.comp}, g.settle)
		st.reportProps(g)

		// A scope whose brackets only report has nothing for a first settle
		// to do: nothing has been written, and no lifetime begins.
		if !slices.ContainsFunc(g.fxs, func(fx *loweredEffect) bool { return fx.live != nil }) {
			continue
		}
		// The first settle runs after the body, not where the node was written.
		// A mount handler writes state, passReactivity turns that into a patch
		// of whatever reads it, and the node that patch names has to have been
		// created -- which at the effect's own position it need not have been.
		switch {
		case g.comp != nil:
			g.comp.Stmts = append(g.comp.Stmts, callOf(g.settle))
		default:
			st.pkg.Body = append(st.pkg.Body, callOf(g.settle))
		}
		st.pkg.Mounts = append(st.pkg.Mounts, g.settle)
	}
}

// buildSettles writes the body of each settle, once every call of it is known.
func (st *effectState) buildSettles() {
	for _, g := range st.groups {
		st.singleHalves(g)
		pass := st.settlePass(g)
		if !g.called {
			g.settle.Block = pass
			continue
		}
		o := &ir.Owner{Comp: g.comp}
		g.settling = st.flagVar(o, g.prefix+"_settling")
		g.pending = st.flagVar(o, g.prefix+"_pending")
		var block []ir.Stmt
		if slices.ContainsFunc(g.fxs, func(fx *loweredEffect) bool { return fx.tear != nil }) {
			g.torn = st.flagVar(o, g.prefix+"_torn")
			block = append(block, &ir.If{Cond: st.varIdent(g.torn), Body: []ir.Stmt{&ir.Return{}}})
		}
		steps := &ir.Var{Name: g.prefix + "_steps", Type: ir.TypInt, Synthesized: true}
		block = append(block,
			&ir.If{Cond: st.varIdent(g.settling), Body: []ir.Stmt{st.setFlag(g.pending, true), &ir.Return{}}},
			st.setFlag(g.settling, true),
			st.setFlag(g.pending, true),
			&ir.LocalVar{Name: steps.Name, Type: ir.TypInt, Sym: steps, Init: intLiteralLit(0)},
			&ir.For{
				Iter: &ir.Binary{
					Type: ir.TypBool, Op: ast.BinAnd,
					Left: st.varIdent(g.pending),
					Right: &ir.Binary{
						Type: ir.TypBool, Op: ast.BinLt,
						Left:  st.varIdent(steps),
						Right: intLiteralLit(maxEffectSettleSteps),
					},
				},
				Body: append([]ir.Stmt{
					st.setFlag(g.pending, false),
					&ir.Assign{
						Target: st.varIdent(steps), Op: ast.AssignSet,
						Value: &ir.Binary{Type: ir.TypInt, Op: ast.BinAdd, Left: st.varIdent(steps), Right: intLiteralLit(1)},
					},
				}, pass...),
			},
			st.setFlag(g.settling, false),
			// The loop's condition is `pending && steps < bound`, so
			// leaving it with `pending` still set is the bound
			// stopping it rather than the settle finishing. Reported,
			// because the alternative -- what this used to do -- is a
			// program that quietly runs on with brackets that do not
			// describe its tree, while the interpreter refuses the
			// same program outright.
			//
			// No handler scope: a settle is called from the body, from
			// every event handler that writes a key it reads, and from
			// the platform's mount, so there is no one errorBoundary it
			// sits inside the way a recursive instantiation sits inside
			// the body that wrote it. Native is the honest answer, and
			// reporting nowhere is louder than settling nowhere.
			&ir.If{
				Cond: st.varIdent(g.pending),
				Body: []ir.Stmt{raiseStmt(
					fmt.Sprintf("effects did not settle in %d passes; an effect is rekeying itself", maxEffectSettleSteps),
					"effect",
					nil,
				)},
			},
		)
		g.settle.Block = block
	}
}

// settlePass is one pass of g's settle: every ending lifetime before any
// beginning one, and the endings newest first. The brackets a scope holds were
// begun in the order it wrote them, so reverse of that is reverse of when they
// began. This is what interp's Reconcile does across the whole running set,
// and what a settle per bracket could not express.
func (st *effectState) settlePass(g *effectGroup) []ir.Stmt {
	var pass []ir.Stmt
	// Reports before any lifetime moves, in the order the scope wrote
	// them: a write was made while the bracket it reaches was running.
	// And before the enters, which read the state the downs and ups do:
	// a report writing what a position reads, run between them, had an
	// enter see a copy leave that the downs saw stay, and the next pass
	// begin its cells afresh under a query still running -- a search's
	// `@update` naming the whole dex left bubbletea's requests all stale
	// (cmd/sngl/testdata/effect_report_between_enter_and_down_runs.txt).
	// A report is owed only to a bracket already live, never to a copy
	// an enter begins.
	for j, fx := range g.fxs {
		if fx.update != nil {
			pass = append(pass, st.reportBlock(g.prefix+"_"+strconv.Itoa(j), fx)...)
		}
	}
	for _, fx := range g.fxs {
		if fx.enter != nil {
			pass = append(pass, callOf(fx.enter))
		}
	}
	for _, fx := range slices.Backward(g.fxs) {
		pass = append(pass, fx.ends...)
		if fx.down != nil {
			pass = append(pass, callOf(fx.down))
		}
	}
	for _, fx := range g.fxs {
		pass = append(pass, fx.begins...)
		if fx.up != nil {
			pass = append(pass, callOf(fx.up))
		}
	}
	for _, fx := range g.fxs {
		if fx.forget != nil {
			pass = append(pass, callOf(fx.forget))
		}
	}
	return pass
}

// reportProps records each of g's reports whose key reads a prop, which no
// write this pass sees ever reaches: the setter a component built at run time
// gives the prop is the write (settleOnSet).
func (st *effectState) reportProps(g *effectGroup) {
	if g.comp == nil {
		return
	}
	for _, fx := range g.fxs {
		if fx.dirty == nil || fx.key == nil {
			continue
		}
		g.called = true
		_ = ir.Walk(fx.key, func(n ir.Node) error {
			id, ok := n.(*ir.Ident)
			if !ok {
				return nil
			}
			p, ok := id.Sym.In(st.pkg).(*ir.Param)
			if !ok || !slices.ContainsFunc(g.comp.Props, func(pr *ir.Prop) bool { return pr.Sym == p }) {
				return nil
			}
			if st.pkg.PropReports == nil {
				st.pkg.PropReports = map[*ir.Param][]ir.PropReport{}
			}
			r := ir.PropReport{Dirty: fx.dirty, Settle: g.settle}
			if !slices.Contains(st.pkg.PropReports[p], r) {
				st.pkg.PropReports[p] = append(st.pkg.PropReports[p], r)
			}
			return nil
		})
	}
}

func (st *effectState) flagVar(o *ir.Owner, name string) *ir.Var {
	v := &ir.Var{
		Name:        name,
		Type:        ir.TypBool,
		Init:        &ir.Literal{Type: ir.TypBool, Value: "false"},
		Synthesized: true,
	}
	st.addVar(o, v)
	return v
}

func (st *effectState) setFlag(v *ir.Var, to bool) ir.Stmt {
	return &ir.Assign{
		Target: st.varIdent(v), Op: ast.AssignSet,
		Value: &ir.Literal{Type: ir.TypBool, Value: strconv.FormatBool(to)},
	}
}

// ownNumbers reports whether comp's brackets are numbered within it: a
// library component built at run time, whose state and functions are the
// instance's own, so that it lowers the same whatever brackets the program
// around it holds. The rest share the build's count, their state being the
// model's.
func (st *effectState) ownNumbers(comp *ir.Component) bool {
	return comp != nil && comp.PkgPath() != "" && ir.RuntimeInstance(st.pkg, comp)
}

// number is the next bracket's number in comp.
func (st *effectState) number(comp *ir.Component) int {
	if !st.ownNumbers(comp) {
		st.counter++
		return st.counter - 1
	}
	if st.counters == nil {
		st.counters = map[*ir.Component]int{}
	}
	st.counters[comp]++
	return st.counters[comp] - 1
}

func (st *effectState) groupFor(comp *ir.Component) *effectGroup {
	for _, g := range st.groups {
		if g.comp == comp {
			return g
		}
	}
	g := &effectGroup{comp: comp}
	st.groups = append(st.groups, g)
	return g
}

// injectSettles settles every scope a block's writes may have moved, once,
// where the block is left: at its end and before each `return` in it. A write
// itself only marks what it reached -- an `@update` owed a report -- so a
// handler that pushes twice reports once, as the interpreter does by settling
// after the handler rather than inside it, and a bracket rekeyed twice in one
// handler moves once.
//
// allBlocks rather than a descent of its own: the walk this used to do reached
// an owner's funcs and its view body and nothing else, so a write in a timer
// handler, a lifted lambda or a window declared inside a
// component settled nothing at all.
//
// Every block, this pass's own synthesized funcs included. A mount writing
// ANOTHER bracket's key is legal and the interpreter settles it to a fixpoint;
// the settling/pending flags are what stop a settle re-entering itself, and a
// bracket writing its own key is a check error.
//
// A call to an ordinary function needs nothing at the call: its body is a
// block of its own, and settles before it returns.
func (st *effectState) injectSettles() {
	none := len(st.byVar) == 0 && len(st.dirtyBy) == 0 && len(st.cellBy) == 0
	blocks := allBlocks(st.pkg)
	owners := declOwners(st.pkg)
	hooks := map[*ir.Func]int{}
	// A nested `if`/`for` body inside an *imperative* block is not one of
	// these: allBlocks descends control flow in a view body and adds each
	// branch, but an imperative block arrives as one pointer. So the walk
	// below skips a body that is already on the list, and reaches the ones that
	// never were -- `@click { if n > 0 { running = !running } }` settled
	// nothing at all, one brace deeper than the fixture that covers this.
	own := make(map[*[]ir.Stmt]bool, len(blocks))
	for _, b := range blocks {
		own[b] = true
	}
	// An enter runs ahead of every other bracket in the pass, which so reads
	// what it wrote, and starts lifetimes no write has yet reached: settling
	// or marking after it would only report one.
	enters := map[*[]ir.Stmt]bool{}
	for _, fx := range st.effects {
		if fx.enter != nil {
			enters[&fx.enter.Block] = true
		}
		if fx.forget != nil {
			enters[&fx.forget.Block] = true
		}
	}
	tests := map[*[]ir.Stmt]bool{}
	for _, fn := range st.pkg.Funcs {
		if fn.IsTest {
			tests[&fn.Block] = true
		}
	}
	for _, block := range blocks {
		if enters[block] {
			continue
		}
		fn, _ := owners[block].(*ir.Func)
		lib := settlesByHook(fn)
		if none && !lib {
			continue
		}
		hit := map[*effectGroup]bool{}
		st.collectSettled(*block, own, hit)
		if lib {
			if !st.writesState(*block, own) {
				continue
			}
			hook := st.settleHook(fn, hooks)
			for _, g := range st.groups {
				if hit[g] {
					hook.Block = append(hook.Block, g.call())
				}
			}
			if len(hook.Block) == 0 {
				// A function with no statements reads as one declared without
				// a body, which no target writes.
				hook.Block = []ir.Stmt{&ir.Return{}}
			}
			*block = st.settleInto(st.markInto(*block, own), own, []*effectGroup{nil}, true, func(*effectGroup) ir.Stmt { return callOf(hook) })
			continue
		}
		if len(hit) == 0 {
			*block = st.markInto(*block, own)
			continue
		}
		var groups []*effectGroup
		for _, g := range st.groups {
			if hit[g] {
				groups = append(groups, g)
			}
		}
		if tests[block] {
			// A test body marks and settles after each write, by calls: each
			// test emitter spells the instance's own functions through the
			// instance it holds.
			*block = st.settleAfterWrites(*block, own, func(f *ir.Func) ir.Stmt { return callOf(f) })
			continue
		}
		*block = st.settleInto(st.markInto(*block, own), own, groups, true, (*effectGroup).call)
	}
}

// settlesByHook reports whether fn is a library function, which settles
// through a hook rather than by calls of its own.
//
// Which scopes a write moves is the program's: a library function writing the
// state a program's effect is keyed or placed on called that program's
// `__effects0_settle`, and so was lowered differently for two programs of one
// target. A hook is the same call in every program -- named for the function
// alone, placed where the settles went -- and its body is what the build
// writes: the settles, or nothing.
func settlesByHook(fn *ir.Func) bool {
	return fn != nil && fn.PkgPath() != "" && fn.Name != "" && !fn.IsTest && !fn.Synthesized && !strings.HasPrefix(fn.Name, "__")
}

// writesState reports whether a block writes state an effect could be keyed
// on, whatever this program's effects are keyed on.
func (st *effectState) writesState(stmts []ir.Stmt, own map[*[]ir.Stmt]bool) bool {
	for _, s := range stmts {
		if len(st.writtenVars(s)) > 0 {
			return true
		}
		for _, b := range nestedBodies(s) {
			if !own[b] && st.writesState(*b, own) {
				return true
			}
		}
	}
	return false
}

const settleHookPrefix = "__after_"

// settleHook is a new hook for one block of fn, numbered within fn: its body,
// and each lambda's inside it, is a block of its own.
func (st *effectState) settleHook(fn *ir.Func, n map[*ir.Func]int) *ir.Func {
	var name strings.Builder
	name.WriteString(settleHookPrefix)
	for _, r := range fn.PkgPath() {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			name.WriteRune(r)
		} else {
			name.WriteByte('_')
		}
	}
	name.WriteByte('_')
	if recv := fn.RecvName(); recv != "" {
		name.WriteString(recv + "_")
	}
	name.WriteString(fn.Name)
	if i := n[fn]; i > 0 {
		name.WriteString("_" + strconv.Itoa(i))
	}
	n[fn]++
	hook := &ir.Func{Name: name.String(), Return: ir.TypVoid, Purity: ir.PurityMutates, Synthesized: true}
	st.addFunc(&ir.Owner{}, hook)
	return hook
}

// markFunc is fx's mark, built on first use.
func (st *effectState) markFunc(fx *loweredEffect) *ir.Func {
	if fx.mark == nil {
		fx.mark = &ir.Func{
			Name:        strings.TrimSuffix(fx.dirty.Name, "_dirty") + "_mark",
			Return:      ir.TypVoid,
			Purity:      ir.PurityMutates,
			Synthesized: true,
			Block:       []ir.Stmt{st.setFlag(fx.dirty, true)},
		}
		st.addFunc(&ir.Owner{Comp: fx.comp}, fx.mark)
	}
	return fx.mark
}

// rekeyMarkFunc is fx's rekey mark, built on first use.
func (st *effectState) rekeyMarkFunc(fx *loweredEffect) *ir.Func {
	if fx.rekeyMark == nil {
		fx.rekeyMark = &ir.Func{
			Name:        fx.rekey.Name + "_mark",
			Return:      ir.TypVoid,
			Purity:      ir.PurityMutates,
			Synthesized: true,
			Block:       []ir.Stmt{st.setFlag(fx.rekey, true)},
		}
		st.addFunc(&ir.Owner{Comp: fx.comp}, fx.rekeyMark)
	}
	return fx.rekeyMark
}

// settleAfterWrites settles after each statement of a test body that writes:
// a test reads the instance between statements, and the interpreter settles
// before every read, so each write is a handler of its own.
func (st *effectState) settleAfterWrites(stmts []ir.Stmt, own map[*[]ir.Stmt]bool, call func(*ir.Func) ir.Stmt) []ir.Stmt {
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		for _, b := range nestedBodies(s) {
			if !own[b] {
				*b = st.markInto(*b, own)
			}
		}
		before, after, dirty, rekey := st.writeNotes(s)
		out = append(out, before...)
		out = append(out, s)
		out = append(out, after...)
		for _, fx := range dirty {
			out = append(out, call(st.markFunc(fx)))
		}
		for _, fx := range rekey {
			out = append(out, call(st.rekeyMarkFunc(fx)))
		}
		hit := map[*effectGroup]bool{}
		st.collectSettled([]ir.Stmt{s}, own, hit)
		for _, g := range st.groups {
			if hit[g] {
				out = append(out, g.call())
			}
		}
	}
	return out
}

// collectSettled is the scopes a block's writes may move, nested control flow
// included.
func (st *effectState) collectSettled(stmts []ir.Stmt, own map[*[]ir.Stmt]bool, hit map[*effectGroup]bool) {
	for _, s := range stmts {
		for _, g := range st.settledBy(s) {
			hit[g] = true
		}
		for _, b := range nestedBodies(s) {
			if !own[b] {
				st.collectSettled(*b, own, hit)
			}
		}
	}
}

// markInto sets each `@update`'s flag after the writes that reach its key.
func (st *effectState) markInto(stmts []ir.Stmt, own map[*[]ir.Stmt]bool) []ir.Stmt {
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		for _, b := range nestedBodies(s) {
			if !own[b] {
				*b = st.markInto(*b, own)
			}
		}
		before, after, dirty, rekey := st.writeNotes(s)
		out = append(out, before...)
		out = append(out, s)
		out = append(out, after...)
		for _, fx := range dirty {
			out = append(out, st.setFlag(fx.dirty, true))
		}
		for _, fx := range rekey {
			out = append(out, st.setFlag(fx.rekey, true))
		}
	}
	return out
}

// settleInto settles groups before every `return` in a block, and at its end
// when top is set and the block does not end in one.
func (st *effectState) settleInto(stmts []ir.Stmt, own map[*[]ir.Stmt]bool, groups []*effectGroup, top bool, call func(*effectGroup) ir.Stmt) []ir.Stmt {
	settles := func() []ir.Stmt {
		out := make([]ir.Stmt, len(groups))
		for i, g := range groups {
			out[i] = call(g)
		}
		return out
	}
	out := make([]ir.Stmt, 0, len(stmts)+len(groups))
	for _, s := range stmts {
		for _, b := range nestedBodies(s) {
			if !own[b] {
				*b = st.settleInto(*b, own, groups, false, call)
			}
		}
		if _, isReturn := s.(*ir.Return); isReturn {
			out = append(out, settles()...)
		}
		out = append(out, s)
	}
	if top {
		if n := len(out); n == 0 || !isReturnStmt(out[n-1]) {
			out = append(out, settles()...)
		}
	}
	return out
}

func isReturnStmt(s ir.Stmt) bool {
	_, ok := s.(*ir.Return)
	return ok
}

// nestedBodies is the imperative control flow a statement holds. A lambda is
// not one: allBlocks lists every lambda body in the package, so one is reached
// on its own iteration.
func nestedBodies(s ir.Stmt) []*[]ir.Stmt {
	switch n := s.(type) {
	case *ir.If, *ir.For, *ir.Match:
		return ir.TransparentBlocks(n)
	}
	return nil
}

// writeNotes is what a statement's write owes the brackets with an `@update`:
// the notes around it for each change a bracket handles, and every bracket
// owed a report -- a computed key's whose reads it wrote, whatever value it
// wrote, and a cell key's that it reached and no change handler described.
func (st *effectState) writeNotes(s ir.Stmt) (before, after []ir.Stmt, dirty, rekey []*loweredEffect) {
	before, after, cellDirty := st.notesFor(s)
	seen := map[*loweredEffect]bool{}
	add := func(fx *loweredEffect) {
		if !seen[fx] {
			seen[fx] = true
			dirty = append(dirty, fx)
		}
	}
	for _, v := range st.writtenVars(s) {
		for _, fx := range st.dirtyBy[v] {
			add(fx)
		}
	}
	for _, fx := range cellDirty {
		add(fx)
	}
	for _, v := range st.writtenVars(s) {
		for _, fx := range st.rekeyBy[v] {
			if !seen[fx] && !slices.Contains(rekey, fx) {
				rekey = append(rekey, fx)
			}
		}
	}
	return before, after, dirty, rekey
}

// settledBy is the scopes whose brackets a statement may have moved, in a
// stable order.
func (st *effectState) settledBy(s ir.Stmt) []*effectGroup {
	var hit map[*effectGroup]bool
	for _, v := range st.writtenVars(s) {
		for _, fx := range st.byVar[v] {
			if hit == nil {
				hit = map[*effectGroup]bool{}
			}
			hit[fx.group] = true
		}
	}
	if len(hit) == 0 {
		return nil
	}
	var out []*effectGroup
	for _, g := range st.groups {
		if hit[g] {
			out = append(out, g)
		}
	}
	return out
}

// writtenVars is the state a statement mutates.
//
// mutatedVar and mutatingCallReceiver are passReactivity's, which is the point:
// the two passes have to agree on what a write is, and this one used to insist
// on a bare `*ir.Ident` -- so `items.push(x)`, the only form push has, and
// `obj.f = x` and `xs[i] = x` produced brackets that never ran again.
//
// A call to an ordinary function needs nothing here. Its body is a block of its
// own, so the settle is injected at the write inside it and has already run by
// the time the call returns.
func (st *effectState) writtenVars(s ir.Stmt) []*ir.Var {
	var out []*ir.Var
	add := func(e ir.Expr) {
		if v, _ := mutatedVar(st.pkg, st.reactive, e); v != nil {
			out = append(out, v)
		} else if v := testMemberVar(st.pkg, e); v != nil {
			out = append(out, v)
		}
	}
	switch n := s.(type) {
	case *ir.Assign:
		add(n.Target)
	case *ir.Toggle:
		add(n.Target)
	case *ir.CallStmt:
		add(mutatingCallReceiver(st.pkg, n.Call))
	}
	return out
}

// testMemberVar is the component var a test writes through the instance it was
// handed -- `c.n = 1`, `c.todos.push(x)` -- or nil. The harness writes the
// instance's state directly, so the write is the program's as much as one in
// a handler, and moves the brackets keyed on it.
func testMemberVar(pkg *ir.Package, target ir.Expr) *ir.Var {
	for {
		switch n := target.(type) {
		case *ir.Select:
			if id, isIdent := n.Operand.(*ir.Ident); isIdent {
				if _, isParam := id.Sym.In(pkg).(*ir.Param); isParam {
					if comp := componentOf(pkg, id); comp != nil {
						for _, v := range comp.Vars {
							if v.Name == n.Field {
								return v
							}
						}
						return nil
					}
				}
			}
			target = n.Operand
		case *ir.Index:
			target = n.Operand
		default:
			return nil
		}
	}
}

// cloneStmts is a fresh copy of a statement list, so two branches of one `if`
// never share the expression nodes a later pass rewrites in place.
func cloneStmts(stmts []ir.Stmt) []ir.Stmt {
	out := make([]ir.Stmt, 0, len(stmts))
	for _, s := range stmts {
		switch n := s.(type) {
		case *ir.Assign:
			clone := *n
			clone.Target = deepCloneExpr(n.Target)
			clone.Value = deepCloneExpr(n.Value)
			out = append(out, &clone)
		case *ir.CallStmt:
			clone := *n
			if n.Call != nil {
				// The *ir.Call too. A shallow copy shared it, which was latent
				// only because the calls this pass clones take no arguments --
				// the promise the copy exists to keep is that no later pass
				// rewriting one branch in place reaches the other.
				call := *n.Call
				call.Receiver = deepCloneExpr(n.Call.Receiver)
				call.Args = make([]ir.CallArg, len(n.Call.Args))
				for i, a := range n.Call.Args {
					a.Value = deepCloneExpr(a.Value)
					call.Args[i] = a
				}
				clone.Call = &call
			}
			out = append(out, &clone)
		default:
			out = append(out, s)
		}
	}
	return out
}

// callListPush builds a `list.push(dst, v)` call statement. push mutates its
// receiver and returns nothing, so the append is the call and not an assignment
// back to the list. Shared with passSlotInstances, which describes what a
// render holds the same way.
func callListPush(dst ir.Expr, v ir.Expr, elem *ir.Type) ir.Stmt {
	return &ir.CallStmt{Call: &ir.Call{
		Type: ir.TypVoid,
		Func: ir.RefTo(ir.IntrinsicMethod("push", "list.push", ir.ListOf(elem), nil)),
		Args: []ir.CallArg{{Value: dst}, {Value: v}},
	}}
}

// callHandler calls a lifted handler, or nothing where its body is empty: a Go
// emitter skips a function with no statements, as it would a native's
// signature, so a call would name nothing it declared.
func callHandler(fn *ir.Func) []ir.Stmt {
	if fn == nil || len(fn.Block) == 0 {
		return nil
	}
	return []ir.Stmt{callOf(fn)}
}

func callOf(fn *ir.Func) ir.Stmt {
	return &ir.CallStmt{Call: &ir.Call{Type: ir.TypVoid, Func: ir.RefTo(fn)}}
}

// startOf is a call of one of a bracket's handlers: started, not waited for
// (ir.Call.Detached). A lifetime begins when its mount starts, and a mount that
// waits on a request must not hold the settle -- every other bracket's mount,
// the next key's included -- until the answer comes.
func startOf(fn *ir.Func) ir.Stmt {
	return &ir.CallStmt{Call: &ir.Call{Type: ir.TypVoid, Func: ir.RefTo(fn), Detached: true}}
}

// isEffectNode reports whether a node is a lifetime bracket, by the kind its
// declaration carries.
func isEffectNode(pkg *ir.Package, n *ir.NodeInst) bool {
	return n != nil && n.Component.In(pkg) != nil && n.Component.In(pkg).Builtin == ir.BuiltinEffect
}

// effectKeyExpr is the `on` argument, or nil when the call site wrote none.
func effectKeyExpr(n *ir.NodeInst) ir.Expr {
	for arg := range n.ValueProps() {
		if arg.Name == "on" {
			return arg.Value
		}
	}
	return nil
}

// nodePos names a node for a diagnostic.
func nodePos(n *ir.NodeInst) string {
	if p := ir.StmtPos(n); p.IsValid() {
		return p.String()
	}
	return "effect"
}

// pushFrame is frames with f on the end, in storage of its own. Appending in
// place would have the two branches of one `if` share a slot.
func pushFrame(frames []effectFrame, f effectFrame) []effectFrame {
	out := make([]effectFrame, len(frames), len(frames)+1)
	copy(out, frames)
	return append(out, f)
}
