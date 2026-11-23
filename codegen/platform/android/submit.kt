package PACKAGE

import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.ui.text.input.ImeAction

// snglSubmitActions is a one-line field's answer to its IME action -- the
// on-screen keyboard's action key, or Enter on a hardware keyboard, which a
// single-line field takes as that action: onSubmit, then what the action does
// by default (Done hides the keyboard). Compose says it in a lambda with a
// receiver, which SNGL has no way to write.
fun snglSubmitActions(imeAction: ImeAction, onSubmit: () -> Unit): KeyboardActions =
    KeyboardActions(onAny = {
        onSubmit()
        defaultKeyboardAction(imeAction)
    })
