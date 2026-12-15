import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import vm from "node:vm";
import { test } from "node:test";

const context = {};
vm.runInNewContext(readFileSync(new URL("../../web/search-task-query.js", import.meta.url), "utf8"), context);
const { parse, bucket, matches } = context.duomuSearchTaskQuery;

test("task status prefixes are separated from the remaining task query", () => {
  for (const [raw, status] of [
    ["等我", "blocked"], ["等我处理", "blocked"], ["待确认", "blocked"], ["blocked", "blocked"], ["STATUS:blocked", "blocked"],
    ["进行中", "active"], ["在跑", "active"], ["active", "active"], ["running", "active"], ["status:active", "active"],
    ["已结束", "ended"], ["已完成", "ended"], ["ended", "ended"], ["done", "ended"], ["status:ended", "ended"],
    ["已归档", "history"], ["归档", "history"], ["archived", "history"], ["status:archived", "history"],
  ]) {
    assert.equal(parse(raw).status, status, raw);
    assert.equal(parse(raw).textQuery, "", raw);
  }
  assert.equal(parse("  已结束   订单分页  回归 ").textQuery, "订单分页 回归");
  assert.equal(parse("订单 已结束").status, "");
  assert.equal(parse("订单 已结束").textQuery, "订单 已结束");
  assert.equal(parse("").status, "");
  assert.equal(parse("").textQuery, "");
});

test("task status filters use effective state and keep archived history openable", () => {
  assert.equal(bucket("blocked", false), "blocked");
  assert.equal(bucket("muted-wait", false), "blocked");
  assert.equal(bucket("working", false), "active");
  assert.equal(bucket("retrying", false), "active");
  assert.equal(bucket("error", false), "active");
  assert.equal(bucket("done", false), "ended");
  assert.equal(bucket("working", true), "ended");

  const archived = { bucket: "ended", history_id: "h1" };
  const finishedLive = { bucket: "ended", history_id: "" };
  const running = { bucket: "active", history_id: "" };
  const blocked = { bucket: "blocked", history_id: "" };
  assert.equal(matches("history", archived), true);
  assert.equal(matches("history", finishedLive), false);
  assert.equal(matches("ended", archived), true);
  assert.equal(matches("ended", finishedLive), true);
  assert.equal(matches("active", running), true);
  assert.equal(matches("active", blocked), false);
  assert.equal(matches("blocked", blocked), true);
  assert.equal(matches("", running), true);
});
