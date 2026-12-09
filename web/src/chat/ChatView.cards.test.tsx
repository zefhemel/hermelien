// @vitest-environment happy-dom
import { render } from "preact";
import { act } from "preact/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Message } from "../protocol";
import type { Prompt } from "../protocol";
import { connection, menuOpen, hydratePrompts, hydrateTasks, jumpRequest, resetChat, setStatus, upsert } from "../store/chat";
import { ChatView } from "./ChatView";
import { ListRow } from "./list/ListRow";
import { cardModule } from "./lazyCards";
import { ScrollController } from "./list/ScrollController";
import { task } from "./testTask";

// The cards chunk can't be fetched (offline, not cached yet).
const { loadCards } = vi.hoisted(() => ({ loadCards: vi.fn(() => Promise.resolve()) }));
vi.mock("./lazyCards", async () => {
  const { signal } = await import("@preact/signals");
  return { cardModule: signal(null), loadCards };
});

// The menu's chunk can't be fetched either.
const { loadChats } = vi.hoisted(() => ({ loadChats: vi.fn(() => Promise.resolve()) }));
vi.mock("./lazyChats", async () => {
  const { signal } = await import("@preact/signals");
  return { chatsModule: signal(null), loadChats };
});

const updateApi = {
  fetchVersion: () => new Promise<never>(() => {}),
  startUpgrade: () => new Promise<never>(() => {}),
};

let host: HTMLElement;
beforeEach(() => {
  resetChat();
  loadCards.mockClear();
  // Nothing here needs the network (history, avatars): never answer.
  vi.stubGlobal("fetch", () => new Promise<never>(() => {}));
  host = document.createElement("div");
  document.body.appendChild(host);
});
afterEach(() => {
  act(() => render(null, host));
  cardModule.value = null;
  host.remove();
  resetChat();
  vi.unstubAllGlobals();
  cardModule.value = null;
});

const queued: Message = {
  id: "m1",
  clientId: "c1",
  agentId: "default",
  role: "user",
  text: "later",
  state: "queued",
  createdAt: "2026-12-08T10:00:00.000Z",
};

describe("ChatView loading the cards chunk", () => {
  it("asks once while a message waits, not on every render, and again when back online", async () => {
    act(() => {
      connection.value = "offline";
      render(<ChatView agentId="default" onSend={() => {}} updateApi={updateApi as never} />, host);
    });
    expect(loadCards).not.toHaveBeenCalled();
    act(() => upsert(queued));
    await act(async () => {});
    expect(loadCards).toHaveBeenCalledTimes(1);
    for (const s of ["Thinking…", "Typing…", "Reading…"]) {
      act(() => setStatus("default", s));
      await act(async () => {});
    }
    expect(loadCards).toHaveBeenCalledTimes(1);
    act(() => {
      connection.value = "online";
    });
    await act(async () => {});
    expect(loadCards).toHaveBeenCalledTimes(2);
  });
});

const report: Message = {
  id: "rep:adm-1",
  agentId: "default",
  role: "user",
  kind: "scheduled_report",
  title: "Plant watering",
  text: "## Garden\n- tomatoes: watered",
  state: "complete",
  createdAt: "2026-12-08T10:00:00.000Z",
};
const notice: Message = {
  id: "n:adm-2",
  agentId: "default",
  role: "user",
  kind: "notice",
  text: "Background task finished",
  state: "complete",
  createdAt: "2026-12-08T10:01:00.000Z",
};

describe("ListRow for kinded messages", () => {
  const row = (msg: Message) => act(() => render(<ListRow m={{ kind: "message", msg }} />, host));

  it("shows a report's title until the cards chunk is in, then the card", async () => {
    row(report);
    expect(host.querySelector(".report-card")?.textContent).toBe("Plant watering");
    expect(host.querySelector(".report-body")).toBeNull();
    const cards = await import("./cards");
    act(() => {
      cardModule.value = cards;
    });
    expect(host.querySelectorAll(".report-card")).toHaveLength(1);
    expect(host.querySelector(".report-body h2")?.textContent).toBe("Garden");
    expect(host.querySelector(".bubble")).toBeNull();
  });

  it("shows a notice as a quiet line, never a bubble", async () => {
    row(notice);
    expect(host.querySelector(".notice-row")?.textContent).toBe("Background task finished");
    expect(host.querySelector(".bubble")).toBeNull();
    const cards = await import("./cards");
    act(() => {
      cardModule.value = cards;
    });
    expect(host.querySelector(".notice-row")?.textContent).toBe("Background task finished");
    expect(host.querySelector(".bubble")).toBeNull();
  });

  it("shows a finished delegation's notice with its goal, as the server wrote it", async () => {
    const text = "Background task finished · Sort the photo folders";
    row({ ...notice, id: "n:adm-3", text });
    expect(host.querySelector(".notice-row")?.textContent).toBe(text);
    const cards = await import("./cards");
    act(() => {
      cardModule.value = cards;
    });
    expect(host.querySelectorAll(".notice-row")).toHaveLength(1);
    expect(host.querySelector(".notice-row")?.textContent).toBe(text);
    expect(host.querySelector(".bubble")).toBeNull();
  });

  it("shows a summarized-history marker (an agent notice) as a quiet line", async () => {
    const compaction: Message = { ...notice, id: "r:7", role: "agent", text: "Earlier conversation summarized" };
    row(compaction);
    expect(host.querySelector(".notice-row")?.textContent).toBe("Earlier conversation summarized");
    const cards = await import("./cards");
    act(() => {
      cardModule.value = cards;
    });
    expect(host.querySelectorAll(".notice-row")).toHaveLength(1);
    expect(host.querySelector(".notice-row")?.textContent).toBe("Earlier conversation summarized");
    expect(host.querySelector(".bubble")).toBeNull();
  });
});

