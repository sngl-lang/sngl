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
// play and none of the rest, and whose extended set is a large dependency
// for seven paths. A seek back is Material's replay, and a seek forward the
// same mirrored, which Material has no icon of.
private val snglIconPaths = mapOf(
    "play" to "M8 5v14l11-7z",
    "pause" to "M6 19h4V5H6v14zm8-14v14h4V5h-4z",
    "stop" to "M6 6h12v12H6z",
    "skipPrevious" to "M6 6h2v12H6zm3.5 6 8.5 6V6z",
    "skipNext" to "M6 18l8.5-6L6 6v12zM16 6v12h2V6h-2z",
    "seekBack" to "M12 5V1L7 6l5 5V7c3.31 0 6 2.69 6 6s-2.69 6-6 6-6-2.69-6-6H4c0 4.42 3.58 8 8 8s8-3.58 8-8-3.58-8-8-8z",
    "seekForward" to "M12 5V1l5 5-5 5V7c-3.31 0-6 2.69-6 6s2.69 6 6 6 6-2.69 6-6h2c0 4.42-3.58 8-8 8s-8-3.58-8-8 3.58-8 8-8z",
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
    modifier: Modifier,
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
