package PACKAGE

import android.os.Handler
import android.os.Looper
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.SideEffect
import androidx.compose.runtime.remember
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusEventModifierNode
import androidx.compose.ui.focus.FocusState
import androidx.compose.ui.node.ModifierNodeElement
import androidx.compose.ui.text.input.VisualTransformation

// The contract is SnglTextField's declaration in lib/platform/android/android.sngl.
@Composable
fun SnglTextField(
    value: String,
    placeholder: String,
    minLines: Int,
    readOnly: Boolean,
    enabled: Boolean,
    commitsOnDone: Boolean,
    keyboardOptions: KeyboardOptions,
    visualTransformation: VisualTransformation,
    modifier: Modifier = Modifier,
    onValueChange: (String) -> Unit,
    onCommit: () -> Unit,
    onSubmit: () -> Unit,
) {
    val commit = remember { SnglCommit() }
    SideEffect {
        commit.onCommit = onCommit
        commit.onSubmit = onSubmit
    }
    OutlinedTextField(
        value = value,
        onValueChange = {
            commit.edited = true
            onValueChange(it)
        },
        readOnly = readOnly,
        enabled = enabled,
        singleLine = commitsOnDone,
        minLines = minLines,
        // Shown in the empty field alone: a floating label would stay above
        // the field as a caption, and an example is no name for what was typed.
        placeholder = if (placeholder.isEmpty()) null else ({ Text(placeholder) }),
        keyboardOptions = keyboardOptions,
        visualTransformation = visualTransformation,
        // A one-line field takes a hardware Enter as its action, whichever
        // it is. A non-null action replaces the default, which hides the keyboard.
        keyboardActions = if (!commitsOnDone) KeyboardActions.Default else KeyboardActions(onAny = {
            commit.fire()
            commit.onSubmit()
            defaultKeyboardAction(keyboardOptions.imeAction)
        }),
        modifier = modifier.then(SnglCommitOnBlur(commit)),
    )
}

private class SnglCommit {
    var edited = false
    var onCommit: () -> Unit = {}
    var onSubmit: () -> Unit = {}

    fun fire() {
        if (edited) {
            edited = false
            onCommit()
        }
    }
}

private data class SnglCommitOnBlur(val commit: SnglCommit) : ModifierNodeElement<SnglCommitOnBlurNode>() {
    override fun create() = SnglCommitOnBlurNode(commit)

    override fun update(node: SnglCommitOnBlurNode) {
        node.commit = commit
    }
}

// A field removed while focused loses its focus while this node is still
// attached, so the commit waits for the main looper and asks again: a removed
// field commits nothing, as html's removed input fires no change.
private class SnglCommitOnBlurNode(var commit: SnglCommit) : Modifier.Node(), FocusEventModifierNode {
    override fun onFocusEvent(focusState: FocusState) {
        if (!focusState.isFocused && isAttached) {
            Handler(Looper.getMainLooper()).post { if (isAttached) commit.fire() }
        }
    }
}
