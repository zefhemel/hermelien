// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { clearShownNotifications, disablePush, enablePush, PUSH_OFF_KEY, pushState, pushSupport, resyncPush, type PushEnv } from "./client";

const KEY = "AQID"; // base64url of [1, 2, 3]
const ENDPOINT = "https://fcm.googleapis.com/fcm/send/abc";
const SUB_JSON = { endpoint: ENDPOINT, keys: { p256dh: "pk", auth: "au" } };

const IPHONE = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1";
const DESKTOP = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/130.0 Safari/537.36";

function env(o: { ua?: string; permission?: NotificationPermission; push?: boolean; standalone?: boolean }): PushEnv {
  return {
    navigator: { userAgent: o.ua ?? DESKTOP, platform: "", maxTouchPoints: 0, standalone: o.standalone, serviceWorker: {} },
    Notification: { permission: o.permission ?? "default" },
    PushManager: o.push === false ? undefined : function PushManager() {},
    matchMedia: () => ({ matches: false }),
  };
}

describe("pushSupport", () => {
  it.each([
    ["no PushManager", env({ push: false }), "unsupported"],
    ["iPhone in Safari", env({ ua: IPHONE, push: false }), "needs-install"],
    ["iPhone Home Screen app, not asked yet", env({ ua: IPHONE, standalone: true }), "default"],
    ["desktop, blocked", env({ permission: "denied" }), "denied"],
    ["desktop, allowed", env({ permission: "granted" }), "granted"],
  ] as const)("%s → %s", (_, e, want) => {
    expect(pushSupport(e)).toBe(want);
  });

  it("treats an iPad that reports MacIntel with touch as iOS", () => {
    const e = env({ push: false });
    e.navigator = { ...e.navigator, userAgent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", platform: "MacIntel", maxTouchPoints: 5 };
    expect(pushSupport(e)).toBe("needs-install");
  });

  it("treats display-mode standalone as installed", () => {
    const e = env({ ua: IPHONE });
    e.matchMedia = (q) => ({ matches: q === "(display-mode: standalone)" });
    expect(pushSupport(e)).toBe("default");
  });
});

// A browser with push: Notification, PushManager, a service worker whose
// pushManager records calls, and fetch recording API requests.
// The subscription's key is the server's ([1, 2, 3]) unless subKey says
// otherwise.
function fakeBrowser(o: { permission: NotificationPermission; answer?: NotificationPermission; sub?: boolean; subKey?: number[] }) {
  const calls = { requestPermission: 0, subscribe: [] as unknown[], unsubscribe: 0, fetch: [] as { url: string; method: string; body?: unknown }[] };
  const note = {
    permission: o.permission,
    requestPermission: vi.fn(async () => {
      calls.requestPermission++;
      note.permission = o.answer ?? o.permission;
      return note.permission;
    }),
  };
  const sub = (key: number[]) => ({
    endpoint: ENDPOINT,
    options: { applicationServerKey: new Uint8Array(key).buffer },
    toJSON: () => SUB_JSON,
    unsubscribe: async () => {
      calls.unsubscribe++;
      return true;
    },
  });
  let current = o.sub ? sub(o.subKey ?? [1, 2, 3]) : null;
  const reg = {
    pushManager: {
      getSubscription: async () => current,
      subscribe: async (opts: unknown) => {
        calls.subscribe.push(opts);
        current = sub([1, 2, 3]);
        return current;
      },
    },
    getNotifications: async () => [],
  };
  vi.stubGlobal("Notification", note);
  vi.stubGlobal("PushManager", function PushManager() {});
  vi.stubGlobal("navigator", {
    userAgent: DESKTOP,
    platform: "Linux x86_64",
    maxTouchPoints: 0,
    serviceWorker: { ready: Promise.resolve(reg), getRegistration: async () => reg },
  });
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    const method = init.method ?? "GET";
    calls.fetch.push({ url, method, body: init.body ? JSON.parse(init.body as string) : undefined });
    if (method === "GET") return new Response(JSON.stringify({ publicKey: KEY }), { status: 200 });
    return new Response(null, { status: 204 });
  });
  return calls;
}

const puts = (c: ReturnType<typeof fakeBrowser>) => c.fetch.filter((f) => f.method === "PUT");

