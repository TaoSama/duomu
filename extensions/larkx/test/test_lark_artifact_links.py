"""Offline redacted shares through the real larkx rich-message decoder."""
import json
import os
import unittest

from test_adapter import E, U
import message_view


URLS = [
    "https://team.feishu.cn/docx/doc-redacted?view=full#block-redacted",
    "https://team.feishu.cn/wiki/wiki-redacted?from=chat#block-wiki",
    "https://team.feishu.cn/sheets/sheet-redacted?sheet=tab-redacted&range=B2:C4",
]


def render_redacted_shares():
    post = U.L.entities.PostContent(title="脱敏分享")
    rich = post.richText
    rich.elementIds.append("docs")
    rich.elements.dictionary["docs"].tag = E.DOCS
    rich.elements.dictionary["docs"].childIds.append("paragraph")
    rich.elements.dictionary["paragraph"].tag = E.P
    for i, url in enumerate(URLS):
        key = "link-%d" % i
        rich.elements.dictionary["paragraph"].childIds.append(key)
        rich.elements.dictionary[key].tag = E.A
        rich.elements.dictionary[key].property = E.AnchorProperty(
            href=url, textContent="分享 %d" % i).SerializeToString()
    raw = {"id": "message-redacted", "chatId": "chat-redacted",
           "type": message_view.POST, "content": post.SerializeToString()}
    msg = message_view.decode(U, raw, "chat-redacted")
    view, preview = message_view.describe(U, msg)
    return {"conv": "larkx:chat-redacted", "id": "message-redacted",
            "text": preview, "view": view, "urls": URLS}


class LarkArtifactLinksTest(unittest.TestCase):
    def test_redacted_doc_wiki_and_sheet_anchors_match_host_contract_fixture(self):
        path = os.path.join(os.path.dirname(__file__), "fixtures", "lark-artifact-redacted.json")
        with open(path, encoding="utf-8") as f:
            expected = json.load(f)
        actual = render_redacted_shares()
        self.assertEqual(actual, expected)
        self.assertEqual(actual["view"]["kind"], "post")
        self.assertEqual(actual["text"], "脱敏分享")


if __name__ == "__main__":
    unittest.main()
