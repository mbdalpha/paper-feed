package dev.paperfeed.app

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Matrix
import android.graphics.pdf.PdfRenderer
import android.os.ParcelFileDescriptor
import android.view.KeyEvent
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.BoxWithConstraints
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberUpdatedState
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.platform.LocalView
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.core.content.FileProvider
import androidx.core.view.WindowCompat
import androidx.core.view.WindowInsetsCompat
import androidx.core.view.WindowInsetsControllerCompat
import dev.paperfeed.Crop
import dev.paperfeed.Paper
import dev.paperfeed.PaperState
import dev.paperfeed.PdfCache
import dev.paperfeed.Region
import java.io.File
import java.io.IOException
import kotlin.coroutines.EmptyCoroutineContext
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.launch

/**
 * Hardware page keys for the reader. [turn] moves the open document by a page and says whether it
 * could, which it can only once a document is open. A press belongs to whoever took its first
 * down, the reader or the system, and its repeats and release go the same way: the system never
 * sees half of a volume press, even one held while the document opens. A press the reader took
 * turns only the document it was pressed in, so its repeats after that reader closes are dropped.
 */
class PageKeys {
    var turn: ((Int) -> Boolean)? = null

    /** Each held key the reader took, with the [turn] of the reader that took it. */
    private val pressed = mutableMapOf<Int, (Int) -> Boolean>()

    /** Handles a key down, [repeatCount] 0 for the first of a press. Returns whether the reader took it. */
    fun down(keyCode: Int, repeatCount: Int): Boolean {
        val delta = when (keyCode) {
            KeyEvent.KEYCODE_VOLUME_DOWN, KeyEvent.KEYCODE_PAGE_DOWN, KeyEvent.KEYCODE_DPAD_RIGHT -> 1
            KeyEvent.KEYCODE_VOLUME_UP, KeyEvent.KEYCODE_PAGE_UP, KeyEvent.KEYCODE_DPAD_LEFT -> -1
            else -> return false
        }
        if (repeatCount == 0) {
            pressed -= keyCode
            val reader = turn
            if (reader?.invoke(delta) == true) pressed[keyCode] = reader
        } else {
            pressed[keyCode]?.takeIf { it === turn }?.invoke(delta)
        }
        return keyCode in pressed
    }

    fun up(keyCode: Int): Boolean = pressed.remove(keyCode) != null
}

private sealed interface Doc {
    data object Loading : Doc
    data class Failed(val message: String) : Doc
    data class Ready(val pageCount: Int) : Doc
}

private sealed interface PageView {
    val index: Int

    class Shown(override val index: Int, val pageCount: Int, val bitmap: Bitmap) : PageView
    class Broken(override val index: Int, val message: String) : PageView
}

private data class PageRequest(val index: Int, val maxWidth: Int, val maxHeight: Int, val crop: Boolean)

/**
 * One paper's PDF, from download to close. Opening, rendering and closing all run one at a time
 * on [pdfThread], so the UI thread never waits on the renderer, and page requests are
 * conflated: while one page renders, only the newest request waits behind it. The session holds
 * the cache's lease on the file until it closes, so the cache never deletes the file it reads.
 */
private class PdfSession(private val load: suspend () -> PdfCache.Lease) {
    private val pdfThread = Dispatchers.IO.limitedParallelism(1)
    private val scope = CoroutineScope(SupervisorJob() + pdfThread)
    private val requests = MutableStateFlow<PageRequest?>(null)
    private var lease: PdfCache.Lease? = null
    private var pdf: PdfDocument? = null
    val doc = MutableStateFlow<Doc>(Doc.Loading)
    val page = MutableStateFlow<PageView?>(null)

    fun start() {
        scope.launch {
            val file = try {
                load().also { lease = it }.file
            } catch (e: IOException) {
                doc.value = Doc.Failed("Could not download the PDF: ${e.message ?: e.javaClass.simpleName}")
                return@launch
            }
            val opened = try {
                PdfDocument(file)
            } catch (e: IOException) {
                file.delete()
                releaseLease()
                doc.value = Doc.Failed("Could not open the PDF: ${e.message}.")
                return@launch
            }
            pdf = opened
            doc.value = Doc.Ready(opened.pageCount)
            requests.filterNotNull().collect { request ->
                val index = request.index.coerceIn(0, opened.pageCount - 1)
                page.value = try {
                    PageView.Shown(index, opened.pageCount, opened.render(index, request) ?: return@collect)
                } catch (e: Exception) {
                    PageView.Broken(index, "Could not show page ${index + 1}: ${e.message ?: e.javaClass.simpleName}")
                } catch (e: OutOfMemoryError) {
                    PageView.Broken(index, "Page ${index + 1} is too large to show.")
                }
            }
        }
    }

