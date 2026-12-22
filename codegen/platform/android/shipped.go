package android

import (
	_ "embed"
	"path"
	"strings"

	"duckfam.us/sngl/codegen"
	"duckfam.us/sngl/ir"
)

// dateFieldKt is SnglDateField's source, textFieldKt SnglTextField's,
// scrollKt SnglScroll's, tabsKt SnglTabs's, pagerKt SnglPager's, gridKt
// SnglGrid's, choosesKt snglChooses's, flexShareKt snglFlexShare's,
// flexibleKt snglFlexible's and snglFlexed's, and appbarKt SnglAppBar's with
// the menu's composables.
//
//go:embed datefield.kt
var dateFieldKt string

//go:embed scroll.kt
var scrollKt string

//go:embed tabs.kt
var tabsKt string

//go:embed grid.kt
var gridKt string

// listKt is SnglList's, a LazyColumn whose rows are composed while they are
// near the viewport.
//
//go:embed list.kt
var listKt string

// pagerKt is SnglPager's, a HorizontalPager that composes a page only while
// it is showing or being swiped to.
//
//go:embed pager.kt
var pagerKt string

//go:embed chooses.kt
var choosesKt string

//go:embed textfield.kt
var textFieldKt string

//go:embed appbar.kt
var appbarKt string

//go:embed flexshare.kt
var flexShareKt string

//go:embed flexible.kt
var flexibleKt string

// drawerKt is SnglDrawer's: Material's bottom sheet is experimental API,
// which a generated call cannot opt in to.
//
//go:embed drawer.kt
var drawerKt string

// keysKt is SnglWindowKeys's, with what names a key and what presses one
// for a test, and focusKt snglUnfocusable's.
//
//go:embed keys.kt
var keysKt string

//go:embed focus.kt
var focusKt string

// focusReportKt is snglFocusReport's, a field's @focus and @blur.
//
//go:embed focusreport.kt
var focusReportKt string

//go:embed autofocus.kt
var autofocusKt string

// sliderKt is SnglSlider's, which holds the position the user is choosing
// apart from the program's one-way value.
//
//go:embed slider.kt
var sliderKt string

// linkKt is SnglLink's, which follows its href by the platform's handler,
// which SNGL has no way to reach.
//
//go:embed link.kt
var linkKt string

// iconButtonKt is SnglIconButton's, which draws sngl:ui's icons from paths it
// carries rather than from material-icons.
//
//go:embed iconbutton.kt
var iconButtonKt string

// chipKt is SnglChip's: Material's InputChip, or a FilterChip, whose remove
// icon and colors SNGL can't write as Compose takes them.
//
//go:embed chip.kt
var chipKt string

// confirmKt is SnglConfirm's source, the dialog Alert.confirm asks in, which
// every screen of a program that asks draws.
//
//go:embed confirm.kt
var confirmKt string

// shippedComposables are the Kotlin the platform writes beside MainScreen.kt
// for a program that uses it: a composable by the intrinsic id
// lib/platform/android declares it under, or a function by the native name a
// call of it emits. A composable here keeps state an effect or a dialog of
// Compose's reads -- a field's half-typed text, how far a scroll has gone --
// and a function says what SNGL has no syntax for.
var shippedComposables = []struct {
	intrinsic, call, name, src string
}{
	{intrinsic: intrinsicNS + "SnglDateField", name: "SnglDateField", src: dateFieldKt},
	{intrinsic: intrinsicNS + "SnglTextField", name: "SnglTextField", src: textFieldKt},
	{intrinsic: intrinsicNS + "SnglScroll", name: "SnglScroll", src: scrollKt},
	{intrinsic: intrinsicNS + "SnglTabs", name: "SnglTabs", src: tabsKt},
	{intrinsic: intrinsicNS + "SnglList", name: "SnglList", src: listKt},
	{intrinsic: intrinsicNS + "SnglGrid", name: "SnglGrid", src: gridKt},
	{call: "snglChooses", name: "SnglChooses", src: choosesKt},
	{intrinsic: intrinsicNS + "Screen", name: "SnglAppBar", src: appbarKt},
	{call: flexShareName, name: "SnglFlexShare", src: flexShareKt},
	{intrinsic: intrinsicNS + "SnglScroll", call: "snglFlexible", name: "SnglFlexible", src: flexibleKt},
	// A list's row is a column marked as a vbox's is.
	{intrinsic: intrinsicNS + "SnglList", name: "SnglFlexible", src: flexibleKt},
	{intrinsic: windowKeys, name: "SnglWindowKeys", src: keysKt},
	{call: "snglUnfocusable", name: "SnglUnfocusable", src: focusKt},
	{call: "snglFocusReport", name: "SnglFocusReport", src: focusReportKt},
	{call: "snglAutofocus", name: "SnglAutofocus", src: autofocusKt},
	{intrinsic: intrinsicNS + "SnglDrawer", name: "SnglDrawer", src: drawerKt},
	{intrinsic: intrinsicNS + "SnglSlider", name: "SnglSlider", src: sliderKt},
	{intrinsic: intrinsicNS + "SnglIconButton", name: "SnglIconButton", src: iconButtonKt},
	{intrinsic: intrinsicNS + "SnglChip", name: "SnglChip", src: chipKt},
	{intrinsic: intrinsicNS + "SnglLink", name: "SnglLink", src: linkKt},
	{intrinsic: intrinsicNS + "SnglPager", name: "SnglPager", src: pagerKt},
}

