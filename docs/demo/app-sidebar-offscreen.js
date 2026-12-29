// Session groups well outside the visible part of the sidebar skip style and
// layout. Opening a dialog or the phone drawer restyles everything that is laid
// out, and a long session list is a large part of the page.
duomuApp.register(function* () {
  "use strict";
  yield { get watchSideGroup() { return watchSideGroup; } };

  // Groups this close to the visible part stay as they are: containment clips
  // focus rings and can move text by a fraction of a pixel.
  const NEAR = "600px 0px";
  const observer = typeof IntersectionObserver === "function"
    ? new IntersectionObserver((entries) => {
      for (const { target, isIntersecting } of entries) {
        if (target.isConnected) target.toggleAttribute("data-far", !isIntersecting);
        else observer.unobserve(target);
      }
    }, { rootMargin: NEAR, scrollMargin: NEAR })
    : null;

  // `rows` stands in for the height of a group that has never been laid out.
  function watchSideGroup(el, rows) {
    el.style?.setProperty("--rows", rows);
    observer?.observe(el);
  }
});
