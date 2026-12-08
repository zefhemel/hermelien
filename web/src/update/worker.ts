// The service worker side of updates: registers the worker, checks for new
// builds (launch, foreground, reconnect, every 30 minutes) and reports each
// new waiting worker. Whether and when to apply one is index.ts's business.

export type CheckReason = "launch" | "visible" | "reconnect" | "interval";

export interface WorkerLike extends EventTarget {
  state: string;
  postMessage(message: unknown): void;
}
export interface RegistrationLike extends EventTarget {
  waiting: WorkerLike | null;
  installing: WorkerLike | null;
  update(): Promise<unknown>;
}
export interface ContainerLike extends EventTarget {
  controller: unknown;
  register(url: string, options?: RegistrationOptions): Promise<RegistrationLike>;
}

/**
 * The launch (or resume) check keeps the window open until it and the
 * install it started finish, up to this long: on a cold launch the new
 * worker can take several seconds to install (U-ios-3).
 */
const FRESH_CHECK_MAX_MS = 15_000;
const VISIBLE_CHECK_THROTTLE_MS = 5_000;
const PERIODIC_CHECK_MS = 30 * 60_000;
/** After a failed install, check again this soon, at most this many times in a row. */
const INSTALL_RETRY_MS = 1_500;
const MAX_INSTALL_RETRIES = 3;

export interface WorkerEnv {
  container: ContainerLike;
  swUrl: string;
  /** Milliseconds since page load. */
  now(): number;
  doc: { visibilityState: DocumentVisibilityState };
}

export interface WorkerWatch {
  /** Registers the worker and starts checking. False if registration failed. */
  register(): Promise<boolean>;
  check(reason: CheckReason): void;
  /** The check started at launch or resume (or the install it started) is still running. */
  freshCheckRunning(): boolean;
}

/**
 * `listen` adds an event listener and `onDispose` a cleanup, both undone at
 * dispose; `onWaiting` hears of each new worker waiting while this page runs
 * an older one.
 */
export function watchWorker(
  o: WorkerEnv,
  listen: (t: EventTarget, type: string, fn: (e: Event) => void) => void,
  onDispose: (cleanup: () => void) => void,
  onWaiting: (worker: WorkerLike) => void,
): WorkerWatch {
  let reg: RegistrationLike | null = null;
  /** The waiting worker last reported. */
  let reported: WorkerLike | null = null;
  let lastCheck = -Infinity;
  /** Installs in a row that failed (see watchInstalling). */
  let failedInstalls = 0;
  /** Since when the fresh check has been running, if it is. */
  let freshCheckSince: number | null = null;

  const noteWaiting = () => {
    // A waiting worker only matters if this page is controlled by an older one;
    // on a first visit the new worker activates on its own.
    if (reg?.waiting && o.container.controller && reg.waiting !== reported) {
      reported = reg.waiting;
      onWaiting(reported);
    }
  };

  const watchInstalling = () => {
    const w = reg?.installing;
    if (!w) return;
    let installed = false;
    listen(w, "statechange", () => {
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
        onDispose(() => clearTimeout(t));
      }
      if (w.state === "installed" || w.state === "redundant") freshCheckSince = null;
    });
  };

  const check = (reason: CheckReason) => {
    if (!reg) return;
    const now = o.now();
    if (reason === "visible" && now - lastCheck < VISIBLE_CHECK_THROTTLE_MS) return;
    lastCheck = now;
    const fresh = reason === "launch" || reason === "visible";
    if (fresh) freshCheckSince = now;
    reg.update().then(
      () => {
        noteWaiting();
        // No install started: the check is over. Otherwise it ends when the
        // installing worker is installed (watchInstalling).
        if (fresh && !reg?.installing) freshCheckSince = null;
      },
      () => {
        // Offline or server down: try again on the next trigger.
        if (fresh) freshCheckSince = null;
      },
    );
  };

  return {
    async register() {
      try {
        reg = await o.container.register(o.swUrl, { updateViaCache: "none" });
      } catch {
        return false;
      }
      listen(reg, "updatefound", watchInstalling);
      watchInstalling();
      noteWaiting();
      check("launch");
      const periodic = setInterval(() => {
        if (o.doc.visibilityState === "visible") check("interval");
      }, PERIODIC_CHECK_MS);
      onDispose(() => clearInterval(periodic));
      return true;
    },
    check,
    freshCheckRunning: () => freshCheckSince !== null && o.now() - freshCheckSince < FRESH_CHECK_MAX_MS,
  };
}