// windowKeys is what shippedUses reports rendered for a Screen that hears
// keys: one with a `@key` handler, or one a test presses a key in.
const windowKeys = intrinsicNS + "Screen.keys"

// flexShareName is the shipped default of sngl:ui's flexShare, and
// localFlexShare what a Column the generated code writes provides it through.
const (
	flexShareName  = "snglFlexShare"
	localFlexShare = "LocalFlexShare"
)

// emitShippedComposables writes each shipped composable the program renders
// into the package MainScreen.kt is in, beside it.
func emitShippedComposables(req *codegen.Request, sink codegen.Sink, mainScreen, pkg string) error {
	rendered, called := shippedUses(req.Pkg)
	written := map[string]bool{}
	if req.Pkg.UsesConfirm {
		src := strings.Replace(confirmKt, "package PACKAGE", "package "+pkg, 1)
		if err := writeAndroidFile(sink, path.Join(path.Dir(mainScreen), "SnglConfirm.kt"), []byte(src)); err != nil {
			return err
		}
	}
	for _, c := range shippedComposables {
		if !rendered[c.intrinsic] && !called[c.call] || written[c.name] {
			continue
		}
		written[c.name] = true
		src := strings.Replace(c.src, "package PACKAGE", "package "+pkg, 1)
		if err := writeAndroidFile(sink, path.Join(path.Dir(mainScreen), c.name+".kt"), []byte(src)); err != nil {
			return err
		}
	}
	return nil
}

// shippedUses is the intrinsics pkg renders and the Kotlin natives it calls or
// reads, by which the shipped composables it needs are known.
func shippedUses(pkg *ir.Package) (rendered, called map[string]bool) {
	rendered, called = map[string]bool{}, map[string]bool{}
	var triggered map[string]bool
	_ = ir.Walk(pkg, func(n ir.Node) error {
		switch n := n.(type) {
		case *ir.NodeInst:
			if n.Component.In(pkg) != nil && n.Component.In(pkg).Intrinsic == intrinsicNS+"Screen" {
				if triggered == nil {
					triggered = codegen.TriggeredEvents(pkg)
				}
				if screenHearsKeys(pkg, n) || n.ID != "" && triggered[n.ID+".key"] {
					rendered[windowKeys] = true
				}
			}
			// A Screen is every program's window; only one drawing its app
			// bar needs SnglAppBar.
			if n.Component.In(pkg) != nil && n.Component.In(pkg).Intrinsic != "" && (n.Component.In(pkg).Intrinsic != intrinsicNS+"Screen" || screenDrawsBar(pkg, n)) {
				rendered[n.Component.In(pkg).Intrinsic] = true
			}
		case *ir.Call:
			if n.Func.In(pkg) != nil && n.Func.In(pkg).Foreign.Scheme == "kotlin" && n.Func.In(pkg).Foreign.Name != "" {
				called[n.Func.In(pkg).Foreign.Name] = true
			}
		case *ir.Ident:
			if v, ok := n.Sym.In(pkg).(*ir.Var); ok && v.Foreign.Scheme == "kotlin" && v.Foreign.Name != "" {
				called[v.Foreign.Name] = true
			}
		}
		return nil
	})
	return rendered, called
}
