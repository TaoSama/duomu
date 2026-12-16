import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import test from "node:test";
import vm from "node:vm";

const app = readAppSource();
const start = app.indexOf("  function devPairing(r)");
const end = app.indexOf("  const DEVICE_PREVIEW_MS", start);
assert.ok(start >= 0 && end > start);

const vpn = "https://hub.network.ts.net";
const publicHTTPS = "https://public.example.org";

function render(addresses, preferred = publicHTTPS, saved = "") {
  const expires = Date.now() + 300_000;
  const renderPairing = vm.runInNewContext(app.slice(start, end) + "\ndevPairing;", {
    devAddr: saved,
    location: { origin: "http://localhost:7788" },
    pairing: { browser: { code: "PHONE", expires }, machine: { code: "NODE", expires } },
    INSTALL: "sh install.sh", esc: String, ico: () => "", left: () => "",
    cardTitle: (_icon, title) => title, hubs: [],
  });
  return renderPairing({ addresses, pairing_https_address: preferred });
}

test("phone pairing defaults to the configured public HTTPS address", () => {
  const html = render([vpn, publicHTTPS]);
  assert.ok(html.includes(`data-copy="${publicHTTPS}/?pair=PHONE"`));
  assert.ok(html.includes(`<option selected>${publicHTTPS}</option>`));
  assert.ok(html.includes(`duomu node --hub ${vpn} --code NODE`));
});

test("phone pairing honors a saved choice and falls back without configured HTTPS", () => {
  for (const html of [render([vpn, publicHTTPS], publicHTTPS, vpn), render([vpn], "")]) {
    assert.ok(html.includes(`data-copy="${vpn}/?pair=PHONE"`));
  }
});
