"""What opening a chat asks Feishu for: how often, what beside what, and that the answer is the same either way."""
import sys
import threading
import time
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "pkg" / "adapter"))

import test_recall_cache  # noqa: E402
from read_ahead import reading_ahead  # noqa: E402

CHAT, ME = "31", "12"
QUOTES, TOPICS = "messages.PullMessagesByIdsRequest", "thread.PullThreadsByIDsRequest"
RECEIPTS, REACTIONS = "messages.PullMessageReadStateRequest", "reactions.PullReactionsRequest"
NAMES = "chats.PullChatChattersByIDsRequest"
INFO, MESSAGES = "chats.PullChatsByIdsRequest", "messages.PullMessagesByPositionsRequest"
EMOJI, RECENT_EMOJI = "reactions.PullEmojiResourcesV2Request", "reactions.PullUserMRUReactionsRequest"


class FakeFeishu:
    """A group of twelve messages: own ones, two that quote older ones, a topic with a reply, a reaction."""

    def __init__(self, U):
        self.U, self.M = U, U.L.entities.Message
        self.calls, self.failing, self.together, self.waits = [], set(), {}, {}
        self.lock, self.now, self.most = threading.Lock(), 0, 0

    def raw(self, mid, uid, **fields):
        content = self.U.L.entities.TextContent(text="示例%s" % mid).SerializeToString()
        return dict(id=str(mid), chatId=CHAT, fromId=uid, fromType=self.M.USER, type=4, createTime=1796112000 + int(mid),
                    content=content, **fields)

    def api(self, method, params):
        with self.lock:
            self.calls.append(method)
            self.now += 1
            self.most = max(self.most, self.now)
        try:
            if barrier := self.together.get(method):
                barrier.wait(5)  # breaks when the others are not asked for meanwhile
            time.sleep(self.waits.get(method, self.waits.get("", 0)))
            if method in self.failing:
                raise ValueError("bad answer")
            return self.answer(method, params)
        finally:
            with self.lock:
                self.now -= 1

    def answer(self, method, params):
        root = dict(threadId="500", threadMessageType=self.M.THREAD_ROOT_MESSAGE)
        if method == "chats.PullChatsByIdsRequest":
            return {"chats": {CHAT: dict(id=CHAT, type=self.U.L.entities.Chat.GROUP, lastVisibleMessagePosition=12,
                                         lastMessagePosition=12, firstChatMessagePosition=1)}}
        if method == "messages.PullMessagesByPositionsRequest":
            fields = {3: root, 6: dict(parentId="70", rootId="70"), 7: dict(parentId="71", rootId="71")}
            return {"messages": {str(i): self.raw(80 + i, ME if i % 4 == 0 else str(20 + i % 4), **fields.get(i, {}))
                                 for i in range(1, 13)}}
        if method == QUOTES:
            return {"messages": {mid: self.raw(mid, "29") for mid in params["messageIds"]}}
        if method == TOPICS:
            return {"threads": {"500": dict(id="500", channelId=CHAT, rootMessageId="83", replyCount=1)},
                    "threadMessages": {"500": {"rootMessage": self.raw(83, "23", **root),
                                               "lastMessages": [self.raw(120, "27", threadId="500", rootId="83")]}}}
        if method == NAMES:
            return {"chatters": {str(uid): dict(id=str(uid), name="成员%s" % uid, type=1) for uid in params["chatterIds"]}}
        if method == REACTIONS:
            return {"messageReactions": [{"messageId": "81", "reactions": [{"type": "OK", "count": 1, "userIds": ["28"]}]}]}
        if method == RECEIPTS:
            return {"readStates": {pair["messageId"]: dict(readCount=1, readUserIds=["21"], unreadCount=1, unreadUserIds=["22"])
                                   for pair in params["pairs"]}}
        return {}


