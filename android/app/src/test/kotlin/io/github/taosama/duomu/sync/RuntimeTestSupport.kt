package io.github.taosama.duomu.sync

import kotlinx.coroutines.Job
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.withTimeout

private const val SHUTDOWN_TIMEOUT_MILLIS = 10_000L

/**
 * Cancels the runtime's background work and waits until it has really stopped.
 *
 * Cancelling alone returns while a surface render may still be running on an IO thread. That render
 * then reaches the Android framework after Robolectric has torn it down, throws, and the
 * coroutine test library reports the exception in whichever `runTest` comes next.
 */
internal fun CompanionRuntime.shutDown() = runBlocking {
    withTimeout(SHUTDOWN_TIMEOUT_MILLIS) {
        requireNotNull(appScope.coroutineContext[Job]).cancelAndJoin()
    }
}
