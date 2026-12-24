package PACKAGE

import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.composed
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester

// Composed rather than @Composable, which a function of the program choosing
// whether to take it could not call.
fun Modifier.snglAutofocus(): Modifier = composed {
    val r = remember { FocusRequester() }
    LaunchedEffect(Unit) { r.requestFocus() }
    focusRequester(r)
}
