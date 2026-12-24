package us.duckfam.git.jonathan.sngl.snglcolor

import org.junit.Assert.assertEquals
import org.junit.Test

// Runs under kotlinc + JUnit4:
//   kotlinc -cp junit.jar SnglColor.kt SnglColorTest.kt -d out/
//   java -cp out:junit.jar:hamcrest.jar org.junit.runner.JUnitCore \
//        us.duckfam.git.jonathan.sngl.snglcolor.SnglColorTest
class SnglColorTest {
    @Test fun `opaque is six digits`() {
        assertEquals("#336699", Color(0x33u, 0x66u, 0x99u).hex())
    }

    @Test fun `translucent keeps its alpha`() {
        assertEquals("#33669980", Color(0x33u, 0x66u, 0x99u, 0x80u).hex())
        assertEquals("#00000000", Color(a = 0u).hex())
    }
}
