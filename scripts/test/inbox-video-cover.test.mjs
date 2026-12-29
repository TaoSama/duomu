import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({ window: { duomuIcons: { svg: () => "<svg></svg>" }, addEventListener() {} }, document: { addEventListener() {} }, URL });
for (const file of ["lark-doc-icons.js", "markdown.js", "rich-content.js", "inbox-emoji.js", "inbox-message.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
const { render, forwardView, isPosterFailed, markPosterFailed } = context.window.duomuInboxMessage;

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

test("failed video posters degrade to no-poster style without broken images or repeated retries", () => {
  const badPoster = "/api/inbox/media?id=9&message=10&key=0123456789abcdef0123&kind=image&sig=bad";
  const goodPoster = "/api/inbox/media?id=9&message=11&key=img_v3_good&kind=image&sig=ok";
  const makeView = (poster) => ({
    kind: "media",
    nodes: [{
      kind: "video", text: "clip.mp4", tone: "4096", value: "5000", meta: "video/mp4",
      url: "/api/inbox/media?id=9&message=10&key=file_v3_clip&kind=video&sig=v",
      children: [{ kind: "image", text: "clip.mp4", tone: "poster", url: poster }],
    }],
  });

  // Before failure, poster renders normally.
  assert.equal(isPosterFailed(badPoster), false);
  const before = render(makeView(badPoster));
  assert.match(before, /class="im-video-poster" src="\/api\/inbox\/media\?id=9&amp;message=10&amp;key=0123456789abcdef0123&amp;kind=image&amp;sig=bad"/);
  assert.match(before, /data-preview-poster="/);

  // Mark failed: re-renders fall back to the existing no-poster markup and omit img/data-preview-poster.
  markPosterFailed(badPoster);
  assert.equal(isPosterFailed(badPoster), true);
  assert.equal(isPosterFailed(goodPoster), false);
  const after = render(makeView(badPoster));
  assert.match(after, /class="im-video-btn no-poster"/);
  assert.match(after, /class="im-video-stage no-poster"/);
  assert.doesNotMatch(after, /<img\b/);
  assert.doesNotMatch(after, /data-preview-poster=/);

  // Healthy posters remain unaffected; non-media URLs are ignored.
  markPosterFailed("https://evil.example/poster.png");
  assert.equal(isPosterFailed("https://evil.example/poster.png"), false);
  assert.match(render(makeView(goodPoster)), /class="im-video-poster" src="\/api\/inbox\/media\?id=9&amp;message=11&amp;key=img_v3_good&amp;kind=image&amp;sig=ok"/);

  // Verify error handler and video player wiring in preview modules.
  const controlsSrc = readFileSync(new URL("../../web/app-file-preview-controls.js", import.meta.url), "utf8");
  assert.match(controlsSrc, /markPosterFailed\?\.\(posterURL\)/);
  assert.match(controlsSrc, /img\.hidden\s*=\s*true;/);
  assert.match(controlsSrc, /img\.removeAttribute\("src"\);/);
  assert.match(controlsSrc, /img\.closest\("\.im-video-stage"\)\?\.classList\.add\("no-poster"\);/);
  assert.match(controlsSrc, /delete btn\.dataset\.previewPoster;/);

  const renderSrc = readFileSync(new URL("../../web/app-file-preview-rendering.js", import.meta.url), "utf8");
  assert.match(renderSrc, /!window\.duomuInboxMessage\?\.isPosterFailed\?\.\(poster\)\)\s*video\.poster\s*=\s*poster;/);
});
