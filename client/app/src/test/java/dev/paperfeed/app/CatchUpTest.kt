package dev.paperfeed.app

import dev.paperfeed.Subscription
import org.junit.Assert.assertEquals
import org.junit.Test

class CatchUpTest {
    private val old = Subscription("https://catalog.test/", setOf("ai-safety"))
    private val saved = Subscription("https://catalog.test/", setOf("ml-systems"))

    @Test
    fun `a refresh that cannot record the saved subscription is caught up once, not each time it ends`() {
        val catchUp = CatchUp()

        val idleQueues = List(5) { catchUp.due(saved, old) }

        assertEquals(listOf(true, false, false, false, false), idleQueues)
    }

    @Test
    fun `a subscription saved again after the refresh caught up with it is caught up again`() {
        val catchUp = CatchUp()

        val due = listOf(
            catchUp.due(saved, old),
            catchUp.due(saved, saved),
            catchUp.apply { saved() }.due(old, old),
            catchUp.apply { saved() }.due(saved, old),
            catchUp.due(saved, old),
        )

        assertEquals(listOf(true, false, false, true, false), due)
    }

    @Test
    fun `each save the refresh misses is caught up, even of the subscription it last missed`() {
        val catchUp = CatchUp()
        catchUp.saved()
        val first = catchUp.due(saved, old)

        catchUp.saved()
        val again = listOf(catchUp.due(saved, old), catchUp.due(saved, old))

        assertEquals(true, first)
        assertEquals(listOf(true, false), again)
    }

    @Test
    fun `nothing is due while the refresh is caught up or no subscription is saved`() {
        val catchUp = CatchUp()

        val due = listOf(catchUp.due(saved, saved), catchUp.due(null, old), catchUp.due(saved, old), catchUp.due(null, saved), catchUp.due(null, null))

        assertEquals(listOf(false, false, true, false, false), due)
    }
}
