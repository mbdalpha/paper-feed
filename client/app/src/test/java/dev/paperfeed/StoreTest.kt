package dev.paperfeed

import java.io.File
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class StoreTest {
    @get:Rule val folder = TemporaryFolder()

    @Test
    fun `a failed write stays reported after later writes to either file succeed`() {
        val dir = File(folder.root, "store")
        val store = Store(dir)
        // A non-empty directory where a temp file must go fails the write.
        val blockers = listOf("user.json.tmp", "library.json.tmp").map { File(dir, it).apply { mkdirs(); File(this, "block").writeText("") } }

        runCatching { store.updateUser { Feed.like(it, paper("arxiv:a")) } }
        runCatching { store.updateLibrary { it.copy(lastError = "lost") } }
        blockers.forEach { it.deleteRecursively() }
        store.updateLibrary { it.copy(lastError = "refreshed") }
        store.updateUser { Feed.pageViewed(it, paper("arxiv:b"), page = 1, pageCount = 9) }

        assertNotNull(store.userError.value)
        assertNotNull(store.libraryError.value)
        val reloaded = Store(dir)
        assertEquals(false, reloaded.user.value.of("arxiv:a").liked)
        assertEquals(setOf(1), reloaded.user.value.of("arxiv:b").pagesRead)
        assertEquals("refreshed", reloaded.library.value.lastError)
    }

    @Test
    fun `the reader's crop choice is on by default and survives a restart`() {
        val dir = File(folder.root, "store")
        val store = Store(dir)
        val default = store.user.value.cropPages

        store.updateUser { it.copy(cropPages = false) }

        assertEquals(true, default)
        assertEquals(false, Store(dir).user.value.cropPages)
    }
}
