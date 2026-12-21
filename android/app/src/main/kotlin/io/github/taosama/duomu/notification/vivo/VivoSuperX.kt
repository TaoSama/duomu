package io.github.taosama.duomu.notification.vivo

import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.util.Log
import io.github.taosama.duomu.R
import io.github.taosama.duomu.diagnostics.VIVO_OS_VERSION
import io.github.taosama.duomu.diagnostics.readRomProperties
import io.github.taosama.duomu.notification.decisionActionIntent
import io.github.taosama.duomu.sync.DecisionAction
import java.lang.reflect.InvocationTargetException

/**
 * vivo OriginOS SuperX (原子岛/超级岛) protocol constants and pure data mapping.
 *
 * The Duomu notification pipeline is vendor-neutral: [io.github.taosama.duomu.notification.LiveNotifications]
 * keeps posting its ordinary notifications and decision actions. This package only mirrors the
 * primary live [io.github.taosama.duomu.notification.Notice] onto a SuperX card on OriginOS 6+
 * devices whose applicationId is in the build-configured SuperX selfuse package list. The system
 * side authorizes by the sending applicationId rather than the signing certificate, so a local
 * selfuse debug build works with the standard debug key.
 */
internal object VivoSuperX {
    /** Every SuperX notification must be posted under this tag. */
    const val TAG = "VIVO_SUPERX_TAG"

    /** Fixed id for the single mirrored island card (the island shows one primary card). */
    const val NOTIFICATION_ID = 4101

    /** Dedicated channel so the island card has HIGH importance independent of the live channel. */
    const val CHANNEL_ID = "collie_superx_island"

    const val LOG_TAG = "DuomuSuperX"

    const val PREFIX = "notification.superx."
    const val ISLAND_PREFIX = "island.superx."

    // Card body templates (notification.superx.template / island.superx.template).
    const val TEMPLATE_BUTTONS = 8
    const val TEMPLATE_FOCUS = 9

    // notification.superx.operation lifecycle: the SuperX service keeps its own card state
    // machine keyed by (tag, id); re-posting the same card must move it through update/end
    // instead of repeating create.
    const val OPERATION_CREATE = 0
    const val OPERATION_UPDATE = 1
    const val OPERATION_END = 2

    // The vendor card shares its text and actions across surfaces. Only the status bar
    // gets the detailed card; Android's carrier supplies the redacted lock-screen copy.
    const val DISPLAY_BIT_STATUS_BAR = 0x100

    const val BTN_TYPE_FILLED = 1

    // SuperX template 8 accepts at most three positional button slots. This is the vendor
    // protocol limit; it happens to equal the product's native-choice cap (MAX_NATIVE_CHOICES).
    const val MAX_BUTTONS = 3

    /** Base request code for the per-button decision PendingIntents (slot index added). */
    const val BUTTON_REQUEST_BASE = 4200

    // Island layout ids.
    const val ISLAND_LEFT_ICON_TEXT = 1
    const val ISLAND_RIGHT_CAPSULE_TEXT = 6
    const val ISLAND_CLICK_SHOW_CARD = 0

    /**
     * Parse the build-injected SuperX selfuse package list (Gradle property -> string resource).
     * Accepts comma/semicolon/newline separators, trims and de-duplicates. The list is
     * machine-local build configuration and is intentionally absent from the open-source tree:
     * stock builds inject an empty list, so the adapter gate stays closed and the ordinary path
     * is used.
     */
    fun parseSelfusePackages(raw: String?): List<String> =
        raw?.split(',', ';', '\n')
            ?.map { it.trim() }
            ?.filter { it.isNotEmpty() }
            ?.distinct()
            .orEmpty()

    /** All scenes registered through the hidden setSuperXInfosSceneList API. */
    val SCENES = listOf(
        "NAVIGATION", "MOVIE", "HEALTH_REGISTER", "TAXI", "TAKEOUT", "DELIEVERY",
        "CAR_STATE", "METTING", "TRAIN", "FLIGHT", "INCALLING", "VOIPCALL",
        "TIMER", "RIDE_GUIDE", "CRITICAL", "SHOW", "COURSE",
    )

