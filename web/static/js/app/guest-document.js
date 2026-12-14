import "../layout.js";
import { initViewMore } from "../notes.js";
import { initGuestDocumentPrefetch } from "../guest-document-prefetch.js";
import { initGuestFeedStatus } from "../guest-feed-status.js";

initGuestFeedStatus();
initViewMore(document);
initGuestDocumentPrefetch();

const enhanceASCII = () => void import("../ascii.js");
if (typeof requestIdleCallback === "function") {
	requestIdleCallback(enhanceASCII, { timeout: 5000 });
} else {
	window.setTimeout(enhanceASCII, 3000);
}

// An image can be tapped before the idle ASCII pass binds its gallery.
document.addEventListener("click", async (event) => {
	const trigger = event.target.closest?.("[data-media-grid-open]");
	const grid = trigger?.closest(".note-media-grid");
	const note = grid?.closest("[data-ascii-kind]");
	if (!note || grid.dataset.mediaGridBound === "1") return;
	const signature = grid.parentElement.dataset.mediaGridSignature;
	const index = trigger.dataset.mediaGridOpen;
	event.preventDefault();
	const { refreshAsciiSync } = await import("../ascii.js");
	if (!note.isConnected) return;
	refreshAsciiSync(note);
	const wrap = note.querySelector(`[data-media-grid-signature="${CSS.escape(signature)}"] .note-media-grid[data-media-grid-bound]`);
	wrap?.querySelector(`[data-media-grid-open="${CSS.escape(index)}"]`)?.click();
});

let feedModuleLoaded = false;
document.addEventListener("click", (event) => {
	const button = event.target?.closest?.("[data-load-more]");
	if (!(button instanceof HTMLButtonElement) || feedModuleLoaded) return;
	event.preventDefault();
	event.stopImmediatePropagation();
	void import("../feed.js").then(() => {
		feedModuleLoaded = true;
		button.click();
	});
}, true);

if (document.querySelector("[data-profile-shell]")) {
	void import("../guest-profile-tabs.js").then(({ initGuestProfileTabs }) => initGuestProfileTabs());
}

if (window.location.pathname.startsWith("/thread/")) {
	let threadInteractionsLoaded = false;
	let threadInteractionsPromise = null;
	const loadThreadInteractions = () => {
		if (threadInteractionsPromise) return threadInteractionsPromise;
		threadInteractionsPromise = import("../thread.js").then(({ initThreadPage }) => {
			threadInteractionsLoaded = true;
			initThreadPage();
		});
		return threadInteractionsPromise;
	};
	// Anonymous thread documents intentionally defer the full OP-rooted tree.
	// When the early preference bootstrap selects tree mode, load that fragment
	// immediately; otherwise the valid linear thread is hidden behind an empty
	// tree host until the user happens to click a thread control.
	if (document.documentElement.dataset.ptxtThreadView === "tree" || window.location.hash || new URLSearchParams(window.location.search).has("selected")) {
		void loadThreadInteractions();
	}
	document.addEventListener("click", (event) => {
		if (threadInteractionsLoaded) return;
		const control = event.target?.closest?.([
			"[data-thread-load-more]",
			"[data-thread-view-toggle]",
			"[data-thread-hidden-toggle]",
			"[data-thread-filtered-replies-toggle]",
			"[data-thread-tree-filtered-replies-toggle]",
			"[data-thread-other-replies-toggle]",
			"[data-thread-tree-media-toggle]",
			"[data-thread-tree-collapse]",
			"[data-reply-action]",
		].join(","));
		if (!(control instanceof HTMLElement)) return;
		event.preventDefault();
		event.stopImmediatePropagation();
		void loadThreadInteractions().then(() => {
			control.click();
		});
	}, true);
}
