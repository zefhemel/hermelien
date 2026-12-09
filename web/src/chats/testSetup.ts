// Shared by the menu's tests: a screen width for matchMedia, a fake sessions
// API on fetch, an IntersectionObserver whose end-of-list can be scrolled to.

import { vi } from "vitest";
import type { Agent, SessionPage, SessionSummary } from "../protocol";
import { deleteDB, openDB, type DB } from "../store/db";

export const screen = { wide: true };
const mediaListeners = new Set<() => void>();

/** Resizes the screen across the 900 px line, telling matchMedia listeners. */
export function setWide(wide: boolean): void {
  screen.wide = wide;
  for (const f of mediaListeners) f();
}

export function stubMedia(): void {
  vi.stubGlobal("matchMedia", (q: string) => ({
    get matches() {
      return q.includes("min-width: 900px") ? screen.wide : false;
    },
    addEventListener: (_: string, f: () => void) => mediaListeners.add(f),
    removeEventListener: (_: string, f: () => void) => mediaListeners.delete(f),
  }));
}

export const NOW = Date.parse("2026-12-09T12:00:00Z");
export const iso = (minAgo: number) => new Date(NOW - minAgo * 60_000).toISOString();

export function summary(over: Partial<SessionSummary> = {}): SessionSummary {
  return {
    id: "s1",
    title: "Trip planning",
    preview: "Find me a train",
    source: "desktop",
    lastActiveAt: iso(2),
    messages: 4,
    running: false,
    home: false,
    open: false,
    readOnly: false,
    ...over,
  };
}

export function agent(id: string, title = ""): Agent {
  return { id, name: id, title, avatar: "", status: "", unread: 0 };
}

export interface Call {
  method: string;
  path: string;
  params: URLSearchParams;
  body?: unknown;
}

/** A fake sessions API: pages per agent (by cursor; "" is the first), and archive answers. */
export function stubApi(pages: Record<string, Record<string, SessionPage>>, archive: () => Response = () => new Response(null, { status: 204 })) {
  const calls: Call[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const u = new URL(url, "http://test");
      const call: Call = { method: init?.method ?? "GET", path: u.pathname, params: u.searchParams };
      if (init?.body) call.body = JSON.parse(init.body as string);
      calls.push(call);
      if (call.method === "POST") return archive();
      const agentId = decodeURIComponent(u.pathname.split("/")[3]);
      const page = pages[agentId]?.[u.searchParams.get("cursor") ?? ""];
      if (!page) return new Response(JSON.stringify({ error: "Unknown agent." }), { status: 404 });
      return new Response(JSON.stringify(page), { status: 200 });
    }),
  );
  return calls;
}

/** IntersectionObservers made, so a test can bring the end of a list into view. */
export const observers: { cb: IntersectionObserverCallback; els: Element[] }[] = [];

export function stubObserver(): void {
  observers.length = 0;
  vi.stubGlobal(
    "IntersectionObserver",
    class {
      rec: { cb: IntersectionObserverCallback; els: Element[] };
      constructor(cb: IntersectionObserverCallback) {
        this.rec = { cb, els: [] };
        observers.push(this.rec);
      }
      observe(el: Element) {
        this.rec.els.push(el);
      }
      disconnect() {
        this.rec.els = [];
      }
    },
  );
}

/** Scrolls every observed end-of-list into view. */
export function scrollToEnd(): void {
  for (const o of observers) {
    if (o.els.length) o.cb(o.els.map((target) => ({ target, isIntersecting: true }) as IntersectionObserverEntry), {} as IntersectionObserver);
  }
}

/** Opens a fresh app cache (store/db.ts `cache`, as main.tsx does) for a test; close it after. */
export async function freshCache(): Promise<DB> {
  await deleteDB();
  return openDB();
}
