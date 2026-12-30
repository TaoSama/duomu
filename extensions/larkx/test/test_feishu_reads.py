"""Reads of one chat share connections; sends never do, and the sign-in's cookies stay as they were."""
import socket
import sys
import threading
import time
import unittest
from contextvars import copy_context
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

try:
    import requests
except ImportError:
    raise unittest.SkipTest("requests is not installed")

import feishu_reads  # noqa: E402
import read_ahead  # noqa: E402

READ, SEND = "43", "5"


class Gateway(ThreadingHTTPServer):
    """Counts connections and requests, and can hang up on the next request."""

    daemon_threads = True

    def __init__(self):
        self.connections, self.requests, self.cookies, self.hang_up = 0, [], [], 0
        self.before = lambda handler: False  # may answer instead
        super().__init__(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.serve_forever, daemon=True).start()

    def process_request(self, request, address):
        self.connections += 1
        super().process_request(request, address)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        self.rfile.read(int(self.headers["Content-Length"]))
        self.server.requests.append(self.headers["x-command"])
        self.server.cookies.append(self.headers["Cookie"])
        if self.server.before(self):
            self.close_connection = True
            return
        if self.server.hang_up:
            self.server.hang_up -= 1
            self.close_connection = True
            self.connection.shutdown(socket.SHUT_RDWR)
            return
        self.send_response(200)
        self.send_header("Set-Cookie", "session=from-feishu; Path=/")
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"ok")

    def log_message(self, *args):
        pass


