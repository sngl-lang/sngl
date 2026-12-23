package PACKAGE

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.RowScope
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.consumeWindowInsets
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.imePadding
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.material.icons.filled.Search
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.IconButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TextField
import androidx.compose.material3.TextFieldDefaults
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.CompositionLocalProvider
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.compositionLocalOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp

// SnglAppBar is a window's app bar over its content: a Material3 Scaffold
// whose TopAppBar shows the icon and the title, on one line as Material's is, an up arrow running onUp while
// canGoBack holds, and the menu's actions. The content is laid out in what the
// bar leaves, the system bars' insets consumed there.
//
// upTag is the up arrow's test tag, the window's `#id` and `__back`, so a
// test's `c.main.back()` presses it.
//
// A searchable bar shows a search action before the others, which runs
// onSearching(true). While searching holds, the bar holds a field in place of
// the title and the actions, focused as it opens, showing query and
// searchHint while that is empty, and its up arrow runs onSearching(false)
// whether or not the window can go back. Each edit runs onQuery; the
// keyboard's search action, which a hardware Enter is in a one-line field,
// runs onSearch with the field's text. searchTag is the window's `#id`: the
// action is tagged `__search` after it and the field `__query`, so a test
// finds both.
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SnglAppBar(
    title: String,
    canGoBack: Boolean,
    onUp: () -> Unit,
    upTag: String,
    icon: (@Composable () -> Unit)?,
    actions: @Composable RowScope.() -> Unit,
    searchable: Boolean = false,
    searching: Boolean = false,
    query: String = "",
    searchHint: String = "",
    searchTag: String = "",
    onSearching: (Boolean) -> Unit = {},
    onQuery: (String) -> Unit = {},
    onSearch: (String) -> Unit = {},
    content: @Composable () -> Unit,
) {
    val open = searchable && searching
    Scaffold(
        topBar = {
            TopAppBar(
                title = {
                    if (open) {
                        SnglSearchField(query, searchHint, searchTag, onQuery, onSearch)
                    } else {
                        Row(verticalAlignment = Alignment.CenterVertically) {
                            if (icon != null) {
                                icon()
                                Spacer(Modifier.width(12.dp))
                            }
                            Text(title, maxLines = 1, overflow = TextOverflow.Ellipsis)
                        }
                    }
                },
                navigationIcon = {
                    if (open || canGoBack) {
                        IconButton(onClick = if (open) ({ onSearching(false) }) else onUp, modifier = if (upTag.isEmpty()) Modifier else Modifier.testTag(upTag)) {
                            Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = "Back")
                        }
                    }
                },
                actions = {
                    if (!open) {
                        if (searchable) {
                            IconButton(onClick = { onSearching(true) }, modifier = if (searchTag.isEmpty()) Modifier else Modifier.testTag(searchTag + "__search")) {
                                Icon(Icons.Filled.Search, contentDescription = searchHint.ifEmpty { "Search" })
                            }
                        }
                        actions()
                    }
                },
            )
        },
    ) { padding ->
        // The Scaffold leaves out the keyboard; without this a list's last
        // rows sit under it.
        Box(Modifier.padding(padding).consumeWindowInsets(padding).imePadding()) { content() }
    }
}

// SnglSearchField is an open search field in the app bar: one line, focused
// as it is composed, whose IME action is Search. It opens with the cursor
// after the last search's text, where typing goes on; the String TextField
// would start it before.
@Composable
private fun SnglSearchField(query: String, hint: String, tag: String, onQuery: (String) -> Unit, onSearch: (String) -> Unit) {
    val focus = remember { FocusRequester() }
    var field by remember { mutableStateOf(TextFieldValue(query, TextRange(query.length))) }
    if (field.text != query) {
        field = TextFieldValue(query, TextRange(query.length))
    }
    TextField(
        value = field,
        onValueChange = {
            field = it
            if (it.text != query) onQuery(it.text)
        },
        singleLine = true,
        placeholder = if (hint.isEmpty()) null else ({ Text(hint) }),
        keyboardOptions = KeyboardOptions(imeAction = ImeAction.Search),
        keyboardActions = KeyboardActions(onSearch = { onSearch(query) }),
        colors = TextFieldDefaults.colors(
            focusedContainerColor = Color.Transparent,
            unfocusedContainerColor = Color.Transparent,
            focusedIndicatorColor = Color.Transparent,
            unfocusedIndicatorColor = Color.Transparent,
        ),
        modifier = (if (tag.isEmpty()) Modifier else Modifier.testTag(tag + "__query")).fillMaxWidth().focusRequester(focus),
    )
    LaunchedEffect(Unit) { focus.requestFocus() }
}

// What closes the DropdownMenu an entry is in.
private val LocalSnglMenuClose = compositionLocalOf<() -> Unit> { {} }

// SnglMenuAction is a top-level entry of a window's menu. One with entries is
// Android's overflow button, the three dots tinted as the bar's other icons
// are, its label what a screen reader says, opening a DropdownMenu of them;
// one without is a text button that runs onClick.
@Composable
fun SnglMenuAction(
    label: String,
    enabled: Boolean,
    hasEntries: Boolean,
    modifier: Modifier = Modifier,
    onClick: () -> Unit,
    entries: @Composable () -> Unit,
) {
    var open by remember { mutableStateOf(false) }
    Box {
        if (hasEntries) {
            IconButton(onClick = { onClick(); open = true }, enabled = enabled, modifier = modifier) {
                Icon(Icons.Filled.MoreVert, contentDescription = label)
            }
        } else {
            TextButton(onClick = onClick, enabled = enabled, modifier = modifier) { Text(label) }
        }
        DropdownMenu(expanded = open, onDismissRequest = { open = false }) {
            CompositionLocalProvider(LocalSnglMenuClose provides { open = false }) { entries() }
        }
    }
}

// SnglMenuDivider sets a section of a SnglMenuAction's DropdownMenu apart from
// the one before it.
@Composable
fun SnglMenuDivider() {
    HorizontalDivider()
}

// SnglMenuEntry is an entry of a SnglMenuAction's DropdownMenu, a check before
// it where it is checked, which closes the menu as it runs onClick.
@Composable
fun SnglMenuEntry(label: String, enabled: Boolean, checked: Boolean, modifier: Modifier = Modifier, onClick: () -> Unit) {
    val close = LocalSnglMenuClose.current
    // bodyLarge rather than the item's labelLarge, the size the system's and
    // Google's apps give a menu's entries.
    DropdownMenuItem(
        text = { Text(label, style = MaterialTheme.typography.bodyLarge) },
        onClick = { close(); onClick() },
        enabled = enabled,
        modifier = modifier,
        leadingIcon = if (checked) {
            { Icon(Icons.Filled.Check, contentDescription = "Chosen") }
        } else {
            null
        },
    )
}
