export async function listLefts(page) {
  return page.evaluate(() => {
    const dialog = document.querySelector("#prompt-library");
    // Start inside the dialog border so the values measure only its gutters.
    const origin = dialog.getBoundingClientRect().left + dialog.clientLeft;
    const left = (selector) => {
      const node = dialog.querySelector(selector);
      return node ? node.getBoundingClientRect().left - origin : null;
    };
    return {
      title: left("#prompt-library-title"),
      tabs: left(".prompt-tabs"),
      search: left(".prompt-search"),
      newTemplateIcon: left(".prompt-new-template > svg"),
      row: left(".prompt-preview"),
    };
  });
}
