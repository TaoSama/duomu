import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";
import vm from "node:vm";

const context = vm.createContext({ window: { duomuIcons: { svg: () => "<svg></svg>" }, addEventListener() {} }, document: { addEventListener() {} }, URL });
for (const file of ["lark-doc-icons.js", "markdown.js", "rich-content.js", "inbox-emoji.js", "inbox-message.js"]) {
  vm.runInContext(readFileSync(new URL(`../../web/${file}`, import.meta.url), "utf8"), context);
}
const { render, plainText, legacyPreview, forwardView } = context.window.duomuInboxMessage;

test("links bare HTTP URLs in plain messages without interpreting Markdown or markup", () => {
  const html = plainText('看 (https://example.com/route_(a)?x=1&y=2#step)。\n**原文** <img src=x> javascript:alert(1)');
  assert.match(html, /\(<a class="url" href="https:\/\/example\.com\/route_\(a\)\?x=1&amp;y=2#step" target="_blank" rel="noopener noreferrer">https:\/\/example\.com\/route_\(a\)\?x=1&amp;y=2#step<\/a>\)。/);
  assert.match(html, /\n\*\*原文\*\* &lt;img src=x&gt; javascript:alert\(1\)$/);
  assert.equal(plainText("https://name:password@example.com/"), "https://name:password@example.com/");
});

test("renders mention prefixes once and links only non-code text outside existing links", () => {
  const html = render({ kind: "post", nodes: [{ kind: "paragraph", children: [
    { kind: "mention", text: "陈<明" }, { kind: "mention", text: "@张三" },
    { kind: "text", text: " https://example.com/plain" },
    { kind: "link", url: "https://example.com/target", children: [{ kind: "text", text: "https://example.com/label" }] },
    { kind: "code", children: [{ kind: "text", text: "https://example.com/code" }] },
  ] }] });
  assert.match(html, /<span class="im-mention">@陈&lt;明<\/span><span class="im-mention">@张三<\/span>/);
  assert.match(html, /href="https:\/\/example\.com\/plain"/);
  assert.match(html, /href="https:\/\/example\.com\/target"[^>]*>https:\/\/example\.com\/label<\/a>/);
  assert.match(html, /<code>https:\/\/example\.com\/code<\/code>/);
  assert.equal([...html.matchAll(/<a /g)].length, 2);
});

test("renders a forwarded topic and its full entries with only hub-proxied source avatars", () => {
  const view = {
    kind: "forward", title: "返程拼车", subtitle: "滑雪群",
    forward: { type: "topic", count: 4, entries: [
      { sender_name: "李<明", sender_avatar: "/api/inbox/avatar?id=larkx%3Ac&sig=x", text: "周日返程\n还剩一个位置。" },
      { sender_name: "示例乙", sender_avatar: "https://external.invalid/avatar.png", text: "第二条" },
      { text: "第三条" }, { text: "第四条" },
    ] },
  };
  const card = render(view);
  assert.match(card, /data-lark-forward-view aria-haspopup="dialog"/);
  assert.match(card, /话题<\/strong><span>4 条内容/);
  assert.match(card, /src="\/api\/inbox\/avatar\?id=larkx%3Ac&amp;sig=x"/);
  assert.match(card, /转发自 <b>李&lt;明<\/b>/);
  assert.match(card, /返程拼车.*周日返程 还剩一个位置。.*第二条.*第三条/s);
  assert.doesNotMatch(card, /第四条/);
  const detail = forwardView(view, true);
  assert.match(detail, /滑雪群 · 4 条内容/);
  assert.match(detail, /话题首条<\/small><p>周日返程\n还剩一个位置。/);
  assert.match(detail, /示例乙.*第二条.*第四条/s);
  assert.equal([...detail.matchAll(/转发自/g)].length, 1);
  assert.doesNotMatch(detail, /external\.invalid/);
  assert.match(render({ ...view, title: "" }), /class="im-forward-title">周日返程<\/strong>/);

  const records = { ...view, title: "", forward: { ...view.forward, type: "messages" } };
  assert.match(render(records), /消息记录<\/strong>.*滑雪群.*李&lt;明：周日返程.*示例乙：第二条.*查看消息记录/s);
  const recordDetail = forwardView(records, true);
  assert.match(recordDetail, /<article[^>]*>.*<b>李&lt;明<\/b>.*消息 1.*<b>示例乙<\/b>.*消息 2/s);
  assert.doesNotMatch(recordDetail, /转发自|话题首条/);
  assert.doesNotMatch(render({ ...view, forward: { count: 0, entries: [] } }), /查看话题详情|转发自/);
});

test("renders nested card content and contextual controls", () => {
  const html = render({
    kind: "card", title: "审批进度", nodes: [
      { kind: "columns", children: [{ kind: "group", children: [{ kind: "markdown", text: "**待处理**" }] }] },
      { kind: "fields", children: [{ kind: "field", tone: "short", text: "申请人" }] },
      { kind: "actions", children: [
        { kind: "button", text: "查看", tone: "primary_filled", url: "https://example.com/detail" },
        { kind: "button", text: "通过" },
      ] },
    ],
  });
  assert.match(html, /<strong>审批进度<\/strong>/);
  assert.match(html, /im-columns.*im-group.*<strong>待处理<\/strong>/);
  assert.match(html, /im-field short">申请人/);
  assert.match(html, /href="https:\/\/example.com\/detail".*rel="noopener noreferrer">查看/);
  assert.match(html, /<button[^>]+disabled[^>]*>通过<\/button>/);
});

test("renders the leaf of eight nested disclosures once, including inside a form", () => {
  let renders = 0;
  const leaf = { kind: "text", get text() { renders++; return "leaf"; } };
  let node = { kind: "form", text: "form label", children: [leaf] };
  for (let i = 0; i < 8; i++) {
    node = { kind: "disclosure", text: "closed &", expanded_title: "open <", expanded: true, children: [node] };
  }
  const html = render({ kind: "card", nodes: [node] });
  assert.equal((html.match(/<details class="im-disclosure" open>/g) || []).length, 8);
  assert.match(html, /<summary><span class="im-collapsed-title">closed &amp;<\/span><span class="im-expanded-title">open &lt;<\/span>/);
  assert.match(html, /<form class="im-form" data-im-form>leaf<\/form>/);
  assert.doesNotMatch(html, /form label/);
  // The form itself must also traverse its children only once.
  assert.equal(renders, 1);
});

test("treats HTML, URLs and images in third-party content as untrusted", () => {
  const html = render({
    kind: "card", title: '<script>alert("title")</script>', url: "javascript:alert(1)",
    nodes: [
      { kind: "markdown", text: '<svg onload="alert(1)"></svg> ![tracker](https://evil.example/i.png) [local](file:///home/private.txt)' },
      { kind: "button", text: "坏链接", url: "javascript:alert(1)" },
      { kind: "image", url: "https://evil.example/remote.png" },
      { kind: "image", text: '图" onload="f()', url: "/api/inbox/media?id=a&key=k" },
    ],
  });
  assert.match(html, /&lt;script&gt;/);
  assert.match(html, /&lt;svg onload=&quot;/);
  assert.doesNotMatch(html, /<svg|<script|href="javascript|href="file:|evil\.example/);
  assert.match(html, /src="\/api\/inbox\/media\?id=a&amp;key=k"/);
  assert.match(html, /alt="图&quot; onload=&quot;f\(\)"/);
});

test("makes calendar, file, video, audio, and clipped legacy previews readable", () => {
  assert.match(render({ kind: "calendar", title: "评审", start: "2026-11-27", all_day: true }), /评审.*2026-11-27.*全天/);
  const fileHTML = render({ kind: "media", nodes: [{ kind: "file", text: "报告.pdf", tone: "4096", url: "/api/inbox/media?id=1" }] });
  assert.match(fileHTML, /data-inbox-preview[^>]*data-preview-kind="file"[^>]*>.*报告\.pdf.*4\.0 KB/s);
  assert.match(fileHTML, /class="im-file-dl" href="\/api\/inbox\/media\?id=1&amp;download=1" download="报告\.pdf"/);

  const videoHTML = render({
    kind: "media",
    nodes: [{
      kind: "video", text: "演示.mp4", tone: "2097152", value: "12500", meta: "video/mp4",
      url: "/api/inbox/media?id=1&kind=video",
      children: [{ kind: "image", text: "演示.mp4", tone: "poster", url: "/api/inbox/media?id=1&kind=image" }],
    }],
  });
  assert.match(videoHTML, /class="im-video-card".*data-inbox-preview[^>]*data-preview-kind="video"[^>]*data-preview-poster="\/api\/inbox\/media\?id=1&amp;kind=image"/s);
  assert.match(videoHTML, /class="im-video-poster"/);
  assert.match(videoHTML, /class="im-video-dur">0:13<\/span>/);
  assert.match(videoHTML, /演示\.mp4.*0:13 · 2\.0 MB/s);
  assert.match(videoHTML, /href="\/api\/inbox\/media\?id=1&amp;kind=video&amp;download=1" download="演示\.mp4"/);

  const audioHTML = render({
    kind: "media",
    nodes: [{
      kind: "audio", text: "语音", tone: "16384", value: "4300",
      url: "/api/inbox/media?id=1&kind=audio",
      children: [{ kind: "note", text: "请确认表格" }],
    }],
  });
  assert.match(audioHTML, /data-inbox-preview[^>]*data-preview-kind="audio"[^>]*data-preview-transcript="请确认表格"/);
  assert.match(audioHTML, /class="im-audio-transcript">请确认表格<\/p>/);

  assert.equal(legacyPreview('飞书日历: [日历] {"title":{"element_ids":…'), "飞书日历: [日历]");
  assert.equal(legacyPreview("正常消息 [日历] 明天上午"), "正常消息 [日历] 明天上午");
});

test("renders inline emojis through hub proxy and stickers without bubble border", () => {
  const html = render({
    kind: "post",
    nodes: [{
      kind: "paragraph",
      children: [
        { kind: "text", text: "难哦" },
        { kind: "emoji", text: "流泪", url: "/api/inbox/avatar?id=larkx%3A1&u=https%3A%2F%2Fsf3-cn.feishucdn.com%2Fobj%2Flark-reaction-cn%2Femoji_sob.png&sig=abc" },
        { kind: "emoji", text: "外链", url: "https://evil.example/e.png" },
        { kind: "emoji", text: "未知" },
      ],
    }],
  });
  assert.match(html, /<img class="im-emoji" src="\/api\/inbox\/avatar\?[^"]+" alt="\[流泪\]" title="流泪"/);
  assert.match(html, /<span class="im-emoji-alt">\[外链\]<\/span>/);
  assert.match(html, /<span class="im-emoji-alt">\[未知\]<\/span>/);
  assert.doesNotMatch(html, /evil\.example/);

  const sticker = render({
    kind: "media",
    nodes: [{ kind: "image", text: "表情包", tone: "sticker", url: "/api/inbox/media?id=larkx%3A1&key=v3_abc" }],
  });
  assert.match(sticker, /<img class="im-image im-sticker" src="\/api\/inbox\/media\?[^"]+" alt="表情包"/);
});

test("renders interactive card buttons, selects, pickers, forms, and calendar RSVP dropdown", () => {
  const card = render({
    kind: "card", title: "报警处理",
    nodes: [
      { kind: "actions", children: [
        { kind: "button", text: "Approve", tone: "primary", action: "act_1", sig: "sig_1" },
        { kind: "button", text: "Reject", action: "act_2", sig: "sig_2" },
      ] },
      { kind: "select", placeholder: "Ack and Mute", action: "act_sel", sig: "sig_sel", options: [
        { text: "Mute 30m", value: "30" }, { text: "Mute 1h", value: "60" },
      ] },
      { kind: "select", placeholder: "选人", tone: "person", disabled: true },
      { kind: "overflow", confirm_title: "确认菜单操作", options: [{ text: "详情", url: "https://example.com/a" }, { text: "忽略", action: "act_ov", sig: "sig_ov", value: "ig" }] },
      { kind: "date", action: "act_d", sig: "sig_d", value: "2026-11-30", confirm_text: "确认日期" },
      { kind: "form", children: [
        { kind: "input", name: "reason", placeholder: "备注" },
        { kind: "button", text: "提交", name: "submit", action: "act_f", sig: "sig_f" },
      ] },
    ],
  }, { convId: "larkx:c1", msgId: "m1" });
  assert.match(card, /data-im-conv="larkx:c1" data-im-msg="m1"/);
  assert.match(card, /data-im-act="card" data-im-id="act_1" data-im-sig="sig_1">Approve<\/button>/);
  assert.match(card, /<select class="im-select" data-im-act="card" data-im-id="act_sel" data-im-sig="sig_sel"/);
  assert.match(card, /title="选人组件请在飞书中使用"/);
  assert.match(card, /class="im-select im-overflow" data-im-confirm-title="确认菜单操作".*data-url="https:\/\/example\.com\/a"/);
  assert.match(card, /type="date" class="im-picker" value="2026-11-30".*data-im-confirm-title="确认操作" data-im-confirm-text="确认日期"/);
  assert.match(card, /<form class="im-form" data-im-form>.*name="reason".*type="submit"/);

  const calReplied = render({
    kind: "calendar", title: "纸飞机展览排期", start: "2026-11-30T11:00:00Z", end: "2026-11-30T12:00:00Z",
    conflict: true, status: "accept", action: "cal:uk1:0", sig: "sig_cal",
  }, { convId: "larkx:c2", msgId: "m2" });
  assert.match(calReplied, /与已有日程冲突/);
  assert.match(calReplied, /已回复.*<select class="im-select im-rsvp-select" data-pick="compact" data-im-act="calendar" data-im-id="cal:uk1:0" data-im-sig="sig_cal".*<option value="accept" selected>接受<\/option>/);

  const calPending = render({
    kind: "calendar", title: "纸飞机展台布置评审", start: "2026-11-30T09:30:00Z", end: "2026-11-30T10:00:00Z",
    status: "needs_action", action: "cal:uk2:0", sig: "sig_cal2",
  }, { convId: "larkx:c2", msgId: "m3" });
  assert.doesNotMatch(calPending, /与已有日程冲突/);
  assert.match(calPending, /data-im-act="calendar".*data-im-val="accept">接受<\/button>/);
  assert.match(calPending, /data-im-val="decline">拒绝<\/button>/);
  assert.match(calPending, /data-im-val="tentative">待定<\/button>/);

  const calCancelled = render({ kind: "calendar", title: "已取消会议", start: "2026-11-30T09:30:00Z", status: "cancelled" });
  assert.match(calCancelled, /日程已取消/);
});

test("renders Feishu doc and Meego link preview cards and inline rich links safely", () => {
  const html = render({
    kind: "post",
    nodes: [
      {
        kind: "paragraph",
        children: [
          { kind: "text", text: "参考：" },
          {
            kind: "link",
            url: "https://project.example/paper-plane/issue/detail/1001",
            text: "缩略图比例有误",
            tone: "meego-issue",
            name: "缺陷",
            options: [{ text: "P1", value: "attn" }, { text: "OPEN", value: "info" }],
          },
        ],
      },
      {
        kind: "link-card",
        url: "https://docs.example/sheets/DemoSheetToken",
        text: "纸飞机展览筹备表",
        tone: "sheet",
        name: "电子表格",
        meta: "示例甲",
        updated_at: "2026-11-27T08:30:00Z",
      },
      {
        kind: "link-card",
        url: "javascript:alert(1)",
        text: '<img src=x onerror=alert(1)>',
        tone: "meego-story",
        name: "飞书项目 · 需求",
        options: [{ text: "P0", value: "danger" }],
      },
    ],
  });
  assert.match(html, /class="im-rich-link" href="https:\/\/project\.example\/paper-plane\/issue\/detail\/1001" target="_blank" rel="noopener noreferrer"/);
  assert.match(html, /im-rich-link-kind">\[缺陷\]<\/span>/);
  assert.match(html, /im-link-tag inline" data-tone="attn">P1<\/span>/);
  assert.match(html, /class="im-link-card" href="https:\/\/docs\.example\/sheets\/DemoSheetToken" target="_blank" rel="noopener noreferrer"/);
  assert.match(html, /data-accent="ok"><svg class="lark-doc-icon" data-doc-icon="sheet"/);
  assert.match(html, /纸飞机展览筹备表/);
  assert.match(html, /电子表格.*示例甲.*更新于/);
  assert.doesNotMatch(html, /href="javascript:|<img src=x/);
  assert.match(html, /&lt;img src=x onerror=alert\(1\)&gt;/);
});

test("native Feishu icons cover each type and resolve aliases and fallback safely", () => {
  const { svg } = context.window.duomuLarkDocIcons;
  const kinds = ["docx", "sheet", "bitable", "mindnote", "slides", "file", "wiki", "board"];
  for (const kind of kinds) assert.ok(svg(kind).includes(`data-doc-icon="${kind}"`));
  const aliases = { doc: "docx", docs: "docx", sheets: "sheet", base: "bitable", mindnotes: "mindnote", pages: "docx" };
  for (const [alias, kind] of Object.entries(aliases)) assert.equal(svg(alias), svg(kind), alias);
  for (const key of [undefined, "unknown", "toString", "constructor", "__proto__", '"><script>']) {
    assert.equal(svg(key), svg("docx"), String(key));
  }
});

test("Feishu inline links and cards render native icons for legacy type spellings", () => {
  for (const [tone, kind] of [["docs", "docx"], ["sheets", "sheet"], ["base", "bitable"], ["mindnotes", "mindnote"], ["pages", "docx"]]) {
    const item = { url: `https://example.feishu.cn/${tone}/demo`, text: "示例文档", tone };
    const html = render({ kind: "post", nodes: [
      { kind: "paragraph", children: [{ kind: "link", ...item }] },
      { kind: "link-card", ...item },
    ] });
    assert.match(html, new RegExp(`class="im-rich-link-ico"[^>]*><svg class="lark-doc-icon" data-doc-icon="${kind}"`));
    assert.match(html, new RegExp(`class="im-link-ico"[^>]*><svg class="lark-doc-icon" data-doc-icon="${kind}"`));
  }
});

test("renders Card 2.0 panels and fallbacks without trusting style or action metadata", () => {
  const html = render({
    kind: "card", title: "日报", tone: "turquoise", nodes: [
      { kind: "panel", background: "blue-50", border: "blue-200", children: [
        { kind: "list", children: [{ kind: "item", text: "进度" }] },
      ] },
      { kind: "disclosure", text: "展开", expanded_title: "收起", expanded: true,
        children: [{ kind: "text", text: "内容" }] },
      { kind: "button", text: "有回调", action: "a", sig: "signed", confirm_title: '<确认>' },
      { kind: "button", text: "缺回调", disabled: true },
      { kind: "panel", background: 'red" onclick="run()' },
      { kind: "image", url: "/api/inbox/media?id=a&key=b" },
    ],
  });
  assert.match(html, /data-tone="turquoise"/);
  assert.match(html, /data-im-background data-im-border .*--im-background:var\(--im-color-blue\)/);
  assert.match(html, /<ul><li>进度<\/li><\/ul>/);
  assert.match(html, /<details class="im-disclosure" open>\s*<summary>.*展开.*收起.*<\/summary>/);
  assert.match(html, /data-im-confirm-title="&lt;确认&gt;"/);
  assert.match(html, /disabled>缺回调<\/button><small>需在飞书中操作/);
  assert.match(html, /<figcaption class="im-note" hidden>图片暂不可用/);
  assert.doesNotMatch(html, /onclick=/);
});

test("text panels keep their content and explicit action; image-only panels keep the whole-card target", () => {
  const html = render({
    kind: "card",
    nodes: [
      { kind: "panel", url: "https://applink.feishu.cn/client/todo/view?tab=assign_to_me", children: [
        { kind: "columns", children: [
          { kind: "group", children: [{ kind: "text", text: "View More in Tasks" }] },
          { kind: "group", children: [{ kind: "image", url: "/api/inbox/media?id=a&key=b" }] },
        ] },
      ] },
      { kind: "panel", action: "complete", sig: "signed", children: [
        { kind: "image", url: "/api/inbox/media?id=a&key=b" },
      ] },
      { kind: "panel", url: "https://applink.feishu.cn/client/todo/detail?guid=deleted", disabled: true, children: [
        { kind: "text", text: "This task is deleted" },
      ] },
    ],
  }, { convId: "larkx:tasks", msgId: "task-1" });
  const viewIndex = html.indexOf("View More in Tasks");
  const hiddenContentIndex = html.indexOf("im-panel-content");
  assert.ok(viewIndex >= 0 && viewIndex < hiddenContentIndex, "text content must not be aria-hidden");
  assert.match(html, /class="im-panel-link" href="https:\/\/applink\.feishu\.cn\/client\/todo\/view\?tab=assign_to_me"[^>]*>打开链接<\/a>/);
  assert.doesNotMatch(html, /aria-label="View More in Tasks"/);
  assert.match(html, /<div class="im-panel-content" aria-hidden="true">/);
  assert.match(html, /<button type="button" class="im-panel-target" data-im-act="card" data-im-id="complete" data-im-sig="signed" aria-label="执行操作"><\/button>/);
  assert.doesNotMatch(html, />执行操作<\/button>/);
  assert.doesNotMatch(html, /href="https:\/\/applink\.feishu\.cn\/client\/todo\/detail\?guid=deleted"/);
});

test("a panel with nested controls keeps separate actions instead of nesting interactive elements", () => {
  const html = render({ kind: "card", nodes: [{ kind: "panel", url: "https://example.com/panel", children: [
    { kind: "paragraph", children: [{ kind: "link", text: "Inner", url: "https://example.com/inner" }] },
  ] }] });
  assert.match(html, /<div class="im-panel">/);
  assert.match(html, /class="im-panel-link" href="https:\/\/example\.com\/panel"/);
  assert.match(html, /class="" href="https:\/\/example\.com\/inner"/);
  assert.doesNotMatch(html, /im-panel-target/);
});

test("long panel text stays complete and readable while actions without message context stay read-only", () => {
  const action = { kind: "panel", action: "complete", sig: "signed", children: [{ kind: "text", text: "Complete" }] };
  const forwarded = render({ kind: "card", nodes: [action] });
  assert.doesNotMatch(forwarded, /im-panel-target|data-im-id|执行操作/);

  const longText = "重点 " + "长".repeat(260) + " 尾部标记";
  const html = render({ kind: "card", nodes: [{ kind: "panel", url: "https://example.com/task", children: [
    { kind: "markdown", text: "**" + longText + "**" },
  ] }] });
  assert.doesNotMatch(html, /im-panel-target|im-panel-content/);
  assert.ok(html.includes("长".repeat(260) + " 尾部标记"), "full body must remain in the accessible tree");
  assert.match(html, /class="im-panel-link" href="https:\/\/example\.com\/task"/);

  const imageOnly = render({ kind: "card", nodes: [{ kind: "panel", url: "https://example.com/task", children: [
    { kind: "image", url: "/api/inbox/media?id=a&key=b" },
  ] }] });
  assert.match(imageOnly, /im-panel-target/);
  assert.match(imageOnly, /aria-label="打开链接"/);

  const symbolOnly = render({ kind: "card", nodes: [{ kind: "panel", url: "https://example.com/task", children: [
    { kind: "markdown", text: "`*`" },
  ] }] });
  assert.doesNotMatch(symbolOnly, /im-panel-target|im-panel-content/);
  assert.match(symbolOnly, /<code[^>]*>\*<\/code>/, "visible punctuation must not be stripped from text detection");

  let deep = { kind: "text", text: "leaf" };
  for (let i = 0; i < 25; i++) deep = { kind: "group", children: [deep] };
  assert.doesNotMatch(render({ kind: "card", nodes: [{ kind: "panel", url: "https://example.com/deep", children: [deep] }] }), /im-panel-target/);
});

test("post panels with automatically linked text keep the inner link separate", () => {
  const html = render({ kind: "post", nodes: [
    { kind: "panel", url: "https://example.com/panel", children: [
      { kind: "text", text: "See https://example.com/inner" },
    ] },
    { kind: "panel", action: "post_action", sig: "signed", children: [{ kind: "text", text: "Action" }] },
  ] }, { convId: "larkx:tasks", msgId: "post-1" });
  assert.match(html, /class="im-panel-link" href="https:\/\/example\.com\/panel"/);
  assert.match(html, /class="url" href="https:\/\/example\.com\/inner"/);
  assert.doesNotMatch(html, /im-panel-target|data-im-id/);
});

test("maps bracket labels outside code and escapes the label, URL and remaining text", () => {
  const url = "/api/inbox/avatar?id=x&image=frown";
  const lark = { emoji: [{ key: "FROWN", label: "皱眉", url },
    { key: "UNKNOWN", label: "失效", url: "javascript:alert(1)" },
    { key: "QUOTE", label: '示例"<x>', url }] };
  const plain = context.window.duomuInboxEmoji.text;
  const html = plain("这样[皱眉]，`[皱眉]` [未知] [失效]\n```js\n[皱眉]\n```\n[示例\"<x>] <svg>", lark);
  assert.equal((html.match(/class="im-emoji"/g) || []).length, 2);
  assert.match(html, /alt="\[皱眉\]" title="皱眉"/);
  assert.match(html, /id=x&amp;image=frown/);
  assert.match(html, /`\[皱眉\]` \[未知\] \[失效\]/);
  assert.match(html, /```js\n\[皱眉\]\n```/);
  assert.match(html, /title="示例&quot;&lt;x&gt;"/);
  assert.doesNotMatch(html, /javascript:|<svg>/);

  const nodes = [{ kind: "text", text: "[皱眉]" },
    { kind: "code", children: [{ kind: "text", text: "[皱眉]" }] },
    { kind: "code-block", text: "[皱眉]" }];
  const post = render({ kind: "post", nodes }, { lark });
  assert.equal((post.match(/class="im-emoji"/g) || []).length, 1);
  assert.match(post, /<pre><code>\[皱眉\]<\/code><\/pre>/);
  assert.match(render({ kind: "post", nodes: [{ kind: "emoji", text: "皱眉" }] }, { lark }), /class="im-emoji"/);
});

test("post and forwarded message titles and entries use the inline emoji catalog", () => {
  const lark = { emoji: [{ key: "FROWN", label: "皱眉", url: "/api/inbox/avatar?id=frown" }] };
  const post = { kind: "post", title: "发布 [皱眉]" };
  assert.match(render(post, { lark }), /<strong>发布 <img[^>]+alt="\[皱眉\]"/);
  const forward = { kind: "forward", title: "记录 [皱眉]", forward: { entries: [
    { text: "正文 [皱眉] `[皱眉]`" }, { text: "", view: post },
  ] } };
  const preview = render(forward, { lark });
  assert.match(preview, /class="im-forward-title">记录 <img[^>]+alt="\[皱眉\]"/);
  assert.match(preview, /正文 <img[^>]+alt="\[皱眉\]"/);
  const full = forwardView(forward, true, lark);
  assert.match(full, /正文 <img[^>]+alt="\[皱眉\]"/);
  assert.match(full, /<strong>发布 <img[^>]+alt="\[皱眉\]"/);
  assert.match(full, /`\[皱眉\]`/);
});

test("inbox link cards and multi-file attachment groups stretch uniformly without affecting recalled or single-media rows", () => {
  const css = readFileSync(new URL("../../web/inbox-message.css", import.meta.url), "utf8");
  assert.match(css, /\.im-link-card\s*\{[^}]*\bwidth:\s*100%\s*;/);
  assert.match(css, /\.conv-msg\s*>\s*\.conv-body:has\(>\s*\.conv-bubble:not\(\.recalled\)\s+\.im-link-card\)[^}]*\bwidth:\s*100%\s*;/);
  assert.match(css, /\.im-attachments\s*\{[^}]*\bdisplay:\s*grid\s*;[^}]*\bgap:\s*8px\s*;/);
  assert.match(css, /:where\(\.conv-msg\.me\)\s+\.im-attachments\s*\{[^}]*\bjustify-items:\s*end\s*;/);
  assert.match(css, /\.im-attachments:has\(>\s*:is\(\.im-file-row,\s*\.im-file,\s*\.im-audio-block\)\s*~\s*:is\(\.im-file-row,\s*\.im-file,\s*\.im-audio-block\)\)\s*\{[^}]*\bjustify-items:\s*stretch\s*;/);
});

test("link-card metadata renders concise time visually, full time in title/SR, and clean separators without missing-field dots", () => {
  const full = render({
    kind: "post",
    nodes: [{
      kind: "link-card",
      url: "https://docs.example/docx/Doc1",
      text: "接入指南",
      tone: "docx",
      name: "飞书文档",
      meta: "示例作者",
      updated_at: "2026-12-29T07:10:00Z",
    }],
  });
  assert.match(full, /<span class="im-link-seg im-link-type">飞书文档<\/span><span class="im-link-sep" aria-hidden="true">·<\/span><span class="im-link-seg im-link-author" title="示例作者">示例作者<\/span><span class="im-link-sep" aria-hidden="true">·<\/span><time class="im-link-seg im-link-time" datetime="2026-12-29T07:10:00Z" title="更新于 [^"]+" aria-label="更新于 [^"]+"><span class="visually-hidden">更新于 [^<]+<\/span><span class="im-link-time-text" aria-hidden="true">(?!更新于)[^<]+<\/span><\/time>/);
  assert.equal((full.match(/class="im-link-sep"/g) || []).length, 2);

  const noAuthor = render({
    kind: "post",
    nodes: [{
      kind: "link-card",
      url: "https://docs.example/base/Base1",
      text: "跟踪表",
      tone: "bitable",
      name: "多维表格",
      updated_at: "2026-12-29T07:10:00Z",
    }],
  });
  assert.equal((noAuthor.match(/class="im-link-sep"/g) || []).length, 1);
  assert.match(noAuthor, /im-link-type">多维表格<\/span><span class="im-link-sep" aria-hidden="true">·<\/span><time class="im-link-seg im-link-time"/);

  const noTime = render({
    kind: "post",
    nodes: [{
      kind: "link-card",
      url: "https://docs.example/slides/Slide1",
      text: "评审",
      tone: "slides",
      name: "幻灯片",
      meta: "陈明",
    }],
  });
  assert.equal((noTime.match(/class="im-link-sep"/g) || []).length, 1);
  assert.match(noTime, /im-link-type">幻灯片<\/span><span class="im-link-sep" aria-hidden="true">·<\/span><span class="im-link-seg im-link-author" title="陈明">陈明<\/span><\/span>/);
});
