package dev.paperfeed

import com.sun.net.httpserver.HttpServer
import java.io.File
import java.net.HttpURLConnection
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.SocketException
import java.net.SocketTimeoutException
import java.net.URL
import java.time.ZonedDateTime
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread
import kotlin.random.Random
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.TimeoutCancellationException
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.withTimeout
import kotlinx.coroutines.yield
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

@OptIn(ExperimentalCoroutinesApi::class)
class HttpTest {
    @get:Rule val folder = TemporaryFolder()

    private val policy = RetryPolicy(attempts = 3, baseDelayMillis = 1_000, requestTimeoutMillis = 30_000, maxWaitMillis = 60_000)

    @Test
    fun `reads Retry-After as seconds or as an HTTP date`() {
        val now = ZonedDateTime.parse("2026-11-28T07:27:30Z").toInstant().toEpochMilli()

        assertEquals(120_000L, parseRetryAfter(" 120 ", now))
        assertEquals(30_000L, parseRetryAfter("Sat, 28 Nov 2026 07:28:00 GMT", now))
        assertEquals(0L, parseRetryAfter("Sat, 28 Nov 2026 07:00:00 GMT", now))
        assertNull(parseRetryAfter("soon", now))
        assertNull(parseRetryAfter(null, now))
    }

    @Test
    fun `callers told the same Retry-After at the same moment retry at different times, after it`() = runTest {
        val random = Random(7)
        val retriedAt = (1..5).map {
            async {
                var calls = 0
                retrying(policy, random) {
                    if (calls++ == 0) throw HttpException(429, 5_000, "") else currentTime
                }
            }
        }.awaitAll()

        assertEquals(retriedAt.toString(), 5, retriedAt.toSet().size)
        assertTrue(retriedAt.toString(), retriedAt.all { it in 5_001L until 6_000L })
    }

    @Test
    fun `without Retry-After, backs off exponentially with jitter`() = runTest {
        val tries = mutableListOf<Long>()

        retrying(policy, Random(3)) { tries += currentTime; if (tries.size < 3) throw HttpException(503, null, "") else Unit }

        val waits = tries.zipWithNext { a, b -> b - a }
        assertTrue(waits.toString(), waits[0] in 500L until 1_500L && waits[1] in 1_000L until 3_000L)
        assertTrue(waits.toString(), waits[0] != 1_000L || waits[1] != 2_000L)
    }

    @Test
    fun `a try that outlasts its deadline fails with a timeout`() = runTest {
        val thrown = runCatching { retrying(policy, Random(1)) { delay(10 * 60_000); "late" } }.exceptionOrNull()

        assertTrue("$thrown", thrown is SocketTimeoutException)
        assertEquals(policy.requestTimeoutMillis, currentTime)
    }

    @Test
    fun `gives up on client errors, after the last attempt, and on a Retry-After past the cap`() = runTest {
        suspend fun callsUntilFailure(error: HttpException): Int {
            var calls = 0
            val thrown = runCatching { retrying(policy, Random(1)) { calls++; throw error } }.exceptionOrNull()
            assertEquals(error, thrown)
            return calls
        }

        assertEquals(1, callsUntilFailure(HttpException(401, null, "bad key")))
        assertEquals(3, callsUntilFailure(HttpException(500, null, "")))
        assertEquals(1, callsUntilFailure(HttpException(429, 3_600_000, "")))
    }

    @Test(timeout = 20_000)
    fun `cancelling a request closes its connection while the server is silent`() {
        ServerSocket(0).use { server ->
            var closedByClient = false
            val silentServer = thread {
                server.accept().use { socket ->
                    socket.soTimeout = 15_000
                    val input = socket.getInputStream()
                    closedByClient = try {
                        input.readBytes()
                        true
                    } catch (e: SocketTimeoutException) {
                        false
                    } catch (e: SocketException) {
                        true
                    }
                }
            }

            val thrown = runCatching {
                runBlocking { withTimeout(500) { UrlHttp.get("http://127.0.0.1:${server.localPort}/") } }
            }.exceptionOrNull()
            silentServer.join(TimeUnit.SECONDS.toMillis(10))

            assertTrue("$thrown", thrown is TimeoutCancellationException)
            assertTrue("the server never saw the connection close", closedByClient)
        }
    }

