package io.github.taosama.duomu.notification

import android.app.KeyguardManager
import android.app.Notification
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.util.Log
import androidx.activity.ComponentActivity
import androidx.activity.viewModels
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.ViewModel
import androidx.lifecycle.lifecycleScope
import androidx.lifecycle.repeatOnLifecycle
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.R
import io.github.taosama.duomu.data.PendingDecision
import io.github.taosama.duomu.sync.DecisionAction
import io.github.taosama.duomu.sync.DecisionResult
import io.github.taosama.duomu.sync.MAX_NATIVE_CHOICES
import io.github.taosama.duomu.sync.nativeChoices
import io.github.taosama.duomu.ui.Routes
import io.github.taosama.duomu.ui.openHubRoute
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Deferred
import kotlinx.coroutines.async
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.collectLatest
import kotlinx.coroutines.launch

private const val ACTION = "io.github.taosama.collie.action.DECIDE_NOTIFICATION"
private const val AUTHORITY = "decide"
private const val SCHEME = "collie-notification"
private const val CHOICE = "choice"
private const val TAG = "DuomuNotificationAction"
private val scopeHash = Regex("[a-f0-9]{64}")

internal sealed interface DecisionNotificationButton {
    val label: String

    fun pendingIntent(
        onSubmit: (DecisionAction) -> PendingIntent,
        onOpen: (String) -> PendingIntent,
    ): PendingIntent = when (this) {
        is Submit -> onSubmit(action)
        is Open -> onOpen(route)
    }

    data class Submit(override val label: String, val action: DecisionAction) : DecisionNotificationButton
    data class Open(override val label: String, val route: String) : DecisionNotificationButton
}

/**
 * The decision actions a notification should offer for [this] pending decision.
 * A check-only decision yields one acknowledge action; a choice decision yields one action per
 * native option (1..3 validated by [nativeChoices]). A malformed decision id yields no actions
 * so no dead deep link is ever attached.
 */
internal fun PendingDecision.notificationActions(): List<DecisionAction> = when {
    Routes.decision(id) == null -> emptyList()
    canAcknowledge -> listOf(DecisionAction(id))
    else -> nativeChoices.map { choice -> DecisionAction(id, choice) }
}

/**
 * Resolves the notification buttons for [this] pending decision across all surfaces (ordinary
 * reminders, Xiaomi live island, and vivo SuperX):
 * - Valid check-only or 1..3 distinct-label options yield direct-submit [DecisionNotificationButton.Submit] buttons.
 * - Option lists that cannot fit as direct buttons (>3 options or colliding leading prefixes) fall
 *   back to a single [DecisionNotificationButton.Open] button routed to this decision's deep link
 *   so the notification never loses its action area.
 * - Bare decisions with no options/check or malformed ids yield no buttons.
 */
internal fun PendingDecision.notificationButtons(
    ackLabel: String,
    openLabel: String,
): List<DecisionNotificationButton> {
    val route = Routes.decision(id) ?: return emptyList()
    val actions = notificationActions()
    if (actions.isNotEmpty()) {
        val labels = distinctChoiceLabels(actions.map { it.choice }, ackLabel)
        if (labels != null) {
            return actions.mapIndexed { index, action ->
                DecisionNotificationButton.Submit(labels[index], action)
            }
        }
        return listOf(DecisionNotificationButton.Open(openLabel, route))
    }
    return if (options.size > MAX_NATIVE_CHOICES) {
        listOf(DecisionNotificationButton.Open(openLabel, route))
    } else {
        emptyList()
    }
}

internal fun Notification.Builder.addDecisionButtons(
    context: Context,
    pending: PendingDecision?,
    scope: String,
) {
    val buttons = pending?.notificationButtons(
        ackLabel = context.getString(R.string.decision_acknowledged),
        openLabel = context.getString(R.string.decision_open),
    ).orEmpty()
    buttons.forEach { button ->
        when (button) {
            is DecisionNotificationButton.Submit -> addAction(
                Notification.Action.Builder(
                    null,
                    button.label,
                    decisionActionPendingIntent(context, scope, button.action),
                ).setAuthenticationRequired(true).build(),
            )
            is DecisionNotificationButton.Open -> addAction(
                Notification.Action.Builder(
                    null,
                    button.label,
                    Routes.pendingIntent(context, button.route, scope),
                ).build(),
            )
        }
    }
}

internal fun isDeviceLocked(context: Context): Boolean =
    context.getSystemService(KeyguardManager::class.java)?.isDeviceLocked == true

internal fun decisionActionIntent(
    context: Context,
    scope: String,
    action: DecisionAction,
): Intent = Intent(context, DecisionNotificationActivity::class.java).setAction(ACTION)
    .setData(decisionActionUri(scope, action))
    .putExtra(CHOICE, action.choice)
    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)

/**
 * PendingIntent that delivers one decision action to the translucent decision activity. The full
 * option text travels in the CHOICE extra so submission and the confirmation dialog keep the
 * verbatim web option; notification and RemoteViews button labels are shaped separately by
 * [shortChoiceLabel].
 */
internal fun decisionActionPendingIntent(
    context: Context,
    scope: String,
    action: DecisionAction,
): PendingIntent = PendingIntent.getActivity(
    context,
    0,
    decisionActionIntent(context, scope, action),
    PendingIntent.FLAG_IMMUTABLE,
)

internal data class ScopedNotificationDecision(val scope: String, val action: DecisionAction) {
    val route: String get() = requireNotNull(Routes.decision(action.id))

    companion object {
        fun from(scope: String, id: String, key: String, choice: String?): ScopedNotificationDecision? {
            if (!scopeHash.matches(scope) || Routes.decision(id)?.let(Routes::valid) != true ||
                choice?.isBlank() == true
            ) return null
            val action = DecisionAction(id, choice)
            return if (key == action.actionKey()) ScopedNotificationDecision(scope, action) else null
        }
    }
}

