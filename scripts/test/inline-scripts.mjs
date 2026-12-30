// The page loads about 280 scripts, and fetching each one took nearly half of
// every page open in a browser suite. This gives suites the same page with the
// scripts already inside it. They still run one by one in the same order, and
// sourceURL keeps their names in stack traces. Each one empties its element when
// it is done, so a search through the page's text does not find source code.
// Suites that watch the page while it loads should keep the original page.
import { readFileSync } from "node:fs";
import path from "node:path";

// Suites serve their own version of these, so they stay separate requests.
const REPLACED_BY_SUITES = new Set(["app-modules.js", "app-thread-keep.js", "demo.js", "machine-monitor-demo.js"]);
// Text that would end the element early, or a script that asks where it came from.
const NEEDS_OWN_FILE = /<\/script|<!--|\bcurrentScript\b/i;
export const CLEAR = "\n;document.currentScript.textContent = \"\";\n";
const pages = new Map();

export function pageWithScripts(dir) {
  if (!pages.has(dir)) {
    const read = (name) => readFileSync(path.join(dir, name), "utf8");
    pages.set(dir, read("index.html").replace(/<script src="(\/?([\w./-]+\.js))"><\/script>/g, (tag, src, name) => {
      const source = REPLACED_BY_SUITES.has(name) ? "" : read(name);
      return !source || NEEDS_OWN_FILE.test(source) ? tag : `<script data-from="${src}">${source}${CLEAR}//# sourceURL=${src}\n</script>`;
    }));
  }
  return pages.get(dir);
}
