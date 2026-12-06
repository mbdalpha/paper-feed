package dev.paperfeed

import org.junit.Assert.assertEquals
import org.junit.Test

class BuildConfigTest {
    /** Anyone with the APK can read BuildConfig, so an API key compiled into it is public. */
    @Test
    fun `the build config holds only the build's identity, never a key`() {
        assertEquals(
            setOf("APPLICATION_ID", "BUILD_TYPE", "DEBUG", "VERSION_CODE", "VERSION_NAME"),
            BuildConfig::class.java.declaredFields.map { it.name }.toSet(),
        )
    }
}
