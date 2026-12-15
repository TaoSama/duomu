package io.github.taosama.duomu.notification

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import io.github.taosama.duomu.R

internal fun notificationChannelEnabled(manager: NotificationManager, channelId: String): Boolean =
    notificationChannelVisibility(manager, channelId) == true

internal fun notificationChannelVisibility(manager: NotificationManager, channelId: String): Boolean? {
    val channel = manager.getNotificationChannel(channelId) ?: return null
    val groupBlocked = channel.group?.let { manager.getNotificationChannelGroup(it)?.isBlocked } == true
    return channelVisible(channel.importance, groupBlocked)
}

internal fun channelVisible(importance: Int?, groupBlocked: Boolean): Boolean =
    importance != null && importance > NotificationManager.IMPORTANCE_NONE && !groupBlocked

internal fun ensureLiveChannel(context: Context, manager: NotificationManager) {
    val name = context.getString(R.string.notification_live_channel)
    val channel = manager.getNotificationChannel(LIVE_CHANNEL)
        ?: NotificationChannel(LIVE_CHANNEL, name, NotificationManager.IMPORTANCE_LOW).apply {
            lockscreenVisibility = Notification.VISIBILITY_PRIVATE
            setShowBadge(false)
        }
    channel.name = name
    channel.description = context.getString(R.string.notification_live_description)
    manager.createNotificationChannel(channel)
}

internal fun ensureReminderChannel(context: Context, manager: NotificationManager) {
    val name = context.getString(R.string.notification_reminder_channel)
    val channel = manager.getNotificationChannel(REMINDER_CHANNEL)
        ?: NotificationChannel(REMINDER_CHANNEL, name, NotificationManager.IMPORTANCE_DEFAULT).apply {
            lockscreenVisibility = Notification.VISIBILITY_PRIVATE
        }
    channel.name = name
    channel.description = context.getString(R.string.notification_reminder_description)
    manager.createNotificationChannel(channel)
}
