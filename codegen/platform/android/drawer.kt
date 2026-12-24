package PACKAGE

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ColumnScope
import androidx.compose.foundation.layout.fillMaxHeight
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.width
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.ModalBottomSheet
import androidx.compose.material3.Surface
import androidx.compose.material3.rememberModalBottomSheetState
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties

// SnglDrawer is sngl:ui's drawer: a panel over the screen while `open`, which
// a drag down, the scrim or the system back dismisses by calling onClose. A
// bottom drawer is Material's modal bottom sheet, which slides up and is
// dragged down; a "large" or "full" one opens all the way rather than half,
// and a "full" one is the screen's height whatever its content's, as a
// player's is.
// Any other side is a panel against that edge of a dialog over the screen:
// the full width for "top", and on the right for "", as on bubbletea.
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SnglDrawer(
    open: Boolean,
    side: String,
    size: String,
    modifier: Modifier = Modifier,
    onClose: () -> Unit,
    content: @Composable ColumnScope.() -> Unit,
) {
    if (!open) return
    if (side == "bottom") {
        val state = rememberModalBottomSheetState(skipPartiallyExpanded = size == "large" || size == "full")
        ModalBottomSheet(onDismissRequest = onClose, sheetState = state) {
            Column(if (size == "full") modifier.fillMaxHeight() else modifier, content = content)
        }
        return
    }
    Dialog(onDismissRequest = onClose, properties = DialogProperties(usePlatformDefaultWidth = false)) {
        val align = when (side) {
            "left" -> Alignment.CenterStart
            "top" -> Alignment.TopCenter
            else -> Alignment.CenterEnd
        }
        Box(Modifier.fillMaxSize(), contentAlignment = align) {
            val extent = if (side == "top") {
                Modifier.fillMaxWidth()
            } else {
                Modifier.fillMaxHeight().width(
                    when (size) {
                        "small" -> 240.dp
                        "large" -> 420.dp
                        else -> 320.dp
                    },
                )
            }
            Surface(extent) {
                Column(modifier, content = content)
            }
        }
    }
}
