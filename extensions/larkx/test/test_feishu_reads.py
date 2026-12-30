"""Reads of one chat share connections; sends never do, and the sign-in's cookies stay as they were."""
import socket
import sys
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

try:
    import requests
except ImportError:
    raise unittest.SkipTest("requests is not installed")

import feishu_reads  # noqa: E402

READ, SEND = "43", "5"


class Gateway(ThreadingHTTPServer):
    """Counts connections and requests, and can hang up on the next request."""

    daemon_threads = True

    def __init__(self):
        self.connections, self.requests, self.cookies, self.hang_up = 0, [], [], 0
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
        feishu_reads.forget()
        self.addCleanup(feishu_reads.forget)
        # A proxy set on this computer does not reach this one.
        environ = patch.dict("os.environ", {"NO_PROXY": "127.0.0.1"})
        environ.start()
        self.addCleanup(environ.stop)

    def post(self, command, cookies=None):
        import lark
        return lark.gateway_post("http://127.0.0.1:%d/im/gateway/" % self.gateway.server_port,
                                 headers={"x-command": command}, cookies=cookies or {"session": "mine"}, data=b"x", timeout=5)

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
            threads = [threading.Thread(target=self.post, args=(READ,)) for _ in range(3)]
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

    def test_a_timeout_is_not_tried_again(self):
        self.post(READ)
        with patch.object(requests.Session, "post", side_effect=requests.ReadTimeout) as post:
            with self.assertRaises(requests.ReadTimeout):
                self.post(READ)
        self.assertEqual(post.call_count, 1)

    def test_a_connection_that_rested_too_long_or_belongs_to_another_sign_in_is_not_used(self):
        self.post(READ)
        with patch.object(feishu_reads, "IDLE_MOST", 0):
            self.post(READ)
        self.assertEqual(self.gateway.connections, 2)
        feishu_reads.forget()
        self.post(READ)
        self.assertEqual(self.gateway.connections, 3)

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
