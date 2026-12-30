"""Two readers of one chat share the read in flight instead of one getting an empty window."""
import sys
import threading
import types
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import history
from peer import Error


class ConcurrentReadTest(unittest.TestCase):
    def setUp(self):
        self.history = history.History(types.SimpleNamespace(), types.SimpleNamespace())
        self.history.adapter.history = self.history
        self.history._shown = lambda chat, window, **_: [entry for _, entry in window]
        self.started, self.release = threading.Event(), threading.Event()
        self.reads = 0

    def read(self, chat, *, locale=""):
        self.reads += 1
        self.started.set()
        self.release.wait(5)
        if self.failure:
            raise self.failure
        return [(None, {"id": "1"})], False, {"next": "m:1"}

    def run_pair(self, failure=None):
        self.failure = failure
        self.history._read = self.read
        results = [None, None]

        def page(i):
            try:
                results[i] = self.history.page("31")
            except Exception as exc:
                results[i] = exc

        first = threading.Thread(target=page, args=(0,))
        first.start()
        self.assertTrue(self.started.wait(5))
        second = threading.Thread(target=page, args=(1,))
        second.start()
        second.join(0.1)
        self.assertTrue(second.is_alive(), "the second reader must wait, not answer empty")
        self.release.set()
        first.join(5)
        second.join(5)
        return results

    def test_second_reader_gets_the_same_window(self):
        first, second = self.run_pair()
        self.assertEqual(first, ([{"id": "1"}], {"next": "m:1"}, False))
        self.assertEqual(second, first)
        self.assertEqual(self.reads, 1)
        self.assertFalse(self.history.active)

    def test_second_reader_sees_the_failure(self):
        failure = Error("internal", "gateway")
        self.assertEqual(self.run_pair(failure), [failure, failure])
        self.assertFalse(self.history.active)

    def test_second_reader_gives_up_with_a_timeout(self):
        self.history.active[("31", "")] = history.Future()
        with patch.object(history, "ACTIVE_READ_WAIT", 0.01), self.assertRaises(Error) as caught:
            self.history.page("31")
        self.assertEqual(caught.exception.code, "timeout")


if __name__ == "__main__":
    unittest.main()