describe("ChatView jumping from Activity", () => {
  it("closes the sheet and asks the list to jump to the item", async () => {
    // Cards loaded: Activity offers one jump; every other card renders nothing.
    const ActivitySheet = ({ onJump }: { onJump: (id: string) => void }) => (
      <button type="button" class="test-jump" onClick={() => onJump("p:1")}>
        Jump to chat
      </button>
    );
    cardModule.value = new Proxy({ ActivitySheet }, { get: (t, k) => (k in t ? t[k as "ActivitySheet"] : () => null) }) as never;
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
    act(() => {
      hydratePrompts("default", [prompt]);
      render(<ChatView agentId="default" onSend={() => {}} updateApi={updateApi as never} />, host);
    });
    act(() => host.querySelector<HTMLButtonElement>(".activity-pill")!.click());
    await act(async () => {});
    act(() => host.querySelector<HTMLButtonElement>(".test-jump")!.click());
    expect(jumpRequest.value).toEqual({ id: "p:1", n: 1 });
    expect(host.querySelector(".test-jump")).toBeNull();
  });

  it("a list mounted later doesn't jump to a card asked for before", async () => {
    const jump = vi.spyOn(ScrollController.prototype, "jumpTo");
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
    const view = <ChatView agentId="default" onSend={() => {}} updateApi={updateApi as never} />;
    act(() => {
      hydratePrompts("default", [prompt]);
      render(view, host);
    });
    act(() => {
      jumpRequest.value = { id: "p:1", n: 1 };
    });
    expect(jump).toHaveBeenCalledTimes(1);
    // Logged out and in again: a fresh list.
    act(() => render(null, host));
    act(() => render(view, host));
    await act(async () => {});
    expect(jump).toHaveBeenCalledTimes(1);
    // A new request still jumps.
    act(() => {
      jumpRequest.value = { id: "p:1", n: 2 };
    });
    expect(jump).toHaveBeenCalledTimes(2);
    jump.mockRestore();
  });
});

describe("ChatView notices that name a task", () => {
  const named: Message = { ...notice, id: "n:adm-9", taskId: "t:sa1" };
  const show = async () => {
    const cards = await import("./cards");
    act(() => {
      cardModule.value = cards;
      upsert(named);
      render(<ChatView agentId="default" onSend={() => {}} updateApi={updateApi as never} />, host);
    });
    await act(async () => {});
  };

  it("a notice with a known taskId opens its TaskSheet", async () => {
    act(() => hydrateTasks("default", [task({ state: "done", summary: "Found three." })]));
    await show();
    expect(host.querySelector(".task-steps")).toBeNull();
    const link = host.querySelector<HTMLButtonElement>(".notice-row button");
    expect(link?.textContent).toBe("Background task finished");
    await act(async () => link!.click());
    expect(host.querySelector("h2")?.textContent).toBe("Find three cafés near the office");
    expect(host.querySelector(".task-summary")?.textContent).toBe("Found three.");
  });

  it("a notice whose task isn't in the store stays plain text", async () => {
    await show();
    expect(host.querySelector(".notice-row")?.textContent).toBe("Background task finished");
    expect(host.querySelector(".notice-row button")).toBeNull();
  });
});

describe("ChatView loading the menu's chunk", () => {
  it("asks right after the first paint (the title line is in it), and again when the menu opens or back online", async () => {
    loadChats.mockClear();
    act(() => {
      connection.value = "offline";
      render(<ChatView agentId="default" onSend={() => {}} updateApi={updateApi as never} />, host);
    });
    expect(loadChats).toHaveBeenCalledTimes(1);
    act(() => void (menuOpen.value = true));
    expect(host.querySelector("aside.nav")).not.toBeNull();
    expect(loadChats).toHaveBeenCalledTimes(2);
    act(() => void (connection.value = "online"));
    expect(loadChats).toHaveBeenCalledTimes(3);
    act(() => void (menuOpen.value = false));
  });
});
