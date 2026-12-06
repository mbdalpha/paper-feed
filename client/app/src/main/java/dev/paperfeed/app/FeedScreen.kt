package dev.paperfeed.app

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.paperfeed.Feed
import dev.paperfeed.Library
import dev.paperfeed.Paper
import dev.paperfeed.PaperState
import dev.paperfeed.Setup
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import kotlinx.coroutines.delay

private val CARD_GAP = 8.dp

private fun setupNotice(setup: Setup): String? = when (setup) {
    Setup.NO_SERVER -> "No server set. Tap Settings to enter your server and pick topics."
    Setup.NO_TOPICS -> "No topics picked. Tap Settings to pick topics."
    Setup.READY -> null
}

@Composable
fun FeedScreen(
    library: Library,
    page: List<Paper>,
    unseenIds: Set<String>,
    states: (String) -> PaperState,
    progress: String?,
    retryAt: Long?,
    userError: String?,
    libraryError: String?,
    setup: Setup,
    onRefresh: () -> Unit,
    onLiked: () -> Unit,
    onSettings: () -> Unit,
    onCardsShown: (List<String>) -> Unit,
    onNextPage: (List<String>) -> Unit,
    onDismissUserError: () -> Unit,
    onDismissLibraryError: () -> Unit,
    onRead: (Paper, List<String>) -> Unit,
    onLike: (Paper, List<String>) -> Unit,
    onNotInterested: (Paper) -> Unit,
) {
    var shownCount by remember(page) { mutableIntStateOf(0) }
    fun shownIds() = page.take(shownCount).map { it.id }
    LaunchedEffect(page, shownCount, unseenIds) {
        val shown = shownIds()
        if (shown.any { it in unseenIds }) onCardsShown(shown)
    }
    Column(Modifier.fillMaxSize().padding(horizontal = 12.dp, vertical = 8.dp)) {
        Text(refreshLine(library), style = Ink.small, maxLines = 1, overflow = TextOverflow.Ellipsis)
        // A save error stays until it is tapped away. The user file's shows before the library's.
        val (notice, dismiss) = when {
            userError != null -> "$userError Tap to dismiss." to onDismissUserError
            progress != null -> progress to null
            libraryError != null -> "$libraryError Tap to dismiss." to onDismissLibraryError
            setup != Setup.READY -> setupNotice(setup) to null
            retryAt != null -> "${retryNotice(retryAt)} ${library.lastError.orEmpty()}" to null
            else -> library.lastError to null
        }
        Text(
            notice.orEmpty(),
            style = Ink.small.copy(fontWeight = FontWeight.Bold),
            minLines = 2,
            maxLines = 2,
            overflow = TextOverflow.Ellipsis,
            modifier = Modifier.clickable(enabled = dismiss != null, interactionSource = null, indication = null) { dismiss?.invoke() },
        )
        Spacer(Modifier.height(CARD_GAP))

        FitPage(
            items = page.take(Feed.MAX_PAGE_SIZE),
            key = { it.id },
            gap = CARD_GAP,
            onFit = { shownCount = it },
            modifier = Modifier.weight(1f).fillMaxWidth(),
            empty = {
                when (setup) {
                    Setup.NO_SERVER -> Column(horizontalAlignment = Alignment.CenterHorizontally) {
                        Text("Set up your server", style = Ink.heading)
                        Text("Tap Settings, paste your Paper Feed server's pairing code or enter its address, and pick your topics.", style = Ink.body)
                    }
                    Setup.NO_TOPICS -> Text("Pick your topics in Settings.", style = Ink.body)
                    Setup.READY -> Text(if (library.papers.isEmpty()) "No papers yet. Tap Refresh." else "No more papers. Refresh tomorrow.", style = Ink.body)
                }
            },
            item = { paper ->
                PaperCard(
                    paper, states(paper.id),
                    onRead = { onRead(paper, shownIds()) },
                    onLike = { onLike(paper, shownIds()) },
                    onNotInterested = { onNotInterested(paper) },
                )
            },
        )

        Spacer(Modifier.height(CARD_GAP))
        ButtonRow(Modifier.fillMaxWidth()) {
            InkButton("Liked", onLiked)
            InkButton("Settings", onSettings)
            InkButton(if (retryAt != null) "Retry now" else "Refresh", onRefresh, enabled = progress == null && setup == Setup.READY)
            InkButton("Next page", { onNextPage(shownIds()) }, enabled = page.isNotEmpty())
        }
    }
}

@Composable
private fun PaperCard(
    paper: Paper,
    state: PaperState,
    onRead: () -> Unit,
    onLike: () -> Unit,
    onNotInterested: () -> Unit,
) {
    Column(Modifier.fillMaxWidth().border(2.dp, Ink.black).padding(horizontal = 10.dp, vertical = 8.dp)) {
        paper.importance?.let { importance ->
            Row(verticalAlignment = Alignment.CenterVertically) {
                Text(
                    "$importance",
                    style = Ink.small.copy(fontWeight = FontWeight.Bold),
                    color = Ink.white,
                    modifier = Modifier.background(Ink.black).padding(horizontal = 6.dp),
                )
                Spacer(Modifier.width(8.dp))
                Text(
                    (paper.ranked.map { it.key } + paper.tags).joinToString(" · "),
                    style = Ink.small,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
            }
        }
        Text(paper.title, style = Ink.title, maxLines = 3, overflow = TextOverflow.Ellipsis)
        paper.ranked.firstOrNull()?.let { Text(it.value.why, style = Ink.body, maxLines = 3, overflow = TextOverflow.Ellipsis) }
        if (paper.authors.isNotEmpty()) Text(authorLine(paper.authors), style = Ink.small, maxLines = 1, overflow = TextOverflow.Ellipsis)
        Spacer(Modifier.height(6.dp))
        if (state.notInterested) {
            Text("Not for me.", style = Ink.label)
        } else {
            ButtonRow(Modifier.fillMaxWidth()) {
                InkButton(readLabel(paper, state), onRead)
                InkButton(if (state.liked) "Liked" else "Like", onLike, filled = state.liked)
                InkButton("Not for me", onNotInterested)
            }
        }
    }
}

private fun readLabel(paper: Paper, state: PaperState) = when {
    paper.pdfUrl == null -> "Open page"
    state.opened -> "Reopen"
    else -> "Read"
}

internal fun authorLine(authors: List<String>): String = when {
    authors.size <= 3 -> authors.joinToString(", ")
    else -> authors.take(3).joinToString(", ") + " et al."
}

@Composable
private fun retryNotice(retryAt: Long): String {
    val now by produceState(System.currentTimeMillis(), retryAt) {
        while (true) {
            value = System.currentTimeMillis()
            delay(15_000)
        }
    }
    val minutes = (retryAt - now + 59_999) / 60_000
    return if (minutes > 0) "Retrying in ~$minutes min." else "Retrying soon."
}

private fun refreshLine(library: Library): String {
    val millis = library.lastRefreshMillis ?: return "Never fully refreshed · ${library.papers.size} papers"
    val time = DateTimeFormatter.ofPattern("EEE d MMM, HH:mm").format(Instant.ofEpochMilli(millis).atZone(ZoneId.systemDefault()))
    return "Refreshed $time · ${library.papers.size} papers"
}
