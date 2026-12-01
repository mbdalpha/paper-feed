package dev.paperfeed

import java.io.File
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive

/**
 * Reads files that v7 and earlier saved, when the app rated arXiv papers with Morph, in the
 * catalog's shape. Bare arXiv IDs become `arxiv:` IDs everywhere the user state names a paper, and
 * library papers gain their source, URLs and a rating keyed by their old topic. The learned
 * `topic:INFERENCE`-style weights are dropped: catalog topics are new features, and those four
 * coarse sums duplicate what the same engagements already added to each paper's tags, categories
 * and authors. Each step changes only what is still in the old shape, so it is safe to run on any
 * file, any number of times, and leaves anything it does not recognize for the decoder to judge.
 */
object Migration {
    private val OLD_TOPIC_WEIGHTS = setOf("INFERENCE", "TRAINING", "SAFETY", "OTHER").map { "topic:$it" }.toSet()

    fun id(id: String) = if (':' in id) id else "arxiv:$id"

    fun user(element: JsonElement): JsonElement = element.edit { user ->
        user.edit("papers") { it.renameKeys() }
            .edit("profile") { profile ->
                profile.edit { it.edit("seenCount") { seen -> seen.renameKeys() }.edit("weights") { weights -> weights.edit { w -> JsonObject(w - OLD_TOPIC_WEIGHTS) } } }
            }
            .edit("page") { page -> page.edit { listOf("ids", "touched", "unseen").fold(it) { acc, key -> acc.edit(key) { ids -> ids.renameIds() } } } }
    }

    fun library(element: JsonElement): JsonElement = element.edit { library ->
        library.edit("papers") { papers ->
            papers.edit { all -> JsonObject(all.entries.associate { (key, paper) -> id(key) to paper(paper) }) }
        }
    }

    /**
     * Renames each PDF that v7 and earlier cached under a library paper's bare arXiv ID, with `/`
     * as `_`, to the name [PdfCache] gives its `arxiv:` ID. A rename that fails keeps the old
     * file, and the next start tries again.
     */
    fun renamePdfs(dir: File, ids: Collection<String>) {
        val cached = dir.list()?.toSet() ?: return
        ids.filter { it.startsWith("arxiv:") }.forEach { id ->
            val old = File(dir, id.removePrefix("arxiv:").replace('/', '_') + ".pdf")
            if (old.name !in cached) return@forEach
            val target = File(dir, PdfCache.fileName(id))
            if (target.isFile) old.delete() else old.renameTo(target)
        }
    }

    private fun paper(element: JsonElement): JsonElement = element.edit { paper ->
        val bareId = paper.text("id")
        if ("source" in paper || bareId == null || ':' in bareId) return@edit paper
        val rating = paper["rating"] as? JsonObject
        val ratings = rating?.text("topic")?.let { topic ->
            mapOf(
                topic.lowercase() to JsonObject(
                    rating - "topic" + ("day" to (paper["fetchedOn"] ?: paper["published"] ?: JsonPrimitive(""))),
                ),
            )
        }.orEmpty()
        JsonObject(
            paper - setOf("rating", "fetchedOn", "hfUpvotes") + mapOf(
                "id" to JsonPrimitive(id(bareId)),
                "source" to JsonPrimitive("arxiv"),
                "url" to JsonPrimitive("https://arxiv.org/abs/$bareId"),
                "pdfUrl" to JsonPrimitive("https://arxiv.org/pdf/$bareId"),
                "ratings" to JsonObject(ratings),
            ),
        )
    }

    private fun JsonElement.edit(change: (JsonObject) -> JsonElement): JsonElement = (this as? JsonObject)?.let(change) ?: this

    private fun JsonObject.edit(key: String, change: (JsonElement) -> JsonElement): JsonObject =
        get(key)?.let { JsonObject(this + (key to change(it))) } ?: this

    private fun JsonElement.renameKeys(): JsonElement = edit { JsonObject(it.mapKeys { (key, _) -> id(key) }) }

    private fun JsonElement.renameIds(): JsonElement =
        (this as? JsonArray)?.let { ids -> JsonArray(ids.map { (it as? JsonPrimitive)?.takeIf { p -> p.isString }?.let { p -> JsonPrimitive(id(p.content)) } ?: it }) } ?: this

    private fun JsonObject.text(key: String): String? = (get(key) as? JsonPrimitive)?.takeIf { it.isString }?.content
}
