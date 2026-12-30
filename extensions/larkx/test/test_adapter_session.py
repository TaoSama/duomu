"""Feishu websocket sessions, reconnects, protocol and read state."""
import base64
import json
import os
import subprocess
import sys
import tempfile
import threading
import types
import unittest

from test_adapter import ADAPTER, FOOTER, U, UPSTREAM, lark
import test_adapter_messages
from test_pending_messages import read_pending


class DirectedSettings(unittest.TestCase):
    def test_channel_settings_reach_the_live_backend(self):
        from main import Extension

        ext = Extension()
        backend = types.SimpleNamespace(trigger="", other_trigger="", ignored=False, defer_group=False, other_trigger_enabled=False, working_reaction="")
        ext.backend = backend
        ext.handle("channel.settings", {"trigger": "/ai", "other_trigger_enabled": True, "other_trigger": "/wt", "working_reaction": "DONE"})
        self.assertTrue(ext.other_trigger_enabled)
        self.assertTrue(backend.other_trigger_enabled)
        self.assertEqual((ext.other_trigger, backend.other_trigger), ("/wt", "/wt"))
        self.assertEqual((ext.working_reaction, backend.working_reaction), ("DONE", "DONE"))
        ext.handle("channel.settings", {"trigger": "/ai", "other_trigger_enabled": False})
        self.assertFalse(backend.other_trigger_enabled)
        self.assertEqual(backend.working_reaction, "")

    def test_no_account_switch_while_a_confirmed_action_runs(self):
        from main import Extension

        ext, finished = Extension(), threading.Event()
        ext.lark, ext.qr, ext.shutting_down = lark, "qr", True
        ext.loaded.set()

        def finish():
            finished.set()
            return "示例账号"

        ext.backend = types.SimpleNamespace(login_poll=lambda: lark.QR_DONE, login_finish=finish, stop=lambda: None,
                                            personal_account=lambda: "feishu:u2" if finished.is_set() else "feishu:u1")
        login = threading.Thread(target=ext.login_step, args=("poll",))
        with ext.account_kept(), ext.account_kept():
            login.start()
            self.assertFalse(finished.wait(0.3))
            self.assertEqual(ext.backend.personal_account(), "feishu:u1")
        self.assertTrue(finished.wait(5))
        login.join(5)


