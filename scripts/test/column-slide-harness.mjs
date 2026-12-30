// Resolves once window.__view, the scroller being read, has not moved for a
// while. The main chat corrects its place one frame after its width changes, and
// for a moment after each scroll leaves it to the reader's hand.
export const still = (page) => page.waitForFunction(() => new Promise((done) => {
  let last = "", same = 0;
  const look = () => {
    const now = [window.__view.clientWidth, window.__view.scrollTop, window.__view.scrollHeight].join();
    const busy = document.querySelector("body:not(.dragging) [data-offscreen]") || document.getElementById("app").getAnimations().length ||
      window.__app.mainChatScroll.userInteracting;
    same = now === last && !busy ? same + 1 : 0;
    last = now;
    if (same >= 12) done(true); else requestAnimationFrame(look);
  };
  look();
}));

// DUOMU_TEST_CPU_RATE=4 runs a test as on a slow computer.
export async function slowDown(page) {
  const rate = Number(process.env.DUOMU_TEST_CPU_RATE || 1);
  if (rate > 1) await (await page.context().newCDPSession(page)).send("Emulation.setCPUThrottlingRate", { rate });
}
