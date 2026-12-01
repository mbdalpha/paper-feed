package dev.paperfeed

import java.time.LocalDate
import kotlinx.serialization.KSerializer
import kotlinx.serialization.Serializable
import kotlinx.serialization.descriptors.PrimitiveKind
import kotlinx.serialization.descriptors.PrimitiveSerialDescriptor
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.Encoder

/** One topic's rating of a paper, from the topic's day file for [day]. */
@Serializable
data class Rating(
    val importance: Int,
    val tags: List<String>,
    val why: String,
    @Serializable(LocalDateSerializer::class) val day: LocalDate,
)

/** A paper and its rating in each topic it appeared in. [id] is `<source>:<source id>`. */
@Serializable
data class Paper(
    val id: String,
    val source: String,
    val title: String,
    val abstract: String,
    val authors: List<String>,
    val categories: List<String>,
    @Serializable(LocalDateSerializer::class) val published: LocalDate,
    val url: String,
    val pdfUrl: String?,
    val ratings: Map<String, Rating> = emptyMap(),
) {
    /** The ratings, most important first. */
    val ranked: List<Map.Entry<String, Rating>> get() = ratings.entries.sortedByDescending { it.value.importance }
    val importance: Int? get() = ratings.values.maxOfOrNull { it.importance }
    val tags: List<String> get() = ranked.flatMap { it.value.tags }.distinct()
}

@Serializable
data class Profile(
    val weights: Map<String, Double> = emptyMap(),
    val seenCount: Map<String, Int> = emptyMap(),
    val postsSinceLastLike: Int = 0,
)

@Serializable
data class PaperState(
    val liked: Boolean = false,
    val opened: Boolean = false,
    val notInterested: Boolean = false,
    val pagesRead: Set<Int> = emptySet(),
    val finished: Boolean = false,
    val lastPage: Int = 0,
)

@Serializable
data class FeedPage(
    val ids: List<String> = emptyList(),
    val touched: Set<String> = emptySet(),
    // Older saves already counted every card on the page.
    val unseen: Set<String> = emptySet(),
)

/** The catalog the user reads: its base URL, ending in `/`, and the topics they picked. */
@Serializable
data class Subscription(val server: String, val topics: Set<String> = emptySet())

enum class Setup { NO_SERVER, NO_TOPICS, READY }

/** [cropPages] is the reader's choice between pages cropped to their ink and whole pages, for every paper. */
@Serializable
data class UserState(
    val profile: Profile = Profile(),
    val papers: Map<String, PaperState> = emptyMap(),
    val page: FeedPage = FeedPage(),
    val cropPages: Boolean = true,
    val subscription: Subscription? = null,
) {
    fun of(id: String): PaperState = papers[id] ?: PaperState()

    val setup: Setup
        get() = when {
            subscription == null -> Setup.NO_SERVER
            subscription.topics.isEmpty() -> Setup.NO_TOPICS
            else -> Setup.READY
        }
}

/** A day file whose papers the library holds, by the hash of the copy it holds. */
@Serializable
data class SyncedDay(
    val topic: String,
    @Serializable(LocalDateSerializer::class) val date: LocalDate,
    val sha256: String,
)

/**
 * [lastRefreshMillis] is the end of the last complete refresh. [lastError] says what the last
 * refresh could not do, or is null when it did everything. [syncedSubscription] is the
 * subscription the last refresh worked from, whatever its outcome, so a refresh is due when the
 * user's differs.
 */
@Serializable
data class Library(
    val papers: Map<String, Paper> = emptyMap(),
    val days: List<SyncedDay> = emptyList(),
    val lastRefreshMillis: Long? = null,
    val lastError: String? = null,
    val syncedSubscription: Subscription? = null,
)

object LocalDateSerializer : KSerializer<LocalDate> {
    override val descriptor = PrimitiveSerialDescriptor("LocalDate", PrimitiveKind.STRING)
    override fun serialize(encoder: Encoder, value: LocalDate) = encoder.encodeString(value.toString())
    override fun deserialize(decoder: Decoder): LocalDate = LocalDate.parse(decoder.decodeString())
}
