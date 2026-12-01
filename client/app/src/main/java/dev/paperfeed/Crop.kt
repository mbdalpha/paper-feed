package dev.paperfeed

import kotlin.math.roundToInt

/** A part of a page as fractions of its width and height, each from 0 to 1. */
data class Region(val left: Float, val top: Float, val right: Float, val bottom: Float) {
    companion object {
        val FULL = Region(0f, 0f, 1f, 1f)
    }
}

/** Finds where a rendered page has ink, so the reader can zoom past its margins. */
object Crop {
    const val INK_LUMINANCE = 230
    const val MARGIN = 0.02f
    const val MIN_WIDTH = 0.5f
    const val MARGIN_MARK_WIDTH = 0.06f
    const val MARGIN_MARK_GAP = 0.02f
    const val MARGIN_BAND = 0.1f
    const val PROBE_WIDTH = 360
    const val PROBE_MAX_HEIGHT = 720

    /**
     * The inked box of an opaque ARGB page image, plus [MARGIN] on each side. A strip of ink that
     * lies in the outer [MARGIN_BAND] at the left or right, is narrower than [MARGIN_MARK_WIDTH]
     * and is set apart by [MARGIN_MARK_GAP], such as arXiv's sideways stamp or line numbers, is
     * left out. Ink further in, such as an equation number or an axis label, always counts. A box
     * narrower than [MIN_WIDTH] widens around its center, so a page holding only a page number is
     * not blown up. A blank page gives [Region.FULL].
     */
    fun contentRegion(pixels: IntArray, width: Int, height: Int): Region {
        val ink = BooleanArray(pixels.size) { i ->
            val c = pixels[i]
            (((c shr 16) and 0xFF) * 299 + ((c shr 8) and 0xFF) * 587 + (c and 0xFF) * 114) / 1000 < INK_LUMINANCE
        }
        var runs = inkRuns(width) { x -> (0 until height).any { y -> ink[y * width + x] } }
        if (runs.isEmpty()) return Region.FULL
        if (runs.size > 1 && isMarginMark(runs[0], runs[1], width)) runs = runs.drop(1)
        if (runs.size > 1 && isMarginMark(runs.last(), runs[runs.size - 2], width)) runs = runs.dropLast(1)
        val left = runs.first().first
        val right = runs.last().last
        val rows = inkRuns(height) { y -> (left..right).any { x -> ink[y * width + x] } }
        val top = rows.first().first
        val bottom = rows.last().last

        var l = left.toFloat() / width - MARGIN
        var r = (right + 1).toFloat() / width + MARGIN
        if (r - l < MIN_WIDTH) {
            val center = (l + r) / 2
            l = center - MIN_WIDTH / 2
            r = center + MIN_WIDTH / 2
        }
        val shift = maxOf(0f, -l) - maxOf(0f, r - 1f)
        return Region(
            left = (l + shift).coerceIn(0f, 1f),
            top = (top.toFloat() / height - MARGIN).coerceAtLeast(0f),
            right = (r + shift).coerceIn(0f, 1f),
            bottom = ((bottom + 1).toFloat() / height + MARGIN).coerceAtMost(1f),
        )
    }

    /** The runs of consecutive indices in 0 until [size] that [inked] holds for. */
    private fun inkRuns(size: Int, inked: (Int) -> Boolean): List<IntRange> {
        val runs = mutableListOf<IntRange>()
        var start = -1
        for (i in 0..size) {
            val on = i < size && inked(i)
            if (on && start < 0) start = i
            if (!on && start >= 0) {
                runs += start until i
                start = -1
            }
        }
        return runs
    }

    private fun isMarginMark(strip: IntRange, next: IntRange, width: Int): Boolean {
        val gap = maxOf(next.first - strip.last, strip.first - next.last) - 1
        val inBand = strip.last < MARGIN_BAND * width || strip.first >= (1 - MARGIN_BAND) * width
        return inBand && strip.count() < MARGIN_MARK_WIDTH * width && gap >= MARGIN_MARK_GAP * width
    }

    /**
     * The pixel size of the small render that [contentRegion] reads for a page [width] by [height]
     * points: [PROBE_WIDTH] wide, or narrower when that would be taller than [PROBE_MAX_HEIGHT], so
     * a long foldout page stays small.
     */
    fun probeSize(width: Int, height: Int): Pair<Int, Int> {
        val scale = minOf(PROBE_WIDTH / width.toFloat(), PROBE_MAX_HEIGHT / height.toFloat())
        return (width * scale).roundToInt().coerceAtLeast(1) to (height * scale).roundToInt().coerceAtLeast(1)
    }
}
