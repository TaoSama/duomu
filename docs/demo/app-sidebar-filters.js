duomuApp.register(function* () {
  "use strict";
  yield {};

  // The view and kind strips each scroll sideways inside a fixed width: a
  // strip with more to its right (or, once slid, its left) fades there, and
  // the option just picked is scrolled clear of that fade.
  const EDGE = 2;
  for (const id of ["side-view", "side-only"]) {
    const strip = document.getElementById(id);
    if (!strip) continue;
    // The first render reveals a saved pick too, not only a fresh click.
    let reveal = true;
    const fade = () => {
      strip.classList.toggle("more-right", strip.scrollLeft + strip.clientWidth < strip.scrollWidth - EDGE);
      strip.classList.toggle("more-left", strip.scrollLeft > EDGE);
    };
    strip.addEventListener("scroll", fade, { passive: true });
    strip.addEventListener("click", (event) => { if (event.target.closest("button")) reveal = true; }, true);
    // A mouse wheel scrolls the strip sideways when it has more to show.
    strip.addEventListener("wheel", (event) => {
      if (Math.abs(event.deltaY) <= Math.abs(event.deltaX) || strip.scrollWidth <= strip.clientWidth) return;
      const before = strip.scrollLeft;
      strip.scrollLeft += event.deltaY;
      // At either end the wheel goes back to scrolling the list.
      if (strip.scrollLeft !== before) event.preventDefault();
    }, { passive: false });
    const update = () => {
      // Nothing scrolls into view in a hidden drawer, laid out or not. Keep the
      // saved pick pending until it opens.
      if (!strip.clientWidth || !strip.checkVisibility()) return;
      const selected = reveal && strip.querySelector("button.on");
      if (selected) {
        selected.scrollIntoView({ block: "nearest", inline: "nearest" });
        reveal = false;
      }
      fade();
    };
    new MutationObserver(update).observe(strip, { childList: true });
    new ResizeObserver(update).observe(strip);
  }
});
