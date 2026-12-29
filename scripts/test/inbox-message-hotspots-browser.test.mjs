import assert from "node:assert/strict";
import { mkdir, readFile, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { demoDir, installDemoRoute } from "./activity-log-browser-harness.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
if (!playwright) throw new Error("Run sh scripts/check.sh --component frontend or set COLLIE_TEST_PLAYWRIGHT.");
const evidence = process.env.DUOMU_MESSAGE_TOOLBAR_EVIDENCE;
let browser;
before(async () => {
  browser = await createRequire(import.meta.url)(playwright).chromium.launch();
});
after(async () => { await browser?.close(); });

const cases = [
  { name: "inbox-desktop", width: 1440, height: 960, theme: "light" },
  { name: "inbox-phone", width: 390, height: 844, theme: "dark", touch: true },
  { name: "workbench-tablet", width: 960, height: 900, theme: "light", touch: true, workbench: true },
];

function richMessages(conv) {
  const at = new Date().toISOString();
  const base = { at, conv: conv.id, sender: "fixture", sender_name: "示例成员" };
  const make = (id, text, view, extra) => ({ ...base, id, text, view, ...extra });
  const original = { kind: "post", nodes: [{ kind: "text", text: "保留的原始消息" }] };
  return [
    make("fixture-topic-first", "第一个话题", { kind: "post", title: "第一个话题", nodes: original.nodes }, { thread_id: "first" }),
    make("fixture-topic-next", "另一个话题", { kind: "post", title: "另一个话题", nodes: original.nodes }, { thread_id: "next" }),
    make("fixture-system", "系统提示", { kind: "system", nodes: [{ kind: "text", text: "成员已加入" }] }),
    make("fixture-recalled", "撤回消息", { kind: "recalled", original }),
    make("fixture-file", "部署附件", { kind: "media", nodes: [
      { kind: "file", text: "部署检查清单.txt", url: "/api/inbox/media?fixture=1" },
    ] }),
    make("fixture-quoted", "收到部署记录", undefined, {
      reply_quote: { message_id: "fixture-file", sender_name: "示例成员", summary: "部署检查清单.txt" },
      reactions: [{ key: "OK", count: 1, names: ["甲"] }, { key: "THUMBSUP", count: 1, names: ["乙"] }],
    }),
    make("fixture-forward", "转发记录", { kind: "forward", forward: {
      type: "messages", count: 1, entries: [{ sender_name: "测试员", text: "联调已完成" }],
    } }),
    make("fixture-calendar", "日程卡片", {
      kind: "calendar", title: "发布确认", start: at, status: "accept", action: "fixture", sig: "fixture",
    }),
  ];
}

async function installRichFixture(context) {
  const demo = await readFile(join(demoDir, "demo.js"), "utf8");
  await context.route("http://collie-test.local/demo.js", route => route.fulfill({
    contentType: "application/javascript",
    body: demo + `
;(() => {
  const fetchDemo = window.fetch.bind(window);
  window.fetch = async (input, init) => {
    const url = new URL(input, location.href);
    const response = await fetchDemo(input, init);
    if (url.pathname !== "/api/inbox/conv" || url.searchParams.get("id") !== "larkx:oc_5" ||
        url.searchParams.has("preview") || init?.method === "POST") return response;
    const detail = await response.json();
    return Response.json({ ...detail, lark: { topic_mode: true }, msgs: (${richMessages})(detail.conv) });
  };
})();
`,
  }));
}

async function openInbox(t, { width, height, theme, touch, workbench, rich }) {
  const context = await browser.newContext({
    viewport: { width, height }, deviceScaleFactor: 2, serviceWorkers: "block",
    hasTouch: touch, isMobile: touch, locale: "zh-CN", reducedMotion: "reduce",
  });
  t.after(() => context.close());
  await context.addInitScript(theme => localStorage.setItem("duomu.theme", JSON.stringify(theme)), theme);
  await installDemoRoute(context);
  if (rich) await installRichFixture(context);
  const page = await context.newPage();
  page.setDefaultTimeout(8000);
  const errors = [];
  page.on("pageerror", error => errors.push(error.message));
  page.on("console", message => { if (message.type() === "error") errors.push(message.text()); });
  await page.goto("http://collie-test.local/" + (workbench ? "#/wb/_/messages" : "#/auto/inbox"));
  if (workbench) await page.locator(".conv-back:visible").click();
  await page.locator('.inbox-row[data-conv="larkx:oc_5"]').click();
  return { page, errors, list: page.locator(".conv-msgs:visible") };
}

for (const { name, width, height, theme, touch = false, workbench = false } of cases) {
  test(`${name}: group receipts stay in their own row and open independently`, async t => {
    const { page, errors, list } = await openInbox(t, { width, height, theme, touch, workbench });
    const first = list.locator('[data-msg-id="receipt-full"] [data-lark-readers]');
    const second = list.locator('[data-msg-id="receipt-part"] [data-lark-readers]');
    await first.waitFor();
    await page.evaluate(() => document.fonts.ready);
    await first.evaluate(node => node.closest(".conv-msg").scrollIntoView({ block: "center" }));

    const geometry = await first.evaluate(receipt => {
      const row = receipt.closest(".conv-msg");
      const next = row.nextElementSibling;
      const rect = receipt.getBoundingClientRect();
      const rowRect = row.getBoundingClientRect();
      const nextRect = next.getBoundingClientRect();
      const bubbleRect = row.querySelector(".conv-bubble").getBoundingClientRect();
      const owns = (x, y) => receipt.contains(document.elementFromPoint(x, y));
      const x = rect.left + rect.width / 2;
      const af = getComputedStyle(receipt, "::after");
      const hasAf = af.content && af.content !== "none" && af.position === "absolute";
      const hitW = Math.max(rect.width, hasAf ? (parseFloat(af.width) || 0) : 0);
      const hitH = Math.max(rect.height, hasAf ? (parseFloat(af.height) || 0) : 0);
      return {
        size: [rect.width, rect.height],
        hitSize: [hitW, hitH],
        gap: nextRect.top - rowRect.bottom,
        bubbleGap: rect.left - bubbleRect.right,
        ownsNextRow: owns(x, nextRect.top + 1),
        ownsPreviousRow: owns(x, rowRect.top - 1),
        edgeHits: [
          owns(rect.left + 1, rect.top + rect.height / 2),
          owns(rect.right - 1, rect.top + rect.height / 2),
          owns(x, rect.top + 1),
          owns(x, rect.bottom - 1),
        ],
        overflow: Math.max(row.closest(".conv-msgs").scrollWidth - row.closest(".conv-msgs").clientWidth,
          document.documentElement.scrollWidth - innerWidth),
      };
    });
    if (evidence) {
      await mkdir(evidence, { recursive: true });
      await page.screenshot({ path: join(evidence, name + ".png") });
    }

    const dialog = page.locator(".lark-receipt-panel[open]");
    const labels = [];
    for (const receipt of [first, second]) {
      const box = await receipt.boundingBox();
      const x = box.x + box.width / 2, y = box.y + 1;
      if (touch) await page.touchscreen.tap(x, y);
      else await page.mouse.click(x, y);
      await dialog.locator(".lark-receipt-columns").waitFor();
      labels.push(await dialog.locator(".lark-menu-head b").textContent());
      await dialog.locator("[data-receipt-close]").click();
    }
    if (evidence) {
      await writeFile(join(evidence, name + ".json"), JSON.stringify({ ...geometry, labels, errors }, null, 2) + "\n");
    }

    assert.deepEqual(geometry.size, [32, 32]);
    if (touch) assert.ok(geometry.hitSize[1] >= 38, `touch receipt row-safe hitH >= 38: ${JSON.stringify(geometry)}`);
    assert.ok(geometry.gap >= 0 && geometry.bubbleGap >= 4, JSON.stringify(geometry));
    assert.ok(!geometry.ownsNextRow && !geometry.ownsPreviousRow, JSON.stringify(geometry));
    assert.ok(geometry.edgeHits.every(Boolean), JSON.stringify(geometry));
    assert.equal(geometry.overflow, 0);
    assert.deepEqual(labels, ["已读 15 · 未读 0", "已读 6 · 未读 9"]);
    assert.deepEqual(errors, []);
  });

  test(`${name}: rich message actions keep independent targets`, async t => {
    const { page, errors, list } = await openInbox(t, { width, height, theme, touch, workbench, rich: true });
    const rows = list.locator("[data-msg-id]");
    await rows.last().waitFor();
    await page.evaluate(() => document.fonts.ready);
    const gap = await rows.evaluateAll(elements => Math.min(...elements.slice(1).map((row, index) =>
      row.getBoundingClientRect().top - elements[index].getBoundingClientRect().bottom)));
    const overflow = await list.evaluate(node =>
      Math.max(node.scrollWidth - node.clientWidth, document.documentElement.scrollWidth - innerWidth));
    const actions = list.locator(".lark-topic-acts button, .lark-inbox-reaction, button.lark-message-quote, .im-file-preview, .im-file-dl, .im-cal-foot > .pick, .im-forward");
    const geometry = [];
    for (const action of await actions.all()) {
      geometry.push(await action.evaluate(node => {
        node.scrollIntoView({ block: "center" });
        const rect = node.getBoundingClientRect();
        const owns = (x, y) => node.contains(document.elementFromPoint(x, y));
        const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2;
        let hitW = rect.width, hitH = rect.height;
        for (const p of ["::after", "::before"]) {
          const ps = getComputedStyle(node, p);
          if (ps.content && ps.content !== "none" && ps.position === "absolute" && ps.pointerEvents !== "none") {
            hitW = Math.max(hitW, parseFloat(ps.width) || 0);
            hitH = Math.max(hitH, parseFloat(ps.height) || 0);
          }
        }
        return { label: node.textContent.trim() || node.getAttribute("aria-label"), size: [rect.width, rect.height], hitSize: [hitW, hitH],
          hits: [owns(x, y), owns(x, rect.top + 2), owns(rect.right - 2, y), owns(x, rect.bottom - 2), owns(rect.left + 2, y)],
        };
      }));
    }
    const forward = list.locator(".im-forward");
    if (touch) await forward.tap();
    else await forward.click();
    const detail = page.locator(".im-forward-dialog[open]");
    await detail.getByText("联调已完成").waitFor();
    await detail.locator("[data-lark-forward-close]").click();
    if (evidence) {
      await mkdir(evidence, { recursive: true });
      await page.screenshot({ path: join(evidence, name + "-rich.png") });
      await writeFile(join(evidence, name + "-rich.json"), JSON.stringify({ gap, overflow, geometry, errors }, null, 2) + "\n");
    }
    assert.ok(gap >= 0);
    assert.equal(overflow, 0);
    for (const id of ["fixture-recalled", "fixture-system"]) {
      const row = list.locator(`[data-msg-id="${id}"]`);
      assert.equal(await row.locator("[data-lark-message], button, a").count(), 0);
    }
    assert.ok(geometry.length >= 12);
    for (const control of geometry) {
      assert.ok(control.size[0] >= 31 && control.size[1] >= 25 && control.hits.every(Boolean), JSON.stringify(control));
      if (touch) {
        assert.ok(control.hitSize[1] >= 43.9, `touch action vertical hit >= 44px: ${JSON.stringify(control)}`);
      } else {
        assert.ok(control.size.every(dimension => dimension >= 32), JSON.stringify(control));
      }
    }
    assert.deepEqual(errors, []);
  });
}
