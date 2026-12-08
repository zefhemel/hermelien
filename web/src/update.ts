// App update machinery (spec: "App updates").
//
// Registers the service worker, checks for new builds (launch, foreground,
// reconnect, every 30 minutes) and applies a waiting worker only at a safe
// moment: right away on a fresh launch, when the page is hidden, or when the
// user is idle with an empty, unfocused composer and no reply streaming. It
// never applies while the composer is focused or has text. Before applying it
// saves the draft and scroll anchor so the reloaded page can restore them.
//
// It also recovers from stale chunks (a lazy import from a build that no
// longer exists): reload once per build, then show a message instead of looping.

export const DRAFT_KEY = "hermelien:update:draft";
export const ANCHOR_KEY = "hermelien:update:anchor";
export const CHUNK_RELOAD_KEY = "hermelien:chunk-reload:";
export const LOAD_ERROR_MESSAGE = "Something went wrong loading Hermelien. Pull to refresh.";

const FRESH_LAUNCH_MS = 3_000;
/**
 * The launch (or resume) check keeps the window open until it and the
 * install it started finish, up to this long: on a cold launch the new
 * worker can take several seconds to install (U-ios-3).
 */
const FRESH_CHECK_MAX_MS = 15_000;
const IDLE_MS = 2_000;
const VISIBLE_CHECK_THROTTLE_MS = 5_000;
const PERIODIC_CHECK_MS = 30 * 60_000;
const SAFE_POLL_MS = 500;
/** After a failed install, check again this soon, at most this many times in a row. */
const INSTALL_RETRY_MS = 1_500;
const MAX_INSTALL_RETRIES = 3;
const DRAFT_SAVE_TIMEOUT_MS = 1_000;

export type CheckReason = "launch" | "visible" | "reconnect" | "interval";

interface WorkerLike extends EventTarget {
  state: string;
  postMessage(message: unknown): void;
}
interface RegistrationLike extends EventTarget {
  waiting: WorkerLike | null;
  installing: WorkerLike | null;
  update(): Promise<unknown>;
}
interface ContainerLike extends EventTarget {
  controller: unknown;
  register(url: string, options?: RegistrationOptions): Promise<RegistrationLike>;
}
interface StorageLike {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
  removeItem(key: string): void;
}

export interface ComposerState {
  focused: boolean;
  text: string;
}

/** App-level hooks, filled in by the chat UI as it is built (composer, list, store). */
export interface UpdateHooks {
  composer(): ComposerState;
  streaming(): boolean;
  /** Persist the draft durably (IndexedDB). A sessionStorage copy is always written too. */
  saveDraft(text: string): Promise<void> | void;
  /** Current scroll anchor, JSON-serializable, or null. */
  scrollAnchor(): unknown;
}

