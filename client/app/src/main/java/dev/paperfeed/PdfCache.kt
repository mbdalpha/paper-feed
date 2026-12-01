package dev.paperfeed

import java.io.Closeable
import java.io.File
import java.io.IOException
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicBoolean
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock

/**
 * Downloaded PDFs, one file per paper. Downloads of one paper run one at a time, each into its
 * own temp file that is deleted however the download ends, so a cancelled or racing download
 * never leaves a partial PDF. Temp files a killed process left behind are deleted when the cache
 * is created. Keeps at most [maxFiles] PDFs and [maxBytes] bytes, dropping the least recently
 * opened first, but never a PDF that is open: [open] leases the file until the lease closes.
 */
class PdfCache(
    private val dir: File,
    private val maxFiles: Int = 40,
    private val maxBytes: Long = 400L shl 20,
    private val now: () -> Long = System::currentTimeMillis,
    private val download: suspend (url: String, target: File) -> Unit = UrlHttp::download,
) {
    private val locks = ConcurrentHashMap<String, Mutex>()
    private val leases = mutableMapOf<File, Int>()

    init {
        dir.listFiles { file -> file.name.endsWith(".part") }?.forEach { it.delete() }
    }

    fun file(id: String) = File(dir, fileName(id))

    /** Downloads [id]'s PDF from [url] unless it is cached, and keeps it from being trimmed until the returned lease closes. */
    suspend fun open(id: String, url: String): Lease {
        val lease = Lease(file(id))
        try {
            locks.getOrPut(id) { Mutex() }.withLock {
                val target = lease.file
                if (!target.exists()) {
                    dir.mkdirs()
                    val temp = File.createTempFile(target.name + ".", ".part", dir)
                    try {
                        download(url, temp)
                        if (!temp.renameTo(target)) throw IOException("could not save ${target.name}")
                    } finally {
                        temp.delete()
                    }
                }
                target.setLastModified(now())
            }
            trim()
            return lease
        } catch (e: Throwable) {
            lease.close()
            throw e
        }
    }

    inner class Lease internal constructor(val file: File) : Closeable {
        private val closed = AtomicBoolean(false)

        init {
            synchronized(leases) { leases[file] = (leases[file] ?: 0) + 1 }
        }

        override fun close() {
            if (closed.getAndSet(true)) return
            synchronized(leases) {
                val count = leases.getValue(file) - 1
                if (count == 0) leases.remove(file) else leases[file] = count
            }
            trim()
        }
    }

    companion object {
        fun fileName(id: String) = id.replace(Regex("[^A-Za-z0-9._-]"), "_") + ".pdf"
    }

    private fun trim() = synchronized(leases) {
        val newestFirst = dir.listFiles { file -> file.extension == "pdf" }.orEmpty().sortedByDescending { it.lastModified() }
        var bytes = 0L
        newestFirst.forEachIndexed { index, file ->
            bytes += file.length()
            if (file !in leases && (index >= maxFiles || bytes > maxBytes)) file.delete()
        }
    }
}
