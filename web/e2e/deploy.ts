// "Deploys" for update.spec.ts. The server serves `<root>/live`, a symlink
// that is swapped atomically to a fresh copy of a build (e2e/.builds/<id>,
// built by global-setup.ts), the way `pnpm build` replaces dist: the old
// build's files are gone from the server the moment the new one is live.

import {
  copyFileSync,
  cpSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  symlinkSync,
  unlinkSync,
  utimesSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { Page } from "@playwright/test";
import { BUILDS } from "./server";

export type BuildId = "a" | "b" | "c";

/** URL paths (without the leading slash) in a build's precache manifest. */
export function precacheManifest(id: BuildId): string[] {
  const sw = readFileSync(path.join(BUILDS, id, "sw.js"), "utf8");
  return [...sw.matchAll(/"url":"([^"]+)"/g)].map((m) => m[1]);
}

export class Deployment {
  readonly root: string;
  readonly live: string;
  private n = 0;

  constructor() {
    this.root = mkdtempSync(path.join(tmpdir(), "hermelien-deploy-"));
    this.live = path.join(this.root, "live");
  }

  /** Copies build `id` and makes it live. `edit` may change the copy first. */
  deploy(id: BuildId, edit?: (dir: string) => void): string {
    const dir = path.join(this.root, `${id}-${++this.n}`);
    cpSync(path.join(BUILDS, id), dir, { recursive: true });
    edit?.(dir);
    // Each deploy's files get a later modification time, whole seconds apart,
    // like real builds made seconds apart. (Last-Modified has 1 s resolution:
    // two deploys within one second would revalidate as 304 Not Modified.)
    const t = Math.floor(Date.now() / 1000) + 10 * this.n;
    for (const f of readdirSync(dir, { recursive: true, withFileTypes: true })) {
      if (f.isFile()) utimesSync(path.join(f.parentPath, f.name), t, t);
    }
    const tmp = path.join(this.root, `live-${this.n}.tmp`);
    symlinkSync(dir, tmp, "dir");
    renameSync(tmp, this.live); // atomic swap
    return dir;
  }

  /**
   * A deploy whose service worker cannot install: one precached file that is
   * new in this build (the lazy chunk; unchanged files are not refetched) 404s.
   */
  deployBroken(id: BuildId): void {
    this.deploy(id, (dir) => {
      const victim = precacheManifest(id).find((u) => /^assets\/metrics-.*\.js$/.test(u))!;
      unlinkSync(path.join(dir, victim));
    });
  }

  /** The emergency kill switch: sw-reset.js copied over sw.js (README). */
  deployKillSwitch(id: BuildId): void {
    this.deploy(id, (dir) => copyFileSync(path.join(dir, "sw-reset.js"), path.join(dir, "sw.js")));
  }

  cleanup(): void {
    rmSync(this.root, { recursive: true, force: true });
  }
}

export interface Builds {
  page: string | null;
  meta: string | null;
  worker: string | null;
}

/** The build ID as the page's JS, its meta tag and its active service worker see it. */
export async function builds(page: Page): Promise<Builds> {
  return page.evaluate(async () => {
    const worker = await (async () => {
      const reg = await navigator.serviceWorker?.getRegistration();
      const sw = reg?.active;
      if (!sw) return null;
      const ch = new MessageChannel();
      const reply = new Promise<string | null>((resolve) => {
        ch.port1.onmessage = (e) => resolve((e.data as { build?: string }).build ?? null);
        setTimeout(() => resolve(null), 2000);
      });
      sw.postMessage({ type: "GET_BUILD" }, [ch.port2]);
      return reply;
    })();
    return {
      page: window.__hermelien?.build ?? null,
      meta: document.querySelector('meta[name="hermelien-build"]')?.getAttribute("content") ?? null,
      worker,
    };
  });
}

/** Asks the browser to check for a new service worker (what the app does on launch, foreground, reconnect and every 30 min). */
export async function checkForUpdate(page: Page): Promise<void> {
  await page.evaluate(async () => {
    const reg = await navigator.serviceWorker.getRegistration();
    await reg?.update().catch(() => {});
  });
}

/** Emulates the app going to the background and back (visibilitychange). */
export async function setHidden(page: Page, hidden: boolean): Promise<void> {
  await page.evaluate((h) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => (h ? "hidden" : "visible") });
    Object.defineProperty(document, "hidden", { configurable: true, get: () => h });
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
}

/** Script and stylesheet URLs the page loaded (Resource Timing; the worker's own script aside). */
export async function loadedAssets(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    performance
      .getEntriesByType("resource")
      .map((e) => new URL(e.name))
      .filter((u) => u.origin === location.origin && /\.(js|css)$/.test(u.pathname) && u.pathname !== "/sw.js")
      .map((u) => u.pathname.slice(1)),
  );
}

/** Every URL path in CacheStorage, with the cached index.html's build ID. */
export async function cachedFiles(page: Page): Promise<{ paths: string[]; indexBuilds: string[] }> {
  return page.evaluate(async () => {
    const paths: string[] = [];
    const indexBuilds: string[] = [];
    for (const name of await caches.keys()) {
      const cache = await caches.open(name);
      for (const req of await cache.keys()) {
        const u = new URL(req.url);
        paths.push(u.pathname.slice(1));
        if (u.pathname === "/index.html") {
          const html = await (await cache.match(req))!.text();
          indexBuilds.push(/name="hermelien-build" content="([^"]*)"/.exec(html)?.[1] ?? "?");
        }
      }
    }
    return { paths, indexBuilds };
  });
}
