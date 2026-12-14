(function () {
  // Server-rendered cards work as soon as they appear. The signed-in router
  // takes over in its capture-phase listener once the local session loads.
  document.addEventListener("click", (event) => {
    if (!document.body?.hasAttribute("data-guest-generation")) return;
    if (event.defaultPrevented || (typeof event.button === "number" && event.button !== 0) ||
      event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    const target = event.target;
    // The signed-in router can replace the first-paint card while opening a
    // thread. Deliver an early reply to the matching card after that handoff.
    const reply = target.closest?.("a[data-reply-action]");
    const entry = document.querySelector("script[data-guest-entry]");
    if (reply?.closest("#thread-focus, .thread-replies, #thread-ancestors") && entry && !entry.dataset.ready) {
      const id = reply.dataset.replyTargetId;
      const path = location.pathname;
      event.preventDefault();
      event.stopImmediatePropagation();
      void import(entry.src).then(() => {
        if (location.pathname !== path) return;
        const targets = document.querySelectorAll(`a[data-reply-action][data-reply-target-id="${CSS.escape(id)}"]`);
        const current = Array.from(targets).find((node) => node.getClientRects().length);
        current?.click();
      }).catch(() => window.location.assign(reply.href));
      return;
    }
    if (!(target instanceof Element) || target.closest("a, button, input, select, textarea, label, video, audio, [role='button'], [contenteditable='true']")) return;
    const reference = target.closest("[data-ascii-ref-select-href]");
    const card = reference || target.closest(".note[data-ascii-select-href], .comment[data-ascii-select-href]");
    if (!(card instanceof HTMLElement)) return;
    const href = reference?.getAttribute("data-ascii-ref-select-href") || card.dataset.asciiSelectHref;
    if (!href || !href.startsWith("/thread/")) return;
    event.preventDefault();
    if (entry) {
      void import(entry.src).then((module) => module.openGuestDocumentCard(href, target, event))
        .catch(() => window.location.assign(href));
    } else {
      window.location.assign(href);
    }
  });

  function resolveThreadViewMode() {
    try {
      if (sessionStorage.getItem("ptxtTreeToThreadLinear") === "1") {
        return "thread";
      }
      var state = history.state;
      if (state && typeof state === "object" && state.ptxt && typeof state.ptxt === "object") {
        if (state.ptxt.threadView === "tree") return "tree";
        if (state.ptxt.threadView === "linear") return "thread";
      }
      if (String(localStorage.getItem("ptxt_thread_render_mode") || "").trim().toLowerCase() === "tree") {
        return "tree";
      }
    } catch (error) {
      /* ignore quota / private mode */
    }
    return "thread";
  }

  window.__ptxtResolveThreadViewMode = resolveThreadViewMode;
  document.documentElement.dataset.ptxtThreadView = resolveThreadViewMode();

  try {
    var rawImageMode = String(localStorage.getItem("ptxt_image_mode") || "").trim().toLowerCase();
    document.documentElement.dataset.ptxtImageMode =
      rawImageMode === "0" || rawImageMode === "false" || rawImageMode === "off"
        ? "off"
        : "on";
  } catch (error) {
    document.documentElement.dataset.ptxtImageMode = "on";
  }
})();
