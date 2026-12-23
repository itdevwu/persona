package persona.platform.phonetools.control

import android.annotation.TargetApi
import android.os.Build
import android.text.InputType
import android.view.Display
import android.view.accessibility.AccessibilityNodeInfo
import android.view.accessibility.AccessibilityWindowInfo
import android.view.inputmethod.EditorInfo
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import java.lang.ref.WeakReference

// Never retain an InputConnection or a copy of EditorInfo (it may contain surrounding text).
internal class TextObservation(
    val snapshotId: String,
    val owner: String,
    val windowId: Int,
    val uiHash: Long,
    editor: Any?,
    private val observedAt: Long,
) {
    private val observed = WeakReference(editor)
    fun fresh(now: Long): Boolean = now - observedAt in 0L..60_000L
    fun sameEditor(current: Any?): Boolean = current != null && observed.get() === current
}

private val sensitive = Regex(
    "password|passwd|passcode|passphrase|pwd|otp|one[ _-]?time|verification|verify|security[ _-]?code|" +
        "auth[ _-]?code|captcha|2fa|cvv|cvc|\\bpin|密码|口令|验证码|校验码|动态码|安全码|短信码|登录码|确认码|驗證碼|密碼|認証コード|パスワード", // i18n-ignore: field markers
    RegexOption.IGNORE_CASE,
)
private val search = Regex("search|搜索|搜一搜|查找", RegexOption.IGNORE_CASE) // i18n-ignore: field markers
private val code = Regex("[\\p{Nd}\\s-]{4,}")

internal fun safeSearchEditor(type: Int, options: Int, label: String, text: String): Boolean =
    type and (InputType.TYPE_MASK_CLASS or InputType.TYPE_MASK_VARIATION) == InputType.TYPE_CLASS_TEXT &&
        options and EditorInfo.IME_MASK_ACTION == EditorInfo.IME_ACTION_SEARCH &&
        options and EditorInfo.IME_FLAG_NO_PERSONALIZED_LEARNING == 0 &&
        search.containsMatchIn(label) && !sensitive.containsMatchIn(label) &&
        text.isNotBlank() && text.length <= 1024 && text.none { it.isISOControl() } && !code.matches(text)

internal fun safeTextTarget(type: Int, label: String): Boolean {
    if (sensitive.containsMatchIn(label)) return false
    val variation = type and InputType.TYPE_MASK_VARIATION
    return when (type and InputType.TYPE_MASK_CLASS) {
        InputType.TYPE_CLASS_TEXT -> variation != InputType.TYPE_TEXT_VARIATION_PASSWORD &&
            variation != InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD && variation != InputType.TYPE_TEXT_VARIATION_WEB_PASSWORD
        InputType.TYPE_CLASS_NUMBER -> variation != InputType.TYPE_NUMBER_VARIATION_PASSWORD
        else -> true
    }
}

internal fun List<AccessibilityWindowInfo>.ownerApplicationWindows(owner: String): List<AccessibilityWindowInfo> =
    filter {
        it.id >= 0 && it.type == AccessibilityWindowInfo.TYPE_APPLICATION &&
            it.root?.packageName?.toString() == owner
    }

/**
 * Stable ownership anchor for the editor that receives text.
 *
 * Window `isFocused`/`isActive` are not reliable focus signals while an IME is open on some OEM
 * builds (observed on Xiaomi/HyperOS Android 16): the IME window can be the only window reporting
 * focused, or the owner application window can report `isFocused=false` even though its editor has
 * focus and the keyboard is up. Requiring the owner window to be focused/active therefore left the
 * text target unbuilt and every input failed before writing. Focus is re-validated at write time on
 * the live node and the IME InputConnection (with readback), so here we only pick a stable owner
 * application window: focused first, then active, then topmost by layer, then lowest id.
 */
internal fun List<AccessibilityWindowInfo>.textWindow(owner: String): Int? =
    ownerApplicationWindows(owner)
        .sortedWith(
            compareByDescending<AccessibilityWindowInfo> { it.isFocused }
                .thenByDescending { it.isActive }
                .thenByDescending { it.layer }
                .thenBy { it.id },
        )
        .firstOrNull()
        ?.id

/** True when [windowId] is one of this owner's application windows (focus may move between them). */
internal fun List<AccessibilityWindowInfo>.isOwnerApplicationWindow(owner: String, windowId: Int): Boolean =
    ownerApplicationWindows(owner).any { it.id == windowId }