    /** Filled button colours (WCAG AA >= 5.0:1 against white), matched positionally to <= 3 labels. */
    val BUTTON_COLORS = intArrayOf(0xFF1D4ED8.toInt(), 0xFFB45309.toInt(), 0xFFB91C1C.toInt())
    const val BUTTON_TEXT_COLOR = 0xFFFFFFFF.toInt()

    /** Right-island capsule backgrounds by tone (all WCAG AA >= 5.0:1 against white). */
    const val CAPSULE_BACKGROUND = 0xFF1D4ED8.toInt()
    const val CAPSULE_PENDING = 0xFFB45309.toInt()
    const val CAPSULE_REPLY = 0xFF6D28D9.toInt()
    const val CAPSULE_ANOMALY = 0xFFB91C1C.toInt()

    const val SCENE_NAVIGATION = "NAVIGATION"

    /**
     * Resolve the configured SuperX scene code, falling back to [SCENE_NAVIGATION] when blank.
     * Kept build-configurable so a local selfuse profile can select the matching SuperX scene.
     */
    fun resolveScene(raw: String?): String =
        raw?.trim()?.takeIf { it.isNotEmpty() } ?: SCENE_NAVIGATION

    fun isSelfusePackage(packageName: String, selfusePackages: Collection<String>): Boolean =
        packageName in selfusePackages

    /**
     * Numeric OriginOS generation from `ro.vivo.os.version` (the acceptance device reports
     * "16.0" on OriginOS 6). This is a generation number, distinct from the marketing version
     * in `ro.vivo.os.build.display.id` ("OriginOS 6"); the marketing number must not drive the
     * >= 16 button-template gate. Returns null when the property is absent or unparseable, in
     * which case callers stay on the ordinary notification path.
     */
    fun originOsMajorVersion(properties: Map<String, String>): Int? =
        properties[VIVO_OS_VERSION]
            ?.let { Regex("""\d+""").find(it)?.value?.toIntOrNull() }

    /**
     * SuperX button rows (template 8) and the expandable island card require OriginOS 6 (gen 16)
     * and a sending applicationId present in the build-configured [selfusePackages].
     */
    fun supportsSuperX(
        properties: Map<String, String>,
        packageName: String,
        selfusePackages: Collection<String>,
    ): Boolean =
        isSelfusePackage(packageName, selfusePackages) &&
            (originOsMajorVersion(properties) ?: 0) >= 16
}

/**
 * Render-ready SuperX card content. Empty [buttons] selects the text/focus template (9);
 * a non-empty list (truncated to [VivoSuperX.MAX_BUTTONS]) selects the button template (8).
 * All text is already localised by the caller from the existing Notice copy/resources.
 */
internal data class SuperXCardSpec(
    val title: String,
    val content: String,
    val left: String,
    val right: String,
    val highlight: String,
    val normal: String,
    val sub: String,
    val assist: String,
    val buttons: List<String>,
)

/**
 * Map localised notice copy onto the SuperX field shape. Pure on purpose: the Bundle assembly
 * lives in [VivoSuperXNotifier] and is exercised on-device, while this mapping is unit-tested.
 *
 * Template 9 lays `mainHighlightText` (large bold title) and `mainNormalText` (smaller grey
 * summary) out as one inline rich-text flow: with the raw body the summary's opening runs beside
 * the title on the first line and the rest wraps awkwardly to a second line. A leading line
 * break moves the whole summary onto its own line at the text column, and the length cap keeps it
 * to the card's two grey lines (the renderer ellipsizes anyway).
 */
internal fun buildSuperXCardSpec(
    title: String,
    body: String,
    brand: String,
    status: String,
    hint: String,
    buttons: List<String>,
    highlightTitle: String = title,
    subText: String = status,
): SuperXCardSpec {
    val safeTitle = title.ifBlank { brand }
    val safeBody = body.ifBlank { safeTitle }
    val safeStatus = status.ifBlank { brand }
    return SuperXCardSpec(
        title = safeTitle,
        content = safeBody,
        left = brand,
        right = safeStatus,
        highlight = highlightTitle.ifBlank { safeTitle },
        normal = "\n" + capSuperXBody(safeBody, MAX_SUPERX_BODY_CHARS),
        sub = subText.ifBlank { safeStatus },
        assist = hint.ifBlank { safeBody },
        buttons = buttons.map { it.trim() }.filter { it.isNotEmpty() }.take(VivoSuperX.MAX_BUTTONS),
    )
}

