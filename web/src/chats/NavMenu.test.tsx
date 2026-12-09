// @vitest-environment happy-dom
import "fake-indexeddb/auto";
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatView } from "../chat/ChatView";
import { Header } from "../chat/Header";
import { chatsModule, menuAtLaunch } from "../chat/lazyChats";
import { connection, currentAgent, menuOpen, replaceAgents, resetChat, visibleChat } from "../store/chat";
import { deleteDB, getMeta, openDB } from "../store/db";
import { resetCacheDB } from "./cache";
import { resetLists } from "./ChatsSection";
import { installMenu } from "./menu";
import { NavMenu } from "./NavMenu";
import { switchChat } from "./switch";
import { agent, setWide, stubApi, stubMedia, stubObserver, summary } from "./testSetup";
import { resetViewed } from "./viewed";

const updateApi = {
  fetchVersion: () => new Promise<never>(() => {}),
  startUpgrade: () => new Promise<never>(() => {}),
};

let host: HTMLElement;
let uninstall = () => {};
beforeEach(async () => {
  resetChat();
  resetLists();
  resetViewed();
  resetCacheDB();
  await deleteDB();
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
  resetCacheDB();
  vi.unstubAllGlobals();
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
  it("open the menu at launch unless this device unpinned it", () => {
    expect(menuAtLaunch(undefined)).toBe(true);
    expect(menuAtLaunch(true)).toBe(true);
    expect(menuAtLaunch(false)).toBe(false);
    setWide(false);
    expect(menuAtLaunch(undefined)).toBe(false);
    expect(menuAtLaunch(true)).toBe(false);
  });

  it("show the menu as a sidebar beside the chat, and remember the burger's toggle", async () => {
    stubApi(pages);
    chatsModule.value = { NavMenu, switchChat } as never;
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

    act(() => host.querySelector<HTMLButtonElement>(".header-menu")!.click());
    expect(host.querySelector("aside.nav")).toBeNull();
    await flush();
    const db = await openDB();
    expect(await getMeta(db, "menuPinned")).toBe(false);
    db.close();
  });

  it("bring the sidebar back as remembered when the window widens again, and close the overlay when it narrows", async () => {
    uninstall = installMenu();
    act(() => void (menuOpen.value = true));
    await flush();
    setWide(false);
    expect(menuOpen.value).toBe(false);
    setWide(true);
    await flush();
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

  it("close it after picking a row", async () => {
    showMenu();
    await flush();
    act(() => button("Trip planning")!.click());
    expect(menuOpen.value).toBe(false);
    expect(visibleChat.value.get("a")).toBe("s1");
  });
});

describe("the Chats section", () => {
  it("has a group per served agent: the current one open, the others their face, name and Bot Chat", async () => {
    const calls = stubApi(pages);
    showMenu();
    await flush();
    const [a, b] = groups();
    expect(groups()).toHaveLength(2);
    expect(a.querySelector(".nav-agent-name")?.textContent).toBe("Hermie");
    expect(a.querySelector(".nav-agent .face")).not.toBeNull();
    expect(b.querySelector(".nav-agent-name")?.textContent).toBe("Ops");
    expect(b.querySelector(".nav-agent .face")).not.toBeNull();
    // Bot Chat first, then the agent's chats (its home summary isn't listed twice).
    expect(titles(a)).toEqual(["Bot Chat", "Trip planning", "Test conversation"]);
    expect(titles(b)).toEqual(["Bot Chat"]);
    expect(calls.map((c) => c.path)).toEqual(["/api/agents/a/sessions"]);

    // Expanding a group fetches its chats.
    act(() => b.querySelector<HTMLButtonElement>(".nav-agent")!.click());
    await flush();
    expect(calls.map((c) => c.path)).toEqual(["/api/agents/a/sessions", "/api/agents/b/sessions"]);
    expect(titles(b)).toEqual(["Bot Chat", "Deploy notes"]);
    expect(b.querySelector(".nav-agent")?.getAttribute("aria-expanded")).toBe("true");
  });

  it("switches agent and chat together when another agent's chat is tapped", async () => {
    stubApi(pages);
    showMenu();
    act(() => groups()[1].querySelector<HTMLButtonElement>(".nav-agent")!.click());
    await flush();
    act(() => button("Deploy notes")!.click());
    expect(currentAgent.value).toBe("b");
    expect(visibleChat.value.get("b")).toBe("s9");
    // And to another agent's Bot Chat.
    act(() => button("Bot Chat", groups()[0])!.click());
    expect(currentAgent.value).toBe("a");
    expect(visibleChat.value.get("a")).toBeUndefined();
    await flush();
    const db = await openDB();
    expect(await getMeta(db, "lastAgent")).toBe("a");
    db.close();
  });

  it("marks the visible chat's row \"✓ open\"", async () => {
    stubApi(pages);
    showMenu();
    await flush();
    const open = () => [...host.querySelectorAll(".nav-row")].filter((r) => r.querySelector(".nav-open")).map((r) => r.querySelector(".nav-title")?.textContent?.replace("★ ", ""));
    expect(open()).toEqual(["Bot Chat"]);
    expect(host.querySelector(".nav-open")?.textContent).toBe("✓ open");
    act(() => switchChat("a", "s2"));
    expect(open()).toEqual(["Test conversation"]);
  });

  it("has no Scheduled section", async () => {
    stubApi(pages);
    showMenu();
    await flush();
    expect(host.textContent).not.toMatch(/scheduled/i);
    expect(host.querySelectorAll(".nav-section")).toHaveLength(1);
  });
});
