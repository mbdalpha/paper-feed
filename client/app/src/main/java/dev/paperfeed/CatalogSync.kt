package dev.paperfeed

import java.io.IOException
import java.net.ConnectException
import java.net.SocketTimeoutException
import java.net.UnknownHostException
import java.time.LocalDate
import kotlin.random.Random
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.withTimeoutOrNull

/**
 * How a refresh ended: everything done, something left that a retry can finish, something left
 * with no retry to come (the next daily refresh tries again), or a failure a retry cannot fix.
 */
enum class Outcome { COMPLETE, RETRY, PARTIAL, FAILED }

/**
 * Brings the library in line with the user's catalog subscription: downloads the index, then each
 * subscribed day file whose hash differs from the copy the library holds, merges the papers by
 * ID, and drops what left the index. Safe to rerun from wherever a run stopped, since every step
 * compares the saved library with the index. If the user changes the subscription while it runs,
 * it syncs again. Each topic saves only once every change to it is downloaded, so a topic that
 * meets an error keeps its old day files and ratings while the others update. A run that runs out
 * of time still adds the day files the library did not hold, so a catalog too big for one run
 * lands over the retries. Only the refresh worker runs it.
 */
class CatalogSync(
    private val store: Store,
    private val web: Http,
    private val now: () -> Long = System::currentTimeMillis,
    private val random: Random = Random.Default,
    private val openTunnel: (code: String) -> TunnelHttp = ::TailcatHttp,
) {
    /**
     * A [NOTE] only informs the user. [STALE] means a day file the index listed was gone or had
     * another hash, as when the server publishes during the refresh: the refresh reads the index
     * again once, and after that a [STALE] problem counts as [RETRY].
     */
    private enum class Severity { NOTE, STALE, RETRY, FAIL }

    private class Problem(val message: String, val severity: Severity)

    /**
     * The subscription the run is syncing, the days its current pass's index lists, and every day
     * file the run downloaded. [wanted] is null until that index arrives. A file is kept by its
     * index entry, so a pass reuses one an earlier pass got when the fresh index lists it unchanged.
     */
    private class Pending(var subscription: Subscription) {
        var wanted: List<CatalogDay>? = null
        val downloaded = mutableMapOf<CatalogDay, DayFile>()

        /** The downloaded day files the current pass's index lists. */
        val files: List<Pair<CatalogDay, DayFile>> get() = wanted.orEmpty().mapNotNull { day -> downloaded[day]?.let { day to it } }
    }

    /**
     * Syncs, telling [report] each step as it starts, and saves how it went. The whole run stops
     * after [RUN_BUDGET_MILLIS] and adds the new day files it downloaded, so WorkManager never
     * stops it first. On the worker's last try [retriesLeft] is false, so an unfinished refresh
     * ends [Outcome.PARTIAL]. With no server set there is nothing to do.
     */
    suspend fun run(retriesLeft: Boolean = true, report: suspend (String) -> Unit = {}): Outcome {
        val pending = Pending(store.user.value.subscription ?: return Outcome.COMPLETE)
        val problems = mutableListOf<Problem>()
        if (withTimeoutOrNull(RUN_BUDGET_MILLIS) { syncUntilSettled(pending, problems, report) } == null) {
            problems += Problem("The refresh ran out of time.", Severity.RETRY)
            saveTopics(pending, problems, timedOut = true)
        }
        return finish(pending.subscription, problems, retriesLeft)
    }

    private suspend fun syncUntilSettled(pending: Pending, problems: MutableList<Problem>, report: suspend (String) -> Unit) {
        var reloaded = false
        while (true) {
            val subscription = store.user.value.subscription ?: return
            pending.subscription = subscription
            pending.wanted = null
            problems.clear()
            download(subscription, pending, problems, report)
            saveTopics(pending, problems, timedOut = false)
            if (problems.any { it.severity == Severity.STALE } && !reloaded) {
                reloaded = true
            } else if (store.user.value.subscription == subscription) {
                return
            }
        }
    }

    private suspend fun download(subscription: Subscription, pending: Pending, problems: MutableList<Problem>, report: suspend (String) -> Unit) {
        report("Downloading the topic list…")
        attempt("Connecting to the server", problems) {
            withCatalogHttp(subscription.server, web, openTunnel) { base, http -> download(subscription, base, http, pending, problems, report) }
        }
    }

    private suspend fun download(
        subscription: Subscription,
        base: String,
        http: Http,
        pending: Pending,
        problems: MutableList<Problem>,
        report: suspend (String) -> Unit,
    ) {
        val index = attempt("Downloading the topic list", problems) {
            Catalog.parseIndex(retrying(RETRY, random) { http.get(Catalog.indexUrl(base)) })
        } ?: return
        val topics = index.topics.filter { it.id in subscription.topics }
        val gone = subscription.topics - topics.map { it.id }.toSet()
        if (gone.isNotEmpty()) problems += Problem("The server no longer lists ${gone.sorted().joinToString(", ")}.", Severity.NOTE)
        val wanted = topics.flatMap { it.days }
        pending.wanted = wanted
        val held = store.library.value.days.associate { (it.topic to it.date) to it.sha256 }
        val changed = wanted.filter { held[it.topic to it.date] != it.sha256 }
        val missing = changed.filter { it !in pending.downloaded }
        val names = topics.associate { it.id to it.name }
        missing.forEachIndexed { i, day ->
            report("Downloading day file ${i + 1} of ${missing.size}…")
            pending.downloaded[day] = attempt("${names[day.topic]}: day ${day.date}", problems, ::dayFileSeverity) {
                Catalog.parseDayFile(retrying(RETRY, random) { http.get(Catalog.dayUrl(base, day)) }, day, base)
            } ?: return@forEachIndexed
        }
        changed.forEach { day ->
            val skipped = pending.downloaded[day]?.skipped ?: 0
            if (skipped > 0) problems += Problem("Skipped $skipped unusable papers in ${Catalog.label(day)}.", Severity.NOTE)
        }
    }

    /** Runs [block], reporting a failure as a problem of the severity [classify] gives it, so the refresh goes on. */
    private suspend fun <T> attempt(
        step: String,
        problems: MutableList<Problem>,
        classify: (Exception) -> Severity = ::severity,
        block: suspend () -> T,
    ): T? =
        try {
            block()
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            problems += Problem(describe(step, e), classify(e))
            null
        }

    /**
     * Saves each topic of the pass whose changed day files all arrived: replaces their ratings
     * with the downloaded ones and drops what left the index, including the topics the user
     * subscribed to neither when the pass began nor now. A topic still missing a day file keeps its
     * day files and ratings, and after [timedOut] only gains the day files it did not hold. Reads
     * the user state inside the library write, so a topic subscribed to again during the pass keeps
     * what it holds, and since a paper can only be liked from the feed page or after opening it, a
     * like that is still being saved cannot lose its paper.
     */
    private fun saveTopics(pending: Pending, problems: MutableList<Problem>, timedOut: Boolean) {
        val wanted = pending.wanted ?: return
        val held = store.library.value.days.associate { (it.topic to it.date) to it.sha256 }
        val unfinished = wanted.filter { held[it.topic to it.date] != it.sha256 && it !in pending.downloaded }.map { it.topic }.toSet()
        val (finished, rest) = pending.files.partition { (day, _) -> day.topic !in unfinished }
        if (!timedOut && unfinished.isNotEmpty() && wanted.any { it.topic !in unfinished }) {
            problems += Problem("Other topics updated.", Severity.NOTE)
        }
        save(problems) { library ->
            val user = store.user.value
            val subscribedSince = user.subscription?.topics.orEmpty() - pending.subscription.topics
            finished.fold(library) { merged, (day, file) -> merged.withDay(day, file) }
                .let { if (timedOut) it.withNewDays(rest) else it }
                .retain(wanted, unfinished + subscribedSince) { id -> user.of(id).liked || user.of(id).opened || id in user.page.ids }
        }
    }

    private fun save(problems: MutableList<Problem>, change: (Library) -> Library) {
        try {
            store.updateLibrary(change)
        } catch (e: IOException) {
            problems += Problem(describe("Saving the papers", e), Severity.RETRY)
        }
    }

    private fun finish(synced: Subscription, problems: List<Problem>, retriesLeft: Boolean): Outcome {
        val unfinished = if (retriesLeft) Outcome.RETRY else Outcome.PARTIAL
        val outcome = when {
            problems.any { it.severity == Severity.FAIL } -> Outcome.FAILED
            problems.all { it.severity == Severity.NOTE } -> Outcome.COMPLETE
            else -> unfinished
        }
        // Failures first, so the feed's two-line notice names a failed topic before any note.
        val messages = problems.sortedBy { it.severity == Severity.NOTE }.joinToString(" ") { it.message }.ifEmpty { null }
        try {
            store.updateLibrary { library ->
                library.copy(
                    lastRefreshMillis = if (outcome == Outcome.COMPLETE) now() else library.lastRefreshMillis,
                    lastError = when (outcome) {
                        Outcome.RETRY -> "Partial refresh, will retry. $messages"
                        Outcome.PARTIAL -> "Partial refresh, no retries left. $messages The daily refresh tries again, or tap Refresh."
                        else -> messages
                    },
                    syncedSubscription = synced,
                )
            }
        } catch (e: IOException) {
            return unfinished
        }
        return outcome
    }

    companion object {
        /** WorkManager stops a worker after 10 minutes. The run stops at 9, leaving time to save. */
        const val RUN_BUDGET_MILLIS = 540_000L
        val RETRY = RetryPolicy(attempts = 3, baseDelayMillis = 2_000, requestTimeoutMillis = 60_000)

        private fun severity(e: Exception) = if (e is CatalogException || e is HttpException && !e.transient) Severity.FAIL else Severity.RETRY

        /** A day file the index listed that is gone or hashes to another value: a cut download, or the server published since. */
        private fun dayFileSeverity(e: Exception) =
            if (e is ChecksumException || e is HttpException && e.code == 404) Severity.STALE else severity(e)

        fun describe(step: String, e: Exception): String = when (e) {
            is UnknownHostException, is ConnectException -> "$step failed: no network."
            is SocketTimeoutException -> "$step failed: the server timed out."
            else -> "$step failed: ${e.message ?: e.javaClass.simpleName}".let { if (it.endsWith('.')) it else "$it." }
        }
    }
}

