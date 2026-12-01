package dev.paperfeed.app

import android.content.Context
import androidx.concurrent.futures.CallbackToFutureAdapter
import androidx.lifecycle.LiveData
import androidx.lifecycle.MutableLiveData
import androidx.test.platform.app.InstrumentationRegistry
import androidx.work.Configuration
import androidx.work.ListenableWorker
import androidx.work.Operation
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerFactory
import androidx.work.WorkerParameters
import androidx.work.testing.SynchronousExecutor
import androidx.work.testing.TestListenableWorkerBuilder
import androidx.work.testing.WorkManagerTestInitHelper
import com.google.common.util.concurrent.ListenableFuture
import dev.paperfeed.CatalogSync
import dev.paperfeed.Http
import dev.paperfeed.Store
import dev.paperfeed.Subscription
import java.io.File
import java.io.IOException
import java.net.UnknownHostException
import java.util.Collections
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test

/**
 * The refresh triggers against WorkManager's test runtime. Each catalog sync is recorded with the
 * message it found, the one the try before it left.
 */
class RefreshTest {
    private val app = InstrumentationRegistry.getInstrumentation().targetContext.applicationContext as PaperFeedApp
    private val store = Store(File(app.cacheDir, "refresh-test").apply { deleteRecursively() }).apply {
        updateUser { it.copy(subscription = Subscription("https://catalog.test/", setOf("ai-safety"))) }
    }
    private val runs: MutableList<String> = Collections.synchronizedList(mutableListOf())
    @Volatile private var network: Http = offline

    @Before
    fun useTestWorkManager() {
        // The app queued its daily refresh when it started. Drop it so only this test's refreshes run.
        WorkManager.getInstance(app).cancelAllWork().result.get()
        val factory = object : WorkerFactory() {
            override fun createWorker(appContext: Context, workerClassName: String, workerParameters: WorkerParameters) =
                if (workerClassName == RefreshWorker::class.java.name) {
                    RefreshWorker(appContext, workerParameters) { runs += message(); CatalogSync(store, network) }
                } else {
                    null
                }
        }
        WorkManagerTestInitHelper.initializeTestWorkManager(
            app,
            Configuration.Builder().setWorkerFactory(factory).setExecutor(SynchronousExecutor()).build(),
        )
    }

    private fun pending(until: (WorkInfo?) -> Boolean): WorkInfo? = runBlocking { withTimeout(10_000) { app.pendingRefresh().first(until) } }

    private fun message() = store.library.value.lastError.orEmpty()

    /** Runs each retry of the refresh as soon as it waits, until the refresh ends. */
    private fun retryUntilDone() {
        val driver = WorkManagerTestInitHelper.getTestDriver(app)!!
        var retries = 0
        while (true) {
            val waiting = pending { it == null || it.state == WorkInfo.State.ENQUEUED && it.runAttemptCount > retries } ?: return
            driver.setInitialDelayMet(waiting.id)
            retries = waiting.runAttemptCount
        }
    }

    @Test
    fun triggersAndTheButtonWhileARefreshRunsLeaveThatOneRefreshAndItsProgressAlone() {
        val indexAnswers = CompletableDeferred<Unit>()
        network = Http {
            indexAnswers.await()
            """{"schema": 1, "topics": [{"id": "ai-safety", "days": []}]}""".toByteArray()
        }
        app.requestRefresh()
        val running = pending { it?.state == WorkInfo.State.RUNNING && it.progress.getString(RefreshWorker.STEP) == "Downloading the topic list…" }!!

        app.requestRefresh()
        runBlocking { app.refreshNow() }
        val daily = runBlocking { TestListenableWorkerBuilder<DailyRefreshWorker>(app).build().doWork() }
        val afterTriggers = pending { true }!!
        indexAnswers.complete(Unit)
        pending { it == null }

        assertEquals(ListenableWorker.Result.success(), daily)
        assertEquals(running.id, afterTriggers.id)
        assertEquals(WorkInfo.State.RUNNING, afterTriggers.state)
        assertEquals("Downloading the topic list…", afterTriggers.progress.getString(RefreshWorker.STEP))
        assertEquals(1, runs.size)
        assertEquals("", message())
    }

    @Test
    fun eachTryTellsWhetherAnotherComesAndANewRefreshGetsRetriesOfItsOwn() {
        app.requestRefresh()
        retryUntilDone()
        val afterLastTry = message()
        runBlocking { app.refreshNow() }
        retryUntilDone()

        val tries = RefreshWorker.MAX_RETRIES + 1
        assertEquals(runs.toString(), 2 * tries, runs.size)
        runs.chunked(tries).forEach { run ->
            assertTrue(run.toString(), run.drop(1).all { it.startsWith("Partial refresh, will retry.") && "no network" in it })
        }
        // Nothing waited to retry after the last try, and the Refresh button then started a new refresh.
        assertTrue(afterLastTry, afterLastTry.startsWith("Partial refresh, no retries left.") && "tap Refresh" in afterLastTry)
        assertEquals(afterLastTry, runs[tries])
    }

    @Test
    fun retryNowDuringABackoffStartsANewRefreshAtOnce() {
        app.requestRefresh()
        val waiting = pending { it?.state == WorkInfo.State.ENQUEUED && it.runAttemptCount == 1 }!!

        runBlocking { app.refreshNow(waiting) }
        val next = pending { it != null && it.id != waiting.id && it.state == WorkInfo.State.ENQUEUED }!!
        runBlocking { app.refreshNow(waiting) }

        assertEquals(runs.toString(), 2, runs.size)
        assertEquals(next.id, pending { true }?.id)
        assertEquals(1, next.runAttemptCount)
    }

    @Test
    fun aSaveTheLastRefreshMissedGetsOneMoreRefreshOnceNoneIsPending() {
        network = Http { """{"schema": 1, "topics": [{"id": "ai-safety", "days": []}, {"id": "ml-systems", "days": []}]}""".toByteArray() }
        runBlocking { CatalogSync(store, network).run() }
        // The save landed after that refresh last read the subscription, so its own request was dropped.
        val saved = Subscription("https://catalog.test/", setOf("ml-systems"))
        store.updateUser { it.copy(subscription = saved) }

        val watcher = CoroutineScope(Dispatchers.Default).launch { app.refreshWhenBehind(store) }
        try {
            runBlocking { withTimeout(10_000) { store.library.first { it.syncedSubscription == saved } } }
            pending { it == null }
        } finally {
            runBlocking { watcher.cancelAndJoin() }
        }

        assertEquals(1, runs.size)
    }

    @Test
    fun aDailyRefreshThatCannotQueueTheRefreshTriesAgainLater() {
        val failed = object : Operation {
            override fun getState(): LiveData<Operation.State> = MutableLiveData(Operation.State.FAILURE(IOException("disk full")))
            override fun getResult(): ListenableFuture<Operation.State.SUCCESS> =
                CallbackToFutureAdapter.getFuture { completer ->
                    completer.setException(IOException("disk full"))
                    "failed refresh enqueue"
                }
        }
        val factory = object : WorkerFactory() {
            override fun createWorker(appContext: Context, workerClassName: String, workerParameters: WorkerParameters) =
                DailyRefreshWorker(appContext, workerParameters) { failed }
        }

        val worker = TestListenableWorkerBuilder<DailyRefreshWorker>(app).setWorkerFactory(factory).build()
        val result = runBlocking { worker.doWork() }

        assertEquals(ListenableWorker.Result.retry(), result)
    }

    private companion object {
        val offline = Http { url -> throw UnknownHostException(url) }
    }
}