internal fun decisionActionUri(scope: String, action: DecisionAction): Uri =
    Uri.Builder().scheme(SCHEME).authority(AUTHORITY)
        .appendPath(scope).appendPath(action.id).appendPath(action.actionKey()).build()

internal fun DecisionAction.actionKey(): String = if (choice == null) "ack" else noticeDigest(choice)

internal val DecisionResult.shouldOpenWeb: Boolean
    get() = when (this) {
        DecisionResult.ACKNOWLEDGED, DecisionResult.CHOSEN,
        DecisionResult.IN_FLIGHT, DecisionResult.SESSION_CHANGED -> false
        else -> true
    }

private fun requestFrom(intent: Intent): ScopedNotificationDecision? {
    val data = intent.data ?: return null
    if (intent.action != ACTION || data.scheme != SCHEME || data.authority != AUTHORITY) return null
    val path = data.pathSegments
    if (path.size != 3) return null
    return ScopedNotificationDecision.from(path[0], path[1], path[2], intent.getStringExtra(CHOICE))
}

internal class DecisionUnlockGate(
    private val isLocked: () -> Boolean,
    private val requestDismiss: (onSucceeded: () -> Unit, onAborted: () -> Unit) -> Boolean,
    private val onSubmit: (ScopedNotificationDecision) -> Unit,
    private val onAbort: () -> Unit,
) {
    private var pending: ScopedNotificationDecision? = null
    var awaitingUnlock: Boolean = false
        private set

    fun handle(request: ScopedNotificationDecision) {
        if (!isLocked()) {
            pending = null
            onSubmit(request)
            return
        }
        pending = request
        if (awaitingUnlock) return
        awaitingUnlock = true
        val started = requestDismiss(
            {
                awaitingUnlock = false
                val ready = pending
                pending = null
                if (ready == null) return@requestDismiss
                if (isLocked()) {
                    onAbort()
                } else {
                    onSubmit(ready)
                }
            },
            {
                awaitingUnlock = false
                pending = null
                onAbort()
            },
        )
        if (!started) {
            awaitingUnlock = false
            pending = null
            onAbort()
        }
    }
}

class DecisionNotificationActivity : ComponentActivity() {
    private val dispatch: DecisionNotificationDispatch by viewModels()
    private val unlockGate by lazy {
        DecisionUnlockGate(
            isLocked = { isDeviceLocked(this) },
            requestDismiss = { onSucceeded, onAborted ->
                val keyguard = getSystemService(KeyguardManager::class.java) ?: return@DecisionUnlockGate false
                keyguard.requestDismissKeyguard(
                    this,
                    object : KeyguardManager.KeyguardDismissCallback() {
                        override fun onDismissSucceeded() {
                            if (!isFinishing && !isDestroyed) onSucceeded()
                        }

                        override fun onDismissCancelled() = onAborted()

                        override fun onDismissError() = onAborted()
                    },
                )
                true
            },
            onSubmit = ::submit,
            onAbort = {
                if (dispatch.active.value == null && !isFinishing) finish()
            },
        )
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        handleIntent(intent)
        val runtime = (application as DuomuApplication).runtime
        lifecycleScope.launch {
            repeatOnLifecycle(Lifecycle.State.RESUMED) {
                dispatch.active.collectLatest { submission ->
                    if (submission == null) return@collectLatest
                    val outcome = submission.result.await()
                    if (isFinishing || !dispatch.consume(submission)) return@collectLatest
                    val request = submission.request
                    if (outcome.shouldOpenWeb) openHubRoute(runtime.state.value, request.route, request.scope)
                    finish()
                }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        setIntent(intent)
        handleIntent(intent)
    }

    private fun handleIntent(intent: Intent) {
        val request = requestFrom(intent)
        if (request == null) {
            if (dispatch.active.value == null && !unlockGate.awaitingUnlock) finish()
            return
        }
        unlockGate.handle(request)
    }

    private fun submit(request: ScopedNotificationDecision) {
        val runtime = (application as DuomuApplication).runtime
        dispatch.send(request, runtime.appScope, runtime::acknowledge, runtime::decide)
    }
}

internal data class DecisionNotificationSubmission(
    val request: ScopedNotificationDecision,
    val result: Deferred<DecisionResult>,
)

internal class DecisionNotificationDispatch : ViewModel() {
    private val inFlight = mutableMapOf<ScopedNotificationDecision, Deferred<DecisionResult>>()
    private val mutableActive = MutableStateFlow<DecisionNotificationSubmission?>(null)
    val active = mutableActive.asStateFlow()

    fun send(
        request: ScopedNotificationDecision,
        appScope: CoroutineScope,
        acknowledge: suspend (String, String) -> DecisionResult,
        decide: suspend (String, String, String) -> DecisionResult,
    ) {
        if (mutableActive.value?.request == request) return
        inFlight.values.removeAll { it.isCompleted }
        // A new tap changes which result may navigate. Accepted writes outlive the activity.
        val result = inFlight.getOrPut(request) {
            appScope.async {
                try {
                    val (id, choice) = request.action
                    if (choice == null) acknowledge(id, request.scope) else decide(id, choice, request.scope)
                } catch (error: CancellationException) {
                    throw error
                } catch (error: RuntimeException) {
                    Log.w(TAG, "Could not process the notification action", error)
                    DecisionResult.UNVERIFIED
                }
            }
        }
        mutableActive.value = DecisionNotificationSubmission(request, result)
    }

    fun consume(submission: DecisionNotificationSubmission): Boolean {
        if (mutableActive.value !== submission) return false
        mutableActive.value = null
        return true
    }
}
