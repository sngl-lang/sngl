package PACKAGE

import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.offset
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.wrapContentSize
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.material3.TabRow
import androidx.compose.material3.TabRowDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.setText
import androidx.compose.ui.unit.lerp
import kotlin.math.abs

// SnglTabs is sngl:ui's tabs: a strip of a tab per tab (drawn by `tab`, handed
// its index and whether it is the page showing) and a page per tab,
// swiped between, every one composed for as long as the pager is --
// beyondViewportPageCount is the count, so none is disposed and each keeps its
// state while another shows. The strip and the pager share one PagerState, so
// the indicator follows a swipe as it goes rather than jumping once it
// settles. `selected` moves it, and a swipe that settles on another page hands that
// page to onSelect; a tab pressed writes `selected`, which moves it. One settling on a disabled page
// goes on the way it came to the next page that is not, as html's swipe
// chooses, or back to the selected one where there is none. `bottom` puts the
// strip below the pages, its indicator along its top edge.
//
// A page is keyed by its tab's record number -- where it was written, and
// how many tabs before it a `for` wrote there -- not its index, as every
// target keeps the strip's copies, so a tab coming or going before it -- one written
// under an `if` -- moves the page with its state rather than handing its
// index, and what was composed there, to another tab. The pager keeps showing
// the page it showed; a `selected` that follows the tab to its new index
// jumps there rather than sliding over the pages between. A `selected` that
// stays at its index while the tab arriving there is new (the program chose
// the tab that came) jumps to that tab, rather than the pager following the
// old one away by its key. A settle the tabs moving caused is no swipe, and
// is not reported as one.
@Composable
fun SnglTabs(
    modifier: Modifier = Modifier,
    selected: Int,
    disabled: List<Boolean>,
    ids: List<Int>,
    bottom: Boolean,
    onSelect: (Int) -> Unit,
    tab: @Composable (Int, Boolean) -> Unit,
    page: @Composable (Int) -> Unit,
) {
    val count = disabled.size
    val keys = remember(ids) {
        val seen = HashMap<Int, Int>()
        ids.map { id ->
            val n = seen.getOrElse(id) { 0 }
            seen[id] = n + 1
            "$id#$n"
        }
    }
    val state = rememberPagerState(initialPage = selected.coerceIn(0, (count - 1).coerceAtLeast(0))) { count }
    val current by rememberUpdatedState(selected)
    val off by rememberUpdatedState(disabled)
    val select by rememberUpdatedState(onSelect)
    // The keys as the pager last laid its pages out by, to tell a tab that
    // only moved from one chosen anew.
    val shownKeys = remember { arrayOf(keys) }
    // The keys as composition last saw them, for the pin below.
    val composedKeys = remember { arrayOf(keys) }
    // A tab came in at the selected index, chosen along with its coming: the
    // pager would follow the page it showed by its key to that page's new
    // index, and a settle there would read as a swipe. Pinned here, before
    // the layout the new keys bring, it stays at the index.
    SideEffect {
        val before = composedKeys[0]
        if (before == keys) return@SideEffect
        composedKeys[0] = keys
        val shown = before.getOrNull(state.currentPage)
        if (selected in 0 until count && state.currentPage == selected && shown != null && shown != keys[selected]) {
            state.requestScrollToPage(selected)
        }
    }
    LaunchedEffect(selected, keys) {
        val before = shownKeys[0]
        shownKeys[0] = keys
        if (selected !in 0 until count || state.currentPage == selected) return@LaunchedEffect
        if (before.getOrNull(state.currentPage) == keys[selected]) {
            state.scrollToPage(selected)
        } else {
            state.animateScrollToPage(selected)
        }
    }
    // The key of the page the pager last settled on, to tell a page that
    // only moved from one swiped to: a tab coming or going before the page
    // showing moves that page to another index, where the pager follows it by
    // its key and settles, and nobody swiped. Read as a swipe, it handed the
    // old tab back over a selection the program made in the same update --
    // from any tab but the first, a jump to a tab that had just arrived.
    val latestKeys by rememberUpdatedState(keys)
    val settledKey = remember { arrayOf(keys.getOrNull(state.settledPage)) }
    LaunchedEffect(state) {
        snapshotFlow { state.settledPage }.collect { settled ->
            val key = latestKeys.getOrNull(settled)
            val moved = key != null && key == settledKey[0]
            settledKey[0] = key
            // The same page at a new index is no choice of the user's: the
            // effect above takes the pager to the program's selection.
            if (settled == current || moved) return@collect
            if (!off.getOrElse(settled) { false }) {
                select(settled)
                return@collect
            }
            val by = if (settled > current) 1 else -1
            var next = settled + by
            while (next in 0 until count && off[next]) next += by
            state.animateScrollToPage(if (next in 0 until count) next else current)
        }
    }
    val strip = @Composable {
        TabRow(
            selectedTabIndex = state.currentPage.coerceIn(0, (count - 1).coerceAtLeast(0)),
            indicator = { positions ->
                if (positions.isNotEmpty()) {
                    // Between the page shown and the one a swipe is heading
                    // to, as far as it has gone.
                    val from = state.currentPage.coerceIn(positions.indices)
                    val fraction = state.currentPageOffsetFraction
                    val to = (from + if (fraction > 0) 1 else -1).coerceIn(positions.indices)
                    val left = lerp(positions[from].left, positions[to].left, abs(fraction))
                    val width = lerp(positions[from].width, positions[to].width, abs(fraction))
                    TabRowDefaults.SecondaryIndicator(
                        Modifier.fillMaxWidth()
                            .wrapContentSize(if (bottom) Alignment.TopStart else Alignment.BottomStart)
                            .offset(x = left)
                            .width(width),
                    )
                }
            },
            divider = {},
        ) {
            for (k in 0 until count) tab(k, k == state.currentPage)
        }
    }
    // The strip is measured first and the pager given what height is left,
    // all of it where the height is bounded. Not a Column weight: in a
    // ui.scroll the height is unbounded, a weight there measures to nothing,
    // and the pager is to take its page's height instead.
    Layout(
        // A test chooses a tab as a person would, by the index it is handed
        // as text; the tabs' own press is the strip's, which writes selected.
        modifier = modifier.semantics {
            setText { text ->
                val k = text.text.toIntOrNull() ?: return@setText false
                if (k !in 0 until count || off.getOrElse(k) { false }) return@setText false
                select(k)
                true
            }
        },
        content = {
            strip()
            HorizontalPager(
                state = state,
                modifier = Modifier.fillMaxWidth(),
                beyondViewportPageCount = (count - 1).coerceAtLeast(0),
                key = { keys[it] },
                verticalAlignment = Alignment.Top,
            ) { p -> page(p) }
        },
    ) { measurables, c ->
        val stripP = measurables[0].measure(c.copy(minHeight = 0))
        val pagerC = if (c.hasBoundedHeight) {
            val left = (c.maxHeight - stripP.height).coerceAtLeast(0)
            c.copy(minHeight = left, maxHeight = left)
        } else {
            c.copy(minHeight = 0)
        }
        val pagerP = measurables[1].measure(pagerC)
        val w = maxOf(stripP.width, pagerP.width).coerceIn(c.minWidth, c.maxWidth)
        val h = (stripP.height + pagerP.height).coerceIn(c.minHeight, c.maxHeight)
        layout(w, h) {
            if (bottom) {
                pagerP.placeRelative(0, 0)
                stripP.placeRelative(0, pagerP.height)
            } else {
                stripP.placeRelative(0, 0)
                pagerP.placeRelative(0, stripP.height)
            }
        }
    }
}
