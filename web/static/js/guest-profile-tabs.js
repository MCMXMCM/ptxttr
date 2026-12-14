import { wireAvatarImageFallbacks } from "./layout.js";
import { initViewMore } from "./notes.js";

const loaded = new Set(["posts", "identifiers", "relays"]);

function fragmentForInput(input) {
	return String(input?.id || "").replace(/^user-tab-/, "");
}

async function loadPanel(fragment) {
	if (!fragment || loaded.has(fragment)) return;
	const panel = document.querySelector(`#user-panel-${CSS.escape(fragment)}`);
	if (!(panel instanceof HTMLElement)) return;
	const target = (fragment === "replies" || fragment === "media")
		? (panel.querySelector("[data-profile-feed]") || panel)
		: panel;
	const url = new URL(window.location.href);
	url.searchParams.set("fragment", fragment);
	try {
		const response = await fetch(url.pathname + url.search, { headers: { Accept: "text/html" } });
		if (!response.ok) throw new Error(`HTTP ${response.status}`);
		const html = await response.text();
		target.innerHTML = html.trim() || '<p class="muted">Nothing cached for this tab.</p>';
		if (fragment === "replies" || fragment === "media") {
			const pager = panel.querySelector(`[data-load-more][data-fragment="${CSS.escape(fragment)}"]`);
			if (pager instanceof HTMLButtonElement) {
				const hasMore = response.headers.get("X-Ptxt-Has-More") === "1";
				pager.dataset.cursor = response.headers.get("X-Ptxt-Cursor") || "";
				pager.dataset.cursorId = response.headers.get("X-Ptxt-Cursor-Id") || "";
				pager.dataset.hasMore = hasMore ? "1" : "0";
				pager.hidden = !hasMore;
			}
			const { initFeedLoadMore } = await import("./feed.js");
			initFeedLoadMore(panel);
		}
		loaded.add(fragment);
		initViewMore(panel);
		wireAvatarImageFallbacks(panel);
		const { refreshAscii } = await import("./ascii.js");
		refreshAscii(panel);
	} catch {
		target.innerHTML = '<p class="muted">This tab could not be loaded. <button type="button" data-profile-tab-retry>Retry</button></p>';
		target.querySelector("[data-profile-tab-retry]")?.addEventListener("click", () => void loadPanel(fragment), { once: true });
	}
}

export function initGuestProfileTabs() {
	// Profile posts are server-rendered, so initialize their scroll sentinel
	// without waiting for a manual Load more click.
	void import("./feed.js").then(({ initFeedLoadMore }) => initFeedLoadMore(document));
	document.querySelectorAll('input[name="user-tab"]').forEach((input) => {
		input.addEventListener("change", () => {
			if (input.checked) void loadPanel(fragmentForInput(input));
		});
	});
	document.querySelectorAll("[data-profile-tab]").forEach((button) => {
		button.addEventListener("click", () => {
			const input = document.getElementById(button.dataset.profileTab || "");
			if (!(input instanceof HTMLInputElement)) return;
			input.checked = true;
			input.dispatchEvent(new Event("change", { bubbles: true }));
		});
	});
}
