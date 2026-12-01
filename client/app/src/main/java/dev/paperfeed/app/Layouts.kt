package dev.paperfeed.app

import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.layout.Layout
import androidx.compose.ui.layout.Placeable
import androidx.compose.ui.layout.SubcomposeLayout
import androidx.compose.ui.unit.Constraints
import androidx.compose.ui.unit.Dp
import androidx.compose.ui.unit.dp

/**
 * Shows as many of [items] as fit, top to bottom, at full width, and reports how many in [onFit]
 * once they are placed. The first item always shows, even if the space clips its bottom.
 */
@Composable
fun <T> FitPage(
    items: List<T>,
    key: (T) -> Any,
    gap: Dp,
    onFit: (Int) -> Unit,
    modifier: Modifier,
    empty: @Composable () -> Unit,
    item: @Composable (T) -> Unit,
) {
    val report by rememberUpdatedState(onFit)
    SubcomposeLayout(modifier.clipToBounds()) { constraints ->
        val gapPx = gap.roundToPx()
        val fullWidth = Constraints(minWidth = constraints.maxWidth, maxWidth = constraints.maxWidth)
        if (items.isEmpty()) {
            val message = subcompose("empty", empty).single().measure(Constraints(maxWidth = constraints.maxWidth))
            return@SubcomposeLayout layout(constraints.maxWidth, constraints.maxHeight) {
                message.place((constraints.maxWidth - message.width) / 2, (constraints.maxHeight - message.height) / 2)
            }
        }
        val placed = mutableListOf<Placeable>()
        var nextTop = 0
        for (each in items) {
            val measured = subcompose(key(each)) { item(each) }.single().measure(fullWidth)
            if (placed.isNotEmpty() && nextTop + measured.height > constraints.maxHeight) break
            placed += measured
            nextTop += measured.height + gapPx
        }
        layout(constraints.maxWidth, constraints.maxHeight) {
            var y = 0
            for (placeable in placed) {
                placeable.place(0, y)
                y += placeable.height + gapPx
            }
            report(placed.size)
        }
    }
}

/**
 * Buttons side by side across the full width, each at least as wide as its label, wrapping to
 * more rows when they do not fit, so no label is ever cut. Each row's spare width is shared
 * evenly between its buttons.
 */
@Composable
fun ButtonRow(modifier: Modifier = Modifier, gap: Dp = 8.dp, content: @Composable () -> Unit) {
    Layout(content, modifier) { measurables, constraints ->
        val gapPx = gap.roundToPx()
        val width = constraints.maxWidth
        val natural = measurables.map { it.maxIntrinsicWidth(Constraints.Infinity).coerceAtMost(width) }
        val rows = mutableListOf<MutableList<Int>>()
        var used = 0
        natural.forEachIndexed { i, w ->
            if (rows.isEmpty() || used + gapPx + w > width) {
                rows += mutableListOf(i)
                used = w
            } else {
                rows.last() += i
                used += gapPx + w
            }
        }
        val placeables = arrayOfNulls<Placeable>(measurables.size)
        for (row in rows) {
            val spare = width - row.sumOf { natural[it] } - gapPx * (row.size - 1)
            row.forEachIndexed { n, i ->
                val share = spare / row.size + if (n < spare % row.size) 1 else 0
                placeables[i] = measurables[i].measure(Constraints.fixedWidth(natural[i] + share))
            }
        }
        val heights = rows.map { row -> row.maxOf { placeables[it]!!.height } }
        layout(width, heights.sum() + gapPx * (rows.size - 1).coerceAtLeast(0)) {
            var y = 0
            rows.forEachIndexed { r, row ->
                var x = 0
                for (i in row) {
                    placeables[i]!!.place(x, y)
                    x += placeables[i]!!.width + gapPx
                }
                y += heights[r] + gapPx
            }
        }
    }
}
