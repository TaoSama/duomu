// Defects that already exist and have an owner. Each entry names one element on one
// screen, the pages where it shows, what is wrong, and the branch that repairs it. The
// checks fail once an entry no longer matches: delete it together with the fix, and
// never widen one to turn a new failure green.
export const KNOWN_ISSUES = [
  // The chat header keeps 3px of the model's name beside an open sidebar.
  { screen: "foldable-sidebar", rule: "label-crushed", el: "#router-model", where: ["#/collie", "#/tasks", "#/more", "#/share", "#/d/*"], fix: "fix/fold-header-status-order" },
  // An ended session's header keeps two letters of its computer and folder.
  { screen: "foldable-sidebar", rule: "label-crushed", el: "#x-cwd", where: ["#/h/*", "#/x/*"], fix: "fix/fold-header-status-order" },
];
