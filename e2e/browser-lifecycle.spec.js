// @ts-check
import { test, expect } from "@playwright/test";

import {
  AUTHOR_PK,
  FEED_NOTE_ID,
  ROOT_ID,
  buildCombinedFixture,
} from "./helpers/nostr-fixtures.js";
import { installRelayNativeE2E } from "./helpers/mock-nostr-relay.js";

test.describe("browser lifecycle", () => {
  test("pageshow bfcache restore does not stack polling timers", async ({ page, request }) => {
    const seed = await request.post(`/debug/seed-note?id=${ROOT_ID}&pubkey=${AUTHOR_PK}`);
    expect(seed.ok()).toBeTruthy();

    await page.addInitScript(() => {
      const nativeSetInterval = window.setInterval.bind(window);
      const nativeClearInterval = window.clearInterval.bind(window);
      const active = new Set();
      // Count the feed poll, excluding short-lived loader and animation intervals.
      window.setInterval = (handler, timeout, ...args) => {
        const id = nativeSetInterval(handler, timeout, ...args);
        if (timeout === 30_000 || timeout === 120_000) active.add(id);
        return id;
      };
      window.clearInterval = (id) => {
        active.delete(id);
        return nativeClearInterval(id);
      };
      window.__ptxtIntervalStats = () => active.size;
    });

    await installRelayNativeE2E(page, {
      events: buildCombinedFixture(),
      wotEnabled: false,
      responseDelayMs: 200,
    });

    await page.goto("/feed");
    await expect(page.locator(`#feed #note-${FEED_NOTE_ID}`)).toBeVisible({ timeout: 30_000 });
    await expect.poll(() => page.evaluate(() => window.__ptxtIntervalStats())).toBe(1);

    await page.evaluate(() => {
      const event = new Event("pageshow");
      Object.defineProperty(event, "persisted", { value: true });
      window.dispatchEvent(event);
      window.dispatchEvent(event);
    });

    const after = await page.evaluate(() => window.__ptxtIntervalStats());
    expect(after).toBe(1);
  });
});
