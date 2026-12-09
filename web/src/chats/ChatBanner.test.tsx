// @vitest-environment happy-dom
// Switching between chats (spec "Switching"): the chat view shows the chat
// picked, its title line under the name and its composer; sends, prompts, tasks and statuses stay in
// their chat; a closed chat goes home.
import "fake-indexeddb/auto";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatView } from "../chat/ChatView";
import { ConnectionContext } from "../chat/ConnectionContext";
import { drafts } from "../chat/drafts";
import { chatsModule } from "../chat/lazyChats";
import { task } from "../chat/testTask";
import type { ClientFrame, Message, Prompt, SessionPage } from "../protocol";
import {
  chatsFrame,
  connection,
  jumpRequest,
  currentAgent,
  liveText,
  streaming,
  menuOpen,
  messages,
  replaceAgents,
  resetChat,
  setStatus,
  upsert,
  upsertPrompt,
  hydratePrompts,
  upsertTask,
  visibleChat,
} from "../store/chat";
import { applyEvents, deleteDB, getMeta, setMeta, type DB } from "../store/db";
import type { Requests } from "../sync/actions";
import { hasMore, loadOlder, resetHistory } from "../sync/history";
import { ChatComposer, ChatTitle } from "./ChatBanner";
import { resetLists } from "./ChatsSection";
import { chatTitle, knownClosed, refreshInfo, resetInfo } from "./info";
import { floors } from "./load";
import { NavMenu } from "./NavMenu";
import { installLinks } from "../push/link";
import { newChatFor, openRef, switchChat, watchClosed } from "./switch";
import { NewChat } from "./newChat";
import { agent, freshCache, stubMedia, stubObserver, summary } from "./testSetup";
import { resetViewed } from "./viewed";

// ChatView loads the chunk when another chat is shown: without its install
// (installMenu, watchClosed) at import, which would outlive the test.
vi.mock("./chats", async () => ({
  NavMenu: (await import("./NavMenu")).NavMenu,
  switchChat: (await import("./switch")).switchChat,
  ChatComposer: (await import("./ChatBanner")).ChatComposer,
  ChatTitle: (await import("./ChatBanner")).ChatTitle,
  NewChat: (await import("./newChat")).NewChat,
  newChatFor: (await import("./switch")).newChatFor,
  chatTitle: (await import("./info")).chatTitle,
  openRef: (await import("./switch")).openRef,
  knownClosed: (await import("./info")).knownClosed,
  refreshInfo: (await import("./info")).refreshInfo,
}));

const updateApi = {
  fetchVersion: () => new Promise<never>(() => {}),
  startUpgrade: () => new Promise<never>(() => {}),
};

const T0 = Date.parse("2026-12-09T10:00:00Z");
const msg = (id: string, sec: number, over: Partial<Message> = {}): Message => ({
  id,
  agentId: "a",
  role: "agent",
  text: id,
  state: "complete",
  createdAt: new Date(T0 + sec * 1000).toISOString(),
  ...over,
});

const pages: Record<string, SessionPage> = {
  a: {
    sessions: [
      summary({ id: "home-a", home: true, title: "" }),
      summary({ id: "s2", title: "Trip planning for April", open: true }),
      summary({ id: "s3", title: "Server logs", running: true }),
      summary({ id: "tg", title: "From the phone", source: "telegram", readOnly: true }),
    ],
  },
  b: { sessions: [summary({ id: "s9", title: "Deploy notes" })] },
};

/** History pages by chat key ("a/s2"), the newest page; older pages by chat key and the id they are before ("a/s2<m5"). */
let history: Record<string, Message[]> = {};
let calls: { method: string; path: string; params: URLSearchParams; body?: unknown }[] = [];
let archiveStatus = 204;
/** While set, archive requests wait for it. */
let archiveGate: Promise<void> | null = null;