/**
 * Window id to anchor a text target to from the tree's focused editable nodes.
 *
 * Returns the window only when every focused editable node lives in the same owner application
 * window. A focused editable outside the owner's application windows is ignored, and focused
 * editables spread across distinct owner windows are ambiguous (returns null so the caller uses the
 * deterministic owner-window selection instead of silently choosing `firstOrNull`).
 */
internal fun focusedEditableWindowId(
    nodes: List<CollectedNode>,
    windows: List<AccessibilityWindowInfo>,
    owner: String?,
): Int? {
    if (owner.isNullOrBlank()) return null
    val focused = nodes.filter { it.element.editable && it.element.focused }
    if (focused.isEmpty()) return null
    val ids = focused.map { it.node.windowId }.distinct()
    if (ids.size != 1) return null
    val id = ids.single()
    return id.takeIf { windows.isOwnerApplicationWindow(owner, it) }
}

/**
 * Compact, text-free window topology for a hand-off reason when no target can be established.
 * The output is bounded so it fits inside the extension's 480-char reason clip as one closed
 * `wins[…]` token: focus/IME/owner windows are listed first, at most [MAX_SUMMARY_WINDOWS], and
 * package names are tail-clipped. A trailing `+N` count signals omitted windows.
 */
internal fun List<AccessibilityWindowInfo>.windowFocusSummary(): String {
    val ranked = sortedWith(
        compareByDescending<AccessibilityWindowInfo> { it.isFocused || it.type == AccessibilityWindowInfo.TYPE_INPUT_METHOD }
            .thenByDescending { it.type == AccessibilityWindowInfo.TYPE_APPLICATION }
            .thenByDescending { it.layer },
    )
    val shown = ranked.take(MAX_SUMMARY_WINDOWS)
    val items = shown.joinToString(separator = ",") { w ->
        val kind = when (w.type) {
            AccessibilityWindowInfo.TYPE_APPLICATION -> "app"
            AccessibilityWindowInfo.TYPE_INPUT_METHOD -> "ime"
            AccessibilityWindowInfo.TYPE_SYSTEM -> "sys"
            AccessibilityWindowInfo.TYPE_ACCESSIBILITY_OVERLAY -> "ovl"
            else -> "t${w.type}"
        }
        val pkg = w.root?.packageName?.toString()?.let { it.takeLast(12) } ?: "-"
        buildString {
            append(w.id).append(':').append(kind)
            append(if (w.isFocused) "F" else "-")
            append(if (w.isActive) "A" else "-")
            append(':').append(pkg)
        }
    }
    val omitted = size - shown.size
    val suffix = if (omitted > 0) ",+$omitted" else ""
    return "wins[$items$suffix]"
}

private const val MAX_SUMMARY_WINDOWS = 12

/**
 * Evidence that the live IME editor is the exact node the caller named with a `ref` (or its
 * editable descendant). A null [NamedEditorBinding] means the call named no field, so writing the
 * current focused editor is the requested behaviour.
 */
internal data class NamedEditorBinding(
    val node: AccessibilityNodeInfo,
    val owner: String,
    /** The named node's view id resolved to an int, when the platform exposes it. */
    val expectedViewId: Int?,
    /** The named node's `viewIdResourceName` (e.g. `com.app:id/search_src_text`), or null. */
    val expectedViewIdName: String?,
)

internal enum class EditorBindVerdict { MATCHED, ID_MISMATCH, UNPROVEN_FOCUS }

/** Normalize an id/resource name to its last `:`/`/` segment for comparison. */
internal fun idNameSegment(raw: String?): String? {
    val s = raw?.trim().orEmpty()
    if (s.isEmpty()) return null
    return s.substringAfterLast('/').substringAfterLast(':').ifEmpty { s }
}

/**
 * Bind a live [EditorInfo.fieldId]/[EditorInfo.fieldName] to the named node.
 *
 * The node must carry positive focus evidence: either its own `isFocused` flag (refreshed live)
 * or an exact field-id/view-id match, which proves the IME editor belongs to this view even when
 * the accessibility focus flag is stale on an OEM ROM. When both ids are available they must be
 * equal; a mismatch means the IME is bound to a different field and the write must be refused.
 */
