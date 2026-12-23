package us.duckfam.sngl.android

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import androidx.core.content.ContextCompat

/** A receiver of [action] registered while the app runs, until [stopListening]. */
fun listen(context: Context, action: String, exported: Boolean, receive: (Intent) -> Unit): BroadcastReceiver {
    val receiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) = receive(intent)
    }
    val flag = if (exported) ContextCompat.RECEIVER_EXPORTED else ContextCompat.RECEIVER_NOT_EXPORTED
    ContextCompat.registerReceiver(context.applicationContext, receiver, IntentFilter(action), flag)
    return receiver
}

fun stopListening(receiver: BroadcastReceiver, context: Context) {
    context.applicationContext.unregisterReceiver(receiver)
}
