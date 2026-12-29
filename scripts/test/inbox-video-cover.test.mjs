import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({ window: { duomuIcons: { svg: () => "<svg></svg>" }, addEventListener() {} }, document: { addEventListener() {} }, URL });
for (const file of ["lark-doc-icons.js", "markdown.js", "rich-content.js", "inbox-emoji.js", "inbox-message.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
const { render, forwardView } = context.window.duomuInboxMessage;

test("video cards render covers, gray fallback without height jump, and forwarded video posters", () => {
  const noPosterHTML = render({
    kind: "media",
    nodes: [{
      kind: "video", text: "无封面.mp4", tone: "1048576", value: "9000", meta: "video/mp4",
      url: "/api/inbox/media?id=1&kind=video",
    }],
  });
  assert.match(noPosterHTML, /class="im-video-btn no-poster"/);
  assert.doesNotMatch(noPosterHTML, /class="im-video-poster"/);
  assert.match(noPosterHTML, /class="im-video-play"/);
  assert.match(noPosterHTML, /class="im-video-dur">0:09<\/span>/);
  assert.match(noPosterHTML, /class="im-file-dl" href="\/api\/inbox\/media\?id=1&amp;kind=video&amp;download=1"/);

  const forwardVideo = forwardView({
    kind: "forward", title: "转发视频",
    forward: {
      type: "messages", count: 1,
      entries: [{
        sender_name: "林然", text: "[视频]",
        view: {
          kind: "media",
          nodes: [{
            kind: "video", text: "fwd.mp4", tone: "2097152", value: "15000", meta: "video/mp4",
            url: "/api/inbox/media?id=1&kind=video",
            children: [{ kind: "image", text: "fwd.mp4", tone: "poster", url: "/api/inbox/media?id=1&kind=image" }],
          }],
        },
      }],
    },
  }, true);
  assert.match(forwardVideo, /class="im-video-poster" src="\/api\/inbox\/media\?id=1&amp;kind=image"/);

  const css = readFileSync(new URL("../../web/inbox-message.css", import.meta.url), "utf8");
  assert.match(css, /\.im-video-stage\s*\{[^}]*\baspect-ratio:\s*16\s*\/\s*9\s*;[^}]*\bbackground:\s*var\(--bg-3\)\s*;/s);
  assert.doesNotMatch(css, /\.im-video-btn\.no-poster\s+\.im-video-stage\s*\{[^}]*\baspect-ratio:/s);
  assert.match(css, /\.im-video-poster\s*\{[^}]*\bobject-fit:\s*cover\s*;/s);
  assert.match(css, /\.im-video-poster\[hidden\]\s*\{\s*display:\s*none\s*;\s*\}/);
});
