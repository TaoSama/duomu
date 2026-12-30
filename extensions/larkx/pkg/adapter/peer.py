"""One JSON frame a line over stdin and stdout (extensions/README.md §3).

Either side may call the other and wait, or send an event. Calls from the
host run on a small pool so a slow send never holds up a ping. Everything
written goes through one bounded queue and one thread, so a host that stops
reading blocks neither the reader nor a send.
"""
import itertools
import json
import os
import select
import sys
import threading
import time
from collections import deque
from concurrent.futures import Future, ThreadPoolExecutor
from concurrent.futures import TimeoutError as FutureTimeout

CALL_WAIT = 60
QUEUE_MOST = 256  # frames waiting for the host to read
FLUSH_WAIT = 1.0  # what closing gives the frames still queued; the host kills after 5
STOP_POLL = 0.1  # how often a write the host does not take looks for a close


class Error(Exception):
    """An answer that failed: code for programs, message for people."""

    def __init__(self, code, message):
        super().__init__(message)
        self.code = code
        self.message = message


class Peer:
    def __init__(self, handle, rd=None, wr=None, workers=8):
        self._handle = handle
        self._rd = rd or sys.stdin.buffer
        self._wr = wr or sys.stdout.buffer
        self._ids = itertools.count(1)
        self._waiting = {}
        self._wmu = threading.Lock()
        self._pool = ThreadPoolExecutor(max_workers=workers)
        self._out = deque()  # (line, the call's Future or None)
        self._out_cond = threading.Condition()
        self._writer = None
        self._writing = self._stopped = False
        self.serving = False
        self.closed = threading.Event()

    def _put(self, frame, fut=None, wait=None):
        """Queues a frame, waiting at most wait seconds for room; False when there is none."""
        line = json.dumps(frame, ensure_ascii=False, separators=(",", ":")).encode("utf-8") + b"\n"
        with self._out_cond:
            if not self._out_cond.wait_for(lambda: self._stopped or len(self._out) < QUEUE_MOST, wait):
                return False
            if self._stopped:
                raise Error("closed", "the host went away")
            if self._writer is None:
                self._writer = threading.Thread(target=self._write_out, name="larkx-writer", daemon=True)
                self._writer.start()
            self._out.append((line, fut))
            self._out_cond.notify_all()
        return True

    def _write_out(self):
        while True:
            with self._out_cond:
                self._writing = False
                self._out_cond.notify_all()
                self._out_cond.wait_for(lambda: self._stopped or self._out)
                if self._stopped:
                    return
                line, fut = self._out.popleft()
                self._writing = True
            try:
                self._write(line)
            except (OSError, ValueError) as e:  # ValueError: the stream is closed on this side
                # A broken/closed pipe (host restart or self-update) must look
                # like the "closed" error serve() injects, so receive paths
                # persist the message.
                err = Error("closed", "the host went away")
                err.__cause__ = e
                self._settle(fut, error=err)

    def _write(self, line):
        try:
            fd = self._wr.fileno()
        except (AttributeError, OSError):  # an in-memory stream
            self._wr.write(line)
            self._wr.flush()
            return
        # A pipe reported writable takes PIPE_BUF bytes without blocking, so a
        # host that stops reading never traps this thread in write().
        rest = memoryview(line)
        while rest and not self._stopped:
            if select.select([], [fd], [], STOP_POLL)[1]:
                rest = rest[os.write(fd, rest[:select.PIPE_BUF]):]

    def close(self):
        """Gives queued frames a moment to leave, then stops the writer even mid-frame."""
        with self._out_cond:
            self._out_cond.wait_for(lambda: not self._out and not self._writing, FLUSH_WAIT)
            self._stopped = True
            self._out_cond.notify_all()
            writer = self._writer
        if writer is not None:
            writer.join()

    def _settle(self, fut, result=None, error=None):
        with self._wmu:
            if fut is None or fut.done():
                return
            if error is not None:
                fut.set_exception(error)
            else:
                fut.set_result(result)

    def notify(self, event, params):
        try:
            self._put({"event": event, "params": params})
        except Error:
            pass  # nobody left to tell

    def call(self, method, params, wait=CALL_WAIT):
        """Asks the host; wait covers queueing, writing and the answer together."""
        deadline = time.monotonic() + wait
        fid = "p%d" % next(self._ids)
        fut = Future()
        with self._wmu:
            if self.closed.is_set():
                raise Error("closed", "the host went away")
            self._waiting[fid] = fut
        try:
            if not self._put({"id": fid, "method": method, "params": params}, fut, wait):
                raise FutureTimeout
            return fut.result(timeout=max(0, deadline - time.monotonic()))
        except FutureTimeout:
            raise Error("timeout", "the host did not answer %s" % method)
        finally:
            with self._wmu:
                self._waiting.pop(fid, None)

    def serve(self):
        """Reads frames until stdin closes."""
        self.serving = True
        try:
            for line in self._rd:
                line = line.strip()
                if not line:
                    continue
                try:
                    frame = json.loads(line)
                except ValueError:
                    sys.stderr.write("larkx: a frame that is not JSON\n")
                    continue
                method = frame.get("method")
                if method == "ping":
                    self._answer(frame)
                elif method:
                    self._pool.submit(self._answer, frame)
                elif frame.get("id"):
                    with self._wmu:
                        fut = self._waiting.get(frame["id"])
                    err = frame.get("error")
                    if err:
                        self._settle(fut, error=Error(err.get("code", ""), err.get("message", "")))
                    else:
                        self._settle(fut, frame.get("result"))
        finally:
            self.closed.set()
            with self._wmu:
                for fut in self._waiting.values():
                    if not fut.done():
                        fut.set_exception(Error("closed", "the host went away"))
            self.close()

    def _answer(self, frame):
        fid = frame.get("id")
        try:
            result = self._handle(frame["method"], frame.get("params") or {})
            out = {"id": fid, "result": result if result is not None else {}}
        except Error as e:
            out = {"id": fid, "error": {"code": e.code, "message": e.message}}
        except Exception as e:  # anything else is a bug here, said as such
            out = {"id": fid, "error": {"code": "internal", "message": "%s: %s" % (type(e).__name__, e)}}
        if fid:
            try:
                # The reader itself answers pings: with no room left it moves on.
                self._put(out, wait=0 if frame["method"] == "ping" else None)
            except Error:
                pass