    fun show(request: PageRequest) {
        requests.value = request
    }

    /** Returns at once. The renderer closes on [pdfThread] after any render in progress, and then the lease, even if the close fails. */
    fun close() {
        scope.cancel()
        pdfThread.dispatch(EmptyCoroutineContext, Runnable {
            try {
                pdf?.close()
            } finally {
                pdf = null
                releaseLease()
            }
        })
    }

    private fun releaseLease() {
        lease?.close()
        lease = null
    }
}

@Composable
fun ReaderScreen(
    paper: Paper,
    pdfUrl: String,
    state: PaperState,
    pdfs: PdfCache,
    cropPages: Boolean,
    userError: String?,
    pageKeys: PageKeys,
    onOpened: () -> Unit,
    onPageViewed: (page: Int, pageCount: Int) -> Unit,
    onLike: () -> Unit,
    onToggleCrop: () -> Unit,
    onDismissError: () -> Unit,
    onBack: () -> Unit,
) {
    val context = LocalContext.current
    val session = remember(paper.id) { PdfSession { pdfs.open(paper.id, pdfUrl) } }
    val doc by session.doc.collectAsState()
    val rendered by session.page.collectAsState()
    var page by remember(paper.id) { mutableIntStateOf(state.lastPage) }
    var barVisible by remember { mutableStateOf(false) }
    var notice by remember { mutableStateOf<String?>(null) }
    val viewed by rememberUpdatedState(onPageViewed)

    HideSystemBars()

    DisposableEffect(session) {
        session.start()
        onDispose { session.close() }
    }
    LaunchedEffect(paper.id) { onOpened() }
    LaunchedEffect(rendered) { (rendered as? PageView.Shown)?.let { viewed(it.index, it.pageCount) } }

    val pageCount = (doc as? Doc.Ready)?.pageCount ?: 0

    /** Keys and taps arrive before the document opens and long after this composition, so this reads the session when called. */
    fun turn(delta: Int): Boolean {
        val count = (session.doc.value as? Doc.Ready)?.pageCount ?: return false
        page = (page + delta).coerceIn(0, count - 1)
        return true
    }
    DisposableEffect(pageKeys, session) {
        pageKeys.turn = ::turn
        onDispose { pageKeys.turn = null }
    }

    BoxWithConstraints(Modifier.fillMaxSize().background(Ink.white)) {
        val widthPx = constraints.maxWidth
        val heightPx = constraints.maxHeight
        LaunchedEffect(session, page, widthPx, heightPx, cropPages) { session.show(PageRequest(page, widthPx, heightPx, cropPages)) }

        Box(
            Modifier.fillMaxSize().pointerInput(session) {
                detectTapGestures { offset ->
                    when {
                        offset.y < size.height * 0.15f -> barVisible = !barVisible
                        offset.x < size.width / 3f -> turn(-1)
                        offset.x > size.width * 2f / 3f -> turn(1)
                        else -> barVisible = !barVisible
                    }
                }
            },
            contentAlignment = Alignment.Center,
        ) {
            when (val current = doc) {
                Doc.Loading -> Text("Downloading PDF…", style = Ink.body)
                is Doc.Failed -> Text(current.message, style = Ink.body, modifier = Modifier.padding(24.dp))
                is Doc.Ready -> when (val shown = rendered) {
                    is PageView.Shown ->
                        Image(shown.bitmap.asImageBitmap(), contentDescription = paper.title, contentScale = ContentScale.Fit, modifier = Modifier.fillMaxSize())
                    is PageView.Broken -> Text(shown.message, style = Ink.body, modifier = Modifier.padding(24.dp))
                    null -> Unit
                }
            }
        }

        if (barVisible) {
            Column(Modifier.fillMaxWidth().background(Ink.white).safeDrawingPadding().padding(8.dp)) {
                FlowRow(horizontalArrangement = Arrangement.spacedBy(8.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                    InkButton("Back", onBack)
                    InkButton(if (state.liked) "Liked" else "Like", onLike, filled = state.liked)
                    InkButton("Crop", onToggleCrop, filled = cropPages)
                    InkButton("Open in…", { notice = openElsewhere(context, pdfs.file(paper.id)) }, enabled = pageCount > 0)
                }
                if (pageCount > 0) Text("page ${page + 1}/$pageCount", style = Ink.label)
                Text(paper.title, style = Ink.small, maxLines = 2, overflow = TextOverflow.Ellipsis)
                notice?.let { Text(it, style = Ink.small) }
                Spacer(Modifier.height(4.dp))
                Box(Modifier.fillMaxWidth().height(2.dp).background(Ink.black))
            }
        }

        userError?.let { error ->
            Text(
                "$error Tap to dismiss.",
                style = Ink.small,
                modifier = Modifier.align(Alignment.BottomCenter).fillMaxWidth().background(Ink.white)
                    .border(2.dp, Ink.black).clickable(interactionSource = null, indication = null, onClick = onDismissError)
                    .safeDrawingPadding().padding(12.dp),
            )
        }
    }
}

@Composable
private fun HideSystemBars() {
    val view = LocalView.current
    DisposableEffect(view) {
        val window = (view.context as Activity).window
        val controller = WindowCompat.getInsetsController(window, view)
        controller.systemBarsBehavior = WindowInsetsControllerCompat.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE
        controller.hide(WindowInsetsCompat.Type.systemBars())
        onDispose { controller.show(WindowInsetsCompat.Type.systemBars()) }
    }
}

private fun openElsewhere(context: Context, file: File): String? {
    val uri = FileProvider.getUriForFile(context, "${context.packageName}.files", file)
    val view = Intent(Intent.ACTION_VIEW)
        .setDataAndType(uri, "application/pdf")
        .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    return try {
        context.startActivity(Intent.createChooser(view, "Open PDF with"))
        null
    } catch (e: ActivityNotFoundException) {
        "No other app can open PDFs."
    }
}

/**
 * A PdfRenderer that shows each page cropped to its ink. Opening a file that is not a PDF, or one
 * with no pages, throws and leaves nothing open. Not thread-safe: [PdfSession] calls it from one thread.
 */
private class PdfDocument(file: File) {
    private val descriptor = ParcelFileDescriptor.open(file, ParcelFileDescriptor.MODE_READ_ONLY)
    private val renderer = try {
        PdfRenderer(descriptor)
    } catch (e: Exception) {
        descriptor.close()
        throw IOException("it is not a readable PDF", e)
    }
    private var closed = false
    val pageCount: Int = renderer.pageCount

    init {
        if (pageCount <= 0) {
            close()
            throw IOException("it has no pages")
        }
    }

    /** Renders the requested page, cropped to its content if asked, and scaled to fit. Null once closed. */
    fun render(index: Int, request: PageRequest): Bitmap? {
        if (closed) return null
        val page = renderer.openPage(index)
        try {
            val crop = if (request.crop) contentRegion(page) else Region.FULL
            val cropWidth = page.width * (crop.right - crop.left)
            val cropHeight = page.height * (crop.bottom - crop.top)
            val scale = minOf(request.maxWidth / cropWidth, request.maxHeight / cropHeight)
            val bitmap = Bitmap.createBitmap(
                (cropWidth * scale).toInt().coerceAtLeast(1),
                (cropHeight * scale).toInt().coerceAtLeast(1),
                Bitmap.Config.ARGB_8888,
            )
            bitmap.eraseColor(android.graphics.Color.WHITE)
            val transform = Matrix().apply {
                setTranslate(-page.width * crop.left, -page.height * crop.top)
                postScale(scale, scale)
            }
            page.render(bitmap, null, transform, PdfRenderer.Page.RENDER_MODE_FOR_DISPLAY)
            return bitmap
        } finally {
            page.close()
        }
    }

    /** Finds the inked region on a small render of the whole page. */
    private fun contentRegion(page: PdfRenderer.Page): Region {
        val (width, height) = Crop.probeSize(page.width, page.height)
        val probe = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        try {
            probe.eraseColor(android.graphics.Color.WHITE)
            page.render(probe, null, null, PdfRenderer.Page.RENDER_MODE_FOR_DISPLAY)
            val pixels = IntArray(width * height)
            probe.getPixels(pixels, 0, width, 0, 0, width, height)
            return Crop.contentRegion(pixels, width, height)
        } finally {
            probe.recycle()
        }
    }

    fun close() {
        if (closed) return
        closed = true
        renderer.close()
        descriptor.close()
    }
}
