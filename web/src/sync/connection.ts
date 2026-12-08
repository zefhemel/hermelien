// Client sync connection: one WebSocket per open client.
//
// On open it sends `hello{cursor}`, then flushes the outbox in order. The
// server replies with the events since the cursor (or a snapshot when the
// cursor predates its compacted journal) and then streams live. Every frame is
// applied to IndexedDB first and then to the in-memory store, strictly in
// arrival order.

import type { ClientFrame, Message, ServerFrame } from "../protocol";
import { parseServerFrame } from "../protocol";
import {
  applyAck,
  applyEvents,
  applySnapshot,
  getCursor,
  getOutbox,
  loadRecent,
  putOutbox,
  type DB,
} from "../store/db";
import {
  applyLive,
  freshIds,
  markAwaiting,
  connection as connectionState,
  hydrate,
  messages,
  remove,
  replaceAgents,
  setStatus,
  upsert,
  upsertAgent,
  type ConnectionState,
} from "../store/chat";
import { checkForUpdates } from "../update";

export interface ConnectOptions {
  url: string;
  db: DB;
  onFrame?: (f: ServerFrame) => void;
  /** WebSocket constructor (tests inject a mock). */
  WebSocket?: typeof WebSocket;
  minDelayMs?: number;
  maxDelayMs?: number;
  /**
   * A socket closed without ever opening (the server is down, or refused the
   * upgrade, e.g. 401 without a login session: browsers don't show the status).
   * The app asks /api/session which one it was.
   */
  onRejected?: () => void;
}

export interface Connection {
  /** Sends a message optimistically; it is queued in the outbox until acked. */
  send(agentId: string, text: string): Message;
  /**
   * Resends a failed user message under its original clientId; the server
   * retries a failed send once per clientId. Other messages are ignored.
   */
  retry(msg: Message): void;
  /** Reconnects now if not connected (e.g. the app became visible). */
  wake(): void;
  close(): void;
  readonly state: ConnectionState;
}

const OPEN = 1;

function newClientId(): string {
  const c = globalThis.crypto;
  if (c?.randomUUID) return c.randomUUID();
  const b = new Uint8Array(16);
  c.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, "0")).join("");
}

/** How many cached messages a chat holds in memory (the IndexedDB purge keeps 2000). */
export const CACHED_MESSAGES = 2000;

