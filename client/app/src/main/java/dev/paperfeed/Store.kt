package dev.paperfeed

import java.io.File
import java.io.IOException
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.serialization.KSerializer
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonElement

/**
 * JSON files in app storage, each with one writer: the catalog sync owns library.json and the
 * reader's actions own user.json. Every write goes to a temp file that is renamed into place,
 * and the in-memory state changes only after the file does. Writes to both files take one lock,
 * so a change can read the other file's state and nothing commits in between: a feed page dealt
 * from the library cannot race the refresh that prunes it. A failed write throws, keeps the last
 * committed state, and sets that file's error, which stays until the user dismisses it: a later
 * write that succeeds does not save the change that failed.
 */
class Store(private val dir: File) {
    private val json = Json { ignoreUnknownKeys = true }
    private val libraryFile = File(dir, "library.json")
    private val userFile = File(dir, "user.json")
    private val libraryState = MutableStateFlow(load(libraryFile, Library.serializer(), Migration::library) ?: Library())
    private val userState = MutableStateFlow(load(userFile, UserState.serializer(), Migration::user) ?: UserState())

    val library: StateFlow<Library> = libraryState.asStateFlow()
    val user: StateFlow<UserState> = userState.asStateFlow()
    val libraryError = MutableStateFlow<String?>(null)
    val userError = MutableStateFlow<String?>(null)
    val pdfs = PdfCache(File(dir, "pdfs").also { Migration.renamePdfs(it, libraryState.value.papers.keys) })

    fun updateLibrary(change: (Library) -> Library) = synchronized(this) {
        val next = change(libraryState.value)
        save(libraryFile, Library.serializer(), next, libraryError, "the new papers")
        libraryState.value = next
    }

    fun updateUser(change: (UserState) -> UserState) = synchronized(this) {
        val next = change(userState.value)
        save(userFile, UserState.serializer(), next, userError, "your last change")
        userState.value = next
    }

    /** Reads [file], first bringing anything an older version saved into the current shape with [migrate]. */
    private fun <T> load(file: File, serializer: KSerializer<T>, migrate: (JsonElement) -> JsonElement): T? {
        if (!file.exists()) return null
        return try {
            json.decodeFromJsonElement(serializer, migrate(json.parseToJsonElement(file.readText())))
        } catch (e: IllegalArgumentException) {
            file.renameTo(File(file.path + ".corrupt"))
            null
        }
    }

    private fun <T> save(file: File, serializer: KSerializer<T>, value: T, error: MutableStateFlow<String?>, what: String) {
        val temp = File(file.path + ".tmp")
        try {
            dir.mkdirs()
            temp.writeText(json.encodeToString(serializer, value))
            if (!temp.renameTo(file)) throw IOException("could not replace ${file.name}")
        } catch (e: IOException) {
            temp.delete()
            error.value = "Could not save $what (${e.message ?: e.javaClass.simpleName}). Is storage full?"
            throw e
        }
    }
}