/**
 * Pure visual-width cap for template-9 `mainHighlightText` so a running-group title stays on one
 * line (~6 CJK glyphs or ~15 ASCII chars = 30 width units) and does not push `mainNormalText` off
 * the two-line rich-text slot. Callers supply the already-structured candidate text.
 */
internal fun capSuperXHighlight(title: String, maxUnits: Int = MAX_SUPERX_HIGHLIGHT_UNITS): String {
    if (superXWidthUnits(title) <= maxUnits) return title
    var units = 0
    var i = 0
    val budget = (maxUnits - SUPERX_WIDE_UNITS).coerceAtLeast(1)
    while (i < title.length) {
        val cp = title.codePointAt(i)
        val w = superXCharUnits(cp)
        if (units + w > budget) {
            return title.substring(0, i).trimEnd(' ', '·') + "…"
        }
        units += w
        i += Character.charCount(cp)
    }
    return title
}

internal fun superXWidthUnits(text: String): Int {
    var units = 0
    var i = 0
    while (i < text.length) {
        val cp = text.codePointAt(i)
        units += superXCharUnits(cp)
        i += Character.charCount(cp)
    }
    return units
}

private fun superXCharUnits(cp: Int): Int = when {
    cp == ' '.code -> 1
    cp == '·'.code -> 3
    cp == '…'.code || cp > 0x7F -> SUPERX_WIDE_UNITS
    else -> 2
}

/** Caps the focus-card summary by code points, appending an ellipsis when truncated. */
private fun capSuperXBody(body: String, limit: Int): String {
    if (body.codePointCount(0, body.length) <= limit) return body
    return body.substring(0, body.offsetByCodePoints(0, limit - 1)) + "…"
}

private const val SUPERX_WIDE_UNITS = 5

/** Visual-width budget keeping `mainHighlightText` on one line in template 9 (~6 CJK or 15 ASCII). */
internal const val MAX_SUPERX_HIGHLIGHT_UNITS = 30

/** Maximum summary code points carried by the template-9 focus card after the forced line break. */
internal const val MAX_SUPERX_BODY_CHARS = 48

/** One SuperX lifecycle post: the `operation` value and its monotonic `changedRecord`. */
internal data class SuperXCardLifecycle(
    val operation: Int,
    val changedRecord: Int,
)

/**
 * Issues monotonic lifecycle tokens for the single mirrored SuperX card.
 *
 * `changedRecord` is an ordering token: the SuperX service discards an update whose record is
 * not greater than the last accepted one, so every create/update/end post gets the next
 * sequence value. Production instances back the counter with [SuperXCardStore] so process death
 * and restarts never regress `changedRecord` back to 1 over a card OriginOS still hosts.
 */
internal class SuperXCardClock(
    initialSequence: Int = 0,
    private val persistSequence: (Int) -> Boolean = { true },
) {
    constructor(context: Context) : this(SuperXCardStore(context))

    internal constructor(store: SuperXCardStore) : this(
        initialSequence = store.readSequence(),
        persistSequence = store::commitSequence,
    )

    private var sequence = initialSequence.coerceAtLeast(0)

    /**
     * Raises the sequence floor to at least [minSequence] (for example from an active legacy 4101
     * carrier on in-place upgrade) before allocating the next lifecycle token.
     */
    @Synchronized
    fun raiseFloor(minSequence: Int): Boolean {
        if (minSequence <= sequence) return true
        if (!persistSequence(minSequence)) return false
        sequence = minSequence
        return true
    }

    @Synchronized
    private fun next(persist: (Int) -> Boolean): Int? {
        // Never wrap Int.MAX_VALUE back to 1: OriginOS requires strictly increasing records, so
        // exhaustion must degrade instead of emitting a smaller token over a live card.
        if (sequence >= Int.MAX_VALUE) return null
        val candidate = sequence + 1
        if (!persist(candidate)) return null
        sequence = candidate
        return candidate
    }

    @Synchronized
    fun currentSequence(): Int = sequence

    fun create(persist: (Int) -> Boolean = persistSequence): SuperXCardLifecycle? =
        next(persist)?.let { SuperXCardLifecycle(VivoSuperX.OPERATION_CREATE, it) }

    fun update(persist: (Int) -> Boolean = persistSequence): SuperXCardLifecycle? =
        next(persist)?.let { SuperXCardLifecycle(VivoSuperX.OPERATION_UPDATE, it) }

    fun end(persist: (Int) -> Boolean = persistSequence): SuperXCardLifecycle? =
        next(persist)?.let { SuperXCardLifecycle(VivoSuperX.OPERATION_END, it) }

    /**
     * Token for one render of a logical tag: the first mirror of a tag is CREATE, every later
     * render of the same tag (pending count or card body changed) is UPDATE. The SuperX id is
     * fixed, but the caller's tag is the stable vendor-neutral live-notification tag for the
     * scope, so a count change such as 待确认 2 -> 待确认 1 stays on the UPDATE path.
     */
    fun forTag(
        activeTag: String?,
        tag: String,
        persist: (Int) -> Boolean = persistSequence,
    ): SuperXCardLifecycle? =
        if (activeTag == tag) update(persist) else create(persist)
}

