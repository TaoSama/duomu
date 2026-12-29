// The browser applies every "any element + tag" rule of the page to any node
// inserted anywhere: with `.list > div + div` in one dialog, adding the first
// row of a conversation restyles every div after it. One side of a sibling
// combinator therefore has to name its element by class, id or attribute;
// between equal siblings, `:not(:first-child)` says the same.
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";

const webDir = new URL("../../web/", import.meta.url);

// Split outside (...) and [...]; the separators are kept as items of their own.
function split(text, separators) {
  const parts = [""];
  let depth = 0;
  for (const ch of text) {
    if ("([".includes(ch)) depth++;
    else if (")]".includes(ch)) depth--;
    if (depth === 0 && separators.includes(ch)) parts.push(ch, "");
    else parts[parts.length - 1] += ch;
  }
  return parts.map((part) => part.trim()).filter(Boolean);
}
// Known by its own class, id or attribute; what :not() excludes does not count.
const named = (compound) => /[.#[]/.test(compound.replace(/:not\((?:[^()]|\([^()]*\))*\)/g, ""));

function unnamedSiblings(selector) {
  const parts = split(selector.replace(/\s*([+~>])\s*/g, "$1"), "+~> ");
  return parts.some((part, i) => "+~".includes(part) && i > 0 && !named(parts[i - 1]) && !named(parts[i + 1]));
}

test("sibling rules name one of the two elements", () => {
  const found = readdirSync(webDir).filter((name) => name.endsWith(".css")).sort().flatMap((name) => {
    const css = readFileSync(new URL(name, webDir), "utf8").replace(/\/\*[\s\S]*?\*\//g, " ");
    return [...css.matchAll(/([^{};]+)\{/g)].filter((m) => !m[1].trim().startsWith("@"))
      .flatMap((m) => split(m[1], ",").filter((s) => s !== "," && unnamedSiblings(s)).map((s) => `${name}: ${s}`));
  });
  assert.deepEqual(found, []);
});

test("the guard tells bare siblings from named ones", () => {
  for (const s of [".a > * + *", ".a li + li", ".a input:not(:checked) + span", ".a > img:not(.failed) + span", ".a p ~ p"]) assert.equal(unnamedSiblings(s), true, s);
  for (const s of [".a > .b + *", ".a > * + .b", ".a + .b", ".a > :not(:first-child)", ".a img.failed + span", ".a > [hidden] ~ p"]) assert.equal(unnamedSiblings(s), false, s);
});
