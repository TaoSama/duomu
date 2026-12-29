// Defects that already exist and have an owner. Each entry names one element on one
// screen, the pages where it shows, what is wrong, and the branch that repairs it. The
// checks fail once an entry no longer matches: delete it together with the fix, and
// never widen one to turn a new failure green.
export const EVERY_PAGE = "every page";
export const KNOWN_ISSUES = [
  // An ended session's header keeps two letters of its computer and folder beside an open sidebar.
  // 随 c415671bbbda 删除 (fix/fold-header-status-order): it hides the folder when so little of it fits.
  { screen: "foldable-sidebar", rule: "label-crushed", el: "#x-cwd", where: ["#/h/*"], fix: "fix/fold-header-status-order" },
  // The lowest 8px of the computers row in the open sidebar open the workbench or the changelog below it.
  // 随 fix/conn-row-hit 删除。
  ...["pages", "menus", "tray"].map((check) => ({ screen: "foldable-sidebar", check, rule: "tap-stolen", el: "#nav-devices", where: EVERY_PAGE, fix: "fix/conn-row-hit" })),
];