class Session(unittest.TestCase):
    """The receive loop against a local websocket server: compressed frames, acks, document comments."""

    def test_session(self):
        import asyncio
        import gzip

        import websockets

        pkt = U.P.Packet(sid="s9", cmd=14004, payload=test_adapter_messages.Pushes.feed()).SerializeToString()
        frame = U.P.Frame(payloadEncoding="gzip", payload=gzip.compress(pkt)).SerializeToString()
        chat = U.P.Frame(payload=U.P.Packet(sid="s10", cmd=6).SerializeToString()).SerializeToString()
        acks, got, chat_progress = [], [], []
        doc_started, release_doc, chat_delivered = threading.Event(), threading.Event(), threading.Event()

        async def serve(ws):
            await ws.send(frame)
            await asyncio.to_thread(doc_started.wait, 2)
            await ws.send(chat)
            chat_progress.append(await asyncio.to_thread(chat_delivered.wait, 1))
            release_doc.set()
            await ws.send(b"not a frame")
            await asyncio.sleep(0.3)

        def received(m):
            if m["id"] == "doc:7000000000000000012":
                doc_started.set()
                release_doc.wait(3)
            else:
                chat_delivered.set()
            got.append(m)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                f._pushes._messages = lambda _: [{"id": "m1"}]
                f._pushes._deliver = lambda m, callback, _: callback(m)
                await f._pushes._session(received)
                await asyncio.sleep(0.2)
                return f

        f = asyncio.run(main())
        self.assertEqual(acks, ["s9", "s10"])
        self.assertEqual(chat_progress, [True], "a blocked comment must not stall normal pushes")
        self.assertCountEqual([m["id"] for m in got], ["doc:7000000000000000012", "m1"])
        self.assertEqual(f._pushes._bad_frames, 0, "a bad frame is counted, then said and reset")

    def test_sid_push_retries_transient_404_and_acks_only_after_pull_succeeds(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        pkt = U.L.improto.Packet(sid="s_retry", cmd=6000, compactedSids=[7]).SerializeToString()
        frame = U.P.Frame(payload=pkt).SerializeToString()
        events, got = [], []
        acked = threading.Event()
        delivered = threading.Event()

        async def serve(ws):
            await ws.send(frame)
            await asyncio.to_thread(acked.wait, 3)
            await asyncio.to_thread(delivered.wait, 3)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")
            pulls = 0

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                events.append(("ack", sid))
                acked.set()

            def api(self, name, data):
                self.pulls += 1
                events.append(("pull", self.pulls, data["sids"]))
                if self.pulls < 3:
                    err = requests.HTTPError("404 Client Error: Not Found")
                    err.response = types.SimpleNamespace(status_code=404)
                    raise err
                return {"packets": {"s_retry": {"cmd": 14004, "payload": test_adapter_messages.Pushes.feed()}}}

        def received(m):
            got.append(m)
            delivered.set()

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01, 0.01)):
                    await f._pushes._session(received)
                return c

        c = asyncio.run(main())
        self.assertEqual(c.pulls, 3)
        self.assertEqual([m["id"] for m in got], ["doc:7000000000000000012"])
        self.assertEqual(events, [
            ("pull", 1, ["s_retry", "7"]),
            ("pull", 2, ["s_retry", "7"]),
            ("pull", 3, ["s_retry", "7"]),
            ("ack", "s_retry"),
        ])

    def test_sid_push_retry_does_not_block_ws_read_loop_or_heartbeat(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        sid_frame = U.P.Frame(payload=U.L.improto.Packet(sid="s_slow", cmd=6000).SerializeToString()).SerializeToString()
        chat_frame = U.P.Frame(payload=U.P.Packet(sid="s_fast", cmd=6).SerializeToString()).SerializeToString()
        order, heartbeats = [], []
        first_fail = threading.Event()
        fast_done = threading.Event()
        slow_acked = threading.Event()

        async def serve(ws):
            await ws.send(sid_frame)
            await asyncio.to_thread(first_fail.wait, 2)
            await ws.send(chat_frame)
            await asyncio.to_thread(fast_done.wait, 2)
            await asyncio.to_thread(slow_acked.wait, 3)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")
            pulls = 0

            async def heartbeat_loop(self, ws):
                while True:
                    await asyncio.sleep(0.03)
                    heartbeats.append(True)

            async def send_ack(self, ws, sid):
                order.append(("ack", sid))
                if sid == "s_slow":
                    slow_acked.set()

            def api(self, name, data):
                self.pulls += 1
                if self.pulls == 1:
                    first_fail.set()
                    err = requests.HTTPError("502 Bad Gateway")
                    err.response = types.SimpleNamespace(status_code=502)
                    raise err
                return {"packets": {}}

        def received(m):
            order.append(("msg", m["id"]))
            fast_done.set()

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                f._pushes._messages = lambda _: [{"id": "m_fast"}]
                f._pushes._deliver = lambda m, callback, _: callback(m)
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.2,)):
                    await f._pushes._session(received)

        asyncio.run(main())
        self.assertIn(("ack", "s_fast"), order)
        self.assertIn(("ack", "s_slow"), order)
        self.assertLess(order.index(("ack", "s_fast")), order.index(("ack", "s_slow")),
                        "normal push must ack and deliver while cmd=6000 is backing off")
        self.assertLess(order.index(("msg", "m_fast")), order.index(("ack", "s_slow")))
        self.assertGreaterEqual(len(heartbeats), 2, "heartbeat_loop must keep ticking during backoff")

    def test_sid_push_exhausted_does_not_ack_and_logs_warning(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        pkt = U.L.improto.Packet(sid="s_dead", cmd=6000, compactedSids=[8, 9]).SerializeToString()
        frame = U.P.Frame(payload=pkt).SerializeToString()
        acks = []
        exhausted = threading.Event()

        async def serve(ws):
            await ws.send(frame)
            await asyncio.to_thread(exhausted.wait, 3)
            await asyncio.sleep(0.05)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")
            pulls = 0

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)

            def api(self, name, data):
                self.pulls += 1
                if self.pulls >= 4:
                    exhausted.set()
                err = requests.HTTPError("404 Client Error: Not Found")
                err.response = types.SimpleNamespace(status_code=404)
                raise err

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01, 0.01)):
                    with self.assertLogs("larkx", level="WARNING") as logs:
                        await f._pushes._session(lambda m: None)
                return c, logs.output

        c, warnings = asyncio.run(main())
        self.assertEqual(c.pulls, 4)
        self.assertEqual(acks, [], "exhausted pull must not send ack")
        self.assertTrue(any("6000" in line and "3 sid(s)" in line and "exhausted" in line and "not acked" in line
                            for line in warnings), warnings)

    def test_sid_push_non_transient_error_does_not_retry_or_ack(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        pkt = U.L.improto.Packet(sid="s_bad", cmd=6000).SerializeToString()
        frame = U.P.Frame(payload=pkt).SerializeToString()
        acks = []
        called = threading.Event()

        async def serve(ws):
            await ws.send(frame)
            await asyncio.to_thread(called.wait, 2)
            await asyncio.sleep(0.05)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")
            pulls = 0

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)

            def api(self, name, data):
                self.pulls += 1
                called.set()
                err = requests.HTTPError("400 Client Error: Bad Request")
                err.response = types.SimpleNamespace(status_code=400)
                raise err

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01)):
                    with self.assertLogs("larkx", level="WARNING") as logs:
                        await f._pushes._session(lambda m: None)
                return c, logs.output

        c, warnings = asyncio.run(main())
        self.assertEqual(c.pulls, 1, "non-transient 400 must not retry")
        self.assertEqual(acks, [], "failed pull must not send ack")
        self.assertTrue(any("6000" in line and "not acked" in line for line in warnings), warnings)

    def test_sid_push_transient_classification_and_timeout_retry(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        def http_err(status):
            resp = requests.Response()
            resp.status_code = status
            return requests.HTTPError(f"{status} error", response=resp)

        for code in (404, 408, 429, 500, 502, 503, 504):
            self.assertTrue(lark_ws._transient_pull_error(http_err(code)), f"HTTP {code} should be transient")
        for code in (400, 401, 403, 422):
            self.assertFalse(lark_ws._transient_pull_error(http_err(code)), f"HTTP {code} must not be transient")
        self.assertTrue(lark_ws._transient_pull_error(requests.Timeout("read timed out")))
        self.assertTrue(lark_ws._transient_pull_error(requests.ConnectionError("reset")))
        self.assertTrue(lark_ws._transient_pull_error(TimeoutError("timed out")))
        self.assertFalse(lark_ws._transient_pull_error(U.auth.AuthExpired("expired")))
        self.assertFalse(lark_ws._transient_pull_error(ValueError("bad payload")))

        pkt = U.L.improto.Packet(sid="s_timeout", cmd=6000).SerializeToString()
        frame = U.P.Frame(payload=pkt).SerializeToString()
        acks = []
        acked = threading.Event()

        async def serve(ws):
            await ws.send(frame)
            await asyncio.to_thread(acked.wait, 3)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")
            pulls = 0

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)
                acked.set()

            def api(self, name, data):
                self.pulls += 1
                if self.pulls == 1:
                    raise requests.Timeout("read timed out")
                return {"packets": {}}

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01)):
                    await f._pushes._session(lambda m: None)
                return c

        c = asyncio.run(main())
        self.assertEqual(c.pulls, 2)
        self.assertEqual(acks, ["s_timeout"])

    def test_sid_push_ws_close_cancels_pending_backoff_cleanly(self):
        import asyncio
        import time
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        pkt = U.L.improto.Packet(sid="s_cancel", cmd=6000).SerializeToString()
        frame = U.P.Frame(payload=pkt).SerializeToString()
        acks = []
        first_fail = threading.Event()

        async def serve(ws):
            await ws.send(frame)
            await asyncio.to_thread(first_fail.wait, 2)
            # Close WS immediately while cmd=6000 task is sleeping in long backoff.

        class Client:
            auth = types.SimpleNamespace(user_id="1001")
            pulls = 0

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)

            def api(self, name, data):
                self.pulls += 1
                first_fail.set()
                resp = requests.Response()
                resp.status_code = 404
                raise requests.HTTPError("404", response=resp)

        started = time.monotonic()

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (30.0,)):
                    await f._pushes._session(lambda m: None)
                return c

        c = asyncio.run(main())
        elapsed = time.monotonic() - started
        self.assertEqual(c.pulls, 1)
        self.assertEqual(acks, [])
        self.assertLess(elapsed, 2.0, "ws close must cancel pending backoff immediately")

    def test_sid_push_gateway_nonzero_status_retries_and_never_acks(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import websockets

        rejected_pkt = U.P.Packet(cmd=12001, status=500, payload=b"").SerializeToString()
        forbidden_pkt = U.P.Packet(cmd=12001, status=403, payload=b"").SerializeToString()
        ok_resp = U.L.improto.PullPacketsBySidsResponse()
        ok_resp.packets["s_recover"].CopyFrom(
            U.L.improto.Packet(sid="s_recover", cmd=14004, payload=test_adapter_messages.Pushes.feed()))
        ok_pkt = U.P.Packet(cmd=12001, status=0, payload=ok_resp.SerializeToString()).SerializeToString()

        def make_real_client(responses, acks, done_ev, port):
            c = object.__new__(U.client.LarkClient)
            c.auth = types.SimpleNamespace(user_id="1001")
            c.calls = 0

            def gateway_post(pkt):
                idx = min(c.calls, len(responses) - 1)
                c.calls += 1
                if c.calls >= len(responses):
                    done_ev.set()
                return responses[idx]

            async def heartbeat_loop(ws):
                await asyncio.sleep(3600)

            async def send_ack(ws, sid):
                acks.append(sid)
                done_ev.set()

            c._gateway_post = gateway_post
            c.heartbeat_loop = heartbeat_loop
            c.send_ack = send_ack
            c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
            return c

        # 1) Exhausted non-zero gateway status (500): retries, logs warning, never ACKs.
        async def run_rejected():
            acks = []
            done = threading.Event()
            frame = U.P.Frame(payload=U.L.improto.Packet(sid="rejected", cmd=6000).SerializeToString()).SerializeToString()

            async def serve(ws):
                await ws.send(frame)
                await asyncio.to_thread(done.wait, 3)
                await asyncio.sleep(0.05)

            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = make_real_client([rejected_pkt, rejected_pkt, rejected_pkt], acks, done, port)
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01)):
                    with self.assertLogs("larkx", level="WARNING") as logs:
                        await f._pushes._session(lambda m: None)
                return c.calls, acks, logs.output

        calls, acks, warnings = asyncio.run(run_rejected())
        self.assertEqual(calls, 3)
        self.assertEqual(acks, [], "non-zero protobuf status must never be acked")
        self.assertTrue(any("gateway status 500" in line and "not acked" in line for line in warnings), warnings)

        # 2) Non-retryable gateway status (403): no retry, never ACKs.
        async def run_forbidden():
            acks = []
            done = threading.Event()
            frame = U.P.Frame(payload=U.L.improto.Packet(sid="forbid", cmd=6000).SerializeToString()).SerializeToString()

            async def serve(ws):
                await ws.send(frame)
                await asyncio.to_thread(done.wait, 3)
                await asyncio.sleep(0.05)

            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = make_real_client([forbidden_pkt], acks, done, port)
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01)):
                    with self.assertLogs("larkx", level="WARNING") as logs:
                        await f._pushes._session(lambda m: None)
                return c.calls, acks, logs.output

        calls, acks, warnings = asyncio.run(run_forbidden())
        self.assertEqual(calls, 1)
        self.assertEqual(acks, [])
        self.assertTrue(any("gateway status 403" in line and "not acked" in line for line in warnings), warnings)

        # 3) Transient gateway status 500 then valid payload: delivers and ACKs only after recovery.
        async def run_recover():
            acks, got = [], []
            done = threading.Event()
            delivered = threading.Event()
            frame = U.P.Frame(payload=U.L.improto.Packet(sid="s_recover", cmd=6000).SerializeToString()).SerializeToString()

            async def serve(ws):
                await ws.send(frame)
                await asyncio.to_thread(done.wait, 3)
                await asyncio.to_thread(delivered.wait, 3)

            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = make_real_client([rejected_pkt, ok_pkt], acks, threading.Event(), port)
                orig_ack = c.send_ack

                async def ack_and_mark(ws, sid):
                    await orig_ack(ws, sid)
                    done.set()

                c.send_ack = ack_and_mark
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.01, 0.01)):
                    await f._pushes._session(lambda m: (got.append(m), delivered.set()))
                return c.calls, acks, got

        calls, acks, got = asyncio.run(run_recover())
        self.assertEqual(calls, 2)
        self.assertEqual(acks, ["s_recover"])
        self.assertEqual([m["id"] for m in got], ["doc:7000000000000000012"])

    def test_sid_push_burst_over_64_drains_and_acks_all_frames(self):
        import asyncio
        import websockets

        total = 70
        frames = [
            U.P.Frame(payload=U.L.improto.Packet(sid=f"s{i}", cmd=6000).SerializeToString()).SerializeToString()
            for i in range(total)
        ]
        pulled_sids, acks = [], []
        gate = threading.Event()
        first_blocked = threading.Event()
        all_acked = threading.Event()

        async def serve(ws):
            for fr in frames:
                await ws.send(fr)
            await asyncio.to_thread(first_blocked.wait, 2)
            # Let all 70 frames land in the receive loop before releasing gateway pulls.
            await asyncio.sleep(0.05)
            gate.set()
            await asyncio.to_thread(all_acked.wait, 5)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)
                if len(acks) >= total:
                    all_acked.set()

            def api(self, name, data):
                first_blocked.set()
                gate.wait(5)
                pulled_sids.extend(data["sids"])
                return {"packets": {}}

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                await f._pushes._session(lambda m: None)

        asyncio.run(main())
        expected = [f"s{i}" for i in range(total)]
        self.assertCountEqual(pulled_sids, expected, "every burst SID frame past 64 must be pulled")
        self.assertCountEqual(acks, expected, "every burst SID frame past 64 must be acked after pull")

    def test_sid_push_extreme_overflow_triggers_reconnect(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import websockets

        frames = [
            U.P.Frame(payload=U.L.improto.Packet(sid=f"o{i}", cmd=6000).SerializeToString()).SerializeToString()
            for i in range(10)
        ]
        gate = threading.Event()
        acks = []

        async def serve(ws):
            for fr in frames:
                await ws.send(fr)
            await asyncio.sleep(0.3)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)

            def api(self, name, data):
                gate.wait(2)
                return {"packets": {}}

        async def main():
            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                try:
                    with patch.object(lark_ws, "SID_PULL_MAX_PENDING", 2), \
                         patch.object(lark_ws, "SID_PULL_BATCH_MAX", 2):
                        with self.assertLogs("larkx", level="WARNING") as logs:
                            with self.assertRaises(lark_ws._SidQueueOverflow):
                                await f._pushes._session(lambda m: None)
                        return logs.output
                finally:
                    gate.set()

        warnings = asyncio.run(main())
        self.assertEqual(acks, [])
        self.assertTrue(any("overflow" in line and "reconnecting" in line for line in warnings), warnings)

    def test_sid_push_concurrent_worker_retries_do_not_clobber_batches_or_leak_handles(self):
        import asyncio
        from unittest.mock import patch

        import lark_ws
        import requests
        import websockets

        sids = ["A", "B", "C", "D"]
        frames = [
            U.P.Frame(payload=U.L.improto.Packet(sid=s, cmd=6000).SerializeToString()).SerializeToString()
            for s in sids
        ]
        acks, pulled_ok, attempts = [], [], {}
        lock = threading.Lock()
        all_done = threading.Event()
        seen_handles, remaining_before_close = [], []
        tracked_retry_sets = []

        async def serve(ws):
            for fr in frames:
                await ws.send(fr)
            await asyncio.to_thread(all_done.wait, 5)
            await asyncio.sleep(0.1)
            remaining_before_close.extend(len(s) for s in tracked_retry_sets)

        class Client:
            auth = types.SimpleNamespace(user_id="1001")

            async def heartbeat_loop(self, ws):
                await asyncio.sleep(3600)

            async def send_ack(self, ws, sid):
                acks.append(sid)
                if len(set(acks)) == len(sids):
                    all_done.set()

            def api(self, name, data):
                key = tuple(data["sids"])
                with lock:
                    attempts[key] = attempts.get(key, 0) + 1
                    n = attempts[key]
                if n == 1:
                    resp = requests.Response()
                    resp.status_code = 502
                    raise requests.HTTPError("502 Bad Gateway", response=resp)
                with lock:
                    pulled_ok.extend(data["sids"])
                return {"packets": {}}

        async def main():
            orig_schedule = lark_ws.PushStream._schedule_retry

            def spy_schedule(loop, delay, item, pending_q, q_event, retry_handles):
                if retry_handles not in tracked_retry_sets:
                    tracked_retry_sets.append(retry_handles)
                h = orig_schedule(loop, delay, item, pending_q, q_event, retry_handles)
                seen_handles.append(h)
                return h

            async with websockets.serve(serve, "127.0.0.1", 0) as srv:
                port = srv.sockets[0].getsockname()[1]
                c = Client()
                c.build_ws_url = lambda: "ws://127.0.0.1:%d" % port
                f = test_adapter_messages.Pushes().feishu()
                f.client = c
                with patch.object(lark_ws, "SID_PULL_RETRY_DELAYS", (0.05,)), \
                     patch.object(lark_ws.PushStream, "_schedule_retry", staticmethod(spy_schedule)):
                    await f._pushes._session(lambda m: None)

        asyncio.run(main())
        self.assertEqual(sorted(acks), sids, f"all 4 batches must ack once each, got {acks}")
        self.assertEqual(sorted(pulled_ok), sids)
        self.assertEqual(attempts, {("A",): 2, ("B",): 2, ("C",): 2, ("D",): 2})
        self.assertEqual(len(seen_handles), 4)
        self.assertEqual(remaining_before_close, [0], "zero retry handles may remain leaked before WS closes")
        self.assertTrue(all(not h.cancelled() for h in seen_handles),
                        "all 4 retry handles must fire cleanly rather than being cancelled on teardown")


