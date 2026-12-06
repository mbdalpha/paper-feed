package dev.paperfeed.app

import android.content.ActivityNotFoundException
import android.content.Intent
import android.graphics.Color
import android.net.Uri
import android.os.Bundle
import android.util.Log
import android.view.KeyEvent
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.SystemBarStyle
import androidx.activity.compose.BackHandler
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.lifecycle.lifecycleScope
import androidx.work.WorkInfo
import dev.paperfeed.Catalog
import dev.paperfeed.CatalogIndex
import dev.paperfeed.CatalogSync
import dev.paperfeed.Feed
import dev.paperfeed.Paper
import dev.paperfeed.Setup
import dev.paperfeed.Store
import dev.paperfeed.TailcatHttp
import dev.paperfeed.UrlHttp
import dev.paperfeed.UserState
import dev.paperfeed.retrying
import dev.paperfeed.withCatalogHttp
import java.io.IOException
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import kotlin.random.Random
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

private sealed interface Screen {
    data object Feed : Screen
    data object Liked : Screen
    data object Settings : Screen
    data class Reader(val id: String, val back: Screen) : Screen
}

class MainActivity : ComponentActivity() {
    private val pageKeys = PageKeys()
    private val userWrites = Dispatchers.IO.limitedParallelism(1)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        enableEdgeToEdge(
            statusBarStyle = SystemBarStyle.light(Color.WHITE, Color.WHITE),
            navigationBarStyle = SystemBarStyle.light(Color.WHITE, Color.WHITE),
        )
        val app = paperFeed
        lifecycleScope.launch {
            val store = app.store()
            if (store.user.value.setup == Setup.READY && !refreshedToday(store.library.value.lastRefreshMillis)) {
                app.requestRefresh()
            }
            app.refreshWhenBehind(store)
        }
        setContent {
            InkTheme {
                val store by produceState<Store?>(null) { value = app.store() }
                store?.let { App(app, it) }
            }
        }
    }

    override fun onKeyDown(keyCode: Int, event: KeyEvent): Boolean =
        pageKeys.down(keyCode, event.repeatCount) || super.onKeyDown(keyCode, event)

    override fun onKeyUp(keyCode: Int, event: KeyEvent): Boolean = pageKeys.up(keyCode) || super.onKeyUp(keyCode, event)

    @Composable
    private fun App(app: PaperFeedApp, store: Store) {
        val library by store.library.collectAsState()
        val user by store.user.collectAsState()
        val refresh by remember { app.pendingRefresh() }.collectAsState(null)
        val progress = refresh?.takeIf { it.state == WorkInfo.State.RUNNING }?.let { it.progress.getString(RefreshWorker.STEP) ?: "Refreshing…" }
        val retry = refresh?.takeIf { it.state == WorkInfo.State.ENQUEUED && it.runAttemptCount > 0 }
        val userError by store.userError.collectAsState()
        val libraryError by store.libraryError.collectAsState()
        var screen by remember { mutableStateOf<Screen>(Screen.Feed) }
        val pageIds = user.page.ids
        val page = pageIds.mapNotNull { library.papers[it] }

        /**
         * Applies [change] to the user state off the main thread. A failed save keeps the old state,
         * and the store shows the error. The change runs under the store's write lock, so it can read
         * the current library and no refresh can prune a paper it is about to deal.
         */
        fun act(change: (UserState) -> UserState) {
            lifecycleScope.launch(userWrites) {
                try {
                    store.updateUser(change)
                } catch (e: IOException) {
                    Log.w("PaperFeed", "could not save the user state", e)
                }
            }
        }
        LaunchedEffect(library.papers, pageIds, user.subscription) {
            if (page.size < Feed.MAX_PAGE_SIZE && library.papers.values.any { it.id !in pageIds && Feed.isCandidate(user, it) }) {
                act { state -> Feed.fillPage(state, store.library.value.papers, LocalDate.now(), Random) }
            }
        }
        /** Opens the PDF in the reader, or the paper's web page when it has no PDF. */
        fun read(paper: Paper, back: Screen) {
            if (paper.pdfUrl != null) {
                screen = Screen.Reader(paper.id, back)
                return
            }
            try {
                startActivity(Intent(Intent.ACTION_VIEW, Uri.parse(paper.url)))
                act { Feed.open(it, paper) }
            } catch (e: ActivityNotFoundException) {
                Toast.makeText(this, "No app here can open web pages.", Toast.LENGTH_LONG).show()
            }
        }
        BackHandler(enabled = screen != Screen.Feed) {
            screen = (screen as? Screen.Reader)?.back ?: Screen.Feed
        }

        Box(Modifier.fillMaxSize().background(Ink.white)) {
            when (val current = screen) {
                Screen.Feed -> Box(Modifier.safeDrawingPadding()) {
                    FeedScreen(
                        library = library,
                        page = page,
                        unseenIds = user.page.unseen,
                        states = user::of,
                        progress = progress,
                        retryAt = retry?.nextScheduleTimeMillis,
                        userError = userError,
                        libraryError = libraryError,
                        setup = user.setup,
                        onRefresh = {
                            lifecycleScope.launch {
                                try {
                                    app.refreshNow(retry)
                                } catch (e: CancellationException) {
                                    throw e
                                } catch (e: Exception) {
                                    Log.w("PaperFeed", "could not queue the refresh", e)
                                    store.libraryError.value = "Could not start the refresh."
                                }
                            }
                        },
                        onLiked = { screen = Screen.Liked },
                        onSettings = { screen = Screen.Settings },
                        onCardsShown = { shown -> act { Feed.recordShown(it, shown, pageIds) } },
                        onNextPage = { shown ->
                            act { Feed.nextPage(it, store.library.value.papers, LocalDate.now(), Random, pageIds, shown) }
                        },
                        onDismissUserError = { store.userError.value = null },
                        onDismissLibraryError = { store.libraryError.value = null },
                        onRead = { paper, shown ->
                            if (shown.any { it in user.page.unseen }) act { Feed.recordShown(it, shown, pageIds) }
                            read(paper, Screen.Feed)
                        },
                        onLike = { paper, shown -> act { Feed.like(Feed.recordShown(it, shown, pageIds), paper) } },
                        onNotInterested = { paper -> act { Feed.notInterested(it, paper) } },
                    )
                }
                Screen.Liked -> Box(Modifier.safeDrawingPadding()) {
                    LikedScreen(
                        liked = library.papers.values.filter { user.of(it.id).liked }.sortedByDescending { it.published },
                        onOpen = { read(it, Screen.Liked) },
                        onBack = { screen = Screen.Feed },
                    )
                }
                Screen.Settings -> Box(Modifier.safeDrawingPadding()) {
                    SettingsScreen(
                        subscription = user.subscription,
                        loadIndex = ::loadIndex,
                        onSave = { subscription ->
                            lifecycleScope.launch(userWrites) {
                                try {
                                    store.updateUser { it.copy(subscription = subscription) }
                                    app.subscriptionSaved()
                                    app.requestRefresh()
                                } catch (e: IOException) {
                                    Log.w("PaperFeed", "could not save the subscription", e)
                                }
                            }
                            screen = Screen.Feed
                        },
                        onBack = { screen = Screen.Feed },
                    )
                }
                is Screen.Reader -> {
                    val paper = library.papers[current.id]
                    val pdfUrl = paper?.pdfUrl
                    if (paper == null || pdfUrl == null) {
                        LaunchedEffect(current) { screen = current.back }
                    } else {
                        ReaderScreen(
                            paper = paper,
                            pdfUrl = pdfUrl,
                            state = user.of(paper.id),
                            pdfs = store.pdfs,
                            cropPages = user.cropPages,
                            userError = userError,
                            pageKeys = pageKeys,
                            onOpened = { act { Feed.open(it, paper) } },
                            onPageViewed = { index, count -> act { Feed.pageViewed(it, paper, index, count) } },
                            onLike = { act { Feed.like(it, paper) } },
                            onToggleCrop = { act { it.copy(cropPages = !it.cropPages) } },
                            onDismissError = { store.userError.value = null },
                            onBack = { screen = current.back },
                        )
                    }
                }
            }
        }
    }

    /** Downloads the index of [server], through a Tailcat session of its own when [server] is a pairing code. */
    private suspend fun loadIndex(server: String): CatalogIndex {
        val bytes = withContext(Dispatchers.IO) {
            withCatalogHttp(server, UrlHttp, ::TailcatHttp) { base, http -> retrying(CatalogSync.RETRY, Random) { http.get(Catalog.indexUrl(base)) } }
        }
        return withContext(Dispatchers.Default) { Catalog.parseIndex(bytes) }
    }

    private fun refreshedToday(millis: Long?): Boolean =
        millis != null && Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault()).toLocalDate() == LocalDate.now()
}
