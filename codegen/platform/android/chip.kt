package PACKAGE

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.size
import androidx.compose.material3.FilterChip
import androidx.compose.material3.FilterChipDefaults
import androidx.compose.material3.Icon
import androidx.compose.material3.InputChip
import androidx.compose.material3.InputChipDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.graphics.takeOrElse
import androidx.compose.ui.graphics.vector.ImageVector
import androidx.compose.ui.graphics.vector.PathParser
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.unit.dp

private fun snglChipVector(name: String, path: String): ImageVector =
    ImageVector.Builder(name = name, defaultWidth = 24.dp, defaultHeight = 24.dp, viewportWidth = 24f, viewportHeight = 24f)
        .addPath(pathData = PathParser().parsePathString(path).toNodes(), fill = SolidColor(Color.Black))
        .build()

// SnglChip is sngl:ui's chip. A removable one is Material's InputChip, its
// trailing ✕ a target of its own that fires onRemove, so a press elsewhere on
// the chip is still onClick; any other is a FilterChip, checked while
// selected. A color Unspecified is the chip's default, as copy reads it.
// `variant` picks the selected container from the theme where
// Material has a role for it, primary or error, and a Style's background and
// color win over both.
@Composable
fun SnglChip(
    label: String,
    variant: String,
    removable: Boolean,
    selected: Boolean,
    enabled: Boolean,
    containerColor: Color,
    contentColor: Color,
    modifier: Modifier = Modifier,
    onClick: () -> Unit,
    onRemove: () -> Unit,
) {
    val scheme = MaterialTheme.colorScheme
    val selectedContainer = containerColor.takeOrElse {
        when (variant) {
            "primary" -> scheme.primaryContainer
            "error" -> scheme.errorContainer
            else -> Color.Unspecified
        }
    }
    val selectedContent = contentColor.takeOrElse {
        when (variant) {
            "primary" -> scheme.onPrimaryContainer
            "error" -> scheme.onErrorContainer
            else -> Color.Unspecified
        }
    }
    val text: @Composable () -> Unit = { Text(label) }
    if (removable) {
        val close = remember { snglChipVector("close", "M19 6.41 17.59 5 12 10.59 6.41 5 5 6.41 10.59 12 5 17.59 6.41 19 12 13.41 17.59 19 19 17.59 13.41 12z") }
        InputChip(
            selected = selected,
            onClick = onClick,
            label = text,
            modifier = modifier,
            enabled = enabled,
            trailingIcon = {
                Icon(
                    imageVector = close,
                    contentDescription = "Remove $label",
                    modifier = Modifier.size(InputChipDefaults.IconSize)
                        .clickable(enabled = enabled, role = Role.Button, onClick = onRemove),
                )
            },
            colors = InputChipDefaults.inputChipColors().copy(
                containerColor = containerColor,
                labelColor = contentColor,
                trailingIconColor = contentColor,
                selectedContainerColor = selectedContainer,
                selectedLabelColor = selectedContent,
                selectedTrailingIconColor = selectedContent,
            ),
        )
    } else {
        val check = remember { snglChipVector("check", "M9 16.17 4.83 12l-1.42 1.41L9 19 21 7l-1.41-1.41z") }
        FilterChip(
            selected = selected,
            onClick = onClick,
            label = text,
            modifier = modifier,
            enabled = enabled,
            leadingIcon = if (selected) {
                { Icon(imageVector = check, contentDescription = null, modifier = Modifier.size(FilterChipDefaults.IconSize)) }
            } else null,
            colors = FilterChipDefaults.filterChipColors().copy(
                containerColor = containerColor,
                labelColor = contentColor,
                selectedContainerColor = selectedContainer,
                selectedLabelColor = selectedContent,
                selectedLeadingIconColor = selectedContent,
            ),
        )
    }
}
