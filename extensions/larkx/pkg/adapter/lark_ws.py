"""Feishu's incoming WebSocket connection and packet dispatch."""
import asyncio
import gzip
import logging
import time
import zlib
from concurrent.futures import ThreadPoolExecutor

import message_view
from inbox_receipts import READ_PUSH, READ_PUSH_CMD

log = logging.getLogger("larkx")

CMD_PUSH_MESSAGES = 6
CMD_PUSH_REACTIONS = 27
REACTION_PUSH = "reactions.PushReactions"
CMD_PUSH_SID = 6000  # only sids: the packets are pulled by them
CMD_PUSH_DOC_FEED = 14004  # comments, replies and mentions in cloud documents
CMD_PUSH_CALENDARS = (1020003, 1020015, 1020030)  # calendar sync / shared event / RSVP attendee updates
BAD_FRAME_EVERY = 600
UP_AFTER = 5  # seconds a websocket stays open before it counts as up
SID_PULL_RETRY_DELAYS = (0.5, 1.5, 4.0)  # bounded backoff for transient CMD_PUSH_SID pulls
SID_PULL_CONCURRENCY = 2  # keep sid pulls isolated from realtime push delivery
SID_PULL_MAX_PENDING = 64  # cap concurrent in-flight sid pull tasks per connection


def _transient_pull_error(err):
    """HTTP 404/408/429/5xx or transport errors on PullPacketsBySidsRequest are transient."""
    resp = getattr(err, "response", None)
    if resp is not None:
        code = getattr(resp, "status_code", None)
        return code in (404, 408, 429) or (isinstance(code, int) and 500 <= code < 600)
    return isinstance(err, OSError)


