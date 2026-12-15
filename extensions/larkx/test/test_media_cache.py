import os
import stat
import tempfile
import types
import unittest

import history as history_mod
from peer import Error


class FakeMedia:
    def __init__(self, payload, mime="video/mp4"):
        self.payload = payload
        self.mime = mime
        self.calls = 0

    def message_resource_url(self, mid, key, chat, host=None):
        return f"{host}/download/messages/{mid}/keys/{key}?chat_id={chat}"

    def download(self, auth, url, out_path=None, max_bytes=200 * 1024 * 1024):
        self.calls += 1
        if len(self.payload) > max_bytes:
            raise ValueError("文件过大")
        with open(out_path, "wb") as f:
            f.write(self.payload)
        return (out_path, self.mime, len(self.payload))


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


if __name__ == "__main__":
    unittest.main()
