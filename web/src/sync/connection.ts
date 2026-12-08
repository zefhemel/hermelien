// Client sync connection: one WebSocket per open client.
//
// On open it sends `hello{cursor}`, then flushes the outbox in order. The
// server replies with the events since the cursor (or a snapshot when the
// cursor predates its compacted journal) and then streams live. Every frame is
// applied to IndexedDB first and then to the in-memory store, strictly in
// arrival order. Without IndexedDB (some private modes) the cursor and the
// outbox live in memory instead, for as long as the page is open.
//
// A socket can die without closing (a phone tab suspended in the background
// keeps a dead one). On wake (visible again, back online) and every so often
// while visible, an open socket is pinged; one that stays silent is replaced.

import type {
  AckFrame,
  AnswerFrame,
  AnswerResult,
  ClientFrame,
  Event,
  Message,
  Prompt,
  QueueResult,
  ServerFrame,
  Snapshot,
  Task,
  QueueActionFrame,
  TaskActionFrame,
} from "../protocol";
import { ANSWER_RESULTS, MAX_SEND_BYTES, parseServerFrame, QUEUE_RESULTS } from "../protocol";
import { applied, applyAck, failSend, replaceOptimistic, type Applied } from "../store/apply";
import {
  ackOutbox,
  applyEvents,
  applySnapshot,
  failOutbox,
  getCursor,
  getOutbox,
  loadPrompts,
  loadRecent,
  loadTasks,
  putOutbox,
  type DB,
  type OutboxItem,
} from "../store/db";
import {
  applyLive,
  markAwaiting,
  connection as connectionState,
  hydrate,
  hydratePrompts,
  hydrateTasks,
  messages,
  promptAgents,
  replaceAgents,
  setStatus,
  status,
  upsert,
  upsertAgent,
  upsertPrompt,
  upsertTask,
  type ConnectionState,
} from "../store/chat";
import { checkForUpdates } from "../update";
import { newClientId, SyncError } from "./actions";

export interface ConnectOptions {
  url: string;
  /** The IndexedDB cache; null when IndexedDB is unavailable. */
  db: DB | null;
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
  /** How long a pinged socket may stay silent before it is replaced. */
  pongTimeoutMs?: number;
  /** While visible, an open socket silent for this long is pinged. */
  heartbeatMs?: number;
}

/** What a store holds for an agent after a snapshot, to hydrate the in-memory chat from. */
interface Cache {
  recent(agentId: string, n: number): Promise<Message[]>;
  prompts(agentId: string): Promise<Prompt[]>;
  tasks(agentId: string): Promise<Task[]>;
}

/**
 * What the connection keeps across reconnects: IndexedDB, or memory without
 * it. Mutators return what they wrote, for the in-memory chat to upsert.
 */
interface SyncStore {
  getCursor(): Promise<number>;
  getOutbox(): Promise<OutboxItem[]>;
  putOutbox(m: Message): Promise<void>;
  /** The failed message, or null if it was not in the outbox. */
  failOutbox(clientId: string): Promise<Message | null>;
  applyEvents(events: Event[], cursor: number): Promise<Applied>;
  applySnapshot(s: Snapshot): Promise<Cache>;
  /** The acked message, or null for a duplicate/unknown ack. */
  ackOutbox(clientId: string, messageId: string): Promise<Message | null>;
}

function idbStore(db: DB): SyncStore {
  const cache: Cache = {
    recent: (a, n) => loadRecent(db, a, n),
    prompts: (a) => loadPrompts(db, a),
    tasks: (a) => loadTasks(db, a),
  };
  return {
    getCursor: () => getCursor(db),
    getOutbox: () => getOutbox(db),
    putOutbox: (m) => putOutbox(db, m),
    failOutbox: (id) => failOutbox(db, id),
    applyEvents: (e, c) => applyEvents(db, e, c),
    applySnapshot: (s) => applySnapshot(db, s).then(() => cache),
    ackOutbox: (c, m) => ackOutbox(db, c, m),
  };
}

