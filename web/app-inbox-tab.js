// The inbox as a root tab of the phone: how it is drawn ahead of time, parked
// and brought back (app-tab-shell.js).
duomuApp.register(function* (shared) {
  "use strict";
  yield {};

  const language = () => globalThis.DuomuI18n?.getLang?.() || "zh";
  let drawnLanguage = "";
  function draw() {
    drawnLanguage = language();
    return (0, shared.drawParkedInbox)();
  }
  // An open conversation and GitHub have their own way back.
  const isList = () => shared.inboxWindow.drawn() && !shared.inboxCur && (0, shared.selectedInboxChannel)() !== "github";

  shared.tabShell.register("inbox", {
    async warm() {
      // The names and icons drawn into the rows. The inbox has the last word on them.
      if (!shared.autoData.ext) await (0, shared.fetchAuto)("ext").catch((err) => console.debug("loading extension icons:", err.message));
      await (0, shared.fetchAuto)("inbox");
      return shared.tabShell.isParked("inbox") && draw();
    },
    hide() {
      drawnLanguage = language();
      return isList();
    },
    show({ stale }) {
      if (!isList() || drawnLanguage !== language()) return false;
      if (stale) draw();
    },
    refresh({ parked, entered }) {
      if (parked) draw();
      return entered ? (0, shared.resumeInbox)() : undefined;
    },
    reset() {
      if ((0, shared.inboxOpen)()) (0, shared.drawAuto)(shared.autoData.inbox, null, true);
      else shared.inboxWindow.reset();
    },
  });
});
