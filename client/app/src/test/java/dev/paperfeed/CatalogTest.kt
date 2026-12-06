package dev.paperfeed

import java.io.File
import java.time.LocalDate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class CatalogTest {
    private val v1 = File(EXAMPLES, "v1")
    private val server = "https://papers.example.org/"
    private val index by lazy { Catalog.parseIndex(File(v1, "index.json").readBytes()) }

    private fun day(topic: String) = index.topics.single { it.id == topic }.days.single()

    private fun failure(block: () -> Unit): Throwable? = runCatching(block).exceptionOrNull()

    @Test
    fun `reads the example index`() {
        assertEquals("Example Paper Feed", index.name)
        assertEquals(listOf("ai-safety", "ml-systems"), index.topics.map { it.id })
        assertEquals(listOf("AI safety", "ML systems"), index.topics.map { it.name })
        assertTrue(index.topics.all { it.description.isNotBlank() })
        assertEquals(
            CatalogDay("ai-safety", LocalDate.of(2026, 11, 29), "topics/ai-safety/2026-11-29.json", 2, "032d961847e65540639e80ac197d962aedf7bffd28268fcccca487f831803ffc"),
            day("ai-safety"),
        )
    }

    @Test
    fun `every example day file matches its index entry and parses whole`() {
        val files = File(v1, "topics").walk().filter { it.isFile }.toList()
        val listed = index.topics.flatMap { it.days }

        assertEquals(listed.map { it.path }.toSet(), files.map { it.relativeTo(v1).invariantSeparatorsPath }.toSet())
        for (day in listed) {
            val parsed = Catalog.parseDayFile(File(v1, day.path).readBytes(), day, server)
            assertEquals(day.path, 2, parsed.papers.size)
            assertEquals(day.path, 0, parsed.skipped)
            assertTrue(day.path, parsed.papers.all { it.ratings.keys == setOf(day.topic) && it.ratings.getValue(day.topic).day == day.date })
        }
    }

    @Test
    fun `reads every paper field, ignores unknown ones, and keeps a missing PDF as null`() {
        val day = day("ml-systems")
        val papers = Catalog.parseDayFile(File(v1, day.path).readBytes(), day, server).papers.associateBy { it.id }

        val journal = papers.getValue("openalex:W4400000001")
        assertEquals("openalex", journal.source)
        assertEquals("https://doi.org/10.1145/0000000.0000001", journal.url)
        assertNull(journal.pdfUrl)
        assertEquals(emptyList<String>(), journal.authors)
        assertEquals("", journal.abstract)
        assertEquals(Rating(5, listOf("scheduling", "llm serving"), "A solid systems study, though the gains are incremental.", day.date), journal.ratings["ml-systems"])

        val dfly = papers.getValue("arxiv:2611.34776")
        assertEquals("https://arxiv.org/pdf/2611.34776", dfly.pdfUrl)
        assertEquals(LocalDate.of(2026, 11, 25), dfly.published)
        assertEquals(listOf("Hong Liu", "Rui Cen", "Junhan Shi", "Jianchen Zhu"), dfly.authors)
        assertEquals(listOf("cs.CL", "cs.LG"), dfly.categories)
        assertEquals(9, dfly.importance)
    }

    @Test
    fun `rejects an index or a day file of another schema`() {
        val day = day("ai-safety")
        val schema2 = """{"schema": 2, "topic": "ai-safety", "date": "2026-11-29", "papers": []}""".toByteArray()

        val index = failure { Catalog.parseIndex("""{"schema": 2, "topics": "renamed"}""".toByteArray()) }
        val noSchema = failure { Catalog.parseIndex("""{"topics": []}""".toByteArray()) }
        val dayFile = failure { Catalog.parseDayFile(schema2, day.copy(sha256 = Catalog.sha256(schema2)), server) }

        assertTrue("$index", index is CatalogException && "schema 2" in index.message!! && "Update Paper Feed" in index.message!!)
        assertTrue("$noSchema", noSchema is CatalogException)
        assertTrue("$dayFile", dayFile is CatalogException && "schema 2" in dayFile.message!!)
    }

    @Test
    fun `rejects a day file whose bytes do not match the index hash`() {
        val day = day("ai-safety")
        val bytes = File(v1, day.path).readBytes()
        val tampered = bytes.decodeToString().replace("\"importance\": 8", "\"importance\": 10").toByteArray()

        val thrown = failure { Catalog.parseDayFile(tampered, day, server) }

        assertTrue("$thrown", thrown is ChecksumException)
        assertEquals(2, Catalog.parseDayFile(bytes, day, server).papers.size)
    }

    @Test
    fun `rejects a day file that holds another topic than the index says`() {
        val listed = day("ai-safety")
        val bytes = File(v1, listed.path).readBytes()

        val thrown = failure { Catalog.parseDayFile(bytes, listed.copy(topic = "ml-systems"), server) }

        assertTrue("$thrown", thrown is CatalogException)
    }

    @Test
    fun `rejects a day file whose list of papers is shorter or longer than the index's count, skipped papers included`() {
        val day = day("ai-safety")
        val paper = """{"id": "arxiv:1", "source": "arxiv", "title": "T", "url": "https://arxiv.org/abs/1", "importance": 5}"""
        fun parse(vararg papers: String): Result<DayFile> {
            val bytes = """{"schema": 1, "topic": "ai-safety", "date": "2026-11-29", "papers": [${papers.joinToString(",")}]}""".toByteArray()
            return runCatching { Catalog.parseDayFile(bytes, day.copy(sha256 = Catalog.sha256(bytes)), server) }
        }

        val short = parse(paper)
        val long = parse(paper, paper.replace(":1", ":2"), paper.replace(":1", ":3"))
        val oneSkipped = parse(paper, """{"id": "arxiv:2"}""")

        assertEquals(2, day.count)
        assertTrue("$short", short.exceptionOrNull() is CatalogException)
        assertTrue("$long", long.exceptionOrNull() is CatalogException)
        assertEquals(1, oneSkipped.getOrThrow().skipped)
        assertEquals(listOf("arxiv:1"), oneSkipped.getOrThrow().papers.map { it.id })
    }

    @Test
    fun `fails a whole index when its topic list, a topic or a day entry breaks the contract`() {
        val sha = "a".repeat(64)
        fun day(date: String = "2026-11-29", path: String = "topics/ok/$date.json", sha256: String = sha, count: String? = "1") =
            """{"date": "$date", "path": "$path", ${count?.let { "\"count\": $it, " }.orEmpty()}"sha256": "$sha256"}"""
        fun topic(vararg days: String, id: String = "ok") = """{"id": "$id", "name": "OK", "days": [${days.joinToString(",")}]}"""
        fun index(vararg topics: String) = """{"schema": 1, "topics": [${topics.joinToString(",")}]}"""
        val broken = listOf(
            """{"schema": 1}""",
            """{"schema": 1, "topics": {"ok": []}}""",
            """{"schema": "1", "topics": []}""",
            """{"schema": 1.5, "topics": []}""",
            index("""{"id": "ok"}"""),
            index("""{"id": "ok", "days": {}}"""),
            index("""{"days": []}"""),
            index(topic(id = "Bad Topic")),
            index(topic(day()), "\"ml-systems\""),
            index(topic(day(), "\"2026-11-28\"")),
            index(topic(day(sha256 = sha.uppercase()))),
            index(topic(day(sha256 = "short"))),
            index(topic(day(date = "someday"))),
            index(topic(day(path = "../secret.json"))),
            index(topic(day(path = "topics/ok/2026-11-29.json?id=me"))),
            index(topic(day(path = "topics/other/2026-11-29.json"))),
            index(topic(day(path = "topics/ok/2026-11-28.json"))),
            index(topic(day(path = "/topics/ok/2026-11-29.json"))),
            index(topic(day(path = "topics/ok/./2026-11-29.json"))),
            index(topic(day(count = null))),
            index(topic(day(count = "\"1\""))),
            index(topic(day(count = "-1"))),
            index(topic(day(count = "1.5"))),
            index(topic(day(count = "null"))),
            index(topic(day(), day())),
            index(topic(day(), day(date = "2026-11-28"), day(sha256 = "b".repeat(64)))),
            index(topic(day()), topic(day())),
            index(topic(), topic(day())),
        )

        val accepted = broken.filter { text -> failure { Catalog.parseIndex(text.toByteArray()) } !is CatalogException }

        assertEquals(emptyList<String>(), accepted)
        assertEquals(
            listOf(CatalogDay("ok", LocalDate.of(2026, 11, 29), "topics/ok/2026-11-29.json", 0, sha)),
            Catalog.parseIndex(index(topic(day(count = "0"))).toByteArray()).topics.single().days,
        )
        assertEquals(emptyList<CatalogTopic>(), Catalog.parseIndex(index().toByteArray()).topics)
    }

    @Test
    fun `fails a day file that does not list its papers`() {
        val day = day("ai-safety")
        val broken = listOf("", """, "papers": {}""", """, "papers": null""").map { papers ->
            """{"schema": 1, "topic": "ai-safety", "date": "2026-11-29"$papers}""".toByteArray()
        }

        val thrown = broken.map { bytes -> failure { Catalog.parseDayFile(bytes, day.copy(sha256 = Catalog.sha256(bytes)), server) } }

        assertTrue("$thrown", thrown.all { it is CatalogException && it.message == "it has no list of papers" })
    }

    @Test
    fun `skips only the papers that break the contract`() {
        val index = Catalog.parseIndex(
            """{"schema": 1, "topics": [{"id": "ok", "days": [{"date": "2026-11-29", "path": "topics/ok/2026-11-29.json", "count": 5, "sha256": "${"a".repeat(64)}"}]}]}""".toByteArray(),
        )
        val day = index.topics.single().days.single()
        val entry = """"source": "arxiv", "title": "T", "url": "https://arxiv.org/abs/1", "published": "2026-11-25""""
        val bytes = """
            {"schema": 1, "topic": "ok", "date": "2026-11-29", "papers": [
              {"id": "arxiv:1", $entry, "importance": 7, "tags": [" Kv Cache ", "", "a", "b", "c", "d", "e", "f", "g", "h"], "pdfUrl": "file:///etc/passwd"},
              {"id": "arxiv:2", $entry, "importance": 11},
              {"id": "no-source-prefix", $entry, "importance": 5},
              {"id": "arxiv:3", "title": "No URL", "importance": 5},
              {"id": "arxiv:4", $entry, "importance": "high"}
            ]}
        """.trimIndent().toByteArray()

        val file = Catalog.parseDayFile(bytes, day.copy(sha256 = Catalog.sha256(bytes)), server)

        assertEquals("ok", index.topics.single().name)
        assertEquals(listOf("arxiv:1"), file.papers.map { it.id })
        assertEquals(4, file.skipped)
        val paper = file.papers.single()
        assertNull(paper.pdfUrl)
        assertEquals(listOf("kv cache", "a", "b", "c", "d", "e", "f", "g"), paper.ratings.getValue("ok").tags)
    }

    @Test
    fun `reads a typed server address as its base URL`() {
        assertEquals("https://papers.example.org/", Catalog.serverUrl(" papers.example.org "))
        assertEquals("http://10.0.2.2:8080/", Catalog.serverUrl("http://10.0.2.2:8080"))
        assertEquals("https://example.org/feed/", Catalog.serverUrl("https://example.org/feed/v1/index.json"))
        assertEquals("https://example.org/v1/index.json", Catalog.indexUrl(Catalog.serverUrl("HTTPS://example.org/")!!))
        assertNull(Catalog.serverUrl(""))
        assertNull(Catalog.serverUrl("ftp://example.org/"))
        assertNull(Catalog.serverUrl("https://example.org/?user=me"))
        assertNull(Catalog.serverUrl("https://me:secret@example.org/"))
    }

    @Test
    fun `keeps a pasted pairing code exactly, and reads anything else as a web address`() {
        val code = "tc" + "Kq7_x-Zb".repeat(16)

        assertEquals(code, Catalog.server(" $code\n"))
        assertEquals("https://papers.example.org/", Catalog.server(" papers.example.org "))
        assertEquals("https://tcexample.org/", Catalog.server("tcexample.org"))
        assertNull(Catalog.server("$code!"))
    }

    @Test
    fun `strips only a trailing v1 folder or index from a server address, and checks its port`() {
        val read = mapOf(
            "https://example.org/v1/" to "https://example.org/",
            "https://example.org/v1" to "https://example.org/",
            "https://example.org/feed/v1/" to "https://example.org/feed/",
            "https://example.org/feed/v1" to "https://example.org/feed/",
            "https://example.org/feed/v1//" to "https://example.org/feed/",
            "https://example.org/feed/v1/index.json/" to "https://example.org/feed/",
            "https://example.org/feed//" to "https://example.org/feed/",
            "https://example.org//" to "https://example.org/",
            "https://example.org/feed//v1" to "https://example.org/feed/",
            "https://example.org/v1//index.json" to "https://example.org/",
            "https://example.org//feed///v1//index.json" to "https://example.org/feed/",
            "https://example.org/a//b/" to "https://example.org/a/b/",
            "https://example.org/feedv1" to "https://example.org/feedv1/",
            "https://example.org/papers/v1-archive/" to "https://example.org/papers/v1-archive/",
            "https://example.org/papers/v1-archive/v1/index.json" to "https://example.org/papers/v1-archive/",
            "https://example.org/catalogindex.json" to "https://example.org/catalogindex.json/",
            "https://example.org/feed/index.json" to "https://example.org/feed/index.json/",
            "https://Example.ORG:8443/feed" to "https://example.org:8443/feed/",
            "https://example.org:/feed/" to "https://example.org/feed/",
            "https://example.org:65535/" to "https://example.org:65535/",
            "https://example.org:0/" to null,
            "https://example.org:65536/" to null,
            "https://example.org:99999/" to null,
            "mailto:me@example.org" to null,
        )

        assertEquals(read, read.mapValues { (typed, _) -> Catalog.serverUrl(typed) })
    }
}
