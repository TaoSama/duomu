// assertTappable itself: it passes a control that really takes taps over 44px, and
// fails one that only its styles say does.
import assert from "node:assert/strict";
import { createRequire } from "node:module";
import { after, before, test } from "node:test";
import { assertTappable } from "./touch-hit-assert.mjs";

const playwright = process.env.COLLIE_TEST_PLAYWRIGHT;
const GROWN = "<style>button{position:absolute;left:100px;top:100px;width:32px;height:32px;padding:0;border:0}button::after{content:'';position:absolute;inset:-6px 0}</style>";
const COVER = '<div style="position:fixed;inset:0;background:#fff"></div>';

let browser, page;
before(async () => {
  if (!playwright) return;
  browser = await createRequire(import.meta.url)(playwright).chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined });
  page = await browser.newPage({ viewport: { width: 390, height: 844 } });
});
after(async () => { await browser?.close(); });

const tap = async (html) => {
  await page.setContent(`<!doctype html><body>${html}</body>`);
  return assertTappable(page.locator("button"), "button");
};

const TAPPABLE = {
  "a button drawn 44px tall": '<button style="width:44px;height:44px"></button>',
  "a 32px button that reaches further": `${GROWN}<button></button>`,
  "a button that has to be scrolled to": `${GROWN}<div style="position:relative;height:3000px"><button style="top:2500px"></button></div>`,
};
const NOT_TAPPABLE = {
  "a 32px button that reaches no further": '<button style="width:32px;height:32px;padding:0;border:0"></button>',
  "a button that something covers completely": `${GROWN}<button></button>${COVER}`,
  "a button outside the screen": `${GROWN}<button style="position:fixed;left:-200px"></button>`,
  "a button whose neighbour takes its upper half": `${GROWN}<button></button><div style="position:absolute;left:0;top:60px;width:390px;height:56px;background:#fff"></div>`,
  "a tall sliver": '<button style="width:12px;height:44px;padding:0;border:0"></button>',
};
for (const [name, html] of Object.entries(TAPPABLE)) test(`tappable: ${name}`, { skip: !playwright }, () => tap(html));
for (const [name, html] of Object.entries(NOT_TAPPABLE)) test(`not tappable: ${name}`, { skip: !playwright }, () => assert.rejects(tap(html), { code: "ERR_ASSERTION" }));
