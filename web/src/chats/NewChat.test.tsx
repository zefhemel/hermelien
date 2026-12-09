// @vitest-environment happy-dom
// New chat (owner request): "+" on an agent's menu header, or ⌘⇧O / Ctrl+Shift+O,
// shows an empty New chat for that agent. Nothing exists in Hermes until the
// first message: then the chat is created (POST), switched to, and the
// message is sent into it as any send.
import "fake-indexeddb/auto";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatView } from "../chat/ChatView";
import { drafts } from "../chat/drafts";
import { chatsModule, newChatKey } from "../chat/lazyChats";
import type { SessionPage } from "../protocol";
import { chatsFrame, connection, currentAgent, currentChatKey, menuOpen, replaceAgents, resetChat, visibleChat } from "../store/chat";
import { needsLogin } from "../api";
import { deleteDB, type DB } from "../store/db";
import { ChatComposer, ChatTitle } from "./ChatBanner";
import { resetLists } from "./ChatsSection";
import { chatTitle, knownClosed, refreshInfo, resetInfo } from "./info";
import { NavMenu } from "./NavMenu";
import { NewChat, newChatFor, startNewChat, watchTitles } from "./newChat";
import { newChat, openRef, switchChat } from "./switch";
import { agent, freshCache, setWide, stubMedia, stubObserver, summary } from "./testSetup";
import { resetViewed } from "./viewed";

// The chunk as the shortcut loads it: without its install at import.
vi.mock("./chats", async () => ({
  NavMenu: (await import("./NavMenu")).NavMenu,
  switchChat: (await import("./switch")).switchChat,
  ChatComposer: (await import("./ChatBanner")).ChatComposer,
  ChatTitle: (await import("./ChatBanner")).ChatTitle,
  NewChat: (await import("./newChat")).NewChat,
  newChatFor: (await import("./newChat")).newChatFor,
  startNewChat: (await import("./newChat")).startNewChat,
  newChat: (await import("./switch")).newChat,
}));

const updateApi = {
  fetchVersion: () => new Promise<never>(() => {}),
  startUpgrade: () => new Promise<never>(() => {}),
};

const pages: Record<string, SessionPage> = {
  a: { sessions: [summary({ id: "home-a", home: true, title: "" }), summary({ id: "s2", title: "Trip planning" })] },
  b: { sessions: [summary({ id: "s9", title: "Deploy notes" })] },
};

let calls: { method: string; path: string; body?: { requestId?: string } }[] = [];
/** The answer to the next creates: an id, or a status and error. */
let createAnswer: () => Response;
let createGate: Promise<void> | null = null;

function stubFetch(): void {
  calls = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (url: string, init?: RequestInit) => {
      const u = new URL(url, "http://test");
      const method = init?.method ?? "GET";
      calls.push({ method, path: u.pathname, body: init?.body ? JSON.parse(init.body as string) : undefined });
      const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
      if (u.pathname === "/api/history") return json([]);
      if (method === "POST") {
        if (createGate) await createGate;
        return createAnswer();
      }
      const page = pages[decodeURIComponent(u.pathname.split("/")[3])];
      return page ? json(page) : json({ error: "Unknown agent." }, 404);
    }),
  );
}

const creates = () => calls.filter((c) => c.method === "POST");

// As main.tsx installs it.
beforeAll(() => addEventListener("keydown", newChatKey));
afterAll(() => removeEventListener("keydown", newChatKey));

let host: HTMLElement;
let db: DB;
/** What main.tsx's onSend would send: the chat shown when it's called, and the text. */
let sent: { chat: string; text: string }[] = [];
const onSend = (text: string, chat = currentChatKey(currentAgent.peek())) => sent.push({ chat, text });

