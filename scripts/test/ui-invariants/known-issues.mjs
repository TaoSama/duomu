// Defects that already exist and have an owner. Each entry names one element on
// one screen, why it may stay for now, and the work that removes it. Delete the
// entry together with the fix; never widen one to turn a new failure green.
export const KNOWN_ISSUES = [
  // An opened conversation gets a third of the width, so its title is gone.
  { screen: "foldable", rule: "label-crushed", el: "div.conv-title > div.conv-title-meta > div.conv-title-name", fix: "fix/workbench-messages-foldable" },
  { screen: "foldable", rule: "label-crushed", el: "div.conv-title > div.conv-title-meta > div.conv-title-sub", fix: "fix/workbench-messages-foldable" },
  { screen: "foldable", rule: "label-wrapped", el: "div.doc-threads > button.doc-choice > b", fix: "fix/workbench-messages-foldable" },
  { screen: "foldable-sidebar", rule: "label-crushed", el: "div.conv-title > div.conv-title-meta > div.conv-title-name", fix: "fix/workbench-messages-foldable" },
  { screen: "foldable-sidebar", rule: "label-crushed", el: "div.conv-title > div.conv-title-meta > div.conv-title-sub", fix: "fix/workbench-messages-foldable" },
  { screen: "foldable-sidebar", rule: "label-wrapped", el: "div.doc-threads > button.doc-choice > b", fix: "fix/workbench-messages-foldable" },
  // With the sidebar open the delete button of an event source rule is cut away.
  { screen: "foldable-sidebar", rule: "option-hidden", el: "#policies > div.policy", fix: "mobile-sweep-ccx" },
  { screen: "foldable-sidebar", rule: "clipped-x", el: "#policies > div.policy > input", fix: "mobile-sweep-ccx" },
  // With the sidebar open the header buttons share taps and two summaries lose their text.
  { screen: "foldable-sidebar", rule: "occlusion", el: "#detail > header.d-head > button.icon-btn.sidebar-toggle", fix: "reported, no owner yet" },
  { screen: "foldable-sidebar", rule: "occlusion", el: "#v-ext > header.d-head > button.icon-btn.sidebar-toggle", fix: "reported, no owner yet" },
  { screen: "foldable-sidebar", rule: "label-crushed", el: "div.session-git > span.session-git-tag.git-branch > span", fix: "reported, no owner yet" },
  { screen: "foldable-sidebar", rule: "label-crushed", el: "#pending-bar > button.pending-main > span.pending-sum", fix: "reported, no owner yet" },
  // The computer name beside a project keeps two letters.
  { screen: "desktop", rule: "label-crushed", el: "h2 > span.proj-machine > span.pm-name", fix: "sidebar-leftovers-agyn" },
  // The session list a phone shows for #/share still caps the filters at two rows.
  { screen: "phone", rule: "option-hidden", el: "#side-view", fix: "reported, no owner yet" },
];

export const known = (screen, v) => KNOWN_ISSUES.some((k) => k.screen === screen && k.rule === v.rule && k.el === v.el);
