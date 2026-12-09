// Deep links from notifications and Copy link: /?agent=<id>, with
// &session=<sid> for a chat other than the Bot Chat and &open=<promptId|taskId>
// for a card. The query is stripped at once. The link's chat is shown
// (through the chats chunk, as an @session chip's) unless it already is; then
// the chat jumps to the card when it is in the store, waiting a while for
// sync. A gone card just leaves the chat open.

import { effect, untracked } from "@preact/signals";
import { chatsModule, loadChats } from "../chat/lazyChats";
import { chatKey } from "../model";
import { agents, currentAgent, currentChatKey, jumpRequest, prompts, tasks } from "../store/chat";

export interface AppLink {
  agentId: string;
  session?: string;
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
  const link: AppLink = { agentId };
  const session = u.searchParams.get("session");
  // An id with "/" is no session id: the link is the Bot Chat's.
  if (session && !session.includes("/")) link.session = session;
  const open = u.searchParams.get("open");
  if (open) link.open = open;
  return link;
}

// requestJump (store/chat.ts), spelled out: calling it from this chunk too
// stops the first-screen bundle inlining its one call there (+20 B gz).
const jump = (id: string) => {
  jumpRequest.value = { id, n: (jumpRequest.value?.n ?? 0) + 1 };
};

const has = (link: AppLink, id: string) => {
  const chat = chatKey(link.agentId, link.session);
  return prompts(chat).value.some((p) => p.id === id) || tasks(chat).value.some((t) => t.id === id);
};

/**
 * Shows the link's chat, unless it is shown already, once its agent is served
 * (a first launch learns the agents from the server), through the chats
 * chunk; then, with a card in the link, jumps to it once that chat is shown
 * and the card is in the store. Gives up after waitMs (default 10 s): an agent
 * not served is never switched to. Returns a disposer.
 */
export function followLink(link: AppLink, opts: { waitMs?: number } = {}): () => void {
  const chat = chatKey(link.agentId, link.session);
  const id = link.open;
  let asked = false;
  let done = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let dispose = () => {};
  const stop = () => {
    done = true;
    clearTimeout(timer);
    dispose();
  };
  dispose = effect(() => {
    if (done) return;
    if (currentChatKey(currentAgent.value) !== chat) {
      if (!asked && agents.value.has(link.agentId)) {
        asked = true;
        const { agentId, session = "" } = link;
        // Not once a later link took over, or after giving up.
        void loadChats().then(() => done || chatsModule.peek()?.openRef(agentId, session));
      }
      return;
    }
    if (id && !has(link, id)) return;
    stop();
    if (id) untracked(() => jump(id));
  });
  if (done) dispose();
  else timer = setTimeout(stop, opts.waitMs ?? 10_000);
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
