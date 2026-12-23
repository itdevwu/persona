package persona.android.errors

import android.app.Application
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.After
import org.junit.Assert.assertNotSame
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35], application = Application::class)
class ErrorReportingTest {
    private val original = Thread.getDefaultUncaughtExceptionHandler()
    private val reporting = ErrorReporting(ApplicationProvider.getApplicationContext<Application>())

    @After fun restoreHandler() {
        reporting.uninstallCrashHandler()
        Thread.setDefaultUncaughtExceptionHandler(original)
    }

    @Test fun uninstallRestoresThePreviousHandlerAfterRepeatedInstall() {
        val previous = Thread.UncaughtExceptionHandler { _, _ -> }
        Thread.setDefaultUncaughtExceptionHandler(previous)

        reporting.installCrashHandler()
        val installed = Thread.getDefaultUncaughtExceptionHandler()
        assertNotSame(previous, installed)
        reporting.installCrashHandler()
        assertSame(installed, Thread.getDefaultUncaughtExceptionHandler())

        reporting.uninstallCrashHandler()
        assertSame(previous, Thread.getDefaultUncaughtExceptionHandler())
        reporting.uninstallCrashHandler()
        assertSame(previous, Thread.getDefaultUncaughtExceptionHandler())
    }

    @Test fun uninstallPreservesANewerHandler() {
        reporting.installCrashHandler()
        val newer = Thread.UncaughtExceptionHandler { _, _ -> }
        Thread.setDefaultUncaughtExceptionHandler(newer)

        reporting.uninstallCrashHandler()
        assertSame(newer, Thread.getDefaultUncaughtExceptionHandler())

        reporting.installCrashHandler()
        assertNotSame(newer, Thread.getDefaultUncaughtExceptionHandler())
        reporting.uninstallCrashHandler()
        assertSame(newer, Thread.getDefaultUncaughtExceptionHandler())
    }

    @Test fun uninstallRestoresAnAbsentHandler() {
        Thread.setDefaultUncaughtExceptionHandler(null)
        reporting.installCrashHandler()
        assertNotNull(Thread.getDefaultUncaughtExceptionHandler())

        reporting.uninstallCrashHandler()
        assertNull(Thread.getDefaultUncaughtExceptionHandler())
    }
}
