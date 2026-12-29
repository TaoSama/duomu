// A phone control takes taps over at least 44px of height, whether it is drawn that
// tall or only reaches that far. Sideways it may stop halfway to its neighbour.
import assert from "node:assert/strict";
import { measureTouchHit } from "./touch-hit-helper.mjs";

const TAP_MIN = 43.9; // 44px less rounding
const EDGE = 1;
const TAP_SIDE_MIN = 32 - EDGE; // the narrowest control, an icon button

export async function assertTappable(locator, label) {
  // Clear of the bars that stick to the edges.
  await locator.evaluate((el) => el.scrollIntoView({ block: "center", inline: "nearest", behavior: "instant" }));
  const tap = await locator.evaluate(measureTouchHit);
  assert.ok(tap.hitH >= TAP_MIN && tap.hitW >= Math.max(tap.w - EDGE, TAP_SIDE_MIN), `${label}: ${JSON.stringify(tap)}`);
  return tap;
}
