package dev.paperfeed.app

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.defaultMinSize
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.TextStyle
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.ui.unit.sp

/** Pure black on white with serif type. Nothing animates, nothing ripples. */
object Ink {
    val black = Color.Black
    val white = Color.White
    val disabled = Color(0xFF777777)

    val title = TextStyle(fontFamily = FontFamily.Serif, fontWeight = FontWeight.Bold, fontSize = 20.sp, lineHeight = 25.sp, color = black)
    val heading = TextStyle(fontFamily = FontFamily.Serif, fontWeight = FontWeight.Bold, fontSize = 26.sp, lineHeight = 32.sp, color = black)
    val body = TextStyle(fontFamily = FontFamily.Serif, fontSize = 17.sp, lineHeight = 22.sp, color = black)
    val small = TextStyle(fontFamily = FontFamily.Serif, fontSize = 15.sp, lineHeight = 20.sp, color = black)
    val label = TextStyle(fontFamily = FontFamily.Serif, fontWeight = FontWeight.Bold, fontSize = 18.sp, color = black)
}

@Composable
fun InkTheme(content: @Composable () -> Unit) {
    val colors = lightColorScheme(
        primary = Ink.black, onPrimary = Ink.white,
        secondary = Ink.black, onSecondary = Ink.white,
        background = Ink.white, onBackground = Ink.black,
        surface = Ink.white, onSurface = Ink.black,
        surfaceVariant = Ink.white, onSurfaceVariant = Ink.black,
        outline = Ink.black,
    )
    MaterialTheme(colorScheme = colors, content = content)
}

@Composable
fun InkButton(
    label: String,
    onClick: () -> Unit,
    modifier: Modifier = Modifier,
    enabled: Boolean = true,
    filled: Boolean = false,
) {
    val ink = if (enabled) Ink.black else Ink.disabled
    Box(
        modifier
            .defaultMinSize(minWidth = 48.dp, minHeight = 48.dp)
            .border(2.dp, ink)
            .background(if (filled) ink else Ink.white)
            .clickable(enabled = enabled, interactionSource = null, indication = null, onClick = onClick)
            .padding(horizontal = 14.dp, vertical = 8.dp),
        contentAlignment = Alignment.Center,
    ) {
        Text(label, style = Ink.label, color = if (filled) Ink.white else ink, maxLines = 1, overflow = TextOverflow.Ellipsis)
    }
}
