// The phone parts of the desktop interface: a bottom bar, the sidebar as a
// drawer, an add box that opens on demand and live chat over the preview.
// mobile.css decides when each shows. Uses helpers from app.js.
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
  let lastPage = document.body.dataset.page;
  const mark = () => {
    const page = document.body.dataset.page;
    if (page !== lastPage) adding(false);
    lastPage = page;
    const shown = tabs.some(([name]) => name === page) ? page : "more";
    bar.querySelectorAll("[data-tab]").forEach((b) => {
      b.classList.toggle("active", b.dataset.tab === shown);
      if (b.dataset.tab === shown) b.setAttribute("aria-current", "page");
      else b.removeAttribute("aria-current");
    });
  };
  const phone = matchMedia("(max-width: 820px), (max-height: 500px) and (pointer: coarse)");
  const quick = $("#quickAdd");
  const plus = document.createElement("button");
  plus.type = "button";
  plus.className = "icon-btn phone-add";
  plus.setAttribute("aria-label", "Add an account");
  plus.innerHTML = icon("plus");
  $(".topbar-right").prepend(plus);
  const adding = (on) => {
    document.body.classList.toggle("adding", on);
    plus.setAttribute("aria-expanded", String(on));
    if (!on && phone.matches) quick.blur(); // or the next focus() would not reopen it
  };
  adding(false);
  quick.addEventListener("focus", () => adding(true)); // also from "Add account" links
  plus.addEventListener("click", () => {
    const on = !document.body.classList.contains("adding");
    adding(on);
    if (on) quick.focus();
  });
  // On a phone, live chat sits on the preview instead of below everything else.
  const chat = $("#liveChat");
  const rail = chat.parentElement;
  const place = () => (phone.matches ? $("#heroStage") : rail).append(chat);
  phone.addEventListener("change", place);
  place();
  // The box changes size with the video; keep the newest line in view.
  const lines = $("#liveChatList");
  new ResizeObserver(() => { if (phone.matches) lines.scrollTop = lines.scrollHeight; }).observe(lines);
  const chatButton = document.createElement("button");
  chatButton.type = "button";
  chatButton.className = "icon-btn phone-chat";
  chatButton.setAttribute("aria-label", "Chat on the video");
  chatButton.innerHTML = icon("chat");
  $("#fullscreenBtn").before(chatButton);
  const showChat = (on) => {
    document.body.classList.toggle("chat-off", !on);
    chatButton.setAttribute("aria-pressed", String(on));
    localStorage.setItem("tk.phone_chat", on ? "1" : "0");
    if (on) renderLiveChat();
  };
  showChat(localStorage.getItem("tk.phone_chat") !== "0");
  chatButton.addEventListener("click", () => {
    // With no chat to show, say how to get one.
    if (chat.hidden) {
      showChat(true);
      if (chat.hidden) toast(chatReady() ? "Turn on Chat for this creator on the Accounts page." : "Chat needs an Euler Stream key and no proxy. See Settings, Integrations.", "warn");
      return;
    }
    showChat(document.body.classList.contains("chat-off"));
  });

  new MutationObserver(mark).observe(document.body, { attributes: true, attributeFilter: ["data-page"] });
  mark();
})();
