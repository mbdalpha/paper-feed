package dev.paperfeed

import kotlin.random.Random
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class RankingTest {

    @Test
    fun `importance orders the feed on day one`() {
        val pool = listOf(paper("low", importance = 3), paper("high", importance = 9), paper("mid", importance = 6))

        val page = Ranking.page(pool, Profile(), TODAY, BestOnly, size = 3)

        assertEquals(listOf("high", "mid", "low"), page.map { it.id })
    }

    @Test
    fun `learned weights overtake importance after two dozen engagements`() {
        val inference = paper("inference", importance = 9, topic = "inference")
        val safety = paper("safety", importance = 6, topic = "safety")
        val readSafetyPapers = (1..4).map { paper("read-$it", topic = "safety") }

        fun engageWith(papers: List<Paper>): UserState = papers.fold(UserState()) { state, read ->
            (0 until 5).fold(Feed.open(state, read)) { acc, page -> Feed.pageViewed(acc, read, page, pageCount = 20) }
        }

        val afterSix = engageWith(readSafetyPapers.take(1))
        val afterTwentyFour = engageWith(readSafetyPapers)

        fun leader(state: UserState) = Ranking.page(listOf(inference, safety), state.profile, TODAY, BestOnly, size = 1).single().id
        assertEquals("inference", leader(UserState()))
        assertEquals("inference", leader(afterSix))
        assertEquals("safety", leader(afterTwentyFour))
    }

    @Test
    fun `a newer paper outranks an older one of equal importance`() {
        val fresh = paper("fresh", published = TODAY.minusDays(2))
        val stale = paper("stale", published = TODAY.minusDays(12))

        assertTrue(Ranking.score(fresh, Profile(), TODAY) > Ranking.score(stale, Profile(), TODAY))
    }

    @Test
    fun `a shown paper does not come back while unseen papers remain`() {
        val shown = paper("shown", importance = 10)
        val pool = listOf(shown, paper("a", importance = 2), paper("b", importance = 1))
        val profile = Profile(seenCount = mapOf("shown" to 1))
        val rng = Random(42)

        val picks = (1..2000).map { Ranking.pick(pool, profile, TODAY, rng).id }

        assertFalse("shown" in picks)
        assertEquals("shown", Ranking.pick(listOf(shown), profile, TODAY, rng).id)
    }

    @Test
    fun `a shown paper stays out while unseen ones remain, however much its features earned`() {
        val star = paper("star", importance = 10, tags = listOf("favorite"))
        val pool = listOf(star, paper("a", importance = 1), paper("b", importance = 1))
        val profile = Profile(weights = mapOf("tag:favorite" to 1_000_000.0), seenCount = mapOf("star" to 1))
        val rng = Random(42)

        val picks = (1..2000).map { Ranking.pick(pool, profile, TODAY, rng).id }.toSet()

        assertEquals(setOf("a", "b"), picks)
    }

    @Test
    fun `papers shown once come back before papers shown twice`() {
        val pool = listOf(paper("twice", importance = 10), paper("once", importance = 1))
        val profile = Profile(seenCount = mapOf("twice" to 2, "once" to 1))

        val picks = (1..500).map { Ranking.pick(pool, profile, TODAY, Random(it)).id }.toSet()

        assertEquals(setOf("once"), picks)
    }

    @Test
    fun `picks favor high scores and still explore the bottom`() {
        val pool = listOf(10, 8, 6, 4, 2).map { paper("p$it", importance = it) }
        val rng = Random(7)
        val draws = 20_000

        val counts = (1..draws).map { Ranking.pick(pool, Profile(), TODAY, rng).id }.groupingBy { it }.eachCount()
        val shares = pool.map { (counts[it.id] ?: 0).toDouble() / draws }

        assertTrue("best share ${shares[0]}", shares[0] in 0.58..0.65)
        assertTrue("worst share ${shares[4]}", shares[4] in 0.02..0.06)
        assertEquals(shares.sortedDescending(), shares)
    }

    @Test
    fun `the same seed deals the same page`() {
        val pool = (1..30).map { paper("p$it", importance = 1 + it % 10) }

        assertEquals(
            Ranking.page(pool, Profile(), TODAY, Random(3), size = 4),
            Ranking.page(pool, Profile(), TODAY, Random(3), size = 4),
        )
    }

    @Test
    fun `a page never repeats a paper`() {
        val pool = (1..6).map { paper("p$it") }

        val page = Ranking.page(pool, Profile(), TODAY, Random(11), size = 6)

        assertEquals(pool.map { it.id }.toSet(), page.map { it.id }.toSet())
    }

    @Test
    fun `a paper in several topics ranks by its highest importance and learns through every topic and tag`() {
        val both = paper("both", importance = 3, topic = "ai-safety", tags = listOf("speculative decoding"))
            .let { it.copy(ratings = it.ratings + ("ml-systems" to Rating(9, listOf("speculative decoding", "kv cache"), "w", TODAY))) }

        val opened = Feed.engage(UserState(), both, Engagement.OPEN).profile.weights

        assertEquals(Ranking.score(paper("nine", importance = 9), Profile(), TODAY), Ranking.score(both, Profile(), TODAY), 0.0)
        assertEquals(
            setOf("topic:ai-safety", "topic:ml-systems", "tag:speculative decoding", "tag:kv cache", "cat:cat-both", "author:author-both", "source:arxiv"),
            opened.keys,
        )
    }

    @Test
    fun `only four authors of a large collaboration become features`() {
        val big = paper("big", authors = (1..200).map { "A$it" })

        val weights = Feed.engage(UserState(), big, Engagement.OPEN).profile.weights

        assertEquals(setOf("author:A1", "author:A2", "author:A3", "author:A200"), weights.keys.filter { it.startsWith("author:") }.toSet())
    }
}
