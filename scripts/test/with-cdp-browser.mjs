// Runs one test file against a Chromium it can connect to, for suites that take
// an endpoint in COLLIE_TEST_CDP: node scripts/test/with-cdp-browser.mjs FILE
import { spawn } from "node:child_process";
import { createRequire } from "node:module";
import { createServer } from "node:net";
import { parseArgs } from "node:util";

const { values, positionals } = parseArgs({ allowPositionals: true, options: { help: { type: "boolean", short: "h" }, "test-timeout": { type: "string", default: "Infinity" } } });
if (values.help || positionals.length !== 1) {
  console.log("usage: node scripts/test/with-cdp-browser.mjs [--test-timeout=MS] FILE");
  process.exit(values.help ? 0 : 2);
}
const { chromium } = createRequire(import.meta.url)(process.env.COLLIE_TEST_PLAYWRIGHT || "playwright");
const port = await new Promise((resolve) => {
  const probe = createServer().listen(0, "127.0.0.1", () => {
    const { port: free } = probe.address();
    probe.close(() => resolve(free));
  });
});
const browser = await chromium.launch({
  executablePath: process.env.COLLIE_TEST_CHROMIUM || undefined,
  args: ["--no-sandbox", `--remote-debugging-port=${port}`],
});
await browser.newPage(); // Some suites attach to a page that is already open.
const run = spawn(process.execPath, ["--test", "--test-force-exit", `--test-timeout=${values["test-timeout"]}`, positionals[0]], {
  stdio: "inherit", env: { ...process.env, COLLIE_TEST_CDP: `http://127.0.0.1:${port}` },
});
const code = await new Promise((resolve) => run.on("close", resolve));
await browser.close();
process.exit(code ?? 1);
