// The inbox as a root tab of the phone: how it is read ahead of time, parked
// and brought back (app-tab-shell.js).
duomuApp.register(function* (shared) {
  "use strict";
  yield {};

  const language = () => globalThis.DuomuI18n?.getLang?.() || "zh";
  let drawnLanguage = "";
  function draw() {
    drawnLanguage = language();
    const done = (0, shared.drawParkedInbox)();
    shared.inboxWindow.hold();
    return done;
  }
  // An open conversation and GitHub have their own way back.
  const isList = () => shared.inboxWindow.drawn() && !shared.inboxCur && (0, shared.selectedInboxChannel)() !== "github";

  shared.tabShell.register("inbox", {
    // Unread marks still on their way to the hub are laid over the answer: a new object each time.
    inputs: () => [shared.inboxList.present(shared.autoData.inbox), duomuExt.learned?.()],
    async read() {
      // The names and icons drawn into the rows. The inbox has the last word on them.
      if (!shared.autoData.ext) await (0, shared.fetchAuto)("ext").catch((err) => console.debug("loading extension icons:", err.message));
      if (!shared.autoData.inbox) await (0, shared.fetchAuto)("inbox");
    },
    hide() {
      drawnLanguage = language();
      if (!isList()) return false;
      shared.inboxWindow.hold();
      return true;
    },
    show({ stale }) {
      if (!isList() || drawnLanguage !== language()) return false;
      if (stale) draw();
    },
    refresh({ parked, entered }) {
      if (parked) draw();
      if (!entered) return;
      shared.inboxPreload.look();
      return (0, shared.resumeInbox)();
    },
    reset() {
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, true);
      else shared.inboxWindow.reset();
    },
  });
});
