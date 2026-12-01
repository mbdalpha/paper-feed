package dev.paperfeed

import java.time.LocalDate
import java.time.temporal.ChronoUnit
import kotlin.random.Random

/**
 * Feed ranking in the style of xikipedia: every paper has features, engagement adds points
 * to the features it touches, and the next card is drawn from the scored pool.
 *
 * score = IMPORTANCE_WEIGHT * (importance - 5) + sum(feature weights) + freshness
 *
 * importance is the highest the server gave the paper in any of its topics. Constants, tuned so
 * the server's importance leads on day one and learned weights lead after a couple dozen
 * engagements:
 * - IMPORTANCE_WEIGHT = 150. Importance 9 beats importance 5 by 600. A topic or category
 *   feature collects about that much from six opened papers, or two read to the end.
 * - FRESHNESS_PER_DAY = 20. Seven and a half days of age cost one importance point.
 * - Each card comes from the papers shown the fewest times, so a shown paper returns only
 *   after every paper shown fewer times has had its turn, however much its features earned.
 * - Within that group: 42% best score, 40% score-weighted, 18% uniform.
 * - At most MAX_AUTHORS authors count as features (the first three and the last), so a
 *   200-author paper does not collect 200 weights from one open.
 */
object Ranking {
    const val IMPORTANCE_WEIGHT = 150.0
    const val FRESHNESS_PER_DAY = 20.0
    const val P_BEST = 0.42
    const val P_WEIGHTED = 0.40
    const val MAX_AUTHORS = 4

    fun features(paper: Paper): List<String> = buildList {
        paper.ratings.keys.forEach { add("topic:$it") }
        paper.tags.forEach { add("tag:$it") }
        paper.categories.forEach { add("cat:$it") }
        val authors = paper.authors
        val counted = if (authors.size <= MAX_AUTHORS) authors else authors.take(MAX_AUTHORS - 1) + authors.last()
        counted.forEach { add("author:$it") }
        add("source:${paper.source}")
    }.distinct()

    fun score(paper: Paper, profile: Profile, today: LocalDate): Double {
        val importance = paper.importance ?: 5
        val learned = features(paper).sumOf { profile.weights[it] ?: 0.0 }
        val ageDays = ChronoUnit.DAYS.between(paper.published, today).coerceAtLeast(0)
        return IMPORTANCE_WEIGHT * (importance - 5) + learned - FRESHNESS_PER_DAY * ageDays
    }

    fun pick(candidates: List<Paper>, profile: Profile, today: LocalDate, rng: Random): Paper {
        fun shows(paper: Paper) = profile.seenCount[paper.id] ?: 0
        val fewest = candidates.minOf(::shows)
        val scored = candidates.filter { shows(it) == fewest }.map { it to score(it, profile, today) }
        val roll = rng.nextDouble()
        return when {
            roll < P_BEST -> scored.maxBy { it.second }.first
            roll < P_BEST + P_WEIGHTED -> weightedPick(scored, rng)
            else -> scored[rng.nextInt(scored.size)].first
        }
    }

    fun page(candidates: List<Paper>, profile: Profile, today: LocalDate, rng: Random, size: Int): List<Paper> {
        val pool = candidates.toMutableList()
        val picked = mutableListOf<Paper>()
        while (picked.size < size && pool.isNotEmpty()) {
            val next = pick(pool, profile, today, rng)
            picked += next
            pool -= next
        }
        return picked
    }

    private fun weightedPick(scored: List<Pair<Paper, Double>>, rng: Random): Paper {
        val floor = scored.minOf { it.second }
        val weights = scored.map { it.second - floor + 1.0 }
        var remaining = rng.nextDouble() * weights.sum()
        for ((i, weight) in weights.withIndex()) {
            remaining -= weight
            if (remaining < 0) return scored[i].first
        }
        return scored.last().first
    }
}
