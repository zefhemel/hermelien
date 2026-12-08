// App update machinery (spec: "App updates").
//
// worker.ts registers the service worker and finds new builds. This file
// decides when to apply one, as a phase machine:
//
//   idle → pending (a new worker waits, or another tab activated one)
//        → applying (draft and scroll anchor saved, then SKIP_WAITING)
//        → reloading
//
// policy.ts says when a pending update may apply: right away on a fresh
// launch or resume, or when the user is idle with an empty, unfocused
// composer and no reply streaming. Hiding the page applies it too. An effect
// re-judges it whenever the composer or the stream changes; a timer covers
// the idle wait.
//
// It also recovers from stale chunks (a lazy import from a build that no
// longer exists): reload once per build, then show a message instead of looping.

import { effect, signal, type ReadonlySignal } from "@preact/signals";
import { composerFocused, composerHasText, composerText } from "../chat/Composer";
import { streaming } from "../store/chat";
import { IDLE_MS, shouldApply } from "./policy";
import { watchWorker, type CheckReason, type ContainerLike, type WorkerLike } from "./worker";

export type { CheckReason } from "./worker";

export const DRAFT_KEY = "hermelien:update:draft";
export const ANCHOR_KEY = "hermelien:update:anchor";
export const CHUNK_RELOAD_KEY = "hermelien:chunk-reload:";
export const LOAD_ERROR_MESSAGE = "Something went wrong loading Hermelien. Pull to refresh.";

const FRESH_LAUNCH_MS = 3_000;
const DRAFT_SAVE_TIMEOUT_MS = 1_000;

/** `worker: null`: another tab activated a new worker; this page still runs the old build. */
export type UpdatePhase =
  | { k: "idle" }
  | { k: "pending"; worker: WorkerLike | null }
  | { k: "applying"; worker: WorkerLike | null }
  | { k: "reloading" };

interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export interface UpdateDeps {
  composerFocused: ReadonlySignal<boolean>;
  composerHasText: ReadonlySignal<boolean>;
  streaming: ReadonlySignal<boolean>;
  /** A field outside the composer has focus, on a screen without one (the login form). */
  fieldFocused(): boolean;
  /** The composer's text, saved before an update reload. */
  draft(): string;
  /** Persist the draft durably (IndexedDB). A sessionStorage copy is always written too. */
  saveDraft(text: string): Promise<void> | void;
  /** Current scroll anchor, JSON-serializable, or null. */
  scrollAnchor(): unknown;
  container: ContainerLike | undefined;
  doc: EventTarget & { visibilityState: DocumentVisibilityState };
  win: EventTarget;
  storage: StorageLike;
  /** Milliseconds since page load. */
  now(): number;
  reload(): void;
  showError(message: string): void;
  buildId: string;
  swUrl: string;
}

export interface Updater {
  start(): Promise<void>;
  check(reason: CheckReason): void;
  installChunkRecovery(): void;
  onChunkError(error?: unknown): void;
  dispose(): void;
}

let anchorSource: () => unknown = () => null;

/** The message list publishes its scroll anchor here; the returned function withdraws it. */
export function provideScrollAnchor(source: () => unknown): () => void {
  anchorSource = source;
  return () => {
    if (anchorSource === source) anchorSource = () => null;
  };
}

class MemoryStorage implements StorageLike {
  private m = new Map<string, string>();
  getItem(k: string) {
    return this.m.get(k) ?? null;
  }
  setItem(k: string, v: string) {
    this.m.set(k, v);
  }
  removeItem(k: string) {
    this.m.delete(k);
  }
}

function safeSessionStorage(): StorageLike {
  try {
    const s = globalThis.sessionStorage;
    s.setItem("hermelien:probe", "1");
    s.removeItem("hermelien:probe");
    return s;
  } catch {
    return new MemoryStorage();
  }
}

function showErrorBanner(message: string) {
  if (typeof document === "undefined" || document.getElementById("load-error")) return;
  const el = document.createElement("div");
  el.id = "load-error";
  el.setAttribute("role", "alert");
  el.className = "load-error";
  el.textContent = message;
  document.body.appendChild(el);
}

declare const __BUILD_ID__: string;

function defaultDeps(): UpdateDeps {
  return {
    composerFocused,
    composerHasText,
    streaming,
    fieldFocused: () => typeof document !== "undefined" && otherFieldFocused(document),
    draft: () => composerText.peek(),
    saveDraft: () => {},
    scrollAnchor: () => anchorSource(),
    container: typeof navigator !== "undefined" ? (navigator.serviceWorker as unknown as ContainerLike) : undefined,
    // Unset outside a browser (unit tests pass their own).
    doc: globalThis.document,
    win: globalThis.window,
    storage: safeSessionStorage(),
    now: () => performance.now(),
    reload: () => location.reload(),
    showError: showErrorBanner,
    buildId: typeof __BUILD_ID__ === "string" ? __BUILD_ID__ : "dev",
    swUrl: `${import.meta.env?.BASE_URL ?? "/"}sw.js`,
  };
}

