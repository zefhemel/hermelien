// @vitest-environment happy-dom
import "fake-indexeddb/auto";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatView } from "../chat/ChatView";
import { Header } from "../chat/Header";
import { draftSaver, drafts } from "../chat/drafts";
import { chatsModule, MENU_KEY, menuAtLaunch } from "../chat/lazyChats";
import { connection, currentAgent, menuOpen, replaceAgents, resetChat, upsert, visibleChat } from "../store/chat";
import { deleteDB, getMeta, setMeta, type DB } from "../store/db";
import { resetLists } from "./ChatsSection";
import { installMenu } from "./menu";
import { ChatComposer, ChatTitle } from "./ChatBanner";
import { NavMenu, SEARCH_MS, SWIPE_PX } from "./NavMenu";
import { newChatFor, switchChat } from "./switch";
import { NewChat } from "./newChat";
import { agent, freshCache, setWide, stubApi, stubMedia, stubObserver, summary } from "./testSetup";
import { loadViewed, resetViewed } from "./viewed";

// ChatView loads the chunk after its first paint: without installMenu() at
// import, which would outlive the test that loaded it.
vi.mock("./chats", async () => ({
  NavMenu: (await import("./NavMenu")).NavMenu,
  switchChat: (await import("./switch")).switchChat,
  ChatComposer: (await import("./ChatBanner")).ChatComposer,
  ChatTitle: (await import("./ChatBanner")).ChatTitle,
  NewChat: (await import("./newChat")).NewChat,
  newChatFor: (await import("./switch")).newChatFor,
}));

const updateApi = {
  fetchVersion: () => new Promise<never>(() => {}),
  startUpgrade: () => new Promise<never>(() => {}),
};