/** Replaces [day]'s ratings with those in [file], and takes each of its papers' details from it. */
internal fun Library.withDay(day: CatalogDay, file: DayFile): Library {
    val merged = papers.mapValues { (_, paper) ->
        paper.copy(ratings = paper.ratings.filterNot { (topic, rating) -> topic == day.topic && rating.day == day.date })
    }.toMutableMap()
    file.papers.forEach { paper -> merged[paper.id] = paper.copy(ratings = merged[paper.id]?.ratings.orEmpty() + paper.ratings) }
    val synced = days.filterNot { it.topic == day.topic && it.date == day.date } + SyncedDay(day.topic, day.date, day.sha256)
    return copy(papers = merged, days = synced)
}

/** Adds the papers and ratings of the [files] whose day the library does not hold, and leaves every day it holds as it is. */
internal fun Library.withNewDays(files: List<Pair<CatalogDay, DayFile>>): Library {
    val held = days.map { it.topic to it.date }.toSet()
    return files.filter { (day, _) -> (day.topic to day.date) !in held }.fold(this) { merged, (day, file) -> merged.withDay(day, file) }
}

/**
 * Keeps only the ratings from [wanted] day files, except that the [untouched] topics keep all of
 * theirs, and the papers that still have a rating or that [keep] holds: the ones the user liked,
 * opened or has on the feed page.
 */
internal fun Library.retain(wanted: List<CatalogDay>, untouched: Set<String>, keep: (String) -> Boolean): Library {
    val listed = wanted.map { it.topic to it.date }.toSet()
    fun kept(topic: String, date: LocalDate) = topic in untouched || (topic to date) in listed
    val rated = papers.mapValues { (_, paper) -> paper.copy(ratings = paper.ratings.filter { (topic, rating) -> kept(topic, rating.day) }) }
    return copy(
        papers = rated.filterValues { it.ratings.isNotEmpty() || keep(it.id) },
        days = days.filter { kept(it.topic, it.date) },
    )
}