class Restore(unittest.TestCase):
    """A network failure while signing in again is not an expired session."""

    def feishu(self, err, recheck):
        f = lark.Feishu(U, "feishu", lambda d: None)

        def boom(auth):
            raise U.auth.AuthExpired(err)

        f.U = type("U", (), {"client": type("C", (), {"LarkClient": staticmethod(boom)}), "auth": U.auth, "region": U.region})
        f.signed_out = lambda auth=None: recheck
        return f

    def test_restore(self):
        saved = {"region": "feishu", "cookies": {"session": "s"}}
        net = "凭证已过期或无效: ticket 探针网络异常(先检查网络,不一定是凭证问题): Read timed out.\n请从浏览器重新复制 cookie 后执行: lark auth import"
        with self.assertRaises(lark.Unreachable) as e:
            self.feishu(net, True).restore(saved)
        self.assertNotIn("cookie", str(e.exception), "no advice to import cookies again for a timeout")
        gone = "凭证已过期或无效: 会话已被服务端注销(凭证保存于 3.0h 前): 未登录"
        with self.assertRaises(lark.Expired):
            self.feishu(gone, True).restore(saved)
        with self.assertRaises(lark.Unreachable):
            self.feishu(gone, False).restore(saved)  # asked again, Feishu didn't say so: not expired

    def test_websocket_expiry_confirmed(self):
        from lark_ws import PushStream
        import threading

        links, stop = [], threading.Event()
        calls = {"n": 0}

        class Client:
            def build_ws_url(self):
                calls["n"] += 1
                if calls["n"] > 1:
                    stop.set()
                raise U.auth.AuthExpired("获取 ticket 失败")

        ps = PushStream(U, threading.Lock(), lambda: Client(), None, None, signed_out=lambda: False)
        ps.listen(lambda m: None, lambda state, why="": links.append(state), stop)
        self.assertNotIn("expired", links, "unconfirmed: tried again")
        stop.clear()
        calls["n"] = 0
        ps = PushStream(U, threading.Lock(), lambda: Client(), None, None, signed_out=lambda: True)
        ps.listen(lambda m: None, lambda state, why="": links.append(state), stop)
        self.assertEqual(links[-1], "expired")


