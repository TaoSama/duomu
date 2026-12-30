"""channel.sending against a stuck host: real pipes, the pinned protobufs, no network."""
import fcntl
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

from main import Extension
from test_adapter import U, answer, lark

CHAT = "41"
LIMIT = 1.0  # what a stuck host may cost a send, all in


class Host:
    """The host's two pipe ends; it reads frames only once told to."""

    def __init__(self, test):
        rd, self.to_ext = os.pipe()
        self.from_ext, wr = os.pipe()
        self.ext_rd, self.ext_wr = os.fdopen(rd, "rb"), os.fdopen(wr, "wb")
        self.wr_fd = wr
        self.filled = 0
        self.frames = []
        self.sends = []
        self.got = threading.Condition()
        self.gone = False
        test.addCleanup(self.close)

    def fill(self):
        flags = fcntl.fcntl(self.wr_fd, fcntl.F_GETFL)
        fcntl.fcntl(self.wr_fd, fcntl.F_SETFL, flags | os.O_NONBLOCK)
        try:
            while True:
                self.filled += os.write(self.wr_fd, b" " * 4096)
        except BlockingIOError:
            pass
        finally:
            fcntl.fcntl(self.wr_fd, fcntl.F_SETFL, flags)

    def read(self, answer=None):
        def loop():
            left = self.filled
            while left:
                left -= len(os.read(self.from_ext, left))
            with os.fdopen(os.dup(self.from_ext), "rb") as lines:
                for line in lines:
                    frame = json.loads(line)  # half a frame fails here
                    with self.got:
                        self.frames.append(frame)
                        self.got.notify_all()
                    if answer:
                        answer(frame)
        self.reader = threading.Thread(target=loop, daemon=True)
        self.reader.start()

    def answer(self, frame, **body):
        os.write(self.to_ext, (json.dumps({"id": frame["id"], **body}) + "\n").encode())

    def request(self, fid, method, **params):
        os.write(self.to_ext, (json.dumps({"id": fid, "method": method, "params": params}) + "\n").encode())

    def wait_frames(self, n):
        with self.got:
            return self.got.wait_for(lambda: len(self.frames) >= n, 5)

    def hang_up(self):
        if not self.gone:
            self.gone = True
            os.close(self.to_ext)

    def close(self):
        self.hang_up()
        if not hasattr(self, "reader"):
            self.read()  # lets a stuck writer finish
        self.serving.join(5)
        for t in self.sends:
            t.join(5)
        self.ext.peer._pool.shutdown(True)
        self.ext_wr.close()
        self.reader.join(5)
        self.ext_rd.close()
        os.close(self.from_ext)