class ReadsTest(unittest.TestCase):
    def setUp(self):
        self.gateway = Gateway()
        self.addCleanup(self.gateway.server_close)
        self.addCleanup(self.gateway.shutdown)
        read = read_ahead.one_read()
        read.__enter__()
        self.addCleanup(read.__exit__, None, None, None)
        # A proxy set on this computer does not reach this one.
        environ = patch.dict("os.environ", {"NO_PROXY": "127.0.0.1"})
        environ.start()
        self.addCleanup(environ.stop)

    def post(self, command, cookies=None, timeout=5):
        import lark
        return lark.gateway_post("http://127.0.0.1:%d/im/gateway/" % self.gateway.server_port,
                                 headers={"x-command": command}, cookies=cookies or {"session": "mine"}, data=b"x", timeout=timeout)

    def test_reads_share_a_connection_and_sends_open_their_own(self):
        for _ in range(5):
            self.assertEqual(self.post(READ).content, b"ok")
        self.assertEqual(self.gateway.connections, 1)
        self.post(SEND)
        self.post(SEND)
        self.assertEqual(self.gateway.connections, 3)

    def test_cookies_are_the_sign_ins_own_every_time(self):
        mine = {"session": "mine"}
        self.post(READ, mine)
        self.post(READ, mine)
        self.post(READ, {"session": "another account"})
        self.assertEqual(self.gateway.cookies, ["session=mine", "session=mine", "session=another account"])
        self.assertEqual(mine, {"session": "mine"})
        self.assertEqual(self.gateway.connections, 1)

    def test_reads_at_the_same_time_never_share_one(self):
        gate = threading.Barrier(3)
        original = Handler.do_POST

        def together(handler):
            gate.wait(5)
            original(handler)
        with patch.object(Handler, "do_POST", together):
            threads = [threading.Thread(target=copy_context().run, args=(self.post, READ)) for _ in range(3)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(5)
        self.assertEqual((self.gateway.connections, len(self.gateway.requests)), (3, 3))

    def test_a_read_on_a_connection_that_was_closed_is_made_again_once_on_a_new_one(self):
        self.post(READ)
        self.gateway.hang_up = 1
        self.assertEqual(self.post(READ).content, b"ok")
        self.assertEqual((self.gateway.connections, len(self.gateway.requests)), (2, 3))
        self.gateway.hang_up = 2
        with self.assertRaises(requests.ConnectionError):
            self.post(READ)
        self.assertEqual(len(self.gateway.requests), 5, "the new connection is not tried again")

    def test_a_send_is_never_made_again(self):
        self.post(READ)
        self.gateway.hang_up = 1
        with self.assertRaises(requests.ConnectionError):
            self.post(SEND)
        self.assertEqual(self.gateway.requests, [READ, SEND])

    def cut_short(self, handler, wait=0):
        """The headers and a first byte, then nothing for a while, then the end."""
        handler.send_response(200)
        handler.send_header("Content-Length", "2")
        handler.end_headers()
        handler.wfile.write(b"o")
        time.sleep(wait)
        handler.connection.shutdown(socket.SHUT_RDWR)
        return True

    def test_what_began_to_answer_is_not_asked_again(self):
        for wait in (0, 0.5):  # cut off, and stalled until the timeout
            with self.subTest(wait=wait):
                self.gateway.before = lambda handler: False
                self.post(READ)
                before = len(self.gateway.requests)
                self.gateway.before = lambda handler: self.cut_short(handler, wait)
                started = time.monotonic()
                with self.assertRaises(requests.RequestException):
                    self.post(READ, timeout=0.2)
                self.assertLess(time.monotonic() - started, 0.35)
                time.sleep(wait)
                self.assertEqual(len(self.gateway.requests), before + 1)

    def test_a_limit_met_on_the_way_leaves_one_at_a_time(self):
        lock, now, most = threading.Lock(), [0], [0]

        def ask():
            with read_ahead.asking():
                with lock:
                    now[0] += 1
                    most[0] = max(most[0], now[0])
                time.sleep(0.05)
                with lock:
                    now[0] -= 1

        def five():
            most[0] = 0
            threads = [threading.Thread(target=copy_context().run, args=(ask,)) for _ in range(5)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join(5)
            return most[0]
        with patch.object(read_ahead, "_limited_until", 0):
            self.assertEqual(five(), 3)
            read_ahead.note_status(429)
            self.assertEqual(five(), 1)

    def test_both_tries_share_one_deadline(self):
        self.post(READ)

        def slow(handler):
            time.sleep(0.3)
            if len(self.gateway.requests) == 2:
                handler.connection.shutdown(socket.SHUT_RDWR)
                return True
            time.sleep(0.5)
            return False
        self.gateway.before = slow
        started = time.monotonic()
        with self.assertRaises(requests.RequestException):
            self.post(READ, timeout=0.5)
        self.assertLess(time.monotonic() - started, 0.65)
        self.assertEqual(len(self.gateway.requests), 3)

    def test_connections_end_with_their_read(self):
        def another():
            with read_ahead.one_read():
                self.post(READ)
                self.post(READ)
        for _ in range(2):
            thread = threading.Thread(target=another)  # not within the read of this test
            thread.start()
            thread.join(5)
        self.assertEqual((self.gateway.connections, len(self.gateway.requests)), (2, 4))

    def test_a_read_of_the_sign_in_before_is_not_made_again_nor_leaves_its_connection(self):
        import peer
        for hang_up in (True, False):
            with self.subTest(hang_up=hang_up):
                self.gateway.before = lambda handler: False
                done = []

                def reading():
                    with read_ahead.one_read():
                        self.post(READ, {"session": "a"})
                        arrived, go = threading.Event(), threading.Event()

                        def held(handler):
                            arrived.set()
                            go.wait(5)
                            if hang_up:
                                handler.connection.shutdown(socket.SHUT_RDWR)
                            return hang_up
                        self.gateway.before = held

                        def switch():
                            arrived.wait(5)
                            read_ahead.signed_in_anew()
                            go.set()
                        threading.Thread(target=switch).start()
                        before = len(self.gateway.requests)
                        try:
                            self.post(READ, {"session": "a"})
                        except peer.Error as e:
                            done.append(e.code)
                        done.append(len(self.gateway.requests) - before)
                        done.append(len(read_ahead.current().idle))
                thread = threading.Thread(target=reading)
                thread.start()
                thread.join(5)
                self.assertEqual(done, ["not_signed_in", 1, 0] if hang_up else [1, 0])

    def test_no_command_that_changes_something_is_among_the_reads(self):
        import os
        import tempfile
        upstream = os.environ.get("LARKX_UPSTREAM")
        if not upstream:
            self.skipTest("LARKX_UPSTREAM not set")
        import lark
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        U = lark.load_upstream(upstream, work.name, "feishu")
        names = {str(U.gateway.resolve_cmd(name)[0]) for name in (
            "chats.PullChatsByIdsRequest", "chats.PullChatChattersRequest", "chats.PullChatChattersByIDsRequest",
            "messages.PullMessagesByPositionsRequest", "messages.PullMessagesByIdsRequest",
            "messages.PullMessageReadStateRequest", "thread.PullThreadsByIDsRequest",
            "thread.PullThreadsByPositionsRequest", "reactions.PullReactionsRequest",
            "reactions.PullEmojiResourcesV2Request", "reactions.PullUserMRUReactionsRequest")}
        self.assertEqual(feishu_reads.READ_COMMANDS, names)


if __name__ == "__main__":
    unittest.main()
