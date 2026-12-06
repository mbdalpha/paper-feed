package dev.paperfeed

import java.io.File
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** The contract's shared corpus, which the server's validator reads too. */
class ConformanceTest {
    private val corpus = File(EXAMPLES, "conformance")

    @Test
    fun `the parser reads every conformance case as the corpus says the client must`() {
        val cases = Json.parseToJsonElement(File(corpus, "cases.json").readText()).jsonObject
        val expected = cases.mapValues { (_, case) -> case.jsonObject.getValue("client").jsonPrimitive.content }
        assertTrue("cases.json lists no cases", expected.isNotEmpty())

        assertEquals(expected, cases.keys.associateWith { read(File(File(corpus, it), "v1")) })
    }

    /** "accept", "skip <n>" when the client drops n papers it cannot use, or "reject". */
    private fun read(v1: File): String =
        try {
            val days = Catalog.parseIndex(File(v1, "index.json").readBytes()).topics.flatMap { it.days }
            val skipped = days.sumOf { Catalog.parseDayFile(File(v1, it.path).readBytes(), it, "https://papers.example.org/").skipped }
            if (skipped == 0) "accept" else "skip $skipped"
        } catch (e: CatalogException) {
            "reject"
        } catch (e: ChecksumException) {
            "reject"
        }
}
