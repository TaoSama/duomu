import os
import stat
import tempfile
import types
import unittest

from requests import ConnectionError as RequestsConnectionError
from requests import HTTPError, Response, Timeout

import history as history_mod
from main import Extension
from peer import Error


class FakeMedia:
    def __init__(self, payload, mime="video/mp4", error=None):
        self.payload = payload
        self.mime = mime
        self.error = error
        self.calls = 0

    def message_resource_url(self, mid, key, chat, host=None):
        return f"{host}/download/messages/{mid}/keys/{key}?chat_id={chat}"

    def download(self, auth, url, out_path=None, max_bytes=200 * 1024 * 1024):
        self.calls += 1
        if self.error is not None:
            raise self.error
        if len(self.payload) > max_bytes:
            raise ValueError("文件过大")
        if out_path is None:
            return (self.payload, self.mime)
        with open(out_path, "wb") as f:
            f.write(self.payload)
        return (out_path, self.mime, len(self.payload))


def make_http_error(status_code):
    resp = Response()
    resp.status_code = status_code
    return HTTPError(f"HTTP {status_code}", response=resp)


def make_adapter(media):
    auth = types.SimpleNamespace(region=types.SimpleNamespace(file_host="https://files.example.test"))
    client = types.SimpleNamespace(auth=auth)
    return types.SimpleNamespace(
        client=client,
        U=types.SimpleNamespace(media=media),
    )


class MediaToFileTest(unittest.TestCase):
    def test_streams_to_disk_cache_and_reuses_without_redownload(self):
        payload = b"\x00\x00\x00\x18ftypisompayload-bytes"
        media = FakeMedia(payload, "video/mp4")
        hist = history_mod.History(make_adapter(media), None)
        with tempfile.TemporaryDirectory() as tmp:
            first = hist.media_to_file("1001", "2002", "file_v3_vid", tmp)
            self.assertEqual(media.calls, 1)
            self.assertEqual(first["mime"], "video/mp4")
            self.assertEqual(first["size"], len(payload))
            self.assertTrue(os.path.isfile(first["path"]))
            mode = stat.S_IMODE(os.stat(first["path"]).st_mode)
            self.assertEqual(mode, 0o600)

            second = hist.media_to_file("1001", "2002", "file_v3_vid", tmp)
            self.assertEqual(media.calls, 1)
            self.assertEqual(second["path"], first["path"])
            self.assertEqual(second["size"], first["size"])

    def test_rejects_oversized_media(self):
        media = FakeMedia(b"0123456789abcdefghij", "video/mp4")
        hist = history_mod.History(make_adapter(media), None)
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(Error) as ctx:
                hist.media_to_file("1001", "2003", "file_v3_big", tmp, max_bytes=16)
            self.assertEqual(ctx.exception.code, "media_too_large")

    def test_transient_http_and_network_errors_map_to_retryable_codes(self):
        cases = [
            (make_http_error(408), "timeout"),
            (make_http_error(429), "not_ready"),
            (make_http_error(500), "not_ready"),
            (make_http_error(502), "not_ready"),
            (make_http_error(503), "not_ready"),
            (Timeout("read timed out"), "timeout"),
            (TimeoutError("socket timed out"), "timeout"),
            (RequestsConnectionError("reset by peer"), "not_ready"),
            (OSError("network unreachable"), "not_ready"),
            (make_http_error(403), "media_forbidden"),
            (make_http_error(404), "media_unavailable"),
        ]
        for exc, expected_code in cases:
            with self.subTest(exc=type(exc).__name__, expected=expected_code):
                hist = history_mod.History(make_adapter(FakeMedia(b"", error=exc)), None)
                with self.assertRaises(Error) as ctx_mem:
                    hist.media("1001", "2004", "img_v3_retry")
                self.assertEqual(ctx_mem.exception.code, expected_code)

                with tempfile.TemporaryDirectory() as tmp:
                    with self.assertRaises(Error) as ctx_file:
                        hist.media_to_file("1001", "2004", "img_v3_retry", tmp)
                    self.assertEqual(ctx_file.exception.code, expected_code)
                    cache_dir = os.path.join(tmp, history_mod.MEDIA_CACHE_DIR)
                    self.assertEqual(os.listdir(cache_dir), [])


class BackendReadinessTest(unittest.TestCase):
    def test_backend_returns_not_ready_while_starting_or_restoring_and_not_signed_in_after(self):
        ext = Extension()
        ext.starting = True
        with self.assertRaises(Error) as ctx:
            ext.handle("connector.inbox.media", {"chat_id": "1", "message_id": "2", "key": "img_v3_a"})
        self.assertEqual(ctx.exception.code, "not_ready")

        ext.starting = False
        ext.restoring = True
        ext.backend = types.SimpleNamespace(history=object())
        with self.assertRaises(Error) as ctx:
            ext._backend()
        self.assertEqual(ctx.exception.code, "not_ready")

        ext.restoring = False
        with self.assertRaises(Error) as ctx:
            ext._backend()
        self.assertEqual(ctx.exception.code, "not_signed_in")


if __name__ == "__main__":
    unittest.main()
