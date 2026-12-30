"""One JSON frame a line over stdin and stdout (extensions/README.md §3).

Either side may call the other and wait, or send an event. Calls from the
host run on a small pool so a slow send never holds up a ping.
"""
import itertools
import json
import sys
import threading
from concurrent.futures import Future, ThreadPoolExecutor
from concurrent.futures import TimeoutError as FutureTimeout
from contextlib import contextmanager

CALL_WAIT = 60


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
        self._wlock = threading.Lock()
        self._ids = itertools.count(1)
        self._waiting = {}
        self._wmu = threading.Lock()
        self._pool = ThreadPoolExecutor(max_workers=workers)
        # call_within hands its frame to this one thread. A blocked pipe write can
        # neither be given up on nor cut short without leaving half a frame in
        # front of the next one, so the caller stops waiting and the write goes on.
        self._writer = ThreadPoolExecutor(max_workers=1)
        self._serving = False
        self.closed = threading.Event()

    def _write(self, frame):
        line = json.dumps(frame, ensure_ascii=False, separators=(",", ":")).encode("utf-8") + b"\n"
        with self._wlock:
            self._wr.write(line)
            self._wr.flush()

    def notify(self, event, params):
        self._write({"event": event, "params": params})

    @contextmanager
    def _pending(self, method):
        """A frame id and the Future its answer lands in, forgotten on the way out."""
        fid = "p%d" % next(self._ids)
        fut = Future()
        with self._wmu:
            if self.closed.is_set():
                raise Error("closed", "the host went away")
            self._waiting[fid] = fut
        try:
            yield fid, fut
        except FutureTimeout:
            raise Error("timeout", "the host did not answer %s" % method)
        except OSError as e:
            # A broken/closed pipe while writing (host restart or self-update)
            # must look like the "closed" error serve() injects, so receive
            # paths persist the message instead of letting a raw OSError escape.
            raise Error("closed", "the host went away") from e
        finally:
            with self._wmu:
                self._waiting.pop(fid, None)

    def call(self, method, params, wait=CALL_WAIT):
        with self._pending(method) as (fid, fut):
            self._write({"id": fid, "method": method, "params": params})
            return fut.result(timeout=wait)

    def call_within(self, method, params, limit):
        """call(), giving up after limit seconds in all: queueing, writing and the answer."""
        if not self._serving:
            raise Error("not_ready", "nobody reads the answers yet")
        with self._pending(method) as (fid, fut):
            def write():
                try:
                    self._write({"id": fid, "method": method, "params": params})
                except OSError:
                    with self._wmu:
                        if not fut.done():
                            fut.set_exception(Error("closed", "the host went away"))

            written = self._writer.submit(write)
            try:
                return fut.result(timeout=limit)
            finally:
                written.cancel()  # still queued behind a stuck write: nobody needs it any more

    def serve(self):
        """Reads frames until stdin closes."""
        self._serving = True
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
                    if fut is None:
                        continue
                    err = frame.get("error")
                    if err:
                        fut.set_exception(Error(err.get("code", ""), err.get("message", "")))
                    else:
                        fut.set_result(frame.get("result"))
        finally:
            self.closed.set()
            with self._wmu:
                for fut in self._waiting.values():
                    if not fut.done():
                        fut.set_exception(Error("closed", "the host went away"))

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
                self._write(out)
            except OSError:
                pass
