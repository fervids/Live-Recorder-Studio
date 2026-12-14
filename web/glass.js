/* Liquid Glass — pointer-reactive specular highlight.

   One delegated listener feeds the --mx/--my custom properties consumed by
   the glass surfaces in glass.css. Keeping a single listener (instead of
   one per element) makes this cheap even with a full Multiview grid.
   Inert unless the optional Liquid Glass setting is enabled. */
(function () {
  "use strict";
  if (window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches) return;

  var selector = ".card, .topbar, .btn, .icon-btn, .mini-btn, .tile, .seg";
  var raf = 0;
  var pending = null;

  function paint() {
    raf = 0;
    if (!pending) return;
    var el = pending.el;
    var r = el.getBoundingClientRect();
    if (!r.width || !r.height) return;
    el.style.setProperty("--mx", (((pending.x - r.left) / r.width) * 100).toFixed(1) + "%");
    el.style.setProperty("--my", (((pending.y - r.top) / r.height) * 100).toFixed(1) + "%");
  }

  document.addEventListener("pointermove", function (e) {
    if (document.body.dataset.glass !== "on") return;
    var el = e.target && e.target.closest ? e.target.closest(selector) : null;
    if (!el) return;
    pending = { el: el, x: e.clientX, y: e.clientY };
    if (!raf) raf = window.requestAnimationFrame(paint);
  }, { passive: true });
})();