class Protocol(unittest.TestCase):
    """main.py as the host runs it, with the fake Feishu."""

    def setUp(self):
        self.data = tempfile.mkdtemp()
        # This Python has the packages already: COLLIE_LARKX_DEPS only skips pip.
        env = dict(os.environ, COLLIE_LARKX_FAKE="1", COLLIE_LARKX_DEPS=self.data, COLLIE_EXTENSION_DATA=self.data)
        self.pkg = tempfile.mkdtemp()
        os.symlink(ADAPTER, os.path.join(self.pkg, "adapter"))
        os.symlink(os.path.join(UPSTREAM, "larkx"), os.path.join(self.pkg, "larkx"))
        self.proc = subprocess.Popen([sys.executable, os.path.join(self.pkg, "adapter", "main.py")], env=env,
                                     stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        self.secret = None
        self.secret_gate = None
        self.fail_secret_once = False
        self.secret_loaded = threading.Event()
        self.received = []
        self.fail_receive = False
        self.events = []
        self.answers = {}
        self.cv = threading.Condition()
        threading.Thread(target=self.read, daemon=True).start()
        self.n = 0

    def tearDown(self):
        if self.secret_gate is not None:
            self.secret_gate.set()
        self.proc.stdin.close()
        self.proc.wait(10)
        self.proc.stdout.close()

    def read(self):
        for line in self.proc.stdout:
            f = json.loads(line)
            if f.get("method"):
                if f["method"] == "connector.secrets.load" and self.fail_secret_once:
                    self.fail_secret_once = False
                    self.write({"id": f["id"], "error": {"code": "hub_unavailable", "message": "restarting"}})
                    continue
                if f["method"] == "connector.secrets.load" and self.secret_gate is not None:
                    gate = self.secret_gate

                    def finish(req=f, ev=gate):
                        self.secret_loaded.set()
                        ev.wait(20)
                        self.write({"id": req["id"], "result": {"data": self.secret or ""}})

                    threading.Thread(target=finish, daemon=True).start()
                    continue
                res = {}
                if f["method"] == "connector.secrets.load":
                    self.secret_loaded.set()
                    res = {"data": self.secret or ""}
                elif f["method"] == "connector.secrets.save":
                    self.secret = f["params"]["data"]
                elif f["method"] == "connector.secrets.delete":
                    self.secret = None
                elif f["method"] == "channel.receive":
                    if self.fail_receive:
                        self.write({"id": f["id"], "error": {"code": "hub_unavailable", "message": "restarting"}})
                        continue
                    self.received.append(f["params"]["message"])
                self.write({"id": f["id"], "result": res})
            with self.cv:
                if f.get("event"):
                    self.events.append(f)
                elif f.get("id") and not f.get("method"):
                    self.answers[f["id"]] = f
                self.cv.notify_all()

    def write(self, f):
        self.proc.stdin.write((json.dumps(f) + "\n").encode())
        self.proc.stdin.flush()

    def call(self, method, params=None):
        self.n += 1
        fid = "h%d" % self.n
        self.write({"id": fid, "method": method, "params": params or {}})
        with self.cv:
            self.cv.wait_for(lambda: fid in self.answers, 20)
        return self.answers[fid]

    def until(self, what, cond):
        with self.cv:
            if not self.cv.wait_for(cond, 20):
                self.fail(what)

    def status(self):
        return self.call("connector.status")["result"]

    def test_flow(self):
        r = self.call("initialize", {"protocol": 1, "extension": {"id": "larkx", "version": "0.4.0", "data_dir": self.data}, "config": {}})
        self.assertEqual(r["result"]["id"], "larkx")
        self.until("loaded", lambda: self.events)
        self.until("not signed in", lambda: self.status()["state"] == "not_signed_in")
        step = self.call("connector.login.step", {"step": ""})["result"]
        self.assertEqual((step["kind"], step["step"]), ("qr", "poll"))
        step = self.call("connector.login.step", {"step": "poll"})["result"]
        self.assertEqual(step["hint"], "已扫码，请在手机上确认")
        step = self.call("connector.login.step", {"step": "poll"})["result"]
        self.assertTrue(step["done"])
        self.assertIn("example", base64.b64decode(self.secret).decode())
        self.until("its messages", lambda: {"m1", "m2", "m3"} <= {m["id"] for m in self.received})
        self.assertEqual(self.call("channel.settings", {"trigger": "/ai"})["result"], {})
        self.assertEqual(self.call("channel.working", {"chat": "c_self", "message_id": "m3"})["result"], {})
        with open(os.path.join(self.data, "fake-reactions.jsonl")) as f:
            self.assertEqual(json.loads(f.readline()), {"message_id": "m3", "key": "OnIt"})
        self.assertEqual(self.status()["account"], "示例账号")

        text = "改到 **三点**\n\n" + FOOTER
        send = {"ref": "o1", "chat": "c_dm", "text": text, "footer": FOOTER, "kind": "answer", "reply_to": "m1"}
        self.assertEqual(self.call("channel.send", send)["result"], {"message_id": "m_sent_1"})
        self.assertEqual(self.call("channel.send", send)["result"], {"message_id": "m_sent_1"}, "a ref goes once")
        with open(os.path.join(self.data, "fake-posts.jsonl")) as f:
            posts = [json.loads(x) for x in f]
        self.assertEqual(len(posts), 1)
        self.assertEqual((posts[0]["text"], posts[0]["footer"], posts[0]["reply_to"]), ("改到 **三点**", FOOTER, "m1"))
        err = self.call("channel.send", dict(send, ref="o2", chat="c_unsure"))["error"]
        self.assertEqual(err["code"], "uncertain")
        self.assertEqual(self.call("channel.send", dict(send, ref="o2", chat="c_dm"))["error"]["code"], "uncertain")
        self.assertEqual(self.call("channel.send", dict(send, ref="o3", chat="c_refuse"))["error"]["code"], "cannot_send")
        self.assertEqual(self.call("channel.send", dict(send, ref="o4", images=[{"mime": "image/png", "data": ""}]))["error"]["code"], "cannot_send")

        self.call("connector.logout")
        self.assertIsNone(self.secret)
        self.assertEqual(self.status()["state"], "not_signed_in")


    def test_restore_retries(self):
        """Signed in before, Feishu slow at first: 正在连接, never 未登录, then signed in."""
        import time

        saved = {"region": "feishu", "cookies": {"session": "example"}, "user_id": "u_me", "unreachable_once": True}
        self.secret = base64.b64encode(json.dumps(saved).encode()).decode()
        self.call("initialize", {"protocol": 1, "extension": {"id": "larkx", "version": "0.4.8", "data_dir": self.data}, "config": {}})
        seen = []
        for _ in range(80):
            st = self.status()
            seen.append(st.get("detail", {}).get("phase") or st["state"])
            if st.get("account"):
                break
            time.sleep(0.1)
        self.assertEqual(self.status()["account"], "示例账号")
        self.assertIn("正在连接飞书", seen)
        self.assertNotIn("not_signed_in", seen)

    def test_pending_flush_after_hub_unavailable(self):
        """Messages that arrive while the hub returns hub_unavailable are persisted and flushed on reconnect."""
        self.fail_receive = True
        saved = {"region": "feishu", "cookies": {"session": "example"}, "user_id": "u_me"}
        self.secret = base64.b64encode(json.dumps(saved).encode()).decode()
        self.call("initialize", {"protocol": 1, "extension": {"id": "larkx", "version": "0.4.22", "data_dir": self.data}, "config": {}})
        self.until("offline messages persisted", lambda: {"m1", "m2", "m3"} <= read_pending(self.data).keys())
        self.assertEqual(self.received, [])

        # Hub comes back and asks for status: the adapter wakes and replays all queued messages.
        self.fail_receive = False
        self.status()
        self.until("replayed messages", lambda: {"m1", "m2", "m3"} <= {m["id"] for m in self.received})
        self.assertIn("/ai 今天有什么会", [m["text"] for m in self.received if m["id"] == "m3"])
        self.until("durable queue drained", lambda: not read_pending(self.data))

    def test_send_not_ready_while_restoring_then_wakes_outbox(self):
        """A send arriving while larkx is restoring returns not_ready (not not_signed_in), then outbox wakes on sign-in."""
        saved = {"region": "feishu", "cookies": {"session": "example"}, "user_id": "u_me", "unreachable_once": True}
        self.secret = base64.b64encode(json.dumps(saved).encode()).decode()
        self.call("initialize", {"protocol": 1, "extension": {"id": "larkx", "version": "0.4.23", "data_dir": self.data}, "config": {}})

        send = {"ref": "orestore1", "chat": "c_dm", "text": "恢复后再发\n\n" + FOOTER, "footer": FOOTER, "kind": "answer"}
        err = self.call("channel.send", send)["error"]
        self.assertEqual(err["code"], "not_ready")
        self.assertFalse(os.path.exists(os.path.join(self.data, "fake-posts.jsonl")))

        self.until("outbox woken after sign-in", lambda: any(
            e.get("event") == "connector.changed" and (e.get("params") or {}).get("scope") == "outbox"
            for e in self.events
        ) and self.status().get("account") == "示例账号")

        res = self.call("channel.send", send)
        self.assertEqual(res["result"], {"message_id": "m_sent_1"})

        self.call("connector.logout")
        err_after = self.call("channel.send", dict(send, ref="orestore2"))["error"]
        self.assertEqual(err_after["code"], "not_signed_in")

    def test_send_not_ready_when_loading_secrets_retries(self):
        saved = {"region": "feishu", "cookies": {"session": "example"}, "user_id": "u_me"}
        self.secret = base64.b64encode(json.dumps(saved).encode()).decode()
        self.fail_secret_once = True
        self.secret_gate = threading.Event()
        self.call("initialize", {"protocol": 1, "extension": {"id": "larkx", "data_dir": self.data}, "config": {}})
        self.assertTrue(self.secret_loaded.wait(10), "secrets.load retried after the hub error")

        send = {"ref": "oload-retry", "chat": "c_dm", "text": "恢复后再发", "kind": "answer"}
        self.assertEqual(self.status()["detail"]["phase"], "正在连接飞书")
        self.assertEqual(self.call("channel.send", send)["error"]["code"], "not_ready")
        self.assertFalse(os.path.exists(os.path.join(self.data, "fake-posts.jsonl")))

        self.secret_gate.set()
        self.until("outbox woken after successful retry", lambda: any(
            e.get("event") == "connector.changed" and (e.get("params") or {}).get("scope") == "outbox"
            for e in self.events
        ))
        self.assertEqual(self.status()["account"], "示例账号")
        self.assertEqual(self.call("channel.send", send)["result"], {"message_id": "m_sent_1"})

    def test_send_not_ready_while_loading_secrets_then_not_signed_in(self):
        """While secrets.load is in flight, send returns not_ready; once startup finishes without credentials, it returns not_signed_in."""
        self.secret_gate = threading.Event()
        self.call("initialize", {"protocol": 1, "extension": {"id": "larkx", "version": "0.4.23", "data_dir": self.data}, "config": {}})
        self.assertTrue(self.secret_loaded.wait(10))

        send = {"ref": "oload1", "chat": "c_dm", "text": "测试", "kind": "answer"}
        self.assertEqual(self.call("channel.send", send)["error"]["code"], "not_ready")
        self.assertNotEqual(self.status()["state"], "not_signed_in")

        self.secret_gate.set()
        self.until("outbox woken after startup", lambda: any(
            e.get("event") == "connector.changed" and (e.get("params") or {}).get("scope") == "outbox"
            for e in self.events
        ))
        self.assertEqual(self.status()["state"], "not_signed_in")
        self.assertEqual(self.call("channel.send", send)["error"]["code"], "not_signed_in")

if __name__ == "__main__":
    unittest.main()


class Read(unittest.TestCase):
    """Unread counts as Feishu shows them, and marking chats read."""

    def test_unread_of(self):
        self.assertEqual(lark.unread_of({"chatMode": 1, "lastMessagePositionBadgeCount": 50, "readPositionBadgeCount": 42}), 8)
        self.assertEqual(lark.unread_of({"chatMode": 1, "lastMessagePositionBadgeCount": 6, "readPositionBadgeCount": 6}), 0)
        topics = {"chatMode": 3, "lastThreadPositionBadgeCount": 120, "readThreadPositionBadgeCount": 107,
                  "lastMessagePositionBadgeCount": 9, "readPositionBadgeCount": 0}
        self.assertEqual(lark.unread_of(topics), 13, "a topic group counts new topics")
        self.assertEqual(lark.unread_of({**topics, "lastThreadPosition": 24, "readThreadPosition": 23}), 1)
        self.assertEqual(lark.unread_of({"lastMessagePosition": 17, "readPosition": 17,
                                         "lastMessagePositionBadgeCount": 19, "readPositionBadgeCount": 14}), 0)
        self.assertEqual(lark.unread_of({}), 0)

    def feishu(self, chats):
        f = lark.Feishu(U, "feishu", lambda d: None)
        calls = []

        def api(name, data):
            calls.append((name, data))
            if name == "chats.PullChatsByIdsRequest":
                return {"chats": {k: v for k, v in chats.items() if k in data["chatIds"]}}
            if name == "chats.PullChatChattersRequest":
                return {"chatters": {"u_me": {"avatar": {"thumbnail": {"urls": ["https://cdn/me.png"]}}},
                                     "u_b": {"avatar": {"thumbnail": {"urls": ["http://plain/b.png", "https://cdn/b.png"]}}}}}
            if name == "messages.PullUnreadAtMessageIdsRequest":
                return {"messageIds": ["m1", "m2"]}
            if name == "messages.PullMessagesByIdsRequest":
                return {"messages": {m: {"chatId": {"m1": "2", "m2": "9"}[m]} for m in data["messageIds"]}}
            return {}
        def post(packet):
            _, request, response = U.gateway.resolve_cmd("messages.PutReadMessagesRequest")
            read = U.gateway.response_to_dict(request, packet.payload)
            calls.append(("messages.PutReadMessagesRequest", read))
            return U.P.Packet(payload=response(readPosition=read["maxPosition"]).SerializeToString()).SerializeToString()

        f.client = types.SimpleNamespace(api=api, _gateway_post=post)
        f.me = "123"
        return f, calls

    def test_unread_and_mark(self):
        f, calls = self.feishu({
            "1": {"chatMode": 1, "lastMessagePosition": 30, "lastMessagePositionBadgeCount": 9, "readPositionBadgeCount": 4},
            "2": {"chatMode": 3, "lastThreadPositionBadgeCount": 2, "readThreadPositionBadgeCount": 0},
            "3": {"chatMode": 1, "lastMessagePositionBadgeCount": 1, "readPositionBadgeCount": 1},
        })
        self.assertEqual(f.unread(["1", "2", "3", "4", "doc:x"]),
                         {"1": {"unread": 5, "at_me": False, "topic_group": False},
                          "2": {"unread": 2, "at_me": True, "topic_group": True},
                          "3": {"unread": 0, "at_me": False, "topic_group": False}})
        self.assertEqual([c[1]["chatIds"] for c in calls if c[0] == "chats.PullChatsByIdsRequest"], [["1", "2", "3", "4"]], "one call for them all, documents left out")
        calls.clear()
        f.unread(["1"])
        self.assertNotIn("messages.PullMessagesByIdsRequest", [c[0] for c in calls], "a message's chat is looked up once")
        calls.clear()
        marked, failed = f.mark_read(["1", "2", "3", "4"])
        self.assertEqual(marked, ["1", "3"])
        self.assertEqual(set(failed), {"2", "4"}, "a topic group, and a chat Feishu doesn't have")
        self.assertEqual([c for c in calls if c[0] == "messages.PutReadMessagesRequest"],
                         [("messages.PutReadMessagesRequest", {"chatId": "1", "maxPosition": 30})], "only the unread one, up to its last message")

    def test_mark_read_through_uses_the_message_position_and_account(self):
        f, calls = self.feishu({})
        with self.assertRaisesRegex(ValueError, "账号已变更"):
            f.mark_read_through("1", "456", 17)
        self.assertEqual(calls, [])
        f.mark_read_through("1", "123", 17)
        self.assertEqual(calls, [("messages.PutReadMessagesRequest", {"chatId": "1", "maxPosition": 17})])

    def test_mark_read_requires_gateway_confirmation(self):
        f, _ = self.feishu({})
        commands = []
        _, _, response = U.gateway.resolve_cmd("chats.PullChatsByIdsRequest")
        observed_position = 16

        def post(packet):
            commands.append(packet.cmd)
            if packet.cmd == 40:
                return U.P.Packet(cmd=1).SerializeToString()
            payload = U.gateway.request_from_dict(response, {"chats": {"1": {"readPosition": observed_position}}})
            return U.P.Packet(cmd=1, payload=payload.SerializeToString()).SerializeToString()

        f.client._gateway_post = post
        with self.assertRaisesRegex(ValueError, "没有确认已读位置 17"):
            f.mark_read_through("1", "123", 17)
        self.assertEqual(commands, [40, 64])
        observed_position = 17
        f.mark_read_through("1", "123", 17)
        self.assertEqual(commands, [40, 64, 40, 64])
        f.client._gateway_post = lambda packet: U.P.Packet(status=403).SerializeToString()
        with self.assertRaisesRegex(ValueError, "状态 403"):
            f.mark_read_through("1", "123", 17)

    def test_mark_read_skips_newer_unreads(self):
        f, calls = self.feishu({
            "1": {"chatMode": 1, "lastMessagePosition": 30, "lastMessagePositionBadgeCount": 9, "readPositionBadgeCount": 4},
        })
        marked, failed = f.mark_read(["1"], {"1": 4})
        self.assertEqual(marked, [])
        self.assertEqual(set(failed), {"1"})
        self.assertNotIn("messages.PutReadMessagesRequest", [name for name, _ in calls])

    def test_pictures(self):
        f, calls = self.feishu({
            "10": {"type": 2, "chatMode": 1, "avatar": {"key": "v3_abc", "urls": ["http://cdn.example/origin/v3_abc"]}},
            "11": {"type": 1, "chatMode": 1},
        })
        f.me = "u_me"
        got = f.unread(["10", "11"])
        self.assertTrue(got["10"]["avatar"].startswith("https://s1-imfile.feishucdn.com/static-resource/v1/v3_abc~"), "a group: its key on the CDN, never plain http")
        self.assertEqual(got["11"]["avatar"], "https://cdn/b.png", "a direct chat: the other person, https only")
        calls.clear()
        f.unread(["11"])
        self.assertNotIn("chats.PullChatChattersRequest", [c[0] for c in calls], "kept an hour")
        self.assertNotIn("name", got["10"], "no name known, none said")
        f.region = "lark"
        self.assertEqual(f.group_picture({"avatar": {"key": "v3_abc"}}), "", "Lark's CDN isn't known")
        self.assertEqual(lark.picture_url({"origin": {"urls": ["https://o"]}}), "https://o")

    def test_names_put_right(self):
        """A name given before (私聊（还不知道对方是谁）) is put right with the read state."""
        f, calls = self.feishu({"12": {"type": 1, "chatMode": 1}, "13": {"type": 1, "chatMode": 1}, "14": {"type": 2, "chatMode": 1, "name": "群"}})
        f.me, f.self_chat = "u_me", "13"
        f.user_name = lambda uid, chat: {"u_me": "示例甲", "u_b": "乙"}.get(uid, "")
        got = f.unread(["12", "13", "14"])
        self.assertEqual((got["12"]["name"], got["13"]["name"], got["14"]["name"]), ("乙", "示例甲（我）", "群"))
        f2, _ = self.feishu({str(20 + i): {"type": 1, "chatMode": 1} for i in range(lark.DM_LOOKUPS_A_SYNC + 2)})
        f2.me = "u_me"
        named = [k for k, v in f2.unread([str(20 + i) for i in range(lark.DM_LOOKUPS_A_SYNC + 2)]).items() if "name" in v]
        self.assertEqual(len(named), lark.DM_LOOKUPS_A_SYNC, "a few direct chats looked up an answer, the rest the next time")

    def test_unread_syncs_muted_folded_and_topic_group(self):
        f = lark.Feishu(U, "feishu", lambda d: None)
        calls = []
        feed_cards = {
            "101": {"parentCardId": 0},
            "102": {"parentCardId": 999},
            "103": {"parentCardId": 0},
        }
        chats = {
            "101": {"type": 2, "chatMode": 1, "isRemind": True},
            "102": {"type": 2, "chatMode": 1, "isRemind": False},
            "103": {"type": 2, "chatMode": 3, "isRemind": True},
            "104": {"type": 1, "chatMode": 1, "isRemind": False},
        }

        def api(name, data):
            calls.append((name, data))
            if name == "chats.PullChatsByIdsRequest":
                return {"chats": {k: v for k, v in chats.items() if k in data["chatIds"]}}
            if name == "feed.PullFeedCardsByIdsRequest":
                return {"cards": {k: feed_cards[k] for k in data["cardIds"] if k in feed_cards}}
            if name == "messages.PullUnreadAtMessageIdsRequest":
                return {"messageIds": []}
            return {}

        f.client = types.SimpleNamespace(api=api)
        f.me = "u_me"
        got = f.unread(["101", "102", "103", "104"])
        self.assertEqual((got["101"]["muted"], got["101"]["folded"], got["101"]["topic_group"]), (False, False, False))
        self.assertEqual((got["102"]["muted"], got["102"]["folded"], got["102"]["topic_group"]), (True, True, False))
        self.assertEqual((got["103"]["muted"], got["103"]["folded"], got["103"]["topic_group"]), (False, False, True))
        self.assertTrue(got["104"]["muted"])
        self.assertNotIn("folded", got["104"])
        self.assertNotIn("topic_group", got["104"])
        # Second unread within CHAT_STATE_TTL reuses feedcard cache without re-querying PullFeedCardsByIdsRequest.
        calls.clear()
        f.unread(["101", "102", "103"])
        self.assertNotIn("feed.PullFeedCardsByIdsRequest", [c[0] for c in calls])
        # Updating isRemind in Feishu is reflected on the next unread tick (<= 30s) and refreshes chat_info cache.
        chats["101"]["isRemind"] = False
        got2 = f.unread(["101"])
        self.assertTrue(got2["101"]["muted"])
        self.assertFalse(f.chat_info("101")["isRemind"])
