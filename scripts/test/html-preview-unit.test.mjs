import { readAppSource } from "./app-source.cjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import vm from "node:vm";

const app = readAppSource();
function section(start, end) {
  const from = app.indexOf(start), to = app.indexOf(end, from);
  assert.ok(from >= 0 && to > from, start);
  return app.slice(from, to);
}
const routes = section("  let hubsLoaded;", "  // Ids in a remote hub");
const files = section("  const IMG_EXT =", "  // The file panel retains");
const path = "~/report.html";
const html = "<!doctype html><script>document.title = 'report'</script>";
const previewPath = "/preview/" + "5".repeat(48) + "/report.html";
const hub = { key: "remote", url: "https://remote.example", token: "test-token" };

function viewer(options = {}) {
  const requests = [], nodes = new Map();
  const ctx = vm.createContext({
    view: "ext", extCur: "live", ext: [], hist: [], current: "pane", find: () => null,
    quoteSelection: { clear() {} }, closeFeedbackMenu() {}, feedbackContext: () => "",
    feedbackOrigin: "", feedbackTarget: "", wideFeedback: null,
    feedbackFileLink: (path, machine) => ctx.wideFileHash(path, machine),
    drawFeedback() {}, initQuoteFile() {}, loadTargetDefault() {},
    readQuoteFile: async (f) => ({ text: f.blob ? await f.blob.text() : "", version: "" }),
    duomuHTMLSelection: { bridge: () => '<script>bridge</script>', reportDocument: (source, bridge) => source + bridge },
    state: { machines: [{ id: "other", online: true }] },
    URLSearchParams, AbortController, URL, IMG_FIXED: /$^/,
    window: {}, location: { href: "https://local.example/" },
    findReport: () => Response.json({ url: previewPath, path, size: Buffer.byteLength(html) }), machineName: String, fmtSize: String,
    esc: String, startReaderFile: () => true, showFilePane() {}, directOfMachine: () => false, navigator: {},
    store: { get: () => false, set: () => true, del() {} },
    async fetch(url, init) {
      requests.push({ url: new URL(url, "https://local.example"), init });
      return ctx.findReport(url, init);
    },
    $(selector) {
      if (!nodes.has(selector)) {
        nodes.set(selector, {
          dataset: {},
          classList: { remove() {} },
          addEventListener() {}, setAttribute() {}, removeAttribute() {},
          replaceChildren(frame) { this.frame = frame; frame.parentNode = this; },
        });
      }
      return nodes.get(selector);
    },
    document: {
      createElement(tag) {
        assert.equal(tag, "iframe");
        return {
          setAttribute(name, value) { this[name] = value; },
          addEventListener(type, listener) {
            assert.equal(type, "load");
            this.load = listener;
          },
        };
      },
    },
    ...options,
  });
  vm.runInContext(routes + files + `
    Object.assign(globalThis, {
      fileContextMachine, fetchFile, fileLinkAttrs, wideFileHash, openFile, openWideFile, renderHTMLFile,
      setHubs(values, ready) { hubs = values; hubsLoaded = ready; },
      currentFileMachine() { return rvCur?.machine; },
    });
  `, ctx);
  return { ctx, nodes, requests };
}

function documentReport({ kind = "html", size = Buffer.byteLength(html), body = html } = {}) {
  return new Response(body, { headers: { "X-File-Kind": kind, "X-File-Size": size } });
}

test("HTML selects the known session machine or owning hub", async () => {
  for (const [extCur, entry, machine] of [
    ["live", { id: "live" }, ""],
    ["h:past", { id: "past" }, ""],
    ["live", { id: "live", hub: "remote" }, "!remote"],
    ["h:past", { id: "past", hub: "remote" }, "!remote"],
    ["live", { id: "live", hub: "remote", machine: "node!remote" }, "node!remote"],
  ]) {
    const { ctx, nodes, requests } = viewer({
      extCur, ext: [entry], hist: [entry],
      findReport: () => Response.json({error: "missing"}, { status: 404 }),
    });
    ctx.setHubs([hub]);
    assert.equal(ctx.fileContextMachine(), machine);
    await ctx.openFile(path);
    assert.equal(requests.length, 1, "a missing HTML report must not fall back to another machine");
    const [{ url, init }] = requests;
    assert.equal(url.host, machine ? "remote.example" : "local.example");
    assert.equal(url.pathname, "/api/file/preview");
    assert.equal(init.method, "POST");
    assert.deepEqual(JSON.parse(init.body), { path, machine: machine === "node!remote" ? "node" : "", reader: true });
    assert.equal(init.headers.Authorization, machine ? "Bearer test-token" : undefined);
    assert.match(nodes.get("#fv-body").innerHTML, /没找到/);
    assert.equal(nodes.get("#fv-wide").hidden, true);
  }
  const { ctx } = viewer();
  assert.equal(ctx.fileContextMachine(), undefined);
  ctx.view = "pane";
  ctx.find = () => ({ machine: "computer" });
  assert.equal(ctx.fileContextMachine(), "computer");
});

