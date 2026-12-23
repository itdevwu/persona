package persona.platform.phonetools.control

import android.content.Context
import android.graphics.Rect
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.resetMain
import kotlinx.coroutines.test.runTest
import kotlinx.coroutines.test.setMain
import org.junit.After
import org.junit.Before
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

/**
 * Review item #1/#2/#4 regression coverage for the named-ref IME fallback. A named ref that does
 * not resolve (or a named node that is not focused and cannot be bound to the live IME editor)
 * must fail WITHOUT invoking the IME writer, so text can never land in a different focused
 * composer. The IME commit is injected as a recorder; the real service/InputConnection is not
 * involved.
 */
@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class NamedRefImeGuardTest {
    private val context = ApplicationProvider.getApplicationContext<Context>()
    private val owner = "com.example.searchapp"

    @Before
    fun installMainDispatcher() {
        // The controller/IME paths hop to Dispatchers.Main.immediate for EditorInfo/Connection;
        // bridge Main to the unconfined test dispatcher so Robolectric's paused looper cannot hang.
        Dispatchers.setMain(UnconfinedTestDispatcher())
    }

    @After
    fun tearDown() {
        Dispatchers.resetMain()
        PhoneControlGateState.resetForShutdown()
        PhoneControlAccessibilityService.setInstanceForTest(null)
    }

    private class RecordingIme : ImeCommitFn {
        var calls = 0
        var lastBinding: NamedEditorBinding? = null
        var result = false
        override suspend fun commit(
            service: PhoneControlAccessibilityService,
            owner: String,
            windowId: Int,
            displayId: Int,
            text: String,
            authorize: (ActionRiskContext) -> Boolean,
            freshScreen: () -> CollectedScreen?,
            binding: NamedEditorBinding?,
        ): Boolean {
            calls++
            lastBinding = binding
            return result
        }
    }

    private fun setupService(root: AccessibilityNodeInfo, windowId: Int = 7): PhoneControlAccessibilityService {
        PhoneControlGateState.update(master = true, otp = true)
        val service = org.robolectric.Robolectric.setupService(PhoneControlAccessibilityService::class.java)
        PhoneControlAccessibilityService.setInstanceForTest(service)
        val window = AccessibilityWindowInfo.obtain()
        shadowOf(window).apply {
            setId(windowId)
            setType(AccessibilityWindowInfo.TYPE_APPLICATION)
            setRoot(root)
            setFocused(false)
            setActive(true)
            setLayer(2)
        }
        shadowOf(service).setWindows(listOf(window))
        return service
    }

    private fun editorNode(pkg: String, focused: Boolean, wid: Int = 7): AccessibilityNodeInfo {
        val node = AccessibilityNodeInfo.obtain().apply {
            packageName = pkg
            className = "android.widget.EditText"
            isVisibleToUser = true
            isEnabled = true
            isEditable = true
            this.isFocused = focused
            setBoundsInScreen(Rect(120, 400, 960, 560))
            viewIdResourceName = "$pkg:id/search_box"
        }
        shadowOf(node).setAccessibilityWindowInfo(
            AccessibilityWindowInfo.obtain().also { w ->
                shadowOf(w).apply {
                    setId(wid)
                    setType(AccessibilityWindowInfo.TYPE_APPLICATION)
                    setRoot(node)
                    setActive(true)
                }
            },
        )
        shadowOf(node).setRefreshReturnValue(true)
        return node
    }

    private suspend fun snapshotTarget(
        service: PhoneControlAccessibilityService,
        ime: RecordingIme,
        root: AccessibilityNodeInfo,
    ): Pair<AndroidScreenController, String> {
        val controller = AndroidScreenController(
            context = context,
            notifications = NotificationBuffer(),
            serviceProvider = { service },
            imeCommit = ime,
            actionSettleMs = 0L,
            emptyTreeRetryDelayMs = 0L,
        )
        val snap = controller.captureSnapshot(includeScreenshot = false)
        return controller to snap.snapshotId
    }

    @Test
    fun missingNamedRefWithAnotherFocusedEditorFailsAndNeverWrites() = runTest {
        val otherComposer = editorNode(owner, focused = true)
        val service = setupService(otherComposer)
        val ime = RecordingIme()
        val (controller, snapshotId) = snapshotTarget(service, ime, otherComposer)

        val outcome = controller.inputText(
            ref = "@e999",
            snapshotId = snapshotId,
            text = "机械键盘",
            clearFirst = false,
            authorize = { true },
        )

        assertTrue("expected failure, got $outcome", outcome is ActionOutcome.Failed)
        assertEquals("a missing named ref must not invoke any IME write", 0, ime.calls)
        assertTrue((outcome as ActionOutcome.Failed).error.contains("ref not found"))
    }

    @Test
    fun unresolvedRefDoesNotFallBackEvenWhenImeWouldSucceed() = runTest {
        val root = editorNode(owner, focused = true)
        val service = setupService(root)
        val ime = RecordingIme().apply { result = true } // even a successful IME commit must not run
        val (controller, snapshotId) = snapshotTarget(service, ime, root)

        val outcome = controller.inputText("@e404", snapshotId, "键盘", false) { true }

        assertTrue(outcome is ActionOutcome.Failed)
        assertEquals(0, ime.calls)
    }

    @Test
    fun unfocusedNamedNodePassesBindingButImeRejectedFailsClosed() = runTest {
        val named = editorNode(owner, focused = false)
        val service = setupService(named)
        val ime = RecordingIme().apply { result = false }
        val (controller, snapshotId) = snapshotTarget(service, ime, named)

        // The named node is @e1 (the only collected node).
        val outcome = controller.inputText("@e1", snapshotId, "机械键盘", false) { true }

        assertTrue("expected failure, got $outcome", outcome is ActionOutcome.Failed)
        assertEquals(1, ime.calls)
        assertNotNull("a named binding must be supplied to the IME seam", ime.lastBinding)
        assertEquals(owner, ime.lastBinding?.owner)
        assertTrue((outcome as ActionOutcome.Failed).error.contains("could not be bound") ||
            outcome.error.contains("IME commit unverified"))
    }

    @Test
    fun unfocusedNamedNodeWithVerifiedImeBindingSucceeds() = runTest {
        val named = editorNode(owner, focused = false)
        val service = setupService(named)
        val ime = RecordingIme().apply { result = true }
        val (controller, snapshotId) = snapshotTarget(service, ime, named)

        val outcome = controller.inputText("@e1", snapshotId, "机械键盘", false) { true }

        assertTrue("expected Ok, got $outcome", outcome is ActionOutcome.Ok)
        assertEquals(1, ime.calls)
        assertNotNull(ime.lastBinding)
    }

    @Test
    fun namedEditorBindingRequiresFocusOrExactIdAndRejectsMismatch() {
        val owner = "com.taobao.idlefish"
        val named = AccessibilityNodeInfo.obtain().apply {
            packageName = owner
            viewIdResourceName = "$owner:id/search_src_text"
        }
        val other = AccessibilityNodeInfo.obtain().apply {
            packageName = owner
            viewIdResourceName = "$owner:id/chat_input"
        }
        val binding = NamedEditorBinding(
            named, owner, expectedViewId = 0x7f0a0001, expectedViewIdName = "$owner:id/search_src_text",
        )

        val focused = AccessibilityNodeInfo.obtain().apply { isFocused = true }
        assertEquals(EditorBindVerdict.MATCHED, verifyNamedEditor(0, null, binding, focused))

        val unfocused = AccessibilityNodeInfo.obtain()
        assertEquals(EditorBindVerdict.MATCHED, verifyNamedEditor(0x7f0a0001, null, binding, unfocused))
        assertEquals(
            EditorBindVerdict.MATCHED,
            verifyNamedEditor(0, "$owner:id/search_src_text", binding, unfocused),
        )
        assertEquals(EditorBindVerdict.ID_MISMATCH, verifyNamedEditor(0x7f0a0002, null, binding, focused))
        assertEquals(
            EditorBindVerdict.ID_MISMATCH,
            verifyNamedEditor(0, "$owner:id/chat_input", binding, focused),
        )
        assertEquals(EditorBindVerdict.UNPROVEN_FOCUS, verifyNamedEditor(0, null, binding, unfocused))
        assertEquals(
            EditorBindVerdict.UNPROVEN_FOCUS,
            verifyNamedEditor(0, "some_other_name", NamedEditorBinding(other, owner, null, null), unfocused),
        )
    }

    @Test
    fun unboundCallWithoutRefMayUseImeSeam() = runTest {
        val focused = editorNode(owner, focused = true)
        val service = setupService(focused)
        val ime = RecordingIme().apply { result = true }
        val (controller, snapshotId) = snapshotTarget(service, ime, focused)

        // ref=null resolves the focused node directly, so it goes through the node path with
        // node.isFocused=true and ACTION_SET_TEXT; the seam is only the fallback when setText fails.
        // Assert the no-ref missing-node branch separately with an empty tree.
        val emptyRoot = AccessibilityNodeInfo.obtain().apply {
            packageName = owner
            isVisibleToUser = false
            setBoundsInScreen(Rect(0, 0, 0, 0))
        }
        val service2 = setupService(emptyRoot)
        val ime2 = RecordingIme().apply { result = true }
        val controller2 = AndroidScreenController(
            context = context,
            notifications = NotificationBuffer(),
            serviceProvider = { service2 },
            imeCommit = ime2,
            actionSettleMs = 0L,
            emptyTreeRetryDelayMs = 0L,
        )
        val snap2 = controller2.captureSnapshot(includeScreenshot = false)
        val outcome = controller2.inputText(null, snap2.snapshotId, "机械键盘", false) { true }
        // With no ref and no resolved node, the unbound IME seam is the allowed current-field path.
        assertTrue("expected Ok via unbound IME, got $outcome", outcome is ActionOutcome.Ok)
        assertEquals("unbound no-ref path may invoke the seam", 1, ime2.calls)
        assertEquals(null, ime2.lastBinding)
    }
}
