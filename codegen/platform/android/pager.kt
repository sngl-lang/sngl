package PACKAGE

import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier

// SnglPager is sngl:ui's pager. A swipe that settles on another page hands it
// to onSelect; the program answers by moving `selected`, which the pager
// follows, a page away by sliding and further by jumping. A settle on the
// page already selected -- the pager catching up with `selected` -- is no swipe.
@Composable
fun SnglPager(
    modifier: Modifier = Modifier,
    selected: Int,
    count: Int,
    onSelect: (Int) -> Unit,
    content: @Composable (Int) -> Unit,
) {
    val state = rememberPagerState(initialPage = selected.coerceIn(0, (count - 1).coerceAtLeast(0))) { count }
    val current by rememberUpdatedState(selected)
    val select by rememberUpdatedState(onSelect)
    LaunchedEffect(selected, count) {
        if (selected !in 0 until count || state.currentPage == selected) return@LaunchedEffect
        if (kotlin.math.abs(state.currentPage - selected) == 1) {
            state.animateScrollToPage(selected)
        } else {
            state.scrollToPage(selected)
        }
    }
    LaunchedEffect(state) {
        snapshotFlow { state.settledPage }.collect { settled ->
            if (settled != current) select(settled)
        }
    }
    HorizontalPager(
        state = state,
        modifier = modifier,
        verticalAlignment = Alignment.Top,
    ) { p -> content(p) }
}
