package fynelayout

import (
	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// icons are fyne's theme icons by the name of the sngl:ui Icon each draws.
// A theme icon follows the theme's colors, and an icon-only button is square,
// so every one of them is the same size.
var icons = map[string]func() fyne.Resource{
	"play":          theme.MediaPlayIcon,
	"pause":         theme.MediaPauseIcon,
	"stop":          theme.MediaStopIcon,
	"skipPrevious":  theme.MediaSkipPreviousIcon,
	"skipNext":      theme.MediaSkipNextIcon,
	"seekBack":      theme.MediaFastRewindIcon,
	"seekForward":   theme.MediaFastForwardIcon,
	"star":          material("star", "M12 17.27 18.18 21l-1.64-7.03L22 9.24l-7.19-.61L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21z"),
	"starOutline":   material("starOutline", "M22 9.24l-7.19-.62L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21 12 17.27 18.18 21l-1.63-7.03L22 9.24zM12 15.4l-3.76 2.27 1-4.28-3.32-2.88 4.38-.38L12 6.1l1.71 4.04 4.38.38-3.32 2.88 1 4.28L12 15.4z"),
	"mail":          material("mail", "M20 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V6c0-1.1-.9-2-2-2zm0 4-8 5-8-5V6l8 5 8-5v2z"),
	"mailOpen":      material("mailOpen", "M21.99 8c0-.72-.37-1.35-.94-1.7L12 1 2.95 6.3C2.38 6.65 2 7.28 2 8v10c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2l-.01-10zM12 13 3.74 7.84 12 3l8.26 4.84L12 13z"),
	"edit":          theme.DocumentCreateIcon,
	"doneAll":       theme.ConfirmIcon,
	"openInBrowser": material("openInBrowser", "M19 4H5c-1.11 0-2 .9-2 2v12c0 1.1.89 2 2 2h4v-2H5V8h14v10h-4v2h4c1.1 0 2-.9 2-2V6c0-1.1-.89-2-2-2zm-7 6-4 4h3v6h2v-6h3l-4-4z"),
}

// material is a Material icon fyne's theme has none of, drawn from its 24-unit
// path and themed, so it takes the theme's foreground as fyne's own do.
func material(name, path string) func() fyne.Resource {
	res := theme.NewThemedResource(fyne.NewStaticResource(name+".svg", []byte(
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path fill="#000000" d="`+path+`"/></svg>`)))
	return func() fyne.Resource { return res }
}

// SetIcon shows the theme icon of the sngl:ui Icon named, and no text: a
// name it does not know shows none.
func (b *Button) SetIcon(name string) {
	b.Text = ""
	b.Icon = nil
	if icon, ok := icons[name]; ok {
		b.Icon = icon()
	}
	b.Refresh()
}

// SetVariant is how an icon button stands out, by the name of the sngl:ui
// IconButtonVariant: a filled one is of high importance, drawn on the theme's
// primary color, and a plain one of low, drawn with no background.
func (b *Button) SetVariant(name string) {
	b.Importance = widget.LowImportance
	if name == "filled" {
		b.Importance = widget.HighImportance
	}
	b.Refresh()
}

// SetDisabled disables or enables the button. It is the embedded widget's
// state, which a tap asks, and not the one the focus manager is told.
func (b *Button) SetDisabled(disabled bool) {
	if disabled {
		b.Button.Disable()
	} else {
		b.Button.Enable()
	}
}
