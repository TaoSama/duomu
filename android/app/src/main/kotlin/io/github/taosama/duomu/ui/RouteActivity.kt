package io.github.taosama.duomu.ui

import android.app.Activity
import android.content.ActivityNotFoundException
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.core.net.toUri
import androidx.lifecycle.lifecycleScope
import io.github.taosama.duomu.DuomuApplication
import io.github.taosama.duomu.R
import io.github.taosama.duomu.sync.CompanionState
import kotlinx.coroutines.launch

class RouteActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        val route = Routes.route(intent)
        val scope = Routes.expectedScope(intent)
        val runtime = (application as DuomuApplication).runtime
        lifecycleScope.launch {
            runtime.awaitReady()
            if (!openHubRoute(runtime.state.value, route, scope)) {
                if (route != null && scope != null) {
                    Toast.makeText(this@RouteActivity, R.string.route_expired, Toast.LENGTH_SHORT).show()
                }
                startActivity(Intent(this@RouteActivity, MainActivity::class.java))
            }
            finish()
        }
    }
}

/**
 * Builds the two VIEW intents used to leave the companion for the Hub web surface.
 */
internal object HubRouteIntents {
    /**
     * Resolves straight to an installed non-browser handler (the Duomu PWA/WebAPK) without
     * round-tripping through a browser. A browser relaunching the PWA can drop the handoff after
     * reinstalls (its own task finishing with no web app coming forward), while this flag makes
     * the platform perform the resolution itself and fail explicitly when no PWA is available.
     */
    fun openInInstalledApp(uri: Uri): Intent = Intent(Intent.ACTION_VIEW, uri)
        .addCategory(Intent.CATEGORY_BROWSABLE)
        .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_REQUIRE_NON_BROWSER)

    /** Ordinary browser launch, used when the device has no qualifying PWA for the Hub origin. */
    fun openInBrowser(uri: Uri): Intent = Intent(Intent.ACTION_VIEW, uri)
        .addCategory(Intent.CATEGORY_BROWSABLE)
}

internal fun Activity.openHubRoute(state: CompanionState, route: String?, expectedScope: String?): Boolean {
    val origin = state.origin ?: return false
    if (route == null || !Routes.valid(route) || expectedScope != null && expectedScope != state.scopeKey) {
        return false
    }
    val uri = (origin + "/" + route).toUri()
    try {
        startActivity(HubRouteIntents.openInInstalledApp(uri))
        return true
    } catch (_: ActivityNotFoundException) {
        // No installed PWA claims the Hub origin (or its link handling is disabled):
        // fall back to opening the deep link in a browser.
    }
    try {
        startActivity(HubRouteIntents.openInBrowser(uri))
    } catch (_: ActivityNotFoundException) {
        Toast.makeText(this, R.string.route_browser_missing, Toast.LENGTH_LONG).show()
    }
    return true
}
