package persona.android

import android.os.Looper
import java.util.concurrent.CopyOnWriteArrayList
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Job
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotSame
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.LooperMode
import org.robolectric.annotation.experimental.LazyApplication
import org.robolectric.util.ReflectionHelpers
import persona.platform.notify.FleetFeed
import persona.platform.notify.NotificationRuntime
import persona.platform.notify.Notifier
import persona.platform.notify.Notify

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = PersonaApp::class)
@LazyApplication(LazyApplication.LazyLoad.ON)
@LooperMode(LooperMode.Mode.PAUSED)
class PersonaAppTeardownTest {
    @Test fun terminationCancelsApplicationWorkAndRestoresThePreviousCrashHandler() {
        val original = Thread.getDefaultUncaughtExceptionHandler()
        val uncaught = CopyOnWriteArrayList<Throwable>()
        val previous = Thread.UncaughtExceptionHandler { _, failure -> uncaught.add(failure) }
        Thread.setDefaultUncaughtExceptionHandler(previous)
        try {
            val app = RuntimeEnvironment.getApplication() as PersonaApp
            val appJob = checkNotNull(app.scope.coroutineContext[Job])
            val backgroundJob = checkNotNull(app.backgroundScope.coroutineContext[Job])
            val startup = ReflectionHelpers.getField<Job>(app.runtime, "startup")
            val surfaceJob = ReflectionHelpers.getField<Job>(app.surfaces, "collectionJob")
            val fleet = ReflectionHelpers.getField<FleetFeed>(app.surfaces, "fleet")
            val fleetJob = ReflectionHelpers.getField<Job>(fleet, "collectionJob")
            val notifications = ReflectionHelpers.getField<NotificationRuntime>(Notify, "installedRuntime")
            val notifier = ReflectionHelpers.getField<Notifier>(notifications, "notifier")
            val notifierJob = checkNotNull(ReflectionHelpers.getField<CoroutineScope>(notifier, "scope").coroutineContext[Job])
            try {
                assertTrue(appJob.isActive)
                assertTrue(surfaceJob.isActive)
                assertTrue(fleetJob.isActive)
                assertFalse(ReflectionHelpers.getField<Boolean>(notifications, "started"))
                assertTrue(notifierJob.isActive)
                assertNotSame(previous, Thread.getDefaultUncaughtExceptionHandler())
            } finally {
                app.onTerminate()
            }

            assertTrue(appJob.isCancelled)
            assertTrue(backgroundJob.isCompleted)
            assertTrue(startup.isCompleted)
            assertTrue(surfaceJob.isCompleted)
            assertTrue(fleetJob.isCompleted)
            assertTrue(notifierJob.isCancelled)
            assertSame(previous, Thread.getDefaultUncaughtExceptionHandler())
            shadowOf(Looper.getMainLooper()).idle()
            assertFalse(ReflectionHelpers.getField<Boolean>(notifications, "started"))
            assertNull(ReflectionHelpers.getField<Job?>(fleet, "collectionJob"))

            val failure = IllegalStateException("Uncaught after application termination")
            val worker = Thread { throw failure }
            worker.start()
            worker.join(5_000)
            assertEquals(listOf(failure), uncaught.toList())
        } finally {
            Thread.setDefaultUncaughtExceptionHandler(original)
        }
    }
}
