"""Temporary document pull failures recover through the connector's normal poll, without a reconnect."""
import tempfile
import threading
import types
import unittest
from unittest.mock import patch

import requests

from test_doc_inbox import ACCOUNT, MID, OTHER, MockFeed, U, doc_inbox, main

NOTICES = {"doc:" + MID, "doc:" + OTHER}


def http_error(status, retry_after=""):
    response = requests.Response()
    response.status_code = status
    if retry_after:
        response.headers["Retry-After"] = retry_after
    return requests.HTTPError(response=response)


class DocumentFeedRetryTest(unittest.TestCase):
    def setUp(self):
        data = tempfile.TemporaryDirectory()
        self.addCleanup(data.cleanup)
        self.ext = main.Extension()
        self.ext.data, self.ext.link = data.name, "up"
        self.backend = self.ext.backend = MockFeed()
        self.inbox = self.ext.documents = doc_inbox.DocumentInbox(self.ext, {})
        self.calls, self.delivered = [], []

        def call(method, params):
            self.calls.append(method)
            self.delivered.append(params["message"])

        self.ext.peer = types.SimpleNamespace(call=call, notify=lambda *args: None, closed=threading.Event())
        self.failure = None
        self.pulls = []  # the time of every feed page request
        post = self.backend.client._gateway_post

        def gateway(packet):
            if packet.cmd == 1000:
                self.pulls.append(self.now)
                if isinstance(self.failure, Exception):
                    raise self.failure
                if self.failure:
                    return U.P.Packet(status=self.failure).SerializeToString()
            return post(packet)

        self.gateway = self.backend.client._gateway_post = gateway
        self.now = 100.0
        clock = patch.object(doc_inbox.time, "monotonic", side_effect=lambda: self.now)
        clock.start()
        self.addCleanup(clock.stop)

    def connect(self):
        self.inbox.reconcile(self.backend, self.ext.stop)

    def poll(self, seconds, step=5):
        """Polls the connector status for a while; returns the times a scan began."""
        start = len(self.pulls)
        for _ in range(int(seconds / step)):
            self.now += step
            real, workers = threading.Thread, []

            def track(*args, **kwargs):
                workers.append(real(*args, **kwargs))
                return workers[-1]

            with patch.object(doc_inbox.threading, "Thread", side_effect=track):
                self.ext.handle("connector.status", {})
            for worker in workers:
                worker.join(5)
                self.assertFalse(worker.is_alive())
            self.assertLessEqual(len(workers), 1)
        return sorted(set(self.pulls[start:]))

    def test_temporary_first_page_failure_recovers_without_reconnect(self):
        for failure in (requests.ConnectionError(), requests.Timeout(), http_error(503), http_error(429), 429, 503):
            with self.subTest(failure=repr(failure)):
                self.inbox.checkpoints.clear()
                self.delivered.clear()
                self.backend.unread = [OTHER]
                self.failure = failure
                self.connect()
                self.assertEqual(self.delivered, [])
                self.failure = None
                self.poll(30)
                self.assertEqual({event["id"]: event["doc"]["notice"]["unread"] for event in self.delivered},
                                 {"doc:" + MID: False, "doc:" + OTHER: True})
                self.assertFalse(any("live" in event["doc"] for event in self.delivered),
                                 "a recovered notice must not count as a live one")
                self.assertEqual(self.poll(3600, 30), [], "nothing is left to retry")
        self.assertEqual(set(self.calls), {"channel.receive"}, "recovery only hands notices over")
        self.assertNotIn("docs.PutReadDocMessagesRequest", [method for method, _ in self.backend.calls])

    def test_repeated_failures_back_off_to_the_slow_interval(self):
        self.failure = requests.ConnectionError()
        self.connect()
        times = [100.0] + self.poll(3 * 3600)
        gaps = [b - a for a, b in zip(times, times[1:])]
        self.assertEqual(gaps, sorted(gaps))
        self.assertEqual(gaps[:3], [10, 20, 40])
        self.assertEqual(gaps[-1], doc_inbox.RECONCILE_SLOW_INTERVAL)

    def test_rate_limit_wait_is_honoured_even_across_a_reconnect(self):
        self.failure = http_error(429, "600")
        self.connect()
        self.assertEqual(len(self.pulls), 1, "the other stream must not be pulled while rate limited")
        self.failure = None
        self.assertEqual(self.poll(300), [])
        self.connect()
        self.assertEqual(self.poll(295), [])
        self.assertEqual(self.poll(10), [700.0])
        self.assertEqual({event["id"] for event in self.delivered}, NOTICES)

    def test_reconnect_starts_the_backoff_over(self):
        self.failure = requests.ConnectionError()
        self.connect()
        self.poll(2000)
        self.connect()
        reconnected = self.now
        self.assertEqual([at - reconnected for at in self.poll(75)], [10, 30, 70])

    def test_reconnect_during_a_rate_limit_drops_only_our_own_longer_backoff(self):
        self.failure = requests.ConnectionError()
        self.connect()
        self.poll(2000)
        self.failure = http_error(429, "60")
        while not self.inbox._rate_limited_until > self.now:
            self.poll(5)
        limited = self.now
        self.failure = None
        self.connect()
        self.assertEqual(self.poll(55), [])
        self.assertEqual(self.poll(10), [limited + 60])

    def test_one_forbidden_document_does_not_stop_the_scan(self):
        api = self.backend.api

        def page(method, params):
            reply = api(method, params)
            if method == "feed.PullFeedCardsRequest":
                # Listed first and lacking its messages, so it has to be fetched on its own.
                reply["docFeeds"] = {"1001": {"id": "1001", "token": "forbidden_doc", "type": 8,
                                              "docMessageIds": ["7000000000000000099"]}, **reply["docFeeds"]}
            return reply

        for refusal in (403, http_error(403)):
            with self.subTest(refusal=repr(refusal)):
                self.inbox.checkpoints.clear()
                self.delivered.clear()

                def post(packet):
                    if packet.cmd == 14005 and "1001" in U.L.docs.PullDocFeedsByIdsRequest.FromString(
                            packet.payload).docFeedIds:
                        if isinstance(refusal, Exception):
                            raise refusal
                        return U.P.Packet(status=refusal).SerializeToString()
                    return self.gateway(packet)

                self.backend.client._gateway_post = post
                with patch.object(self.backend, "api", side_effect=page):
                    self.connect()
                self.assertEqual({event["id"] for event in self.delivered}, NOTICES)
                self.assertTrue(self.inbox.checkpoints[ACCOUNT + ":inbox"]["complete"])
                self.assertTrue(self.inbox.checkpoints[ACCOUNT + ":done"]["complete"])
                self.assertEqual(self.poll(3600, 30), [], "a forbidden document is not worth retrying")

    def test_failed_later_page_resumes_from_its_cursor(self):
        key, saved = ACCOUNT + ":inbox", {"cursor": "7000000000000000020", "remaining": 3}
        for failure, pulls in ((requests.Timeout(), 2), (429, 1), (http_error(408), 2),
                               (http_error(502), 2), (http_error(503), 2), (408, 2), (502, 2), (503, 2)):
            with self.subTest(failure=repr(failure)):
                self.inbox.checkpoints[key] = dict(saved)
                self.failure = failure
                self.pulls.clear()
                self.connect()
                self.assertEqual(self.inbox.checkpoints[key], saved)
                self.assertEqual(len(self.pulls), pulls, "the failed page must not restart from the top")

    def test_last_page_temporary_failure_backs_off_and_resumes_from_saved_cursor(self):
        key, old_cursor = ACCOUNT + ":inbox", "7000000000000000020"
        old_mid, head_mid = "7000000000000000011", "7000000000000000015"
        base_api = self.backend.api

        def page_api(method, params):
            if method == "feed.PullFeedCardsRequest" and params.get("type") == 1:
                self.backend.calls.append((method, dict(params)))
                cursor = params.get("cursor") or ""
                if cursor == old_cursor:
                    feed = {"id": "1002", "token": "example_doc", "type": 8, "title": "示例文档",
                            "unreadMessageIds": [old_mid], "lastMessageId": old_mid}
                    msg = {"type": 2, "id": old_mid, "docFeedId": "1002", "content": "旧页评论",
                           "fromId": "1009", "isAtMe": True}
                    return {"docFeeds": {"1002": feed}, "docMessages": {old_mid: msg},
                            "nextCursor": 0, "userId": "1001"}
                feed = {"id": "1002", "token": "example_doc", "type": 8, "title": "示例文档",
                        "unreadMessageIds": [head_mid], "lastMessageId": head_mid}
                msg = {"type": 2, "id": head_mid, "docFeedId": "1002", "content": "首页评论",
                       "fromId": "1009", "isAtMe": True}
                return {"docFeeds": {"1002": feed}, "docMessages": {head_mid: msg},
                        "nextCursor": 7000000000000000021, "userId": "1001"}
            return base_api(method, params)

        post = self.gateway

        for failure in (http_error(408), http_error(502), http_error(503), 408, 502, 503):
            with self.subTest(failure=repr(failure)):
                saved = {"cursor": old_cursor, "remaining": 1}
                self.inbox.clear_web_session()
                self.inbox.checkpoints = {key: dict(saved), ACCOUNT + ":done": {"cursor": "", "remaining": 0, "complete": True}}
                self.delivered.clear()
                self.pulls.clear()
                seen_cursors = []
                fail_once = [failure]

                def paged_gateway(packet):
                    if packet.cmd == 1000:
                        req = U.L.feed.PullFeedCardsRequest.FromString(packet.payload)
                        if req.type == 1:
                            cursor = str(req.cursor or "")
                            seen_cursors.append(cursor)
                            if cursor == old_cursor and fail_once[0] is not None:
                                err = fail_once[0]
                                fail_once[0] = None
                                self.pulls.append(self.now)
                                if isinstance(err, Exception):
                                    raise err
                                return U.P.Packet(status=err).SerializeToString()
                    return post(packet)

                self.backend.client._gateway_post = paged_gateway
                with patch.object(self.backend, "api", side_effect=page_api):
                    self.connect()
                    self.assertEqual(seen_cursors, [old_cursor],
                                     "temporary failure must not restart from the first page")
                    self.assertEqual(self.inbox.checkpoints[key], saved)
                    self.assertTrue(self.inbox.needs_reconcile)
                    self.assertNotIn("doc:" + head_mid, {e["id"] for e in self.delivered})
                    self.poll(30)
                self.assertEqual(seen_cursors, [old_cursor, old_cursor])
                self.assertIn("doc:" + old_mid, {e["id"] for e in self.delivered})
                self.assertNotIn("doc:" + head_mid, {e["id"] for e in self.delivered})
                self.assertTrue(self.inbox.checkpoints[key]["complete"])
                self.assertEqual(self.inbox.checkpoints[key]["cursor"], "")
                self.assertEqual(self.poll(3600, 30), [], "nothing is left to retry")
        self.backend.client._gateway_post = post

    def test_later_page_denied_does_not_restart_and_expired_cursor_still_restarts(self):
        key, old_cursor = ACCOUNT + ":inbox", "7000000000000000020"
        post = self.gateway

        for failure in (401, 403, http_error(401), http_error(403)):
            with self.subTest(denied=repr(failure)):
                saved = {"cursor": old_cursor, "remaining": 1}
                self.inbox.clear_web_session()
                self.inbox.checkpoints = {key: dict(saved)}
                seen_cursors = []

                def denied_gateway(packet):
                    if packet.cmd == 1000:
                        req = U.L.feed.PullFeedCardsRequest.FromString(packet.payload)
                        if req.type == 1:
                            cursor = str(req.cursor or "")
                            seen_cursors.append(cursor)
                            if cursor == old_cursor:
                                self.pulls.append(self.now)
                                if isinstance(failure, Exception):
                                    raise failure
                                return U.P.Packet(status=failure).SerializeToString()
                    return post(packet)

                self.backend.client._gateway_post = denied_gateway
                self.connect()
                self.assertEqual(seen_cursors, [old_cursor])
                self.assertEqual(self.inbox.checkpoints[key], saved)
                self.assertFalse(self.inbox.needs_reconcile)
                self.assertEqual(self.poll(3600, 30), [])

        for failure in (400, http_error(400), 422, http_error(422)):
            with self.subTest(expired=repr(failure)):
                saved = {"cursor": old_cursor, "remaining": 2}
                self.inbox.clear_web_session()
                self.inbox.checkpoints = {key: dict(saved)}
                self.delivered.clear()
                seen_cursors = []

                def expired_gateway(packet):
                    if packet.cmd == 1000:
                        req = U.L.feed.PullFeedCardsRequest.FromString(packet.payload)
                        if req.type == 1:
                            cursor = str(req.cursor or "")
                            seen_cursors.append(cursor)
                            if cursor == old_cursor:
                                self.pulls.append(self.now)
                                if isinstance(failure, Exception):
                                    raise failure
                                return U.P.Packet(status=failure).SerializeToString()
                    return post(packet)

                self.backend.client._gateway_post = expired_gateway
                self.connect()
                self.assertEqual(seen_cursors[:2], [old_cursor, ""],
                                 "genuinely rejected cursor must restart from the first page")
                self.assertEqual({e["id"] for e in self.delivered}, NOTICES)
                self.assertTrue(self.inbox.checkpoints[key]["complete"])
        self.backend.client._gateway_post = post

    def test_denied_sign_in_is_not_retried(self):
        for failure in (401, 403, http_error(401), http_error(403)):
            with self.subTest(failure=repr(failure)):
                self.failure = failure
                self.connect()
                self.assertEqual(self.poll(3600, 30), [])
        self.failure = 503
        self.connect()
        self.failure = 401
        self.assertEqual(len(self.poll(3600, 30)), 1, "a pending retry ends once the sign-in is refused")

    def test_disconnect_logout_and_account_switch_cancel_the_retry(self):
        def disconnect():
            self.ext.link = "down"

        def stop():
            self.ext.stop.set()

        def switch():
            self.backend.personal_account = lambda: "feishu:2002"

        for cancel in (disconnect, self.inbox.clear_web_session, switch, stop):
            with self.subTest(cancel=cancel.__name__):
                self.ext.link, self.failure = "up", requests.ConnectionError()
                self.backend.personal_account = lambda: ACCOUNT
                self.connect()
                self.assertTrue(self.inbox.needs_reconcile)
                self.failure = None
                cancel()
                self.assertEqual(self.poll(3600, 30), [])
                self.assertEqual(self.delivered, [])
                self.inbox.clear_web_session()

    def test_only_one_retry_runs_at_a_time(self):
        self.failure = requests.ConnectionError()
        self.connect()
        self.failure = None
        entered, release, scan, scans = threading.Event(), threading.Event(), self.backend.doc_feed.scan, []
        real, workers = threading.Thread, []

        def track(*args, **kwargs):
            workers.append(real(*args, **kwargs))
            return workers[-1]

        def slow(*args):
            scans.append(self.now)
            entered.set()
            release.wait(5)
            return scan(*args)

        def finish():
            release.set()
            for worker in workers:
                worker.join(5)
                self.assertFalse(worker.is_alive())

        self.addCleanup(finish)
        with patch.object(doc_inbox.threading, "Thread", side_effect=track), \
                patch.object(self.backend.doc_feed, "scan", side_effect=slow):
            self.now += 10
            self.assertTrue(self.inbox.maybe_reconcile(self.backend, self.ext.stop))
            self.assertTrue(entered.wait(5))
            for _ in range(20):
                self.now += 60
                self.assertFalse(self.inbox.maybe_reconcile(self.backend, self.ext.stop))
            self.assertEqual(len(scans), 1)
            self.assertEqual(len(workers), 1)

    def test_sign_in_replaced_during_the_failed_pull_arms_no_retry(self):
        post = self.backend.client._gateway_post

        def replaced(packet):
            self.backend.client = types.SimpleNamespace(_gateway_post=post)
            self.backend.personal_account = lambda: "feishu:2002"
            raise requests.ConnectionError()

        self.backend.client._gateway_post = replaced
        self.connect()
        self.assertEqual(self.poll(3600, 30), [])
        self.assertEqual(self.delivered, [])


if __name__ == "__main__":
    unittest.main()
