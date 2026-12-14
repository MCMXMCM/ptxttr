import { initializeAppBootstrap } from "./bootstrap.js";

initializeAppBootstrap();

const feedShell = document.body?.classList?.contains("feed-shell");

if (feedShell) {
  const { initRouteLifecycle } = await import("./route-lifecycle.js");
  initRouteLifecycle();
  const { initDocumentRouter } = await import("./document-router.js");
  initDocumentRouter();
} else {
  await Promise.all([
    import("../session.js"),
    import("../notes.js"),
    import("../ascii.js"),
  ]);
}
