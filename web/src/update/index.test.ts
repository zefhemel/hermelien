import { computed, signal } from "@preact/signals";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import {
  ANCHOR_KEY,
  DRAFT_KEY,
  LOAD_ERROR_MESSAGE,
  consumeRestoredAnchor,
  consumeRestoredDraft,
  createUpdater,
  type UpdateDeps,
} from ".";

class FakeWorker extends EventTarget {
  state = "installed";
  posted: unknown[] = [];
  postMessage(m: unknown) {
    this.posted.push(m);
    log.push("post:" + JSON.stringify(m));
  }
}

class FakeRegistration extends EventTarget {
  waiting: FakeWorker | null = null;
  installing: FakeWorker | null = null;
  update = vi.fn(async () => {});
}

class FakeContainer extends EventTarget {
  controller: object | null = {};
  reg = new FakeRegistration();
  registered: [string, RegistrationOptions | undefined][] = [];
  async register(url: string, opts?: RegistrationOptions) {
    this.registered.push([url, opts]);
    return this.reg;
  }
}

class FakeDoc extends EventTarget {
  visibilityState: DocumentVisibilityState = "visible";
  setVisibility(v: DocumentVisibilityState) {
    this.visibilityState = v;
    this.dispatchEvent(new Event("visibilitychange"));
  }
}