    @Test(timeout = 20_000)
    fun `a request cancelled before its thread picks it up never reaches the server`() {
        ServerSocket(0).use { server ->
            val waiting = mutableListOf<Runnable>()
            val post = (URL("http://127.0.0.1:${server.localPort}/").openConnection() as HttpURLConnection).apply {
                requestMethod = "POST"
                doOutput = true
                readTimeout = 2_000
            }

            runBlocking {
                val request = launch {
                    exchange(post, Executor { waiting += it }) {
                        it.outputStream.use { output -> output.write("rate these".toByteArray()) }
                        it.responseCode
                    }
                }
                yield()
                request.cancelAndJoin()
            }
            waiting.single().run()

            // A request the thread had sent would already wait in the backlog, so accept would return at once.
            server.soTimeout = 500
            val accepted = runCatching { server.accept().close() }.exceptionOrNull()
            assertTrue("the server got a connection: $accepted", accepted is SocketTimeoutException)
        }
    }

    @Test(timeout = 20_000)
    fun `a refresh sends plain GETs of the catalog paths with no query and no header but the User-Agent`() {
        val requests = CopyOnWriteArrayList<Pair<String, Map<String, List<String>>>>()
        val server = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        server.createContext("/") { exchange ->
            requests += "${exchange.requestMethod} ${exchange.requestURI}" to exchange.requestHeaders.mapKeys { it.key.lowercase() }
            val body = File(EXAMPLES, exchange.requestURI.path).takeIf { it.isFile }?.readBytes()
            exchange.sendResponseHeaders(if (body == null) 404 else 200, body?.size?.toLong() ?: -1)
            body?.let { exchange.responseBody.write(it) }
            exchange.close()
        }
        server.start()
        val outcome = try {
            val store = Store(folder.root)
            store.updateUser { it.copy(subscription = Subscription("http://127.0.0.1:${server.address.port}/", setOf("ai-safety", "ml-systems"))) }
            runBlocking { CatalogSync(store, UrlHttp).run() }
        } finally {
            server.stop(0)
        }

        assertEquals(Outcome.COMPLETE, outcome)
        assertEquals(
            listOf("GET /v1/index.json", "GET /v1/topics/ai-safety/2026-11-29.json", "GET /v1/topics/ml-systems/2026-11-29.json"),
            requests.map { it.first },
        )
        val transport = setOf("host", "connection", "accept", "accept-encoding")
        requests.forEach { (request, headers) ->
            assertEquals(request, listOf("PaperFeed/${BuildConfig.VERSION_NAME}"), headers["user-agent"])
            assertEquals(request, emptySet<String>(), headers.keys - transport - "user-agent")
        }
    }

    @Test(timeout = 20_000)
    fun `a refresh follows no redirect, so its requests reach only the catalog paths`() {
        val elsewhere = CopyOnWriteArrayList<String>()
        val other = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        other.createContext("/") { exchange ->
            elsewhere += "${exchange.requestURI}"
            exchange.sendResponseHeaders(404, -1)
            exchange.close()
        }
        val catalog = HttpServer.create(InetSocketAddress("127.0.0.1", 0), 0)
        val target = "http://127.0.0.1:${other.address.port}/track?path=index"
        catalog.createContext("/") { exchange ->
            exchange.responseHeaders.add("Location", target)
            exchange.sendResponseHeaders(302, -1)
            exchange.close()
        }
        other.start()
        catalog.start()
        val store = Store(folder.root)
        val outcome = try {
            store.updateUser { it.copy(subscription = Subscription("http://127.0.0.1:${catalog.address.port}/", setOf("ai-safety"))) }
            runBlocking { CatalogSync(store, UrlHttp).run() }
        } finally {
            catalog.stop(0)
            other.stop(0)
        }

        assertEquals(Outcome.FAILED, outcome)
        assertEquals("Downloading the topic list failed: HTTP 302: redirects to $target.", store.library.value.lastError)
        assertEquals(emptyList<String>(), elsewhere)
    }
}
