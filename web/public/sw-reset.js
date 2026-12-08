// Emergency kill switch. Copy this file over dist/sw.js to make every client
// drop the service worker and its caches; the app then loads from the network.
// See web/README.md.
self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (event) => {
  event.waitUntil(
    (async () => {
      const keys = await caches.keys();
      await Promise.all(keys.map((k) => caches.delete(k)));
      await self.registration.unregister();
      // Reload every page this worker still controls. A page may itself be
      // reloading right now (the app reloads when its controller changes),
      // and in Firefox that reload is controlled by this worker while it is
      // activating: keep looking for a moment so it is caught too. A
      // navigated page is no longer controlled (the registration is gone),
      // so nothing is reloaded twice.
      const done = new Set();
      for (let i = 0; i < 30; i++) {
        const clients = await self.clients.matchAll({ type: "window" });
        for (const c of clients) {
          if (done.has(c.id)) continue;
          done.add(c.id);
          c.navigate(c.url).catch(() => {});
        }
        await new Promise((r) => setTimeout(r, 100));
      }
    })(),
  );
});