class MemStorage {
  m = new Map<string, string>();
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

let log: string[];
let container: FakeContainer;
let doc: FakeDoc;
let win: EventTarget;
let storage: MemStorage;
const composer = signal({ focused: false, text: "" });
const streaming = signal(false);
let t0: number;
let reload: Mock<() => void>;
let showError: Mock<(message: string) => void>;
let saveDraft: Mock<(text: string) => Promise<void>>;

function deps(extra: Partial<UpdateDeps> = {}): Partial<UpdateDeps> {
  return {
    container: container as unknown as UpdateDeps["container"],
    doc,
    win,
    storage,
    now: () => Date.now() - t0,
    reload,
    composerFocused: computed(() => composer.value.focused),
    composerHasText: computed(() => composer.value.text.trim() !== ""),
    draft: () => composer.peek().text,
    streaming,
    saveDraft,
    scrollAnchor: () => ({ index: 41, offsetFromViewportBottom: 12 }),
    showError,
    buildId: "a",
    swUrl: "/sw.js",
    ...extra,
  };
}

/** Lets pending promise callbacks run without moving the fake clock. */
const flush = () => vi.advanceTimersByTimeAsync(0);

beforeEach(() => {
  vi.useFakeTimers();
  t0 = Date.now();
  log = [];
  container = new FakeContainer();
  doc = new FakeDoc();
  win = new EventTarget();
  storage = new MemStorage();
  composer.value = { focused: false, text: "" };
  streaming.value = false;
  reload = vi.fn(() => {
    log.push("reload");
  });
  showError = vi.fn();
  saveDraft = vi.fn(async (text: string) => {
    log.push("draft:" + text);
  });
});

afterEach(() => {
  vi.useRealTimers();
});

function skipWaitingPosts(w: FakeWorker) {
  return w.posted.filter((m) => (m as { type?: string }).type === "SKIP_WAITING").length;
}

describe("update machinery", () => {
  it("registers with updateViaCache none and checks at launch", async () => {
    const u = createUpdater(deps());
    await u.start();
    expect(container.registered).toEqual([["/sw.js", { updateViaCache: "none" }]]);
    expect(container.reg.update).toHaveBeenCalledTimes(1);
    u.dispose();
  });

  it("applies immediately on fresh launch", async () => {
    const w = new FakeWorker();
    container.reg.waiting = w;
    const u = createUpdater(deps());
    await u.start();
    await flush();
    expect(skipWaitingPosts(w)).toBe(1);
    container.dispatchEvent(new Event("controllerchange"));
    expect(reload).toHaveBeenCalledTimes(1);
    u.dispose();
  });

  it("applies an update whose launch check finishes after 3 s, before any interaction, keeping the draft (U-ios-3)", async () => {
    composer.value = { focused: false, text: "draft from last time" };
    const w = new FakeWorker();
    w.state = "installing";
    container.reg.update.mockImplementation(async () => {
      container.reg.installing = w;
      container.reg.dispatchEvent(new Event("updatefound"));
    });
    const u = createUpdater(deps());
    await u.start();
    // A cold launch: the new worker takes a while to install.
    await vi.advanceTimersByTimeAsync(5_000);
    expect(skipWaitingPosts(w)).toBe(0);
    w.state = "installed";
    container.reg.installing = null;
    container.reg.waiting = w;
    w.dispatchEvent(new Event("statechange"));
    await flush();
    expect(skipWaitingPosts(w)).toBe(1);
    expect(storage.getItem(DRAFT_KEY)).toBe("draft from last time");
    u.dispose();
  });

  it("a slow launch check does not apply once the user interacted", async () => {
    composer.value = { focused: false, text: "draft from last time" };
    const w = new FakeWorker();
    w.state = "installing";
    container.reg.update.mockImplementation(async () => {
      container.reg.installing = w;
      container.reg.dispatchEvent(new Event("updatefound"));
    });
    const u = createUpdater(deps());
    await u.start();
    await vi.advanceTimersByTimeAsync(4_000);
    win.dispatchEvent(new Event("touchstart"));
    w.state = "installed";
    container.reg.installing = null;
    container.reg.waiting = w;
    w.dispatchEvent(new Event("statechange"));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(skipWaitingPosts(w)).toBe(0);
    u.dispose();
  });

  it("applies on launch after the list scrolled itself into place, keeping the draft (U-ios-3)", async () => {
    composer.value = { focused: false, text: "draft from last time" };
    const w = new FakeWorker();
    w.state = "installing";
    container.reg.update.mockImplementation(async () => {
      container.reg.installing = w;
      container.reg.dispatchEvent(new Event("updatefound"));
    });
    const u = createUpdater(deps());
    await u.start();
    // The message list restores its position: a scroll with no input before it.
    win.dispatchEvent(new Event("scroll"));
    await vi.advanceTimersByTimeAsync(4_000);
    w.state = "installed";
    container.reg.installing = null;
    container.reg.waiting = w;
    w.dispatchEvent(new Event("statechange"));
    await flush();
    expect(skipWaitingPosts(w)).toBe(1);
    expect(storage.getItem(DRAFT_KEY)).toBe("draft from last time");
    u.dispose();
  });

  it("does not apply on launch when the user already typed or scrolled", async () => {
    const u = createUpdater(deps());
    await u.start();
    win.dispatchEvent(new Event("touchstart"));
    win.dispatchEvent(new Event("scroll"));
    composer.value = { focused: true, text: "" };
    const w = new FakeWorker();
    container.reg.waiting = w;
    u.check("reconnect");
    await flush();
    container.reg.dispatchEvent(new Event("updatefound"));
    await vi.advanceTimersByTimeAsync(1000);
    expect(skipWaitingPosts(w)).toBe(0);
    u.dispose();
  });

  it("defers while composer focused or non-empty", async () => {
    vi.advanceTimersByTime(10_000); // not a fresh launch any more
    composer.value = { focused: true, text: "" };
    const w = new FakeWorker();
    container.reg.waiting = w;
    const u = createUpdater(deps());
    await u.start();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(skipWaitingPosts(w)).toBe(0);

    composer.value = { focused: false, text: "half a thought" };
    await vi.advanceTimersByTimeAsync(10_000);
    expect(skipWaitingPosts(w)).toBe(0);
    expect(reload).not.toHaveBeenCalled();

    composer.value = { focused: false, text: "" };
    await vi.advanceTimersByTimeAsync(3_000);
    expect(skipWaitingPosts(w)).toBe(1);
    u.dispose();
  });

  it("defers while a field outside the composer (the login form) has focus on touch", async () => {
    vi.advanceTimersByTime(10_000); // not a fresh launch any more
    let loginFocused = true;
    const w = new FakeWorker();
    container.reg.waiting = w;
    const u = createUpdater(deps({ fieldFocused: () => loginFocused }));
    await u.start();
    await vi.advanceTimersByTimeAsync(10_000);
    expect(skipWaitingPosts(w)).toBe(0);
    expect(reload).not.toHaveBeenCalled();

    // Leaving the field re-judges it (no composer signal changes here).
    loginFocused = false;
    win.dispatchEvent(new Event("focusout"));
    await vi.advanceTimersByTimeAsync(3_000);
    expect(skipWaitingPosts(w)).toBe(1);
    u.dispose();
  });

  it("applies on visibility hidden", async () => {
    vi.advanceTimersByTime(10_000);
    composer.value = { focused: true, text: "draft in progress" };
    const w = new FakeWorker();
    container.reg.waiting = w;
    const u = createUpdater(deps());
    await u.start();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(skipWaitingPosts(w)).toBe(0);
    doc.setVisibility("hidden");
    await flush();
    expect(skipWaitingPosts(w)).toBe(1);
    expect(saveDraft).toHaveBeenCalledWith("draft in progress");
    u.dispose();
  });

  it("applies an update found on resume before any interaction, keeping the draft (U-ios-1)", async () => {
    const u = createUpdater(deps());
    await u.start();
    win.dispatchEvent(new Event("keydown")); // typed a draft earlier
    vi.advanceTimersByTime(20_000);
    composer.value = { focused: true, text: "draft u1" }; // iOS refocuses the field on resume
    doc.setVisibility("hidden");
    vi.advanceTimersByTime(10_000);
    // Rebuilt while in the background; the resume check finds it.
    const w = new FakeWorker();
    container.reg.update.mockImplementation(async () => {
      container.reg.waiting = w;
    });
    doc.setVisibility("visible");
    await vi.advanceTimersByTimeAsync(600);
    expect(skipWaitingPosts(w)).toBe(1);
    expect(storage.getItem(DRAFT_KEY)).toBe("draft u1");
    u.dispose();
  });

  it("applies an update found while hidden on resume, before any interaction", async () => {
    vi.advanceTimersByTime(10_000);
    composer.value = { focused: true, text: "draft" };
    const u = createUpdater(deps());
    await u.start();
    await flush();
    doc.setVisibility("hidden");
    const w = new FakeWorker();
    container.reg.waiting = w;
    u.check("reconnect");
    await flush();
    expect(skipWaitingPosts(w)).toBe(0);
    vi.advanceTimersByTime(10_000);
    doc.setVisibility("visible");
    await vi.advanceTimersByTimeAsync(600);
    expect(skipWaitingPosts(w)).toBe(1);
    u.dispose();
  });

  it("does not apply on resume once the user typed after resuming", async () => {
    const u = createUpdater(deps());
    await u.start();
    vi.advanceTimersByTime(20_000);
    doc.setVisibility("hidden");
    vi.advanceTimersByTime(10_000);
    const w = new FakeWorker();
    let resolve!: () => void;
    container.reg.update.mockImplementation(
      () =>
        new Promise<void>((r) => {
          resolve = () => {
            container.reg.waiting = w;
            r();
          };
        }),
    );
    doc.setVisibility("visible");
    composer.value = { focused: true, text: "typing" };
    win.dispatchEvent(new Event("keydown"));
    resolve();
    await vi.advanceTimersByTimeAsync(5_000);
    expect(skipWaitingPosts(w)).toBe(0);
    u.dispose();
  });

  it("applies when idle with empty composer and no stream", async () => {
    vi.advanceTimersByTime(10_000);
    streaming.value = true;
    const u = createUpdater(deps());
    await u.start();

    // A new worker arrives via updatefound → installed.
    const w = new FakeWorker();
    w.state = "installing";
    container.reg.installing = w;
    container.reg.dispatchEvent(new Event("updatefound"));
    w.state = "installed";
    container.reg.installing = null;
    container.reg.waiting = w;
    w.dispatchEvent(new Event("statechange"));

    await vi.advanceTimersByTimeAsync(5_000);
    expect(skipWaitingPosts(w)).toBe(0); // reply still streaming

    streaming.value = false;
    win.dispatchEvent(new Event("pointerdown")); // user just did something
    await vi.advanceTimersByTimeAsync(1_000);
    expect(skipWaitingPosts(w)).toBe(0); // not idle for 2 s yet
    await vi.advanceTimersByTimeAsync(2_000);
    expect(skipWaitingPosts(w)).toBe(1);
    u.dispose();
  });

  it("a newer worker replacing the one told to skip waiting gets it too (rapid deploys)", async () => {
    const b = new FakeWorker();
    container.reg.waiting = b;
    const u = createUpdater(deps());
    await u.start();
    await flush();
    expect(skipWaitingPosts(b)).toBe(1); // fresh launch: apply b

    // Before b activates, deploy c: it installs and replaces b as waiting.
    const c = new FakeWorker();
    c.state = "installing";
    container.reg.installing = c;
    container.reg.dispatchEvent(new Event("updatefound"));
    b.state = "redundant";
    c.state = "installed";
    container.reg.installing = null;
    container.reg.waiting = c;
    c.dispatchEvent(new Event("statechange"));
    await flush();
    expect(skipWaitingPosts(c)).toBe(1);

    container.dispatchEvent(new Event("controllerchange"));
    expect(reload).toHaveBeenCalledTimes(1);
    u.dispose();
  });

  it("an install that fails (a deploy replaced its files mid-install) checks again soon", async () => {
    vi.advanceTimersByTime(10_000);
    const u = createUpdater(deps());
    await u.start();
    await flush();
    const checks = () => container.reg.update.mock.calls.length;
    const before = checks();
    // b starts installing, then fails (its precache 404s: c is deployed now).
    const b = new FakeWorker();
    b.state = "installing";
    container.reg.installing = b;
    container.reg.dispatchEvent(new Event("updatefound"));
    b.state = "redundant";
    container.reg.installing = null;
    b.dispatchEvent(new Event("statechange"));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(checks()).toBe(before + 1);
    // A worker that installed fine and was later replaced is no failure.
    const c = new FakeWorker();
    c.state = "installing";
    container.reg.installing = c;
    container.reg.dispatchEvent(new Event("updatefound"));
    c.state = "installed";
    c.dispatchEvent(new Event("statechange"));
    c.state = "redundant";
    c.dispatchEvent(new Event("statechange"));
    await vi.advanceTimersByTimeAsync(5_000);
    expect(checks()).toBe(before + 1);
    u.dispose();
  });

  it("saves draft and anchor before reload", async () => {
    vi.advanceTimersByTime(10_000);
    composer.value = { focused: false, text: "keep me" };
    const w = new FakeWorker();
    container.reg.waiting = w;
    const u = createUpdater(deps());
    await u.start();
    doc.setVisibility("hidden");
    await flush();
    container.dispatchEvent(new Event("controllerchange"));
    expect(log).toEqual(['draft:keep me', 'post:{"type":"SKIP_WAITING"}', "reload"]);
    expect(JSON.parse(storage.getItem(ANCHOR_KEY)!)).toEqual({ index: 41, offsetFromViewportBottom: 12 });
    expect(storage.getItem(DRAFT_KEY)).toBe("keep me");

    // After the reload the new page restores both, once.
    expect(consumeRestoredDraft(storage)).toBe("keep me");
    expect(consumeRestoredAnchor(storage)).toEqual({ index: 41, offsetFromViewportBottom: 12 });
    expect(consumeRestoredDraft(storage)).toBeNull();
    expect(consumeRestoredAnchor(storage)).toBeNull();
    u.dispose();
  });

  it("reloads exactly once on controllerchange", async () => {
    const w = new FakeWorker();
    container.reg.waiting = w;
    const u = createUpdater(deps());
    await u.start();
    await flush();
    container.dispatchEvent(new Event("controllerchange"));
    container.dispatchEvent(new Event("controllerchange"));
    doc.setVisibility("hidden");
    await flush();
    expect(reload).toHaveBeenCalledTimes(1);
    expect(skipWaitingPosts(w)).toBe(1);
    u.dispose();
  });

  it("does not reload when the first worker claims an uncontrolled page", async () => {
    container.controller = null;
    const u = createUpdater(deps());
    await u.start();
    container.controller = {};
    container.dispatchEvent(new Event("controllerchange"));
    await vi.advanceTimersByTimeAsync(10_000);
    expect(reload).not.toHaveBeenCalled();
    u.dispose();
  });

  it("follows another tab's update at a safe moment", async () => {
    vi.advanceTimersByTime(10_000);
    composer.value = { focused: true, text: "typing" };
    const u = createUpdater(deps());
    await u.start();
    container.dispatchEvent(new Event("controllerchange")); // another tab applied it
    await vi.advanceTimersByTimeAsync(5_000);
    expect(reload).not.toHaveBeenCalled();
    doc.setVisibility("hidden");
    await flush();
    expect(saveDraft).toHaveBeenCalledWith("typing");
    expect(reload).toHaveBeenCalledTimes(1);
    u.dispose();
  });

  it("preload error reloads once then shows message", async () => {
    const u1 = createUpdater(deps());
    u1.installChunkRecovery();
    const e1 = new Event("vite:preloadError", { cancelable: true });
    win.dispatchEvent(e1);
    expect(e1.defaultPrevented).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);
    expect(showError).not.toHaveBeenCalled();
    u1.dispose();

    // The reload landed on the same build and the chunk is still missing.
    const u2 = createUpdater(deps());
    u2.installChunkRecovery();
    win.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    await u2.onChunkError(new Error("Failed to fetch dynamically imported module"));
    expect(reload).toHaveBeenCalledTimes(1);
    expect(showError).toHaveBeenCalledWith(LOAD_ERROR_MESSAGE);
    u2.dispose();

    // A different (new) build gets its own single retry.
    const u3 = createUpdater(deps({ buildId: "b" }));
    u3.installChunkRecovery();
    win.dispatchEvent(new Event("vite:preloadError", { cancelable: true }));
    expect(reload).toHaveBeenCalledTimes(2);
    u3.dispose();
  });

  it("throttles update checks on visibility", async () => {
    const u = createUpdater(deps());
    await u.start();
    expect(container.reg.update).toHaveBeenCalledTimes(1); // launch

    vi.advanceTimersByTime(2_000);
    doc.setVisibility("hidden");
    doc.setVisibility("visible");
    expect(container.reg.update).toHaveBeenCalledTimes(1); // within 5 s of the last check

    // U-ios-1: rebuilt while in the background, resumed 10 s after launch:
    // the resume checks (a 60 s throttle left it on the old build).
    vi.advanceTimersByTime(8_000);
    doc.setVisibility("hidden");
    doc.setVisibility("visible");
    expect(container.reg.update).toHaveBeenCalledTimes(2);

    doc.setVisibility("hidden");
    doc.setVisibility("visible");
    expect(container.reg.update).toHaveBeenCalledTimes(2);

    u.check("reconnect");
    expect(container.reg.update).toHaveBeenCalledTimes(3); // reconnect is not throttled by visibility

    await vi.advanceTimersByTimeAsync(30 * 60_000);
    expect(container.reg.update).toHaveBeenCalledTimes(4); // 30-minute timer while visible

    doc.setVisibility("hidden");
    await vi.advanceTimersByTimeAsync(30 * 60_000);
    expect(container.reg.update).toHaveBeenCalledTimes(4); // no timer checks while hidden
    u.dispose();
  });
});
