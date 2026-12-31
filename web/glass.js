/* Liquid Glass — the two things CSS cannot do alone: bend what is behind an
   edge, and let light follow the pointer. Inert unless Liquid Glass is on. */
(function () {
  "use strict";
  const on = () => document.body.dataset.glass === "on";
  const still = matchMedia("(prefers-reduced-motion: reduce)");

  /* --- the lens ---------------------------------------------------------
     A displacement map shaped like the element: flat in the middle, and over
     the outer BEZEL pixels a rounded glass edge that refracts (Snell's law,
     index 1.5) towards the centre. Red carries x, green carries y. */
  const BEZEL = 22, SHIFT = 34, STEP = 2;  // STEP: map pixels are 2 CSS pixels
  const bend = Array.from({ length: BEZEL + 1 }, (_, d) => {
    const t = 1 - Math.max(d, 0.5) / BEZEL;                 // 1 at the rim, 0 inside
    const height = Math.pow(1 - Math.pow(t, 4), 0.25);
    const angle = Math.atan(Math.pow(t, 3) / Math.pow(height, 3));
    return Math.tan(angle - Math.asin(Math.sin(angle) / 1.5)) * (0.35 + height);
  });
  const most = Math.max(...bend);

  function lensMap(w, h, radius) {
    const c = document.createElement("canvas");
    c.width = Math.ceil(w / STEP); c.height = Math.ceil(h / STEP);
    const g = c.getContext("2d"), img = g.createImageData(c.width, c.height), px = img.data;
    const r = Math.max(Math.min(radius, w / 2, h / 2), 1);
    for (let j = 0, i = 0; j < c.height; j++) for (let k = 0; k < c.width; k++, i += 4) {
      const x = (k + 0.5) * STEP - w / 2, y = (j + 0.5) * STEP - h / 2;
      const qx = Math.abs(x) - w / 2 + r, qy = Math.abs(y) - h / 2 + r;
      let nx = 0, ny = 0, depth;
      if (qx > 0 && qy > 0) { const l = Math.hypot(qx, qy); depth = r - l; nx = qx / l; ny = qy / l; }
      else if (qx > qy) { depth = r - qx; nx = 1; }
      else { depth = r - qy; ny = 1; }
      const m = depth < BEZEL ? bend[Math.max(0, Math.round(depth))] / most / 2 : 0;
      px[i] = 128 - Math.sign(x) * nx * m * 255;
      px[i + 1] = 128 - Math.sign(y) * ny * m * 255;
      px[i + 2] = 128; px[i + 3] = 255;
    }
    g.putImageData(img, 0, 0);
    return c.toDataURL();
  }

  const NS = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(NS, "svg");
  svg.setAttribute("aria-hidden", "true");
  svg.style.cssText = "position:absolute;width:0;height:0";
  // Only Chromium (the app's own window) runs an SVG filter on a backdrop.
  // Others would accept the rule and draw nothing, so they keep plain frost.
  const lenses = navigator.userAgentData ? new Map([...document.querySelectorAll(
    ".topbar, .star-banner, .player-dialog, .editor-dialog, .cookie-gate-dialog, .confirm-dialog, .notes-dialog")]
    .map((el, n) => [el, { id: "glassLens" + n, size: "" }])) : new Map();

  function fit(el) {
    const w = el.offsetWidth, h = el.offsetHeight, lens = lenses.get(el);
    if (!on() || !w || !h || lens.size === w + "x" + h) return;
    lens.size = w + "x" + h;
    const map = lensMap(w, h, parseFloat(getComputedStyle(el).borderTopLeftRadius) || 0);
    let filter = document.getElementById(lens.id);
    if (!filter) {
      filter = document.createElementNS(NS, "filter");
      filter.id = lens.id;
      filter.setAttribute("color-interpolation-filters", "sRGB");
      svg.append(filter);
    }
    const box = `x="0" y="0" width="${w}" height="${h}"`;
    filter.setAttribute("filterUnits", "userSpaceOnUse");
    for (const [k, v] of [["x", 0], ["y", 0], ["width", w], ["height", h]]) filter.setAttribute(k, v);
    filter.innerHTML = `<feImage href="${map}" ${box} preserveAspectRatio="none" result="m"/>`
      + `<feDisplacementMap in="SourceGraphic" in2="m" scale="${SHIFT * 2}" xChannelSelector="R" yChannelSelector="G"/>`;
    el.style.setProperty("--lens", `url(#${lens.id})`);
  }
  if (lenses.size) {
    document.body.append(svg);
    const sizes = new ResizeObserver((list) => list.forEach((e) => fit(e.target)));
    lenses.forEach((_, el) => sizes.observe(el));
    new MutationObserver(() => lenses.forEach((_, el) => fit(el)))
      .observe(document.body, { attributes: true, attributeFilter: ["data-glass"] });
  }

  /* --- light that follows the pointer ----------------------------------- */
  let raf = 0, last = null;
  document.addEventListener("pointermove", (e) => {
    if (!on() || still.matches) return;
    const el = e.target.closest && e.target.closest(".topbar, .sidebar");
    if (!el) return;
    last = { el, x: e.clientX, y: e.clientY };
    raf ||= requestAnimationFrame(() => {
      raf = 0;
      const r = last.el.getBoundingClientRect();
      last.el.style.setProperty("--mx", last.x - r.left + "px");
      last.el.style.setProperty("--my", last.y - r.top + "px");
    });
  }, { passive: true });
})();