beforeEach(() => localStorage.clear());
afterEach(() => {
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("enablePush", () => {
  it("asks, subscribes with the server's key and stores the subscription", async () => {
    localStorage.setItem(PUSH_OFF_KEY, "1");
    const c = fakeBrowser({ permission: "default", answer: "granted" });
    expect(await enablePush()).toBe("granted");
    expect(c.requestPermission).toBe(1);
    expect(c.subscribe).toEqual([{ userVisibleOnly: true, applicationServerKey: new Uint8Array([1, 2, 3]) }]);
    expect(puts(c)).toEqual([{ url: "/api/push/subscription", method: "PUT", body: SUB_JSON }]);
    expect(localStorage.getItem(PUSH_OFF_KEY)).toBeNull();
    expect(pushState.value).toBe("granted");
  });

  it("replaces a subscription made with another key", async () => {
    const c = fakeBrowser({ permission: "default", answer: "granted", sub: true, subKey: [9, 9] });
    expect(await enablePush()).toBe("granted");
    expect(c.unsubscribe).toBe(1);
    expect(c.subscribe).toEqual([{ userVisibleOnly: true, applicationServerKey: new Uint8Array([1, 2, 3]) }]);
    expect(puts(c)).toHaveLength(1);
  });

  it("does nothing more when the answer is no", async () => {
    const c = fakeBrowser({ permission: "default", answer: "denied" });
    expect(await enablePush()).toBe("denied");
    expect(c.subscribe).toEqual([]);
    expect(puts(c)).toEqual([]);
    expect(pushState.value).toBe("denied");
  });
});

describe("resyncPush", () => {
  it("re-stores an existing subscription without asking", async () => {
    const c = fakeBrowser({ permission: "granted", sub: true });
    await resyncPush();
    expect(c.requestPermission).toBe(0);
    expect(c.subscribe).toEqual([]);
    expect(puts(c)).toEqual([{ url: "/api/push/subscription", method: "PUT", body: SUB_JSON }]);
  });

  it("subscribes again without asking when the subscription vanished", async () => {
    const c = fakeBrowser({ permission: "granted", sub: false });
    await resyncPush();
    expect(c.requestPermission).toBe(0);
    expect(c.subscribe).toHaveLength(1);
    expect(puts(c)).toHaveLength(1);
  });

  it("subscribes again without asking when the server's key changed", async () => {
    const c = fakeBrowser({ permission: "granted", sub: true, subKey: [9, 9] });
    await resyncPush();
    expect(c.requestPermission).toBe(0);
    expect(c.unsubscribe).toBe(1);
    expect(c.subscribe).toEqual([{ userVisibleOnly: true, applicationServerKey: new Uint8Array([1, 2, 3]) }]);
    expect(puts(c)).toEqual([{ url: "/api/push/subscription", method: "PUT", body: SUB_JSON }]);
  });

  it("does nothing when turned off here", async () => {
    localStorage.setItem(PUSH_OFF_KEY, "1");
    const c = fakeBrowser({ permission: "granted", sub: true });
    await resyncPush();
    expect(c.fetch).toEqual([]);
    expect(c.subscribe).toEqual([]);
  });

  it("does nothing before permission is given", async () => {
    const c = fakeBrowser({ permission: "default", sub: false });
    await resyncPush();
    expect(c.requestPermission).toBe(0);
    expect(c.fetch).toEqual([]);
    expect(c.subscribe).toEqual([]);
  });

  it("swallows errors", async () => {
    fakeBrowser({ permission: "granted", sub: true });
    vi.stubGlobal("fetch", () => Promise.reject(new TypeError("offline")));
    await expect(resyncPush()).resolves.toBeUndefined();
  });
});

describe("disablePush", () => {
  it("unsubscribes, forgets the subscription on the server and remembers off", async () => {
    const c = fakeBrowser({ permission: "granted", sub: true });
    await disablePush();
    expect(c.unsubscribe).toBe(1);
    expect(c.fetch).toEqual([{ url: "/api/push/subscription", method: "DELETE", body: { endpoint: ENDPOINT } }]);
    expect(localStorage.getItem(PUSH_OFF_KEY)).not.toBeNull();
  });
});

describe("clearShownNotifications", () => {
  it("closes every shown notification", async () => {
    const closed: string[] = [];
    const n = (tag: string) => ({ close: () => closed.push(tag) });
    vi.stubGlobal("navigator", { serviceWorker: { getRegistration: async () => ({ getNotifications: async () => [n("a"), n("b")] }) } });
    await clearShownNotifications();
    expect(closed).toEqual(["a", "b"]);
  });

  it("does nothing without a service worker", async () => {
    vi.stubGlobal("navigator", {});
    await expect(clearShownNotifications()).resolves.toBeUndefined();
  });
});
