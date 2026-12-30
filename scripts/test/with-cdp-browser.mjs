// Runs one test file against a Chromium it can connect to, for suites that take
// an endpoint in COLLIE_TEST_CDP. What follows -- goes to node --test.
import { spawn } from "node:child_process";
import { createRequire } from "node:module";
import { createServer } from "node:net";
import { parseArgs } from "node:util";

const { values, positionals } = parseArgs({ allowPositionals: true, options: { help: { type: "boolean", short: "h" } } });
const [file, ...options] = positionals;
if (values.help || !file) {
  console.log("usage: node scripts/test/with-cdp-browser.mjs FILE [-- NODE_TEST_OPTIONS]");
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
const run = spawn(process.execPath, ["--test", ...options, file], {
  stdio: "inherit", env: { ...process.env, COLLIE_TEST_CDP: `http://127.0.0.1:${port}` },
});
const code = await new Promise((resolve) => run.on("close", resolve));
await browser.close();
process.exit(code ?? 1);
