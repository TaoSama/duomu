// Prints the font the test browser draws the app's Chinese text with, so the gate
// can tell when a computer measures other letters than CI does.
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const { values, positionals } = parseArgs({ allowPositionals: true, options: { help: { type: "boolean", short: "h" } } });
if (values.help || positionals.length) {
  console.log("usage: COLLIE_TEST_PLAYWRIGHT=DIR node scripts/test/cjk-font.mjs");
  process.exit(values.help ? 0 : 2);
}
const { chromium } = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
const browser = await chromium.launch({ executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined, args: ["--no-sandbox"] });
try {
  const page = await browser.newPage();
  await page.setContent('<!doctype html><html lang="zh-CN"><body><p>中文字体</p></body></html>');
  await page.addStyleTag({ path: fileURLToPath(new URL("../../web/app.css", import.meta.url)) });
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("DOM.enable");
  await cdp.send("CSS.enable");
  const { root } = await cdp.send("DOM.getDocument");
  const { nodeId } = await cdp.send("DOM.querySelector", { nodeId: root.nodeId, selector: "p" });
  const { fonts } = await cdp.send("CSS.getPlatformFontsForNode", { nodeId });
  console.log(fonts.map((font) => font.familyName).join(", "));
} finally { await browser.close(); }