/**
 * No IndexedDB: only the cursor and the outbox, in memory; the chat itself is
 * the in-memory store, and `shown` reads a message from it.
 */
function memoryStore(shown: (agentId: string, id: string) => Message | undefined): SyncStore {
  let cursor = 0;
  let n = 0;
  const outbox = new Map<string, OutboxItem & { msg: Message }>();
  const take = (clientId: string) => {
    const item = outbox.get(clientId);
    outbox.delete(clientId);
    return item;
  };
  return {
    getCursor: async () => cursor,
    getOutbox: async () => [...outbox.values()].sort((a, b) => a.n - b.n),
    putOutbox: async (m) => {
      const clientId = m.clientId!;
      outbox.set(clientId, { clientId, agentId: m.agentId, text: m.text, createdAt: m.createdAt, n: ++n, msg: m });
    },
    failOutbox: async (clientId) => {
      const item = take(clientId);
      return item ? failSend(item.msg) : null;
    },
    applyEvents: async (e, c) => {
      cursor = c;
      return applied(e);
    },
    applySnapshot: async (s) => {
      cursor = s.cursor;
      // The snapshot, plus the sends still waiting in the outbox.
      const mine = <T extends { agentId: string }>(list: T[], agentId: string) => list.filter((x) => x.agentId === agentId);
      return {
        recent: async (agentId, max) =>
          // Server copies after the optimistic ones, which they replace (as in IndexedDB).
          [...mine([...outbox.values()], agentId).map((o) => o.msg), ...mine(s.messages, agentId)]
            .reduce<Message[]>(replaceOptimistic, [])
            .slice(-max),
        prompts: async (agentId) => mine(s.prompts, agentId),
        tasks: async (agentId) => mine(s.tasks, agentId),
      };
    },
    ackOutbox: async (clientId, messageId) => {
      const item = take(clientId);
      // As in IndexedDB: the server's copy (journaled before the ack, maybe
      // queued or failed) when there is one, else the optimistic copy.
      return item ? applyAck({ ...(shown(item.agentId, messageId) ?? item.msg), clientId }, messageId) : null;
    },
  };
}

/** Whether a message's text is too long for the server to take. */
function tooLong(text: string): boolean {
  // Cheap bound first: UTF-8 is at most 3 bytes per UTF-16 unit.
  return text.length * 3 > MAX_SEND_BYTES && new TextEncoder().encode(text).length > MAX_SEND_BYTES;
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
   * Sends an answer, task action or queue action and resolves with its result,
   * or rejects with a SyncError. Never queued: it fails at once while offline. If
   * the socket drops before the ack, it is resent (same clientId, so the
   * server handles it once) when the connection comes back, until it times out.
   */
  request(f: AnswerFrame): Promise<AnswerResult>;
  request(f: QueueActionFrame): Promise<QueueResult>;
  request(f: TaskActionFrame): Promise<void>;
  /** Reconnects now if not connected (e.g. the app became visible). */
  wake(): void;
  close(): void;
  readonly state: ConnectionState;
}

const OPEN = 1;

/** How long an answer or task action may wait for its ack. */
export const REQUEST_TIMEOUT_MS = 30_000;

interface PendingRequest {
  frame: AnswerFrame | TaskActionFrame | QueueActionFrame;
  resolve: (result: AckFrame["result"]) => void;
  reject: (e: Error) => void;
  timer: ReturnType<typeof setTimeout>;
}

/** How many cached messages a chat holds in memory (the IndexedDB purge keeps 2000). */
export const CACHED_MESSAGES = 2000;

