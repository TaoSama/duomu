package io.github.taosama.duomu.sync

import android.Manifest
import android.app.Application
import android.app.NotificationManager
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.taosama.duomu.data.HubApi
import io.github.taosama.duomu.data.HubCredentials
import kotlinx.coroutines.CoroutineStart
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.delay
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import org.json.JSONArray
import org.json.JSONObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.util.concurrent.Executor

/** Decision feedback against the real runtime decision path with an in-process fake Hub. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class DecisionFeedbackRuntimeTest {
    private val app get() = RuntimeEnvironment.getApplication()
    private val manager get() = requireNotNull(app.getSystemService(NotificationManager::class.java))
    private val options = listOf("继续", "取消")
    private val runtimes = mutableListOf<CompanionRuntime>()

    @Before
    fun setUp() {
        shadowOf(app).grantPermissions(Manifest.permission.POST_NOTIFICATIONS)
        // Scheduled sync work is outside this test: accept it without running it.
        val idle = Executor { }
        if (!WorkManager.isInitialized()) {
            WorkManager.initialize(app, Configuration.Builder().setExecutor(idle).setTaskExecutor(idle).build())
        }
    }

    @After
    fun tearDown() {
        runtimes.forEach { it.shutDown() }
    }

    private fun fakeHub() = HubApi(
        OkHttpClient.Builder().addInterceptor { chain ->
            val request = chain.request()
            val body = when (request.url.encodedPath) {
                "/api/super/decision" -> JSONObject().put("id", "e12").put("status", "open").put("kind", "options")
                    .put("options", JSONArray(options))
                "/api/super/decide" -> JSONObject().put("ok", true)
                else -> JSONObject()
            }
            Response.Builder().request(request).protocol(Protocol.HTTP_1_1).code(200).message("OK")
                .body(body.toString().toResponseBody("application/json".toMediaType())).build()
        }.build(),
    )

    private fun feedbackCount() = manager.activeNotifications.count { it.tag?.startsWith("collie-decision-feedback/") == true }

    private suspend fun pairedRuntime(): Pair<CompanionRuntime, PairedSession> {
        val runtime = CompanionRuntime(app, fakeHub()).also { runtimes += it }
        withTimeout(10_000) { runtime.awaitReady() }
        val session = PairedSession(HubCredentials("https://hub.example", "device", "token"))
        runtime.paired.value = session
        val pending = JSONObject().put(
            "pending",
            JSONArray().put(JSONObject().put("id", "e12").put("summary", "确认发版").put("options", JSONArray(options))),
        )
        runtime.apply(session, runtime.nextVersion(session), mapOf(Feed.SUPER to pending))
        return runtime to session
    }

    /** Review r1 P1-1: a result read for the old pairing cannot reappear after unpairing. */
    @Test
    fun resultRacingUnpairCannotRestoreAnOldFeedback() = runBlocking {
        for (resultFirst in listOf(true, false)) {
            val (runtime, session) = pairedRuntime()
            val attempt = runtime.notifications.decisionFeedback.begin()
            // Hold the pairing lock so both operations queue, then release them in either order.
            runtime.lock.lock()
            val report = launch(Dispatchers.IO, start = CoroutineStart.UNDISPATCHED) {
                if (!resultFirst) delay(200)
                runtime.reportDecisionFeedback(session.scope, "e12", attempt, DecisionResult.STILL_OPEN)
            }
            val unpair = launch(Dispatchers.IO, start = CoroutineStart.UNDISPATCHED) {
                if (resultFirst) delay(200)
                runtime.unpair(localOnly = true)
            }
            delay(400)
            runtime.lock.unlock()
            withTimeout(10_000) { joinAll(report, unpair) }
            assertEquals("resultFirst=$resultFirst", 0, feedbackCount())
            runtime.shutDown()
        }
    }

    /** R3 P1-3: a success through the ordinary notification button withdraws the SuperX feedback. */
    @Test
    fun successfulStandardRetryClearsExistingSuperXFeedback() = runBlocking {
        val (runtime, session) = pairedRuntime()

        val feedback = runtime.notifications.decisionFeedback
        val superXTap = feedback.begin()
        feedback.report(session.scope, "e12", superXTap, DecisionResult.STILL_OPEN, session.scope)
        assertEquals(1, feedbackCount())

        // The same decision is retried from the ordinary reminder button (DecisionNotificationActivity).
        assertEquals(DecisionResult.CHOSEN, withTimeout(10_000) { runtime.decide("e12", "继续", session.scope) })
        assertEquals(0, feedbackCount())

        // The earlier SuperX tap reporting late cannot bring it back.
        feedback.report(session.scope, "e12", superXTap, DecisionResult.STILL_OPEN, session.scope)
        assertTrue(manager.activeNotifications.none { it.tag?.startsWith("collie-decision-feedback/") == true })
    }

    @Test
    fun crossDeviceDecisionClosureWithdrawsUnconfirmedFeedbackThroughRender() = runBlocking {
        val (runtime, session) = pairedRuntime()
        val attempt = runtime.notifications.decisionFeedback.begin()
        runtime.reportDecisionFeedback(session.scope, "e12", attempt, DecisionResult.UNVERIFIED)
        assertEquals(1, feedbackCount())

        // Decision answered on another device: fresh SUPER snapshot drops e12 from pending.
        val closed = JSONObject().put("pending", JSONArray())
        runtime.apply(session, runtime.nextVersion(session), mapOf(Feed.SUPER to closed))
        runtime.renderSurfaces()

        assertEquals(0, feedbackCount())
    }
}
