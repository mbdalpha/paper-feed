package dev.paperfeed.app

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.width
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.test.assertIsDisplayed
import androidx.compose.ui.test.assertIsNotDisplayed
import androidx.compose.ui.test.assertIsNotEnabled
import androidx.compose.ui.test.junit4.v2.createComposeRule
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.test.onAllNodesWithText
import androidx.compose.ui.test.onNodeWithText
import androidx.compose.ui.test.performClick
import androidx.compose.ui.text.TextLayoutResult
import androidx.compose.ui.unit.dp
import dev.paperfeed.Library
import dev.paperfeed.Paper
import dev.paperfeed.PaperState
import dev.paperfeed.Rating
import dev.paperfeed.Setup
import java.time.LocalDate
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test

class FeedScreenTest {
    @get:Rule val compose = createComposeRule()

    private val paper = Paper(
        id = "arxiv:2611.00001", source = "arxiv", title = "A short paper", abstract = "", authors = listOf("Ada"),
        categories = listOf("cs.LG"), published = LocalDate.of(2026, 11, 27), url = "https://arxiv.org/abs/2611.00001",
        pdfUrl = "https://arxiv.org/pdf/2611.00001",
        ratings = mapOf("ml-systems" to Rating(7, listOf("kv cache"), "It matters.", LocalDate.of(2026, 11, 27))),
    )

    @Composable
    private fun Feed(
        papers: List<Paper> = listOf(paper),
        progress: String? = null,
        retryAt: Long? = null,
        userError: String? = null,
        libraryError: String? = null,
        onCardsShown: (List<String>) -> Unit = {},
        onNextPage: (List<String>) -> Unit = {},
        onDismissUserError: () -> Unit = {},
        onDismissLibraryError: () -> Unit = {},
        onRefresh: () -> Unit = {},
        setup: Setup = Setup.READY,
        onRead: (Paper) -> Unit = {},
    ) = FeedScreen(
        library = Library(papers.associateBy { it.id }, lastError = "Partial refresh, will retry. Downloading the topic list failed: no network."),
        page = papers, unseenIds = papers.map { it.id }.toSet(), states = { PaperState() }, progress = progress, retryAt = retryAt,
        userError = userError, libraryError = libraryError, setup = setup,
        onRefresh = onRefresh, onLiked = {}, onSettings = {}, onCardsShown = onCardsShown, onNextPage = onNextPage,
        onDismissUserError = onDismissUserError, onDismissLibraryError = onDismissLibraryError, onRead = { read, _ -> onRead(read) },
        onLike = { _, _ -> }, onNotInterested = {},
    )

    /** The labels among [texts] that are cut off with an ellipsis. */
    private fun cut(texts: List<String>): List<String> = texts.flatMap { text ->
        compose.onAllNodesWithText(text, useUnmergedTree = true).fetchSemanticsNodes().filter { node ->
            val layouts = mutableListOf<TextLayoutResult>()
            node.config[SemanticsActions.GetTextLayoutResult].action!!.invoke(layouts)
            layouts.single().isLineEllipsized(0)
        }.map { it.config[SemanticsProperties.Text].single().text }
    }

    @Test
    fun threeShortCardsFitAndTheNextLongCardWaits() {
        val papers = (1..3).map { paper.copy(id = "short-$it", title = "Short paper $it") } +
            paper.copy(id = "long", title = "Long paper " + "with a long title ".repeat(20))
        var shown = emptyList<String>()
        var turned = emptyList<String>()
        compose.setContent {
            Box(Modifier.height(660.dp)) {
                Feed(papers = papers, onCardsShown = { shown = it }, onNextPage = { turned = it })
            }
        }

        (1..3).forEach { compose.onNodeWithText("Short paper $it").assertIsDisplayed() }
        compose.onNodeWithText("Long paper", substring = true).assertIsNotDisplayed()
        compose.onNodeWithText("Next page").performClick()
        assertEquals(papers.take(3).map { it.id }, shown)
        assertEquals(shown, turned)
    }