export function connect(opts: ConnectOptions): Connection {
  const { url } = opts;
  const store = opts.db
    ? idbStore(opts.db)
    : memoryStore((agentId, id) => messages.value.get(agentId)?.find((m) => m.id === id));
  const WS = opts.WebSocket ?? WebSocket;
  const minDelay = opts.minDelayMs ?? 500;
  const maxDelay = opts.maxDelayMs ?? 15_000;
  const pongTimeout = opts.pongTimeoutMs ?? 5_000;
  const heartbeat = opts.heartbeatMs ?? 25_000;

  let ws: WebSocket | null = null;
  let attempts = 0;
  let everOpened = false;
  let closed = false;
  let retryTimer: ReturnType<typeof setTimeout> | undefined;
  /** The socket the hello went out on: sends wait for it (the flush after it sends them otherwise). */
  let helloed: WebSocket | null = null;
  /** Set while a ping waits for its pong. */
  let pongTimer: ReturnType<typeof setTimeout> | undefined;
  const now = () => Date.now();
  let lastHeard = now();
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
    clearTimeout(pongTimer);
    pongTimer = undefined;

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
        sendFrame(s, { t: "hello", cursor: await store.getCursor() });
        helloed = s;
        for (const item of await store.getOutbox()) {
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
      // Anything heard means the socket is alive.
      lastHeard = now();
      clearTimeout(pongTimer);
      pongTimer = undefined;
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
      clearTimeout(pongTimer);
      pongTimer = undefined;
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
        const out = await store.applyEvents(f.events, f.cursor);
        for (const m of out.messages) upsert(m);
        for (const a of out.agents) upsertAgent(a);
        for (const [id, s] of out.statuses) setStatus(id, s);
        for (const p of out.prompts) upsertPrompt(p);
        for (const t of out.tasks) upsertTask(t);
        break;
      }
      case "snapshot": {
        const cache = await store.applySnapshot(f);
        replaceAgents(f.agents);
        const ids = new Set([...messages.value.keys(), ...f.agents.map((a) => a.id), ...f.messages.map((m) => m.agentId)]);
        for (const id of ids) hydrate(id, await cache.recent(id, CACHED_MESSAGES));
        const withCards = new Set([
          ...ids,
          ...promptAgents(),
          ...f.prompts.map((p) => p.agentId),
          ...f.tasks.map((t) => t.agentId),
        ]);
        for (const id of withCards) {
          hydratePrompts(id, await cache.prompts(id));
          hydrateTasks(id, await cache.tasks(id));
        }
        break;
      }
      case "ack": {
        // Events before the ack are applied by now (frames run in order).
        const p = settle(f.clientId);
        if (p) {
          p.resolve(f.result);
          break;
        }
        const acked = await store.ackOutbox(f.clientId, f.messageId);
        if (acked) upsert(acked);
        break;
      }
      case "error": {
        if (!f.clientId) break;
        const p = settle(f.clientId);
        if (p) {
          p.reject(new SyncError("refused", f.message));
          break;
        }
        // A send the server refused (too long, malformed): it fails, and
        // leaves the outbox so it is not resent on every reconnect.
        const failed = await store.failOutbox(f.clientId);
        if (failed) upsert(failed);
        break;
      }
      case "live":
      case "pong":
        break;
    }
    opts.onFrame?.(f);
  };

  /** Drops the current socket (it may hang rather than close) and retries. */
  const dropSocket = () => {
    clearTimeout(pongTimer);
    pongTimer = undefined;
    if (!ws) return;
    const s = ws;
    ws = null;
    try {
      s.close();
    } catch {
      // ignore
    }
    giveUpSteers();
    scheduleRetry();
  };

  /** Pings an open socket; if nothing comes back in time, it is dead: replace it. */
  const probe = () => {
    const s = ws;
    if (closed || !isOpen(s) || pongTimer !== undefined) return;
    if (!sendFrame(s, { t: "ping" })) {
      dropSocket();
      setState("offline");
      return;
    }
    pongTimer = setTimeout(() => {
      pongTimer = undefined;
      if (ws !== s) return;
      setState("offline");
      attempts = 0;
      dropSocket();
    }, pongTimeout);
  };

  const onOnline = () => wake();
  const onOffline = () => {
    setState("offline");
    dropSocket();
  };
  const onVisible = () => {
    if (typeof document !== "undefined" && document.visibilityState === "visible") wake();
  };

  function wake() {
    if (closed) return;
    if (ws) {
      // It may have died silently while the page was away.
      probe();
      return;
    }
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

  const visible = () => typeof document === "undefined" || document.visibilityState !== "hidden";
  const heartbeatTimer = setInterval(() => {
    if (visible() && now() - lastHeard >= heartbeat) probe();
  }, heartbeat);

  open();

  /**
   * Steers and waiting-message actions still waiting when the socket drops are given up rather than
   * resent: unlike answers (and stops, which are harmless twice), the server
   * doesn't dedupe them by clientId, so a resend could steer twice.
   */
  function giveUpSteers(): void {
    for (const [id, p] of [...pending]) {
      const steer = p.frame.t === "task" && p.frame.action === "steer";
      if (steer || p.frame.t === "queueAction") settle(id)?.reject(new SyncError("timeout"));
    }
  }

  function request(f: AnswerFrame): Promise<AnswerResult>;
  function request(f: QueueActionFrame): Promise<QueueResult>;
  function request(f: TaskActionFrame): Promise<void>;
  function request(frame: AnswerFrame | TaskActionFrame | QueueActionFrame): Promise<AnswerResult | QueueResult | void> {
    const s = ws;
    if (closed || !isOpen(s)) return Promise.reject(new SyncError("offline"));
    const sent = sentOnSocket;
    return new Promise<AnswerResult | QueueResult | void>((resolve, reject) => {
      const timer = setTimeout(() => {
        if (settle(frame.clientId)) reject(new SyncError("timeout"));
      }, REQUEST_TIMEOUT_MS);
      // An ack with no (or an unknown) result: resolved / done.
      const result = (r: AckFrame["result"]) =>
        frame.t === "answer"
          ? ANSWER_RESULTS.find((x) => x === r) ?? "resolved"
          : frame.t === "queueAction"
            ? QUEUE_RESULTS.find((x) => x === r) ?? "done"
            : undefined;
      pending.set(frame.clientId, { frame, resolve: (r) => resolve(result(r)), reject, timer });
      if (!sendFrame(s, frame)) {
        settle(frame.clientId);
        reject(new SyncError("offline"));
        return;
      }
      // The flush on open must not send it again on this socket.
      sent.add(frame.clientId);
    });
  }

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
        // Hermes holds a send made while the agent is busy; show it waiting.
        state: (status.value.get(agentId) ?? "") !== "" ? "queued" : "sending",
        createdAt: new Date().toISOString(),
      };
      if (tooLong(text)) {
        // The server would refuse it; don't queue what can never be sent.
        const failed: Message = { ...msg, state: "failed" };
        upsert(failed);
        return failed;
      }
      upsert(msg);
      markAwaiting(agentId);
      enqueue(async () => {
        await store.putOutbox(msg);
        const s = ws;
        if (isOpen(s) && s === helloed && !sentOnSocket.has(clientId)) {
          if (sendFrame(s, { t: "send", clientId, agentId, text })) sentOnSocket.add(clientId);
        }
      });
      return msg;
    },
    retry(msg: Message): void {
      const clientId = msg.clientId;
      if (msg.state !== "failed" || msg.role !== "user" || !clientId || tooLong(msg.text)) return;
      const next: Message = { ...msg, state: "sending" };
      upsert(next);
      enqueue(async () => {
        await store.putOutbox(next);
        const s = ws;
        // It was sent before, possibly on this very socket: send it again.
        sentOnSocket.delete(clientId);
        if (isOpen(s) && s === helloed && sendFrame(s, { t: "send", clientId, agentId: msg.agentId, text: msg.text })) {
          sentOnSocket.add(clientId);
        }
      });
    },
    wake,
    close() {
      closed = true;
      clearTimeout(retryTimer);
      clearTimeout(pongTimer);
      clearInterval(heartbeatTimer);
      for (const id of [...pending.keys()]) settle(id)?.reject(new SyncError("offline"));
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
