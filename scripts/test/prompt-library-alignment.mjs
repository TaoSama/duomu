import assert from "node:assert/strict";

async function measure(page, leftSelectors, rightSelectors = {}) {
  return page.evaluate(({ leftSelectors, rightSelectors }) => {
    const dialog = document.querySelector("#prompt-library");
    // Start inside the dialog border so the values measure only its gutters.
    const leftOrigin = dialog.getBoundingClientRect().left + dialog.clientLeft;
    const rightOrigin = leftOrigin + dialog.clientWidth;
    const nodeFor = (selector) => {
      const node = dialog.querySelector(selector);
      return node?.getClientRects().length ? node : null;
    };
    const left = (selector) => {
      const node = nodeFor(selector);
      return node ? node.getBoundingClientRect().left - leftOrigin : null;
    };
    const right = (selector) => {
      const node = nodeFor(selector);
      return node ? rightOrigin - node.getBoundingClientRect().right : null;
    };
    return Object.fromEntries([
      ...Object.entries(leftSelectors).map(([key, selector]) => [key, left(selector)]),
      ...Object.entries(rightSelectors).map(([key, selector]) => [key, right(selector)]),
    ]);
  }, { leftSelectors, rightSelectors });
}

export function listLefts(page) {
  return measure(page, {
    title: "#prompt-library-title",
    tabs: ".prompt-tabs",
    search: ".prompt-search",
    newTemplateIcon: ".prompt-new-template > svg",
    row: ".prompt-preview",
  }, {
    closeIconRight: ".sheet-head .icon-btn svg",
    actionIconRight: ".prompt-edit svg",
  });
}

export function viewLefts(page) {
  return measure(page, {
    title: "#prompt-library-title",
    editorInput: "#prompt-name",
    fillFields: ".prompt-fill-fields",
    previewCap: ".prompt-preview-cap",
    previewBox: ".prompt-preview-box",
    hint: "#prompt-library-body > .prompt-hint",
    footerButton: "#prompt-library-foot .btn",
  });
}

function expectedList(inset, hasNewTemplate, iconRight) {
  return {
    title: inset, tabs: inset, search: inset,
    newTemplateIcon: hasNewTemplate ? inset : null, row: inset,
    closeIconRight: iconRight, actionIconRight: iconRight,
  };
}

const viewKeys = ["title", "editorInput", "fillFields", "previewCap", "previewBox", "hint", "footerButton"];
function expectedView(kind, inset) {
  const visible = {
    editor: ["title", "editorInput", "footerButton"],
    fill: ["title", "fillFields", "previewCap", "previewBox", "hint", "footerButton"],
    preview: ["title", "previewCap", "previewBox", "hint", "footerButton"],
  }[kind];
  return Object.fromEntries(viewKeys.map((key) => [key, visible.includes(key) ? inset : null]));
}

export function assertAlignments(actual) {
  assert.deepEqual(actual, {
    desktopRecent: expectedList(20, false, 27),
    desktopTemplates: expectedList(20, true, 27),
    mobileTemplates: expectedList(16, true, 21),
    mobileRecent: expectedList(16, false, 21),
    mobileEditor: expectedView("editor", 16),
    mobileFill: expectedView("fill", 16),
    mobilePlainPreview: expectedView("preview", 16),
    mobileRaw: expectedView("preview", 16),
    landscapeEditor: expectedView("editor", 16),
  });
}