internal fun verifyNamedEditor(
    editorFieldId: Int,
    editorFieldName: String?,
    binding: NamedEditorBinding,
    refreshedNode: AccessibilityNodeInfo,
): EditorBindVerdict {
    val nodeViewId = binding.expectedViewId
    if (editorFieldId != 0 && nodeViewId != null && editorFieldId != nodeViewId) {
        return EditorBindVerdict.ID_MISMATCH
    }
    val editorName = idNameSegment(editorFieldName)
    val nodeName = idNameSegment(binding.expectedViewIdName)
    if (editorName != null && nodeName != null && editorName != nodeName) {
        return EditorBindVerdict.ID_MISMATCH
    }
    val intIdProof = editorFieldId != 0 && nodeViewId != null && editorFieldId == nodeViewId
    val nameProof = editorName != null && nodeName != null && editorName == nodeName
    val idProof = intIdProof || nameProof
    return if (refreshedNode.isFocused || idProof) {
        EditorBindVerdict.MATCHED
    } else {
        EditorBindVerdict.UNPROVEN_FOCUS
    }
}

/**
 * Exact whole-field readback. [offset] is `SurroundingText.getOffset()`: a non-zero offset means
 * the returned window is only a suffix/partial slice, so equality plus cursor position could be
 * satisfied by an appended write; require the slice to start at 0 like [commitSearch] does.
 */
internal fun wholeTextReadbackMatches(
    expected: String,
    surrounding: CharSequence?,
    selectionStart: Int,
    selectionEnd: Int,
    offset: Int,
): Boolean = offset == 0 &&
    surrounding != null &&
    expected.contentEquals(surrounding) &&
    selectionStart == expected.length &&
    selectionEnd == expected.length

/** Absolute `setSelection` range that selects a [SurroundingText] slice starting at [offset]. */
internal fun selectSurroundingRange(offset: Int, surroundingLength: Int): Pair<Int, Int>? =
    if (surroundingLength <= 0) null else offset to offset + surroundingLength

internal suspend fun PhoneControlAccessibilityService.activeEditor(): EditorInfo? {
    if (Build.VERSION.SDK_INT < 33 || !PhoneControlGateState.isMasterEnabled()) return null
    return withContext(Dispatchers.Main.immediate) {
        runCatching { inputMethod?.takeIf { it.currentInputStarted }?.currentInputEditorInfo }.getOrNull()
    }
}

internal fun AccessibilityNodeInfo.acceptsDirectText(): Boolean =
    isEditable || actionList.any { it.id == AccessibilityNodeInfo.ACTION_SET_TEXT }

/**
 * Sensitive-field verdict for a live IME [EditorInfo] when the accessibility tree exposes no
 * node at all (self-drawn editors such as the Xianyu description box). The same password/OTP
 * markers and input-type rules as the node path apply.
 */
internal fun editorInfoIsSensitive(inputType: Int, label: String): Boolean =
    !safeTextTarget(inputType, label) || sensitive.containsMatchIn(label)

/**
 * Hash-only whole-field readback for the shell KEYCODE_PASTE path, which never receives the
 * plaintext (the uid-2000 helper injects the key and the system editor reads the clip itself).
 *
 * Returns `true` when the full SurroundingText slice starts at offset 0 and hashes to
 * [expectedSha256]; `false` when a complete slice is available but the hash differs; `null`
 * when the live IME connection cannot provide a whole-field slice. Never returns field text.
 */
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.focusedTextHashVerdict(
    expectedSha256: String,
): Boolean? {
    val editor = activeEditor() ?: return null
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return null
    val around = runCatching { connection.getSurroundingText(4096, 4096, 0) }.getOrNull() ?: return null
    if (around.offset != 0) return null
    val actual = ClipboardProvenanceLedger.sha256Hex(around.text.toString().toByteArray(Charsets.UTF_8))
    return actual.equals(expectedSha256.trim().lowercase(), ignoreCase = true)
}

internal fun AccessibilityNodeInfo.isSensitiveField(): Boolean =
    isPassword || (Build.VERSION.SDK_INT >= 34 && isAccessibilityDataSensitive)

internal fun AccessibilityNodeInfo.targetLabel(): String =
    listOfNotNull(hintText, contentDescription, viewIdResourceName, text).joinToString(" ")

internal fun CollectedScreen.safeForSearch(): Boolean =
    imeVisible && !hasPasswordField && nodes.none {
        it.element.editable || it.element.secret || it.node.isSensitiveField() ||
            !safeTextTarget(it.node.inputType, it.node.targetLabel())
    } && visibleTexts.none(sensitive::containsMatchIn)

