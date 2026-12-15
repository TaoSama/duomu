package io.github.taosama.duomu.notification.vivo

import android.app.Application
import android.content.Intent
import io.github.taosama.duomu.notification.DecisionNotificationActivity
import io.github.taosama.duomu.notification.decisionActionUri
import io.github.taosama.duomu.sync.DecisionAction
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [36], manifest = Config.NONE, application = Application::class)
class VivoSuperXPendingIntentTest {

    private val scope = "a".repeat(64)
    private val context get() = RuntimeEnvironment.getApplication()

    @Test
    fun eachSlotGetsItsOwnRequestCodeAndDirectActivityTarget() {
        val action = DecisionAction("e12")

        listOf(0, 1, 2).forEach { index ->
            val pendingIntent = superXDecisionPendingIntent(context, scope, action, index)
            val shadow = shadowOf(pendingIntent)

            assertEquals(VivoSuperX.BUTTON_REQUEST_BASE + index, shadow.requestCode)
            assertTrue("slot $index must launch activity directly without broadcast trampoline", shadow.isActivity)
            assertFalse("slot $index must not be a broadcast", shadow.isBroadcast)
            assertTrue("slot $index must be immutable", shadow.isImmutable)
            val intent = shadow.savedIntent
            assertEquals(
                DecisionNotificationActivity::class.java.name,
                intent.component?.className,
            )
            assertEquals("io.github.taosama.collie.action.DECIDE_NOTIFICATION", intent.action)
            assertEquals(decisionActionUri(scope, action), intent.data)
            assertTrue(intent.flags and Intent.FLAG_ACTIVITY_NEW_TASK != 0)
            assertNull(intent.getStringExtra("choice"))
        }
    }

    @Test
    fun choiceButtonCarriesTheChoiceAndItsDigestUri() {
        val approve = DecisionAction("e13", "同意")

        val shadow = shadowOf(superXDecisionPendingIntent(context, scope, approve, 1))

        assertEquals(VivoSuperX.BUTTON_REQUEST_BASE + 1, shadow.requestCode)
        assertTrue(shadow.isActivity)
        val intent = shadow.savedIntent
        assertEquals("同意", intent.getStringExtra("choice"))
        assertEquals(decisionActionUri(scope, approve), intent.data)
    }

    @Test
    fun sameSlotKeepsItsOriginalDecisionAndSeparatesEveryIdentityField() {
        val action = DecisionAction("e1", "原选项")
        val first = superXDecisionPendingIntent(context, scope, action, 0)
        assertEquals(first, superXDecisionPendingIntent(context, scope, action, 0))

        val changes = listOf(
            scope to action.copy(id = "e2"),
            scope to action.copy(choice = "新选项"),
            "b".repeat(64) to action,
        )
        for ((changedScope, changedAction) in changes) {
            val next = superXDecisionPendingIntent(context, changedScope, changedAction, 0)
            assertNotEquals(first, next)
            val intent = shadowOf(next).savedIntent
            assertEquals(decisionActionUri(changedScope, changedAction), intent.data)
            assertEquals(changedAction.choice, intent.getStringExtra("choice"))
        }
        val original = shadowOf(first).savedIntent
        assertEquals(decisionActionUri(scope, action), original.data)
        assertEquals(action.choice, original.getStringExtra("choice"))
    }
}