test("HTML preview links use the pane and preserve the local machine in the browser link", async () => {
  const { ctx, nodes } = viewer({ ext: [{ id: "live" }] });
  assert.match(ctx.fileLinkAttrs(path, path, "打开文件"), /href="#"/);
  assert.equal(ctx.wideFileHash(path, undefined), "#/file?path=%7E%2Freport.html");
  await ctx.openFile(path);
  assert.equal(nodes.get("#fv-wide").href, "#/file?path=%7E%2Freport.html&machine=");
  assert.equal(nodes.get("#fv-wide").dataset.tip, "在浏览器中打开");
  assert.equal(nodes.get("#fv-copy-wrap").hidden, true);
  assert.equal(nodes.get("#fv-dl").hidden, false);
  assert.equal(nodes.get("#fv-body").frame.src, "https://local.example" + previewPath);
  assert.equal(nodes.get("#fv-body").frame.sandbox, "allow-scripts");
});

test("the HTML browser reader waits for the owning hub and looks up only that machine", async () => {
  const { ctx, nodes, requests } = viewer({ view: "file" });
  let ready;
  ctx.setHubs([], new Promise((resolve) => { ready = resolve; }));
  const loading = ctx.openWideFile(new URLSearchParams({ path, machine: "!remote" }).toString());
  assert.equal(requests.length, 0);
  ctx.setHubs([hub]);
  ready();
  await loading;
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url.host, "remote.example");
  assert.equal(JSON.parse(requests[0].init.body).machine, "");
  assert.equal(requests[0].init.credentials, "omit");
  assert.equal(nodes.get("#rv-body").frame.src, "https://remote.example" + previewPath);
  assert.equal(nodes.get("#rv-body").frame.sandbox, "allow-scripts");

  ctx.setHubs([]);
  await ctx.openWideFile(new URLSearchParams({ path, machine: "!remote" }).toString());
  assert.equal(requests.length, 1, "an unknown remote hub must not be treated as the local hub");

  ctx.findReport = () => Response.json({error: "missing"}, { status: 404 });
  await ctx.openWideFile(new URLSearchParams({ path, machine: "" }).toString());
  assert.equal(requests.length, 2, "an explicitly local browser link does not try other machines");
  assert.equal(requests[1].url.host, "local.example");
  assert.match(nodes.get("#rv-body").innerHTML, /没找到/);
});

test("legacy HTML fallback preserves the original bounded attachment reader", async () => {
  const { ctx, requests } = viewer();
  ctx.findReport = (url) => url === "/api/file/preview" ? new Response(null, { status: 405 }) : documentReport();
  assert.equal(await (await ctx.fetchFile(path, "")).blob.text(), html);
  assert.deepEqual(requests.map(({url}) => url.pathname), ["/api/file/preview", "/api/file"]);
  ctx.window.__duomuDemo = true;
  ctx.findReport = () => documentReport();
  assert.equal(await (await ctx.fetchFile(path, "")).blob.text(), html);
  for (const [options, error] of [
    [{ kind: "text" }, /暂不支持/],
    [{ size: Buffer.byteLength(html) + 1 }, /读取不完整/],
  ]) {
    ctx.findReport = () => documentReport(options);
    await assert.rejects(ctx.fetchFile(path, ""), error);
  }
});

test("oversized HTML keeps a download route in both viewers", async () => {
  const { ctx, nodes, requests } = viewer({
    findReport: () => Response.json({ error: "too large" }, { status: 413 }),
  });
  await ctx.openFile(path);
  assert.match(nodes.get("#fv-body").innerHTML, /超过 20 MB/);
  assert.equal(nodes.get("#fv-dl").hidden, false);
  assert.equal(nodes.get("#fv-body").frame, undefined);
  ctx.view = "file";
  await ctx.openWideFile(new URLSearchParams({ path }).toString());
  assert.match(nodes.get("#rv-body").innerHTML, /超过 20 MB/);
  assert.equal(nodes.get("#rv-dl").hidden, false);
  assert.ok(requests.every(({ url }) => url.pathname === "/api/file/preview"));
  ctx.findReport = () => new Response(null, { status: 413 });
  assert.equal((await ctx.fetchFile(path, "", { singleHTML: true })).oversized, true);
  ctx.findReport = () => documentReport({ size: (20 << 20) + 1 });
  assert.equal((await ctx.fetchFile(path, "", { singleHTML: true })).oversized, true);
});

test("HTML preview metadata accepts exactly 20 MiB and rejects one byte more", async () => {
  const { ctx } = viewer();
  ctx.findReport = () => Response.json({ url: previewPath, path, size: 20 << 20 });
  assert.equal((await ctx.fetchFile(path, "")).size, 20 << 20);
  ctx.findReport = () => Response.json({ url: previewPath, path, size: (20 << 20) + 1 });
  await assert.rejects(ctx.fetchFile(path, ""), /链接无效/);
});

