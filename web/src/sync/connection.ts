// Client sync connection: one WebSocket per open client.
//
// On open it sends `hello{cursor}`, then flushes the outbox in order. The
// server replies with the events since the cursor (or a snapshot when the
// cursor predates its compacted journal) and then streams live. Every frame is
// applied to IndexedDB first and then to the in-memory store, strictly in
// arrival order.

import type { AckFrame, AnswerFrame, ClientFrame, Message, ServerFrame, TaskActionFrame } from "../protocol";
import { parseServerFrame } from "../protocol";
import {
  applyAck,
  applyEvents,
  applySnapshot,
  getCursor,
  getOutbox,
  loadPrompts,
  loadRecent,
  loadTasks,
  putOutbox,
  type DB,
} from "../store/db";
import {
  applyLive,
  freshIds,
  markAwaiting,
  connection as connectionState,
  hydrate,
  hydratePrompts,
  hydrateTasks,
  messages,
  OFFLINE_COPY,
  promptAgents,
  remove,
  replaceAgents,
  releaseRequester,
  setRequester,
  setStatus,
  upsert,
  upsertAgent,
  upsertPrompt,
  upsertTask,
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
  /**
   * Sends an answer or task action and resolves with its ack, or rejects with
   * a message fit to show. Never queued: it fails at once while offline. If
   * the socket drops before the ack, it is resent (same clientId, so the
   * server handles it once) when the connection comes back, until it times out.
   */
  request(f: AnswerFrame | TaskActionFrame): Promise<AckFrame>;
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

/** How long an answer or task action may wait for its ack. */
export const REQUEST_TIMEOUT_MS = 30_000;
export const REQUEST_TIMEOUT_COPY = "Couldn't send that. Try again.";

interface PendingRequest {
  frame: AnswerFrame | TaskActionFrame;
  resolve: (a: AckFrame) => void;
  reject: (e: Error) => void;
  timer: ReturnType<typeof setTimeout>;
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
  /** Answers and task actions waiting for their ack, by clientId. */
  const pending = new Map<string, PendingRequest>();
  const settle = (clientId: string): PendingRequest | undefined => {
    const p = pending.get(clientId);
    if (p) {
      pending.delete(clientId);
      clearTimeout(p.timer);
    }
    return p;
  };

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
        // Answers and stops the old socket may not have delivered (steers
        // were given up when it closed). Ones already sent here are skipped.
        for (const p of pending.values()) {
          if (ws !== s || !isOpen(s)) return;
          if (sent.has(p.frame.clientId)) continue;
          if (sendFrame(s, p.frame)) sent.add(p.frame.clientId);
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
      giveUpSteers();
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
          else if (e.type === "prompt.upserted") upsertPrompt(e.data);
          else if (e.type === "task.upserted") upsertTask(e.data);
        }
        break;
      }
      case "snapshot": {
        await applySnapshot(db, f);
        replaceAgents(f.agents);
        const ids = new Set([...messages.value.keys(), ...f.agents.map((a) => a.id), ...f.messages.map((m) => m.agentId)]);
        for (const id of ids) hydrate(id, await loadRecent(db, id, CACHED_MESSAGES));
        const withCards = new Set([
          ...ids,
          ...promptAgents(),
          ...f.prompts.map((p) => p.agentId),
          ...f.tasks.map((t) => t.agentId),
        ]);
        for (const id of withCards) {
          hydratePrompts(id, await loadPrompts(db, id));
          hydrateTasks(id, await loadTasks(db, id));
        }
        break;
      }
      case "ack": {
        // Events before the ack are applied by now (frames run in order).
        const p = settle(f.clientId);
        if (p) {
          p.resolve(f);
          break;
        }
        const r = await applyAck(db, f.clientId, f.messageId);
        if (r) {
          if (r.removedId !== r.message.id) remove(r.message.agentId, r.removedId);
          upsert(r.message);
        }
        break;
      }
      case "error": {
        const p = f.clientId ? settle(f.clientId) : undefined;
        p?.reject(new Error(f.message));
        break;
      }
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
      giveUpSteers();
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

  /**
   * Steers still waiting when the socket drops are given up rather than
   * resent: unlike answers (and stops, which are harmless twice), the server
   * doesn't dedupe them by clientId, so a resend could steer twice.
   */
  function giveUpSteers(): void {
    for (const [id, p] of [...pending]) {
      if (p.frame.t === "task" && p.frame.action === "steer") settle(id)?.reject(new Error(REQUEST_TIMEOUT_COPY));
    }
  }

  const request = (frame: AnswerFrame | TaskActionFrame): Promise<AckFrame> => {
    const s = ws;
    if (closed || !isOpen(s)) return Promise.reject(new Error(OFFLINE_COPY));
    const sent = sentOnSocket;
    return new Promise<AckFrame>((resolve, reject) => {
      const timer = setTimeout(() => {
        if (settle(frame.clientId)) reject(new Error(REQUEST_TIMEOUT_COPY));
      }, REQUEST_TIMEOUT_MS);
      pending.set(frame.clientId, { frame, resolve, reject, timer });
      if (!sendFrame(s, frame)) {
        settle(frame.clientId);
        reject(new Error(OFFLINE_COPY));
        return;
      }
      // The flush on open must not send it again on this socket.
      sent.add(frame.clientId);
    });
  };
  setRequester(request);

  return {
    request,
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
      releaseRequester(request);
      for (const id of [...pending.keys()]) settle(id)?.reject(new Error(OFFLINE_COPY));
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
