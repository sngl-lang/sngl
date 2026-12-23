package PACKAGE

import androidx.compose.foundation.clickable
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.TextStyle

// SnglLink is sngl:ui's link: its text, which a press follows to href after
// onClick, by the system's handler for it (a web address opens the browser).
// A press while disabled does nothing.
@Composable
fun SnglLink(text: String, href: String, enabled: Boolean, style: TextStyle, color: Color, modifier: Modifier = Modifier, onClick: () -> Unit) {
    val uris = LocalUriHandler.current
    Text(
        text = text,
        style = style,
        color = if (enabled) color else color.copy(alpha = 0.38f),
        modifier = modifier.clickable(enabled = enabled, role = Role.Button) {
            onClick()
            if (href.isNotEmpty()) {
                runCatching { uris.openUri(href) }
            }
        },
    )
}
