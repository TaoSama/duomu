package io.github.taosama.duomu.ui

import android.app.Activity
import android.app.Application
import android.content.ActivityNotFoundException
import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.pm.ResolveInfo
import android.net.Uri
import androidx.core.net.toUri
import io.github.taosama.duomu.R
import io.github.taosama.duomu.sync.CompanionState
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowToast

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class RouteActivityTest {
    private val context get() = RuntimeEnvironment.getApplication()
    private val origin = "https://hub.example"
    private val route = "#/d/e42"
    private val scope = "a".repeat(64)
    private val deepLink: Uri get() = "$origin/$route".toUri()

    // openHubRoute is an Activity extension with no dependency on RouteActivity itself, so a
    // plain Activity instance exercises it without the DuomuApplication cast in onCreate.
    private fun newActivity(): Activity = Robolectric.buildActivity(Activity::class.java).setup().get()

    @Test
    fun installedAppIntentRequiresNonBrowserHandlerAndKeepsFullDeepLink() {
        val intent = HubRouteIntents.openInInstalledApp(deepLink)
        assertEquals(Intent.ACTION_VIEW, intent.action)
        assertTrue(intent.categories.contains(Intent.CATEGORY_BROWSABLE))
        assertEquals(deepLink, intent.data)
        assertTrue(intent.flags and Intent.FLAG_ACTIVITY_NEW_TASK != 0)
        assertTrue(intent.flags and Intent.FLAG_ACTIVITY_REQUIRE_NON_BROWSER != 0)
    }

    @Test
    fun browserFallbackIntentDoesNotRestrictToNonBrowserHandlers() {
        val intent = HubRouteIntents.openInBrowser(deepLink)
        assertEquals(Intent.ACTION_VIEW, intent.action)
        assertTrue(intent.categories.contains(Intent.CATEGORY_BROWSABLE))
        assertEquals(deepLink, intent.data)
        assertEquals(0, intent.flags and Intent.FLAG_ACTIVITY_REQUIRE_NON_BROWSER)
    }

    @Test
    fun opensInstalledPwaDirectlyWhenANonBrowserHandlerResolves() {
        val handler = ResolveInfo().apply {
            activityInfo = ActivityInfo().apply {
                packageName = "io.github.taosama.fakewebapk"
                name = "io.github.taosama.fakewebapk.CatchActivity"
            }
        }
        val pwaIntent = HubRouteIntents.openInInstalledApp(deepLink)
        @Suppress("DEPRECATION") // Robolectric 4.18 still exposes intent-keyed ResolveInfo registration only this way
        shadowOf(context.packageManager).addResolveInfoForIntent(pwaIntent, handler)
        val activity = newActivity()

        assertTrue(activity.openHubRoute(CompanionState(origin = origin, scopeKey = scope), route, scope))

        val started = shadowOf(activity).peekNextStartedActivityForResult()
        assertNotNull(started)
        assertEquals(Intent.ACTION_VIEW, started!!.intent.action)
        assertEquals(deepLink, started.intent.data)
        assertTrue(started.intent.flags and Intent.FLAG_ACTIVITY_REQUIRE_NON_BROWSER != 0)
    }

    @Test
    fun fallsBackToBrowserAndToastWhenNoHandlerCanResolveEitherIntent() {
        // Strict resolution: startActivity with no ResolveInfo throws ActivityNotFoundException,
        // mirroring the physical Android 16 behaviour verified on a Dora device.
        shadowOf(context).checkActivities(true)
        val activity = newActivity()

        // The route is still considered handled (a toast explains the missing browser), so the
        // caller must not bounce the user into MainActivity.
        assertTrue(activity.openHubRoute(CompanionState(origin = origin, scopeKey = scope), route, scope))
        assertEquals(context.getString(R.string.route_browser_missing), ShadowToast.getTextOfLatestToast())
    }

    @Test
    fun rejectsRouteWithoutOriginWithMismatchedScopeOrInvalidRoute() {
        val activity = newActivity()
        assertFalse(activity.openHubRoute(CompanionState(origin = null, scopeKey = scope), route, scope))
        assertFalse(
            activity.openHubRoute(
                CompanionState(origin = origin, scopeKey = scope),
                route,
                "b".repeat(64),
            ),
        )
        assertFalse(
            activity.openHubRoute(
                CompanionState(origin = origin, scopeKey = scope),
                "https://evil.test",
                scope,
            ),
        )
    }

    @Test
    fun startActivityWithNoResolvableHandlerThrowsActivityNotFoundException() {
        // Documents the contract the fallback relies on (verified on a physical Android 16
        // device: FLAG_ACTIVITY_REQUIRE_NON_BROWSER with no PWA resolves to nothing).
        shadowOf(context).checkActivities(true)
        val activity = newActivity()
        var thrown = false
        try {
            activity.startActivity(HubRouteIntents.openInBrowser("https://no-handler.test/x".toUri()))
        } catch (_: ActivityNotFoundException) {
            thrown = true
        }
        assertTrue(thrown)
    }
}
