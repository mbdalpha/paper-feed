package dev.paperfeed.app

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.selection.toggleable
import androidx.compose.foundation.text.BasicTextField
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateListOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.SolidColor
import androidx.compose.ui.platform.LocalFocusManager
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.text.input.VisualTransformation
import androidx.compose.ui.unit.dp
import dev.paperfeed.Catalog
import dev.paperfeed.CatalogIndex
import dev.paperfeed.CatalogSync
import dev.paperfeed.CatalogTopic
import dev.paperfeed.Subscription
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.launch

private sealed interface TopicList {
    data object Idle : TopicList
    data object Loading : TopicList
    data class Failed(val message: String) : TopicList
    data class Loaded(val server: String, val index: CatalogIndex) : TopicList
}

/**
 * The server, as the pairing code its Tailcat prints or a web address, and the topics to
 * download from it. The field hides a pairing code, which grants access to the catalog. Loading
 * the topic list is a GET of the server's index, the same request a refresh makes. Topics show a
 * page at a time, as many as fit, and none is picked until the user picks it.
 */
@Composable
fun SettingsScreen(
    subscription: Subscription?,
    loadIndex: suspend (server: String) -> CatalogIndex,
    onSave: (Subscription) -> Unit,
    onBack: () -> Unit,
) {
    var address by remember { mutableStateOf(subscription?.server.orEmpty()) }
    var list by remember { mutableStateOf<TopicList>(TopicList.Idle) }
    var picked by remember { mutableStateOf(subscription?.topics.orEmpty()) }
    val scope = rememberCoroutineScope()
    val focus = LocalFocusManager.current
    val server = Catalog.server(address)
    val pairing = server != null && Catalog.isPairingCode(server)

    /** Loads the topic list, and closes the keyboard so the list gets the whole screen. */
    fun load() {
        val target = server ?: return
        focus.clearFocus()
        list = TopicList.Loading
        scope.launch {
            list = try {
                TopicList.Loaded(target, loadIndex(target))
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                TopicList.Failed(CatalogSync.describe("Loading topics", e))
            }
        }
    }
    LaunchedEffect(Unit) { if (subscription != null) load() }

    Column(Modifier.fillMaxSize().padding(horizontal = 12.dp, vertical = 8.dp)) {
        Row(verticalAlignment = Alignment.CenterVertically) {
            InkButton("Back", onBack)
            Spacer(Modifier.width(12.dp))
            Text("Settings", style = Ink.heading)
        }
        Spacer(Modifier.height(8.dp))
        Text("Pairing code or server address", style = Ink.label)
        BasicTextField(
            value = address,
            onValueChange = { address = it },
            textStyle = Ink.body,
            singleLine = true,
            cursorBrush = SolidColor(Ink.black),
            visualTransformation = if (pairing) PasswordVisualTransformation() else VisualTransformation.None,
            keyboardOptions = KeyboardOptions(
                autoCorrectEnabled = false,
                keyboardType = if (pairing) KeyboardType.Password else KeyboardType.Uri,
                imeAction = ImeAction.Go,
            ),
            keyboardActions = KeyboardActions(onGo = { load() }),
            modifier = Modifier.fillMaxWidth().border(2.dp, Ink.black).padding(10.dp),
            decorationBox = { field ->
                Box {
                    if (address.isEmpty()) Text("Pairing code or papers.example.org", style = Ink.body, color = Ink.disabled)
                    field()
                }
            },
        )
        when {
            address.isNotBlank() && server == null ->
                Text("Paste the pairing code from your server, or enter a web address such as https://papers.example.org.", style = Ink.small)
            pairing -> Text("Pairing code, hidden. Paper Feed reaches your server through Tailcat, encrypted end to end.", style = Ink.small)
            server?.startsWith("http://") == true ->
                Text("This address uses http://, so anyone on the network can see which topics you download.", style = Ink.small)
        }
        Spacer(Modifier.height(8.dp))
        ButtonRow(Modifier.fillMaxWidth()) {
            InkButton("Load topics", ::load, enabled = server != null && list != TopicList.Loading)
        }
        Spacer(Modifier.height(8.dp))
        when (val current = list) {
            TopicList.Idle -> Text("Paste your Paper Feed server's pairing code, or enter its address, and tap Load topics.", style = Ink.body)
            TopicList.Loading -> Text("Loading topics…", style = Ink.body)
            is TopicList.Failed -> Text(current.message, style = Ink.body)
            is TopicList.Loaded -> TopicPicker(
                index = current.index,
                picked = picked,
                onToggle = { id -> picked = if (id in picked) picked - id else picked + id },
                canSave = current.server == server,
                onSave = { onSave(Subscription(current.server, picked intersect current.index.topics.map { it.id }.toSet())) },
                modifier = Modifier.weight(1f),
            )
        }
    }
}

@Composable
private fun TopicPicker(
    index: CatalogIndex,
    picked: Set<String>,
    onToggle: (String) -> Unit,
    canSave: Boolean,
    onSave: () -> Unit,
    modifier: Modifier,
) {
    var start by remember(index) { mutableIntStateOf(0) }
    var fit by remember(index) { mutableIntStateOf(0) }
    val earlier = remember(index) { mutableStateListOf<Int>() }
    val topics = index.topics
    Column(modifier) {
        Text(
            "${index.name.ifBlank { "This server" }} has ${topics.size} topics. Pick the ones to download.",
            style = Ink.body,
        )
        Spacer(Modifier.height(8.dp))
        FitPage(
            items = topics.drop(start),
            key = { it.id },
            gap = 8.dp,
            onFit = { fit = it },
            modifier = Modifier.weight(1f).fillMaxWidth(),
            empty = { Text("This server lists no topics.", style = Ink.body) },
            item = { topic -> TopicRow(topic, topic.id in picked) { onToggle(topic.id) } },
        )
        Spacer(Modifier.height(8.dp))
        if (topics.isNotEmpty()) {
            Text("Topics ${start + 1} to ${minOf(start + fit, topics.size)} of ${topics.size}, ${picked.count { id -> topics.any { it.id == id } }} picked", style = Ink.small)
        }
        ButtonRow(Modifier.fillMaxWidth()) {
            InkButton("Previous", { start = earlier.removeAt(earlier.lastIndex) }, enabled = earlier.isNotEmpty())
            InkButton("Next", { earlier += start; start += fit }, enabled = fit > 0 && start + fit < topics.size)
            InkButton("Save", onSave, enabled = canSave)
        }
    }
}

@Composable
private fun TopicRow(topic: CatalogTopic, picked: Boolean, onToggle: () -> Unit) {
    Row(
        Modifier.fillMaxWidth().border(2.dp, Ink.black)
            .toggleable(value = picked, interactionSource = null, indication = null, role = Role.Checkbox) { onToggle() }
            .padding(10.dp),
    ) {
        Box(Modifier.size(28.dp).border(2.dp, Ink.black).background(if (picked) Ink.black else Ink.white))
        Spacer(Modifier.width(10.dp))
        Column {
            Text(topic.name, style = Ink.title)
            if (topic.description.isNotBlank()) Text(topic.description, style = Ink.body)
        }
    }
}