test("the preview API cannot choose an executable or foreign frame URL", async () => {
  const { ctx } = viewer();
  for (const url of ["javascript:alert(1)", "https://other.example" + previewPath, "/api/state"]) {
    ctx.findReport = () => Response.json({ url });
    await assert.rejects(ctx.fetchFile(path, ""), /链接无效/);
  }
});

test("report bytes go only to the scripts-only sandbox of the trusted viewer", () => {
  const { ctx } = viewer();
  const body = ctx.$("#fv-body");
  const cur = { version: "3f9a1c2" };
  ctx.renderHTMLFile(body, html, cur);
  const frame = body.frame, report = {};
  assert.equal(frame.src, "html-viewer.html");
  frame.contentDocument = {
    querySelector(selector) {
      assert.equal(selector, 'iframe[sandbox="allow-scripts"]');
      return report;
    },
  };
  assert.equal(report.srcdoc, undefined);
  frame.load();
  assert.equal(report.srcdoc, html + "<script>bridge</script>");
  assert.equal(cur.frame, frame);
  assert.equal(cur.report, report);

  ctx.renderHTMLFile(body, html, { version: "3f9a1c2" });
  const detached = body.frame;
  detached.parentNode = null;
  detached.load();
  assert.equal(body.innerHTML, undefined);
});

test("a versionless fallback report in the file pane still installs reader interactions", () => {
  const calls = [];
  const { ctx } = viewer({
    duomuHTMLSelection: {
      bridge: (...args) => { calls.push(args); return "<script>interactions</script>"; },
      reportDocument: (source, bridge) => source + bridge,
    },
  });
  const body = ctx.$("#fv-body"), report = {};
  body.id = "fv-body";
  ctx.renderHTMLFile(body, html, {});
  body.frame.contentDocument = { querySelector: () => report };
  body.frame.load();
  assert.deepEqual(calls, [[true, true, false]]);
  assert.equal(report.srcdoc, html + "<script>interactions</script>");
});

test("a new hub uses the single-file route when its node lacks preview leases", async () => {
  const { ctx, requests } = viewer();
  ctx.findReport = (url) => url === "/api/file/preview"
    ? Response.json({ error: "unsupported node" }, { status: 501 })
    : documentReport();
  assert.equal(await (await ctx.fetchFile(path, "node")).blob.text(), html);
  assert.equal(JSON.parse(requests[0].init.body).machine, "node");
  assert.equal(requests[1].url.pathname, "/api/file");
  assert.deepEqual(Object.fromEntries(requests[1].url.searchParams), { path, as: "html", machine: "node" });
});


test("version polling uses a routed HEAD and reads no response body", async () => {
  const { ctx, requests } = viewer();
  ctx.setHubs([hub]);
  ctx.findReport = () => ({
    ok: true, headers: new Headers({ "X-File-Kind": "html", "X-File-Version": "3f9a1c2" }),
    blob() { assert.fail("metadata check read the body"); },
  });
  assert.equal((await ctx.fetchFile(path, "node!remote", { versionOnly: true })).version, "3f9a1c2");
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url.host, "remote.example");
  assert.equal(requests[0].url.pathname, "/api/file");
  assert.equal(requests[0].url.searchParams.get("machine"), "node");
  assert.equal(requests[0].init.method, "HEAD");
  ctx.findReport = () => documentReport();
  assert.equal(await ctx.fetchFile(path, "node!remote", { versionOnly: true }), null);
});

test("preferred HTML reads the origin once and only falls back when enabled", async () => {
  for (const [status, fallback, expected, winner] of [
    [200, true, ["origin"], "origin"],
    [404, true, ["origin", "", "other"], "other"],
    [403, true, ["origin", "", "other"], "other"],
    [502, true, ["origin", "", "other"], "other"],
    [502, false, ["origin"], undefined],
    [404, false, ["origin"], undefined],
  ]) {
    const { ctx, requests } = viewer({
      state: { machines: [{ id: "origin", online: true }, { id: "other", online: true }, { id: "offline", online: false }] },
      findReport: (_, init) => {
        const { machine } = JSON.parse(init.body);
        if (machine === "other" || (machine === "origin" && status === 200)) {
          return Response.json({ url: previewPath, path, size: Buffer.byteLength(html) });
        }
        return Response.json({ error: "cannot read" }, { status: machine === "origin" ? status : 404 });
      },
    });
    await ctx.openFile(path, false, { machine: "origin", fallback });
    assert.deepEqual(requests.map(({ init }) => JSON.parse(init.body).machine), expected);
    requests.length = 0;

    ctx.view = "file";
    const hash = ctx.wideFileHash(path, "origin", null, true, fallback);
    await ctx.openWideFile(hash.slice("#/file?".length));
    assert.deepEqual(requests.map(({ init }) => JSON.parse(init.body).machine), expected);
    assert.equal(ctx.currentFileMachine(), winner);
  }
});
