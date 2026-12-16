"""Peer.call error mapping at the host pipe boundary."""
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import threading
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

from peer import Error, Peer


class BrokenWriter:
    """A stdout buffer whose write fails like a pipe whose host end is gone."""

    def __init__(self, exc):
        self.exc = exc

    def write(self, data):
        raise self.exc

    def flush(self):
        raise self.exc


class PeerCallErrorMapping(unittest.TestCase):
    def make_peer(self, wr):
        peer = Peer(handle=lambda method, params: {}, wr=wr)
        self.addCleanup(peer._pool.shutdown, False)
        return peer

    def test_broken_pipe_write_becomes_closed_error(self):
        peer = self.make_peer(BrokenWriter(BrokenPipeError(32, "Broken pipe")))
        with self.assertRaises(Error) as caught:
            peer.call("channel.receive", {"message": {"id": "m1"}})
        self.assertEqual(caught.exception.code, "closed")
        self.assertEqual(caught.exception.message, "the host went away")
        self.assertIsInstance(caught.exception.__cause__, BrokenPipeError)

    def test_other_oserror_write_becomes_closed_error(self):
        peer = self.make_peer(BrokenWriter(OSError("write failed")))
        with self.assertRaises(Error) as caught:
            peer.call("channel.receive", {"message": {"id": "m2"}})
        self.assertEqual(caught.exception.code, "closed")
        self.assertEqual(caught.exception.message, "the host went away")
        self.assertIsInstance(caught.exception.__cause__, OSError)

    def test_unanswered_call_still_times_out_as_timeout(self):
        # concurrent.futures.TimeoutError is an OSError subclass on Python 3.11+,
        # so the FutureTimeout handler must stay ahead of the OSError mapping.
        peer = self.make_peer(io.BytesIO())
        with self.assertRaises(Error) as caught:
            peer.call("ping", {}, wait=0.05)
        self.assertEqual(caught.exception.code, "timeout")
        self.assertIn("ping", caught.exception.message)

    def test_ping_answers_while_worker_pool_is_saturated(self):
        rd_fd, wr_in_fd = os.pipe()
        rd_out_fd, wr_out_fd = os.pipe()
        rd = os.fdopen(rd_fd, "rb")
        wr_in = os.fdopen(wr_in_fd, "wb")
        rd_out = os.fdopen(rd_out_fd, "rb")
        wr_out = os.fdopen(wr_out_fd, "wb")
        self.addCleanup(rd.close)
        self.addCleanup(wr_in.close)
        self.addCleanup(rd_out.close)
        self.addCleanup(wr_out.close)

        started = threading.Barrier(3)
        release = threading.Event()

        def handle(method, params):
            if method == "slow":
                started.wait(timeout=5)
                release.wait(timeout=5)
                return {"ok": True}
            if method == "ping":
                return {}
            return {}

        p = Peer(handle=handle, rd=rd, wr=wr_out, workers=2)
        self.addCleanup(p._pool.shutdown, False)
        t = threading.Thread(target=p.serve, daemon=True)
        t.start()

        for i in range(2):
            wr_in.write((json.dumps({"id": f"s{i}", "method": "slow", "params": {}}) + "\n").encode())
        wr_in.flush()
        started.wait(timeout=5)

        wr_in.write((json.dumps({"id": "$1", "method": "ping", "params": {}}) + "\n").encode())
        wr_in.flush()

        # Ping must answer promptly even though all 2 RPC workers are blocked.
        got = {}
        answered = threading.Event()

        def read_one():
            line = rd_out.readline()
            if line:
                got["frame"] = json.loads(line)
            answered.set()

        reader = threading.Thread(target=read_one, daemon=True)
        reader.start()
        self.assertTrue(answered.wait(timeout=2), "ping starved while worker pool was saturated")
        self.assertEqual(got.get("frame"), {"id": "$1", "result": {}})

        release.set()
        wr_in.close()
        t.join(timeout=5)

    def test_main_isolates_protocol_stdout_from_fd1(self):
        adapter_dir = str(Path(__file__).resolve().parents[1] / "pkg" / "adapter")
        script = (
            "import json, os, sys; "
            f"sys.path.insert(0, {adapter_dir!r}); "
            "import main; "
            "out = main._isolate_protocol_stdout(); "
            "print('python stdout noise'); "
            "os.write(1, b'raw fd1 noise\\n'); "
            "out.write((json.dumps({'id': '$1', 'result': {}}) + '\\n').encode()); "
            "out.flush(); "
            "out.close()"
        )
        proc = subprocess.run(
            [sys.executable, "-c", script],
            capture_output=True,
            text=True,
            timeout=10,
            check=True,
        )
        self.assertEqual(proc.stdout.strip(), '{"id": "$1", "result": {}}')
        self.assertIn("python stdout noise", proc.stderr)
        self.assertIn("raw fd1 noise", proc.stderr)


if __name__ == "__main__":
    unittest.main()
