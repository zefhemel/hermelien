import { describe, expect, it, vi } from "vitest";
import { noticeFrom, onNotificationClick, onPush, onSubscriptionChange, safeUrl, type SwLike, type WindowLike } from "./sw";

const ORIGIN = "https://h.ts.net";
const LINK = "/?agent=default&open=p%3A1";

const payload = {
  web_push: 8030,
  notification: {
    title: "Hermes",
    body: "Hermes wants to delete a folder",
    tag: "default/p:1",
    navigate: ORIGIN + LINK,
    lang: "en",
    silent: false,
    mutable: true,
    renotify: true,
    data: { agentId: "default", url: LINK },
  },
};

const generic = { body: "Something new", data: { url: "/" } };

function fakeWindow(url = ORIGIN + "/"): WindowLike & { posted: unknown[]; focusCalls: number } {
  const w = {
    url,
    posted: [] as unknown[],
    focusCalls: 0,
    focus: () => {
      w.focusCalls++;
      return Promise.resolve(w);
    },
    postMessage: (m: unknown) => {
      w.posted.push(m);
    },
  };
  return w;
}

function fakeSw(windows: WindowLike[] = []) {
  const shown: [string, object][] = [];
  const opened: string[] = [];
  const subscribed: object[] = [];
  const sw: SwLike = {
    location: { origin: ORIGIN },
    registration: {
      showNotification: (title, o) => {
        shown.push([title, o]);
        return Promise.resolve();
      },
      pushManager: {
        subscribe: (o) => {
          subscribed.push(o);
          return Promise.resolve({ toJSON: () => ({ endpoint: "https://push.example/new", keys: { p256dh: "pk", auth: "au" } }) });
        },
      },
    },
    clients: {
      matchAll: () => Promise.resolve(windows),
      openWindow: (url) => {
        opened.push(url);
        return Promise.resolve(null);
      },
    },
  };
  return { sw, shown, opened, subscribed };
}

describe("onPush", () => {
  it("shows the payload's notification", async () => {
    const { sw, shown } = fakeSw();
    await onPush({ json: () => payload }, sw);
    expect(shown).toEqual([
      [
        "Hermes",
        {
          body: "Hermes wants to delete a folder",
          tag: "default/p:1",
          renotify: true,
          data: { url: LINK, agentId: "default" },
        },
      ],
    ]);
  });

  it("shows a generic notification for an empty or bad payload", async () => {
    for (const data of [
      null,
      {
        json: () => {
          throw new SyntaxError("bad json");
        },
      },
      { json: () => ({}) },
    ]) {
      const { sw, shown } = fakeSw();
      await onPush(data, sw);
      expect(shown).toEqual([["Hermelien", generic]]);
    }
  });

  it("falls back to navigate when data.url is missing, and refuses a foreign link", () => {
    const n = (extra: object) => noticeFrom({ notification: { title: "T", ...extra } }, ORIGIN);
    expect(n({ navigate: ORIGIN + "/?agent=a" }).options.data.url).toBe("/?agent=a");
    expect(n({ data: { url: "https://evil.example/x" } }).options.data.url).toBe("/");
  });
});

describe("safeUrl", () => {
  it("keeps a same-origin path and query, else is /", () => {
    expect(safeUrl("https://evil.example/x", ORIGIN)).toBe("/");
    expect(safeUrl(ORIGIN + "/?agent=a", ORIGIN)).toBe("/?agent=a");
    expect(safeUrl("//evil.example", ORIGIN)).toBe("/");
    expect(safeUrl(LINK, ORIGIN)).toBe(LINK);
    expect(safeUrl(undefined, ORIGIN)).toBe("/");
    expect(safeUrl("javascript:alert(1)", ORIGIN)).toBe("/");
    expect(safeUrl("/\\evil.example/x", ORIGIN)).toBe("/");
    expect(safeUrl(ORIGIN + "/?agent=a#frag", ORIGIN)).toBe("/?agent=a");
  });
});

describe("onNotificationClick", () => {
  it("focuses an open window and posts the link to it", async () => {
    const w = fakeWindow();
    const { sw, opened } = fakeSw([w]);
    const close = vi.fn();
    await onNotificationClick({ data: { url: LINK, agentId: "default" }, close }, sw);
    expect(close).toHaveBeenCalledOnce();
    expect(w.focusCalls).toBe(1);
    expect(w.posted).toEqual([{ type: "OPEN_LINK", url: LINK }]);
    expect(opened).toEqual([]);
  });

  it("prefers a focused or visible window", async () => {
    const hidden = Object.assign(fakeWindow(), { focused: false, visibilityState: "hidden" });
    const shownWin = Object.assign(fakeWindow(), { visibilityState: "visible" });
    const { sw } = fakeSw([hidden, shownWin]);
    await onNotificationClick({ data: { url: LINK }, close: () => {} }, sw);
    expect(shownWin.posted).toEqual([{ type: "OPEN_LINK", url: LINK }]);
    expect(hidden.posted).toEqual([]);
  });

  it("opens or posts a chat's link unchanged", async () => {
    const chat = "/?agent=a&session=s2";
    const { sw, opened } = fakeSw([]);
    await onNotificationClick({ data: { url: chat }, close: () => {} }, sw);
    expect(opened).toEqual([chat]);
    const w = fakeWindow();
    await onNotificationClick({ data: { url: ORIGIN + chat }, close: () => {} }, fakeSw([w]).sw);
    expect(w.posted).toEqual([{ type: "OPEN_LINK", url: chat }]);
  });

  it("opens a window when none is open", async () => {
    const { sw, opened } = fakeSw([]);
    await onNotificationClick({ data: { url: LINK }, close: () => {} }, sw);
    expect(opened).toEqual([LINK]);
  });

  it("ignores windows of another origin and refuses a foreign link", async () => {
    const foreign = fakeWindow("https://evil.example/");
    const { sw, opened } = fakeSw([foreign]);
    await onNotificationClick({ data: { url: "https://evil.example/x" }, close: () => {} }, sw);
    expect(foreign.posted).toEqual([]);
    expect(opened).toEqual(["/"]);
  });
});

describe("onSubscriptionChange", () => {
  it("subscribes again with the server's key and PUTs the new subscription", async () => {
    const { sw, subscribed } = fakeSw();
    const calls: [string, RequestInit | undefined][] = [];
    const fetchFn = ((url: string, init?: RequestInit) => {
      calls.push([url, init]);
      if (url === "/api/push") return Promise.resolve(new Response(JSON.stringify({ publicKey: "AQID_-8" })));
      return Promise.resolve(new Response(null, { status: 204 }));
    }) as typeof fetch;
    await onSubscriptionChange(sw, fetchFn);
    expect(subscribed).toEqual([{ userVisibleOnly: true, applicationServerKey: new Uint8Array([1, 2, 3, 255, 239]) }]);
    const puts = calls.filter(([, init]) => init?.method === "PUT");
    expect(puts).toHaveLength(1);
    expect(puts[0][0]).toBe("/api/push/subscription");
    expect(JSON.parse(puts[0][1]?.body as string)).toEqual({
      endpoint: "https://push.example/new",
      keys: { p256dh: "pk", auth: "au" },
    });
  });

  it("swallows failures", async () => {
    const { sw, subscribed } = fakeSw();
    await onSubscriptionChange(sw, (() => Promise.resolve(new Response(null, { status: 404 }))) as typeof fetch);
    expect(subscribed).toEqual([]);
    await expect(onSubscriptionChange(sw, (() => Promise.reject(new Error("offline"))) as typeof fetch)).resolves.toBeUndefined();
  });
});
