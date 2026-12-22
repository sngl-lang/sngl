package PACKAGE

import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.ui.res.stringResource
import kotlinx.coroutines.CompletableDeferred

// SnglConfirm is what sngl:dialog's Alert.confirm asks in: the questions
// waiting for the user, the first of them drawn over whichever screen shows.
// A tap outside the dialog and the system back cancel, as Cancel does.
object SnglConfirm {
    private class Question(val message: String) {
        val answer = CompletableDeferred<Boolean>()
    }

    private val open = mutableStateListOf<Question>()

    suspend fun ask(message: String): Boolean {
        val q = Question(message)
        open.add(q)
        try {
            return q.answer.await()
        } finally {
            open.remove(q)
        }
    }

    @Composable
    fun Dialog() {
        val q = open.firstOrNull() ?: return
        AlertDialog(
            onDismissRequest = { q.answer.complete(false) },
            confirmButton = {
                TextButton(onClick = { q.answer.complete(true) }) { Text(stringResource(android.R.string.ok)) }
            },
            dismissButton = {
                TextButton(onClick = { q.answer.complete(false) }) { Text(stringResource(android.R.string.cancel)) }
            },
            text = { Text(q.message) },
        )
    }
}