export interface UpdateDeps extends UpdateHooks {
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

const hooks: UpdateHooks = {
  composer: defaultComposerState,
  streaming: () => false,
  saveDraft: () => {},
  scrollAnchor: () => null,
};

export function setUpdateHooks(h: Partial<UpdateHooks>): void {
  Object.assign(hooks, h);
}

/** Composer found via `[data-composer]` (a textarea, or a wrapper around one). */
function defaultComposerState(): ComposerState {
  if (typeof document === "undefined") return { focused: false, text: "" };
  const root = document.querySelector<HTMLElement>("[data-composer]");
  const field =
    root && (root.matches("textarea, input") ? root : root.querySelector<HTMLElement>("textarea, input"));
  const active = document.activeElement as HTMLElement | null;
  const editableFocused =
    !!active && (active.isContentEditable || /^(TEXTAREA|INPUT)$/.test(active.tagName));
  if (!field) return { focused: editableFocused, text: "" };
  return {
    focused: !!active && (field === active || field.contains(active)),
    text: (field as HTMLTextAreaElement).value ?? "",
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
    // Hooks are read late so setUpdateHooks() after createUpdater() still applies.
    composer: () => hooks.composer(),
    streaming: () => hooks.streaming(),
    saveDraft: (t) => hooks.saveDraft(t),
    scrollAnchor: () => hooks.scrollAnchor(),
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

  let reg: RegistrationLike | null = null;
  let hadController = !!d.container?.controller;
  let lastCheck = -Infinity;
  let lastActivity = 0;
  let interacted = false;
  /** When the page last became visible again (-Infinity: not resumed yet). */
  let resumedAt = -Infinity;
  /** A new worker is waiting for SKIP_WAITING. */
  let waiting: WorkerLike | null = null;
  /** Another tab activated a new worker; this page still runs the old build. */
  let needsReload = false;
  let applying = false;
  /** The worker last told to SKIP_WAITING. */
  let told: WorkerLike | null = null;
  let reloaded = false;
  let pollTimer: ReturnType<typeof setInterval> | undefined;
  /** Installs in a row that failed (see watchInstalling). */
  let failedInstalls = 0;
  /** The check started at launch or resume (or the install it started) is still running, since this time. */
  let freshCheckSince = -Infinity;
  let freshCheck = false;
  const freshCheckRunning = () => freshCheck && d.now() - freshCheckSince < FRESH_CHECK_MAX_MS;

  const doReload = () => {
    if (reloaded) return;
    reloaded = true;
    d.reload();
  };

  const isSafeIdle = () => {
    const c = d.composer();
    // On desktop the composer is autofocused, so focus alone doesn't mean
    // "typing"; on touch devices it means the keyboard is up.
    const busyFocus = c.focused && !finePointer();
    return !busyFocus && c.text.trim() === "" && !d.streaming() && d.now() - lastActivity >= IDLE_MS;
  };
  const isFreshLaunch = () => !interacted && (d.now() < FRESH_LAUNCH_MS || freshCheckRunning());
  // Just back from the background, before the user has done anything: like a
  // fresh launch (U-ios-1: rebuilt while in the background, the resume lands
  // on the new build). iOS refocuses the composer on resume, so focus and a
  // draft don't block it; the draft is saved and restored.
  const isFreshResume = () =>
    lastActivity < resumedAt && (d.now() - resumedAt < FRESH_LAUNCH_MS || freshCheckRunning());

  const stopPoll = () => {
    if (pollTimer !== undefined) clearInterval(pollTimer);
    pollTimer = undefined;
  };

  const apply = async () => {
    if (applying || reloaded || (!waiting && !needsReload)) return;
    applying = true;
    stopPoll();
    const { text } = d.composer();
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
    if (waiting && !needsReload) {
      told = waiting;
      waiting.postMessage({ type: "SKIP_WAITING" });
      // Reload happens on controllerchange.
    } else {
      doReload();
    }
  };

  const evaluate = () => {
    if (applying || reloaded || (!waiting && !needsReload)) return;
    if (isFreshLaunch() || isFreshResume() || isSafeIdle()) void apply();
  };

  const pending = () => {
    evaluate();
    if (!applying && pollTimer === undefined) pollTimer = setInterval(evaluate, SAFE_POLL_MS);
  };

  const noteWaiting = () => {
    // A waiting worker only matters if this page is controlled by an older one;
    // on a first visit the new worker activates on its own.
    if (reg?.waiting && d.container?.controller && reg.waiting !== waiting) {
      waiting = reg.waiting;
      if (told && !reloaded) {
        // Already applying, but a newer build replaced the worker we told to
        // take over before it activated (rapid deploys): tell this one.
        told = waiting;
        waiting.postMessage({ type: "SKIP_WAITING" });
        return;
      }
      pending();
    }
  };

  const watchInstalling = () => {
    const w = reg?.installing;
    if (!w) return;
    let installed = false;
    const onState = () => {
      if (w.state === "installed") {
        installed = true;
        failedInstalls = 0;
        noteWaiting();
      }
      if (w.state === "redundant" && !installed && failedInstalls < MAX_INSTALL_RETRIES) {
        // The install failed, e.g. a newer deploy replaced the files it was
        // precaching (rapid deploys, U9); a check started meanwhile was
        // folded into this install. Look again soon rather than at the
        // next periodic check.
        failedInstalls++;
        const t = setTimeout(() => check("interval"), INSTALL_RETRY_MS);
        cleanups.push(() => clearTimeout(t));
      }
      if (w.state === "installed" || w.state === "redundant") freshCheck = false;
    };
    listen(w, "statechange", onState);
  };

  const check = (reason: CheckReason) => {
    if (!reg) return;
    const now = d.now();
    if (reason === "visible" && now - lastCheck < VISIBLE_CHECK_THROTTLE_MS) return;
    lastCheck = now;
    const fresh = reason === "launch" || reason === "visible";
    if (fresh) {
      freshCheck = true;
      freshCheckSince = now;
    }
    reg.update().then(
      () => {
        noteWaiting();
        // No install started: the check is over. Otherwise it ends when the
        // installing worker is installed (watchInstalling).
        if (fresh && !reg?.installing) freshCheck = false;
      },
      () => {
        // Offline or server down: try again on the next trigger.
        if (fresh) freshCheck = false;
      },
    );
  };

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
      if (!c) return;
      for (const type of ["keydown", "input", "wheel", "touchstart", "pointerdown"]) {
        listen(d.win, type, onActivity, { capture: true, passive: true });
      }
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
        if (applying) {
          doReload();
        } else {
          needsReload = true;
          pending();
        }
      });
      listen(d.doc, "visibilitychange", () => {
        if (d.doc.visibilityState === "hidden") {
          if (waiting || needsReload) void apply();
        } else {
          resumedAt = d.now();
          check("visible");
        }
      });
      try {
        reg = await c.register(d.swUrl, { updateViaCache: "none" });
      } catch {
        return;
      }
      listen(reg, "updatefound", watchInstalling);
      watchInstalling();
      noteWaiting();
      check("launch");
      const periodic = setInterval(() => {
        if (d.doc.visibilityState === "visible") check("interval");
      }, PERIODIC_CHECK_MS);
      cleanups.push(() => clearInterval(periodic));
    },
    check,
    installChunkRecovery() {
      listen(d.win, "vite:preloadError", (e) => {
        e.preventDefault();
        onChunkError();
      });
    },
    onChunkError,
    dispose() {
      stopPoll();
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

/** Starts update checks and stale-chunk recovery for this page. Call after first paint. */
export function startUpdates(): Updater {
  if (!current) {
    current = createUpdater();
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

/** Mouse/trackpad primary pointer: the composer is autofocused there. */
function finePointer(): boolean {
  return typeof matchMedia === "function" && matchMedia("(hover: hover) and (pointer: fine)").matches;
}
