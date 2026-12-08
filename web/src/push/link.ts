// Deep links from notifications: /?agent=<id>&open=<promptId|taskId>. The
// query is stripped at once; the chat jumps to the card when it is in the
// store, waiting a while for sync. A gone card just leaves the chat open.

import { effect, untracked } from "@preact/signals";
import { jumpRequest, prompts, tasks } from "../store/chat";

export interface AppLink {
  agentId: string;
  open?: string;
}

/** The link in url, or null (no agent, or another origin). */
export function parseLink(url: string, origin: string): AppLink | null {
  let u: URL;
  try {
    u = new URL(url, origin);
  } catch {
    return null;
  }
  if (u.origin !== origin) return null;
  const agentId = u.searchParams.get("agent");
  if (!agentId) return null;
  const open = u.searchParams.get("open");
  return open ? { agentId, open } : { agentId };
}

// requestJump (store/chat.ts), spelled out: calling it from this chunk too
// stops the first-screen bundle inlining its one call there (+20 B gz).
const jump = (id: string) => {
  jumpRequest.value = { id, n: (jumpRequest.value?.n ?? 0) + 1 };
};

const has = (link: AppLink, id: string) =>
  prompts(link.agentId).value.some((p) => p.id === id) || tasks(link.agentId).value.some((t) => t.id === id);

/**
 * Jumps to the link's card: at once when it is in the store, else when it
 * arrives within waitMs (default 10 s). Returns a disposer.
 */
export function followLink(link: AppLink, opts: { waitMs?: number } = {}): () => void {
  const id = link.open;
  if (!id) return () => {};
  if (untracked(() => has(link, id))) {
    jump(id);
    return () => {};
  }
  let timer: ReturnType<typeof setTimeout> | undefined;
  let dispose = () => {};
  const stop = () => {
    clearTimeout(timer);
    dispose();
  };
  dispose = effect(() => {
    if (!has(link, id)) return;
    stop();
    untracked(() => jump(id));
  });
  timer = setTimeout(stop, opts.waitMs ?? 10_000);
  return stop;
}

let following: () => void = () => {};

function open(url: string): void {
  const link = parseLink(url, location.origin);
  if (!link) return;
  following();
  following = followLink(link);
}

/** Follows the launch URL's link (stripping the query) and the service worker's OPEN_LINK messages. */
export function installLinks(): void {
  const url = location.href;
  if (parseLink(url, location.origin)) {
    history.replaceState(history.state, "", location.pathname);
    open(url);
  }
  navigator.serviceWorker?.addEventListener("message", (e: MessageEvent) => {
    const d = e.data as { type?: unknown; url?: unknown } | null;
    if (d?.type === "OPEN_LINK" && typeof d.url === "string") open(d.url);
  });
}
