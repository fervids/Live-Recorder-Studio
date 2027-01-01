// Phone navigation for the desktop interface: a bottom bar, and the sidebar as
// a drawer. mobile.css decides when either is shown. Uses icon() and go() from app.js.
(() => {
  const bar = document.createElement("nav");
  bar.className = "tabbar";
  bar.setAttribute("aria-label", "Sections");
  const tabs = [["studio", "camera", "Studio"], ["accounts", "users", "Accounts"],
    ["recordings", "film", "Recordings"], ["activity", "activity", "Activity"], ["more", "more", "More"]];
  bar.innerHTML = tabs.map(([page, name, label]) =>
    `<button type="button" data-tab="${page}">${icon(name)}<span>${label}</span></button>`).join("");
  const backdrop = document.createElement("div");
  backdrop.className = "drawer-backdrop";
  document.body.append(bar, backdrop);

  const more = bar.querySelector('[data-tab="more"]');
  const sidebar = document.querySelector(".sidebar");
  const drawer = (open) => {
    document.body.classList.toggle("drawer", open);
    more.setAttribute("aria-expanded", String(open));
    if (open) sidebar.querySelector(".nav-item.active")?.focus({ preventScroll: true });
  };
  more.setAttribute("aria-expanded", "false");

  bar.addEventListener("click", (e) => {
    const page = e.target.closest("[data-tab]")?.dataset.tab;
    if (!page) return;
    if (page === "more") return drawer(!document.body.classList.contains("drawer"));
    drawer(false);
    go(page);
  });
  backdrop.addEventListener("click", () => drawer(false));
  sidebar.addEventListener("click", (e) => { if (e.target.closest(".nav-item, .engine-quota")) drawer(false); });
  document.addEventListener("keydown", (e) => { if (e.key === "Escape") drawer(false); });
  let startX = null;
  sidebar.addEventListener("touchstart", (e) => { startX = e.touches[0].clientX; }, { passive: true });
  sidebar.addEventListener("touchend", (e) => {
    if (startX !== null && startX - e.changedTouches[0].clientX > 60) drawer(false);
  }, { passive: true });

  // Pages also change from links inside the app, so follow the body attribute.
  const mark = () => {
    const page = document.body.dataset.page;
    const shown = tabs.some(([name]) => name === page) ? page : "more";
    bar.querySelectorAll("[data-tab]").forEach((b) => {
      b.classList.toggle("active", b.dataset.tab === shown);
      if (b.dataset.tab === shown) b.setAttribute("aria-current", "page");
      else b.removeAttribute("aria-current");
    });
  };
  new MutationObserver(mark).observe(document.body, { attributes: true, attributeFilter: ["data-page"] });
  mark();
})();
