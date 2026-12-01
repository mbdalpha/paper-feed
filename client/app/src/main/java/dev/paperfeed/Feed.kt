package dev.paperfeed

import java.time.LocalDate
import kotlin.random.Random

enum class Engagement(private val base: Int, private val perPostSinceLastLike: Int = 0) {
    SKIP(-5),
    OPEN(75),
    LIKE(50, perPostSinceLastLike = 4),
    PAGE_READ(10),
    FINISHED(100),
    NOT_INTERESTED(-150);

    fun points(postsSinceLastLike: Int): Int = base + perPostSinceLastLike * postsSinceLastLike

    companion object {
        const val PAGE_READ_CAP = 100
    }
}

object Feed {
    const val MAX_PAGE_SIZE = 4

    fun open(state: UserState, paper: Paper): UserState {
        if (state.of(paper.id).opened) return state.touch(paper)
        return engage(state, paper, Engagement.OPEN).update(paper) { it.copy(opened = true) }.touch(paper)
    }

    fun like(state: UserState, paper: Paper): UserState {
        if (state.of(paper.id).liked) return state.touch(paper)
        return engage(state, paper, Engagement.LIKE).update(paper) { it.copy(liked = true) }.touch(paper)
    }

    fun notInterested(state: UserState, paper: Paper): UserState {
        if (state.of(paper.id).notInterested) return state
        return engage(state, paper, Engagement.NOT_INTERESTED).update(paper) { it.copy(notInterested = true) }.touch(paper)
    }

    fun pageViewed(state: UserState, paper: Paper, page: Int, pageCount: Int): UserState {
        val before = state.of(paper.id)
        val rewardedPages = Engagement.PAGE_READ_CAP / Engagement.PAGE_READ.points(0)
        val isLast = page == pageCount - 1
        var next = state
        if (page !in before.pagesRead && before.pagesRead.size < rewardedPages) {
            next = engage(next, paper, Engagement.PAGE_READ)
        }
        if (isLast && !before.finished) next = engage(next, paper, Engagement.FINISHED)
        return next.update(paper) {
            it.copy(pagesRead = it.pagesRead + page, finished = it.finished || isLast, lastPage = page)
        }
    }

    /**
     * Turns the page the user tapped, even if it was filled further while the tap was queued.
     */
    fun nextPage(
        state: UserState,
        library: Map<String, Paper>,
        today: LocalDate,
        rng: Random,
        pageIds: List<String>,
        shownIds: List<String>,
    ): UserState {
        if (shownIds.isEmpty() || !state.page.startsWith(pageIds)) return state
        val ids = state.page.ids.filter { it in library }
        val skipped = ids.filter { it in shownIds && it !in state.page.touched }.map(library::getValue)
        val afterSkips = skipped.fold(recordShown(state, shownIds)) { acc, paper -> engage(acc, paper, Engagement.SKIP) }
        val remaining = ids.filter { it !in shownIds && !state.of(it).notInterested }
        val page = FeedPage(remaining, state.page.touched intersect remaining, afterSkips.page.unseen intersect remaining)
        return fillPage(afterSkips.copy(page = page), library, today, rng)
    }

    fun fillPage(state: UserState, library: Map<String, Paper>, today: LocalDate, rng: Random): UserState {
        val ids = state.page.ids.filter { it in library }
        if (ids.size == MAX_PAGE_SIZE) return state
        val candidates = library.values.filter { isCandidate(state, it) && it.id !in ids }
        val dealt = Ranking.page(candidates, state.profile, today, rng, MAX_PAGE_SIZE - ids.size).map { it.id }
        // Keep the old IDs until the page turns so queued taps still match the page they came from.
        return state.copy(page = state.page.copy(ids = state.page.ids + dealt, unseen = state.page.unseen + dealt))
    }

    /** Whether [paper] may be dealt: rated in a topic the user subscribes to, and not dismissed. */
    fun isCandidate(state: UserState, paper: Paper): Boolean =
        !state.of(paper.id).notInterested && paper.ratings.keys.any { it in state.subscription?.topics.orEmpty() }

    fun recordShown(state: UserState, shownIds: List<String>, pageIds: List<String> = state.page.ids): UserState {
        if (!state.page.startsWith(pageIds)) return state
        val newlyShown = state.page.unseen intersect shownIds
        if (newlyShown.isEmpty()) return state
        val profile = state.profile
        val seen = profile.seenCount.toMutableMap()
        newlyShown.forEach { seen[it] = (seen[it] ?: 0) + 1 }
        return state.copy(
            profile = profile.copy(seenCount = seen, postsSinceLastLike = profile.postsSinceLastLike + newlyShown.size),
            page = state.page.copy(unseen = state.page.unseen - newlyShown),
        )
    }

    private fun FeedPage.startsWith(pageIds: List<String>): Boolean = ids.take(pageIds.size) == pageIds

    fun engage(state: UserState, paper: Paper, engagement: Engagement): UserState {
        val profile = state.profile
        val points = engagement.points(profile.postsSinceLastLike).toDouble()
        val weights = profile.weights.toMutableMap()
        Ranking.features(paper).forEach { weights[it] = (weights[it] ?: 0.0) + points }
        val posts = if (engagement == Engagement.LIKE) 0 else profile.postsSinceLastLike
        return state.copy(profile = profile.copy(weights = weights, postsSinceLastLike = posts))
    }

    private fun UserState.update(paper: Paper, change: (PaperState) -> PaperState): UserState =
        copy(papers = papers + (paper.id to change(of(paper.id))))

    private fun UserState.touch(paper: Paper): UserState =
        if (paper.id in page.ids) copy(page = page.copy(touched = page.touched + paper.id)) else this
}