// Use the observed editor's identity, not connection wrapper identity (Android may allocate
// a wrapper per getter). Read at most one character on either side before submitting. Never
// emulate clear_first with selection/deletion: only an empty field supports either mode here.
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.commitSearch(
    target: TextObservation,
    text: String,
    authorize: (ActionRiskContext) -> Boolean,
    freshScreen: () -> CollectedScreen?,
): Boolean {
    val editor = activeEditor() ?: return false
    if (!target.sameEditor(editor) || editor.packageName != target.owner) return false
    fun currentLabel() = listOfNotNull(editor.hintText, editor.label, editor.fieldName).joinToString(" ")
    val label = currentLabel()
    if (editor.privateImeOptions != null || editor.actionLabel != null) return false
    if (!safeSearchEditor(editor.inputType, editor.imeOptions, label, text)) return false
    val screen = freshScreen()?.takeIf { it.safeForSearch() } ?: return false
    val risk = ActionRiskContext("input_text", label, editor.fieldName.orEmpty(), target.owner, screen.visibleTexts)
    if (!authorize(risk)) return false
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return false
    return commitOnce(
        text,
        matches = { expected ->
            if (!target.sameEditor(activeEditor()) || !authorize(risk)) return@commitOnce false
            val around = connection.getSurroundingText(expected.length + 1, 1, 0) ?: return@commitOnce false
            // The same connection may answer after focus moved. A delayed echo is not confirmation.
            around.offset == 0 && around.selectionStart == expected.length && around.selectionEnd == expected.length &&
                expected.contentEquals(around.text) && target.sameEditor(activeEditor()) &&
                windowsOnDisplay(Display.DEFAULT_DISPLAY).textWindow(target.owner) == target.windowId && authorize(risk)
        },
        dispatch = { value ->
            // The binder read can block while the user switches screens.
            if (freshScreen()?.safeForSearch() != true) return@commitOnce false
            withContext(Dispatchers.Main.immediate) {
                val ime = inputMethod ?: return@withContext false
                if (!authorize(risk) || !PhoneControlGateState.isMasterEnabled() ||
                    PhoneControlAccessibilityService.instance.value !== this@commitSearch ||
                    !ime.currentInputStarted || ime.currentInputEditorInfo !== editor ||
                    editor.packageName != target.owner || editor.privateImeOptions != null || editor.actionLabel != null ||
                    currentLabel() != label || !safeSearchEditor(editor.inputType, editor.imeOptions, label, value)
                ) return@withContext false
                currentCoroutineContext().ensureActive()
                connection.commitText(value, 1, null)
                true
            }
        },
    )
}

/**
 * Generic whole-text entry through the currently focused editor's InputConnection, used as the
 * foreground fallback when a node rejects ACTION_SET_TEXT (some custom search views expose a node
 * but do not implement setText; their IME connection still accepts commitText, including CJK).
 *
 * Safety binding: when [binding] is non-null (the caller named a `ref`), the live IME editor must
 * be provably that node (or its editable descendant): a fresh focus flag or an exact fieldId/viewId
 * match. Otherwise this returns false without writing, so the text can never land in a different
 * focused composer. When [binding] is null the caller asked for the current focused field. This is
 * intentionally foreground-only; background virtual-display CJK entry is tracked separately.
 *
 * It commits once and reads text and cursor back on the same connection; an unverified write is
 * never success.
 */
