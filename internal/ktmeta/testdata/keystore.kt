package us.x.native

import android.content.Context

/** Keystore-backed store. */
object KeystoreStore : go.auth.Store {
    fun install(context: Context) { go.auth.Auth.install(this) }
    fun count(xs: List<String>, n: Int = 2): Long = xs.size.toLong() + n
    override fun load(): String = ""
    override fun save(c: String) {}
}

class Widget(val name: String) {
    suspend fun fetch(): String? = null
}

fun topLevel(a: Double): Boolean = a > 0