beforeEach(async () => {
  resetChat();
  resetLists();
  resetInfo();
  resetViewed();
  drafts.clear();
  localStorage.clear();
  sent = [];
  createGate = null;
  createAnswer = () => new Response(JSON.stringify({ id: "n1" }), { status: 201 });
  db = await freshCache();
  stubMedia();
  stubObserver();
  stubFetch();
  setWide(true);
  currentAgent.value = "a";
  menuOpen.value = false;
  connection.value = "online";
  replaceAgents([agent("a", "Hermie"), agent("b", "Ops")]);
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  host.remove();
  for (const t of document.querySelectorAll(".chat-toast")) t.textContent = "";
  newChatFor.value = null;
  chatsModule.value = null;
  menuOpen.value = false;
  db.close();
  void deleteDB();
  vi.unstubAllGlobals();
});

const flush = () =>
  act(async () => {
    for (let i = 0; i < 10; i++) await new Promise((r) => setTimeout(r, 0));
  });
const show = () => act(() => render(<ChatView agentId={currentAgent.value} onSend={onSend} updateApi={updateApi as never} />, host));
/** ChatView re-rendered for the agent on screen (main.tsx's App does this). */
function App() {
  return <ChatView agentId={currentAgent.value} onSend={onSend} updateApi={updateApi as never} />;
}
const showApp = () => act(() => render(<App />, host));
const button = (label: string, root: ParentNode = host) =>
  [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label);
/** The chat's title under the agent's name. */
const bannerTitle = () => host.querySelector(".header .chat-title")?.textContent;
const field = () => host.querySelector<HTMLTextAreaElement>(".composer textarea");
const ids = () => [...host.querySelectorAll<HTMLElement>(".list [data-id]")].map((r) => r.dataset.id);
const toasts = () => [...document.querySelectorAll(".chat-toast")].map((t) => t.textContent).filter(Boolean);
const type = (v: string) =>
  act(() => {
    field()!.value = v;
    field()!.dispatchEvent(new Event("input", { bubbles: true }));
  });
const sendKey = () => act(() => button("Send")!.click());
const loaded = () => (chatsModule.value = { NavMenu, switchChat, ChatComposer, ChatTitle, chatTitle, openRef, knownClosed, refreshInfo, NewChat, newChatFor, startNewChat, newChat } as never);
function press(init: KeyboardEventInit): KeyboardEvent {
  const e = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init });
  act(() => void window.dispatchEvent(e));
  return e;
}
function platform(p: string): void {
  Object.defineProperty(navigator, "platform", { value: p, configurable: true });
}

/** Expects the New chat view of agent `name` on screen, empty, nothing created. */
function expectNewChat(name: string): void {
  expect(bannerTitle()).toBe("New chat");
  // Nothing to link or archive yet: no ⋯; no banner.
  expect(button("More for this chat")).toBeUndefined();
  expect(host.querySelector(".chat-banner")).toBeNull();
  expect(ids()).toEqual([]);
  expect(field()?.placeholder).toBe(`Message ${name}`);
  expect(document.activeElement).toBe(field());
  expect(creates()).toEqual([]);
}

