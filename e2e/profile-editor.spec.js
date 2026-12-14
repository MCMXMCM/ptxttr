import { test, expect } from "@playwright/test";
import { finalizeEvent } from "../web/static/lib/nostr-tools.js";
import { installMockNostrRelay } from "./helpers/mock-nostr-relay.js";

test("editing a profile preserves other fields and newer relay updates", async ({ page }) => {
  const key = new Uint8Array(32).fill(37);
  const relay = "wss://mock.ptxt.test";
  const metadata = { name: "Robin", banner: "https://example.test/banner.png", about: "Old bio" };
  const makeProfile = (content, at) => finalizeEvent({
    kind: 0, tags: [["i", "external-id"]], content: JSON.stringify(content), created_at: at,
  }, key);
  const original = makeProfile(metadata, 100);
  const events = await installMockNostrRelay(page, { relayURL: relay, events: [original] });
  await page.addInitScript(({ pubkey, relay }) => {
    localStorage.setItem("ptxt_nostr_session", JSON.stringify({ pubkey, method: "nip07" }));
    localStorage.setItem("ptxt_relays", JSON.stringify([relay]));
    window.nostr = {
      getPublicKey: async () => pubkey,
      getRelays: async () => ({ [relay]: { read: true, write: true } }),
      signEvent: async (draft) => {
        window.capturedDraft = draft;
        throw new Error("User rejected signing");
      },
    };
  }, { pubkey: original.pubkey, relay });

  await page.goto("/profile/edit");
  await expect(page.getByLabel("Name", { exact: true })).toHaveValue("Robin");
  await page.getByRole("textbox", { name: "About", exact: true }).fill("");
  await page.getByLabel("Display name", { exact: true }).fill("Library reader");
  events.push(makeProfile({ ...metadata, name: "Robin B." }, 200));
  await page.getByRole("button", { name: "Publish Metadata" }).click();
  await expect(page.locator("[data-profile-metadata-status]")).toContainText("rejected");
  const draft = await page.evaluate(() => window.capturedDraft);
  expect(JSON.parse(draft.content)).toEqual({
    name: "Robin B.", display_name: "Library reader", banner: metadata.banner,
  });
  expect(draft.tags).toContainEqual(["i", "external-id"]);
});
