package io.github.taosama.duomu.notification

import android.app.Application
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Instant

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class NotificationPreferencesTest {
    private val app get() = RuntimeEnvironment.getApplication()

    @Test
    fun defaultsToLocalRemindersWithoutASavedChoice() {
        assertTrue(NotificationPreferences(app).settings.value.remindersEnabled)
    }

    @Test
    fun keepsExplicitWebAndLocalChoicesWhenPreferencesAreReopened() {
        val preferences = NotificationPreferences(app)
        preferences.setRemindersEnabled(false)
        assertFalse(NotificationPreferences(app).settings.value.remindersEnabled)

        preferences.setRemindersEnabled(true)
        assertTrue(NotificationPreferences(app).settings.value.remindersEnabled)
    }

    @Test
    fun defaultsToLiveRunningEnabledAndPreservesChoiceAcrossLiveMasterToggle() {
        val preferences = NotificationPreferences(app)
        assertTrue(preferences.settings.value.liveEnabled)
        assertTrue(preferences.settings.value.liveRunningEnabled)

        preferences.setLiveRunningEnabled(false)
        assertFalse(NotificationPreferences(app).settings.value.liveRunningEnabled)

        preferences.setLiveEnabled(false)
        assertFalse(NotificationPreferences(app).settings.value.liveEnabled)
        assertFalse(NotificationPreferences(app).settings.value.liveRunningEnabled)

        preferences.setLiveEnabled(true)
        assertTrue(NotificationPreferences(app).settings.value.liveEnabled)
        assertFalse(NotificationPreferences(app).settings.value.liveRunningEnabled)

        preferences.setLiveRunningEnabled(true)
        preferences.setLiveEnabled(false)
        preferences.setLiveEnabled(true)
        assertTrue(NotificationPreferences(app).settings.value.liveRunningEnabled)
    }

    @Test
    fun deleteIntentAtOrAfterTimeoutDoesNotMarkReminderDismissedWhileUserSwipeDoes() {
        val scope = "a".repeat(64)
        val ref = noticeDigest("decision:e42")
        val expiresAt = Instant.parse("2026-12-07T06:06:00Z")
        val preferences = NotificationPreferences(app)
        assertTrue(preferences.bind(scope).isEmpty())

        val intent = shadowOf(deleteIntent(app, scope, ref, expiresAt)).savedIntent

        // NMS REASON_TIMEOUT fires at or after expiresAt -> must not suppress future reminders.
        handleDismissIntent(app, intent, now = expiresAt)
        assertFalse(ref in preferences.bind(scope))
        handleDismissIntent(app, intent, now = expiresAt.plusSeconds(5))
        assertFalse(ref in preferences.bind(scope))

        // User swipe before expiresAt -> records dismissal cleanly.
        handleDismissIntent(app, intent, now = expiresAt.minusMillis(1))
        assertTrue(ref in preferences.bind(scope))
    }

    @Test
    fun malformedExpiryIsIgnoredAndLegacyDeleteIntentWithoutExpiryStillRecordsDismissal() {
        val scope = "b".repeat(64)
        val ref = noticeDigest("decision:e99")
        val preferences = NotificationPreferences(app)
        preferences.bind(scope)

        val legacy = shadowOf(deleteIntent(app, scope, ref)).savedIntent
        val malformed = legacy.cloneFilter().setData(legacy.data!!.buildUpon().appendQueryParameter("expiresAt", "bad").build())
        handleDismissIntent(app, malformed, now = Instant.parse("2026-12-07T06:00:00Z"))
        assertFalse(ref in preferences.bind(scope))

        handleDismissIntent(app, legacy, now = Instant.parse("2026-12-07T06:00:00Z"))
        assertTrue(ref in preferences.bind(scope))
    }
}
