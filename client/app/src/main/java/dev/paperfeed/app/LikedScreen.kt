package dev.paperfeed.app

import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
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
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import dev.paperfeed.Paper

private const val ROWS_PER_PAGE = 6

@Composable
fun LikedScreen(liked: List<Paper>, onOpen: (Paper) -> Unit, onBack: () -> Unit) {
    var index by remember { mutableIntStateOf(0) }
    val pages = maxOf(1, (liked.size + ROWS_PER_PAGE - 1) / ROWS_PER_PAGE)
    val current = index.coerceIn(0, pages - 1)
    Column(Modifier.fillMaxSize().padding(horizontal = 12.dp, vertical = 8.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            InkButton("Back", onBack)
            Spacer(Modifier.width(12.dp))
            Text("Liked papers", style = Ink.heading)
        }
        Spacer(Modifier.height(8.dp))
        Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(8.dp)) {
            if (liked.isEmpty()) Text("Nothing liked yet.", style = Ink.body)
            liked.drop(current * ROWS_PER_PAGE).take(ROWS_PER_PAGE).forEach { paper ->
                Column(
                    Modifier.fillMaxWidth().border(2.dp, Ink.black)
                        .clickable(interactionSource = null, indication = null) { onOpen(paper) }
                        .padding(10.dp),
                ) {
                    Text(paper.title, style = Ink.title, maxLines = 2, overflow = TextOverflow.Ellipsis)
                    Text(authorLine(paper.authors), style = Ink.small, maxLines = 1, overflow = TextOverflow.Ellipsis)
                }
            }
        }
        Row(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalAlignment = Alignment.CenterVertically) {
            InkButton("Previous", { index = current - 1 }, enabled = current > 0)
            Text("${current + 1} / $pages", style = Ink.label, modifier = Modifier.weight(1f))
            InkButton("Next", { index = current + 1 }, enabled = current < pages - 1)
        }
    }
}
