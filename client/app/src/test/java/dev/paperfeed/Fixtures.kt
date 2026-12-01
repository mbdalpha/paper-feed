package dev.paperfeed

import java.io.File
import java.time.LocalDate
import kotlin.random.Random

val TODAY: LocalDate = LocalDate.of(2026, 11, 27)

const val TOPIC = "ml-systems"

/** A reader who subscribes to [TOPIC] on a test server. */
val SUBSCRIBED = UserState(subscription = Subscription("https://catalog.test/", setOf(TOPIC)))

fun paper(
    id: String,
    importance: Int = 5,
    topic: String = TOPIC,
    tags: List<String> = listOf("tag-$id"),
    categories: List<String> = listOf("cat-$id"),
    authors: List<String> = listOf("author-$id"),
    published: LocalDate = TODAY,
) = Paper(
    id = id,
    source = "arxiv",
    title = "Title $id",
    abstract = "Abstract $id",
    authors = authors,
    categories = categories,
    published = published,
    url = "https://arxiv.org/abs/$id",
    pdfUrl = "https://arxiv.org/pdf/$id",
    ratings = mapOf(topic to Rating(importance, tags, "why $id", published)),
)

/** The example catalog in `docs/examples`, which the client and the server both test against. */
val EXAMPLES = File(System.getProperty("catalogExamples") ?: error("run through Gradle, which sets catalogExamples"))

/** The example catalog's files by the URL each has under the server [base]. */
fun exampleFiles(base: String): Map<String, ByteArray> {
    val v1 = File(EXAMPLES, "v1")
    return v1.walk().filter { it.isFile }.associate { "${base}v1/${it.relativeTo(v1).invariantSeparatorsPath}" to it.readBytes() }
}

/** Always rolls 0.0, so every pick takes the best score. */
object BestOnly : Random() {
    override fun nextBits(bitCount: Int) = 0
}
