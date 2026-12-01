package dev.paperfeed

import kotlin.random.Random
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class FeedTest {
    private val solo = paper("solo", tags = listOf("speculative decoding"), categories = listOf("cs.LG"), authors = listOf("Ada"))
    private val soloFeatures = listOf("topic:$TOPIC", "tag:speculative decoding", "cat:cs.LG", "author:Ada", "source:arxiv")

    private fun UserState.weightsOf(features: List<String>) = features.map { profile.weights[it] ?: 0.0 }
    private fun UserState.weightOf(paper: Paper) = profile.weights["tag:tag-${paper.id}"] ?: 0.0
    private fun turn(state: UserState, library: Map<String, Paper>, shown: List<String> = state.page.ids, seed: Int = 5) =
        Feed.nextPage(state, library, TODAY, Random(seed), state.page.ids, shown)

    @Test
    fun `opening adds 75 to every feature once`() {
        val state = Feed.open(Feed.open(SUBSCRIBED, solo), solo)

        assertEquals(List(5) { 75.0 }, state.weightsOf(soloFeatures))
        assertTrue(state.of("solo").opened)
    }

    @Test
    fun `a like is worth 50 plus 4 per post since the last like, then the count resets`() {
        val library = (1..4).map { paper("p$it") }.associateBy { it.id }
        val dealt = Feed.fillPage(SUBSCRIBED, library, TODAY, Random(1))
        val target = library.getValue(dealt.page.ids.first())

        val visible = Feed.recordShown(dealt, dealt.page.ids.take(2))
        val liked = Feed.like(visible, target)
        val likedTwice = Feed.like(liked, target)

        assertEquals(0, dealt.profile.postsSinceLastLike)
        assertEquals(2, visible.profile.postsSinceLastLike)
        assertEquals(58.0, liked.weightOf(target), 0.0)
        assertEquals(0, liked.profile.postsSinceLastLike)
        assertEquals(liked, likedTwice)
    }

    @Test
    fun `untouched cards count as skipped when the page turns`() {
        val library = (1..8).map { paper("p$it") }.associateBy { it.id }
        val first = Feed.fillPage(SUBSCRIBED, library, TODAY, Random(5))
        val opened = library.getValue(first.page.ids[0])

        val second = turn(Feed.open(first, opened), library)

        assertEquals(75.0, second.weightOf(opened), 0.0)
        first.page.ids.drop(1).forEach { assertEquals(-5.0, second.weightOf(library.getValue(it)), 0.0) }
        assertTrue(first.page.ids.none { it in second.page.ids })
        first.page.ids.forEach { assertEquals(1, second.profile.seenCount[it]) }
    }

    @Test
    fun `cards that do not fit lead the next page, with no skip and no second count`() {
        val library = (1..9).map { paper("p$it") }.associateBy { it.id }
        val tall = Feed.fillPage(SUBSCRIBED, library, TODAY, Random(5))
        val shown = tall.page.ids.take(3)
        val hidden = tall.page.ids.last()

        val next = turn(tall, library, shown)

        assertEquals(hidden, next.page.ids.first())
        assertEquals(4, next.page.ids.size)
        assertTrue(next.page.ids.none { it in shown })
        assertEquals(0.0, next.weightOf(library.getValue(hidden)), 0.0)
        assertEquals(null, next.profile.seenCount[hidden])
        shown.forEach { assertEquals(-5.0, next.weightOf(library.getValue(it)), 0.0) }
        assertEquals(3, next.profile.postsSinceLastLike)
        val revealed = Feed.recordShown(next, listOf(hidden))
        assertEquals(1, revealed.profile.seenCount[hidden])
        assertEquals(4, revealed.profile.postsSinceLastLike)
        assertEquals(revealed, Feed.recordShown(revealed, listOf(hidden)))
    }

    @Test
    fun `a touched card stays touched if it is hidden and carried over`() {
        val library = (1..9).map { paper("p$it") }.associateBy { it.id }
        val page = Feed.fillPage(SUBSCRIBED, library, TODAY, Random(5))
        val hidden = library.getValue(page.page.ids.last())
        val opened = Feed.open(Feed.recordShown(page, page.page.ids), hidden)

        val next = turn(opened, library, opened.page.ids.take(3))
        val afterHidden = turn(next, library, listOf(hidden.id))

        assertEquals(hidden.id, next.page.ids.first())
        assertEquals(75.0, afterHidden.weightOf(hidden), 0.0)
        assertEquals(1, afterHidden.profile.seenCount[hidden.id])
    }

    @Test
    fun `a tap on an old page also turns after it was filled`() {
        val library = (1..6).map { paper("p$it") }.associateBy { it.id }
        val old = SUBSCRIBED.copy(profile = Profile(seenCount = mapOf("p1" to 1, "p2" to 1)), page = FeedPage(listOf("p1", "p2")))
        val opened = Feed.open(old, library.getValue("p1"))

        val filled = Feed.fillPage(opened, library, TODAY, Random(5))

        assertEquals(old.page.ids, filled.page.ids.take(2))
        assertEquals(4, filled.page.ids.distinct().size)
        assertEquals(opened.page.touched, filled.page.touched)
        assertEquals(opened.profile.weights, filled.profile.weights)
        assertEquals(1, filled.profile.seenCount["p1"])
        assertEquals(1, filled.profile.seenCount["p2"])
        val afterTap = Feed.nextPage(filled, library, TODAY, Random(5), old.page.ids, old.page.ids)
        assertEquals(filled.page.ids.drop(2), afterTap.page.ids.take(2))
        assertEquals(75.0, afterTap.weightOf(library.getValue("p1")), 0.0)
        assertEquals(-5.0, afterTap.weightOf(library.getValue("p2")), 0.0)
        assertEquals(null, afterTap.profile.seenCount[filled.page.ids[2]])
    }

    @Test
    fun `a tap still turns after filling a restored page with a missing paper`() {
        val library = (1..9).map { paper("p$it") }.associateBy { it.id }
        val shown = listOf("p1", "p2", "p3")
        val restored = SUBSCRIBED.copy(
            profile = Profile(seenCount = shown.associateWith { 1 }),
            page = FeedPage(listOf("pruned") + shown),
        )
        val filled = Feed.fillPage(restored, library, TODAY, Random(5))
        val added = filled.page.ids.last()

        val next = Feed.nextPage(filled, library, TODAY, Random(5), restored.page.ids, shown)

        assertEquals(4, next.page.ids.size)
        assertEquals(added, next.page.ids.first())
        assertTrue(next.page.ids.toString(), next.page.ids.none { it in shown })
        shown.forEach { assertEquals(-5.0, next.weightOf(library.getValue(it)), 0.0) }
    }

    @Test
    fun `a missing card still counts the first time it reappears`() {
        val returning = paper("returning")
        val page = Feed.fillPage(SUBSCRIBED, mapOf(returning.id to returning), TODAY, Random(5))
        val replacement = paper("replacement")
        val filled = Feed.fillPage(page, mapOf(replacement.id to replacement), TODAY, Random(5))

        val shown = Feed.recordShown(filled, listOf(returning.id))

        assertEquals(1, shown.profile.seenCount[returning.id])
        assertEquals(1, shown.profile.postsSinceLastLike)
    }

    @Test
    fun `liking an already liked card marks it touched without a second bonus`() {
        val target = paper("t")
        val other = paper("o")
        val library = listOf(target, other, paper("n1"), paper("n2")).associateBy { it.id }
        val resurfaced = Feed.like(SUBSCRIBED, target).copy(page = FeedPage(listOf("t", "o")))

        val next = turn(Feed.like(resurfaced, target), library, seed = 1)

        assertEquals(50.0, next.weightOf(target), 0.0)
        assertEquals(-5.0, next.weightOf(other), 0.0)
    }

    @Test
    fun `page reads earn 10 per new page up to 100, and the last page earns 100 once`() {
        val pages = listOf(0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11)
        val reading = pages.fold(SUBSCRIBED) { state, page -> Feed.pageViewed(state, solo, page, pageCount = 30) }
        val finished = Feed.pageViewed(Feed.pageViewed(reading, solo, 29, 30), solo, 29, 30)

        assertEquals(100.0, reading.weightsOf(soloFeatures).first(), 0.0)
        assertEquals(200.0, finished.weightsOf(soloFeatures).first(), 0.0)
        assertTrue(finished.of("solo").finished)
        assertEquals(29, finished.of("solo").lastPage)
    }

    @Test
    fun `not interested costs 150 and removes the paper from later pages`() {
        val library = (1..5).map { paper("p$it", importance = 10 - it) }.associateBy { it.id }
        val dismissed = Feed.notInterested(SUBSCRIBED, library.getValue("p1"))

        assertEquals(-150.0, dismissed.weightOf(library.getValue("p1")), 0.0)
        val first = Feed.fillPage(dismissed, library, TODAY, Random(9))
        val pages = generateSequence(first) { turn(it, library, seed = 9) }.take(5).toList()
        assertFalse(pages.any { "p1" in it.page.ids })
    }

    @Test
    fun `pages deal only papers rated in a subscribed topic`() {
        val library = listOf(paper("kept"), paper("other", topic = "ai-safety"), paper("unrated").copy(ratings = emptyMap())).associateBy { it.id }

        val dealt = Feed.fillPage(SUBSCRIBED, library, TODAY, Random(1))
        val unsubscribed = Feed.fillPage(SUBSCRIBED.copy(subscription = null), library, TODAY, Random(1))

        assertEquals(listOf("kept"), dealt.page.ids)
        assertEquals(emptyList<String>(), unsubscribed.page.ids)
    }

    @Test
    fun `skip and like points follow the table`() {
        assertEquals(-5, Engagement.SKIP.points(0))
        assertEquals(75, Engagement.OPEN.points(0))
        assertEquals(50 + 4 * 7, Engagement.LIKE.points(7))
        assertEquals(10, Engagement.PAGE_READ.points(0))
        assertEquals(100, Engagement.FINISHED.points(0))
        assertEquals(-150, Engagement.NOT_INTERESTED.points(3))
    }
}
