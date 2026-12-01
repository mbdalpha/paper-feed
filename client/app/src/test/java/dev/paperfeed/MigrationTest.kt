package dev.paperfeed

import java.io.File
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.double
import kotlinx.serialization.json.int
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

/**
 * Updating in place over v7. The fixture is the user.json and part of the library.json that the
 * released app saved on a test device, with a like, five opened papers and a feed page.
 */
class MigrationTest {
    @get:Rule val folder = TemporaryFolder()

    private val oldUser = fixture("user.json")
    private val oldLibrary = fixture("library.json")
    private val liked = "arxiv:2611.34776"

    private fun text(name: String) = MigrationTest::class.java.getResource("/v7/$name")!!.readText()

    private fun fixture(name: String): JsonObject = Json.parseToJsonElement(text(name)).jsonObject

    /** The app's files folder as v7 left it, with the liked paper's PDF cached. */
    private fun v7Files(): File = File(folder.root, "files").apply {
        mkdirs()
        listOf("user.json", "library.json").forEach { File(this, it).writeText(text(it)) }
        File(this, "pdfs").mkdirs()
        File(this, "pdfs/2611.34776.pdf").writeText("%PDF liked")
    }

    @Test
    fun `keeps every like, read page, seen count and page card under the paper's arxiv ID`() {
        val user = Store(v7Files()).user.value

        val oldStates = oldUser.getValue("papers").jsonObject
        assertEquals(oldStates.keys.map { "arxiv:$it" }.toSet(), user.papers.keys)
        assertTrue(user.of(liked).liked)
        assertEquals(setOf(0, 1, 2), user.of(liked).pagesRead)
        assertEquals(4, user.of("arxiv:2611.32634").lastPage)
        val oldSeen = oldUser.getValue("profile").jsonObject.getValue("seenCount").jsonObject
        assertEquals(oldSeen.entries.associate { "arxiv:${it.key}" to it.value.jsonPrimitive.int }, user.profile.seenCount)
        assertEquals(listOf("arxiv:2611.32634", "arxiv:2611.30205"), user.page.ids)
        assertEquals(user.page.ids.toSet(), user.page.touched)
        assertEquals(4, user.profile.postsSinceLastLike)
    }

    @Test
    fun `keeps the tag, category and author weights and drops the old topic weights`() {
        val weights = Store(v7Files()).user.value.profile.weights

        val old = oldUser.getValue("profile").jsonObject.getValue("weights").jsonObject.mapValues { it.value.jsonPrimitive.double }
        assertEquals(old.filterKeys { !it.startsWith("topic:") }, weights)
        assertEquals(361.0, weights["tag:speculative decoding"])
        assertEquals(446.0, weights["cat:cs.CL"])
        assertEquals(171.0, weights["author:Hong Liu"])
        assertTrue(old.keys.any { it.startsWith("topic:") })
    }

    @Test
    fun `keeps every library paper, so a liked paper still shows and opens its arXiv PDF`() {
        val store = Store(v7Files())
        val papers = store.library.value.papers
        val user = store.user.value

        assertEquals(oldLibrary.getValue("papers").jsonObject.keys.map { "arxiv:$it" }.toSet(), papers.keys)
        assertEquals(listOf(liked), papers.values.filter { user.of(it.id).liked }.map { it.id })
        val paper = papers.getValue(liked)
        assertEquals("arxiv", paper.source)
        assertEquals("https://arxiv.org/abs/2611.34776", paper.url)
        assertEquals("https://arxiv.org/pdf/2611.34776", paper.pdfUrl)
        val oldRating = oldLibrary.getValue("papers").jsonObject.getValue("2611.34776").jsonObject.getValue("rating").jsonObject
        assertEquals(setOf("inference"), paper.ratings.keys)
        assertEquals(oldRating.getValue("importance").jsonPrimitive.int, paper.importance)
        assertEquals("%PDF liked", store.pdfs.file(liked).readText())
        assertEquals(oldLibrary.getValue("lastRefreshMillis").jsonPrimitive.content.toLong(), store.library.value.lastRefreshMillis)
    }

    @Test
    fun `a PDF cached under an old-style arXiv ID opens under its arxiv ID`() {
        val dir = v7Files()
        val oldStyle = "hep-th/9901001"
        val papers = oldLibrary.getValue("papers").jsonObject
        val paper = JsonObject(papers.getValue("2611.34776").jsonObject + ("id" to JsonPrimitive(oldStyle)))
        File(dir, "library.json").writeText(JsonObject(oldLibrary + ("papers" to JsonObject(papers + (oldStyle to paper)))).toString())
        File(dir, "pdfs/hep-th_9901001.pdf").writeText("%PDF old style")

        val store = Store(dir)

        assertEquals("https://arxiv.org/pdf/hep-th/9901001", store.library.value.papers.getValue("arxiv:$oldStyle").pdfUrl)
        assertEquals("%PDF old style", store.pdfs.file("arxiv:$oldStyle").readText())
        assertEquals(setOf("arxiv_2611.34776.pdf", "arxiv_hep-th_9901001.pdf"), File(dir, "pdfs").list()!!.toSet())
    }

    @Test
    fun `a cached PDF that cannot be renamed keeps its old name, and a later start moves it`() {
        val dir = v7Files()
        val blocked = File(dir, "pdfs/arxiv_2611.34776.pdf").apply { mkdirs() }

        Store(dir)
        val kept = File(dir, "pdfs/2611.34776.pdf").readText()
        blocked.delete()
        val store = Store(dir)

        assertEquals("%PDF liked", kept)
        assertEquals("%PDF liked", store.pdfs.file(liked).readText())
    }

    @Test
    fun `migrating again, before or after the first save, changes nothing`() {
        val dir = v7Files()
        val first = Store(dir)
        val user = first.user.value
        val library = first.library.value

        val reloaded = Store(dir)
        first.updateUser { it }
        first.updateLibrary { it }
        val saved = Store(dir)

        assertEquals(user, reloaded.user.value)
        assertEquals(library, reloaded.library.value)
        assertEquals(user, saved.user.value)
        assertEquals(library, saved.library.value)
        listOf("user.json" to Migration::user, "library.json" to Migration::library).forEach { (name, migrate) ->
            val written = Json.parseToJsonElement(File(dir, name).readText())
            assertEquals(name, written, migrate(written))
        }
        assertEquals(setOf("arxiv_2611.34776.pdf"), File(dir, "pdfs").list()!!.toSet())
    }

    @Test
    fun `the first refresh keeps the liked and opened papers, drops the rest, and rates the liked one from the catalog`() = runTest {
        val base = "https://catalog.test/"
        val files = exampleFiles(base)
        val store = Store(v7Files())
        store.updateUser { it.copy(subscription = Subscription(base, setOf("ai-safety", "ml-systems"))) }

        val outcome = CatalogSync(store, { url -> files[url] ?: throw HttpException(404, null, "") }).run()

        val user = store.user.value
        val papers = store.library.value.papers
        val readOrLiked = user.papers.filterValues { it.liked || it.opened }.keys
        assertEquals(Outcome.COMPLETE, outcome)
        assertEquals(readOrLiked + setOf("arxiv:2611.33515", "openalex:W4400000001"), papers.keys)
        assertTrue(user.of(liked).liked)
        assertEquals(setOf("ai-safety", "ml-systems"), papers.getValue(liked).ratings.keys)
        assertEquals("https://arxiv.org/pdf/2611.34776", papers.getValue(liked).pdfUrl)
        assertFalse("arxiv:2611.32057" in papers)
    }
}
