package PACKAGE

import androidx.compose.material3.FilledIconButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.IconButtonDefaults
import androidx.compose.material3.LocalContentColor
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.takeOrElse
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.unit.dp

// Material's 24-unit path for each sngl:ui Icon, by its name. They are
// written here rather than taken from material-icons, whose core set has
// play and few of the rest, and whose extended set is a large dependency
// for a handful of paths. A seek back is Material's replay, and a seek forward the
// same mirrored, which Material has no icon of; `mailOpen` is Material's
// drafts.
private val snglIconPaths = mapOf(
    "play" to "M8 5v14l11-7z",
    "pause" to "M6 19h4V5H6v14zm8-14v14h4V5h-4z",
    "stop" to "M6 6h12v12H6z",
    "skipPrevious" to "M6 6h2v12H6zm3.5 6 8.5 6V6z",
    "skipNext" to "M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z",
    "seekBack" to "M12 5V1L7 6l5 5V7c3.31 0 6 2.69 6 6s-2.69 6-6 6-6-2.69-6-6H4c0 4.42 3.58 8 8 8s8-3.58 8-8-3.58-8-8-8z",
    "seekForward" to "M12 5V1l5 5-5 5V7c-3.31 0-6 2.69-6 6s2.69 6 6 6 6-2.69 6-6h2c0 4.42-3.58 8-8 8s-8-3.58-8-8 3.58-8 8-8z",
    "star" to "M12 17.27 18.18 21l-1.64-7.03L22 9.24l-7.19-.61L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21z",
    "starOutline" to "M22 9.24l-7.19-.62L12 2 9.19 8.63 2 9.24l5.46 4.73L5.82 21 12 17.27 18.18 21l-1.63-7.03L22 9.24zM12 15.4l-3.76 2.27 1-4.28-3.32-2.88 4.38-.38L12 6.1l1.71 4.04 4.38.38-3.32 2.88 1 4.28L12 15.4z",
    "mail" to "M20 4H4c-1.1 0-1.99.9-1.99 2L2 18c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2V6c0-1.1-.9-2-2-2zm0 4-8 5-8-5V6l8 5 8-5v2z",
    "mailOpen" to "M21.99 8c0-.72-.37-1.35-.94-1.7L12 1 2.95 6.3C2.38 6.65 2 7.28 2 8v10c0 1.1.9 2 2 2h16c1.1 0 2-.9 2-2l-.01-10zM12 13 3.74 7.84 12 3l8.26 4.84L12 13z",
    "edit" to "M3 17.25V21h3.75L17.81 9.94l-3.75-3.75L3 17.25zM20.71 7.04c.39-.39.39-1.02 0-1.41l-2.34-2.34a.996.996 0 0 0-1.41 0l-1.83 1.83 3.75 3.75 1.83-1.83z",
    "doneAll" to "M18 7l-1.41-1.41-6.34 6.34 1.41 1.41L18 7zm4.24-1.41L11.66 16.17 7.48 12l-1.41 1.41L11.66 19l12-12-1.42-1.41zM.41 13.41 6 19l1.41-1.41L1.83 12 .41 13.41z",
    "openInBrowser" to "M19 4H5c-1.11 0-2 .9-2 2v12c0 1.1.89 2 2 2h4v-2H5V8h14v10h-4v2h4c1.1 0 2-.9 2-2V6c0-1.1-.89-2-2-2zm-7 6-4 4h3v6h2v-6h3l-4-4z",
)

private fun snglIconVector(name: String): ImageVector =
    ImageVector.Builder(name = name, defaultWidth = 24.dp, defaultHeight = 24.dp, viewportWidth = 24f, viewportHeight = 24f)
        .addPath(pathData = PathParser().parsePathString(snglIconPaths[name] ?: "").toNodes(), fill = SolidColor(Color.Black))
        .build()

// SnglIconButton is sngl:ui's iconButton: Material's IconButton, or its
// FilledIconButton where `filled`, showing the icon named with `label` as its
// content description. Both are the same size whichever icon they show. A
// color left unspecified is the variant's own.
@Composable
fun SnglIconButton(
    icon: String,
    label: String,
    filled: Boolean,
    enabled: Boolean,
    containerColor: Color,
    contentColor: Color,
    modifier: Modifier = Modifier,
    onClick: () -> Unit,
) {
    val vector = remember(icon) { snglIconVector(icon) }
    val content: @Composable () -> Unit = { Icon(imageVector = vector, contentDescription = label) }
    if (filled) {
        val container = containerColor.takeOrElse { MaterialTheme.colorScheme.primary }
        val colors = if (contentColor != Color.Unspecified) {
            IconButtonDefaults.filledIconButtonColors(containerColor = container, contentColor = contentColor)
        } else {
            IconButtonDefaults.filledIconButtonColors(containerColor = container)
        }
        FilledIconButton(onClick = onClick, modifier = modifier, enabled = enabled, colors = colors, content = content)
    } else {
        val colors = IconButtonDefaults.iconButtonColors(
            containerColor = containerColor.takeOrElse { Color.Transparent },
            contentColor = contentColor.takeOrElse { LocalContentColor.current },
        )
        IconButton(onClick = onClick, modifier = modifier, enabled = enabled, colors = colors, content = content)
    }
}