let host: HTMLElement;
let db: DB;
let uninstall = () => {};
beforeEach(async () => {
  resetChat();
  resetLists();
  resetViewed();
  drafts.clear();
  localStorage.clear();
  db = await freshCache();
  stubMedia();
  stubObserver();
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
  uninstall();
  uninstall = () => {};
  chatsModule.value = null;
  menuOpen.value = false;
  db.close();
  void deleteDB();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

const pages = {
  a: { "": { sessions: [summary({ id: "home-a", home: true, title: "" }), summary({ id: "s1" }), summary({ id: "s2", title: "Test conversation" })] } },
  b: { "": { sessions: [summary({ id: "s9", title: "Deploy notes" })] } },
};

const flush = () => act(async () => {
  for (let i = 0; i < 5; i++) await new Promise((r) => setTimeout(r, 0));
});
const groups = () => [...host.querySelectorAll(".nav-group")];
const titles = (el: ParentNode) => [...el.querySelectorAll(".nav-title")].map((t) => t.textContent?.replace("★ ", ""));
const button = (label: string, root: ParentNode = host) =>
  [...root.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes(label) || b.getAttribute("aria-label") === label);
const showMenu = () => act(() => render(<NavMenu />, host));

describe("the burger", () => {
  it("toggles the menu", () => {
    act(() => render(<Header look={{ title: "Hermie", color: "", avatar: "", shape: "" }} status="" connection="online" />, host));
    const burger = host.querySelector<HTMLButtonElement>(".header-menu")!;
    expect(burger.getAttribute("aria-label")).toBe("Menu");
    act(() => burger.click());
    expect(menuOpen.value).toBe(true);
    expect(burger.getAttribute("aria-expanded")).toBe("true");
    act(() => burger.click());
    expect(menuOpen.value).toBe(false);
  });
});

describe("wide screens (≥ 900 px)", () => {
  it("open the menu at launch unless this device hid it", () => {
    expect(menuAtLaunch()).toBe(true);
    localStorage.setItem(MENU_KEY, "1");
    expect(menuAtLaunch()).toBe(true);
    localStorage.setItem(MENU_KEY, "0");
    expect(menuAtLaunch()).toBe(false);
    localStorage.clear();
    setWide(false);
    expect(menuAtLaunch()).toBe(false);
  });

  it("show the menu as a sidebar beside the chat, and remember the burger's toggle", async () => {
    stubApi(pages);
    chatsModule.value = { NavMenu, switchChat, ChatComposer, ChatTitle, NewChat, newChatFor } as never;
    menuOpen.value = true;
    uninstall = installMenu();
    act(() => render(<ChatView agentId="a" onSend={() => {}} updateApi={updateApi as never} />, host));
    await flush();
    const slot = host.querySelector(":scope > aside.nav")!;
    expect(slot).not.toBeNull();
    expect(slot.nextElementSibling?.matches(".header")).toBe(true);
    expect(slot.querySelector(".nav-panel.is-sidebar")).not.toBeNull();
    expect(slot.querySelector(".nav-scrim")).toBeNull();

    // Picking a row leaves the sidebar open; Escape doesn't close it.
    act(() => button("Test conversation")!.click());
    act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
    expect(menuOpen.value).toBe(true);
    await flush();

    act(() => host.querySelector<HTMLButtonElement>(".header-menu")!.click());
    expect(host.querySelector("aside.nav")).toBeNull();
    expect(localStorage.getItem(MENU_KEY)).toBe("0");
    expect(menuAtLaunch()).toBe(false);
  });

  it("bring the sidebar back as remembered when the window widens again, and close the overlay when it narrows", async () => {
    uninstall = installMenu();
    act(() => void (menuOpen.value = true));
    await flush();
    setWide(false);
    expect(menuOpen.value).toBe(false);
    expect(localStorage.getItem(MENU_KEY)).toBe("1");
    setWide(true);
    expect(menuOpen.value).toBe(true);
  });
});

describe("narrow screens", () => {
  beforeEach(() => {
    setWide(false);
    stubApi(pages);
    menuOpen.value = true;
  });

  it("show the menu as an overlay that closes on a tap outside", async () => {
    showMenu();
    expect(host.querySelector(".nav-panel.is-overlay")).not.toBeNull();
    act(() => host.querySelector<HTMLElement>(".nav-scrim")!.click());
    expect(menuOpen.value).toBe(false);
  });

  it("close it on Escape", () => {
    showMenu();
    act(() => void window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
    expect(menuOpen.value).toBe(false);
  });

  it("close it on a swipe to the left, not on a scroll or a short swipe", () => {
    showMenu();
    const panel = host.querySelector<HTMLElement>(".nav-panel")!;
    const swipe = (dx: number, dy: number) =>
      act(() => {
        const at = (x: number, y: number) => [{ clientX: x, clientY: y }] as unknown as TouchList;
        panel.dispatchEvent(Object.assign(new Event("touchstart", { bubbles: true }), { touches: at(200, 300) }));
        panel.dispatchEvent(Object.assign(new Event("touchend", { bubbles: true }), { touches: [], changedTouches: at(200 + dx, 300 + dy) }));
      });
    swipe(-(SWIPE_PX - 10), 0);
    swipe(-80, 200);
    swipe(80, 0);
    expect(menuOpen.value).toBe(true);
    swipe(-(SWIPE_PX + 10), 10);
    expect(menuOpen.value).toBe(false);
  });

  it("close it after picking a row", async () => {
    showMenu();
    await flush();
    act(() => button("Trip planning")!.click());
    expect(menuOpen.value).toBe(false);
    await flush();
    expect(visibleChat.value.get("a")).toBe("s1");
  });
});

describe("the Chats section", () => {
  it("has a group per served agent, headed by the agent: the current one open, the others their header only", async () => {
    const calls = stubApi(pages);
    showMenu();
    await flush();
    const [a, b] = groups();
    expect(groups()).toHaveLength(2);
    expect(a.querySelector(".nav-agent-name")?.textContent).toBe("Hermie");
    expect(a.querySelector(".nav-agent .face")).not.toBeNull();
    expect(b.querySelector(".nav-agent-name")?.textContent).toBe("Ops");
    expect(b.querySelector(".nav-agent .face")).not.toBeNull();
    // Under the agent its chats as siblings: the Bot Chat first, as "Main chat", then the others.
    expect(titles(a)).toEqual(["Main chat", "Trip planning", "Test conversation"]);
    expect(titles(b)).toEqual([]);
    expect(calls.map((c) => c.path)).toEqual(["/api/agents/a/sessions"]);

    // Expanding a group fetches its chats.
    act(() => b.querySelector<HTMLButtonElement>(".nav-toggle")!.click());
    await flush();
    expect(calls.map((c) => c.path)).toEqual(["/api/agents/a/sessions", "/api/agents/b/sessions"]);
    expect(titles(b)).toEqual(["Main chat", "Deploy notes"]);
    expect(b.querySelector(".nav-agent-pick")?.getAttribute("aria-expanded")).toBe("true");
    // One tab stop, one announcement: the name; the chevron is for pointers only.
    expect(b.querySelector(".nav-toggle")?.getAttribute("aria-hidden")).toBe("true");
    expect(b.querySelector(".nav-toggle")?.getAttribute("tabindex")).toBe("-1");
    // Expanding doesn't switch: the agent on screen stays.
    expect(currentAgent.value).toBe("a");
  });

  it("toggles an agent's chats from its name too, which opens no chat", async () => {
    stubApi(pages);
    showMenu();
    await flush();
    const name = () => groups()[1].querySelector<HTMLButtonElement>(".nav-agent-pick")!;
    expect(name().getAttribute("aria-expanded")).toBe("false");
    act(() => name().click());
    await flush();
    expect(titles(groups()[1])).toEqual(["Main chat", "Deploy notes"]);
    expect(name().getAttribute("aria-expanded")).toBe("true");
    expect(currentAgent.value).toBe("a");
    act(() => name().click());
    expect(titles(groups()[1])).toEqual([]);
    // The current agent's too.
    act(() => groups()[0].querySelector<HTMLButtonElement>(".nav-agent-pick")!.click());
    expect(titles(groups()[0])).toEqual([]);
    expect(visibleChat.value.get("a")).toBeUndefined();
  });

  it("switches agent and chat together when another agent's chat is tapped", async () => {
    stubApi(pages);
    showMenu();
    act(() => groups()[1].querySelector<HTMLButtonElement>(".nav-toggle")!.click());
    await flush();
    act(() => button("Deploy notes")!.click());
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("b")).toBe("s9");
    // And to another agent's Bot Chat: its Main chat row.
    act(() => groups()[0].querySelector<HTMLButtonElement>(".nav-main")!.click());
    await flush();
    expect(currentAgent.value).toBe("a");
    expect(visibleChat.value.get("a")).toBeUndefined();
    expect(await getMeta(db, "lastAgent")).toBe("a");
  });

  it("uses the app's cache, with no connection of its own", async () => {
    const open = vi.spyOn(indexedDB, "open");
    uninstall = installMenu();
    stubApi(pages);
    showMenu();
    await flush();
    act(() => switchChat("b", ""));
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(await getMeta(db, "lastAgent")).toBe("b");
    expect(await getMeta(db, "viewed")).toBeDefined();
    expect(open).not.toHaveBeenCalled();
  });

  it("marks the visible chat's row \"✓ open\", Main chat's too; never the agent's header", async () => {
    stubApi(pages);
    showMenu();
    await flush();
    const open = () => [...host.querySelectorAll(".nav-row")].filter((r) => r.querySelector(".nav-open")).map((r) => r.querySelector(".nav-title")?.textContent);
    const header = () => groups()[0].querySelector(".nav-agent")!;
    const main = () => groups()[0].querySelector(".nav-main")!;
    expect(open()).toEqual(["Main chat"]);
    expect(main().getAttribute("aria-current")).toBe("true");
    expect(header().classList.contains("is-open")).toBe(false);
    expect(header().querySelector("[aria-current]")).toBeNull();
    act(() => switchChat("a", "s2"));
    await flush();
    expect(open()).toEqual(["Test conversation"]);
    expect(host.querySelector(".nav-open")?.textContent).toBe("✓ open");
    expect(main().getAttribute("aria-current")).toBeNull();
  });

  it("shows Main chat when the search matches it, as any title", async () => {
    vi.useFakeTimers();
    stubApi({ a: { "": { sessions: [summary({ id: "s1" })] } } });
    showMenu();
    await act(async () => void (await vi.advanceTimersByTimeAsync(0)));
    const search = async (q: string) => {
      act(() => {
        const input = host.querySelector<HTMLInputElement>(".nav-search")!;
        input.value = q;
        input.dispatchEvent(new Event("input"));
      });
      await act(async () => void (await vi.advanceTimersByTimeAsync(SEARCH_MS + 10)));
    };
    await search("MAIN");
    expect(titles(groups()[0])[0]).toBe("Main chat");
    await search("trip");
    expect(titles(groups()[0])).not.toContain("Main chat");
    vi.useRealTimers();
  });

  it("puts a dot on a collapsed agent's header when one of its chats is unread", async () => {
    stubApi({ ...pages, b: { "": { sessions: [summary({ id: "home-b", home: true, title: "", lastActiveAt: new Date().toISOString() })] } } });
    await loadViewed(Date.now() - 60 * 60_000);
    showMenu();
    await flush();
    const dot = (g: Element) => g.querySelector(".nav-agent .nav-unread");
    act(() => groups()[1].querySelector<HTMLButtonElement>(".nav-toggle")!.click());
    await flush();
    // Expanded, the dot is on the chat's row: Main chat here.
    expect(dot(groups()[1])).toBeNull();
    expect(groups()[1].querySelector(".nav-main .nav-unread")).not.toBeNull();
    act(() => groups()[1].querySelector<HTMLButtonElement>(".nav-toggle")!.click());
    expect(dot(groups()[1])).not.toBeNull();
  });

  it("never counts the chat on screen in a collapsed agent's dot", async () => {
    stubApi(pages);
    await loadViewed(Date.now() - 60 * 60_000);
    showMenu();
    await flush();
    const dot = () => groups()[0].querySelector(".nav-agent .nav-unread");
    // The current agent collapsed, on its Bot Chat: a reply arrives there.
    act(() => groups()[0].querySelector<HTMLButtonElement>(".nav-toggle")!.click());
    act(() => upsert({ id: "r1", agentId: "a", role: "agent", text: "hi", state: "complete", createdAt: new Date().toISOString() }));
    expect(dot()).toBeNull();
    // On another chat, a reply there doesn't count either; one in the Bot Chat does.
    act(() => switchChat("a", "s2"));
    await flush();
    act(() => upsert({ id: "r2", agentId: "a", sessionId: "s2", role: "agent", text: "hi", state: "complete", createdAt: new Date(Date.now() + 1000).toISOString() }));
    expect(dot()).toBeNull();
    act(() => upsert({ id: "r3", agentId: "a", role: "agent", text: "hi", state: "complete", createdAt: new Date(Date.now() + 2000).toISOString() }));
    expect(dot()).not.toBeNull();
  });

  it("keeps each agent's draft: typed for A stays A's, and B's composer starts from B's", async () => {
    stubApi(pages);
    await setMeta(db, "draft:b", "B's draft");
    const saved: [string, string][] = [];
    const onDraft = draftSaver((a, text) => {
      saved.push([a, text]);
      return setMeta(db, `draft:${a}`, text);
    });
    const App = () => {
      const a = currentAgent.value;
      return <ChatView agentId={a} onDraft={onDraft} onSend={() => {}} updateApi={updateApi as never} />;
    };
    drafts.set("a", "");
    act(() => render(<App />, host));
    const field = () => host.querySelector<HTMLTextAreaElement>(".composer textarea")!;
    act(() => {
      field().value = "half a thought";
      field().dispatchEvent(new Event("input", { bubbles: true }));
    });
    // Switch before the draft's save is due.
    act(() => switchChat("b", ""));
    await flush();
    expect(currentAgent.value).toBe("b");
    expect(field().value).toBe("B's draft");
    expect(await getMeta(db, "draft:a")).toBe("half a thought");
    await act(() => new Promise((r) => setTimeout(r, 450)));
    expect(saved).toEqual([["a", "half a thought"]]);
    expect(await getMeta(db, "draft:a")).toBe("half a thought");
    expect(await getMeta(db, "draft:b")).toBe("B's draft");
    // And back: A's draft is there again.
    act(() => switchChat("a", ""));
    await flush();
    expect(field().value).toBe("half a thought");
  });

  it("has no Scheduled section", async () => {
    stubApi(pages);
    showMenu();
    await flush();
    expect(host.textContent).not.toMatch(/scheduled/i);
    expect(host.querySelectorAll(".nav-section")).toHaveLength(1);
  });
});
