package dev.paperfeed

import java.io.File
import java.io.IOException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class PdfCacheTest {
    @get:Rule val folder = TemporaryFolder()

    private val dir by lazy { File(folder.root, "pdfs") }

    private fun names() = dir.list().orEmpty().toSet()

    private val URL = "https://example.org/paper.pdf"

    private fun cache(maxFiles: Int = 40, maxBytes: Long = 1L shl 30, now: () -> Long) =
        PdfCache(dir, maxFiles = maxFiles, maxBytes = maxBytes, now = now, download = { _, target -> target.writeText("%PDF") })

    @Test
    fun `concurrent opens of one paper download it once from its PDF URL`() = runTest {
        val downloads = mutableListOf<String>()
        val cache = PdfCache(dir, download = { url, target -> downloads += url; delay(1_000); target.writeText("%PDF") })

        val leases = listOf(async { cache.open("arxiv:2611.00001", URL) }, async { cache.open("arxiv:2611.00001", URL) }).map { it.await() }

        assertEquals(listOf(URL), downloads)
        assertEquals(setOf("arxiv_2611.00001.pdf"), names())
        assertTrue(leases.all { it.file.readText() == "%PDF" })
    }

    @Test
    fun `a failed or cancelled download leaves no file behind`() = runTest {
        val failing = PdfCache(dir, download = { _, target -> target.writeText("%PD"); throw IOException("reset") })
        assertTrue(runCatching { failing.open("2611.00001", URL) }.exceptionOrNull() is IOException)

        val started = CompletableDeferred<Unit>()
        val hanging = PdfCache(dir, download = { _, target -> target.writeText("%P"); started.complete(Unit); awaitCancellation() })
        val job = launch { hanging.open("2611.00002", URL) }
        started.await()
        job.cancel()
        job.join()

        assertEquals(emptySet<String>(), names())
    }

    @Test
    fun `deletes the temp files a killed download left behind when it starts`() {
        dir.mkdirs()
        File(dir, "2611.00001.pdf.123.part").writeText("%P")
        File(dir, "2611.00002.pdf").writeText("%PDF")

        PdfCache(dir)

        assertEquals(setOf("2611.00002.pdf"), names())
    }

    @Test
    fun `keeps only the most recently opened PDFs`() = runTest {
        var clock = 0L
        val cache = cache(maxFiles = 2, now = { clock += 1_000; clock })

        listOf("a", "b", "a", "c").forEach { cache.open(it, URL).close() }

        assertEquals(setOf("a.pdf", "c.pdf"), names())
    }

    @Test
    fun `never deletes an open PDF, and drops it once it closes if it is past the limit`() = runTest {
        var clock = 0L
        val cache = cache(maxFiles = 1, now = { clock += 1_000; clock })

        val reading = cache.open("a", URL)
        cache.open("b", URL).close()
        cache.open("c", URL).close()
        assertEquals(setOf("a.pdf", "c.pdf"), names())

        reading.close()
        assertEquals(setOf("c.pdf"), names())
    }

    @Test
    fun `never deletes the PDF being opened, even when every file has the same time`() = runTest {
        val cache = cache(maxFiles = 1, now = { 0L })

        val present = ('a'..'f').map { id -> cache.open("$id", URL).use { it.file.exists() } }

        assertEquals(List(6) { true }, present)
    }

    @Test
    fun `a PDF bigger than the whole cache is kept while open and dropped when it closes`() = runTest {
        val cache = cache(maxBytes = 2, now = { 0L })

        val lease = cache.open("huge", URL)
        assertEquals(setOf("huge.pdf"), names())
        lease.close()

        assertEquals(emptySet<String>(), names())
    }
}
