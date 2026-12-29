// Defects that already exist and have an owner. Each entry names one element on
// one screen, why it may stay for now, and the work that removes it. Delete the
// entry together with the fix; never widen one to turn a new failure green.
export const KNOWN_ISSUES = [
  // Opening a message from a notification leaves the round "to latest" button on the quota strip.
  { screen: "landscape", rule: "occlusion", el: "#duomu-hdr-slots > div.hs-wrap > button.hs-trigger", fix: "fix/web-audit-batch-2" },
  // The unfolded phone opens with a 268px sidebar that leaves too little room on both sides.
  { screen: "foldable", rule: "clipped-x", el: "#nav-devices", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "row-wrapped", el: "#side-view", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "label-crushed", el: "#pending-bar > button.pending-main > span.pending-sum", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "label-crushed", el: "div.session-git > span.session-git-tag.git-branch > span", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "clipped-x", el: "#policies > div.policy > input", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "option-hidden", el: "#policies > div.policy", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "occlusion", el: "#detail > header.d-head > button.icon-btn.sidebar-toggle", fix: "integration/fold-ui-1230" },
  { screen: "foldable", rule: "occlusion", el: "#v-ext > header.d-head > button.icon-btn.sidebar-toggle", fix: "integration/fold-ui-1230" },
  // An opened conversation gets a third of the width: its title is gone and its tabs are cut.
  { screen: "foldable", rule: "label-crushed", el: "div.conv-title > div.conv-title-meta > div.conv-title-name", fix: "mobile-sweep-ccx" },
  { screen: "foldable", rule: "label-crushed", el: "div.conv-title > div.conv-title-meta > div.conv-title-sub", fix: "mobile-sweep-ccx" },
  { screen: "foldable", rule: "label-wrapped", el: "div.doc-threads > button.doc-choice > b", fix: "mobile-sweep-ccx" },
  // The computer name beside a project keeps two letters.
  { screen: "desktop", rule: "label-crushed", el: "h2 > span.proj-machine > span.pm-name", fix: "sidebar-leftovers-agyn" },
];