export function connect(opts: ConnectOptions): Connection {
  const { db, url } = opts;
  const WS = opts.WebSocket ?? WebSocket;
  const minDelay = opts.minDelayMs ?? 500;
  const maxDelay = opts.maxDelayMs ?? 15_000;

  let ws: WebSocket | null = null;
  let attempts = 0;
  let everOpened = false;
  let closed = false;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  /** clientIds already sent on the current socket (send and flush never double up). */
  let sentOnSocket = new Set<string>();

  // All DB work runs through one queue, so frames apply in order and the hello
  // cursor reflects every frame received before the reconnect.
  let queue: Promise<unknown> = Promise.resolve();
  const enqueue = (fn: () => Promise<void> | void) => {
    queue = queue.then(fn).catch((err) => {
      console.error("hermelien sync:", err);
    });
  };

  const setState = (s: ConnectionState) => {
    connectionState.value = s;
  };

  const isOpen = (s: WebSocket | null): s is WebSocket => !!s && s.readyState === OPEN;

  const sendFrame = (s: WebSocket, f: ClientFrame): boolean => {
    try {
      s.send(JSON.stringify(f));
      return true;
    } catch {
      return false;
    }
  };

  const open = () => {
    if (closed) return;
    clearTimeout(retryTimer);
    retryTimer = undefined;
    if (!everOpened || attempts === 0) setState("connecting");
    let s: WebSocket;
    try {
      s = new WS(url);
    } catch {
      scheduleRetry();
      return;
    }
    ws = s;
    sentOnSocket = new Set();
    const sent = sentOnSocket;

    let opened = false;
    s.onopen = () => {
      if (ws !== s) return;
      opened = true;
      const reconnected = everOpened;
      attempts = 0;
      everOpened = true;
      setState("online");
      if (reconnected) checkForUpdates("reconnect");
      enqueue(async () => {
        if (ws !== s || !isOpen(s)) return;
        sendFrame(s, { t: "hello", cursor: await getCursor(db) });
        for (const item of await getOutbox(db)) {
          if (ws !== s || !isOpen(s)) return;
          if (sent.has(item.clientId)) continue;
          if (sendFrame(s, { t: "send", clientId: item.clientId, agentId: item.agentId, text: item.text })) {
            sent.add(item.clientId);
          }
        }
      });
    };
    s.onmessage = (ev: MessageEvent) => {
      if (ws !== s) return;
      let raw: unknown;
      try {
        raw = JSON.parse(String(ev.data));
      } catch {
        return;
      }
      const f = parseServerFrame(raw);
      if (!f) return;
      if (f.t === "live") {
        // Not journaled: apply straight away, no DB round trip per token.
        applyLive(f);
        opts.onFrame?.(f);
        return;
      }
      enqueue(() => handle(f));
    };
    s.onerror = () => {
      // onclose follows and schedules the retry.
    };
    s.onclose = () => {
      if (ws !== s) return;
      ws = null;
      if (closed) return;
      setState("offline");
      scheduleRetry();
      if (!opened) opts.onRejected?.();
    };
  };

  const scheduleRetry = () => {
    if (closed || retryTimer !== undefined) return;
    const base = Math.min(maxDelay, minDelay * 2 ** attempts);
    attempts++;
    const delay = Math.min(maxDelay, base * (0.8 + Math.random() * 0.4));
    retryTimer = setTimeout(() => {
      retryTimer = undefined;
      open();
    }, delay);
  };

  const handle = async (f: ServerFrame) => {
    switch (f.t) {
      case "events": {
        await applyEvents(db, f.events, f.cursor);
        for (const e of f.events) {
          if (e.type === "message.upserted") upsert(e.data);
          else if (e.type === "agent.upserted") upsertAgent(e.data);
          else if (e.type === "agent.status") setStatus(e.agentId, e.data.status);
        }
        break;
      }
      case "snapshot": {
        await applySnapshot(db, f);
        replaceAgents(f.agents);
        const ids = new Set([...messages.value.keys(), ...f.agents.map((a) => a.id), ...f.messages.map((m) => m.agentId)]);
        for (const id of ids) hydrate(id, await loadRecent(db, id, CACHED_MESSAGES));
        break;
      }
      case "ack": {
        const r = await applyAck(db, f.clientId, f.messageId);
        if (r) {
          if (r.removedId !== r.message.id) remove(r.message.agentId, r.removedId);
          upsert(r.message);
        }
        break;
      }
      case "error":
      case "live":
        break;
    }
    opts.onFrame?.(f);
  };

  const onOnline = () => wake();
  const onOffline = () => {
    setState("offline");
    // The socket may hang rather than close; drop it and retry with backoff.
    if (ws) {
      const s = ws;
      ws = null;
      try {
        s.close();
      } catch {
        // ignore
      }
      scheduleRetry();
    }
  };
  const onVisible = () => {
    if (typeof document !== "undefined" && document.visibilityState === "visible") wake();
  };

  function wake() {
    if (closed || ws) return;
    attempts = 0;
    clearTimeout(retryTimer);
    retryTimer = undefined;
    open();
  }

  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("online", onOnline);
    window.addEventListener("offline", onOffline);
  }
  if (typeof document !== "undefined" && typeof document.addEventListener === "function") {
    document.addEventListener("visibilitychange", onVisible);
  }

  open();

  return {
    send(agentId: string, text: string): Message {
      const clientId = newClientId();
      const msg: Message = {
        id: clientId,
        agentId,
        clientId,
        role: "user",
        text,
        state: "sending",
        createdAt: new Date().toISOString(),
      };
      freshIds.add(clientId);
      upsert(msg);
      markAwaiting(agentId);
      enqueue(async () => {
        await putOutbox(db, msg);
        const s = ws;
        if (isOpen(s) && !sentOnSocket.has(clientId)) {
          if (sendFrame(s, { t: "send", clientId, agentId, text })) sentOnSocket.add(clientId);
        }
      });
      return msg;
    },
    retry(msg: Message): void {
      const clientId = msg.clientId;
      if (msg.state !== "failed" || msg.role !== "user" || !clientId) return;
      const next: Message = { ...msg, state: "sending" };
      upsert(next);
      enqueue(async () => {
        await putOutbox(db, next);
        const s = ws;
        // It was sent before, possibly on this very socket: send it again.
        sentOnSocket.delete(clientId);
        if (isOpen(s) && sendFrame(s, { t: "send", clientId, agentId: msg.agentId, text: msg.text })) {
          sentOnSocket.add(clientId);
        }
      });
    },
    wake,
    close() {
      closed = true;
      clearTimeout(retryTimer);
      if (typeof window !== "undefined" && typeof window.removeEventListener === "function") {
        window.removeEventListener("online", onOnline);
        window.removeEventListener("offline", onOffline);
      }
      if (typeof document !== "undefined" && typeof document.removeEventListener === "function") {
        document.removeEventListener("visibilitychange", onVisible);
      }
      const s = ws;
      ws = null;
      s?.close();
    },
    get state() {
      return connectionState.value;
    },
  };
}
