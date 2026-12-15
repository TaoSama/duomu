package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.HubHttpException
import io.github.taosama.duomu.data.PendingDecision
import org.json.JSONObject
import java.io.IOException

internal class CheckProtocol(
    private val readDecision: suspend (String) -> JSONObject,
    private val refreshPending: suspend (String) -> PendingDecision?,
    private val postDecision: suspend (DecisionAction) -> Boolean,
    private val isCurrent: () -> Boolean,
) {
    suspend fun run(action: DecisionAction, fresh: Boolean): DecisionResult {
        if (!isCurrent()) return DecisionResult.SESSION_CHANGED
        try {
            if (!fresh) {
                val pending = refreshPending(action.id)
                if (!isCurrent()) return DecisionResult.SESSION_CHANGED
                if (pending == null) return DecisionResult.ALREADY_CLOSED
                if (!action.matches(pending)) return DecisionResult.CHANGED
            }
            if (!action.matchesOpen(readDecision(action.id))) {
                return refreshedResult(action)
            }
            if (!isCurrent() || !postDecision(action) || !isCurrent()) return DecisionResult.SESSION_CHANGED
            return when {
                action.trimmedReply != null -> if (action.delegated) DecisionResult.DELEGATED else DecisionResult.REPLIED
                action.choice != null -> DecisionResult.CHOSEN
                else -> DecisionResult.ACKNOWLEDGED
            }
        } catch (error: IOException) {
            error.throwIfUnauthorized()
            return reconcile(action, error)
        }
    }

    private suspend fun refreshedResult(action: DecisionAction): DecisionResult {
        val pending = refreshPending(action.id)
        return when {
            !isCurrent() -> DecisionResult.SESSION_CHANGED
            pending == null -> DecisionResult.ALREADY_CLOSED
            else -> DecisionResult.CHANGED
        }
    }

    private suspend fun reconcile(action: DecisionAction, error: IOException): DecisionResult {
        if (!isCurrent()) return DecisionResult.SESSION_CHANGED
        val open = try {
            action.matchesOpen(readDecision(action.id))
        } catch (failure: IOException) {
            failure.throwIfUnauthorized()
            if (failure is HubHttpException && failure.status == 404) false else null
        }
        val pending = try {
            refreshPending(action.id)
        } catch (failure: IOException) {
            failure.throwIfUnauthorized()
            return if (isCurrent()) DecisionResult.UNVERIFIED else DecisionResult.SESSION_CHANGED
        }
        return when {
            !isCurrent() -> DecisionResult.SESSION_CHANGED
            pending == null -> DecisionResult.ALREADY_CLOSED
            !action.matches(pending) || open == false ||
                (error is HubHttpException && SyncPolicy.settleStatus(error.status)) -> DecisionResult.CHANGED
            open == true -> DecisionResult.STILL_OPEN
            else -> DecisionResult.UNVERIFIED
        }
    }

    private fun IOException.throwIfUnauthorized() {
        if (this is HubHttpException && status == 401) throw this
    }
}
