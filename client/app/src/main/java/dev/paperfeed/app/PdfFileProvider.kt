package dev.paperfeed.app

import androidx.core.content.FileProvider

/** Shares downloaded PDFs with other apps. Its own class, so no library's FileProvider entry can collide with it. */
class PdfFileProvider : FileProvider()
