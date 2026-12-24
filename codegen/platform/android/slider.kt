package PACKAGE

import androidx.compose.material3.Slider
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.semantics.contentDescription
import androidx.compose.ui.semantics.semantics
import kotlin.math.roundToInt

// SnglSlider is sngl:ui's slider: Material's Slider over min..max, in steps of
// `step` where it is above zero. `value` is the program's and one-way, so the
// position the user is choosing is held here: while they drag, the thumb
// follows the finger whatever `value` does, and once they let go it stays
// where they left it until `value` changes from what it was then. onCommit is
// handed the value chosen as the drag ends, or as a key or an accessibility
// action sets one, which Material reports the same way.
@Composable
fun SnglSlider(
    value: Double,
    min: Double,
    max: Double,
    step: Double,
    label: String,
    enabled: Boolean,
    modifier: Modifier = Modifier,
    onCommit: (Double) -> Unit,
) {
    var held by remember { mutableStateOf<Float?>(null) }
    var dragging by remember { mutableStateOf(false) }
    var leftAt by remember { mutableStateOf(value) }
    val top = if (max > min) max else min
    val shown = held?.takeIf { dragging || value == leftAt } ?: value.toFloat()
    // Material counts the stops between the ends, not the steps.
    val steps = if (step > 0 && top > min) (((top - min) / step).roundToInt() - 1).coerceAtLeast(0) else 0
    Slider(
        value = shown.coerceIn(min.toFloat(), top.toFloat()),
        onValueChange = {
            held = it
            dragging = true
        },
        onValueChangeFinished = {
            dragging = false
            leftAt = value
            held?.let { onCommit(it.toDouble()) }
        },
        valueRange = min.toFloat()..top.toFloat(),
        steps = steps,
        enabled = enabled,
        modifier = if (label.isEmpty()) modifier else modifier.semantics { contentDescription = label },
    )
}
