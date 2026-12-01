package dev.paperfeed.app

import android.view.KeyEvent
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class PageKeysTest {
    private fun PageKeys.press(keyCode: Int) = listOf(down(keyCode, repeatCount = 0), up(keyCode))

    @Test
    fun `page keys go to the system until a document is open, then turn pages, press and release`() {
        var open = false
        val turns = mutableListOf<Int>()
        val keys = PageKeys().apply { turn = { delta -> open.also { if (it) turns += delta } } }

        val whileLoading = keys.press(KeyEvent.KEYCODE_VOLUME_DOWN)
        open = true
        val afterLoad = listOf(KeyEvent.KEYCODE_VOLUME_DOWN, KeyEvent.KEYCODE_PAGE_DOWN, KeyEvent.KEYCODE_VOLUME_UP).flatMap { keys.press(it) }

        assertEquals(listOf(false, false), whileLoading)
        assertTrue(afterLoad.toString(), afterLoad.all { it })
        assertEquals(listOf(1, 1, -1), turns)
    }

    @Test
    fun `a key held from before the document opened stays the system's through its repeats and release`() {
        var open = false
        val turns = mutableListOf<Int>()
        val keys = PageKeys().apply { turn = { delta -> open.also { if (it) turns += delta } } }

        val first = keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, repeatCount = 0)
        open = true
        val rest = listOf(keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, 1), keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, 2), keys.up(KeyEvent.KEYCODE_VOLUME_DOWN))

        assertEquals(listOf(false, false, false, false), listOf(first) + rest)
        assertEquals(emptyList<Int>(), turns)
    }

    @Test
    fun `a key the reader took keeps its repeats and release, even after the reader closes`() {
        val turns = mutableListOf<Int>()
        val keys = PageKeys().apply { turn = { delta -> turns += delta; true } }

        val held = listOf(keys.down(KeyEvent.KEYCODE_PAGE_DOWN, 0), keys.down(KeyEvent.KEYCODE_PAGE_DOWN, 1))
        keys.turn = null
        val afterClose = listOf(keys.down(KeyEvent.KEYCODE_PAGE_DOWN, 2), keys.up(KeyEvent.KEYCODE_PAGE_DOWN))

        assertEquals(listOf(true, true, true, true), held + afterClose)
        assertEquals(listOf(1, 1), turns)
    }

    @Test
    fun `a key held in one paper never turns the pages of the next`() {
        val first = mutableListOf<Int>()
        val next = mutableListOf<Int>()
        val keys = PageKeys().apply { turn = { delta -> first += delta; true } }

        val held = keys.down(KeyEvent.KEYCODE_PAGE_DOWN, 0)
        keys.turn = null
        keys.turn = { delta -> next += delta; true }
        val rest = listOf(keys.down(KeyEvent.KEYCODE_PAGE_DOWN, 1), keys.down(KeyEvent.KEYCODE_PAGE_DOWN, 2), keys.up(KeyEvent.KEYCODE_PAGE_DOWN))

        assertEquals(listOf(true, true, true, true), listOf(held) + rest)
        assertEquals(listOf(1), first)
        assertEquals(emptyList<Int>(), next)
    }

    @Test
    fun `a new press goes where its own first down goes, even when the reader missed the last release`() {
        var open = true
        val keys = PageKeys().apply { turn = { open } }

        keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, 0)
        open = false
        val next = listOf(keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, 0), keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, 1), keys.up(KeyEvent.KEYCODE_VOLUME_DOWN))

        assertEquals(listOf(false, false, false), next)
    }

    @Test
    fun `other keys and a closed reader go to the system`() {
        val keys = PageKeys().apply { turn = { true } }

        assertEquals(listOf(false, false), keys.press(KeyEvent.KEYCODE_BACK))
        keys.turn = null
        assertFalse(keys.down(KeyEvent.KEYCODE_VOLUME_DOWN, 0))
        assertFalse(keys.up(KeyEvent.KEYCODE_VOLUME_DOWN))
    }
}
