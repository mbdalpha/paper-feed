package dev.paperfeed.app

import android.graphics.Paint
import android.graphics.pdf.PdfDocument
import android.view.KeyEvent
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.width
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.click
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.onRoot
import androidx.compose.ui.test.performTouchInput
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.dp
import androidx.test.platform.app.InstrumentationRegistry
import dev.paperfeed.Paper
import dev.paperfeed.PaperState
import dev.paperfeed.PdfCache
import java.io.File
import java.time.LocalDate
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CompletableDeferred
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test

class ReaderScreenTest {
    @get:Rule val compose = createComposeRule()

    private val paper = Paper(
        id = "arxiv:2611.00001", source = "arxiv", title = "A paper", abstract = "", authors = listOf("Ada"), categories = listOf("cs.LG"),
        published = LocalDate.of(2026, 11, 27), url = "https://arxiv.org/abs/2611.00001", pdfUrl = "https://arxiv.org/pdf/2611.00001",
    )

    private fun writePdf(target: File, pages: Int) {
        val document = PdfDocument()
        repeat(pages) { index ->
            val page = document.startPage(PdfDocument.PageInfo.Builder(612, 792, index + 1).create())
            page.canvas.drawText("Page ${index + 1}", 100f, 100f, Paint().apply { textSize = 40f })
            document.finishPage(page)
        }
        target.outputStream().use { document.writeTo(it) }
        document.close()
    }

    private fun keyPress(keys: PageKeys, keyCode: Int): List<Boolean> {
        var handled = emptyList<Boolean>()
        compose.runOnUiThread { handled = listOf(keys.down(keyCode, repeatCount = 0), keys.up(keyCode)) }
        return handled
    }

    private fun tapRightThird() = compose.onRoot().performTouchInput { click(Offset(width * 0.9f, height * 0.5f)) }

    private fun cache(name: String, download: suspend (File) -> Unit): PdfCache {
        val dir = File(InstrumentationRegistry.getInstrumentation().targetContext.cacheDir, name).apply { deleteRecursively() }
        return PdfCache(dir, download = { _, target -> download(target) })
    }

    private fun showReader(pdfs: PdfCache, keys: PageKeys = PageKeys(), onPageViewed: (Int) -> Unit = {}) {
        compose.setContent {
            ReaderScreen(
                paper = paper, pdfUrl = paper.pdfUrl!!, state = PaperState(), pdfs = pdfs, cropPages = true, userError = null, pageKeys = keys,
                onOpened = {}, onPageViewed = { index, _ -> onPageViewed(index) }, onLike = {}, onToggleCrop = {},
                onDismissError = {}, onBack = {},
            )
        }
        compose.waitForIdle()
    }

    /** A valid PDF whose page tree is empty. */
    private fun writePdfWithNoPages(target: File) {
        val text = StringBuilder("%PDF-1.4\n")
        val objects = listOf("<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [] /Count 0 >>")
        val offsets = objects.mapIndexed { index, body -> text.length.also { text.append("${index + 1} 0 obj\n$body\nendobj\n") } }
        val xref = text.length
        text.append("xref\n0 ${objects.size + 1}\n0000000000 65535 f \n")
        offsets.forEach { text.append("%010d 00000 n \n".format(it)) }
        text.append("trailer\n<< /Size ${objects.size + 1} /Root 1 0 R >>\nstartxref\n$xref\n%%EOF\n")
        target.writeText(text.toString(), Charsets.US_ASCII)
    }

    @Test
    fun keysAndTapsThatStartedWaitingDuringTheDownloadTurnPagesOnceTheDocumentOpens() {
        val downloaded = CompletableDeferred<Unit>()
        val pdfs = cache("reader-test") { target -> downloaded.await(); writePdf(target, pages = 3) }
        val keys = PageKeys()
        val viewed = CopyOnWriteArrayList<Int>()
        showReader(pdfs, keys) { viewed += it }

        val whileLoading = keyPress(keys, KeyEvent.KEYCODE_VOLUME_DOWN)
        tapRightThird()
        downloaded.complete(Unit)
        compose.waitUntil(10_000) { viewed.isNotEmpty() }
        val afterLoad = keyPress(keys, KeyEvent.KEYCODE_VOLUME_DOWN)
        compose.waitUntil(10_000) { 1 in viewed }
        tapRightThird()
        compose.waitUntil(10_000) { 2 in viewed }

        assertEquals(listOf(false, false), whileLoading)
        assertEquals(listOf(true, true), afterLoad)
        assertEquals(listOf(0, 1, 2), viewed)
    }

    @Test
    fun aPdfWithNoPagesShowsAnErrorAndLeavesPageKeysAndTapsAlone() {
        val pdfs = cache("reader-empty-test") { writePdfWithNoPages(it) }
        val keys = PageKeys()
        showReader(pdfs, keys)

        compose.waitUntil(10_000) { compose.onAllNodesWithText("no pages", substring = true).fetchSemanticsNodes().isNotEmpty() }
        tapRightThird()
        val press = keyPress(keys, KeyEvent.KEYCODE_VOLUME_DOWN)

        compose.onNodeWithText("Could not open the PDF: it has no pages.").assertIsDisplayed()
        assertEquals(listOf(false, false), press)
        assertFalse(pdfs.file(paper.id).exists())
    }

    @Test
    fun theReaderBarWrapsInsteadOfCuttingOffALabelOnANarrowPhone() {
        val pdfs = cache("reader-bar-test") { target -> writePdf(target, pages = 1) }
        compose.setContent {
            Box(Modifier.width(320.dp)) {
                ReaderScreen(
                    paper = paper, pdfUrl = paper.pdfUrl!!, state = PaperState(liked = true), pdfs = pdfs, cropPages = true, userError = null,
                    pageKeys = PageKeys(), onOpened = {}, onPageViewed = { _, _ -> }, onLike = {}, onToggleCrop = {},
                    onDismissError = {}, onBack = {},
                )
            }
        }
        compose.onRoot().performTouchInput { click(Offset(width * 0.5f, height * 0.05f)) }

        val labels = listOf("Back", "Liked", "Crop", "Open in…").map { compose.onNodeWithText(it, useUnmergedTree = true).assertIsDisplayed().fetchSemanticsNode() }
        val cut = labels.filter { label ->
            val layouts = mutableListOf<TextLayoutResult>()
            label.config[SemanticsActions.GetTextLayoutResult].action!!.invoke(layouts)
            layouts.single().isLineEllipsized(0)
        }
        val rows = labels.map { it.boundsInRoot.top }.distinct()

        assertEquals(emptyList<String>(), cut.map { it.config[SemanticsProperties.Text].single().text })
        assertTrue("the buttons sit on one row: $rows", rows.size > 1)
    }
}
