// @vitest-environment happy-dom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Prompt } from "../protocol";
import { task } from "../chat/testTask";
import { currentAgent, hydratePrompts, jumpRequest, replaceAgents, resetChat, upsertPrompt, upsertTask } from "../store/chat";
import { followLink, installLinks, parseLink } from "./link";

// The chats chunk, whose load a test holds back.
const chats = vi.hoisted(() => ({ openRef: vi.fn(), release: () => {} }));
vi.mock("../chat/lazyChats", async () => {
  const { signal } = await import("@preact/signals");
  return {
    chatsModule: signal({ openRef: chats.openRef }),
    loadChats: () => new Promise<void>((r) => (chats.release = r)),
  };
});

const prompt: Prompt = {
  id: "p:1",
  agentId: "default",
  kind: "approval",
  state: "open",
  createdAt: "2026-12-08T10:00:00.000Z",
  messageId: "",
  title: "Hermes wants to run a command",
  detail: "",
  cautious: false,
  answer: "",
};

beforeEach(() => resetChat());
afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
  resetChat();
});

describe("parseLink", () => {
  it("reads the agent and the card to open", () => {
    expect(parseLink("https://h/?agent=default&open=p%3A1", "https://h")).toEqual({ agentId: "default", open: "p:1" });
  });

  it("reads a message link (no card) and ignores other params", () => {
    expect(parseLink("https://h/?agent=default&x=1", "https://h")).toEqual({ agentId: "default" });
  });

  it("reads a chat's session", () => {
    expect(parseLink("https://h/?agent=a&session=s2", "https://h")).toEqual({ agentId: "a", session: "s2" });
    // Not a session id: the link is the Bot Chat's.
    expect(parseLink("https://h/?agent=a&session=b%2Fs2", "https://h")).toEqual({ agentId: "a" });
  });

  it("needs an agent", () => {
    expect(parseLink("https://h/?open=p%3A1", "https://h")).toBeNull();
  });

  it("refuses another origin", () => {
    expect(parseLink("https://evil/?agent=default&open=p%3A1", "https://h")).toBeNull();
  });
});

describe("followLink", () => {
  it("jumps at once when the card is in the store", () => {
    hydratePrompts("default", [prompt]);
    followLink({ agentId: "default", open: "p:1" });
    expect(jumpRequest.value?.id).toBe("p:1");
  });

  it("waits for the card to arrive with sync", () => {
    vi.useFakeTimers();
    followLink({ agentId: "default", open: "t:sa1" });
    expect(jumpRequest.value).toBeUndefined();
    vi.advanceTimersByTime(2000);
    upsertTask(task());
    expect(jumpRequest.value?.id).toBe("t:sa1");
    // Found: later changes don't jump again.
    upsertTask(task({ title: "changed" }));
    expect(jumpRequest.value?.n).toBe(1);
  });

  it("gives up silently after 10 s", () => {
    vi.useFakeTimers();
    followLink({ agentId: "default", open: "p:1" });
    vi.advanceTimersByTime(10_000);
    upsertPrompt(prompt);
    expect(jumpRequest.value).toBeUndefined();
  });

  it("stops watching when disposed", () => {
    const stop = followLink({ agentId: "default", open: "p:1" });
    stop();
    upsertPrompt(prompt);
    expect(jumpRequest.value).toBeUndefined();
  });

  it("doesn't jump for a message link", () => {
    hydratePrompts("default", [prompt]);
    followLink({ agentId: "default" });
    expect(jumpRequest.value).toBeUndefined();
  });
});

describe("installLinks", () => {
  it("strips the query at once, follows the link and the service worker's", () => {
    const sw = new EventTarget();
    vi.stubGlobal("navigator", { serviceWorker: sw });
    hydratePrompts("default", [prompt]);
    upsertTask(task());
    history.replaceState(null, "", "/?agent=default&open=p%3A1");
    installLinks();
    expect(location.search).toBe("");
    expect(location.pathname).toBe("/");
    expect(jumpRequest.value).toEqual({ id: "p:1", n: 1 });

    sw.dispatchEvent(new MessageEvent("message", { data: { type: "OPEN_LINK", url: "/?agent=default&open=t%3Asa1" } }));
    expect(jumpRequest.value).toEqual({ id: "t:sa1", n: 2 });

    // Other messages (the update flow's) are not links.
    sw.dispatchEvent(new MessageEvent("message", { data: { type: "SOMETHING_ELSE", url: "/?agent=default&open=p%3A1" } }));
    expect(jumpRequest.value?.n).toBe(2);
  });

  it("leaves a URL without a link alone", () => {
    vi.stubGlobal("navigator", {});
    history.replaceState(null, "", "/?x=1");
    installLinks();
    expect(location.search).toBe("?x=1");
    expect(jumpRequest.value).toBeUndefined();
  });
});

describe("a link superseded or given up", () => {
  const agent = (id: string) => ({ id, name: id, title: "", avatar: "", status: "", unread: 0 });

  it("never switches after a later link took over", async () => {
    chats.openRef.mockClear();
    replaceAgents([agent("default"), agent("b")]);
    const stop1 = followLink({ agentId: "b", session: "s9" });
    // Link 2 names the chat already shown: it switches nothing.
    stop1();
    followLink({ agentId: "default" });
    expect(currentAgent.value).toBe("default");
    chats.release();
    await new Promise((r) => setTimeout(r, 0));
    expect(chats.openRef).not.toHaveBeenCalled();
  });

  it("never switches after giving up", async () => {
    vi.useFakeTimers();
    chats.openRef.mockClear();
    replaceAgents([agent("default"), agent("b")]);
    followLink({ agentId: "b", session: "s9" });
    vi.advanceTimersByTime(10_000);
    chats.release();
    await vi.runAllTimersAsync();
    expect(chats.openRef).not.toHaveBeenCalled();
  });

  it("switches when still followed", async () => {
    chats.openRef.mockClear();
    replaceAgents([agent("default"), agent("b")]);
    const stop = followLink({ agentId: "b", session: "s9" });
    chats.release();
    await new Promise((r) => setTimeout(r, 0));
    expect(chats.openRef).toHaveBeenCalledWith("b", "s9");
    stop();
  });
});
