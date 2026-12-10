package PACKAGE

import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.onFocusChanged

// snglFocusReport tells a control's focus arriving and leaving. Compose tells
// a new onFocusChanged the state it attaches in, unfocused, which is no blur,
// so whether the control held the focus is remembered across the
// compositions that rebuild the modifier.
@Composable
fun Modifier.snglFocusReport(onFocus: () -> Unit, onBlur: () -> Unit): Modifier {
    val held = remember { booleanArrayOf(false) }
    return onFocusChanged { s ->
        if (s.isFocused != held[0]) {
            held[0] = s.isFocused
            if (s.isFocused) onFocus() else onBlur()
        }
    }
}