/**
 * Default capability probe for the SuperX mirror: configured selfuse package id plus OriginOS
 * generation >= 16. Standard builds (the default Duomu package and every CI/release build)
 * short-circuit before spawning `getprop`, so the adapter stays dormant at zero cost.
 */
internal fun defaultSuperXScene(app: Context): String =
    VivoSuperX.resolveScene(app.getString(R.string.vivo_superx_scene))

internal fun defaultSuperXSupportProbe(app: Context): Boolean {
    val pkg = app.packageName
    val selfusePackages = VivoSuperX.parseSelfusePackages(
        app.getString(R.string.vivo_superx_selfuse_packages),
    )
    if (!VivoSuperX.isSelfusePackage(pkg, selfusePackages)) {
        Log.i(VivoSuperX.LOG_TAG, "SuperX support probe pkg=$pkg not in configured selfuse packages; adapter dormant")
        return false
    }
    val properties = readRomProperties()
    val major = VivoSuperX.originOsMajorVersion(properties)
    val ok = VivoSuperX.supportsSuperX(properties, pkg, selfusePackages)
    Log.i(
        VivoSuperX.LOG_TAG,
        "SuperX support probe pkg=$pkg originOsGeneration=$major " +
            "selfuseCount=${selfusePackages.size} supported=$ok",
    )
    return ok
}

internal fun superXDecisionPendingIntent(
    context: Context,
    scope: String,
    action: DecisionAction,
    index: Int,
): PendingIntent = PendingIntent.getActivity(
    context,
    VivoSuperX.BUTTON_REQUEST_BASE + index,
    decisionActionIntent(context, scope, action),
    PendingIntent.FLAG_IMMUTABLE,
)

internal fun registerSuperXScenes(manager: NotificationManager, packageName: String): Boolean = try {
    val method = NotificationManager::class.java.getDeclaredMethod(
        "setSuperXInfosSceneList",
        List::class.java,
        List::class.java,
        List::class.java,
        List::class.java,
    )
    method.isAccessible = true
    val scenes = ArrayList(VivoSuperX.SCENES)
    val enabled = ArrayList<String>()
    val packages = ArrayList<String>()
    val allowed = ArrayList<String>()
    repeat(VivoSuperX.SCENES.size) {
        enabled.add("true")
        packages.add(packageName)
        allowed.add("true")
    }
    val result = method.invoke(manager, scenes, enabled, packages, allowed)
    if (result is Boolean && !result) {
        Log.w(VivoSuperX.LOG_TAG, "setSuperXInfosSceneList returned false pkg=$packageName")
        return false
    }
    Log.i(
        VivoSuperX.LOG_TAG,
        "setSuperXInfosSceneList accepted result=$result pkg=$packageName scenes=${VivoSuperX.SCENES.size}",
    )
    true
} catch (error: InvocationTargetException) {
    Log.w(VivoSuperX.LOG_TAG, "setSuperXInfosSceneList rejected: ${error.cause}", error.cause)
    false
} catch (error: Exception) {
    Log.w(VivoSuperX.LOG_TAG, "setSuperXInfosSceneList unavailable", error)
    false
}