@unittest.skipUnless(test_recall_cache.UPSTREAM, "LARKX_UPSTREAM not set")
class OpenReadsTest(unittest.TestCase):
    def setUp(self):
        import read_ahead
        import tempfile
        import lark
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        self.U = lark.load_upstream(test_recall_cache.UPSTREAM, work.name, "feishu")
        self.adapter = lark.Feishu(self.U, "feishu", lambda _: None)
        self.adapter.me = ME
        self.limit = patch.object(read_ahead, "_limited_until", 0)
        self.limit.start()
        self.addCleanup(self.limit.stop)
        self.start()

    def start(self):
        self.feishu = FakeFeishu(self.U)
        self.adapter._set_client(SimpleNamespace(api=self.feishu.api, get_user_name=lambda uid, chat: "",
                                                 auth=SimpleNamespace(region=self.U.region.get_region("feishu"))), ME)

    def again(self):
        """As when the chat is opened a while later: names are known, the window is not."""
        self.adapter.history.invalidate(CHAT)
        self.adapter.native_inbox.invalidate(CHAT)
        self.feishu.calls, self.feishu.most = [], 0

    def read(self, **options):
        return self.adapter.inbox_recent(CHAT, "", "zh", **options)

    def limited(self):
        import read_ahead
        read_ahead.note_status(429)

    def test_quotes_go_beside_topics_and_receipts_beside_reactions(self):
        self.read()
        self.again()
        for pair in ((QUOTES, TOPICS), (RECEIPTS, REACTIONS)):
            barrier = threading.Barrier(2)
            self.feishu.together.update(dict.fromkeys(pair, barrier))
        result = self.read()
        self.assertTrue([m for m in result["messages"] if m.get("reply_quote")])
        self.assertTrue([m for m in result["messages"] if m.get("reactions")])
        self.assertTrue(result["history"]["group_reads"])
        self.assertLessEqual(self.feishu.most, 3)

    def test_after_a_limit_they_go_one_after_another_and_the_answer_is_the_same(self):
        beside = self.read()
        self.limited()
        self.start()
        self.assertEqual(self.read(), beside)
        self.assertEqual(self.feishu.most, 1)
        import read_ahead
        self.start()
        with patch.object(read_ahead, "_limited_until", 0):
            self.feishu.together = dict.fromkeys((RECEIPTS, REACTIONS), threading.Barrier(2))
            self.assertEqual(self.read(), beside)
        self.assertGreater(self.feishu.most, 1, "beside each other after a while")

    def slow(self, calendars=False):
        """Nothing is known yet, and what the emoji picker needs takes longest."""
        import actions
        self.start()
        self.feishu.waits = {"": 0.04, EMOJI: 0.35, RECENT_EMOJI: 0.35}
        if calendars:
            def enrich(adapter, pairs):
                for _ in range(2):
                    adapter.client.api("calendarevents.MGetCalendarEventsWithKeyRequest", {})
            enriched = patch.object(actions, "enrich_calendars", enrich)
            enriched.start()
            self.addCleanup(enriched.stop)
            describe = type(self.adapter).describe_message

            def calendar(adapter, msg, *args, **kwargs):
                view, preview = describe(adapter, msg, *args, **kwargs)
                return ({"kind": "calendar", "nodes": []} if str(msg.get("msg_id")) == "82" else view), preview
            described = patch.object(type(self.adapter), "describe_message", calendar)
            described.start()
            self.addCleanup(described.stop)

    def test_the_emoji_and_the_calendars_count_as_well(self):
        for calendars in (False, True):
            with self.subTest(calendars=calendars):
                self.slow(calendars)
                self.read()
                self.assertIn(EMOJI, self.feishu.calls)
                self.assertIn(RECENT_EMOJI, self.feishu.calls)
                self.assertEqual("calendarevents.MGetCalendarEventsWithKeyRequest" in self.feishu.calls, calendars)
                self.assertGreater(self.feishu.most, 1)
                self.assertLessEqual(self.feishu.most, 3)
                self.slow(calendars)
                self.limited()
                self.read()
                self.assertEqual(self.feishu.most, 1, "after a limit")
                import read_ahead
                read_ahead._limited_until = 0

    def test_one_that_nobody_waits_for_asks_one_by_one(self):
        self.start()
        self.feishu.waits = {"": 0.02}
        with reading_ahead():
            ahead = self.read(keep=False)
        self.assertEqual(self.feishu.most, 1)
        self.start()
        self.assertEqual(self.read(), ahead)

    def test_two_ahead_and_one_opened_stay_within_five(self):
        self.start()
        self.feishu.waits = {"": 0.03}
        start = threading.Barrier(3)

        def one(chat, ahead):
            start.wait(5)
            with reading_ahead(ahead):
                self.adapter.inbox_recent(chat, "", "zh", not ahead)
        readers = [threading.Thread(target=one, args=args) for args in ((CHAT, False), ("32", True), ("33", True))]
        for reader in readers:
            reader.start()
        for reader in readers:
            reader.join(5)
        self.assertLessEqual(self.feishu.most, 5)

    def test_one_opened_while_it_is_read_ahead_goes_on_faster(self):
        self.feishu.together = dict.fromkeys((RECEIPTS, REACTIONS), threading.Barrier(2))
        answer, arrived, go = self.feishu.answer, threading.Event(), threading.Event()

        def held(method, params):
            if method == "messages.PullMessagesByPositionsRequest":
                arrived.set()
                go.wait(5)
            return answer(method, params)
        self.feishu.answer = held

        def ahead():
            with reading_ahead():
                self.read(keep=False)
        results = []
        readers = [threading.Thread(target=ahead), threading.Thread(target=lambda: results.append(self.read()))]
        readers[0].start()
        arrived.wait(5)
        readers[1].start()
        time.sleep(0.1)
        go.set()
        for reader in readers:
            reader.join(8)
        self.assertTrue([m for m in results[0]["messages"] if m.get("reactions")])

    def test_another_sign_in_meanwhile_ends_the_read_and_is_asked_nothing_of_it(self):
        import peer
        for method in ("messages.PullMessagesByPositionsRequest", QUOTES, TOPICS, NAMES, RECEIPTS, REACTIONS):
            with self.subTest(method=method):
                self.start()
                before, answer, arrived, go = self.feishu, self.feishu.answer, threading.Event(), threading.Event()

                def held(name, params):
                    if name == method:
                        arrived.set()
                        go.wait(5)
                    return answer(name, params)
                before.answer = held
                results = []

                def read():
                    try:
                        results.append(self.read()["messages"])
                    except peer.Error:
                        results.append([])
                reader = threading.Thread(target=read)
                reader.start()
                self.assertTrue(arrived.wait(5))
                self.start()  # the next one signs in
                go.set()
                reader.join(5)
                time.sleep(0.05)
                self.assertEqual(results, [[]])
                self.assertEqual(self.feishu.calls, [])
                self.assertEqual(list(self.adapter.native_inbox.reads), [])
                self.assertEqual(self.adapter.names._m, {})

    def test_failed_reads_are_kept_within_the_bound_and_not_after_a_change(self):
        inbox = self.adapter.native_inbox
        self.feishu.failing = {REACTIONS}
        with self.assertLogs("larkx", "WARNING"):
            for i in range(100):
                inbox.prime_reactions(CHAT, [{"id": str(1000 + i)}])
        self.assertLessEqual(len(inbox.reads), 64)
        inbox.invalidate(CHAT)
        answer = self.feishu.answer
        self.feishu.failing = set()

        def changed(method, params):
            inbox.invalidate(CHAT)
            raise ValueError("bad answer")
        self.feishu.answer = changed
        with self.assertLogs("larkx", "WARNING"):
            inbox.prime_reactions(CHAT, [{"id": "1"}])
        self.feishu.answer = answer
        self.assertEqual(len(inbox.reads), 0)

    def test_one_that_fails_leaves_out_its_own_part_only(self):
        full = self.read()
        parts = {QUOTES: "reply_quote", REACTIONS: "reactions"}
        for method in (QUOTES, REACTIONS, RECEIPTS):
            self.start()
            self.feishu.failing = {method}
            with self.assertLogs("larkx", "WARNING"):
                got = self.read()
            self.assertEqual(self.feishu.calls.count(method), 1, "it is not asked for again at once")
            want = {**full, "messages": [{k: v for k, v in m.items() if k != parts.get(method)} for m in full["messages"]]}
            if method == RECEIPTS:
                want["history"] = {**full["history"], "group_reads": dict.fromkeys(full["history"]["group_reads"])}
            self.assertEqual(got, want, method)

    def test_two_that_wait_for_the_same_window_share_its_reactions(self):
        self.read()
        self.again()
        gate = threading.Event()
        answer = self.feishu.answer

        def held(method, params):
            if method == "messages.PullMessagesByPositionsRequest":
                gate.wait(5)
            return answer(method, params)
        self.feishu.answer = held
        results = []
        readers = [threading.Thread(target=lambda: results.append(self.read())) for _ in range(2)]
        for reader in readers:
            reader.start()
        time.sleep(0.1)
        gate.set()
        for reader in readers:
            reader.join(5)
        self.assertEqual(results[0]["messages"], results[1]["messages"])
        self.assertEqual(self.feishu.calls.count(REACTIONS), 1)

    def heard(self, last=12, **changes):
        """What the chat said when it was last heard of, as each look at the unread counts leaves it."""
        info = self.feishu.answer(INFO, {})["chats"][CHAT]
        self.adapter.names.put("chatinfo:" + CHAT, {**info, "lastVisibleMessagePosition": last, "lastMessagePosition": last, **changes})

    def opened(self, last=None):
        """An opening once names are known. last: the newest message Feishu has; its positions answer as asked."""
        self.again()
        answer = self.feishu.__class__.answer.__get__(self.feishu)
        asked = self.asked = []

        def positions(method, params):
            found = answer(method, params)
            if method == INFO and last is not None:
                found["chats"][CHAT].update(
                    lastVisibleMessagePosition=last, lastMessagePosition=last, lastMessagePositionBadgeCount=last,
                    readPosition=5, readPositionBadgeCount=5)
            if method == MESSAGES:
                asked.append(params["positions"])
                found = {"messages": {str(i): found["messages"].get(str(i)) or self.feishu.raw(80 + i, "21")
                                      for i in params["positions"] if last is None or i <= last}}
            return found
        self.feishu.answer = positions

    @staticmethod
    def plain(result):
        """Without when it was read."""
        history = dict(result["history"])
        if "read" in history:
            history["read"] = {k: v for k, v in history["read"].items() if k not in ("sample_source", "sampled_ms")}
        return {**result, "history": history}

    def test_the_messages_go_beside_the_chat_and_the_answer_is_the_same(self):
        self.read()
        self.opened(12)
        self.adapter.names._m.pop("chatinfo:" + CHAT, None)
        want = self.plain(self.read())
        self.assertEqual(self.feishu.calls[:2], [INFO, MESSAGES])
        for later in (INFO, MESSAGES):  # whichever answers last
            with self.subTest(later=later):
                self.opened(12)
                self.heard()
                self.feishu.together = dict.fromkeys((INFO, MESSAGES), threading.Barrier(2))
                self.feishu.waits = {later: 0.1}
                self.assertEqual(self.plain(self.read()), want)
                self.assertEqual(self.asked, [list(range(1, 13))])
                self.assertLessEqual(self.feishu.most, 3)

    def test_a_message_that_came_since_is_read_and_the_read_state_is_the_chats_own(self):
        self.read()
        self.opened(13)
        self.adapter.names._m.pop("chatinfo:" + CHAT, None)
        want = self.plain(self.read())
        for later in (INFO, MESSAGES):
            with self.subTest(later=later):
                self.opened(13)  # it came while the page up to 12 was being read
                self.heard(12, readPosition=12, readPositionBadgeCount=12, lastMessagePositionBadgeCount=12)
                self.feishu.waits = {later: 0.1}
                got = self.plain(self.read())
                self.assertEqual(got, want)
                self.assertEqual([m["id"] for m in got["messages"] if m["id"] == "93"], ["93"])
                self.assertEqual([got["history"]["read"][k] for k in ("position", "last_position")], [5, 13])
                self.assertCountEqual(self.asked, [list(range(1, 13)), list(range(2, 14))])
                self.assertLessEqual(self.feishu.most, 3)

    def test_a_chat_heard_of_otherwise_is_read_as_it_is_now(self):
        self.read()
        for change in (dict(last=14), dict(firstChatMessagePosition=4), dict(chatMode=3, lastVisibleThreadPosition=9)):
            with self.subTest(**change):
                self.opened(12)
                self.heard(**change)
                got = self.read()
                self.assertIn(list(range(1, 13)), self.asked)
                self.assertEqual({"81", "92"} - {m["id"] for m in got["messages"]}, set())

    def test_one_of_the_two_that_fails_ends_the_read_and_is_not_asked_for_again(self):
        self.read()
        for method in (INFO, MESSAGES):
            with self.subTest(method=method):
                self.opened(12)
                self.heard()
                self.feishu.failing = {method}
                with self.assertRaisesRegex(ValueError, "bad answer"):
                    self.read()
                self.assertEqual(self.feishu.calls.count(method), 1)
                self.feishu.failing = set()
                self.assertTrue(self.read()["messages"], "the next opening reads it all")

    def test_a_page_that_failed_does_not_matter_once_another_is_wanted(self):
        self.read()
        self.opened(13)
        self.heard(12)
        answer = self.feishu.answer

        def first_fails(method, params):
            if method == MESSAGES and 13 not in params["positions"]:
                raise ValueError("bad answer")
            return answer(method, params)
        self.feishu.answer = first_fails
        self.assertIn("93", [m["id"] for m in self.read()["messages"]])

    def test_the_chat_goes_first_after_a_limit_and_ahead_of_an_opening(self):
        self.read()
        for how in ("limited", "ahead"):
            with self.subTest(how=how):
                self.opened(12)
                self.heard(11)  # would be asked for in vain
                self.feishu.waits = {"": 0.01}
                if how == "limited":
                    self.limited()
                    self.read()
                    import read_ahead
                    read_ahead._limited_until = 0
                else:
                    with reading_ahead():
                        self.read(keep=False)
                self.assertEqual(self.asked, [list(range(1, 13))])
                self.assertEqual(self.feishu.most, 1)

    def test_a_limit_on_the_page_beside_leaves_the_rest_one_by_one(self):
        import read_ahead
        self.read()
        self.opened(13)
        self.heard(12)
        answer, most, limited = self.feishu.answer, [], threading.Event()

        def limits(method, params):
            if method == MESSAGES and 13 not in params["positions"]:
                read_ahead.note_status(429)
                limited.set()
                raise ValueError("limited")
            if method == INFO:
                limited.wait(5)
            if method not in (INFO, MESSAGES):
                most.append(self.feishu.now)
            return answer(method, params)
        self.feishu.answer = limits
        self.assertIn("93", [m["id"] for m in self.read()["messages"]])
        self.assertEqual(max(most), 1)

    def test_reading_marks_nothing_read(self):
        self.read()
        self.assertFalse([method for method in self.feishu.calls if ".Put" in method or ".Update" in method])


if __name__ == "__main__":
    unittest.main()
