package io.github.taosama.duomu

import android.app.Application
import android.appwidget.AppWidgetManager
import android.content.Intent
import io.github.taosama.duomu.widget.MailboxWidgetReceiver
import io.github.taosama.duomu.widget.WidgetConfigActivity
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], application = Application::class)
class ComponentCompatibilityTest {
    private val context get() = RuntimeEnvironment.getApplication()

    @Test
    fun launcherAndWidgetComponentsPreservePreRenameClassNames() {
        val pm = context.packageManager

        val launcher = pm.queryIntentActivities(
            Intent(Intent.ACTION_MAIN)
                .addCategory(Intent.CATEGORY_LAUNCHER)
                .setPackage(context.packageName),
            0,
        )
        assertEquals(
            listOf("io.github.taosama.collie.ui.MainActivity"),
            launcher.map { it.activityInfo.name },
        )
        assertEquals(
            "io.github.taosama.duomu.ui.MainActivity",
            launcher.single().activityInfo.targetActivity,
        )

        val widgetProviders = pm.queryBroadcastReceivers(
            Intent(AppWidgetManager.ACTION_APPWIDGET_UPDATE).setPackage(context.packageName),
            0,
        )
        assertEquals(
            listOf("io.github.taosama.collie.widget.MailboxWidgetReceiver"),
            widgetProviders.map { it.activityInfo.name },
        )

        val widgetConfigs = pm.queryIntentActivities(
            Intent(AppWidgetManager.ACTION_APPWIDGET_CONFIGURE).setPackage(context.packageName),
            0,
        )
        assertEquals(
            listOf("io.github.taosama.collie.widget.WidgetConfigActivity"),
            widgetConfigs.map { it.activityInfo.name },
        )

        assertEquals(
            "io.github.taosama.collie.widget.MailboxWidgetReceiver",
            MailboxWidgetReceiver.acknowledgeIntent(context, 7, "scope", "e1").component?.className,
        )
        assertEquals(
            "io.github.taosama.collie.widget.WidgetConfigActivity",
            WidgetConfigActivity.intent(context, 7).component?.className,
        )
    }
}