@TargetApi(33)
internal suspend fun PhoneControlAccessibilityService.commitFocusedText(
    owner: String,
    windowId: Int,
    displayId: Int,
    text: String,
    authorize: (ActionRiskContext) -> Boolean,
    freshScreen: () -> CollectedScreen?,
    binding: NamedEditorBinding? = null,
): Boolean {
    val editor = activeEditor() ?: return false
    if (editor.packageName != owner) return false
    if (editor.privateImeOptions != null || editor.actionLabel != null) return false
    val label = listOfNotNull(editor.hintText, editor.label, editor.fieldName).joinToString(" ")
    if (!safeTextTarget(editor.inputType, label) || sensitive.containsMatchIn(label)) return false
    val screen = freshScreen()?.takeIf { !it.hasPasswordField } ?: return false
    val risk = ActionRiskContext("input_text", label, editor.fieldName.orEmpty(), owner, screen.visibleTexts)
    if (!authorize(risk)) return false

    // Named-ref safety gate: the live editor must be the named node/descendant before any write.
    fun bindingHolds(current: EditorInfo?): Boolean {
        val b = binding ?: return true
        val live = runCatching { b.node.refresh(); b.node }.getOrNull() ?: return false
        if (live.packageName?.toString() != owner) return false
        return verifyNamedEditor(current?.fieldId ?: 0, current?.fieldName, b, live) ==
            EditorBindVerdict.MATCHED
    }
    if (!bindingHolds(editor)) return false

    fun editorStillCurrent(active: EditorInfo?): Boolean =
        active != null && active === editor && active.packageName == owner &&
            active.privateImeOptions == null && active.actionLabel == null &&
            safeTextTarget(active.inputType, label) && bindingHolds(active)
    val connection = withContext(Dispatchers.Main.immediate) {
        inputMethod?.takeIf { it.currentInputStarted && it.currentInputEditorInfo === editor }?.currentInputConnection
    } ?: return false

    suspend fun readbackMatches(expected: String): Boolean {
        val current = activeEditor()
        if (!editorStillCurrent(current) || !authorize(risk)) return false
        val around = connection.getSurroundingText(expected.length + 1, 1, 0) ?: return false
        // offset == 0 is required: otherwise the slice can be a suffix and an appended write could
        // still match text+cursor (a delayed/partial echo is not confirmation).
        val exact = wholeTextReadbackMatches(
            expected, around.text, around.selectionStart, around.selectionEnd, around.offset,
        )
        return exact && windowsOnDisplay(displayId).isOwnerApplicationWindow(owner, windowId) && authorize(risk)
    }

    // Already showing the requested value (e.g. a previous attempt landed): verify, do not write again.
    if (readbackMatches(text)) return true

    // Replace the whole field even when it carries prefilled text: select the SurroundingText range
    // (absolute offsets, using its offset) so commitText replaces rather than appends. Verify on the
    // same connection; never retry a mismatch.
    val dispatched = withContext(Dispatchers.Main.immediate) {
        val ime = inputMethod ?: return@withContext false
        val current = ime.currentInputEditorInfo
        if (!authorize(risk) || !PhoneControlGateState.isMasterEnabled() ||
            PhoneControlAccessibilityService.instance.value !== this@commitFocusedText ||
            !ime.currentInputStarted || !editorStillCurrent(current) ||
            !windowsOnDisplay(displayId).isOwnerApplicationWindow(owner, windowId) ||
            freshScreen()?.hasPasswordField == true
        ) return@withContext false
        currentCoroutineContext().ensureActive()
        val surrounding = runCatching {
            connection.getSurroundingText(4096, 4096, 0)
        }.getOrNull()
        val existing = surrounding?.text?.toString().orEmpty()
        if (surrounding != null && existing.isNotEmpty()) {
            // SurroundingText offsets are absolute within the editor; select exactly this slice.
            val range = selectSurroundingRange(surrounding.offset, existing.length)
            if (range != null) {
                runCatching { connection.setSelection(range.first, range.second) }
                    .onFailure { /* selection is best-effort; readback verifies the result */ }
            }
        }
        connection.commitText(text, 1, null)
        true
    }
    return dispatched && readbackMatches(text)
}

// commitText returns void. Verify on the same connection, never retry on a mismatch.
internal suspend fun commitOnce(
    text: String,
    matches: suspend (String) -> Boolean,
    dispatch: suspend (String) -> Boolean,
): Boolean = matches("") && dispatch(text) && matches(text)

/**
 * Seam around the verified IME commit so controller-level tests can prove the named-ref safety
 * branches never invoke a write into an unbound/focused-other editor.
 */
internal fun interface ImeCommitFn {
    suspend fun commit(
        service: PhoneControlAccessibilityService,
        owner: String,
        windowId: Int,
        displayId: Int,
        text: String,
        authorize: (ActionRiskContext) -> Boolean,
        freshScreen: () -> CollectedScreen?,
        binding: NamedEditorBinding?,
    ): Boolean
}

internal val defaultImeCommit: ImeCommitFn = ImeCommitFn { service, owner, windowId, displayId, text, authorize, freshScreen, binding ->
    service.commitFocusedText(owner, windowId, displayId, text, authorize, freshScreen, binding)
}