function stubFetch(): void {
  calls = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const u = new URL(url, "http://test");
      const call = { method: init?.method ?? "GET", path: u.pathname, params: u.searchParams, body: init?.body ? JSON.parse(init.body as string) : undefined };
      calls.push(call);
      const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
      if (u.pathname === "/api/history") {
        const sid = u.searchParams.get("sessionId");
        const key = sid ? `${u.searchParams.get("agentId")}/${sid}` : u.searchParams.get("agentId")!;
        const before = u.searchParams.get("before");
        return json(history[before ? `${key}<${before}` : key] ?? []);
      }
      if (call.method === "POST" && archiveGate) await archiveGate;
      if (call.method === "POST") return archiveStatus === 204 ? new Response(null, { status: 204 }) : json({ error: "It's busy." }, archiveStatus);
      const page = pages[decodeURIComponent(u.pathname.split("/")[3])];
      return page ? json(page) : json({ error: "Unknown agent." }, 404);
    }),
  );
}

let host: HTMLElement;
let db: DB;
let unwatch = () => {};
let sent: ClientFrame[] = [];
const conn: Requests = {
  request: (async (f: ClientFrame) => {
    sent.push(f);
    return undefined;
  }) as never,
};
let onSend = vi.fn();

beforeEach(async () => {
  resetChat();
  chatsFrame.value = null;
  resetLists();
  resetInfo();
  resetViewed();
  resetHistory();
  drafts.clear();
  localStorage.clear();
  history = {};
  sent = [];
  archiveStatus = 204;
  archiveGate = null;
  onSend = vi.fn();
  db = await freshCache();
  stubMedia();
  stubObserver();
  stubFetch();
  currentAgent.value = "a";
  menuOpen.value = false;
  connection.value = "online";
  replaceAgents([agent("a", "Hermie"), agent("b", "Ops")]);
  chatsModule.value = { NavMenu, switchChat, ChatComposer, ChatTitle, NewChat, newChatFor, chatTitle, openRef, knownClosed, refreshInfo } as never;
  unwatch = watchClosed();
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  for (const t of document.querySelectorAll(".chat-toast")) t.textContent = "";
  unwatch();
  floors.clear();
  chatsModule.value = null;
  db.close();
  void deleteDB();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

const flush = () =>
  act(async () => {
    for (let i = 0; i < 10; i++) await new Promise((r) => setTimeout(r, 0));
  });

function App() {
  return (
    <ConnectionContext.Provider value={conn}>
      <ChatView agentId={currentAgent.value} onSend={onSend} updateApi={updateApi as never} />
    </ConnectionContext.Provider>
  );
}
const show = () => act(() => render(<App />, host));
// Twice: act renders the title line at its end, and it then asks for the chat's row.
const go = async (agentId: string, sessionId: string) => {
  act(() => switchChat(agentId, sessionId));
  await flush();
  await flush();
};
const ids = () => [...host.querySelectorAll<HTMLElement>(".list [data-id]")].map((r) => r.dataset.id);
/** The chat's title under the agent's name ("Main chat" for the Bot Chat). */
const title = () => host.querySelector(".header .chat-title")?.textContent;
const button = (label: string, root: ParentNode = host) =>
  [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
const toasts = () =>
  [...document.querySelectorAll(".chat-toast")].map((t) => t.textContent).filter(Boolean);
const field = () => host.querySelector<HTMLTextAreaElement>(".composer textarea");

describe("switching chats", () => {
  it("shows that chat: its cached messages, then its newest page de-duped against live ones, and its title", async () => {
    upsert(msg("home1", 1));
    await applyEvents(db, [{ seq: 1, agentId: "a", type: "message.upserted", data: msg("c1", 2, { sessionId: "s2" }) } as never], 1);
    // As the server serves it: the transcript's copy of the journaled reply
    // c1 (another id, "r:…") is left out of the page (internal/server/history.go,
    // historyPage); a row the cache already has under its own id merges once.
    history["a/s2"] = [msg("h0", 0, { sessionId: "s2" }), msg("h3", 3, { sessionId: "s2" })];
    show();
    expect(ids()).toEqual(["home1"]);
    expect(title()).toBe("Main chat");
    await go("a", "s2");
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(ids()).toEqual(["h0", "c1", "h3"]);
    expect([...host.querySelectorAll(".list [data-id]")].filter((r) => r.textContent?.includes("c1"))).toHaveLength(1);
    expect(calls.filter((c) => c.path === "/api/history").map((c) => c.params.get("sessionId"))).toContain("s2");
    // A live event of the chat takes over from there.
    act(() => upsert(msg("live", 4, { sessionId: "s2" })));
    act(() => upsert(msg("home2", 5)));
    expect(ids()).toEqual(["h0", "c1", "h3", "live"]);
    expect(title()).toBe("Trip planning for April");
    expect(field()?.placeholder).toBe("Reply in Trip planning for April");
  });

  // More than a page happened while the chat was closed: the newest page
  // alone would leave a silent gap between it and the cache.
  it("pages back from the newest page until it reaches the cache", async () => {
    await applyEvents(db, [{ seq: 1, agentId: "a", type: "message.upserted", data: msg("c1", 2, { sessionId: "s2" }) } as never], 1);
    const h = (id: string, sec: number) => msg(id, sec, { sessionId: "s2" });
    history["a/s2"] = [h("m5", 5), h("m6", 6)];
    history["a/s2<m5"] = [h("m3", 3), h("m4", 4)];
    history["a/s2<m3"] = [h("h0", 0), h("m1", 1)];
    show();
    await go("a", "s2");
    await flush();
    expect(ids()).toEqual(["h0", "m1", "c1", "m3", "m4", "m5", "m6"]);
    // Paged back no further than the cache (the list itself then pages
    // back from its oldest row, h0, to fill the screen).
    const befores = calls.filter((c) => c.path === "/api/history" && c.params.get("sessionId") === "s2").map((c) => c.params.get("before"));
    expect(befores.filter((b) => b !== "h0")).toEqual(["", "m5", "m3"]);
  });

  it("drops the cached rows older than what it fetched when a few pages don't reach the cache", async () => {
    await applyEvents(db, [{ seq: 1, agentId: "a", type: "message.upserted", data: msg("c1", 2, { sessionId: "s2" }) } as never], 1);
    const h = (n: number) => msg(`m${n}`, n, { sessionId: "s2" });
    history["a/s2"] = [h(100), h(101)];
    for (let n = 100; n > 10; n -= 2) history[`a/s2<m${n}`] = [h(n - 2), h(n - 1)];
    show();
    await go("a", "s2");
    await flush();
    const got = ids();
    expect(got).not.toContain("c1");
    expect(got.length).toBeGreaterThan(2);
    // What it shows runs without a gap from its oldest to the newest page.
    const first = Number(got[0]!.slice(1));
    expect(got).toEqual(Array.from({ length: 102 - first }, (_, i) => `m${first + i}`));
  });

  /** The drop scenario: c1 cached at 2 s, pages of two from m100 back to m10 (never reaching it). */
  const unreachable = async () => {
    await applyEvents(db, [{ seq: 1, agentId: "a", type: "message.upserted", data: msg("c1", 2, { sessionId: "s2" }) } as never], 1);
    const h = (n: number) => msg(`m${n}`, n, { sessionId: "s2" });
    history["a/s2"] = [h(100), h(101)];
    for (let n = 100; n > 10; n -= 2) history[`a/s2<m${n}`] = [h(n - 2), h(n - 1)];
  };
  const contiguous = (got: (string | undefined)[]) => {
    const first = Number(got[0]!.slice(1));
    expect(got).toEqual(Array.from({ length: 102 - first }, (_, i) => `m${first + i}`));
  };
  const listIds = () => (messages.value.get("a/s2") ?? []).map((m) => m.id);

  it("after a drop, going home and back brings no dropped row back above the gap", async () => {
    await unreachable();
    show();
    await go("a", "s2");
    await flush();
    expect(ids()).not.toContain("c1");
    await go("a", "");
    await go("a", "s2");
    await flush();
    const got = ids();
    expect(got).not.toContain("c1");
    contiguous(got);
  });

  it("after a drop, the list pages back past where it dropped, even if paging had ended", async () => {
    await unreachable();
    // Paging from the cached row had come back empty: no more, as it seemed.
    act(() => upsert(msg("c1", 2, { sessionId: "s2" })));
    await loadOlder("a/s2", async () => []);
    expect(hasMore("a/s2")).toBe(false);
    show();
    await go("a", "s2");
    await flush();
    await flush();
    const befores = calls.filter((c) => c.path === "/api/history" && c.params.get("sessionId") === "s2").map((c) => c.params.get("before"));
    // The switch's four pages, then the list's own from the oldest it fetched.
    expect(befores.slice(0, 5)).toEqual(["", "m100", "m98", "m96", "m94"]);
    expect(hasMore("a/s2")).toBe(true);
  });

  it("a drop keeps local rows (sending, failed, waiting) and streaming ones, and decides from server rows only", async () => {
    await unreachable();
    act(() => {
      upsert(msg("f1", 1, { sessionId: "s2", role: "user", state: "failed" }));
      upsert(msg("o1", 1.5, { sessionId: "s2", role: "user", state: "sending" }));
      upsert(msg("st", 1.7, { sessionId: "s2", state: "streaming", text: "Look" }));
      // A queued row timed inside the newest page must not count as the cache reached.
      upsert(msg("q1", 100, { sessionId: "s2", role: "user", state: "queued" }));
    });
    expect(streaming.value).toBe(true);
    show();
    await go("a", "s2");
    await flush();
    const kept = listIds();
    expect(kept).not.toContain("c1");
    expect(kept).toEqual(expect.arrayContaining(["f1", "o1", "st", "q1", "m94", "m101"]));
    // Still streaming, its live text kept: its end comes as an event.
    expect(liveText.has("st")).toBe(true);
    expect(streaming.value).toBe(true);
  });

  it("has no banner: the title line under the name says which chat, Main chat for the Bot Chat", async () => {
    upsert(msg("home1", 1));
    show();
    expect(title()).toBe("Main chat");
    await go("a", "s2");
    expect(host.querySelector(".chat-banner")).toBeNull();
    expect(button("‹ Bot Chat")).toBeUndefined();
    expect(title()).toBe("Trip planning for April");
    // Home again through the menu's Main chat row.
    act(() => void (menuOpen.value = true));
    await flush();
    act(() => host.querySelector<HTMLButtonElement>(".nav-main")!.click());
    await flush();
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(title()).toBe("Main chat");
    expect(ids()).toEqual(["home1"]);
    expect(field()?.placeholder).toBe("Message");
  });

  it("the title line opens the menu, named for it", async () => {
    show();
    act(() => button("Chats: Main chat")!.click());
    expect(menuOpen.value).toBe(true);
    act(() => void (menuOpen.value = false));
    await go("a", "s2");
    act(() => button("Chats: Trip planning for April")!.click());
    expect(menuOpen.value).toBe(true);
  });

  it("keeps each agent's visible chat", async () => {
    show();
    await go("a", "s2");
    await go("b", "s9");
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(title()).toBe("Deploy notes");
    await go("b", "");
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(visibleChat.value.get("b")).toBeUndefined();
  });

  it("keeps a draft per chat, the Bot Chat's under its old key", async () => {
    await setMeta(db, "draft:a/s2", "s2's draft");
    drafts.set("a", "");
    const { draftSaver } = await import("../chat/drafts");
    const onDraft = draftSaver((k, text) => setMeta(db, `draft:${k}`, text), 10);
    const WithDrafts = () => <ChatView agentId={currentAgent.value} onSend={onSend} onDraft={onDraft} updateApi={updateApi as never} />;
    act(() => render(<WithDrafts />, host));
    const type = (v: string) =>
      act(() => {
        field()!.value = v;
        field()!.dispatchEvent(new Event("input", { bubbles: true }));
      });
    type("for home");
    await go("a", "s2");
    expect(field()!.value).toBe("s2's draft");
    type("for s2");
    await act(() => new Promise((r) => setTimeout(r, 30)));
    expect(await getMeta(db, "draft:a/s2")).toBe("for s2");
    expect(await getMeta(db, "draft:a")).toBe("for home");
    await go("a", "");
    expect(field()!.value).toBe("for home");
  });

  it("a prompt or a status of another chat stays in that chat", async () => {
    const p: Prompt = {
      id: "p:2",
      agentId: "a",
      sessionId: "s2",
      kind: "approval",
      state: "open",
      createdAt: new Date(T0).toISOString(),
      messageId: "",
      title: "Hermes wants to run a command",
      detail: "ls",
      cautious: false,
      choices: ["once", "deny"],
      answer: "",
    };
    upsert(msg("home1", 1));
    show();
    act(() => upsertPrompt(p));
    act(() => setStatus("a/s2", "Typing…"));
    expect(ids()).toEqual(["home1"]);
    expect(host.querySelector(".activity-pill")).toBeNull();
    expect(host.querySelector(".header .face")?.classList.contains("is-typing")).toBe(false);
    await go("a", "s2");
    expect(ids().some((id) => id?.startsWith("p:2"))).toBe(true);
    expect(host.querySelector(".header .face")?.classList.contains("is-typing")).toBe(true);
  });

  it("a read-only chat shows a note instead of the composer", async () => {
    show();
    // Its row came with the list (the menu, or the title line's own fetch).
    await go("a", "tg");
    expect(field()).toBeNull();
    expect(host.querySelector(".chat-readonly")?.textContent).toBe("Read-only · reply in Telegram");
  });
});

describe("the title line's ⋯", () => {
  it("offers Main chat only Copy link, its link the agent's", async () => {
    const writeText = vi.fn(async () => {});
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    show();
    act(() => button("More for this chat")!.click());
    expect(button("Archive")).toBeUndefined();
    act(() => button("Copy link")!.click());
    await flush();
    expect(writeText).toHaveBeenCalledWith(`${location.origin}/?agent=a`);
  });

  it("never offers Archive for the Bot Chat shown by its own id; it reads Main chat", async () => {
    show();
    await go("a", "home-a");
    expect(title()).toBe("Main chat");
    act(() => button("More for this chat")!.click());
    expect(button("Archive")).toBeUndefined();
    expect(button("Copy link")).toBeDefined();
  });

  it("labels the Bot Chat Main chat elsewhere too (Activity)", () => {
    expect(chatTitle("a")).toBe("Main chat");
  });

  it("closes on Escape (back to ⋯) and on a tap outside, not on one inside", async () => {
    show();
    await go("a", "s2");
    const more = button("More for this chat")!;
    act(() => more.click());
    act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
    expect(button("Copy link")).toBeUndefined();
    expect(document.activeElement).toBe(more);
    act(() => more.click());
    act(() => void host.querySelector(".chat-line-menu")!.dispatchEvent(new Event("pointerdown", { bubbles: true })));
    expect(button("Copy link")).toBeDefined();
    act(() => void document.body.dispatchEvent(new Event("pointerdown", { bubbles: true })));
    expect(button("Copy link")).toBeUndefined();
  });

  it("offers Archive and Copy link; Archive is absent for a running chat", async () => {
    const writeText = vi.fn(async () => {});
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    show();
    await go("a", "s2");
    act(() => button("More for this chat")!.click());
    expect(button("Archive")).toBeDefined();
    act(() => button("Copy link")!.click());
    await flush();
    expect(writeText).toHaveBeenCalledWith(`${location.origin}/?agent=a&session=s2`);
    expect(toasts()).toContain("Link copied");

    await go("a", "s3");
    act(() => button("More for this chat")!.click());
    expect(button("Archive")).toBeUndefined();
    expect(button("Copy link")).toBeDefined();
  });

  it("Archive archives the chat and leaves you in the Bot Chat", async () => {
    show();
    await go("a", "s2");
    act(() => button("More for this chat")!.click());
    act(() => button("Archive")!.click());
    await flush();
    const post = calls.find((c) => c.method === "POST")!;
    expect(post.path).toBe("/api/agents/a/sessions/s2/archive");
    expect(post.body).toMatchObject({ archived: true });
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(title()).toBe("Main chat");
    expect(toasts()).toEqual(["Archived · Undo"]);
    // The server's chatClosed for it comes after: no second toast.
    act(() => void (chatsFrame.value = { t: "chatClosed", agentId: "a", sessionId: "s2", reason: "archived" }));
    expect(toasts()).toEqual(["Archived · Undo"]);
  });

  it("doesn't take you home from a chat you went to while it archived", async () => {
    let release = () => {};
    archiveGate = new Promise((r) => (release = r));
    show();
    await go("a", "s2");
    act(() => button("More for this chat")!.click());
    act(() => button("Archive")!.click());
    await flush();
    await go("a", "s3");
    release();
    await flush();
    expect(visibleChat.value.get("a")).toBe("s3");
    expect(title()).toBe("Server logs");
    expect(toasts()).toEqual(["Archived · Undo"]);
  });

  it("Undo in its toast restores the chat and goes back to it", async () => {
    show();
    await go("a", "s2");
    act(() => button("More for this chat")!.click());
    act(() => button("Archive")!.click());
    await flush();
    act(() => button("Undo", document.querySelector(".chat-toast")!)!.click());
    await flush();
    await flush();
    const posts = calls.filter((c) => c.method === "POST");
    expect(posts.map((c) => c.body)).toMatchObject([{ archived: true }, { archived: false }]);
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(title()).toBe("Trip planning for April");
    expect(toasts()).toEqual([]);
  });

  it("a failed archive says so and stays", async () => {
    archiveStatus = 409;
    show();
    await go("a", "s2");
    act(() => button("More for this chat")!.click());
    act(() => button("Archive")!.click());
    await flush();
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(toasts()).toEqual(["It's busy."]);
  });
});

describe("the menu's Archive", () => {
  it("of the chat shown goes home, and the server's chatClosed after adds no toast", async () => {
    menuOpen.value = true;
    show();
    await go("a", "s2");
    await flush();
    const row = [...host.querySelectorAll(".nav-item")].find((li) => li.textContent?.includes("Trip planning for April"))!;
    act(() => row.querySelector<HTMLButtonElement>(".nav-more")!.click());
    act(() => button("Archive", row)!.click());
    await flush();
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(title()).toBe("Main chat");
    act(() => void (chatsFrame.value = { t: "chatClosed", agentId: "a", sessionId: "s2", reason: "archived" }));
    expect(toasts()).toEqual([]);
    expect(host.querySelector(".nav-toast")?.textContent).toContain("Archived");
  });
});

describe("chatClosed", () => {
  it.each([
    ["unreachable", "Couldn't keep this chat open"],
    ["archived", "Chat archived"],
    ["limit", "Close another chat first"],
  ] as const)("for the visible chat (%s) shows a toast and switches home", async (reason, text) => {
    show();
    await go("a", "s2");
    act(() => void (chatsFrame.value = { t: "chatClosed", agentId: "a", sessionId: "s2", reason }));
    await flush();
    expect(toasts()).toEqual([text]);
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(title()).toBe("Main chat");
  });

  it("for a chat not shown changes nothing; another agent's visible chat goes home quietly", async () => {
    show();
    await go("b", "s9");
    await go("a", "s2");
    act(() => void (chatsFrame.value = { t: "chatClosed", agentId: "a", sessionId: "s3", reason: "limit" }));
    expect(visibleChat.value.get("a")).toBe("s2");
    act(() => void (chatsFrame.value = { t: "chatClosed", agentId: "b", sessionId: "s9", reason: "limit" }));
    expect(visibleChat.value.get("b")).toBeUndefined();
    expect(currentAgent.value).toBe("a");
    expect(toasts()).toEqual([]);
  });
});

describe("Activity", () => {
  const openActivity = async () => {
    act(() => host.querySelector<HTMLButtonElement>(".activity-pill")!.click());
    await flush();
    await flush();
    return host.querySelector(".activity-sheet")!;
  };
  const titles = (el: Element | null) => [...(el?.querySelectorAll(".task-title") ?? [])].map((t) => t.textContent);

  it("lists every chat of the agent with a running task, none switched to, and opens and stops one", async () => {
    show();
    act(() => upsertTask(task({ id: "t:home", agentId: "a", title: "Home helper" })));
    act(() => upsertTask(task({ id: "t:s2", agentId: "a", sessionId: "s2", title: "Booking trains" })));
    act(() => upsertTask(task({ id: "t:done", agentId: "a", sessionId: "s2", state: "done", title: "Old one" })));
    act(() => upsertTask(task({ id: "t:b", agentId: "b", sessionId: "s9", title: "Other agent's" })));
    const sheet = await openActivity();
    const running = sheet.querySelector(".activity-section")!;
    expect(running.querySelector("h3")?.textContent).toBe("Running");
    expect([...running.querySelectorAll(".activity-chat")].map((l) => l.textContent)).toEqual(["Trip planning for April"]);
    expect(titles(running)).toEqual(["Home helper", "Booking trains"]);
    // Under its label.
    expect(titles(running.querySelector(".activity-chat")!.nextElementSibling)).toEqual(["Booking trains"]);
    expect(sheet.textContent).not.toContain("Old one");
    expect(sheet.textContent).not.toContain("Other agent's");

    // Its sheet opens from here, and its Stop names that chat.
    act(() => running.querySelector<HTMLButtonElement>(".activity-chat + ul .task-card")!.click());
    await flush();
    const taskSheet = host.querySelector(".task-sheet")!;
    expect(taskSheet.textContent).toContain("Booking trains");
    act(() => button("Stop", taskSheet)!.click());
    act(() => button("Stop", taskSheet.querySelector(".task-confirm")!)!.click());
    await flush();
    expect(sent.at(-1)).toMatchObject({ t: "task", taskId: "t:s2", agentId: "a", sessionId: "s2", action: "stop" });
  });

  // The server no longer follows a closed chat (it settles its tasks once
  // it's open again, and refuses to stop them meanwhile): its tasks' state
  // here may be long over, so Activity leaves it out. Which chats are open
  // is asked anew each time the sheet opens.
  it("leaves out a chat the server no longer holds open", async () => {
    show();
    act(() => upsertTask(task({ id: "t:home", agentId: "a", title: "Home helper" })));
    act(() => upsertTask(task({ id: "t:s2", agentId: "a", sessionId: "s2", title: "Booking trains" })));
    act(() => upsertTask(task({ id: "t:s3", agentId: "a", sessionId: "s3", kind: "process", title: "Tailing the logs" })));
    let sheet = await openActivity();
    await flush();
    expect([...sheet.querySelectorAll(".activity-chat")].map((l) => l.textContent)).toEqual(["Trip planning for April"]);
    expect(titles(sheet)).toEqual(["Home helper", "Booking trains"]);
    act(() => button("Done", sheet)!.click());
    await act(() => new Promise((r) => setTimeout(r, 200)));
    expect(host.querySelector(".activity-sheet")).toBeNull();

    // Open again (viewed on another device): listed again when the sheet next opens.
    const s3 = pages.a.sessions[2];
    pages.a.sessions[2] = { ...s3, open: true };
    try {
      sheet = await openActivity();
      await flush();
      expect(titles(sheet)).toEqual(["Home helper", "Booking trains", "Tailing the logs"]);
    } finally {
      pages.a.sessions[2] = s3;
    }
  });

  it("asks which chats are open even when every other chat with tasks is known closed", async () => {
    show();
    act(() => upsertTask(task({ id: "t:home", agentId: "a", title: "Home helper" })));
    act(() => upsertTask(task({ id: "t:s3", agentId: "a", sessionId: "s3", kind: "process", title: "Tailing the logs" })));
    let sheet = await openActivity();
    await flush();
    expect(titles(sheet)).toEqual(["Home helper"]);
    act(() => button("Done", sheet)!.click());
    await act(() => new Promise((r) => setTimeout(r, 200)));

    const s3 = pages.a.sessions[2];
    pages.a.sessions[2] = { ...s3, open: true };
    try {
      const listed = calls.filter((c) => c.path === "/api/agents/a/sessions").length;
      sheet = await openActivity();
      await flush();
      expect(calls.filter((c) => c.path === "/api/agents/a/sessions").length).toBeGreaterThan(listed);
      expect(titles(sheet)).toEqual(["Home helper", "Tailing the logs"]);
    } finally {
      pages.a.sessions[2] = s3;
    }
  });

  it("lists another chat's running task before the chats chunk is in", async () => {
    chatsModule.value = null;
    show();
    act(() => upsertTask(task({ id: "t:home", agentId: "a", title: "Home helper" })));
    act(() => upsertTask(task({ id: "t:s2", agentId: "a", sessionId: "s2", title: "Booking trains" })));
    const sheet = await openActivity();
    expect(titles(sheet)).toEqual(["Home helper", "Booking trains"]);
    expect(sheet.querySelector(".activity-chat")?.textContent).toBeTruthy();
  });
});

describe("messages in memory", () => {
  it("another chat's messages are never in the Bot Chat's list", async () => {
    show();
    act(() => upsert(msg("x", 1, { sessionId: "s2" })));
    expect(messages.value.get("a")).toBeUndefined();
    expect(ids()).toEqual([]);
  });
});

describe("chips and links", () => {
  const chip = async (sessionId: string) => {
    await vi.waitFor(() => expect(host.querySelector(`button.ref-chip[data-session="${sessionId}"]`)).not.toBeNull(), { timeout: 5000 });
    return host.querySelector<HTMLButtonElement>(`button.ref-chip[data-session="${sessionId}"]`)!;
  };
  const tap = async (b: HTMLButtonElement) => {
    act(() => b.click());
    await flush();
    await flush();
  };

  it("a chip opens its chat; another profile's switches agent; the Bot Chat's goes home", async () => {
    upsert(msg("m1", 1, { role: "user", text: "see @session:s2 and @session:b/s9" }));
    history["a/s2"] = [msg("h1", 1, { sessionId: "s2", text: "Back in **@session:a/home-a**." })];
    show();
    await tap(await chip("s2"));
    expect(currentAgent.value).toBe("a");
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(title()).toBe("Trip planning for April");

    // The Bot Chat named by its own id: home, not a chat of its own.
    await tap(await chip("home-a"));
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(title()).toBe("Main chat");

    await tap(await chip("s9"));
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("b")).toBe("s9");
    expect(title()).toBe("Deploy notes");
  });

  it("a deep link opens its chat and leaves a clean URL; a notification's link too", async () => {
    const sw = new EventTarget();
    vi.stubGlobal("navigator", { ...navigator, serviceWorker: sw, onLine: true });
    show();
    expect(title()).toBe("Main chat");
    window.history.replaceState(null, "", "/?agent=a&session=s2");
    installLinks();
    expect(location.search).toBe("");
    await flush();
    await flush();
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(title()).toBe("Trip planning for April");

    act(() => void sw.dispatchEvent(new MessageEvent("message", { data: { type: "OPEN_LINK", url: "/?agent=b&session=s9" } })));
    await flush();
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("b")).toBe("s9");

    // A Bot Chat link (no session) goes home.
    act(() => void sw.dispatchEvent(new MessageEvent("message", { data: { type: "OPEN_LINK", url: "/?agent=a" } })));
    await flush();
    await flush();
    expect(currentAgent.value).toBe("a");
    expect(visibleChat.value.get("a")).toBeUndefined();
  });

  const link = async (url: string) => {
    window.history.replaceState(null, "", url);
    act(() => installLinks());
    await flush();
    await flush();
  };

  it("a link to a card in another chat jumps once that chat is shown, both ways", async () => {
    vi.stubGlobal("navigator", { ...navigator, onLine: true });
    act(() => upsertTask(task({ id: "t:s2", agentId: "a", sessionId: "s2", title: "Booking trains" })));
    show();
    window.history.replaceState(null, "", "/?agent=a&session=s2&open=t%3As2");
    act(() => installLinks());
    // Not before the chat is shown: the Bot Chat's list would take the jump.
    expect(jumpRequest.value).toBeUndefined();
    await flush();
    await flush();
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(jumpRequest.value?.id).toBe("t:s2");

    const n = jumpRequest.value!.n;
    hydratePrompts("a", [{ id: "p:1", agentId: "a", kind: "approval", state: "open", createdAt: "2026-12-09T10:00:00Z", messageId: "", title: "Run it?", detail: "", cautious: false, answer: "" }]);
    window.history.replaceState(null, "", "/?agent=a&open=p%3A1");
    act(() => installLinks());
    expect(jumpRequest.value?.n).toBe(n);
    await flush();
    await flush();
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(jumpRequest.value).toEqual({ id: "p:1", n: n + 1 });
  });

  it("a link to an agent not served is ignored, and never saved as the last agent", async () => {
    vi.stubGlobal("navigator", { ...navigator, onLine: true });
    show();
    await link("/?agent=zed&session=x1");
    expect(location.search).toBe("");
    expect(currentAgent.value).toBe("a");
    expect(visibleChat.value.get("zed")).toBeUndefined();
    expect(await getMeta(db, "lastAgent")).toBeUndefined();
  });

  it("on a first launch, a link waits for the agents (a while)", async () => {
    vi.stubGlobal("navigator", { ...navigator, onLine: true });
    act(() => replaceAgents([]));
    show();
    await link("/?agent=b&session=s9");
    expect(currentAgent.value).toBe("a");
    act(() => replaceAgents([agent("a", "Hermie"), agent("b", "Ops")]));
    await flush();
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("b")).toBe("s9");
  });

  it("a link naming the Bot Chat by its own id goes home", async () => {
    vi.stubGlobal("navigator", { ...navigator, onLine: true });
    show();
    await go("a", "s2");
    await link("/?agent=a&session=home-a");
    await flush();
    expect(visibleChat.value.get("a")).toBeUndefined();
  });
});
