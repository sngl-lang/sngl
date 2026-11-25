package PACKAGE

import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester

@Composable
fun Modifier.snglAutofocus(on: Boolean): Modifier {
    val r = remember { FocusRequester() }
    LaunchedEffect(on) { if (on) r.requestFocus() }
    return focusRequester(r)
}
