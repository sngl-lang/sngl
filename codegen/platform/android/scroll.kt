package PACKAGE

import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.onSizeChanged

// SnglScroll is sngl:ui's scroll: a column scrolled along `direction` --
// "horizontal", "both", or vertically for anything else -- which calls
// onReachEnd when the end of its content comes within half a viewport of
// being shown -- once as it arrives, and again whenever the content changes
// size while it is there, so a handler that adds a page is asked for another
// while the end still shows. The end is the right edge of a horizontal
// scroll and the bottom of any other. The content's extent is measured past
// the scroll, where it is the whole of it rather than the viewport.
@Composable
fun SnglScroll(
    modifier: Modifier = Modifier,
    direction: String = "vertical",
    onReachEnd: () -> Unit = {},
    content: @Composable ColumnScope.() -> Unit,
) {
    val across = rememberScrollState()
    val down = rememberScrollState()
    val sideways = direction == "horizontal"
    val state = if (sideways) across else down
    var extent by remember { mutableIntStateOf(0) }
    val reach by rememberUpdatedState(onReachEnd)
    LaunchedEffect(state) {
        snapshotFlow { (state.maxValue - state.value <= state.viewportSize / 2) to extent }
            .collect { (atEnd, _) -> if (atEnd) reach() }
    }
    // The outer scroll's ScrollBy is the node's, which a test's trigger runs:
    // scrolling either way, that is the vertical one, whose end is reported.
    var scrolled = modifier
    if (!sideways) scrolled = scrolled.verticalScroll(down)
    if (sideways || direction == "both") scrolled = scrolled.horizontalScroll(across)
    Column(scrolled.onSizeChanged { extent = if (sideways) it.width else it.height }.snglFlexible(false), content = content)
}
