/// <reference lib="webworker" />
// Service worker: precaches the app shell for instant, offline launch.
//
// Update rules (spec: "App updates"):
// - No skipWaiting() on install. A new worker waits until the page decides it
//   is a safe moment (src/update.ts) and posts {type:"SKIP_WAITING"}.
// - On activate it claims open clients; cleanupOutdatedCaches() and the
//   precache controller drop files from older builds, so a page never mixes builds.
import { cleanupOutdatedCaches, createHandlerBoundToURL, precacheAndRoute } from "workbox-precaching";
import { NavigationRoute, registerRoute } from "workbox-routing";
import { AVATAR_CACHE } from "./avatarCache";
import { onNotificationClick, onPush, onSubscriptionChange } from "./push/sw";

declare const self: ServiceWorkerGlobalScope;
declare const __BUILD_ID__: string;

const BUILD = __BUILD_ID__;

cleanupOutdatedCaches();
precacheAndRoute(self.__WB_MANIFEST);

// SPA navigations fall back to the precached shell. Server endpoints, media
// and anything that looks like a file are left to the network.
registerRoute(
  new NavigationRoute(createHandlerBoundToURL("/index.html"), {
    denylist: [/^\/(api|ws|media|debug)(\/|$)/, /\/[^/?]+\.[^/?]+$/],
  }),
);

// Agent pictures: versioned URLs (?v=<hash>) never change, so serve them from
// a cache first; they then show offline too. Kept outside the precache, which
// only holds the app shell.
registerRoute(
  ({ url, request }) =>
    request.method === "GET" && /^\/api\/agents\/[^/]+\/avatar$/.test(url.pathname) && url.searchParams.has("v"),
  async ({ request }) => {
    const cache = await caches.open(AVATAR_CACHE);
    const hit = await cache.match(request);
    if (hit) return hit;
    const res = await fetch(request);
    if (res.ok) await cache.put(request, res.clone());
    return res;
  },
);

self.addEventListener("message", (event) => {
  const type = (event.data as { type?: string } | null)?.type;
  if (type === "SKIP_WAITING") {
    void self.skipWaiting();
  } else if (type === "GET_BUILD") {
    // Reply on the MessageChannel port if given, else to the sender.
    const reply = { type: "BUILD", build: BUILD };
    if (event.ports[0]) event.ports[0].postMessage(reply);
    else (event.source as Client | null)?.postMessage(reply);
  }
});

self.addEventListener("activate", (event) => {
  event.waitUntil(self.clients.claim());
});

// Push notifications (src/push/sw.ts).
self.addEventListener("push", (event) => event.waitUntil(onPush(event.data, self)));
self.addEventListener("notificationclick", (event) => event.waitUntil(onNotificationClick(event.notification, self)));
self.addEventListener("pushsubscriptionchange", (event) => event.waitUntil(onSubscriptionChange(self, fetch)));
