package us.duckfam.sngl.android

import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.ui.platform.LocalContext
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.LifecycleResumeEffect

/**
 * Asks for the permission [name] once where it is first shown without it, and
 * says whether it is held: at once, when the user answers, and each time the
 * app comes back, since the user may have changed it in the settings.
 */
@Composable
fun PermissionWatch(name: String, change: (Boolean) -> Unit) {
    val context = LocalContext.current
    fun held() = ContextCompat.checkSelfPermission(context, name) == PackageManager.PERMISSION_GRANTED
    val ask = rememberLauncherForActivityResult(ActivityResultContracts.RequestPermission()) { change(it) }
    LaunchedEffect(name) {
        if (!held()) ask.launch(name)
    }
    LifecycleResumeEffect(name) {
        change(held())
        onPauseOrDispose { }
    }
}