export function createUpdater(overrides: Partial<UpdateDeps> = {}): Updater {
  const d: UpdateDeps = { ...defaultDeps(), ...overrides };
  const cleanups: (() => void)[] = [];
  const listen = (t: EventTarget, type: string, fn: (e: Event) => void, opts?: AddEventListenerOptions) => {
    t.addEventListener(type, fn, opts);
    cleanups.push(() => t.removeEventListener(type, fn, opts));
  };

  const phase = signal<UpdatePhase>({ k: "idle" });
  let hadController = !!d.container?.controller;
  let lastActivity = 0;
  let interacted = false;
  /** When the page last became visible again (-Infinity: not resumed yet). */
  let resumedAt = -Infinity;
  /** Re-judges a pending update once the user will have been idle long enough. */
  let idleTimer: ReturnType<typeof setTimeout> | undefined;

  const worker = d.container
    ? watchWorker(
        { ...d, container: d.container },
        listen,
        (c) => cleanups.push(c),
        (w) => onWaiting(w),
      )
    : null;
  const freshCheckRunning = () => !!worker?.freshCheckRunning();

  const doReload = () => {
    if (phase.peek().k === "reloading") return;
    phase.value = { k: "reloading" };
    d.reload();
  };

  const isFreshLaunch = () => !interacted && (d.now() < FRESH_LAUNCH_MS || freshCheckRunning());
  // Just back from the background, before the user has done anything: like a
  // fresh launch (U-ios-1: rebuilt while in the background, the resume lands
  // on the new build). iOS refocuses the composer on resume, so focus and a
  // draft don't block it; the draft is saved and restored.
  const isFreshResume = () =>
    lastActivity < resumedAt && (d.now() - resumedAt < FRESH_LAUNCH_MS || freshCheckRunning());

  /** Saves the draft and scroll anchor for the reloaded page. */
  const stash = async () => {
    const text = d.draft();
    if (text) d.storage.setItem(DRAFT_KEY, text);
    else d.storage.removeItem(DRAFT_KEY);
    try {
      await Promise.race([
        Promise.resolve(d.saveDraft(text)),
        new Promise((r) => setTimeout(r, DRAFT_SAVE_TIMEOUT_MS)),
      ]);
    } catch {
      // The sessionStorage copy above still restores the draft.
    }
    const anchor = d.scrollAnchor();
    if (anchor != null) d.storage.setItem(ANCHOR_KEY, JSON.stringify(anchor));
  };

  const apply = async () => {
    const p = phase.peek();
    if (p.k !== "pending") return;
    phase.value = { k: "applying", worker: p.worker };
    clearTimeout(idleTimer);
    await stash();
    const q = phase.peek();
    if (q.k !== "applying") return; // reloaded meanwhile
    if (!q.worker) {
      doReload();
      return;
    }
    // Whichever worker is the applying one gets SKIP_WAITING: a newer build
    // that replaces it before it activated (rapid deploys) is told too. The
    // reload happens on controllerchange.
    cleanups.push(
      effect(() => {
        const r = phase.value;
        if (r.k === "applying" && r.worker) r.worker.postMessage({ type: "SKIP_WAITING" });
      }),
    );
  };

  const evaluate = () => {
    if (phase.peek().k !== "pending") return;
    clearTimeout(idleTimer);
    const s = {
      fresh: isFreshLaunch() || isFreshResume(),
      // On desktop the composer is autofocused, so focus alone doesn't mean
      // "typing"; on touch devices it means the keyboard is up.
      composerFocused: (d.composerFocused.peek() || d.fieldFocused()) && !finePointer(),
      composerText: d.composerHasText.peek(),
      streaming: d.streaming.peek(),
      idleMs: d.now() - lastActivity,
    };
    if (shouldApply(s)) void apply();
    else if (shouldApply({ ...s, idleMs: IDLE_MS })) idleTimer = setTimeout(evaluate, IDLE_MS - s.idleMs);
  };

  const toPending = (worker: WorkerLike | null) => {
    phase.value = { k: "pending", worker };
    evaluate();
  };

  const onWaiting = (w: WorkerLike) => {
    const p = phase.peek();
    // After another tab's update (worker null) this page only needs a reload.
    if ((p.k === "pending" || p.k === "applying") && p.worker === null) return;
    if (p.k === "idle" || p.k === "pending") toPending(w);
    else if (p.k === "applying") phase.value = { k: "applying", worker: w };
  };

  const rejudge = () => {
    if (phase.peek().k === "pending") queueMicrotask(evaluate);
  };

  // A change in the composer or the stream re-judges a pending update, once
  // the current event's listeners have noted any activity. (Entering pending
  // judges it right away: toPending.)
  cleanups.push(
    effect(() => {
      void [d.composerFocused.value, d.composerHasText.value, d.streaming.value];
      rejudge();
    }),
    () => clearTimeout(idleTimer),
  );

  const onChunkError = () => {
    const key = CHUNK_RELOAD_KEY + d.buildId;
    if (d.storage.getItem(key)) {
      d.showError(LOAD_ERROR_MESSAGE);
      return;
    }
    d.storage.setItem(key, "1");
    doReload();
  };

  const onActivity = () => {
    interacted = true;
    lastActivity = d.now();
  };

  return {
    async start() {
      const c = d.container;
      if (!c || !worker) return;
      for (const type of ["keydown", "input", "wheel", "touchstart", "pointerdown"]) {
        listen(d.win, type, onActivity, { capture: true, passive: true });
      }
      // Focus leaving a field outside the composer has no signal (fieldFocused).
      listen(d.win, "focusout", rejudge, { capture: true });
      // A scroll is the user's only after their input (momentum, a held key).
      // Before it, the message list scrolled itself into place on launch,
      // which must not end the fresh-launch window (U-ios-3).
      listen(
        d.win,
        "scroll",
        () => {
          if (interacted) lastActivity = d.now();
        },
        { capture: true, passive: true },
      );
      listen(c, "controllerchange", () => {
        if (!hadController) {
          // First worker claimed a page that had none: nothing old is running.
          hadController = true;
          return;
        }
        const k = phase.peek().k;
        if (k === "applying") doReload();
        else if (k !== "reloading") toPending(null);
      });
      listen(d.doc, "visibilitychange", () => {
        if (d.doc.visibilityState === "hidden") {
          void apply();
        } else {
          resumedAt = d.now();
          worker.check("visible");
          // A resume is fresh: an update still pending from before may apply now.
          evaluate();
        }
      });
      await worker.register();
    },
    check: (reason) => worker?.check(reason),
    installChunkRecovery() {
      listen(d.win, "vite:preloadError", (e) => {
        e.preventDefault();
        onChunkError();
      });
    },
    onChunkError,
    dispose() {
      for (const c of cleanups.splice(0)) c();
    },
  };
}

