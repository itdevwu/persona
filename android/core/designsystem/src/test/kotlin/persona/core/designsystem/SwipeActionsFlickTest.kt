package persona.core.designsystem

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/**
 * The #33698 swipe thresholds and the decisive high-speed flick gate. These are pure functions so the exact boundary
 * behaviour is pinned without a gesture clock; the Compose gesture integration stays in [SwipeActionsRevealTest].
 */
class SwipeActionsFlickTest {
    private val minTouchPx = 96f // 48dp at xhdpi (density 2)
    private val flickVelocity = minTouchPx * FlickTouchWidthsPerSecond // 600 px/s
    private val decisiveVelocity = flickVelocity * FullSwipeFlickVelocityMultiplier // 870 px/s

    @Test fun fullSwipeFractionIsLoweredTo048() {
        assertEquals(0.48f, FullSwipeFraction, 1e-6f)
    }

    @Test fun thresholdIs48PercentOfWidthAboveTheTouchFloor() {
        // 1000px row: 48% is 480px; the reveal-plus-quarter-touch floor is only 216px.
        assertEquals(480f, fullSwipeThresholdFor(rowWidthPx = 1000, revealOffsetPx = 192f, minTouchPx = minTouchPx), 1e-3f)
    }

    @Test fun thresholdFloorKeepsShortRowFromFiringOnATinyDrag() {
        // A 120px row would give 57.6px by width, but the floor reveal(96) + 0.25*96(24) = 120px wins.
        assertEquals(120f, fullSwipeThresholdFor(rowWidthPx = 120, revealOffsetPx = 96f, minTouchPx = minTouchPx), 1e-3f)
    }

    @Test fun thresholdWithoutMeasuredWidthUsesRevealPlusTouch() {
        assertEquals(192f, fullSwipeThresholdFor(rowWidthPx = 0, revealOffsetPx = 96f, minTouchPx = minTouchPx), 1e-3f)
    }

    @Test fun decisiveFlickFiresAtTheVelocityBoundary() {
        assertTrue(
            isDecisiveFullSwipeFlick(
                startedSide = SwipeSide.None,
                side = SwipeSide.End,
                distancePx = 200f,
                revealOffsetPx = 192f,
                openingVelocityPxPerSecond = decisiveVelocity,
                flickVelocityPxPerSecond = flickVelocity,
            ),
        )
    }

    @Test fun decisiveFlickRequiresAtLeastTheRevealDistance() {
        assertFalse(
            isDecisiveFullSwipeFlick(
                startedSide = SwipeSide.None,
                side = SwipeSide.End,
                distancePx = 191.9f,
                revealOffsetPx = 192f,
                openingVelocityPxPerSecond = decisiveVelocity,
                flickVelocityPxPerSecond = flickVelocity,
            ),
        )
        // Reaching exactly the reveal width is enough.
        assertTrue(
            isDecisiveFullSwipeFlick(
                startedSide = SwipeSide.None,
                side = SwipeSide.End,
                distancePx = 192f,
                revealOffsetPx = 192f,
                openingVelocityPxPerSecond = decisiveVelocity,
                flickVelocityPxPerSecond = flickVelocity,
            ),
        )
    }

    @Test fun decisiveFlickRequiresTheExtraVelocityMultiplier() {
        assertFalse(
            isDecisiveFullSwipeFlick(
                startedSide = SwipeSide.None,
                side = SwipeSide.End,
                distancePx = 200f,
                revealOffsetPx = 192f,
                openingVelocityPxPerSecond = decisiveVelocity - 1f,
                flickVelocityPxPerSecond = flickVelocity,
            ),
        )
    }

    @Test fun decisiveFlickOnlyStartsFromAClosedRow() {
        // A fast swipe that began on an already-revealed side is a collapse/switch gesture, not a full swipe.
        assertFalse(
            isDecisiveFullSwipeFlick(
                startedSide = SwipeSide.End,
                side = SwipeSide.End,
                distancePx = 400f,
                revealOffsetPx = 192f,
                openingVelocityPxPerSecond = decisiveVelocity * 2f,
                flickVelocityPxPerSecond = flickVelocity,
            ),
        )
    }

    @Test fun decisiveFlickRequiresAnOpeningDirection() {
        assertFalse(
            isDecisiveFullSwipeFlick(
                startedSide = SwipeSide.None,
                side = SwipeSide.None,
                distancePx = 0f,
                revealOffsetPx = 0f,
                openingVelocityPxPerSecond = decisiveVelocity * 2f,
                flickVelocityPxPerSecond = flickVelocity,
            ),
        )
    }

    @Test fun decisiveFlickWorksForBothEdges() {
        for (side in listOf(SwipeSide.Start, SwipeSide.End)) {
            assertTrue(
                side.name,
                isDecisiveFullSwipeFlick(
                    startedSide = SwipeSide.None,
                    side = side,
                    distancePx = 220f,
                    revealOffsetPx = 192f,
                    openingVelocityPxPerSecond = decisiveVelocity,
                    flickVelocityPxPerSecond = flickVelocity,
                ),
            )
        }
    }
}