class SendAnnounce(unittest.TestCase):
    def setUp(self):
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.data = work.name
        self.packets = []

    def client(self, user="12"):
        def gateway_post(packet):
            self.packets.append(packet)
            return answer("900")
        return SimpleNamespace(auth=SimpleNamespace(user_id=user), _gateway_post=gateway_post,
                               is_thread_chat=lambda chat: False)

    def start(self):
        """An extension over real pipes, reading what an earlier one left behind."""
        host = Host(self)
        ext = Extension(wr=host.ext_wr)
        ext.peer._rd = host.ext_rd
        ext.data, ext.account, ext.lark = self.data, "示例本人", lark
        ext.sent = ext._read_sent()
        ext.backend = lark.Feishu(U, "feishu", lambda _: None)
        ext.backend.client = self.client()
        ext.backend._emojis = (time.time() + 3600, {})
        ext.loaded.set()
        host.ext = ext
        host.serving = threading.Thread(target=ext.peer.serve, daemon=True)
        host.serving.start()
        while not ext.peer.serving:
            time.sleep(0.001)
        return host, ext

    def send(self, host, ref="r1", text="/ai **核对**"):
        out = {}

        def run():
            began = time.monotonic()
            try:
                out["result"] = host.ext.send({"ref": ref, "chat": CHAT, "text": text, "footer": "代答"})
            except Exception as e:
                out["error"] = e
            out["took"] = time.monotonic() - began

        t = threading.Thread(target=run, daemon=True)
        host.sends.append(t)
        t.start()
        return t, out

    def test_full_pipe_sends_once_on_time_and_keeps_frames_whole(self):
        host, ext = self.start()
        host.fill()
        long = "长" * 60000  # several pipe buffers: its write stops part-way
        sends = [self.send(host, "r%d" % i, long) for i in range(3)]
        for t, out in sends:
            t.join(5)
            self.assertEqual(out.get("result"), {"message_id": "900"}, out)
            self.assertLessEqual(out["took"], LIMIT)
        self.assertEqual(len(self.packets), 3)
        # The host comes back: every line it reads is one whole frame, and no
        # notice is lost, so it can still tell each echo.
        ext.peer.notify("connector.changed", {"scope": "status"})
        host.read()
        self.assertTrue(host.wait_frames(4))
        self.assertEqual([f.get("method") or f.get("event") for f in host.frames],
                         ["channel.sending"] * 3 + ["connector.changed"])
        self.assertEqual({f["params"]["ref"] for f in host.frames[:3]}, {"r0", "r1", "r2"})
        self.assertEqual(ext.send({"ref": "r0", "chat": CHAT, "text": long}), {"message_id": "900"})
        self.assertEqual(len(self.packets), 3)

    def test_half_written_notice_blocks_neither_pings_nor_later_sends(self):
        host, ext = self.start()
        host.fill()
        t, _ = self.send(host, "r0", "长" * 60000)
        time.sleep(0.1)
        host.request("$1", "ping")
        for i in range(12):  # more than the pool has threads
            host.request("s%d" % i, "channel.send", ref="s%d" % i, chat=CHAT, text="第 %d 条" % i)
        deadline = time.monotonic() + 10
        while len(self.packets) < 13 and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertEqual(len(self.packets), 13)
        host.read()
        self.assertTrue(host.wait_frames(1 + 13 + 12))
        answers = {f["id"]: f.get("result") for f in host.frames if "method" not in f}
        self.assertEqual(answers.pop("$1"), {})
        self.assertEqual(answers, {"s%d" % i: {"message_id": "900"} for i in range(12)})
        t.join(5)

    def test_closing_on_a_full_pipe_stops_and_reclaims_the_writer(self):
        host, ext = self.start()
        host.fill()
        t, _ = self.send(host, "r0", "长" * 60000)
        t.join(5)
        began = time.monotonic()
        host.hang_up()
        host.serving.join(4)
        self.assertFalse(host.serving.is_alive())
        self.assertLess(time.monotonic() - began, 2)
        self.assertFalse(ext.peer._writer.is_alive())

    def test_process_exits_when_stdin_closes_on_a_full_pipe(self):
        main_py = Path(__file__).resolve().parents[1] / "pkg" / "adapter" / "main.py"
        proc = subprocess.Popen([sys.executable, str(main_py)], stdin=subprocess.PIPE,
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        self.addCleanup(proc.stdout.close)
        self.addCleanup(proc.wait)
        self.addCleanup(proc.kill)

        def ask():
            try:
                for i in range(3000):  # the answers overflow the unread pipe
                    proc.stdin.write(b'{"id":"q%d","method":"no.such"}\n' % i)
                proc.stdin.flush()
            except OSError:
                pass

        asking = threading.Thread(target=ask, daemon=True)
        asking.start()
        asking.join(5)
        self.assertFalse(asking.is_alive())
        time.sleep(0.5)
        proc.stdin.close()
        self.assertEqual(proc.wait(timeout=4), 0)  # the host kills after 5

    def test_restart_while_pipe_is_full_sends_the_ref_exactly_once(self):
        host, ext = self.start()
        host.fill()
        t, out = self.send(host)
        time.sleep(0.2)
        self.assertEqual(self.packets, [])
        host.hang_up()
        _, successor = self.start()  # reads sent.json as the first one left it
        t.join(5)
        self.assertEqual(getattr(out.get("error"), "code", out), "not_ready")
        self.assertEqual(self.packets, [])
        self.assertEqual(successor.send_status({"ref": "r1"}), {"state": "not_found"})
        for _ in range(2):
            self.assertEqual(successor.send({"ref": "r1", "chat": CHAT, "text": "/ai **核对**"}),
                             {"message_id": "900"})
        self.assertEqual(len(self.packets), 1)

    def test_a_ref_is_one_message_even_when_its_receipt_is_lost(self):
        def client_ids():
            ids = []
            for packet in self.packets:
                request = U.L.messages.PutMessageRequest()
                request.ParseFromString(packet.payload)
                ids.append(request.cid)
            return ids

        def lost(packet):
            self.packets.append(packet)
            raise ConnectionError("no answer")

        host, ext = self.start()
        host.read(lambda f: host.answer(f, result={}))
        ext.backend.client._gateway_post = lost
        t, out = self.send(host)
        t.join(5)
        self.assertEqual(getattr(out.get("error"), "code", out), "uncertain")
        # Started again it knows the ref, and submits nothing more for it.
        restarted, _ = self.start()
        restarted.read(lambda f: restarted.answer(f, result={}))
        t, out = self.send(restarted)
        t.join(5)
        self.assertEqual(getattr(out.get("error"), "code", out), "uncertain")
        self.assertEqual(len(self.packets), 1)
        # Another computer has no such record: Feishu tells by the client id.
        with tempfile.TemporaryDirectory() as self.data:
            other, _ = self.start()
            other.read(lambda f: other.answer(f, result={}))
            for ref in ("r1", "r2"):
                t, out = self.send(other, ref)
                t.join(5)
                self.assertEqual(out.get("result"), {"message_id": "900"}, out)
        first, again, another = client_ids()
        self.assertEqual(first, again)
        self.assertNotEqual(first, another)

    def test_unanswered_notice_costs_no_more_than_the_limit(self):
        host, ext = self.start()
        host.read()
        t, out = self.send(host)
        t.join(5)
        self.assertEqual(out.get("result"), {"message_id": "900"}, out)
        self.assertLessEqual(out["took"], LIMIT)
        self.assertEqual([f["method"] for f in host.frames], ["channel.sending"])
        self.assertEqual(len(self.packets), 1)

    def test_older_host_without_the_method_sends_at_once(self):
        host, ext = self.start()
        host.read(lambda f: host.answer(f, error={"code": "unknown_method", "message": ""}))
        t, out = self.send(host)
        t.join(5)
        self.assertEqual(out.get("result"), {"message_id": "900"}, out)
        self.assertLess(out["took"], 0.5)
        self.assertEqual(len(self.packets), 1)

    def test_signing_out_or_switching_while_waiting_submits_nothing(self):
        for name, after in (("signed out", None), ("another account", self.client("13")),
                            ("same account, new session", self.client("12"))):
            with self.subTest(name):
                host, ext = self.start()

                def change(frame):
                    ext.backend.client = after
                    host.answer(frame, result={})

                host.read(change)
                ref = "ref " + name
                t, out = self.send(host, ref)
                t.join(5)
                self.assertEqual(getattr(out.get("error"), "code", out), "cannot_send")
                self.assertEqual(self.packets, [])
                self.assertEqual(ext.send_status({"ref": ref}), {"state": "not_found"})

    def test_bot_dm_text_shares_the_last_look_at_the_sign_in(self):
        _, ext = self.start()
        backend = ext.backend
        backend.client = self.client("12")

        def switch(cid):
            backend.client = self.client("13")

        with patch.object(backend, "_personal_account", return_value="12"), \
                patch.object(backend, "_record_own_cid", side_effect=switch):
            with self.assertRaises(lark.NotSent):
                backend.post_bot_dm_text("12", CHAT, "你好")
        self.assertEqual(self.packets, [])


if __name__ == "__main__":
    unittest.main()
