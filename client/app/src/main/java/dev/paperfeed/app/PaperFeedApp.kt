package dev.paperfeed.app

import android.app.Application
import android.content.Context
import androidx.work.BackoffPolicy
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.Operation
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkInfo
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.await
import androidx.work.workDataOf
import dev.paperfeed.CatalogSync
import dev.paperfeed.Outcome
import dev.paperfeed.Store
import dev.paperfeed.Subscription
import dev.paperfeed.UrlHttp
import java.util.UUID
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

class PaperFeedApp : Application() {
    private val loadedStore by lazy { Store(filesDir) }
    private val refreshStart = Mutex()
    private val catchUp = CatchUp()

    /** The saved state. The first call reads the files and the PDF folder, so it runs on an IO thread, never the main thread. */
    suspend fun store(): Store = withContext(Dispatchers.IO) { loadedStore }

    suspend fun sync(): CatalogSync = CatalogSync(store(), UrlHttp)

    override fun onCreate() {
        super.onCreate()
        val workManager = WorkManager.getInstance(this)
        // Cancel refreshes queued under the name used in v4.
        workManager.cancelUniqueWork("refresh-now")
        val daily = PeriodicWorkRequestBuilder<DailyRefreshWorker>(1, TimeUnit.DAYS)
            .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
            .build()
        workManager.enqueueUniquePeriodicWork("daily-refresh", ExistingPeriodicWorkPolicy.UPDATE, daily)
    }

    /**
     * Starts the refresh unless one is running or waiting to retry, so every trigger shares one run.
     * The refresh needs no network, so a tap offline fails its first request and says "no network".
     */
    fun requestRefresh(): Operation = enqueueRefresh(ExistingWorkPolicy.KEEP)

    /**
     * The Refresh button: starts a new refresh at once in place of one waiting to retry, and does
     * nothing while one runs. A refresh holds the same lock before it starts, in [mayStart], so the
     * refresh this replaces cannot start in between and run beside the new one.
     */
    suspend fun refreshNow(retry: WorkInfo? = null) = refreshStart.withLock {
        val pending = pendingRefresh().first()
        val policy = when {
            retry == null -> ExistingWorkPolicy.KEEP
            pending?.state == WorkInfo.State.ENQUEUED && pending.id == retry.id &&
                pending.runAttemptCount == retry.runAttemptCount -> ExistingWorkPolicy.REPLACE
            else -> return@withLock
        }
        // Keep the lock until WorkManager commits the enqueue, even if the activity closes.
        withContext(NonCancellable) { enqueueRefresh(policy).await() }
    }

    /** Tells [refreshWhenBehind] that Settings saved a subscription, so a refresh that misses it is caught up. */
    fun subscriptionSaved() = catchUp.saved()

    /**
     * Requests a refresh when none is pending and the last one worked from another subscription
     * than the saved one, as [CatchUp] decides. A Settings save that lands after a running refresh
     * last read the subscription, but before WorkManager marks that refresh finished, has its own
     * request dropped, and this makes up for it once the refresh ends.
     */
    suspend fun refreshWhenBehind(store: Store) {
        pendingRefresh().filter { it == null }.collect {
            if (catchUp.due(store.user.value.subscription, store.library.value.syncedSubscription)) requestRefresh()
        }
    }

    /** Whether the refresh [id] may run, false when [refreshNow] replaced it before it started. */
    suspend fun mayStart(id: UUID): Boolean = refreshStart.withLock {
        WorkManager.getInstance(this).getWorkInfoByIdFlow(id).first()?.state == WorkInfo.State.RUNNING
    }

    private fun enqueueRefresh(policy: ExistingWorkPolicy): Operation {
        val request = OneTimeWorkRequestBuilder<RefreshWorker>()
            .setBackoffCriteria(BackoffPolicy.EXPONENTIAL, 1, TimeUnit.MINUTES)
            .build()
        return WorkManager.getInstance(this).enqueueUniqueWork(REFRESH, policy, request)
    }

    /** The refresh that is running or waiting to retry, or null when there is none. */
    fun pendingRefresh(): Flow<WorkInfo?> =
        WorkManager.getInstance(this).getWorkInfosForUniqueWorkFlow(REFRESH).map { works -> works.firstOrNull { !it.state.isFinished } }

    private companion object {
        const val REFRESH = "refresh"
    }
}

val Context.paperFeed: PaperFeedApp get() = applicationContext as PaperFeedApp

/**
 * Whether a refresh is due to catch up with the [saved] subscription, once no refresh is pending
 * and the last one [synced] another. It is due once after each save the refresh falls behind on,
 * and once after the app starts, counted by [saved] calls. A refresh that cannot record what it
 * synced, as on a full disk, would otherwise be queued again each time it ends, each time with
 * new retries. Nothing is due with no subscription saved, since a refresh then has nothing to
 * sync and records nothing.
 */
class CatchUp {
    private var revision = 0
    private var queuedAt = -1

    @Synchronized
    fun saved() {
        revision++
    }

    @Synchronized
    fun due(saved: Subscription?, synced: Subscription?): Boolean {
        if (saved == null || saved == synced || revision == queuedAt) return false
        queuedAt = revision
        return true
    }
}

/** Starts the refresh once a day, when there is a network, and tries again later if the refresh could not be queued. */
class DailyRefreshWorker(
    context: Context,
    params: WorkerParameters,
    private val requestRefresh: () -> Operation,
) : CoroutineWorker(context, params) {
    constructor(context: Context, params: WorkerParameters) : this(context, params, context.paperFeed::requestRefresh)

    override suspend fun doWork(): Result =
        try {
            requestRefresh().await()
            Result.success()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            Result.retry()
        }
}

/**
 * The refresh, and the only caller of the catalog sync. An unfinished refresh retries with backoff up
 * to [MAX_RETRIES] times, counted by this work's own attempts. The last try tells the sync, so
 * the feed says no retry is coming, and ends in success. A failure that retrying cannot fix stays on
 * screen. Each step it starts is its progress, which the feed shows while it runs.
 */
class RefreshWorker(
    context: Context,
    params: WorkerParameters,
    private val sync: suspend () -> CatalogSync,
) : CoroutineWorker(context, params) {
    constructor(context: Context, params: WorkerParameters) : this(context, params, { context.paperFeed.sync() })

    override suspend fun doWork(): Result {
        if (!applicationContext.paperFeed.mayStart(id)) return Result.failure()
        return when (sync().run(retriesLeft = runAttemptCount < MAX_RETRIES) { setProgress(workDataOf(STEP to it)) }) {
            Outcome.COMPLETE, Outcome.PARTIAL -> Result.success()
            Outcome.RETRY -> Result.retry()
            Outcome.FAILED -> Result.failure()
        }
    }

    companion object {
        const val STEP = "step"
        const val MAX_RETRIES = 3
    }
}
