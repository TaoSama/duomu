import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

// :has() guards.
//
// The browser keeps one invalidation set for every :has() rule in the page and
// applies it to each ancestor that carries a :has(). On a page shell (html,
// body, .main, #app, a chat view, its thread, the sidebar) that means any small
// change, such as one new message, restyles everything inside. Such states
// therefore live in a class that the code changing the state sets, and :has()
// stays on a component.

const webDir = new URL("../../web/", import.meta.url);
const SHELL = /(?:^|[^\w.#-])(?:html|body)(?![\w-])|:root(?![\w-])|\.(?:app|main|viewer|side-scroll|thread)(?![\w-])|#(?:app|v-duomu|v-ext|detail|super-thread|run-thread|thread|x-thread)(?![\w-])/;

function normalizeSelector(s) {
  return s.replace(/\s+/g, " ").trim();
}

// Split on the given characters outside (...) and [...] only.
function splitTopLevel(text, separators) {
  const parts = [""];
  let depth = 0;
  for (const ch of text) {
    if (ch === "(" || ch === "[") depth += 1;
    else if (ch === ")" || ch === "]") depth -= 1;
    if (depth === 0 && separators.includes(ch)) parts.push("");
    else parts[parts.length - 1] += ch;
  }
  return parts.map(normalizeSelector).filter(Boolean);
}

const selectorList = (text) => splitTopLevel(text, ",");
const compounds = (selector) => splitTopLevel(selector, " >+~");

// Separate a compound into its own text and its functional pseudo-classes:
// `.a:is(.b, .c):hover` -> { own: ".a:hover", calls: [{ name: "is", args: ".b, .c" }] }
function parseCompound(compound) {
  const calls = [];
  let own = "", depth = 0;
  for (const ch of compound) {
    if (ch === "(" && depth++ === 0) {
      const name = own.match(/:([\w-]*)$/)?.[1] ?? "";
      own = own.slice(0, own.length - name.length - 1);
      calls.push({ name, args: "" });
    } else if (ch === ")" && --depth === 0) continue;
    else if (depth > 0) calls.at(-1).args += ch;
    else own += ch;
  }
  return { own, calls };
}

const isMatchesAny = ({ name }) => name === "is" || name === "where";

// Does this compound match a page shell element?
function matchesShell(compound) {
  const { own, calls } = parseCompound(compound);
  return SHELL.test(own) || calls.filter(isMatchesAny)
    .some(({ args }) => selectorList(args).some((s) => matchesShell(compounds(s).at(-1))));
}

// Is a :has() evaluated on a page shell element anywhere in this selector?
function hasOnShell(selector) {
  return compounds(selector).some((compound) =>
    (matchesShell(compound) && carriesHas(compound)) ||
    parseCompound(compound).calls.some(({ args }) => selectorList(args).some(hasOnShell)));
}

// Is a :has() evaluated on the element this compound matches, directly or
// through :not() / :is() / :where()?
function carriesHas(compound) {
  return parseCompound(compound).calls.some(({ name, args }) => name === "has" ||
    (["is", "where", "not"].includes(name) && selectorList(args).some((s) => carriesHas(compounds(s).at(-1)))));
}

// Does every element this compound can match have a known class, id or
// attribute? One unnamed :is() branch is enough to make the target "anything",
// and a bare tag such as span is nearly as wide.
function namesTarget(compound) {
  const { own, calls } = parseCompound(compound);
  return /[.#[]/.test(own) || calls.filter(isMatchesAny)
    .some(({ args }) => selectorList(args).every((s) => namesTarget(compounds(s).at(-1))));
}

// Does a :has() on another element decide whether an unnamed element matches?
function hasReachesAnything(selector) {
  const parts = compounds(selector);
  return parts.slice(0, -1).some((c) => c.includes(":has(")) && !namesTarget(parts.at(-1));
}

// Does a :has() anywhere in this selector look at a dispatch row's state?
function hasLooksAtState(selector) {
  return compounds(selector).some((compound) => parseCompound(compound).calls.some(({ name, args }) =>
    (name === "has" && /\.wstate(?![\w-])/.test(args)) || selectorList(args).some(hasLooksAtState)));
}

function selectorsIn(css) {
  // Comments and attribute values can hold any text, so they go first. What is
  // left has no braces inside a prelude: each match is one rule or at-rule.
  const bare = css.replace(/\/\*[\s\S]*?\*\/|("|')(?:\\[\s\S]|(?!\1)[^\\])*\1/g, (text, quote) => quote ? '""' : " ")
    .replace(/\[\s*([\w|-]+)[^\]]*\]/g, "[$1]")
    .replace(/:has\(/gi, ":has(");
  return [...bare.matchAll(/([^{};]+)\{/g)]
    .flatMap((m) => m[1].trim().startsWith("@") ? [] : selectorList(m[1]));
}
const parsed = (selector) => selectorsIn(`${selector} {}`)[0];

function offenders(predicate) {
  return readdirSync(webDir).filter((name) => name.endsWith(".css")).sort().flatMap((name) =>
    selectorsIn(readFileSync(new URL(name, webDir), "utf8")).filter(predicate).map((s) => `${name}: ${s}`));
}

test("no :has() is evaluated on a page shell element", () => {
  assert.deepEqual(offenders(hasOnShell), [],
    "set a class where the state changes instead, for example body.view-duomu or body.has-update");
});

test(":has() rules name their target so one of them cannot restyle the whole page", () => {
  assert.deepEqual(offenders(hasReachesAnything), []);
});

test("the shell guard sees every way to put :has() on a shell element", () => {
  for (const selector of [
    "html:has(.x) .y",
    ":root:has(.x)",
    "body:has(> #update-bar) .decided",
    "body.mob-5tab:has(.x) .y",
    "body:not(:has(.x)) .y",
    "body.a:not(.b):not(:has(.x)) .y",
    ".main:has(> .x) > .y",
    "body.a .main:has(> .x) > .y",
    "#app.has-file:has(.x) ~ .y",
    ".app:has(.x) .y",
    "body:HAS(.x) .y",
    'body[data-a="]"]:has(.x) .y',
    "#v-duomu:has(.x) .y",
    "#v-duomu > .viewer:has(~ .x) #super-thread",
    "#thread:has(> .x)",
    ".side-scroll:has(.x) > .y",
    ".thread:has(> .x) + .y",
    ".viewer > .thread:not(:has(.x))",
    ":is(body, .z):has(.x) .y",
    ".y:not(body:has(.x) *)",
  ]) assert.equal(hasOnShell(parsed(selector)), true, selector);
  for (const selector of [
    "body.mob-5tab .card:has(.x)",
    "#v-duomu > .d-head:has(~ .x)",
    "#app.has-file ~ .toasts:has(.for-file)",
    ".main-row:has(.x)",
    "#super-thread .event:has(> .x)",
    ".card:has(.main)",
    ".tbody:has(.x)",
    "#app-menu:has(.x)",
    ".app-menu:has(.x)",
    ".thread-empty:has(.x)",
    ".thread > .msg:has(.x)",
    'body[title=":has(.x)"] .y',
    '.card[href="#app"]:has(.x)',
    ".card[data-view=body]:has(.x)",
    '.card[title="a, body:has(.x) {"] .y',
    ":is(.main .card):has(.x)",
  ]) assert.equal(hasOnShell(parsed(selector)), false, selector);
});

test("the target guard tells named targets from ones that match anything", () => {
  for (const selector of [
    ".a:has(.b) > *",
    ".a:has(.b) :not(.c)",
    ".a:has(.b) > :last-child",
    ".a:has(.b) > :nth-child(1 of .c)",
    ".a:has(.b) > :is(.ok, :last-child)",
    ".a:has(.b) > :lang(en)",
    ".a:has(.b) > ::before",
    ".a:HAS(.b) > *",
    ".a:has(.b) > span:nth-child(3)",
    ".a:has(.b) > :is(p, .c)",
  ]) assert.equal(hasReachesAnything(parsed(selector)), true, selector);
  for (const selector of [
    ".a:has(.b)",
    ".a > :not(:has(.b))",
    ".a:has(.b) > [hidden]",
    '.a[title=":has(.b)"] > *',
    ".a:has(.b) > .c:not(.d)",
    ".a:has(.b) > .c:lang(en)",
    ".a:has(.b) > button.c",
    ".a:has(.b) > :is(.ok, button[hidden])",
    ".a:has(.b) > :where( .c, #d)",
    ".a:has(.b) > :is(.ok, :last-child):is(.c, .d)",
  ]) assert.equal(hasReachesAnything(parsed(selector)), false, selector);
});

test("dispatch rows carry their state as a class", () => {
  assert.deepEqual(offenders(hasLooksAtState), [], "use .event.has-state");
  for (const selector of [
    ".event:has(> .wstate)",
    ".event:has(> :is(.x) .wstate)",
    ".event:has(> :is(.x, .wstate))",
    ".event:not(:has(> .wstate)) .y",
    ":is(.z, .event:has(.x:not(.y) ~ .wstate)) .y",
  ]) assert.equal(hasLooksAtState(parsed(selector)), true, selector);
  for (const selector of [
    ".event.has-state > .wstate",
    ".event:has(> .wstate-note)",
    ".event:has(.x) .wstate",
    ".event:has(.x):not(.wstate)",
    '.event:has([title=".wstate"])',
  ]) assert.equal(hasLooksAtState(parsed(selector)), false, selector);
});

test("quote-note focus hides the header through the sibling-scoped selector", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/app-chat-quotes.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes(".d-head:has(~ #super-composer .qd-note:focus)"),
    "d-head must own the :has() and reach the composer via a sibling combinator",
  );
  assert.ok(
    css.includes(".chat-quotes-draft:has(.qd-note:focus) .qd-head"),
    "the draft header must be hidden by the component itself",
  );
});

test("file toast bottom offset uses the sibling selector instead of body:has", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/file-quotes.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes("#app.has-file ~ .toasts:has(.for-file)"),
    "the toasts element must be reached as a sibling of #app.has-file",
  );
});

test("topic bar overlay hides #super-jump through #super-composer instead of body:has", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/app-topics.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes("#super-composer:has(> #ptx-bar > :is(.ptx-bar-panel, .ptx-bar-note)) > #super-jump"),
    "#super-composer must own the :has() selector for #ptx-bar panel/note",
  );
});

test("landscape composer focus hides .d-head through the sibling-scoped selector instead of #v-duomu:has", () => {
  const css = normalizeSelector(readFileSync(new URL("../../web/app-responsive.css", import.meta.url), "utf8"));
  assert.ok(
    css.includes("#v-duomu > .d-head:has(~ #super-composer textarea:focus)"),
    "d-head must own the :has() and reach #super-composer via a sibling combinator",
  );
});
