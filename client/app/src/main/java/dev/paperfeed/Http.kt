package dev.paperfeed

import java.io.ByteArrayOutputStream
import java.io.File
import java.io.IOException
import java.net.HttpURLConnection
import java.net.SocketTimeoutException
import java.net.URL
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import java.util.concurrent.Executor
import kotlin.random.Random
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.asExecutor
import kotlinx.coroutines.delay
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull

class HttpException(val code: Int, val retryAfterMillis: Long?, body: String) :
    IOException("HTTP $code${if (body.isBlank()) "" else ": ${body.take(200)}"}") {
    val transient: Boolean get() = code == 408 || code == 429 || code >= 500

    companion object {
        fun of(code: Int, retryAfter: String?, location: String?, body: () -> String) =
            HttpException(code, parseRetryAfter(retryAfter, System.currentTimeMillis()), if (code in 300..399) "redirects to $location" else body())
    }
}

/** A GET-only HTTP client whose calls end their request when the caller is cancelled. */
fun interface Http {
    suspend fun get(url: String): ByteArray
}

interface TunnelHttp : Http, AutoCloseable

/**
 * Runs [block] with the base URL of [server]'s catalog and the [Http] that reaches it. A web
 * address is its own base and goes through [web]. A Tailcat pairing code gets one session from
 * [openTunnel] for every request of [block], closed when [block] ends, and the base
 * [Catalog.TUNNEL_BASE].
 */
suspend fun <T> withCatalogHttp(server: String, web: Http, openTunnel: (String) -> TunnelHttp, block: suspend (base: String, http: Http) -> T): T =
    if (Catalog.isPairingCode(server)) openTunnel(server).use { block(Catalog.TUNNEL_BASE, it) } else block(server, web)

/** How often to retry a transient HTTP failure, how long to wait between tries, and how long one try may take in all. */
data class RetryPolicy(
    val attempts: Int,
    val baseDelayMillis: Long,
    val requestTimeoutMillis: Long,
    val maxWaitMillis: Long = 60_000,
)

/**
 * Runs [request], retrying HTTP 408, 429 and 5xx. A try that takes longer than
 * [RetryPolicy.requestTimeoutMillis] fails with a [SocketTimeoutException], however slowly the
 * server trickles its reply. Each wait is the server's Retry-After or an exponential backoff, plus
 * random jitter so concurrent callers spread out. A Retry-After longer than
 * [RetryPolicy.maxWaitMillis] fails at once instead of blocking the caller.
 */
suspend fun <T : Any> retrying(policy: RetryPolicy, random: Random, request: suspend () -> T): T {
    var attempt = 1
    while (true) {
        try {
            return withTimeoutOrNull(policy.requestTimeoutMillis) { request() }
                ?: throw SocketTimeoutException("no reply within ${policy.requestTimeoutMillis / 1000} s")
        } catch (e: HttpException) {
            val retryAfter = e.retryAfterMillis
            if (!e.transient || attempt >= policy.attempts || (retryAfter ?: 0) > policy.maxWaitMillis) throw e
            val base = policy.baseDelayMillis
            delay(retryAfter?.plus(random.nextLong(base)) ?: (base shl (attempt - 1)).let { it / 2 + random.nextLong(it) })
            attempt++
        }
    }
}

/** Reads a Retry-After header, either delay-seconds or an HTTP-date, as milliseconds from [nowMillis]. */
fun parseRetryAfter(value: String?, nowMillis: Long): Long? {
    val text = value?.trim()?.takeIf { it.isNotEmpty() } ?: return null
    text.toLongOrNull()?.let { return (it * 1000).coerceAtLeast(0) }
    val date = runCatching { ZonedDateTime.parse(text, DateTimeFormatter.RFC_1123_DATE_TIME) }.getOrNull() ?: return null
    return (date.toInstant().toEpochMilli() - nowMillis).coerceAtLeast(0)
}

/**
 * Sends only a GET with the User-Agent `PaperFeed/<version>`, plus the headers HttpURLConnection
 * adds itself, and no cookies: nothing that tells one reader from another. [get] reads catalog
 * files and follows no redirect, so a catalog request reaches only the URL the app built. A
 * redirect fails it as an [HttpException]. [download] follows a publisher's redirects to its PDF.
 */
object UrlHttp : Http {
    val USER_AGENT = "PaperFeed/${BuildConfig.VERSION_NAME}"
    const val MAX_BYTES = 32 shl 20

    override suspend fun get(url: String): ByteArray =
        exchange(connect(url).apply { instanceFollowRedirects = false }) { it.checked().readBytes() }

    /** Streams [url] into [target], stopping between chunks when the caller is cancelled. */
    suspend fun download(url: String, target: File): Unit = withContext(Dispatchers.IO) {
        val connection = open(url)
        try {
            connection.inputStream.use { input ->
                target.outputStream().use { output ->
                    val buffer = ByteArray(64 * 1024)
                    while (true) {
                        ensureActive()
                        val read = input.read(buffer)
                        if (read < 0) break
                        output.write(buffer, 0, read)
                    }
                }
            }
        } finally {
            connection.disconnect()
        }
    }

    private fun open(url: String): HttpURLConnection = connect(url).checked()

    private fun connect(url: String): HttpURLConnection =
        (URL(url).openConnection() as HttpURLConnection).apply {
            connectTimeout = 30_000
            readTimeout = 240_000
            setRequestProperty("User-Agent", USER_AGENT)
        }

    private fun HttpURLConnection.checked(): HttpURLConnection {
        if (responseCode in 200..299) return this
        throw HttpException.of(responseCode, getHeaderField("Retry-After"), getHeaderField("Location")) {
            errorStream?.bufferedReader()?.use { it.readText() }.orEmpty()
        }
    }

    private fun HttpURLConnection.readBytes(): ByteArray = inputStream.use { input ->
        val bytes = ByteArrayOutputStream()
        val buffer = ByteArray(64 * 1024)
        var read = input.read(buffer)
        while (read >= 0) {
            bytes.write(buffer, 0, read)
            if (bytes.size() > MAX_BYTES) throw IOException("the reply is over ${MAX_BYTES shr 20} MB")
            read = input.read(buffer)
        }
        bytes.toByteArray()
    }
}

/**
 * Runs [block] on [connection] on an [executor] thread, and ends the request when the caller is
 * cancelled. A request cancelled before its thread picks it up never connects, and one cancelled
 * while it connects never sends: that cancel found nothing to disconnect, so the thread checks
 * again once connected. A later cancel disconnects, which aborts a blocked read, so the caller's
 * deadline ends the request. The connection is closed however the exchange ends.
 */
internal suspend fun <T> exchange(
    connection: HttpURLConnection,
    executor: Executor = Dispatchers.IO.asExecutor(),
    block: (HttpURLConnection) -> T,
): T = suspendCancellableCoroutine { continuation ->
    continuation.invokeOnCancellation { connection.disconnect() }
    executor.execute {
        val result = runCatching {
            try {
                if (!continuation.isActive) return@execute
                connection.connect()
                if (!continuation.isActive) return@execute
                block(connection)
            } finally {
                connection.disconnect()
            }
        }
        continuation.resumeWith(result)
    }
}
