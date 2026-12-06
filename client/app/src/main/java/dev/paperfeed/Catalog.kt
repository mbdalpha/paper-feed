package dev.paperfeed

import java.io.IOException
import java.net.URI
import java.security.MessageDigest
import java.time.LocalDate
import kotlinx.serialization.Serializable
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonElement
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.intOrNull
import kotlinx.serialization.json.jsonObject

/** A catalog file that breaks the v1 contract. Retrying cannot fix it. */
class CatalogException(message: String) : IOException(message)

/** A day file whose bytes do not hash to the index's `sha256`, as when a download was cut or the server is mid-publish. */
class ChecksumException(message: String) : IOException(message)

data class CatalogIndex(val name: String, val topics: List<CatalogTopic>)

data class CatalogTopic(val id: String, val name: String, val description: String, val days: List<CatalogDay>)

/** A day file listed in the index. [path] is relative to `v1/`, and [count] is the length of its list of papers. */
data class CatalogDay(val topic: String, val date: LocalDate, val path: String, val count: Int, val sha256: String)

/** A day file's papers, each rated for that one topic and day, and how many entries were unusable. */
data class DayFile(val papers: List<Paper>, val skipped: Int)

/**
 * The v1 catalog contract in `docs/catalog-v1.md`. Parsing ignores unknown fields. The index
 * decides what a refresh keeps, so any topic or day entry that breaks a rule, or that repeats a
 * topic or a topic's date, fails the whole index rather than reading as removed. In a day file a
 * paper that breaks a rule is skipped, so one bad entry never hides the rest. A wrong schema, a
 * missing list, a list of another length than the index's `count`, or a file that is not the one
 * the index listed fails the whole file.
 */
object Catalog {
    const val SCHEMA = 1
    private val TOPIC_ID = Regex("^[a-z0-9][a-z0-9-]{0,63}$")
    private val PAPER_ID = Regex("^[a-z0-9][a-z0-9-]*:\\S+$")
    private val SHA256 = Regex("^[0-9a-f]{64}$")
    private val V1_SUFFIXES = listOf("/v1/index.json", "/v1")
    private val PAIRING_CODE = Regex("^tc[A-Za-z0-9_-]{64,}$")
    private const val MAX_TAGS = 8
    private val json = Json { ignoreUnknownKeys = true; coerceInputValues = true }

    const val TUNNEL_BASE = "http://paper-feed.invalid/"

    fun indexUrl(server: String) = "${server}v1/index.json"

    fun dayUrl(server: String, day: CatalogDay) = "${server}v1/${day.path}"

    /**
     * Whether a saved [server] is a Tailcat pairing code rather than a web address: `tc` and
     * base64url, longer than a host name label can be.
     */
    fun isPairingCode(server: String) = PAIRING_CODE.matches(server)

    /**
     * Reads what the user typed as their server: a Tailcat pairing code, kept exactly as it is
     * apart from surrounding spaces, since it is case-sensitive, or else a web address as
     * [serverUrl] reads it. Returns null when it is neither.
     */
    fun server(input: String): String? = input.trim().takeIf(::isPairingCode) ?: serverUrl(input)

    /**
     * Reads what the user typed as a server's base URL: http or https, a port from 1 to 65535 if
     * any, no query, fragment or login, ending in one `/`. A missing scheme means https, and a
     * pasted URL of the `v1` folder or `v1/index.json` means its server. Repeated slashes in the
     * path count as one. Returns null when it is not such a URL.
     */
    fun serverUrl(input: String): String? {
        val text = input.trim().let { if ("://" in it) it else "https://$it" }
        val uri = runCatching { URI(text) }.getOrNull() ?: return null
        val scheme = uri.scheme?.lowercase()
        val host = uri.host?.lowercase()
        if (scheme !in setOf("http", "https") || host.isNullOrEmpty() || uri.port == 0 || uri.port > 65535) return null
        if (uri.rawQuery != null || uri.rawFragment != null || uri.rawUserInfo != null) return null
        val path = uri.rawPath.orEmpty().replace(Regex("/{2,}"), "/").trimEnd('/').let { path -> V1_SUFFIXES.firstOrNull(path::endsWith)?.let(path::removeSuffix) ?: path }
        val port = if (uri.port == -1) "" else ":${uri.port}"
        return "$scheme://$host$port$path/"
    }

    fun parseIndex(bytes: ByteArray): CatalogIndex {
        val root = document(bytes)
        val topics = (root["topics"] as? JsonArray ?: throw CatalogException("it has no list of topics")).mapIndexed(::parseTopic)
        repeated(topics.map { it.id })?.let { throw CatalogException("it lists topic $it twice") }
        return CatalogIndex(root.string("name").orEmpty(), topics)
    }

