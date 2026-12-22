// Kotlin runtime for SNGL's built-in `color`, the counterpart of
// pkg/go/snglcolor.

package us.duckfam.git.jonathan.sngl.snglcolor

// Color's channels are the UByte its uint8 fields are, so the standard
// library's arithmetic on them wraps as it does everywhere else.
data class Color(
    var r: UByte = 0u,
    var g: UByte = 0u,
    var b: UByte = 0u,
    var a: UByte = 255u
) {
    // hex is SNGL's color.hex: `#rrggbb`, or `#rrggbbaa` when it is not opaque.
    fun hex(): String {
        val opaque = String.format("#%02x%02x%02x", r.toInt(), g.toInt(), b.toInt())
        return if (a == 255.toUByte()) opaque else opaque + String.format("%02x", a.toInt())
    }
}
