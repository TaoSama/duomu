package io.github.taosama.collie.widget

/**
 * Thin subclasses at the pre-rename package path so in-place upgrades keep
 * existing AppWidgetManager bindings (placed home-screen Mailbox widgets) and
 * widget reconfiguration entries intact.
 */
class MailboxWidgetReceiver : io.github.taosama.duomu.widget.MailboxWidgetReceiver()

class WidgetConfigActivity : io.github.taosama.duomu.widget.WidgetConfigActivity()
