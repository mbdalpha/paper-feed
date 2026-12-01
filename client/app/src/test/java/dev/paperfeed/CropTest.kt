package dev.paperfeed

import org.junit.Assert.assertEquals
import org.junit.Test

class CropTest {
    private val white = 0xFFFFFFFF.toInt()
    private val black = 0xFF000000.toInt()

    private fun page(inked: (x: Int, y: Int) -> Boolean) = IntArray(100 * 100) { if (inked(it % 100, it / 100)) black else white }

    private fun assertRegion(expected: Region, actual: Region) {
        listOf(expected.left to actual.left, expected.top to actual.top, expected.right to actual.right, expected.bottom to actual.bottom)
            .forEach { (e, a) -> assertEquals("$expected vs $actual", e, a, 0.001f) }
    }

    @Test
    fun `crops to the ink plus a margin`() {
        val text = page { x, y -> x in 20..79 && y in 10..89 }

        assertRegion(Region(0.18f, 0.08f, 0.82f, 0.92f), Crop.contentRegion(text, 100, 100))
    }

    @Test
    fun `leaves out a narrow stamp in the side margin, but not a text column`() {
        val stamped = page { x, y -> (x in 20..79 && y in 10..89) || (x in 4..7 && y in 30..95) }
        val twoColumns = page { x, y -> (x in 10..44 || x in 50..89) && y in 10..89 }

        assertRegion(Region(0.18f, 0.08f, 0.82f, 0.92f), Crop.contentRegion(stamped, 100, 100))
        assertRegion(Region(0.08f, 0.08f, 0.92f, 0.92f), Crop.contentRegion(twoColumns, 100, 100))
    }

    @Test
    fun `keeps narrow ink set apart from the text when it lies inside the outer margin band`() {
        val axisLabel = page { x, y -> (x in 20..79 && y in 10..89) || (x in 12..15 && y in 40..60) }
        val equationNumber = page { x, y -> (x in 10..79 && y in 10..89) || (x in 84..88 && y in 50..52) }
        val lineNumbers = page { x, y -> (x in 20..79 && y in 10..89) || (x in 93..96 && y in 10..89) }

        assertRegion(Region(0.10f, 0.08f, 0.82f, 0.92f), Crop.contentRegion(axisLabel, 100, 100))
        assertRegion(Region(0.08f, 0.08f, 0.91f, 0.92f), Crop.contentRegion(equationNumber, 100, 100))
        assertRegion(Region(0.18f, 0.08f, 0.82f, 0.92f), Crop.contentRegion(lineNumbers, 100, 100))
    }

    @Test
    fun `the crop probe stays small for any page shape`() {
        assertEquals(360 to 466, Crop.probeSize(612, 792))
        assertEquals(360 to 233, Crop.probeSize(792, 512))
        assertEquals(4 to 720, Crop.probeSize(612, 100_000))
        assertEquals(360 to 1, Crop.probeSize(100_000, 100))
    }

    @Test
    fun `ignores light gray and keeps a blank page whole`() {
        val faint = IntArray(100 * 100) { if (it % 7 == 0) 0xFFF0F0F0.toInt() else white }

        assertEquals(Region.FULL, Crop.contentRegion(faint, 100, 100))
    }

    @Test
    fun `keeps at least half the page width, inside the page`() {
        val pageNumber = page { x, y -> x in 48..51 && y in 95..97 }
        val edgeMark = page { x, y -> x in 0..3 && y in 40..60 }

        assertRegion(Region(0.25f, 0.93f, 0.75f, 1f), Crop.contentRegion(pageNumber, 100, 100))
        assertRegion(Region(0f, 0.38f, 0.5f, 0.63f), Crop.contentRegion(edgeMark, 100, 100))
    }
}