    /**
     * Checks [bytes] against [day]'s hash and reads its papers. A PDF link on the host name of the
     * catalog's base URL [server], in any case and with or without a final dot, counts as none, so
     * a catalog cannot by mistake send the reader's PDF requests to itself. Every other link is
     * trusted.
     */
    fun parseDayFile(bytes: ByteArray, day: CatalogDay, server: String): DayFile {
        if (sha256(bytes) != day.sha256) throw ChecksumException("it does not match the checksum in the topic list")
        val root = document(bytes)
        if (root.string("topic") != day.topic || root.string("date") != day.date.toString()) {
            throw CatalogException("it is for another topic or day than the topic list says")
        }
        val entries = root["papers"] as? JsonArray ?: throw CatalogException("it has no list of papers")
        if (entries.size != day.count) throw CatalogException("it lists ${entries.size} papers, and the topic list says ${day.count}")
        val serverHost = host(server)
        val papers = entries.mapNotNull { it.decodeOrNull<PaperJson>()?.let { paper -> parsePaper(paper, day, serverHost) } }
        return DayFile(papers.associateBy { it.id }.values.toList(), entries.size - papers.size)
    }

    fun label(day: CatalogDay) = "${day.topic} ${day.date}"

    fun sha256(bytes: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(bytes).joinToString("") { "%02x".format(it) }

    private fun parseTopic(position: Int, element: JsonElement): CatalogTopic {
        val topic = element as? JsonObject
        val id = topic?.string("id")?.takeIf(TOPIC_ID::matches) ?: throw CatalogException("topic ${position + 1} has no valid ID")
        val days = topic["days"] as? JsonArray ?: throw CatalogException("topic $id has no list of days")
        val parsed = days.map { parseDay(id, it) ?: throw CatalogException("topic $id lists a day file with a bad date, path, count or checksum") }
        repeated(parsed.map { it.date })?.let { throw CatalogException("topic $id lists $it twice") }
        return CatalogTopic(id, topic.string("name").orEmpty().ifBlank { id }, topic.string("description").orEmpty(), parsed)
    }

    private fun <T> repeated(values: List<T>): T? = values.groupingBy { it }.eachCount().entries.firstOrNull { it.value > 1 }?.key

    /**
     * A day entry, or null unless its path is exactly `topics/<topic>/<date>.json`, its count a
     * whole JSON number of at least 0, and its hash lowercase hex.
     */
    private fun parseDay(topic: String, element: JsonElement): CatalogDay? {
        val day = element as? JsonObject ?: return null
        val date = day.string("date")?.let { runCatching { LocalDate.parse(it) }.getOrNull() } ?: return null
        val path = day.string("path")?.takeIf { it == "topics/$topic/$date.json" } ?: return null
        val count = (day["count"] as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull?.takeIf { it >= 0 } ?: return null
        val sha256 = day.string("sha256")?.takeIf(SHA256::matches) ?: return null
        return CatalogDay(topic, date, path, count, sha256)
    }

    private fun parsePaper(paper: PaperJson, day: CatalogDay, serverHost: String): Paper? {
        if (!PAPER_ID.matches(paper.id) || paper.title.isBlank() || paper.importance !in 1..10) return null
        val url = paper.url.takeIf(::isWebUrl) ?: return null
        return Paper(
            id = paper.id,
            source = paper.source.ifBlank { paper.id.substringBefore(':') },
            title = paper.title,
            abstract = paper.abstract,
            authors = paper.authors,
            categories = paper.categories,
            published = runCatching { LocalDate.parse(paper.published) }.getOrDefault(day.date),
            url = url,
            pdfUrl = paper.pdfUrl?.takeIf { isWebUrl(it) && host(it) != serverHost },
            ratings = mapOf(
                day.topic to Rating(
                    importance = paper.importance,
                    tags = paper.tags.map { it.trim().lowercase() }.filter { it.isNotEmpty() }.distinct().take(MAX_TAGS),
                    why = paper.why,
                    day = day.date,
                ),
            ),
        )
    }

    private fun host(url: String) = URI(url).host.lowercase().removeSuffix(".")

    private fun isWebUrl(url: String): Boolean {
        val uri = runCatching { URI(url) }.getOrNull() ?: return false
        return uri.scheme?.lowercase() in setOf("http", "https") && !uri.host.isNullOrEmpty()
    }

    private fun document(bytes: ByteArray): JsonObject {
        val root = try {
            json.parseToJsonElement(bytes.decodeToString()).jsonObject
        } catch (e: IllegalArgumentException) {
            throw CatalogException("it is not a JSON object")
        }
        val schema = root["schema"]
        if ((schema as? JsonPrimitive)?.takeUnless { it.isString }?.intOrNull != SCHEMA) {
            throw CatalogException("it is catalog schema ${schema ?: "(none)"}, and this app reads schema $SCHEMA. Update Paper Feed")
        }
        return root
    }

    private fun JsonObject.string(key: String): String? = (get(key) as? JsonPrimitive)?.takeIf { it.isString }?.content

    private inline fun <reified T> JsonElement.decodeOrNull(): T? =
        try {
            json.decodeFromJsonElement<T>(this)
        } catch (e: SerializationException) {
            null
        } catch (e: IllegalArgumentException) {
            null
        }

    @Serializable
    private class PaperJson(
        val id: String,
        val source: String = "",
        val title: String,
        val abstract: String = "",
        val authors: List<String> = emptyList(),
        val categories: List<String> = emptyList(),
        val published: String = "",
        val url: String,
        val pdfUrl: String? = null,
        val importance: Int,
        val tags: List<String> = emptyList(),
        val why: String = "",
    )
}
