package dev.paperfeed

import java.io.File
import java.io.IOException
import java.lang.management.ManagementFactory
import java.net.UnknownHostException
import java.time.LocalDate
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import kotlin.concurrent.thread
import kotlin.random.Random
import kotlinx.coroutines.ExperimentalCoroutinesApi
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.delay
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.currentTime
import kotlinx.coroutines.test.runTest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

@OptIn(ExperimentalCoroutinesApi::class)
class CatalogSyncTest {
    @get:Rule val folder = TemporaryFolder()

    /** A static catalog server. It starts out serving `docs/examples` and records every URL it is asked for. */
    private class Server {
        val files = ConcurrentHashMap<String, ByteArray>()
        val requests = CopyOnWriteArrayList<String>()
        @Volatile var failure: (String) -> Exception? = { null }
        @Volatile var during: suspend (String) -> Unit = {}

        val http = Http { url ->
            requests += url
            during(url)
            failure(url)?.let { throw it }
            files[url] ?: throw HttpException(404, null, "Not Found")
        }

        init {
            files += exampleFiles(BASE)
        }

        /** Replaces the catalog with one day file per entry of [days], each holding the given paper entries. */
        fun publish(days: Map<Pair<String, LocalDate>, List<String>>) {
            files.clear()
            val topics = days.entries.groupBy { it.key.first }.map { (topic, entries) ->
                val listed = entries.sortedByDescending { it.key.second }.map { (key, papers) ->
                    val path = "topics/$topic/${key.second}.json"
                    val bytes = """{"schema": 1, "topic": "$topic", "date": "${key.second}", "papers": [${papers.joinToString(",")}]}""".toByteArray()
                    files["${BASE}v1/$path"] = bytes
                    """{"date": "${key.second}", "path": "$path", "count": ${papers.size}, "sha256": "${Catalog.sha256(bytes)}"}"""
                }
                """{"id": "$topic", "name": "$topic", "description": "", "days": [${listed.joinToString(",")}]}"""
            }
            files[INDEX] = """{"schema": 1, "topics": [${topics.joinToString(",")}]}""".toByteArray()
        }

