"""Feishu's incoming WebSocket connection and packet dispatch."""
import asyncio
import collections
import gzip
import logging
import threading
import time
import zlib
from concurrent.futures import ThreadPoolExecutor, wait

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
SID_PULL_MAX_PENDING = 64  # cap queued pull batches per connection
SID_PULL_BATCH_MAX = 64  # max sids coalesced into one queued batch under burst pressure
NON_RETRYABLE_GATEWAY_STATUS = frozenset({400, 401, 403, 422})


class _GatewayPullError(Exception):
    """PullPacketsBySidsRequest returned a non-zero gateway protobuf status."""

    def __init__(self, status):
        self.status = status
        super().__init__("gateway status %s" % status)


class _SidQueueOverflow(Exception):
    """Queued CMD_PUSH_SID pulls exceeded bounded capacity; reconnect to replay unacked pushes."""


def _transient_pull_error(err):
    """HTTP 404/408/429/5xx, transport errors, or retryable gateway statuses are transient."""
    if isinstance(err, _GatewayPullError):
        return err.status not in NON_RETRYABLE_GATEWAY_STATUS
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
        self._paused = threading.Event()
        self._pending_pushes = set()
        self._bad_frames, self._bad_warned = 0, 0.0
        self._pool = ThreadPoolExecutor(max_workers=4)  # handles pushes; outlives each connection's loop
        self._pull_pool = ThreadPoolExecutor(max_workers=SID_PULL_CONCURRENCY)  # sid pulls never starve delivery

    def listen(self, on_message, on_link, stop):
        """Keeps the websocket open until stop is set or Feishu signs the session out."""
        wait = 2
        with self._mu:
            if stop.is_set():
                return
            self._paused.clear()
        while not (stop.is_set() or self._paused.is_set()) and self._get_client() is not None:
            loop = asyncio.new_event_loop()
            started = time.time()
            try:
                task = loop.create_task(self._session(on_message))
                with self._mu:
                    self._loop, self._task = loop, task
                    if stop.is_set() or self._paused.is_set():
                        task.cancel()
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
            self._paused.set()
            if self._loop and self._task:
                self._loop.call_soon_threadsafe(self._task.cancel)
            pending = tuple(self._pending_pushes)
        wait(pending)

    def _submit_push(self, fn, *args):
        with self._mu:
            if self._paused.is_set():
                return False
            future = self._pool.submit(fn, *args)
            self._pending_pushes.add(future)

        def done(completed):
            with self._mu:
                self._pending_pushes.discard(completed)

        future.add_done_callback(done)
        return True

    async def _session(self, on_message):
        """One websocket connection: upstream's address, heartbeat and acks; the pushes are read here, so
        compressed frames, sid-only pushes and document comments are not lost."""
        import websockets

        c = self._get_client()
        pending_q = collections.deque()
        q_event = asyncio.Event()
        retry_handles = set()
        loop = asyncio.get_running_loop()

        def enqueue_new(sids, ack_sids, got):
            if len(pending_q) + len(retry_handles) >= SID_PULL_MAX_PENDING:
                for item in reversed(pending_q):
                    if item["attempt"] == 0:
                        merged = list(dict.fromkeys(item["sids"] + sids))
                        if len(merged) <= SID_PULL_BATCH_MAX:
                            item["sids"] = merged
                            item["ack_sids"] = list(dict.fromkeys(item["ack_sids"] + ack_sids))
                            return True
                return False
            pending_q.append({"sids": sids, "ack_sids": ack_sids, "got": got, "attempt": 0})
            q_event.set()
            return True

        async with websockets.connect(c.build_ws_url()) as ws:
            beat = asyncio.create_task(c.heartbeat_loop(ws))
            workers = [
                asyncio.create_task(self._sid_worker(ws, c, on_message, pending_q, q_event, retry_handles, loop))
                for _ in range(SID_PULL_CONCURRENCY)
            ]
            try:
                async for raw in ws:
                    got = time.monotonic()
                    try:
                        packet = self._packet(raw)
                    except Exception as e:
                        self._bad_frame(e)
                        continue
                    if packet is None:
                        continue
                    if packet.cmd == CMD_PUSH_SID:
                        sids = self._packet_sids(packet)
                        if not sids:
                            continue
                        ack_sids = [packet.sid] if packet.sid else []
                        if not enqueue_new(sids, ack_sids, got):
                            log.warning("push %s pull queue overflow (%d queued, %d retrying, %d sid(s)); reconnecting",
                                        CMD_PUSH_SID, len(pending_q), len(retry_handles), len(sids))
                            raise _SidQueueOverflow("push 6000 pull queue overflow")
                        continue
                    if not self._submit_push(self._push, packet.cmd, packet.payload, packet, on_message, got):
                        return
                    if packet.sid:
                        await c.send_ack(ws, packet.sid)
            finally:
                for handle in list(retry_handles):
                    handle.cancel()
                retry_handles.clear()
                beat.cancel()
                for worker in workers:
                    worker.cancel()
                await asyncio.gather(beat, *workers, return_exceptions=True)

    @staticmethod
    def _packet_sids(packet):
        return list(dict.fromkeys(x for x in [packet.sid] + [str(n) for n in packet.compactedSids] if x))

    def _pull_sids(self, client, sids):
        lark_client_cls = getattr(getattr(self.U, "client", None), "LarkClient", None)
        if (lark_client_cls is not None
                and getattr(type(client), "api", None) is lark_client_cls.api
                and "api" not in getattr(client, "__dict__", {})):
            cmd, req_cls, resp_cls = self.U.gateway.resolve_cmd("improto.PullPacketsBySidsRequest")
            req_msg = self.U.gateway.request_from_dict(req_cls, {"sids": sids})
            pkt = self.U.gateway.build_packet(cmd, self.U.ids.generate_long_request_id(), req_msg=req_msg)
            resp_pkt = self.U.P.Packet()
            resp_pkt.ParseFromString(client._gateway_post(pkt))
            if resp_pkt.status:
                raise _GatewayPullError(resp_pkt.status)
            reply = self.U.gateway.response_to_dict(resp_cls, resp_pkt.payload) if resp_pkt.payload else {}
        else:
            reply = client.api("improto.PullPacketsBySidsRequest", {"sids": sids})
        if not isinstance(reply, dict):
            raise ValueError("unexpected PullPacketsBySidsResponse")
        if reply.get("status"):
            raise _GatewayPullError(reply["status"])
        packets = reply.get("packets")
        if packets is None:
            return {}
        if not isinstance(packets, dict):
            raise ValueError("unexpected PullPacketsBySidsResponse packets")
        return packets

    @staticmethod
    def _schedule_retry(loop, delay, item, pending_q, q_event, retry_handles):
        """Schedules one batch retry with its own bound item and handle reference."""
        holder = []

        def requeue():
            if holder:
                retry_handles.discard(holder[0])
            pending_q.append(item)
            q_event.set()

        handle = loop.call_later(delay, requeue)
        holder.append(handle)
        retry_handles.add(handle)
        return handle

    async def _sid_worker(self, ws, client, on_message, pending_q, q_event, retry_handles, loop):
        """Drains queued CMD_PUSH_SID batches, delivering and acking only after pull succeeds."""
        while True:
            while not pending_q:
                q_event.clear()
                await q_event.wait()
            item = pending_q.popleft()
            if self._get_client() is not client:
                return
            sids = item["sids"]
            ack_sids = item["ack_sids"]
            got = item["got"]
            attempt = item["attempt"]
            delays = SID_PULL_RETRY_DELAYS
            attempts = len(delays) + 1
            try:
                pulled = await loop.run_in_executor(self._pull_pool, self._pull_sids, client, sids)
            except Exception as e:
                if attempt < len(delays) and _transient_pull_error(e):
                    delay = delays[attempt]
                    log.warning("push %s pull failed (attempt %d/%d, %d sid(s)), retrying in %.1fs: %s",
                                CMD_PUSH_SID, attempt + 1, attempts, len(sids), delay, e)
                    next_item = {"sids": sids, "ack_sids": ack_sids, "got": got, "attempt": attempt + 1}
                    self._schedule_retry(loop, delay, next_item, pending_q, q_event, retry_handles)
                    continue
                reason = "exhausted" if _transient_pull_error(e) else "non-retryable"
                log.warning("push %s pull %s (attempt %d/%d, %d sid(s), not acked): %s",
                            CMD_PUSH_SID, reason, attempt + 1, attempts, len(sids), e)
                continue
            if self._get_client() is not client:
                return
            if not self._submit_push(self._dispatch_pulled, pulled, on_message, got):
                return
            for sid in ack_sids:
                try:
                    await client.send_ack(ws, sid)
                except Exception as e:
                    log.debug("push %s ack %s: %s", CMD_PUSH_SID, sid, e)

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
