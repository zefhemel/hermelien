// @vitest-environment happy-dom
import "fake-indexeddb/auto";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { SessionPage } from "../protocol";
import { chatsFrame, connection, currentAgent, menuOpen, replaceAgents, resetChat, upsert } from "../store/chat";
import { deleteDB, type DB } from "../store/db";
import { ago, ChatsSection, resetLists, sourceWords, UNDO_MS } from "./ChatsSection";
import { NavMenu, SEARCH_MS } from "./NavMenu";
import { agent, freshCache, iso, NOW, scrollToEnd, setWide, stubApi, stubMedia, stubObserver, summary } from "./testSetup";
import { loadViewed, markViewed, resetViewed } from "./viewed";

let host: HTMLElement;
let db: DB;
beforeEach(async () => {
  resetChat();
  resetLists();
  resetViewed();
  db = await freshCache();
  stubMedia();
  stubObserver();
  setWide(true);
  currentAgent.value = "a";
  connection.value = "online";
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  menuOpen.value = false;
  db.close();
  void deleteDB();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const flush = () =>
  act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve().then(() => new Promise((r) => setTimeout(r, 0)));
  });
/** Advances the fake timers inside act. */
const tick = async (ms: number) => void (await vi.advanceTimersByTimeAsync(ms));
/** The rows of the other chats (Main chat, the Bot Chat, comes first: its own tests). */
const rows = () => [...host.querySelectorAll(".nav-row:not(.nav-main)")];
const main = () => host.querySelector<HTMLButtonElement>(".nav-row.nav-main");
const titles = () => rows().map((r) => r.querySelector(".nav-title")?.textContent);
const button = (label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
const show = (q = "", onPick = (_: string) => {}) => act(() => render(<ChatsSection agentId="a" q={q} visible="a" onPick={onPick} />, host));
const page = (...sessions: SessionPage["sessions"]): Record<string, SessionPage> => ({ "": { sessions } });

describe("ChatsSection rows", () => {
  it("show the title, preview, source in words, relative time and \"● working\"", async () => {
    vi.useFakeTimers({ now: NOW, toFake: ["Date"] });
    stubApi({
      a: page(
        summary({ id: "s1", title: "Trip planning", preview: "Find me a train", source: "telegram", lastActiveAt: iso(2) }),
        summary({ id: "s2", title: "", preview: "Hi there", source: "cli", lastActiveAt: iso(3 * 24 * 60), running: true }),
      ),
    });
    show();
    await flush();
    expect(titles()).toEqual(["Trip planning", "Untitled"]);
    const [r1, r2] = rows();
    expect(r1.querySelector(".nav-preview")?.textContent).toBe("Find me a train");
    expect(r1.querySelector(".nav-meta")?.textContent).toBe("Telegram · 2m");
    expect(r1.querySelector(".nav-working")).toBeNull();
    expect(r2.querySelector(".nav-meta")?.textContent).toBe(`Terminal · ${ago(iso(3 * 24 * 60), NOW)}`);
    expect(r2.querySelector(".nav-working")?.textContent).toBe("● working");
  });

  it("word times and sources", () => {
    expect(ago(iso(0), NOW)).toBe("now");
    expect(ago(iso(5), NOW)).toBe("5m");
    expect(ago(iso(3 * 60), NOW)).toBe("3h");
    expect(ago("2026-12-08T09:00:00Z", NOW)).toBe("Tue");
    expect(ago("2026-11-02T09:00:00Z", NOW)).toBe("Nov 2");
    expect(ago("", NOW)).toBe("");
    expect(sourceWords("desktop")).toBe("Desktop");
    expect(sourceWords("cli")).toBe("Terminal");
    expect(sourceWords("telegram")).toBe("Telegram");
    expect(sourceWords("discord")).toBe("Discord");
  });

  it("tap to pick a chat", async () => {
    stubApi({ a: page(summary({ id: "s1" })) });
    const picked: string[] = [];
    show("", (sid) => picked.push(sid));
    await flush();
    act(() => (rows()[0] as HTMLButtonElement).click());
    expect(picked).toEqual(["s1"]);
  });
});

describe("ChatsSection Main chat", () => {
  it("comes first: the Bot Chat, with its preview and time, picked by \"\"", async () => {
    vi.useFakeTimers({ now: NOW, toFake: ["Date"] });
    stubApi({ a: page(summary({ id: "home-a", home: true, title: "Bot Chat", preview: "Morning!", source: "gui", lastActiveAt: iso(4) }), summary({ id: "s1" })) });
    const picked: string[] = [];
    act(() => render(<ChatsSection agentId="a" q="" visible="a/s1" onPick={(sid) => picked.push(sid)} />, host));
    await flush();
    expect(main()?.querySelector(".nav-title")?.textContent).toBe("Main chat");
    expect(main()?.querySelector(".nav-preview")?.textContent).toBe("Morning!");
    expect(main()?.querySelector(".nav-meta")?.textContent).toBe("4m");
    expect(main()?.getAttribute("aria-current")).toBeNull();
    // Never archived: no ⋯.
    expect(button("More for Main chat")).toBeUndefined();
    act(() => main()!.click());
    expect(picked).toEqual([""]);
    expect(host.querySelector(".nav-note")).toBeNull();
  });

  it("shows before the list is in, and says so when there are no others", async () => {
    stubApi({ a: page() });
    show();
    expect(main()).not.toBeNull();
    await flush();
    expect(host.querySelector(".nav-note")?.textContent).toBe("No other chats");
  });
});

describe("ChatsSection search", () => {
  it("is debounced 250 ms and sends q for each expanded group", async () => {
    vi.useFakeTimers();
    const calls = stubApi({ a: page(summary({ id: "s1" })), b: page(summary({ id: "s9" })) });
    replaceAgents([agent("a"), agent("b")]);
    act(() => render(<NavMenu />, host));
    act(() => host.querySelectorAll<HTMLButtonElement>(".nav-toggle")[1].click());
    await act(() => tick(0));
    expect(calls.map((c) => c.params.get("q"))).toEqual([null, null]);

    const input = host.querySelector<HTMLInputElement>(".nav-search")!;
    act(() => {
      input.value = "tri";
      input.dispatchEvent(new Event("input"));
    });
    await act(() => tick(SEARCH_MS - 50));
    act(() => {
      input.value = "trip";
      input.dispatchEvent(new Event("input"));
    });
    await act(() => tick(SEARCH_MS - 1));
    expect(calls).toHaveLength(2);
    await act(() => tick(1));
    expect(calls.slice(2).map((c) => [c.path, c.params.get("q")])).toEqual([
      ["/api/agents/a/sessions", "trip"],
      ["/api/agents/b/sessions", "trip"],
    ]);
  });
});

describe("ChatsSection paging", () => {
  it("fetches cursor=next on scrolling to the end", async () => {
    const calls = stubApi({
      a: {
        "": { sessions: [summary({ id: "s1", title: "One" })], next: "c2" },
        c2: { sessions: [summary({ id: "s2", title: "Two" })] },
      },
    });
    show();
    await flush();
    expect(titles()).toEqual(["One"]);
    scrollToEnd();
    await flush();
    expect(calls.map((c) => c.params.get("cursor"))).toEqual([null, "c2"]);
    expect(titles()).toEqual(["One", "Two"]);
    // The last page: nothing more to observe.
    expect(host.querySelector(".nav-end")).toBeNull();
  });
});

describe("ChatsSection archive", () => {
  it("is not offered for a running chat", async () => {
    stubApi({ a: page(summary({ id: "s1", title: "Busy", running: true }), summary({ id: "s2", title: "Idle" })) });
    show();
    await flush();
    expect(button("More for Busy")).toBeUndefined();
    expect(button("More for Idle")).toBeDefined();
  });

  it("removes the row at once, says \"Archived · Undo\" for 6 s, and Undo restores it", async () => {
    vi.useFakeTimers();
    const calls = stubApi({ a: page(summary({ id: "s1", title: "One" }), summary({ id: "s2", title: "Two" }), summary({ id: "s3", title: "Three" })) });
    show();
    await act(() => tick(0));
    act(() => button("More for Two")!.click());
    act(() => button("Archive")!.click());
    expect(titles()).toEqual(["One", "Three"]);
    expect(host.querySelector(".nav-toast")?.textContent).toBe("Archived · Undo");
    await act(() => tick(0));
    expect(calls.filter((c) => c.method === "POST").map((c) => [c.path, (c.body as { archived: boolean }).archived])).toEqual([
      ["/api/agents/a/sessions/s2/archive", true],
    ]);
    await act(() => tick(UNDO_MS - 1));
    expect(host.querySelector(".nav-toast")).not.toBeNull();

    act(() => button("Undo")!.click());
    expect(titles()).toEqual(["One", "Two", "Three"]);
    expect(host.querySelector(".nav-toast")).toBeNull();
    await act(() => tick(0));
    const posts = calls.filter((c) => c.method === "POST");
    expect(posts.map((c) => (c.body as { archived: boolean }).archived)).toEqual([true, false]);
    expect(typeof (posts[1].body as { requestId: string }).requestId).toBe("string");
  });

  it("hides the Undo after 6 s, the row staying archived", async () => {
    vi.useFakeTimers();
    stubApi({ a: page(summary({ id: "s1", title: "One" })) });
    show();
    await act(() => tick(0));
    act(() => button("More for One")!.click());
    act(() => button("Archive")!.click());
    await act(() => tick(UNDO_MS));
    expect(host.querySelector(".nav-toast")).toBeNull();
    expect(titles()).toEqual([]);
  });

  it("puts the row back when archiving fails", async () => {
    stubApi({ a: page(summary({ id: "s1", title: "One" })) }, () => new Response(JSON.stringify({ error: "It's still working. Try again when it's done." }), { status: 409 }));
    show();
    await flush();
    act(() => button("More for One")!.click());
    act(() => button("Archive")!.click());
    await flush();
    expect(titles()).toEqual(["One"]);
    expect(host.querySelector(".nav-toast")).toBeNull();
    expect(host.querySelector(".nav-note.is-error")?.textContent).toBe("It's still working. Try again when it's done.");
  });
});

describe("ChatsSection offline", () => {
  it("shows the last list of this run greyed, with \"Offline\"", async () => {
    const calls = stubApi({ a: page(summary({ id: "s1", title: "One" })) });
    show();
    await flush();
    act(() => render(null, host));
    act(() => void (connection.value = "offline"));
    show();
    await flush();
    expect(calls).toHaveLength(1);
    expect(titles()).toEqual(["One"]);
    expect(host.querySelector(".nav-chats")?.classList.contains("is-offline")).toBe(true);
    expect(host.querySelector(".nav-note")?.textContent).toBe("Offline");
    expect(button("More for One")).toBeUndefined();
  });
});

describe("ChatsSection unread dot", () => {
  it("shows for chats with agent messages newer than this device's last view", async () => {
    // This device first kept view times an hour ago; s1 was viewed 10 minutes ago.
    vi.useFakeTimers({ now: NOW, toFake: ["Date"] });
    await loadViewed(NOW - 60 * 60_000);
    markViewed("a/s1", NOW - 10 * 60_000);
    stubApi({
      a: page(
        summary({ id: "s1", title: "Seen, then a reply", lastActiveAt: iso(5) }),
        summary({ id: "s2", title: "Seen since", lastActiveAt: iso(30) }),
        summary({ id: "s3", title: "Never seen, active", lastActiveAt: iso(20) }),
        summary({ id: "s4", title: "Never seen, old", lastActiveAt: iso(2 * 60) }),
        summary({ id: "s5", title: "Only my message", lastActiveAt: iso(1) }),
      ),
    });
    markViewed("a/s2", NOW - 15 * 60_000);
    markViewed("a/s5", NOW - 15 * 60_000);
    // s5 is in memory: its newest agent message is older than the view (the activity was the user's).
    upsert({ id: "x1", agentId: "a", sessionId: "s5", role: "agent", text: "ok", state: "complete", createdAt: iso(20) });
    upsert({ id: "x2", agentId: "a", sessionId: "s5", role: "user", text: "thanks", state: "complete", createdAt: iso(1) });
    show();
    await flush();
    const unread = rows().filter((r) => r.querySelector(".nav-unread")).map((r) => r.querySelector(".nav-title")?.textContent);
    expect(unread).toEqual(["Seen, then a reply", "Never seen, active"]);
  });
});

describe("ChatsSection live", () => {
  it("refetches the first page on a sessionsChanged frame for its agent while mounted", async () => {
    const calls = stubApi({ a: page(summary({ id: "s1", title: "One" })) });
    show();
    await flush();
    expect(calls).toHaveLength(1);
    act(() => void (chatsFrame.value = { t: "sessionsChanged", agentId: "b" }));
    await flush();
    expect(calls).toHaveLength(1);
    stubApi({ a: page(summary({ id: "s0", title: "New" }), summary({ id: "s1", title: "One" })) });
    act(() => void (chatsFrame.value = { t: "sessionsChanged", agentId: "a" }));
    await flush();
    expect(titles()).toEqual(["New", "One"]);

    act(() => render(null, host));
    const after = stubApi({ a: page() });
    act(() => void (chatsFrame.value = { t: "sessionsChanged", agentId: "a" }));
    await flush();
    expect(after).toHaveLength(0);
  });
});