        /** Serves [bytes], a day file of [count] papers, at [url] in place of the file there, and lists its count and hash in the index. */
        fun replace(url: String, bytes: ByteArray, count: Int) {
            val listed = Regex(""""count": \d+, "sha256": "${Catalog.sha256(files.getValue(url))}"""")
            files[url] = bytes
            files[INDEX] = files.getValue(INDEX).decodeToString().replace(listed, """"count": $count, "sha256": "${Catalog.sha256(bytes)}"""").toByteArray()
        }
    }

    private fun entry(id: String, importance: Int = 5) =
        """{"id": "arxiv:$id", "source": "arxiv", "title": "Paper $id", "url": "https://arxiv.org/abs/$id", "pdfUrl": "https://arxiv.org/pdf/$id", "published": "2026-11-20", "importance": $importance, "tags": ["t-$id"], "why": "w"}"""

    private fun store(topics: Set<String> = setOf("ai-safety", "ml-systems"), dir: String = "store") =
        Store(File(folder.root, dir)).apply { updateUser { it.copy(subscription = Subscription(BASE, topics)) } }

    private fun Store.error() = library.value.lastError.orEmpty()

    private fun sync(store: Store, server: Server) = CatalogSync(store, server.http, now = { 1L }, random = Random(1))

    @Test
    fun `syncs both example topics and merges the paper they share`() = runTest {
        val server = Server()
        val store = store()

        val outcome = sync(store, server).run()

        val papers = store.library.value.papers
        assertEquals(Outcome.COMPLETE, outcome)
        assertEquals(setOf("arxiv:2611.33515", "arxiv:2611.34776", "openalex:W4400000001"), papers.keys)
        val shared = papers.getValue("arxiv:2611.34776")
        assertEquals(mapOf("ai-safety" to 3, "ml-systems" to 9), shared.ratings.mapValues { it.value.importance })
        assertEquals(9, shared.importance)
        assertEquals(listOf("speculative decoding", "sparse attention", "long context"), shared.tags)
        assertEquals("Reusing the target's sparse selection removes the drafter's own cache cost.", shared.ranked.first().value.why)
        assertNull(papers.getValue("openalex:W4400000001").pdfUrl)
        assertEquals(listOf(INDEX, "${BASE}v1/topics/ai-safety/2026-11-29.json", "${BASE}v1/topics/ml-systems/2026-11-29.json"), server.requests)
        assertNull(store.library.value.lastError)
        assertEquals(1L, store.library.value.lastRefreshMillis)
    }

    @Test
    fun `downloads a day file again only when its hash changes`() = runTest {
        val server = Server()
        val store = store()
        sync(store, server).run()
        server.requests.clear()

        sync(store, server).run()
        val unchanged = server.requests.toList()
        val path = "${BASE}v1/topics/ml-systems/2026-11-29.json"
        server.replace(path, """{"schema": 1, "topic": "ml-systems", "date": "2026-11-29", "papers": [${entry("2611.34776", importance = 9)}]}""".toByteArray(), 1)
        server.requests.clear()
        sync(store, server).run()

        assertEquals(listOf(INDEX), unchanged)
        assertEquals(listOf(INDEX, "${BASE}v1/topics/ml-systems/2026-11-29.json"), server.requests)
        val papers = store.library.value.papers
        assertEquals(setOf("arxiv:2611.33515", "arxiv:2611.34776"), papers.keys)
        assertEquals(listOf("t-2611.34776"), papers.getValue("arxiv:2611.34776").ratings.getValue("ml-systems").tags)
        assertEquals(3, papers.getValue("arxiv:2611.34776").ratings.getValue("ai-safety").importance)
    }

    @Test
    fun `a PDF link on the catalog server's host name counts as none, so opening the paper tells the server nothing`() = runTest {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        fun linked(id: String, pdfUrl: String) = entry(id).replace("https://arxiv.org/pdf/$id", pdfUrl)
        val links = listOf(linked("same", "${BASE}pdf/same"), linked("port", "http://CATALOG.test:8080/port.pdf"), linked("dot", "https://Catalog.Test./dot.pdf"), entry("publisher"))
        server.publish(mapOf((TOPIC to TODAY) to links))

        sync(store, server).run()

        assertEquals(
            mapOf("arxiv:same" to null, "arxiv:port" to null, "arxiv:dot" to null, "arxiv:publisher" to "https://arxiv.org/pdf/publisher"),
            store.library.value.papers.mapValues { it.value.pdfUrl },
        )
    }

    @Test
    fun `a pairing code syncs through one Tailcat session that closes after the pass, and keeps the publisher's PDF links`() = runTest {
        val web = Server()
        val tunnel = Server().apply { files.clear(); files += exampleFiles(Catalog.TUNNEL_BASE) }
        val opened = mutableListOf<String>()
        var open = 0
        val store = store().apply { updateUser { it.copy(subscription = it.subscription!!.copy(server = CODE)) } }

        val outcome = CatalogSync(store, web.http, now = { 1L }, random = Random(1)) { code ->
            opened += code
            open++
            object : TunnelHttp {
                override suspend fun get(url: String) = tunnel.http.get(url)
                override fun close() { open-- }
            }
        }.run()

        assertEquals(Outcome.COMPLETE, outcome)
        assertEquals(listOf(CODE), opened)
        assertEquals(0, open)
        assertEquals(emptyList<String>(), web.requests)
        assertEquals(listOf("${Catalog.TUNNEL_BASE}v1/index.json", "${Catalog.TUNNEL_BASE}v1/topics/ai-safety/2026-11-29.json", "${Catalog.TUNNEL_BASE}v1/topics/ml-systems/2026-11-29.json"), tunnel.requests)
        assertEquals("https://arxiv.org/pdf/2611.34776", store.library.value.papers.getValue("arxiv:2611.34776").pdfUrl)
        assertEquals(Subscription(CODE, setOf("ai-safety", "ml-systems")), store.library.value.syncedSubscription)
    }

    @Test
    fun `a pairing code the tunnel cannot open fails the pass with why, and asks nothing`() = runTest {
        val web = Server()
        val store = store().apply { updateUser { it.copy(subscription = it.subscription!!.copy(server = CODE)) } }

        val outcome = CatalogSync(store, web.http, now = { 1L }, random = Random(1)) { throw IOException("this pairing code has no pre-shared key") }.run()

        assertEquals(Outcome.RETRY, outcome)
        assertEquals("Partial refresh, will retry. Connecting to the server failed: this pairing code has no pre-shared key.", store.error())
        assertEquals(emptyList<String>(), web.requests)
    }

    @Test
    fun `downloads only the topics the user subscribes to`() = runTest {
        val server = Server()
        val store = store(topics = setOf("ai-safety"))

        sync(store, server).run()

        assertEquals(listOf(INDEX, "${BASE}v1/topics/ai-safety/2026-11-29.json"), server.requests)
        assertEquals(setOf("ai-safety"), store.library.value.papers.values.flatMap { it.ratings.keys }.toSet())
    }

    @Test
    fun `an index of another schema fails the refresh with a clear error and keeps the library`() = runTest {
        val server = Server()
        val store = store()
        sync(store, server).run()
        val before = store.library.value.papers
        server.files[INDEX] = """{"schema": 2, "catalogs": []}""".toByteArray()

        val outcome = sync(store, server).run()

        assertEquals(Outcome.FAILED, outcome)
        assertEquals(
            "Downloading the topic list failed: it is catalog schema 2, and this app reads schema 1. Update Paper Feed.",
            store.error(),
        )
        assertEquals(before, store.library.value.papers)
    }

    @Test
    fun `an index that does not list its topics, or lists one twice, fails the refresh and prunes nothing`() = runTest {
        val server = Server()
        val store = store()
        sync(store, server).run()
        val before = store.library.value
        val emptyFirstCopy = server.files.getValue(INDEX).decodeToString().replace("\"topics\": [", "\"topics\": [{\"id\": \"ml-systems\", \"days\": []}, ")

        val outcomes = listOf("""{"schema": 1}""", """{"schema": 1, "topics": {"ai-safety": []}}""", """{"schema": "1", "topics": []}""", emptyFirstCopy).map { index ->
            server.files[INDEX] = index.toByteArray()
            sync(store, server).run()
        }

        assertEquals(List(4) { Outcome.FAILED }, outcomes)
        assertEquals(before.papers, store.library.value.papers)
        assertEquals(before.days, store.library.value.days)
    }

    @Test
    fun `a day file that does not list its papers fails the refresh and keeps the copy it would replace`() = runTest {
        val server = Server()
        val store = store()
        sync(store, server).run()
        val before = store.library.value
        val path = "${BASE}v1/topics/ml-systems/2026-11-29.json"
        server.replace(path, """{"schema": 1, "topic": "ml-systems", "date": "2026-11-29", "paper": []}""".toByteArray(), 0)

        val outcome = sync(store, server).run()

        assertEquals(Outcome.FAILED, outcome)
        assertEquals("ML systems: day 2026-11-29 failed: it has no list of papers. Other topics updated.", store.error())
        assertEquals(before.papers, store.library.value.papers)
        assertEquals(before.days, store.library.value.days)
    }

    @Test
    fun `a day file that does not match its hash is retried, and its topic saves nothing until it does while the other updates`() = runTest {
        val server = Server()
        val store = store()
        val path = "${BASE}v1/topics/ml-systems/2026-11-29.json"
        val good = server.files.getValue(path)
        server.files[path] = good.decodeToString().replace("\"importance\": 9", "\"importance\": 10").toByteArray()

        val first = sync(store, server).run()
        val afterMismatch = store.library.value
        server.files[path] = good
        val second = sync(store, server).run()

        assertEquals(Outcome.RETRY, first)
        assertEquals(
            "Partial refresh, will retry. ML systems: day 2026-11-29 failed: it does not match the checksum in the topic list. Other topics updated.",
            afterMismatch.lastError,
        )
        assertEquals(setOf("arxiv:2611.33515", "arxiv:2611.34776"), afterMismatch.papers.keys)
        assertEquals(setOf("ai-safety"), afterMismatch.papers.values.flatMap { it.ratings.keys }.toSet())
        assertEquals(listOf("ai-safety"), afterMismatch.days.map { it.topic })
        assertEquals(Outcome.COMPLETE, second)
        assertEquals(9, store.library.value.papers.getValue("arxiv:2611.34776").importance)
    }

    @Test
    fun `a day file the server replaced after the index was read is fetched again from a fresh index`() = runTest {
        val server = Server()
        val store = store()
        val path = "${BASE}v1/topics/ml-systems/2026-11-29.json"
        val newer = """{"schema": 1, "topic": "ml-systems", "date": "2026-11-29", "papers": [${entry("2611.34776", importance = 9)}]}""".toByteArray()
        server.during = { url -> if (url == path && !server.files.getValue(path).contentEquals(newer)) server.replace(path, newer, 1) }

        val outcome = sync(store, server).run()

        assertEquals(Outcome.COMPLETE, outcome)
        assertEquals(listOf(INDEX, "${BASE}v1/topics/ai-safety/2026-11-29.json", path, INDEX, path), server.requests)
        assertEquals(listOf("t-2611.34776"), store.library.value.papers.getValue("arxiv:2611.34776").ratings.getValue("ml-systems").tags)
        assertNull(store.library.value.lastError)
    }

    @Test
    fun `a day file that left the server after the index was read ends the refresh as a fresh index says`() = runTest {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        val old = LocalDate.of(2026, 10, 28)
        server.publish(mapOf((TOPIC to TODAY) to listOf(entry("today")), (TOPIC to old) to listOf(entry("old"))))
        server.during = { url -> if (url.endsWith("$old.json")) server.publish(mapOf((TOPIC to TODAY) to listOf(entry("today")))) }

        val outcome = sync(store, server).run()

        assertEquals(Outcome.COMPLETE, outcome)
        assertEquals(2, server.requests.count { it == INDEX })
        assertEquals(setOf("arxiv:today"), store.library.value.papers.keys)
        assertEquals(listOf(TODAY), store.library.value.days.map { it.date })
        assertNull(store.library.value.lastError)
    }

    @Test
    fun `a day file still missing from a fresh index is retried later, and the refresh prunes nothing`() = runTest {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        val old = LocalDate.of(2026, 10, 28)
        server.publish(mapOf((TOPIC to old) to listOf(entry("old"))))
        sync(store, server).run()
        server.publish(mapOf((TOPIC to TODAY) to listOf(entry("new"))))
        server.files.remove("${BASE}v1/topics/$TOPIC/$TODAY.json")
        server.requests.clear()

        val outcome = sync(store, server).run()

        assertEquals(Outcome.RETRY, outcome)
        assertEquals(2, server.requests.count { it == INDEX })
        assertEquals("Partial refresh, will retry. $TOPIC: day $TODAY failed: HTTP 404: Not Found.", store.error())
        assertEquals(setOf("arxiv:old"), store.library.value.papers.keys)
        assertEquals(listOf(old), store.library.value.days.map { it.date })
    }

    @Test
    fun `a topic with a day file the server cannot serve keeps all it held, and the other topic updates`() = runTest {
        val server = Server()
        val store = store(topics = setOf("ai-safety", TOPIC, "retired"))
        val old = LocalDate.of(2026, 11, 20)
        server.publish(mapOf(("ai-safety" to old) to listOf(entry("safety-old")), (TOPIC to old) to listOf(entry("systems-old"), entry("shared"))))
        sync(store, server).run()
        val before = store.library.value
        server.publish(
            mapOf(
                ("ai-safety" to TODAY) to listOf(entry("safety-new"), entry("shared", importance = 9)),
                (TOPIC to TODAY) to listOf(entry("systems-new")),
                (TOPIC to old) to listOf(entry("systems-old", importance = 9)),
            ),
        )
        server.files.remove("${BASE}v1/topics/$TOPIC/$TODAY.json")

        val outcome = sync(store, server).run()

        val library = store.library.value
        assertEquals(Outcome.RETRY, outcome)
        assertEquals(
            "Partial refresh, will retry. $TOPIC: day $TODAY failed: HTTP 404: Not Found. The server no longer lists retired. Other topics updated.",
            library.lastError,
        )
        assertEquals(before.days.filter { it.topic == TOPIC }, library.days.filter { it.topic == TOPIC })
        assertEquals(listOf(TODAY), library.days.filter { it.topic == "ai-safety" }.map { it.date })
        assertEquals(setOf("arxiv:safety-new", "arxiv:shared", "arxiv:systems-old"), library.papers.keys)
        assertEquals(before.papers.getValue("arxiv:systems-old"), library.papers.getValue("arxiv:systems-old"))
        assertEquals(mapOf("ai-safety" to 9, TOPIC to 5), library.papers.getValue("arxiv:shared").ratings.mapValues { it.value.importance })
    }

    @Test
    fun `a refresh that meets an error changes no day file it holds, even one it downloaded again`() = runTest {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        val old = LocalDate.of(2026, 11, 20)
        server.publish(mapOf((TOPIC to old) to listOf(entry("kept"), entry("dropped"))))
        sync(store, server).run()
        val before = store.library.value
        server.publish(mapOf((TOPIC to TODAY) to listOf(entry("new")), (TOPIC to old) to listOf(entry("kept", importance = 9))))
        server.failure = { url -> if (url.endsWith("$TODAY.json")) HttpException(503, null, "") else null }
        server.requests.clear()

        val outcome = sync(store, server).run()

        assertEquals(Outcome.RETRY, outcome)
        assertTrue(server.requests.toString(), server.requests.any { it.endsWith("$old.json") })
        assertEquals(before.papers, store.library.value.papers)
        assertEquals(before.days, store.library.value.days)
    }

    @Test
    fun `a refresh that runs out of time adds the new day files it got and replaces none it holds`() = runTest {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        server.publish(mapOf((TOPIC to TODAY) to listOf(entry("kept"), entry("dropped"))))
        sync(store, server).run()
        val before = store.library.value
        val slowDays = (1..10).associate { (TOPIC to TODAY.minusDays(it.toLong())) to listOf(entry("slow-$it")) }
        server.publish(mapOf((TOPIC to TODAY) to listOf(entry("kept", importance = 9))) + slowDays)
        server.during = { url -> if (url.endsWith(".json") && "slow" in server.files[url]?.decodeToString().orEmpty()) delay(59_000) }
        server.requests.clear()

        val outcome = sync(store, server).run()

        val library = store.library.value
        assertEquals(Outcome.RETRY, outcome)
        assertTrue(store.error(), "The refresh ran out of time." in store.error())
        assertTrue(server.requests.toString(), "${BASE}v1/topics/$TOPIC/$TODAY.json" in server.requests)
        assertEquals(before.papers, library.papers.filterKeys { it in before.papers })
        assertEquals((1..9).map { "arxiv:slow-$it" }.toSet(), library.papers.keys - before.papers.keys)
        assertEquals(before.days, library.days.filter { it.date == TODAY })
    }

    @Test
    fun `drops papers whose day files left the index unless the user liked, opened or was dealt them`() = runTest {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        val old = LocalDate.of(2026, 10, 28)
        server.publish(mapOf((TOPIC to old) to listOf("liked", "opened", "dealt", "dropped").map { entry(it) }))
        sync(store, server).run()
        val library = store.library.value.papers
        store.updateUser {
            Feed.open(Feed.like(it, library.getValue("arxiv:liked")), library.getValue("arxiv:opened")).copy(page = FeedPage(listOf("arxiv:dealt")))
        }
        server.publish(mapOf((TOPIC to TODAY) to listOf(entry("new"))))

        sync(store, server).run()

        val papers = store.library.value.papers
        assertEquals(setOf("arxiv:liked", "arxiv:opened", "arxiv:dealt", "arxiv:new"), papers.keys)
        assertEquals(setOf("arxiv:new"), papers.filterValues { it.ratings.isNotEmpty() }.keys)
        assertEquals("https://arxiv.org/pdf/liked", papers.getValue("arxiv:liked").pdfUrl)
        assertEquals(listOf(TODAY), store.library.value.days.map { it.date })
    }

    @Test
    fun `unsubscribing from a topic drops its ratings and its papers at the next refresh`() = runTest {
        val server = Server()
        val store = store()
        sync(store, server).run()

        store.updateUser { it.copy(subscription = it.subscription!!.copy(topics = setOf("ai-safety"))) }
        sync(store, server).run()

        val papers = store.library.value.papers
        assertEquals(setOf("arxiv:2611.33515", "arxiv:2611.34776"), papers.keys)
        assertEquals(setOf("ai-safety"), papers.getValue("arxiv:2611.34776").ratings.keys)
        assertEquals(listOf("ai-safety"), store.library.value.days.map { it.topic })
    }

    @Test
    fun `a subscription changed while a refresh runs is synced before it ends`() = runTest {
        val server = Server()
        val store = store(topics = setOf("ai-safety"))
        server.during = { url ->
            if (url == INDEX && server.requests.size == 1) store.updateUser { it.copy(subscription = it.subscription!!.copy(topics = setOf("ml-systems"))) }
        }

        assertEquals(Outcome.COMPLETE, sync(store, server).run())

        assertEquals(setOf("ml-systems"), store.library.value.papers.values.flatMap { it.ratings.keys }.toSet())
        assertEquals(2, server.requests.count { it == INDEX })
    }

    @Test
    fun `a topic subscribed to again while a refresh runs keeps all it held, even when every pass meets an error`() = runTest {
        val server = Server()
        val store = store(topics = setOf("ai-safety", TOPIC))
        val old = LocalDate.of(2026, 11, 20)
        server.publish(mapOf(("ai-safety" to old) to listOf(entry("safety-old")), (TOPIC to old) to listOf(entry("systems-old"))))
        sync(store, server).run()
        val before = store.library.value
        store.updateUser { it.copy(subscription = it.subscription!!.copy(topics = setOf("ai-safety"))) }
        server.publish(
            mapOf(
                ("ai-safety" to old) to listOf(entry("safety-old")),
                ("ai-safety" to TODAY) to listOf(entry("safety-new")),
                (TOPIC to old) to listOf(entry("systems-old")),
                (TOPIC to TODAY) to listOf(entry("systems-new")),
            ),
        )
        server.failure = { url -> if (url.endsWith("$TODAY.json")) HttpException(503, null, "") else null }
        server.requests.clear()
        server.during = { url ->
            if (url == INDEX && server.requests.size == 1) store.updateUser { it.copy(subscription = it.subscription!!.copy(topics = setOf("ai-safety", TOPIC))) }
        }

        assertEquals(Outcome.RETRY, sync(store, server).run())

        assertEquals(2, server.requests.count { it == INDEX })
        assertEquals(before.days, store.library.value.days)
        assertEquals(before.papers, store.library.value.papers)
    }

    @Test
    fun `every refresh records the subscription it ended on, whatever its outcome`() = runTest {
        val server = Server()
        val store = store(topics = setOf("ai-safety"))
        server.during = { url ->
            if (url == INDEX && server.requests.size == 1) store.updateUser { it.copy(subscription = it.subscription!!.copy(topics = setOf("ml-systems"))) }
        }

        sync(store, server).run()
        val afterChange = store.library.value.syncedSubscription
        server.files.clear()
        store.updateUser { it.copy(subscription = Subscription(BASE, setOf("ai-safety"))) }
        val failed = sync(store, server).run()

        assertEquals(Subscription(BASE, setOf("ml-systems")), afterChange)
        assertEquals(Outcome.FAILED, failed)
        assertEquals(Subscription(BASE, setOf("ai-safety")), store.library.value.syncedSubscription)
    }

    @Test
    fun `with no server set, a refresh asks nothing and reports nothing`() = runTest {
        val server = Server()
        val store = Store(File(folder.root, "fresh"))

        assertEquals(Outcome.COMPLETE, sync(store, server).run())

        assertEquals(emptyList<String>(), server.requests)
        assertNull(store.library.value.lastError)
    }

    @Test
    fun `offline, a refresh says no network, and its last try says no retry is coming`() = runTest {
        val server = Server().apply { failure = { UnknownHostException("catalog.test") } }
        val store = store()

        val first = sync(store, server).run()
        val afterFirst = store.error()
        val last = sync(store, server).run(retriesLeft = false)

        assertEquals(Outcome.RETRY, first)
        assertEquals("Partial refresh, will retry. Downloading the topic list failed: no network.", afterFirst)
        assertEquals(Outcome.PARTIAL, last)
        assertTrue(store.error(), store.error().startsWith("Partial refresh, no retries left.") && "tap Refresh" in store.error())
        assertNull(store.library.value.lastRefreshMillis)
    }

    @Test
    fun `a missing catalog fails the refresh, and a busy server is retried`() = runTest {
        val missing = Server().apply { files.clear() }
        val notFound = store(dir = "missing")
        var busy = 2
        val flaky = Server().apply { failure = { url -> if (url == INDEX && busy-- > 0) HttpException(503, null, "") else null } }

        assertEquals(Outcome.FAILED, sync(notFound, missing).run())
        assertEquals("Downloading the topic list failed: HTTP 404: Not Found.", notFound.error())
        assertEquals(Outcome.COMPLETE, sync(store(dir = "flaky"), flaky).run())
        assertEquals(3, flaky.requests.count { it == INDEX })
    }

    @Test
    fun `a refresh that runs out of time saves the day files it downloaded`() = runTest {
        val slowDays = (1..12).associate { (TOPIC to TODAY.minusDays(it.toLong())) to listOf(entry("slow-$it")) }
        val server = Server().apply {
            publish(mapOf(("ai-safety" to TODAY) to listOf(entry("fast"))) + slowDays)
            during = { url -> if (TOPIC in url) delay(59_000) }
        }
        val store = store(topics = setOf("ai-safety", TOPIC))

        val outcome = sync(store, server).run()

        assertEquals(Outcome.RETRY, outcome)
        assertEquals(CatalogSync.RUN_BUDGET_MILLIS, currentTime)
        assertTrue(store.error(), "The refresh ran out of time." in store.error())
        val saved = Store(File(folder.root, "store")).library.value
        assertEquals(listOf("ai-safety") + List(9) { TOPIC }, saved.days.map { it.topic })
        assertEquals(10, saved.papers.size)
    }

    @Test
    fun `a refresh that runs out of time saves each topic it finished, and only adds day files to the one it did not`() = runTest {
        val server = Server()
        val store = store(topics = setOf("ai-safety", TOPIC))
        val old = LocalDate.of(2026, 10, 20)
        server.publish(mapOf(("ai-safety" to old) to listOf(entry("safety-old")), (TOPIC to old) to listOf(entry("systems-old"))))
        sync(store, server).run()
        val before = store.library.value
        val slowDays = (1..10).associate { (TOPIC to TODAY.minusDays(it.toLong())) to listOf(entry("slow-$it")) }
        server.publish(mapOf(("ai-safety" to TODAY) to listOf(entry("safety-new"))) + slowDays)
        server.during = { url -> if (TOPIC in url) delay(59_000) }

        val outcome = sync(store, server).run()

        val library = store.library.value
        assertEquals(Outcome.RETRY, outcome)
        assertTrue(library.lastError, "The refresh ran out of time." in library.lastError.orEmpty())
        assertEquals(listOf(TODAY), library.days.filter { it.topic == "ai-safety" }.map { it.date })
        assertEquals(listOf(old) + (1..9).map { TODAY.minusDays(it.toLong()) }, library.days.filter { it.topic == TOPIC }.map { it.date })
        assertEquals(setOf("arxiv:safety-new", "arxiv:systems-old") + (1..9).map { "arxiv:slow-$it" }, library.papers.keys)
        assertEquals(before.papers.getValue("arxiv:systems-old"), library.papers.getValue("arxiv:systems-old"))
    }

    @Test
    fun `overlapping refreshes each end by their own retry decision`() = runTest {
        val server = Server().apply { failure = { UnknownHostException("catalog.test") } }
        val store = store()

        val lastTry = async { sync(store, server).run(retriesLeft = false) }
        delay(1_000)
        val firstTry = async { sync(store, server).run(retriesLeft = true) }

        assertEquals(Outcome.PARTIAL, lastTry.await())
        assertEquals(Outcome.RETRY, firstTry.await())
    }

    @Test(timeout = 20_000)
    fun `a page dealt while a refresh prunes never holds a pruned paper`() {
        val server = Server()
        val store = store(topics = setOf(TOPIC))
        server.publish(mapOf((TOPIC to LocalDate.of(2026, 10, 1)) to listOf(entry("old"))))
        runBlocking { sync(store, server).run() }
        server.publish(emptyMap())
        val dealing = CountDownLatch(1)
        val pruneWaiting = CountDownLatch(1)

        // The dealer reads the library and holds its write open until the refresh waits on that write or, if
        // nothing makes it wait, has finished.
        val dealer = thread {
            store.updateUser { user ->
                val papers = store.library.value.papers
                dealing.countDown()
                pruneWaiting.await()
                Feed.fillPage(user, papers, TODAY, Random(1))
            }
        }
        dealing.await()
        val refresh = thread { runBlocking { sync(store, server).run() } }
        val threads = ManagementFactory.getThreadMXBean()
        while (refresh.isAlive && threads.getThreadInfo(refresh.id)?.lockOwnerId != dealer.id) Thread.sleep(1)
        pruneWaiting.countDown()
        dealer.join()
        refresh.join()

        assertEquals(listOf("arxiv:old"), store.user.value.page.ids)
        assertEquals(setOf("arxiv:old"), store.library.value.papers.keys)
    }

    @Test
    fun `writes that cannot land keep the saved state in memory and on disk, end the run with a retry, and show each error`() = runTest {
        val dir = File(folder.root, "full")
        val store = Store(dir)
        store.updateUser { Feed.like(it, paper("arxiv:kept")).copy(subscription = Subscription(BASE, setOf("ai-safety"))) }
        val savedUser = store.user.value
        // A non-empty directory where a temp file must go fails every write, whatever the runner's permissions.
        listOf("user.json.tmp", "library.json.tmp").forEach { File(dir, "$it/block").apply { parentFile!!.mkdirs() }.writeText("") }

        val thrown = runCatching { store.updateUser { Feed.like(it, paper("arxiv:lost")) } }.exceptionOrNull()
        val outcome = sync(store, Server()).run()

        assertTrue("$thrown", thrown is IOException)
        assertEquals(savedUser, store.user.value)
        assertEquals(savedUser, Store(dir).user.value)
        assertNotNull(store.userError.value)
        assertEquals(Outcome.RETRY, outcome)
        assertTrue(store.library.value.papers.isEmpty())
        assertTrue(Store(dir).library.value.papers.isEmpty())
        assertNotNull(store.libraryError.value)
    }

    private companion object {
        const val BASE = "https://catalog.test/"
        const val INDEX = "${BASE}v1/index.json"
        val CODE = "tc" + "Kq7_x-Zb".repeat(16)
    }
}