    @Test
    fun aPageTooShortForOneCardStillShowsTheCardThatCountsAsSeen() {
        var shown = emptyList<String>()
        compose.setContent { Box(Modifier.height(260.dp)) { Feed(onNextPage = { shown = it }) } }

        compose.onNodeWithText(paper.title).assertIsDisplayed()
        compose.onNodeWithText("Next page").performClick()
        assertEquals(listOf(paper.id), shown)
    }

    @Test
    fun eachFilesSaveErrorStaysUntilItsOwnTap() {
        var userError by mutableStateOf<String?>("Could not save your last change.")
        var libraryError by mutableStateOf<String?>("Could not save the new papers.")
        val dismissed = mutableListOf<String>()
        compose.setContent {
            Feed(
                userError = userError,
                libraryError = libraryError,
                onDismissUserError = { dismissed += "user"; userError = null },
                onDismissLibraryError = { dismissed += "library"; libraryError = null },
            )
        }

        compose.onNodeWithText("your last change", substring = true).performClick()
        compose.onNodeWithText("the new papers", substring = true).performClick()

        compose.onNodeWithText("Tap to dismiss", substring = true).assertDoesNotExist()
        assertEquals(listOf("user", "library"), dismissed)
    }

    @Test
    fun aRefreshWaitingToRetrySaysWhenAndOffersRetryNow() {
        var taps = 0
        compose.setContent { Feed(retryAt = System.currentTimeMillis() + 90_000, onRefresh = { taps++ }) }

        compose.onNodeWithText("Retrying in ~2 min. Partial refresh, will retry. Downloading the topic list failed: no network.").assertIsDisplayed()
        compose.onNodeWithText("Retry now").performClick()

        assertEquals(1, taps)
    }

    @Test
    fun aRunningRefreshOffersNoRetryAndKeepsRefreshOff() {
        var taps = 0
        compose.setContent { Feed(progress = "Downloading the topic list…", onRefresh = { taps++ }) }

        compose.onNodeWithText("Downloading the topic list…").assertIsDisplayed()
        compose.onNodeWithText("Retry now").assertDoesNotExist()
        compose.onNodeWithText("Refresh").assertIsNotEnabled().performClick()

        assertEquals(0, taps)
    }

    @Test
    fun aPaperWithNoPdfOffersItsPageInstead() {
        val page = paper.copy(id = "openalex:W1", source = "openalex", title = "A journal paper", url = "https://doi.org/10.1/x", pdfUrl = null)
        val read = mutableListOf<String>()
        compose.setContent { Feed(papers = listOf(paper, page), onRead = { read += it.id }) }

        compose.onNodeWithText("Open page").performClick()
        compose.onNodeWithText("Read").performClick()

        assertEquals(listOf("openalex:W1", paper.id), read)
    }

    @Test
    fun withNoServerTheFeedAsksForOneAndRefreshStaysOff() {
        var taps = 0
        compose.setContent { Feed(papers = emptyList(), setup = Setup.NO_SERVER, onRefresh = { taps++ }) }

        compose.onNodeWithText("Set up your server").assertIsDisplayed()
        compose.onNodeWithText("No server set", substring = true).assertIsDisplayed()
        compose.onNodeWithText("Settings").assertIsDisplayed()
        compose.onNodeWithText("Refresh").assertIsNotEnabled().performClick()
        assertEquals(0, taps)
    }

    @Test
    fun noButtonLabelIsCutOffOnANarrowPhone() {
        val page = paper.copy(id = "openalex:W1", title = "A journal paper", pdfUrl = null)
        compose.setContent { Box(Modifier.width(320.dp)) { Feed(papers = listOf(page), retryAt = System.currentTimeMillis() + 90_000) } }

        val labels = listOf("Open page", "Like", "Not for me", "Liked", "Settings", "Retry now", "Next page")
        labels.forEach { compose.onNodeWithText(it, useUnmergedTree = true).assertIsDisplayed() }
        assertEquals(emptyList<String>(), cut(labels))
        val rows = listOf("Liked", "Next page").map { compose.onNodeWithText(it, useUnmergedTree = true).fetchSemanticsNode().boundsInRoot.top }
        assertTrue("the feed buttons sit on one row: $rows", rows.distinct().size > 1)
    }
}