class PushStream:
    def __init__(self, U, mu, get_client, deliver, deliver_doc_comments, signed_out=lambda: True,
                 on_calendar_change=None, on_read_change=None, on_reactions=None):
        self.U = U
        self._mu = mu
        self._get_client = get_client
        self._deliver = deliver
        self._deliver_doc_comments = deliver_doc_comments
        self._signed_out = signed_out  # Feishu confirms the session is gone (not just unreachable)
        self._on_calendar_change = on_calendar_change
        self._on_read_change = on_read_change
        self._on_reactions = on_reactions
        self._loop = None
        self._task = None
        self._bad_frames, self._bad_warned = 0, 0.0
        self._pool = ThreadPoolExecutor(max_workers=4)  # handles pushes; outlives each connection's loop
        self._pull_pool = ThreadPoolExecutor(max_workers=SID_PULL_CONCURRENCY)  # sid pulls never starve delivery

    def listen(self, on_message, on_link, stop):
        """Keeps the websocket open until stop is set or Feishu signs the session out."""
        wait = 2
        while not stop.is_set() and self._get_client() is not None:
            loop = asyncio.new_event_loop()
            started = time.time()
            try:
                task = loop.create_task(self._session(on_message))
                with self._mu:
                    self._loop, self._task = loop, task
                loop.call_later(UP_AFTER, lambda: task.done() or on_link("up"))
                loop.run_until_complete(task)
                wait = 2
            except asyncio.CancelledError:
                return
            except self.U.auth.AuthExpired as e:
                if self._signed_out():
                    on_link("expired", str(e))
                    return
                log.warning("websocket: Feishu could not confirm the session, trying again: %s", str(e).splitlines()[0])
            except Exception as e:
                log.warning("websocket: %s", e)
                if time.time() - started < UP_AFTER:
                    wait = min(wait * 2, 60)
            finally:
                with self._mu:
                    if self._task is task:
                        self._loop = self._task = None
                loop.close()
            on_link("down")
            stop.wait(wait)

    def stop(self):
        with self._mu:
            loop, task = self._loop, self._task
        if loop and task:
            loop.call_soon_threadsafe(task.cancel)

    async def _session(self, on_message):
        """One websocket connection: upstream's address, heartbeat and acks; the pushes are read here, so
        compressed frames, sid-only pushes and document comments are not lost."""
        import websockets

        c = self._get_client()
        pending = set()
        pull_sem = asyncio.Semaphore(SID_PULL_CONCURRENCY)
        async with websockets.connect(c.build_ws_url()) as ws:
            beat = asyncio.create_task(c.heartbeat_loop(ws))
            try:
                async for raw in ws:
                    try:
                        packet = self._packet(raw)
                    except Exception as e:
                        self._bad_frame(e)
                        continue
                    if packet is None:
                        continue
                    if packet.cmd == CMD_PUSH_SID:
                        if len(pending) >= SID_PULL_MAX_PENDING:
                            log.warning("push %s pull queue full (%d pending, %d sid(s), not acked)",
                                        CMD_PUSH_SID, len(pending), len(self._packet_sids(packet)))
                            continue
                        task = asyncio.create_task(
                            self._pull_and_ack(ws, c, packet, on_message, time.monotonic(), pull_sem))
                        pending.add(task)
                        task.add_done_callback(pending.discard)
                        continue
                    if packet.sid:
                        await c.send_ack(ws, packet.sid)
                    self._pool.submit(self._push, packet.cmd, packet.payload, packet, on_message, time.monotonic())
            finally:
                beat.cancel()
                for task in list(pending):
                    task.cancel()
                await asyncio.gather(beat, *pending, return_exceptions=True)

    @staticmethod
    def _packet_sids(packet):
        return list(dict.fromkeys(x for x in [packet.sid] + [str(n) for n in packet.compactedSids] if x))

    @staticmethod
    def _pull_sids(client, sids):
        return (client.api("improto.PullPacketsBySidsRequest", {"sids": sids}) or {}).get("packets") or {}

    async def _pull_and_ack(self, ws, client, packet, on_message, got, sem):
        """Pulls CMD_PUSH_SID payloads with bounded retry, delivering and acking only after pull succeeds."""
        sids = self._packet_sids(packet)
        if not sids:
            return
        loop = asyncio.get_running_loop()
        delays = SID_PULL_RETRY_DELAYS
        attempts = len(delays) + 1
        pulled = None
        for attempt in range(attempts):
            if self._get_client() is not client:
                return
            try:
                async with sem:
                    if self._get_client() is not client:
                        return
                    pulled = await loop.run_in_executor(self._pull_pool, self._pull_sids, client, sids)
                break
            except Exception as e:
                if attempt < len(delays) and _transient_pull_error(e):
                    delay = delays[attempt]
                    log.warning("push %s pull failed (attempt %d/%d, %d sid(s)), retrying in %.1fs: %s",
                                CMD_PUSH_SID, attempt + 1, attempts, len(sids), delay, e)
                    await asyncio.sleep(delay)
                    continue
                reason = "exhausted" if _transient_pull_error(e) else "non-retryable"
                log.warning("push %s pull %s (attempt %d/%d, %d sid(s), not acked): %s",
                            CMD_PUSH_SID, reason, attempt + 1, attempts, len(sids), e)
                return
        if self._get_client() is not client:
            return
        self._pool.submit(self._dispatch_pulled, pulled, on_message, got)
        if packet.sid:
            try:
                await client.send_ack(ws, packet.sid)
            except Exception as e:
                log.debug("push %s ack %s: %s", CMD_PUSH_SID, packet.sid, e)

    def _pull_sids_sync(self, sids):
        client = self._get_client()
        if client is None:
            return None
        delays = SID_PULL_RETRY_DELAYS
        attempts = len(delays) + 1
        for attempt in range(attempts):
            if self._get_client() is not client:
                return None
            try:
                return self._pull_sids(client, sids)
            except Exception as e:
                if attempt < len(delays) and _transient_pull_error(e):
                    delay = delays[attempt]
                    log.warning("push %s pull failed (attempt %d/%d, %d sid(s)), retrying in %.1fs: %s",
                                CMD_PUSH_SID, attempt + 1, attempts, len(sids), delay, e)
                    time.sleep(delay)
                    continue
                reason = "exhausted" if _transient_pull_error(e) else "non-retryable"
                log.warning("push %s pull %s (attempt %d/%d, %d sid(s)): %s",
                            CMD_PUSH_SID, reason, attempt + 1, attempts, len(sids), e)
                return None
        return None

    def _dispatch_pulled(self, pulled, on_message, got=None):
        try:
            for p in pulled.values():
                pcmd = int(p.get("cmd") or 0)
                if pcmd in (CMD_PUSH_MESSAGES, CMD_PUSH_REACTIONS, CMD_PUSH_DOC_FEED, READ_PUSH_CMD) or pcmd in CMD_PUSH_CALENDARS:
                    self._push(pcmd, p.get("payload") or b"", None, on_message, got)
        except Exception as e:
            log.warning("push %s: %s", CMD_PUSH_SID, e)

    def _packet(self, raw):
        """The frame's packet (lark improto.Packet), or None for a frame that carries none (JSON)."""
        frame = self.U.P.Frame.FromString(raw)
        enc = (frame.payloadEncoding or "").lower()
        body = frame.payload
        if enc == "json":
            return None
        if enc == "gzip" or (not enc and body[:2] == b"\x1f\x8b"):
            body = gzip.decompress(body)
        elif enc in ("deflate", "zlib"):
            body = zlib.decompress(body)
        elif enc and enc not in ("identity", "pb"):
            raise ValueError("unknown payloadEncoding %r" % enc)
        return self.U.L.improto.Packet.FromString(body)

    def _bad_frame(self, err):
        """Frames that can't be read: counted, said at most every ten minutes."""
        self._bad_frames += 1
        if time.time() - self._bad_warned >= BAD_FRAME_EVERY:
            log.warning("%d websocket frame(s) could not be read, last: %r", self._bad_frames, err)
            self._bad_frames, self._bad_warned = 0, time.time()

    def _push(self, cmd, payload, packet, on_message, got=None):
        """One pushed packet's messages to on_message, on a worker thread."""
        try:
            if cmd == CMD_PUSH_MESSAGES:
                for msg in self._messages(payload):
                    self._deliver(msg, on_message, got)
            elif cmd == CMD_PUSH_SID:
                sids = self._packet_sids(packet)
                if not sids:
                    return
                pulled = self._pull_sids_sync(sids)
                if pulled is not None:
                    self._dispatch_pulled(pulled, on_message, got)
            elif cmd == CMD_PUSH_REACTIONS and self._on_reactions is not None:
                notice = self.U.gateway.resolve_type(REACTION_PUSH).FromString(payload)
                self._on_reactions(self.U.decoders.protobuf_to_dict(notice))
            elif cmd == READ_PUSH_CMD and self._on_read_change is not None:
                notice = self.U.gateway.resolve_type(READ_PUSH).FromString(payload)
                self._on_read_change(self.U.decoders.protobuf_to_dict(notice).get("pairs") or [])
            elif cmd == CMD_PUSH_DOC_FEED:
                self._deliver_doc_comments(payload, on_message)
            elif cmd in CMD_PUSH_CALENDARS and self._on_calendar_change is not None:
                self._on_calendar_change()
        except Exception as e:
            log.warning("push %s: %s", cmd, e)

    def _messages(self, payload):
        """The raw messages of a push share the same decoder as inbox history."""
        U = self.U
        request = U.L.messages.PushMessagesRequest()
        request.ParseFromString(payload)
        raw = U.decoders.protobuf_to_dict(request).get("messages") or {}
        return [message_view.decode(U, entry) for entry in raw.values()]
