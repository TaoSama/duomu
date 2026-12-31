// What is typed or attached on the Today page is never lost or sent twice, whatever fails meanwhile.
import assert from "node:assert/strict";
import { test } from "node:test";
import {
  BAD, DELIVERED, FILE_BODY, FILE_CHIP, KINDS, LATER, OPEN_MS, box, browser, compose, empty, later, lossPage,
  message, pause, playwrightPath, press, received, reload, startMockHub, typeLater, unsent,
} from "./today-capture-harness.mjs";

const LOSS_CASES = {
  "typing while it goes out": async ({ hub, page, net, kind }) => {
    net.say = "hold";
    await compose(page, kind);
    await press(page);
    await typeLater(page);
    assert.deepEqual(await box(page), later);
    net.release("say");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
    await reload(page);
    assert.deepEqual(await box(page), later);
  },
  "typing while the file uploads": { only: "file", run: async ({ hub, page, net, kind }) => {
    net.upload = "hold";
    await compose(page, kind, { settle: false });
    await press(page);
    await typeLater(page);
    assert.deepEqual(await box(page), later);
    net.release("upload");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
    await reload(page);
    assert.deepEqual(await box(page), later);
  } },
  "attachment check fails": { only: "file", run: async ({ hub, page, net, kind }) => {
    await compose(page, kind);
    await reload(page); // restored files are checked before they go out
    net.head = "fail";
    await press(page);
    await page.waitForSelector(`${FILE_CHIP}.err`);
    await typeLater(page);
    const kept = unsent(kind);
    kept.text += LATER;
    assert.deepEqual(await box(page), kept);
    await reload(page);
    assert.deepEqual(await box(page), kept);
    assert.deepEqual(received(hub), []);
    net.head = "";
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [{ text: kept.text, files: [FILE_BODY] }]);
    assert.deepEqual(await box(page), empty);
  } },
  "attachment check fails after typing on": { only: "file", run: async ({ hub, page, net, kind }) => {
    await compose(page, kind);
    await reload(page);
    net.head = "hold";
    await press(page);
    await typeLater(page);
    assert.deepEqual(await box(page), later);
    net.head = "fail";
    // The held check goes on to a hub that has the file; make it say otherwise.
    hub.setFileHeadOverrideStatus(503);
    net.release("head");
    await page.waitForSelector(`${FILE_CHIP}.err`);
    assert.deepEqual(await box(page), unsent(kind, LATER));
    await reload(page);
    assert.deepEqual(await box(page), unsent(kind, LATER));
    assert.deepEqual(received(hub), []);
    await page.click("[data-wb-cap-file-rm]");
    await reload(page);
    assert.deepEqual(await box(page), { text: unsent(kind, LATER).text, files: [] }, "a removed file stays removed");
  } },
  "upload fails": { only: "file", run: async ({ hub, page, net, kind }) => {
    net.upload = "refuse";
    await compose(page, kind);
    await page.waitForSelector(`${FILE_CHIP}.err`);
    await press(page); // tries once more, and fails again
    await page.waitForSelector(`${FILE_CHIP}.err`);
    await typeLater(page);
    const kept = unsent(kind);
    kept.text += LATER;
    assert.deepEqual(await box(page), kept);
    await reload(page);
    assert.deepEqual(await box(page), kept);
    assert.deepEqual(received(hub), []);
    net.upload = "";
    await page.click("[data-wb-cap-file-retry]");
    await page.waitForSelector(`${FILE_CHIP}:not(.err):not(.busy)`);
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [{ text: kept.text, files: [FILE_BODY] }]);
  } },
  "send refused": async ({ hub, page, net, kind }) => {
    net.say = "refuse";
    await compose(page, kind);
    await press(page);
    await page.waitForSelector(BAD);
    await typeLater(page);
    await reload(page);
    assert.deepEqual(await box(page), later);
    assert.deepEqual(received(hub), []);
    await page.click("[data-wb-cap-edit]");
    await page.waitForFunction(() => document.querySelector(".wb-cap-wrap").dataset.capMode === "editing");
    assert.deepEqual(await box(page), unsent(kind, LATER));
    await reload(page);
    assert.deepEqual(await box(page), unsent(kind, LATER));
    net.say = "";
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind, LATER)]);
  },
  "send refused, then another one sent": async ({ hub, page, net, kind }) => {
    net.say = "refuse";
    await compose(page, kind);
    await press(page);
    await page.waitForSelector(BAD);
    net.say = "";
    await typeLater(page);
    await press(page);
    await page.waitForSelector(DELIVERED);
    await reload(page);
    assert.deepEqual(received(hub), [{ text: LATER, files: [] }]);
    await page.goto(`${hub.url}/#/collie`, { timeout: OPEN_MS });
    net.say = "slow";
    await page.click('#super-thread [data-receipt-action="retry"]');
    // The button goes as soon as the retry starts. The message gets its id from the hub's answer.
    await page.waitForFunction(() => {
      const sent = [...document.querySelectorAll("#super-thread .msg[data-id]")].filter((el) => el.dataset.id && el.closest(".mine"));
      return sent.length === 2 && !document.querySelector('#super-thread [data-receipt-action="retry"]');
    });
    assert.deepEqual(received(hub), [{ text: LATER, files: [] }, message(kind)]);
  },
  "no answer in time, never arrived": { timeout: 500, run: async ({ hub, page, net, kind }) => {
    net.say = "hang";
    await compose(page, kind);
    await press(page);
    await typeLater(page);
    await page.waitForSelector(BAD);
    assert.deepEqual(await box(page), later);
    await reload(page);
    assert.deepEqual(await box(page), later);
    net.say = "";
    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
  } },
  "no answer in time, had arrived": { timeout: 500, run: async ({ hub, page, net, kind }) => {
    net.say = "lose";
    await compose(page, kind);
    await press(page);
    await typeLater(page);
    await page.waitForSelector(DELIVERED); // the event stream confirms it
    await pause(700);
    await reload(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
  } },
  "reload while the file uploads": { only: "file", run: async ({ hub, page, net, kind }) => {
    net.upload = "hang";
    await compose(page, kind, { settle: false });
    await press(page);
    await typeLater(page);
    net.upload = "";
    await reload(page);
    await page.waitForSelector(`${FILE_CHIP}:not(.busy)`);
    assert.deepEqual(await box(page), unsent(kind, LATER));
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind, LATER)]);
  } },
  "reload while it goes out": async ({ hub, page, net, kind }) => {
    net.say = "hang";
    await compose(page, kind);
    await press(page);
    await typeLater(page);
    await reload(page);
    await page.waitForSelector(BAD);
    assert.deepEqual(await box(page), later);
    net.say = "";
    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
  },
  "another topic in the main chat": async ({ hub, page, net, kind }) => {
    net.say = "refuse";
    await compose(page, kind);
    await press(page);
    await page.waitForSelector(BAD);
    await typeLater(page);
    await page.evaluate(() => { location.hash = "#/collie"; });
    for (const text of ["一", "二"]) hub.pushEntry({ role: "collie", text, topic: "别的话题" });
    const chip = page.locator('#ptx-bar [data-ptx-filter="别的话题"]').first();
    await chip.waitFor({ state: "attached" });
    await chip.dispatchEvent("click");
    await page.waitForSelector('#ptx-bar [data-ptx-filter="别的话题"][aria-pressed="true"], #ptx-bar .on[data-ptx-filter="别的话题"]', { state: "attached" });
    await page.evaluate(() => { location.hash = "#/wb"; });
    await page.waitForSelector(BAD);
    assert.deepEqual(await box(page), later);
    net.say = "";
    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
  },
  "collapsed while it goes out, then opened": async ({ hub, page, net, kind }) => {
    net.say = "hold";
    await compose(page, kind);
    await press(page);
    await page.click("[data-wb-cap-collapse]");
    await page.waitForSelector("[data-wb-cap-open]");
    net.say = "refuse";
    hub.setFailNextSay(true, 400);
    net.release("say");
    await pause(300);
    assert.equal(await page.locator("[data-wb-cap-open]").count(), 1, "a failure does not open it again");
    await reload(page);
    await page.click("[data-wb-cap-open]");
    await page.waitForSelector(BAD);
    net.say = "";
    await page.click("[data-wb-cap-retry]");
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), empty);
  },
  "collapsed and opened with an unsent draft": async ({ hub, page, kind }) => {
    await compose(page, "text");
    await press(page);
    await page.waitForSelector(DELIVERED);
    await compose(page, kind);
    await page.click("[data-wb-cap-collapse]");
    assert.deepEqual(await box(page), unsent(kind));
    await reload(page);
    assert.deepEqual(await box(page), unsent(kind));
    await press(page);
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message("text"), message(kind)]);
  },
  "another page while it goes out": async ({ hub, page, net, kind }) => {
    net.say = "hold";
    await compose(page, kind);
    await press(page);
    await typeLater(page);
    await page.evaluate(() => { location.hash = "#/collie"; });
    await page.waitForSelector("#v-duomu:not([hidden])");
    net.release("say");
    await pause(300);
    await page.evaluate(() => { location.hash = "#/wb"; });
    await page.waitForSelector(DELIVERED);
    assert.deepEqual(received(hub), [message(kind)]);
    assert.deepEqual(await box(page), later);
  },
  "two tabs": async ({ hub, page, context, kind }) => {
    const { page: other } = await lossPage(hub, { context });
    await compose(page, kind);
    await pause(400);
    await other.bringToFront();
    if (await other.locator("[data-wb-cap-open]").count()) await other.click("[data-wb-cap-open]");
    assert.deepEqual(await box(other), unsent(kind), "the other tab shows the same draft");
    await typeLater(other);
    const both = unsent(kind);
    both.text += LATER;
    await pause(200);
    assert.deepEqual(await box(page), both, "and what it adds comes back");
    await press(page);
    await page.waitForSelector(DELIVERED);
    await pause(300);
    assert.deepEqual(received(hub), [{ text: both.text, files: message(kind).files }]);
    assert.deepEqual(await box(page), empty);
    assert.deepEqual(await box(other), empty);
    for (const tab of [page, other]) {
      await reload(tab);
      assert.deepEqual(await box(tab), empty);
    }
  },
  "two tabs, one typing while the other sends": async ({ hub, page, net, context, kind }) => {
    net.say = "hold";
    const { page: other } = await lossPage(hub, { context });
    await compose(page, kind);
    await press(page);
    await pause(300);
    await other.bringToFront();
    await other.click("[data-wb-cap-open]");
    await typeLater(other);
    await typeLater(page, "这边也打");
    net.release("say");
    await page.waitForSelector(DELIVERED);
    await pause(300);
    assert.deepEqual(received(hub), [message(kind)]);
    for (const tab of [page, other]) {
      const { text } = await box(tab);
      assert.ok(text.includes(LATER) && text.includes("这边也打"), `both kept, got: ${text}`);
    }
  },
};

// Every cell has its own hub and browser context, so a few run side by side.
test("no loss", { skip: !playwrightPath, concurrency: 3 }, async (t) => {
  const cells = Object.entries(LOSS_CASES).flatMap(([name, spec]) => Object.keys(KINDS)
    .filter((kind) => spec.only !== "file" || KINDS[kind].file)
    .map((kind) => ({ name, kind, run: spec.run || spec, timeout: spec.timeout || 0 })));
  await Promise.all(cells.map(({ name, kind, run, timeout }) => t.test(`${name} · ${kind}`, { timeout: 30_000 }, async () => {
    const hub = await startMockHub();
    const opened = await lossPage(hub, { timeout });
    try {
      await run({ hub, kind, ...opened });
    } finally {
      await opened.context.close();
      await hub.close();
    }
  })));
});
