package io.github.taosama.duomu.sync

import io.github.taosama.duomu.data.HubCredentials
import io.github.taosama.duomu.data.HubHttpException
import java.io.IOException
import java.util.concurrent.atomic.AtomicInteger
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.runBlocking
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SyncPolicyTest {
    @Test fun slowRestSnapshotCannotReplaceNewerStreamState() {
        val versions = FeedVersions()
        val rest = versions.start()
        val stream = versions.start()
        assertTrue(versions.accepts(Feed.SUPER, stream))
        assertFalse(versions.accepts(Feed.SUPER, rest))
        assertTrue(versions.accepts(Feed.STATE, rest))
        assertTrue(versions.accepts(Feed.SUPER, versions.start()))
    }

    @Test fun intermittentConnectionsEscalateUntilAStableWindow() {
        val backoff = ReconnectBackoff()
        assertEquals(1_000L, backoff.next(1_000L, 0.5))
        assertEquals(2_000L, backoff.next(2_000L, 0.5))
        assertEquals(4_000L, backoff.next(1_000L, 0.5))
        assertEquals(1_000L, backoff.next(45_000L, 0.5))
    }

    @Test fun reconnectDelayDoublesThenCapsAndAppliesJitter() {
        assertEquals(1_000L, SyncPolicy.backoffMillis(0, 0.5))
        assertEquals(2_000L, SyncPolicy.backoffMillis(1, 0.5))
        assertEquals(4_000L, SyncPolicy.backoffMillis(2, 0.5))
        assertEquals(60_000L, SyncPolicy.backoffMillis(20, 1.0))
        assertTrue(SyncPolicy.backoffMillis(4, 0.0) < SyncPolicy.backoffMillis(4, 1.0))
    }

    @Test fun single401RequiresSecond401FromVerifySessionBeforeRevoking() = runBlocking {
        var calls = 0
        // Second check returns 200 OK -> transient 401 must not revoke pairing or mark offline.
        assertEquals(SessionAuthStatus.VALID, SyncPolicy.recheckSessionAuth(delayMillis = 10L) { calls++ })
        assertFalse(SyncPolicy.confirmSessionRevoked(delayMillis = 10L) { calls++ })
        assertEquals(2, calls)

        // Second check returns non-401 HTTP error (e.g. 502 during Hub restart) -> unreachable, keep pairing.
        assertEquals(
            SessionAuthStatus.UNREACHABLE,
            SyncPolicy.recheckSessionAuth(delayMillis = 10L) { throw HubHttpException(502) },
        )
        assertFalse(SyncPolicy.confirmSessionRevoked(delayMillis = 10L) { throw HubHttpException(502) })

        // Second check fails with IOException -> unreachable, keep pairing and retry offline.
        assertEquals(
            SessionAuthStatus.UNREACHABLE,
            SyncPolicy.recheckSessionAuth(delayMillis = 10L) { throw IOException("reset") },
        )
        assertFalse(SyncPolicy.confirmSessionRevoked(delayMillis = 10L) { throw IOException("reset") })

        // Second check also returns 401 -> confirmed revocation.
        assertEquals(
            SessionAuthStatus.REVOKED,
            SyncPolicy.recheckSessionAuth(delayMillis = 10L) { throw HubHttpException(401) },
        )
        assertTrue(SyncPolicy.confirmSessionRevoked(delayMillis = 10L) { throw HubHttpException(401) })
    }

    @Test fun sessionAuthRecheckCoalescesConcurrentChecksAndCancelsOnUnpair() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val recheck = SessionAuthRecheck(scope)
            val session = PairedSession(HubCredentials("https://hub.example", "dev1", "tok1"))
            val gate = CompletableDeferred<Unit>()
            val started = CompletableDeferred<Unit>()
            val calls = AtomicInteger()
            val revokedCalls = AtomicInteger()

            val first = recheck.start(
                session = session,
                check = {
                    calls.incrementAndGet()
                    started.complete(Unit)
                    gate.await()
                    SessionAuthStatus.VALID
                },
                onRevoked = { revokedCalls.incrementAndGet() },
            )
            started.await()
            val second = recheck.start(
                session = session,
                check = {
                    calls.incrementAndGet()
                    SessionAuthStatus.REVOKED
                },
                onRevoked = { revokedCalls.incrementAndGet() },
            )
            gate.complete(Unit)
            assertEquals(SessionAuthStatus.VALID, first.await())
            assertEquals(SessionAuthStatus.VALID, second.await())
            assertEquals("concurrent 401s must coalesce into one probe", 1, calls.get())
            assertEquals(0, revokedCalls.get())

            // Cancelling on unpair aborts an in-flight probe before onRevoked can run.
            val cancelStarted = CompletableDeferred<Unit>()
            val cancelGate = CompletableDeferred<Unit>()
            val unreachableCalls = AtomicInteger()
            val inFlight = recheck.start(
                session = session,
                check = {
                    cancelStarted.complete(Unit)
                    cancelGate.await()
                    SessionAuthStatus.REVOKED
                },
                onRevoked = { revokedCalls.incrementAndGet() },
                onUnreachable = { unreachableCalls.incrementAndGet() },
            )
            cancelStarted.await()
            recheck.cancel(session)
            inFlight.join()
            assertTrue(inFlight.isCancelled)
            assertEquals(0, revokedCalls.get())
            assertEquals(0, unreachableCalls.get())

            // UNREACHABLE invokes only onUnreachable (never onRevoked).
            val unreachable = recheck.start(
                session = session,
                check = { SessionAuthStatus.UNREACHABLE },
                onRevoked = { revokedCalls.incrementAndGet() },
                onUnreachable = { unreachableCalls.incrementAndGet() },
            )
            assertEquals(SessionAuthStatus.UNREACHABLE, unreachable.await())
            assertEquals(0, revokedCalls.get())
            assertEquals(1, unreachableCalls.get())
        } finally {
            scope.cancel()
        }
    }

    @Test fun staleSessionCallbackCannotCancelNewerSessionRecheck() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val current = PairedSession(HubCredentials("https://hub.example", "new", "tok2"))
            val old = PairedSession(HubCredentials("https://hub.example", "old", "tok1"))
            val recheck = SessionAuthRecheck(scope) { it === current }
            val gate = CompletableDeferred<Unit>()
            val started = CompletableDeferred<Unit>()
            val checks = AtomicInteger()

            val live = recheck.start(
                session = current,
                check = {
                    checks.incrementAndGet()
                    started.complete(Unit)
                    gate.await()
                    SessionAuthStatus.VALID
                },
                onRevoked = {},
            )
            started.await()

            // The old pairing's delayed 401 callback arrives after re-pairing.
            val stale = recheck.start(
                session = old,
                check = { SessionAuthStatus.REVOKED },
                onRevoked = {},
            )
            assertEquals(SessionAuthStatus.REVOKED, stale.await())
            assertTrue("live re-check must survive the stale session's callback", live.isActive)
            gate.complete(Unit)
            assertEquals(SessionAuthStatus.VALID, live.await())
            assertEquals("the live probe must run exactly once", 1, checks.get())
        } finally {
            scope.cancel()
        }
    }

    @Test fun staleSessionReadCannotCancelNewerSessionSharedRead() = runBlocking {
        val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
        try {
            val current = PairedSession(HubCredentials("https://hub.example", "new", "tok2"))
            val old = PairedSession(HubCredentials("https://hub.example", "old", "tok1"))
            val shared = SharedSuperRead(scope) { it === current }
            val gate = CompletableDeferred<Unit>()
            val started = CompletableDeferred<Unit>()
            val reads = AtomicInteger()

            val live = async {
                shared.await(current) {
                    reads.incrementAndGet()
                    started.complete(Unit)
                    gate.await()
                    VersionedSuper(1L, JSONObject())
                }
            }
            started.await()

            val stale = runCatching {
                shared.await(old) { VersionedSuper(2L, JSONObject()) }
            }
            assertTrue("stale session read must be cancelled, got ${stale.getOrNull()}",
                stale.exceptionOrNull() is CancellationException)
            assertTrue("live shared read must survive the stale session's call", live.isActive)
            gate.complete(Unit)
            live.await()
            assertEquals("the live read must run exactly once", 1, reads.get())
        } finally {
            scope.cancel()
        }
    }
}
