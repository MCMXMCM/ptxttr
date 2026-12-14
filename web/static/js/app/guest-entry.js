import { normalizedPubkey } from "../session.js";

// A direct document request cannot carry the viewer header from local storage.
if (normalizedPubkey()) {
  delete document.body.dataset.guestDocument;
  await import("./entry.js");
  delete document.body.dataset.guestGeneration;
} else {
  await import("./guest-document.js");
}

const entryScript = document.querySelector("script[data-guest-entry]");
if (entryScript) entryScript.dataset.ready = "1";

// A tap can arrive while a locally signed-in viewer is loading the router.
// Replay it with its original note so relay hints survive that first tap.
export async function openGuestDocumentCard(href, target, event) {
  if (normalizedPubkey()) {
    const { activateRouteCardTarget } = await import("./document-router.js");
    if (activateRouteCardTarget(target, event)) return;
  }
  window.location.assign(href);
}