describe("the shortcut", () => {
  // First in the file: the chunk isn't loaded yet.
  it("loads the chats chunk if need be and starts a new chat with the agent on screen", async () => {
    platform("MacIntel");
    show();
    expect(chatsModule.value).toBeNull();
    const e = press({ key: "O", code: "KeyO", metaKey: true, shiftKey: true });
    expect(e.defaultPrevented).toBe(true);
    await flush();
    await flush();
    expect(currentAgent.value).toBe("a");
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(newChatFor.value).toBe("a");
    expectNewChat("Hermie");
  });

  it("leaves a Latin layout's own letter in O's place alone (⌘⇧R on Dvorak)", () => {
    loaded();
    platform("MacIntel");
    show();
    expect(press({ key: "R", code: "KeyO", metaKey: true, shiftKey: true }).defaultPrevented).toBe(false);
  });

  it("is Ctrl+Shift+O off a Mac, ⌘⇧O on one; never during an IME composition", async () => {
    loaded();
    platform("Win32");
    show();
    expect(press({ key: "O", metaKey: true, shiftKey: true }).defaultPrevented).toBe(false);
    expect(press({ key: "O", ctrlKey: true, shiftKey: true, isComposing: true }).defaultPrevented).toBe(false);
    expect(press({ key: "o", ctrlKey: true }).defaultPrevented).toBe(false);
    await flush();
    expect(newChatFor.value).toBeNull();
    expect(press({ key: "O", ctrlKey: true, shiftKey: true }).defaultPrevented).toBe(true);
    await flush();
    expectNewChat("Hermie");

    act(() => switchChat("a", ""));
    platform("MacIntel");
    expect(press({ key: "O", ctrlKey: true, shiftKey: true }).defaultPrevented).toBe(false);
    await flush();
    expect(newChatFor.value).toBeNull();
  });

  it("is the key in O's place on any layout", async () => {
    loaded();
    platform("Linux x86_64");
    show();
    expect(press({ key: "щ", code: "KeyO", ctrlKey: true, shiftKey: true }).defaultPrevented).toBe(true);
    await flush();
    expectNewChat("Hermie");
  });

  it("does nothing on the login form or with a sheet open", async () => {
    loaded();
    platform("Linux x86_64");
    show();
    needsLogin.value = true;
    press({ key: "O", code: "KeyO", ctrlKey: true, shiftKey: true });
    await flush();
    expect(newChatFor.value).toBeNull();
    needsLogin.value = false;
    const sheet = document.createElement("div");
    sheet.className = "sheet-backdrop";
    document.body.append(sheet);
    press({ key: "O", code: "KeyO", ctrlKey: true, shiftKey: true });
    await flush();
    sheet.remove();
    expect(newChatFor.value).toBeNull();
    expect(bannerTitle()).not.toBe("New chat");
  });

  it("works from another chat, with the menu closed, on a narrow screen", async () => {
    loaded();
    platform("Linux x86_64");
    setWide(false);
    showApp();
    act(() => switchChat("b", "s9"));
    await flush();
    press({ key: "O", ctrlKey: true, shiftKey: true });
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("b")).toBeUndefined();
    expectNewChat("Ops");
    expect(menuOpen.value).toBe(false);
  });
});

describe("the menu's +", () => {
  it("starts a new chat with that agent, switching agent", async () => {
    loaded();
    menuOpen.value = true;
    showApp();
    await flush();
    // Just left of the chevron.
    expect(button("New chat with Ops")!.nextElementSibling?.classList.contains("nav-toggle")).toBe(true);
    act(() => button("New chat with Ops")!.click());
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(newChatFor.value).toBe("b");
    expectNewChat("Ops");
    // The Bot Chat isn't the one shown.
    expect(host.querySelector(".nav-agent.is-open")).toBeNull();
    expect(menuOpen.value).toBe(true);
  });

  it("closes the overlay on a narrow screen, as picking a row does", async () => {
    loaded();
    setWide(false);
    menuOpen.value = true;
    showApp();
    await flush();
    act(() => button("New chat with Hermie")!.click());
    await flush();
    expect(menuOpen.value).toBe(false);
    expectNewChat("Hermie");
  });
});

