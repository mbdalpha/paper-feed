package dev.paperfeed.app

import android.app.Instrumentation
import android.content.Intent
import android.graphics.Bitmap
import androidx.compose.ui.graphics.asAndroidBitmap
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import androidx.compose.ui.test.SemanticsMatcher
import androidx.compose.ui.test.SemanticsNodeInteraction
import androidx.compose.ui.test.captureToImage
import androidx.compose.ui.test.hasSetTextAction
import androidx.compose.ui.test.hasText
import androidx.compose.ui.test.isDisplayed
import androidx.compose.ui.test.junit4.v2.createAndroidComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onFirst
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performClick
import androidx.compose.ui.test.performTextInput
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.test.click
import androidx.compose.ui.geometry.Offset
import androidx.test.platform.app.InstrumentationRegistry
import dev.paperfeed.Catalog
import java.io.File
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assume.assumeTrue
import org.junit.Rule
import org.junit.Test

/**
 * The whole app against a real catalog server: set the server in Settings, pick every topic,
 * read the feed, and open an arXiv paper in the reader. It runs only when given a server's
 * address or Tailcat pairing code, as in `am instrument -e catalogServer http://10.0.2.2:8000/
 * -e likedTitle DFly2 …`, and saves a screenshot of each step to the app's external files
 * folder. With `likedTitle`, it also checks that a paper liked before the update is still in
 * Liked.
 */
class CatalogEndToEndTest {
    @get:Rule val compose = createAndroidComposeRule<MainActivity>()

    private val args = InstrumentationRegistry.getArguments()
    private val instrumentation = InstrumentationRegistry.getInstrumentation()
    private val shots = File(instrumentation.targetContext.getExternalFilesDir(null), "screens").apply { mkdirs() }
    private val store = runBlocking { (instrumentation.targetContext.applicationContext as PaperFeedApp).store() }

    private fun shot(name: String) {
        compose.waitForIdle()
        File(shots, "$name.png").outputStream().use { compose.onRoot().captureToImage().asAndroidBitmap().compress(Bitmap.CompressFormat.PNG, 100, it) }
    }

    private fun waitFor(text: String, substring: Boolean = false, millis: Long = 30_000) =
        compose.waitUntil(millis) { compose.onAllNodesWithText(text, substring = substring).fetchSemanticsNodes().isNotEmpty() }

    private fun button(text: String): SemanticsNodeInteraction = compose.onAllNodesWithText(text).onFirst()

    /** Whether a node with [text] is on screen, not only measured for a page it did not fit. */
    private fun shown(text: String) = compose.onAllNodesWithText(text).fetchSemanticsNodes().isNotEmpty() && button(text).isDisplayed()

    /** Taps the topic [name], turning the topic pages until it shows. */
    private fun pick(name: String) {
        repeat(5) { if (!shown(name)) button("Next").performClick() }
        compose.onNodeWithText(name).performClick()
    }

    @Test
    fun setUpTheServerPickEveryTopicAndRead() {
        val server = args.getString("catalogServer")
        assumeTrue("pass -e catalogServer <base URL or pairing code>", server != null)
        waitFor("Settings")
        shot("mono-1-feed-after-update")
        args.getString("likedTitle")?.let { title ->
            button("Liked").performClick()
            waitFor(title, substring = true)
            shot("mono-2-liked-after-update")
            button("Back").performClick()
        }

        button("Settings").performClick()
        compose.onNode(hasSetTextAction()).performTextInput(server!!)
        waitFor(if (Catalog.isPairingCode(server.trim())) "Pairing code, hidden" else "anyone on the network", substring = true)
        shot("mono-3-settings")
        button("Load topics").performClick()
        waitFor("AI safety")
        pick("AI safety")
        pick("ML systems")
        waitFor("2 picked", substring = true)
        shot("mono-4-topics")
        button("Save").performClick()

        compose.waitUntil(30_000) { "openalex:W4400000001" in store.library.value.papers && store.library.value.lastError == null }
        repeat(3) { if (!shown("Open page")) button("Next page").performClick() }
        waitFor("Open page")
        shot("mono-5-feed")
        val opened = mutableListOf<String>()
        val browser = object : Instrumentation.ActivityMonitor() {
            override fun onStartActivity(intent: Intent): Instrumentation.ActivityResult? {
                if (intent.action != Intent.ACTION_VIEW) return null
                opened += intent.dataString.orEmpty()
                return Instrumentation.ActivityResult(0, null)
            }
        }
        instrumentation.addMonitor(browser)
        try {
            button("Open page").performClick()
            compose.waitUntil(5_000) { opened.isNotEmpty() }
        } finally {
            instrumentation.removeMonitor(browser)
        }
        assertEquals(listOf("https://doi.org/10.1145/0000000.0000001"), opened)

        repeat(3) { if (!shown("Read")) button("Next page").performClick() }
        button("Read").performClick()
        compose.onRoot().performTouchInput { click(Offset(width * 0.5f, height * 0.05f)) }
        val pageCount = SemanticsMatcher("shows a page count") { node ->
            node.config.getOrNull(SemanticsProperties.Text).orEmpty().any { Regex("^page \\d+/\\d+$").matches(it.text) }
        }
        val rendered = SemanticsMatcher.keyIsDefined(SemanticsProperties.ContentDescription)
        compose.waitUntil(90_000) { compose.onAllNodes(pageCount).fetchSemanticsNodes().isNotEmpty() && compose.onAllNodes(rendered).fetchSemanticsNodes().isNotEmpty() }
        shot("mono-6-reader")
    }
}