function consume(storage: StorageLike, key: string): string | null {
  const v = storage.getItem(key);
  if (v !== null) storage.removeItem(key);
  return v;
}

/** The draft saved just before an update reload, once. */
export function consumeRestoredDraft(storage: StorageLike = safeSessionStorage()): string | null {
  return consume(storage, DRAFT_KEY);
}

/** The scroll anchor saved just before an update reload, once. */
export function consumeRestoredAnchor(storage: StorageLike = safeSessionStorage()): unknown {
  const v = consume(storage, ANCHOR_KEY);
  if (v === null) return null;
  try {
    return JSON.parse(v);
  } catch {
    return null;
  }
}

let current: Updater | null = null;

/**
 * Starts update checks and stale-chunk recovery for this page. Call after
 * first paint, with how to persist the draft durably.
 */
export function startUpdates(deps: Pick<UpdateDeps, "saveDraft">): Updater {
  if (!current) {
    current = createUpdater(deps);
    current.installChunkRecovery();
    void current.start();
  }
  return current;
}

/** Asks for an update check, e.g. when the sync WebSocket reconnects. */
export function checkForUpdates(reason: CheckReason = "reconnect"): void {
  current?.check(reason);
}

/** Wraps a lazy import so a missing chunk triggers the one-time recovery reload. */
export function importWithRecovery<T>(load: () => Promise<T>): Promise<T> {
  return load().catch((err) => {
    (current ?? createUpdater()).onChunkError(err);
    throw err;
  });
}

/**
 * An editable element has focus while no composer is mounted: the login
 * form, whose fields must keep an update from reloading under the user.
 */
export function otherFieldFocused(doc: Document): boolean {
  const a = doc.activeElement as HTMLElement | null;
  const editable = !!a && (a.isContentEditable || /^(TEXTAREA|INPUT)$/.test(a.tagName));
  return editable && !doc.querySelector("[data-composer]");
}

/** Mouse/trackpad primary pointer: the composer is autofocused there. */
function finePointer(): boolean {
  return typeof matchMedia === "function" && matchMedia("(hover: hover) and (pointer: fine)").matches;
}