describe("the first message", () => {
  it("creates the chat once, switches to it and sends into it", async () => {
    loaded();
    showApp();
    act(() => startNewChat("a"));
    await flush();
    let open!: () => void;
    createGate = new Promise((r) => (open = r));
    type("hello");
    sendKey();
    // A second message while it's being created goes after the first.
    type("and more");
    sendKey();
    await flush();
    expect(sent).toEqual([]);
    open();
    await flush();
    expect(creates()).toHaveLength(1);
    expect(creates()[0].path).toBe("/api/agents/a/sessions");
    expect(creates()[0].body?.requestId).toBeTruthy();
    expect(visibleChat.value.get("a")).toBe("n1");
    expect(newChatFor.value).toBeNull();
    expect(sent).toEqual([
      { chat: "a/n1", text: "hello" },
      { chat: "a/n1", text: "and more" },
    ]);
    expect(bannerTitle()).toBe("Untitled");
  });

  it("finishing after you left doesn't take you there: it goes into the new chat by its key", async () => {
    loaded();
    showApp();
    act(() => startNewChat("a"));
    await flush();
    let open!: () => void;
    createGate = new Promise((r) => (open = r));
    type("hello");
    sendKey();
    await flush();
    // Off to a New chat with Ops, typing there.
    act(() => startNewChat("b"));
    await flush();
    type("for Ops");
    open();
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(newChatFor.value).toBe("b");
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(field()!.value).toBe("for Ops");
    expect(bannerTitle()).toBe("New chat");
    expect(sent).toEqual([{ chat: "a/n1", text: "hello" }]);
  });

  it("that fails keeps the view and the text, with a toast; a retry is the same create", async () => {
    loaded();
    showApp();
    act(() => startNewChat("a"));
    await flush();
    createAnswer = () => new Response(JSON.stringify({ error: "Close another chat first" }), { status: 409 });
    type("hello");
    sendKey();
    await flush();
    expect(sent).toEqual([]);
    expect(bannerTitle()).toBe("New chat");
    expect(field()!.value).toBe("hello");
    expect(toasts()).toEqual(["Close another chat first"]);
    expect(newChatFor.value).toBe("a");

    createAnswer = () => new Response(JSON.stringify({ id: "n1" }), { status: 201 });
    sendKey();
    await flush();
    expect(creates()).toHaveLength(2);
    expect(creates()[1].body?.requestId).toBe(creates()[0].body?.requestId);
    expect(sent).toEqual([{ chat: "a/n1", text: "hello" }]);
  });

  it("offline: a failed fetch says so and keeps the text", async () => {
    loaded();
    showApp();
    act(() => startNewChat("a"));
    await flush();
    createAnswer = () => {
      throw new TypeError("Failed to fetch");
    };
    type("hello");
    sendKey();
    await flush();
    expect(field()!.value).toBe("hello");
    expect(toasts()).toEqual(["Couldn't start a new chat"]);
    expect(bannerTitle()).toBe("New chat");
  });
});

describe("its title", () => {
  it("comes with the agent's next sessionsChanged while the chat shown is untitled", async () => {
    loaded();
    const unwatch = watchTitles();
    showApp();
    act(() => startNewChat("a"));
    await flush();
    type("hello");
    sendKey();
    await flush();
    expect(bannerTitle()).toBe("Untitled");
    const lists = () => calls.filter((c) => c.method === "GET" && c.path === "/api/agents/a/sessions").length;
    const before = lists();
    pages.a = { sessions: [...pages.a.sessions, summary({ id: "n1", title: "Hello there" })] };
    act(() => void (chatsFrame.value = { t: "sessionsChanged", agentId: "b" }));
    await flush();
    expect(lists()).toBe(before);
    act(() => void (chatsFrame.value = { t: "sessionsChanged", agentId: "a" }));
    await flush();
    expect(bannerTitle()).toBe("Hello there");
    // Titled: no more lists for it.
    act(() => void (chatsFrame.value = { t: "sessionsChanged", agentId: "a" }));
    await flush();
    expect(lists()).toBe(before + 1);
    unwatch();
    pages.a = { sessions: pages.a.sessions.filter((r) => r.id !== "n1") };
  });
});

describe("leaving the New chat", () => {
  it("going home leaves nothing behind: no create, no send, the Bot Chat's draft untouched", async () => {
    loaded();
    drafts.set("a", "home draft");
    showApp();
    act(() => startNewChat("a"));
    await flush();
    type("never sent");
    act(() => void (menuOpen.value = true));
    await flush();
    act(() => host.querySelector<HTMLButtonElement>(".nav-main")!.click());
    await flush();
    expect(newChatFor.value).toBeNull();
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(bannerTitle()).toBe("Main chat");
    expect(field()!.value).toBe("home draft");
    expect(drafts.get("a")).toBe("home draft");
    expect(creates()).toEqual([]);
    expect(sent).toEqual([]);
    expect([...drafts.keys()].every((k) => k === "a")).toBe(true);
  });

  it("picking another chat leaves it too", async () => {
    loaded();
    showApp();
    act(() => startNewChat("a"));
    await flush();
    act(() => switchChat("a", "s2"));
    await flush();
    expect(newChatFor.value).toBeNull();
    expect(visibleChat.value.get("a")).toBe("s2");
    expect(creates()).toEqual([]);
  });
});
