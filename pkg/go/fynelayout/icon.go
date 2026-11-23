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
	"play":         theme.MediaPlayIcon,
	"pause":        theme.MediaPauseIcon,
	"stop":         theme.MediaStopIcon,
	"skipPrevious": theme.MediaSkipPreviousIcon,
	"skipNext":     theme.MediaSkipNextIcon,
	"seekBack":     theme.MediaFastRewindIcon,
	"seekForward":  theme.MediaFastForwardIcon,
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
