package PACKAGE

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.gestures.scrollBy
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.layout
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.semantics.scrollBy
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.launch

// SnglList is sngl:ui's list: a LazyColumn, whose content the generated code
// writes as the lazy list's own -- an `item` for each thing written once, and
// `itemsIndexed` for a loop, keyed as the loop keys its copies. A row is
// composed as it nears the viewport and disposed as it leaves, and what it
// remembers goes with it: a row's state, its effects and its timers live only
// while it is composed. Keyed by identity, an item coming or going before the
// rows showing moves them with their state, and the list keeps showing the
// rows it showed.
//
// `gap` is between the items, and the paddings are around the content, inside
// what scrolls. Given no bound on its height -- in a scroll -- it is as tall
// as its rows, and a screen at most.
//
// onReachEnd is called when the end of the content comes within half a
// viewport of being shown -- once as it arrives, and again whenever the
// number of items changes while it is there, so a handler that adds a page is
// asked for another while the end still shows. A list too short to scroll has
// its end shown already.
@Composable
fun SnglList(
    modifier: Modifier = Modifier,
    gap: Dp,
    paddingLeft: Dp,
    paddingTop: Dp,
    paddingRight: Dp,
    paddingBottom: Dp,
    onReachEnd: () -> Unit = {},
    content: LazyListScope.() -> Unit,
) {
    val state = rememberLazyListState()
    val reach by rememberUpdatedState(onReachEnd)
    LaunchedEffect(state) {
        snapshotFlow {
            val info = state.layoutInfo
            val viewport = info.viewportEndOffset - info.viewportStartOffset
            val last = info.visibleItemsInfo.lastOrNull()
            val atEnd = when {
                // Not measured yet: nothing is shown, the end included.
                info.viewportSize.height == 0 -> false
                last == null -> true
                else -> last.index == info.totalItemsCount - 1 &&
                    last.offset + last.size - info.viewportEndOffset <= viewport / 2
            }
            atEnd to info.totalItemsCount
        }.collect { (atEnd, _) -> if (atEnd) reach() }
    }
    val scope = rememberCoroutineScope()
    // A lazy list cannot be measured with no bound on its height, which is
    // what a scroll hands what it holds: there it is as tall as its rows, and
    // a screen at most, scrolling its own inside the scroll around it.
    val screen = with(LocalDensity.current) { LocalConfiguration.current.screenHeightDp.dp.roundToPx() }
    val bounded = Modifier.layout { measurable, constraints ->
        val placeable = measurable.measure(
            if (constraints.hasBoundedHeight) constraints else constraints.copy(maxHeight = screen),
        )
        layout(placeable.width, placeable.height) { placeable.place(0, 0) }
    }
    LazyColumn(
        // Scrolled by as far as it is asked at once, as SnglScroll's column
        // is, where the lazy list's own action animates there. Asked for
        // more than any list is long -- a test's reach for the end -- it
        // goes to the last item, or the first, without composing the rows
        // between: the lazy list adds a distance to an Int of pixels.
        modifier = modifier.then(bounded).semantics {
            scrollBy { _, y ->
                scope.launch {
                    val count = state.layoutInfo.totalItemsCount
                    when {
                        y >= FAR && count > 0 -> state.scrollToItem(count - 1)
                        y <= -FAR -> state.scrollToItem(0)
                        else -> state.scrollBy(y)
                    }
                }
                true
            }
        },
        state = state,
        contentPadding = PaddingValues(paddingLeft, paddingTop, paddingRight, paddingBottom),
        verticalArrangement = Arrangement.spacedBy(gap),
        content = content,
    )
}

// FAR is a distance in pixels no list is scrolled by a step at a time.
private const val FAR = 1e9f

// SnglListRow is one item of a SnglList: a column as wide as the list, which
// what the item holds is laid out down, as a vbox's children are.
@Composable
fun SnglListRow(content: @Composable ColumnScope.() -> Unit) {
    Column(Modifier.fillMaxWidth().snglFlexible(false), content = content)
}
